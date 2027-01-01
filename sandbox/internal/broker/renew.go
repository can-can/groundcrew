package broker

// The renewal of the Codex and Grok sign-ins. A sign-in has an access token
// that ends after some hours or days, and a refresh token that gives the next
// pair of tokens and works once. Only the official program sends the refresh
// token to its provider. The broker gives the program the login in a sandbox
// for this one renewal and reads the login file that the program writes
// (checked with codex 0.179.0 and grok 1.0.116 on 2026-12-28):
//
//   - Codex: `codex app-server`, request account/read with refreshToken true.
//   - Grok: the program renews a login at its start when the login has less
//     than GROK_AUTH_EARLY_INVALIDATION_SECS left.
//
// The sandbox is like a sign-in sandbox: no volume, no other token, the login only
// in its memory, not in the key table. The sandboxes of the agents get no refresh token, so no other
// program can renew the login and make the refresh token of the broker dead.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// MetaRenew is the program name on the sandbox of a renewal. MetaRenewOf is
// the digest of the login that the sandbox renews.
const (
	MetaRenew   = "gc.renew"
	MetaRenewOf = "gc.renew.of"
)

const (
	// renewTime limits one renewal, with the start of its sandbox.
	renewTime = 3 * time.Minute
	// renewRest is how long a renewal sandbox from a stopped broker can still
	// be creating or renewing (2 min create + 3 min renewal).
	renewRest = 5 * time.Minute
	// renewLost is how long the broker tries to read the login file of a
	// renewal after the first failed read.
	renewLost = 10 * time.Minute
	// renewOld is the age of a renewal sandbox that nobody needs once the
	// stored login is no longer due.
	renewOld = 30 * time.Minute
)

// loginDigest identifies which login a renewal sandbox belongs to, without
// putting any secret into sandbox metadata.
func loginDigest(login []byte) string {
	sum := sha256.Sum256(login)
	return hex.EncodeToString(sum[:8])
}

// renewProgram is how one program renews its login.
type renewProgram struct {
	Command string
	Calls   []rpcCall
	// Refused says if the answers and file tell that the provider refused the
	// login. An answer that has no such proof is a fault that can go away.
	Refused func(answers []rpcAnswer, file []byte, read bool) bool
}

var renewPrograms = map[string]renewProgram{
	wire.ProgramCodex: {Command: "exec codex app-server", Calls: []rpcCall{
		{Method: "initialize", Params: codexHello},
		{Notify: "initialized", Method: "account/read", Params: `{"refreshToken":true}`},
	}, Refused: func(answers []rpcAnswer, _ []byte, _ bool) bool {
		if len(answers) < 2 {
			return false
		}
		var a struct {
			Account json.RawMessage `json:"account"`
			Needs   bool            `json:"requiresOpenaiAuth"`
		}
		return json.Unmarshal(answers[1].Result, &a) == nil && a.Needs && string(a.Account) == "null"
	}},
	wire.ProgramGrok: {Command: "export GROK_AUTH_EARLY_INVALIDATION_SECS=3600; exec grok --no-auto-update agent stdio", Calls: []rpcCall{
		{Method: "initialize", Params: grokHello},
	}, Refused: func(answers []rpcAnswer, file []byte, read bool) bool {
		// The program takes a refused login out of its file and then offers
		// only the ways to sign in. Require both so a missing identity field
		// or a failed download never marks a good login as ended.
		return read && grokCodec{}.Validate(file) != nil && len(answers) == 1 && bytes.Contains(answers[0].Result, []byte(`"authMethods"`)) && !bytes.Contains(answers[0].Result, []byte(grokHasLogin))
	}},
}

// RenewNetworkPolicy denies all egress except the sign-in hosts and the API
// hosts of prog.
func RenewNetworkPolicy(prog string) *NetworkPolicy {
	return onlyHosts(slices.Concat(signInHosts[prog], modelHosts[prog]))
}

// RenewLogin gives login with new tokens and a done function that deletes the
// renewal sandbox. The caller must store next before calling done, so a stop
// or a failed store write never loses the refresh token. An error that wraps
// ErrLoginEnded says that the provider refused the login; after each other
// error, the broker can try again. No error text has a part of a login.
func (m *Manager) RenewLogin(ctx context.Context, prog string, login []byte) (next []byte, done func(), err error) {
	p, ok := renewPrograms[prog]
	if !ok {
		return nil, nil, fmt.Errorf("%s has no renewal", prog)
	}
	if next, done, err := m.leftRenewal(ctx, prog, login); next != nil || err != nil {
		return next, done, err
	}
	// Do not cut off a create half-way: the broker must know the sandbox.
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), signInStartTime)
	id, err := m.createLoginSandbox(cctx, prog, MetaRenew, loginDigest(login), RenewNetworkPolicy(prog))
	cancel()
	if err != nil {
		return nil, nil, fmt.Errorf("the sandbox of the renewal did not start: %w", err)
	}
	log.Printf("login %s: the %s program renews the login in the sandbox %s", prog, prog, id)
	uploadLogin := login
	if prog == wire.ProgramGrok {
		uploadLogin = grokPrepareLogin(login)
	}
	d := &rpcDialog{calls: p.Calls}
	uploaded, exited, err := m.renewIn(ctx, id, loginBoxCommand(prog, p.Command), loginSpecs[prog].boxPath(), uploadLogin, d)
	if !uploaded {
		// The program never got the login file, so it cannot have renewed it.
		m.deleteSignInSandbox(id)
		return nil, nil, fmt.Errorf("the %s program did not renew the login: %w", prog, err)
	}
	// The file tells if the program has a new login, also after a fault.
	next, raw, read := m.renewedLogin(ctx, id, prog, login)
	switch {
	case next != nil:
		return next, func() { m.deleteSignInSandbox(id) }, nil
	case p.Refused(d.answers, raw, read):
		m.deleteSignInSandbox(id)
		return nil, nil, &loginEndedError{"the provider refused the sign-in"}
	}
	// Delete only when the program sent an exit frame and we read the file.
	// If the session failed to start, the WebSocket closed without an exit
	// frame, or the file could not be read, the program may still be renewing
	// or holding the only copy: leave the sandbox for leftRenewal.
	if exited && read {
		m.deleteSignInSandbox(id)
	}
	switch {
	case err != nil:
		return nil, nil, fmt.Errorf("the %s program did not renew the login: %w", prog, err)
	case !read:
		return nil, nil, errors.New("the login file was not read after the renewal")
	}
	if why := d.problem(); why != "" {
		log.Printf("login %s: the %s program answered: %s", prog, prog, why)
	}
	return nil, nil, fmt.Errorf("the %s program did not renew the login", prog)
}

// renewIn gives the login to the program in the sandbox id and talks to it.
// uploaded says if the sandbox received the login file. exited says if execd
// reported that the program exited.
func (m *Manager) renewIn(ctx context.Context, id, command, file string, login []byte, d *rpcDialog) (uploaded, exited bool, err error) {
	if err := m.upload(ctx, id, file, login); err != nil {
		return false, false, errors.New("the sandbox did not take the login file")
	}
	c, err := m.startSession(ctx, nil, id, quietCommand(command), false, 0)
	if err != nil {
		return true, false, errors.New("the program did not start")
	}
	conn := &lockedConn{Conn: c}
	defer conn.Close()
	_, _, exited, err = talkTo(ctx, conn, d)
	return true, exited, err
}

// renewedLogin reads the login file in the sandbox id. next is the login when
// it is a valid renewal of login, and nil in other cases. raw is the file
// content when read is true.
func (m *Manager) renewedLogin(ctx context.Context, id, prog string, login []byte) (next, raw []byte, read bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	b, err := m.downloadLogin(ctx, id, loginSpecs[prog])
	if err != nil {
		log.Printf("login %s: the login file in the sandbox %s was not read: %v", prog, id, err)
		return nil, nil, false
	}
	if newerLogin(loginCodecs[prog], login, b) != nil {
		return nil, b, true
	}
	return bytes.TrimSpace(b), b, true
}

func (m *Manager) recordRenewMiss(id string) time.Time {
	now := m.now()
	m.renewMissMu.Lock()
	defer m.renewMissMu.Unlock()
	if m.renewMiss == nil {
		m.renewMiss = map[string]time.Time{}
	}
	first, ok := m.renewMiss[id]
	if !ok {
		first = now
		m.renewMiss[id] = first
	}
	return first
}

func (m *Manager) recordRenewSeen(id string) time.Time {
	now := m.now()
	m.renewMissMu.Lock()
	defer m.renewMissMu.Unlock()
	if m.renewSeen == nil {
		m.renewSeen = map[string]time.Time{}
	}
	first, ok := m.renewSeen[id]
	if !ok {
		first = now
		m.renewSeen[id] = first
	}
	return first
}

func (m *Manager) clearRenewTrack(id string) {
	m.renewMissMu.Lock()
	delete(m.renewMiss, id)
	delete(m.renewSeen, id)
	m.renewMissMu.Unlock()
}

// keepRenewalSandbox says if the sweep must keep a renewal sandbox older than
// renewOld because the stored login still needs it.
func (m *Manager) keepRenewalSandbox(prog, of string) bool {
	return m.Logins != nil && m.Logins.NeedsRenewal(prog, of)
}

// leftRenewal looks for the sandbox of a renewal that has no result: the
// broker stopped in the middle, or the login file was not read. The refresh
// token works once, so the new login can be only there. It gives that login
// and a done function to delete the sandbox after storing, or nil when the way
// is free for a new renewal. An error says that the program can still run or
// the file could not be read yet.
func (m *Manager) leftRenewal(ctx context.Context, prog string, login []byte) ([]byte, func(), error) {
	list, err := m.sb.List(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("list sandboxes: %w", err)
	}
	digest := loginDigest(login)
	for _, si := range list {
		if si.Metadata[MetaRenew] != prog || si.Metadata[MetaInstance] != m.cfg.Instance || si.State == "Terminating" || si.State == "Terminated" {
			continue
		}
		if of := si.Metadata[MetaRenewOf]; of != "" && of != digest {
			m.clearRenewTrack(si.ID)
			m.deleteSignInSandbox(si.ID)
			continue
		}
		if si.State == "Failed" {
			m.clearRenewTrack(si.ID)
			m.deleteSignInSandbox(si.ID)
			continue
		}
		next, _, read := m.renewedLogin(ctx, si.ID, prog, login)
		if next != nil {
			m.clearRenewTrack(si.ID)
			log.Printf("login %s: the new login comes from the sandbox %s of an earlier renewal", prog, si.ID)
			id := si.ID
			return next, func() { m.deleteSignInSandbox(id) }, nil
		}
		if read {
			m.renewMissMu.Lock()
			delete(m.renewMiss, si.ID)
			m.renewMissMu.Unlock()
			since := si.CreatedAt
			if since.IsZero() {
				since = m.recordRenewSeen(si.ID)
			}
			if m.now().Sub(since) < renewRest {
				return nil, nil, errors.New("an earlier renewal has no result yet")
			}
			m.clearRenewTrack(si.ID)
		} else {
			first := m.recordRenewMiss(si.ID)
			if m.now().Sub(first) < renewLost {
				return nil, nil, errors.New("an earlier renewal has no result yet")
			}
			m.clearRenewTrack(si.ID)
		}
		m.deleteSignInSandbox(si.ID)
	}
	return nil, nil, nil
}
