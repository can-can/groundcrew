package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrLoginEnded says that the login cannot be renewed. The owner must sign in again.
var ErrLoginEnded = errors.New("login ended")

// loginEndedError has the text for the owner and wraps ErrLoginEnded.
type loginEndedError struct{ msg string }

func (e *loginEndedError) Error() string { return e.msg }
func (e *loginEndedError) Unwrap() error { return ErrLoginEnded }

const (
	statusOK    = "ok"
	statusEnded = "ended"
	logRepeat   = time.Hour
)

// loginState is the content of <prog>.state.
type loginState struct {
	Status      string `json:"status"`
	LastRefresh string `json:"last_refresh,omitempty"`
	LastError   string `json:"last_error,omitempty"`
}

// progState is the state of the login of one program that is not on disk.
type progState struct {
	mu          sync.Mutex
	inFlight    chan struct{} // closed when the renewal in progress finishes its store step
	pending     []byte        // a new login whose store write failed
	pendingDone func()        // deletes the renewal sandbox after pending is stored
	signIns     int           // counts the sign-ins of the owner
	fails       int           // the renewals that failed one after the other
	lastTry     time.Time     // when the last failed renewal ended
	wait        time.Time     // no renewal before this time while the login is still good
}

const (
	// maxRenewWait is the longest time between two tries while the login is still good.
	maxRenewWait = 15 * time.Minute
	// expiredRenewWait caps the wait between tries when the login has expired.
	expiredRenewWait = time.Minute
	// shortLogin is the time that a login must have left for a run that starts.
	shortLogin = time.Minute
)

type logSeen struct {
	text string
	at   time.Time
}

// LoginService keeps the current login of each managed program in Dir, and is
// the only place that renews it. The official program does the renewal (see
// renew.go). A refresh token works once, so the new login goes to disk before
// anything else happens with it.
type LoginService struct {
	Dir        string
	SecretsDir string
	// Store is the secret store, which keeps the current login of each
	// program (UseStore sets it). nil: the file <prog>.json in Dir.
	Store   *Secrets
	Managed map[string]bool
	Now     func() time.Time
	// Renew gives login with new tokens and a done hook that deletes the
	// renewal sandbox after the new login is stored (Manager.RenewLogin). An
	// error that wraps ErrLoginEnded says that the provider refused the login.
	Renew func(ctx context.Context, prog string, login []byte) (next []byte, done func(), err error)
	// OnRenewed runs after a renewed login is written to the store (syncHomes).
	OnRenewed func()

	afterStore func()             // test hook: runs after the store write, before Access returns
	writeHook  func(string) error // test hook: runs before each store write, may fail it

	progs map[string]*progState // one per program
	logMu sync.Mutex
	seen  map[string]logSeen
}

// NewLoginService makes a service for the given programs.
func NewLoginService(dir, secretsDir string, programs []string) *LoginService {
	s := &LoginService{
		Dir:        dir,
		SecretsDir: secretsDir,
		Managed:    map[string]bool{},
		Now:        time.Now,
		progs:      map[string]*progState{},
		seen:       map[string]logSeen{},
	}
	for _, p := range programs {
		s.Managed[p] = true
		s.progs[p] = &progState{}
	}
	return s
}

// Manages says if the service keeps the login of prog.
func (s *LoginService) Manages(prog string) bool { return s.Managed[prog] && s.progs[prog] != nil }

func (s *LoginService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *LoginService) path(prog, ext string) string { return filepath.Join(s.Dir, prog+ext) }

// UseStore makes st the place of the current login of each managed program.
// The service takes the files by hand of its programs itself (see seed).
func (s *LoginService) UseStore(st *Secrets) {
	s.Store = st
	for prog := range s.Managed {
		st.leaveHandTo(signInSecret(prog))
	}
}

// readCur gives the current login of prog, or nil.
func (s *LoginService) readCur(prog string) []byte {
	b, _ := s.readCurErr(prog)
	return b
}

// readCurErr gives the current login of prog and any read error.
func (s *LoginService) readCurErr(prog string) ([]byte, error) {
	if s.Store != nil {
		return s.Store.Read(signInSecret(prog))
	}
	return os.ReadFile(s.path(prog, ".json"))
}

// writeCur makes login the current login of prog. When it gives no error, the
// next readCur gives login.
func (s *LoginService) writeCur(prog string, login []byte) error {
	if s.Store == nil {
		return s.writeFile(s.path(prog, ".json"), login)
	}
	if s.writeHook != nil {
		if err := s.writeHook(s.path(prog, ".json")); err != nil {
			return err
		}
	}
	return s.Store.Write(signInSecret(prog), login)
}

func (s *LoginService) missingErr(spec loginSpec) error {
	return &NoSignInError{Program: spec.Program}
}

func endedErr(spec loginSpec) error {
	return &loginEndedError{fmt.Sprintf("%s: the sign-in ended. Open the portal, page \"Sign-ins and keys\", and connect %s again.", spec.Program, spec.Program)}
}

// Access gives the access login of prog (no refresh token) for a run. When the
// login ends in this minute, it waits for a renewal (respecting ctx). In all
// other cases Tick renews the login in time, and Access does not wait.
func (s *LoginService) Access(ctx context.Context, prog string) ([]byte, error) {
	cur, _, err := s.login(prog)
	if err != nil {
		return nil, err
	}
	codec, spec := loginCodecs[prog], loginSpecs[prog]
	if exp, err := codec.Expiry(cur); err == nil && exp.Sub(s.now()) <= shortLogin {
		if err := s.renew(ctx, prog); err != nil {
			return nil, err
		}
		if cur, _, err = s.login(prog); err != nil {
			return nil, err
		}
	}
	return s.serve(codec, spec, cur)
}

// NeedsRenewal reports if prog still needs a renewal sandbox stamped with
// digest ("" matches any due login of prog). The sweep keeps such a sandbox.
func (s *LoginService) NeedsRenewal(prog, digest string) bool {
	if !s.Manages(prog) {
		return false
	}
	codec := loginCodecs[prog]
	if codec == nil {
		return false
	}
	ps := s.progs[prog]
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if s.readState(prog).Status == statusEnded {
		return false
	}
	cur, err := s.readCurErr(prog)
	if ps.pending != nil {
		return digest == "" || err != nil || len(cur) == 0 || digest == loginDigest(cur)
	}
	if err != nil {
		// Keep the renewal sandbox when the store cannot be read (for example
		// missing store key or transient I/O fault), not when no login exists.
		return !errors.Is(err, os.ErrNotExist)
	}
	if len(cur) == 0 {
		return false
	}
	if digest != "" && digest != loginDigest(cur) {
		return false
	}
	due, err := codec.Due(cur, s.now())
	return err == nil && due
}

// login gives the current login of prog with its refresh token. It takes a new
// login of the owner from the secrets dir, and writes a login that is not on
// disk yet. signIn is the number of the sign-in or renewal that the login
// comes from.
func (s *LoginService) login(prog string) (cur []byte, signIn int, err error) {
	if !s.Manages(prog) {
		return nil, 0, fmt.Errorf("%s login is not managed by the login service", prog)
	}
	if loginCodecs[prog] == nil || loginSpecs[prog].Program == "" {
		return nil, 0, fmt.Errorf("%s login: no codec", prog)
	}
	ps := s.progs[prog]
	var cleanup func()
	defer func() {
		if cleanup != nil {
			go cleanup()
		}
	}()
	ps.mu.Lock()
	defer ps.mu.Unlock()
	cur, signIn, cleanup, err = s.loginLocked(prog, ps)
	return cur, signIn, err
}

// loginLocked is login with ps.mu held. Any returned cleanup hook must run
// after ps.mu is unlocked.
func (s *LoginService) loginLocked(prog string, ps *progState) (cur []byte, signIn int, cleanup func(), err error) {
	codec, spec := loginCodecs[prog], loginSpecs[prog]
	st := s.readState(prog)
	if ps.pending != nil {
		// A renewal gave a new login that is not on disk yet. Write it first.
		// Until then, make no renewal: the old token is dead.
		if err := s.writeCur(prog, ps.pending); err != nil {
			s.logOnce(prog+"/store", "cannot write the new login to the store")
			return ps.pending, ps.signIns, nil, nil
		}
		cleanup = ps.pendingDone
		ps.pending, ps.pendingDone = nil, nil
		st.LastError = ""
		if err := s.writeState(prog, st); err != nil {
			log.Printf("login %s: cannot write the state file: %v", prog, err)
		}
		s.clearLog(prog + "/store")
	}
	cur = s.readCur(prog)
	if err := s.seed(prog, ps, codec, spec, &cur, &st); err != nil {
		return nil, 0, cleanup, err
	}
	if len(cur) == 0 {
		return nil, 0, cleanup, s.missingErr(spec)
	}
	if st.Status == statusEnded {
		return nil, 0, cleanup, endedErr(spec)
	}
	return cur, ps.signIns, cleanup, nil
}

// serve checks the expiry of a login and gives its access login. A login with
// status ok that has expired had a temporary renewal failure: do not return
// ErrLoginEnded.
func (s *LoginService) serve(codec loginCodec, spec loginSpec, cur []byte) ([]byte, error) {
	exp, err := codec.Expiry(cur)
	if err != nil {
		return nil, fmt.Errorf("%s login: current login is not usable: %w", spec.Program, err)
	}
	if !exp.After(s.now()) {
		return nil, fmt.Errorf("%s: the renewal failed; the broker tries again", spec.Program)
	}
	return codec.Access(cur)
}

// seed takes the owner login from the secrets dir when it is new. ps.mu is held.
func (s *LoginService) seed(prog string, ps *progState, codec loginCodec, spec loginSpec, cur *[]byte, st *loginState) error {
	secret, err := os.ReadFile(filepath.Join(s.SecretsDir, spec.Secret))
	if err != nil || len(bytes.TrimSpace(secret)) == 0 {
		return nil
	}
	sum := sha256.Sum256(secret)
	hash := hex.EncodeToString(sum[:])
	old, _ := os.ReadFile(s.path(prog, ".seed.sha256"))
	if strings.TrimSpace(string(old)) == hash {
		return nil
	}
	if err := codec.Validate(secret); err != nil {
		s.logOnce(prog+"/seed", "the secret file is not a valid login, keeping the current login: "+err.Error())
		return nil
	}
	if err := s.writeCur(prog, secret); err != nil {
		return fmt.Errorf("%s login: cannot write the store: %w", prog, err)
	}
	st.Status, st.LastError = statusOK, ""
	if err := s.writeState(prog, *st); err != nil {
		return fmt.Errorf("%s login: cannot write the store: %w", prog, err)
	}
	// The seed value goes last. It is the commit marker: until it is there,
	// the next Access seeds again.
	if err := s.writeFile(s.path(prog, ".seed.sha256"), []byte(hash+"\n")); err != nil {
		return fmt.Errorf("%s login: cannot write the store: %w", prog, err)
	}
	s.clearLog(prog + "/seed")
	s.clearLog(prog + "/refresh")
	ps.fails, ps.lastTry, ps.wait = 0, time.Time{}, time.Time{}
	ps.signIns++
	*cur = secret
	return nil
}

// renew renews the login of prog when that is due. One renewal of prog runs at
// a time in the background so a caller cancel unblocks promptly while the
// renewal still stores its new login. Sandbox deletion runs only after a good
// store write, and outside the lock.
func (s *LoginService) renew(ctx context.Context, prog string) error {
	ps := s.progs[prog]
	if ps == nil || s.Renew == nil {
		return nil
	}
	codec := loginCodecs[prog]
	if codec == nil || loginSpecs[prog].Program == "" {
		return nil
	}
	var cleanup func()
	defer func() {
		if cleanup != nil {
			go cleanup()
		}
	}()

	ps.mu.Lock()
	ch := ps.inFlight
	if ch == nil {
		// Read the current login under the same lock that checks inFlight so a
		// concurrent caller can never start a second renewal with a spent token.
		cur, signIn, pendingClean, err := s.loginLocked(prog, ps)
		cleanup = pendingClean
		if err != nil || ps.pending != nil {
			ps.mu.Unlock()
			return nil
		}
		now := s.now()
		due, dueErr := codec.Due(cur, now)
		if dueErr != nil || !due {
			ps.mu.Unlock()
			return nil
		}
		waitUntil := ps.wait
		if exp, expErr := codec.Expiry(cur); expErr == nil && !exp.After(now) && !ps.lastTry.IsZero() {
			if capWait := ps.lastTry.Add(expiredRenewWait); capWait.Before(waitUntil) {
				waitUntil = capWait
			}
		}
		if now.Before(waitUntil) {
			ps.mu.Unlock()
			return nil
		}
		ch = make(chan struct{})
		ps.inFlight = ch
		ps.mu.Unlock()
		go s.runRenew(ctx, prog, ps, codec, cur, signIn, ch)
	} else {
		ps.mu.Unlock()
	}

	select {
	case <-ch:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *LoginService) runRenew(ctx context.Context, prog string, ps *progState, codec loginCodec, cur []byte, signIn int, ch chan struct{}) {
	var cleanup func()
	defer func() {
		ps.mu.Lock()
		if ps.inFlight == ch {
			ps.inFlight = nil
		}
		close(ch)
		ps.mu.Unlock()
		if cleanup != nil {
			cleanup()
		}
	}()
	// A cancel of the caller (for example a run start request that ends) must
	// not drop the result: the provider can have taken the old token already.
	// ps.mu is free in this time, so other runs get the login that is there.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), renewTime)
	next, done, err := s.Renew(rctx, prog, cur)
	cancel()
	if err == nil {
		if e := newerLogin(codec, cur, next); e != nil {
			err = fmt.Errorf("the renewal gave no usable login: %w", e)
			cleanup = done
			done = nil
		}
	}

	ps.mu.Lock()
	if ps.signIns != signIn {
		log.Printf("login %s: the owner signed in during the renewal; the new sign-in stays", prog)
		if done != nil {
			cleanup = done
		}
		ps.mu.Unlock()
		return
	}
	st := s.readState(prog)
	now := s.now()
	if err != nil {
		ps.fails++
		ps.lastTry = now
		ps.wait = now.Add(min(time.Minute<<min(ps.fails-1, 10), maxRenewWait))
		s.fail(prog, &st, errors.Is(err, ErrLoginEnded), err.Error())
		ps.mu.Unlock()
		return
	}
	ps.fails, ps.lastTry, ps.wait = 0, time.Time{}, time.Time{}
	ps.signIns++
	st.Status, st.LastError, st.LastRefresh = statusOK, "", now.UTC().Format(time.RFC3339)
	if end, err := codec.Expiry(next); err == nil && !end.After(now) {
		// Renew it again, but not at once: a wrong clock must not make a loop.
		ps.lastTry, ps.wait = now, now.Add(expiredRenewWait)
		st.LastError = "the new login has expired already; the broker renews it again"
		s.logOnce(prog+"/refresh", st.LastError)
	}
	if err := s.writeCur(prog, next); err != nil {
		// Keep the new login and cleanup hook in memory. The old refresh token
		// is dead, so the sandbox stays as a backup until the store write works.
		ps.pending = next
		ps.pendingDone = done
		st.LastError = "cannot write the new login to the store"
		s.logOnce(prog+"/store", st.LastError)
	} else {
		cleanup = done
	}
	if err := s.writeState(prog, st); err != nil {
		log.Printf("login %s: cannot write the state file: %v", prog, err)
	}
	pending := ps.pending != nil
	ps.mu.Unlock()
	if !pending {
		s.clearLog(prog + "/refresh")
		if s.OnRenewed != nil {
			s.OnRenewed()
		}
		if s.afterStore != nil {
			s.afterStore()
		}
	}
}

// Install makes login the current login of prog, after a sign-in on the
// broker page. It clears an ended state and a pending login. It sets the
// seed value to the SHA-256 of the secret file that is there now, so that
// file does not replace the new login; a new secret file (other SHA-256)
// still replaces it.
func (s *LoginService) Install(prog string, login []byte) error {
	if !s.Manages(prog) {
		return fmt.Errorf("%s login is not managed by the login service", prog)
	}
	codec := loginCodecs[prog]
	if codec == nil {
		return fmt.Errorf("%s login: no codec", prog)
	}
	if err := codec.Validate(login); err != nil {
		return fmt.Errorf("not a valid %s login: %w", prog, err)
	}
	ps := s.progs[prog]
	var cleanup func()
	defer func() {
		if cleanup != nil {
			go cleanup()
		}
	}()
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if err := s.writeCur(prog, login); err != nil {
		return err
	}
	cleanup = ps.pendingDone
	ps.pending, ps.pendingDone, ps.fails, ps.lastTry, ps.wait = nil, nil, 0, time.Time{}, time.Time{}
	ps.signIns++
	if secret, err := os.ReadFile(filepath.Join(s.SecretsDir, loginSpecs[prog].Secret)); err == nil && len(bytes.TrimSpace(secret)) > 0 {
		sum := sha256.Sum256(secret)
		if err := s.writeFile(s.path(prog, ".seed.sha256"), []byte(hex.EncodeToString(sum[:])+"\n")); err != nil {
			return err
		}
	}
	st := s.readState(prog)
	st.Status, st.LastError, st.LastRefresh = statusOK, "", s.now().UTC().Format(time.RFC3339)
	if err := s.writeState(prog, st); err != nil {
		return err
	}
	s.clearLog(prog + "/refresh")
	s.clearLog(prog + "/store")
	return nil
}

// fail records a failed renewal. ended makes the state sticky.
func (s *LoginService) fail(prog string, st *loginState, ended bool, text string) {
	st.LastError = text
	if ended {
		st.Status = statusEnded
	}
	if err := s.writeState(prog, *st); err != nil {
		log.Printf("login %s: cannot write the state file: %v", prog, err)
	}
	if ended {
		text = "login ended: " + text
	}
	s.logOnce(prog+"/refresh", text)
}

// Current returns the access login with no seed check and no network.
func (s *LoginService) Current(prog string) ([]byte, bool) {
	codec := loginCodecs[prog]
	if !s.Manages(prog) || codec == nil {
		return nil, false
	}
	ps := s.progs[prog]
	ps.mu.Lock()
	if st := s.readState(prog); st.Status == statusEnded {
		ps.mu.Unlock()
		return nil, false
	}
	cur := ps.pending
	if len(cur) == 0 {
		cur = s.readCur(prog)
	}
	ps.mu.Unlock()
	if len(cur) == 0 {
		return nil, false
	}
	access, err := codec.Access(cur)
	if err != nil {
		return nil, false
	}
	return access, true
}

// Tick renews each managed login that is due, all at the same time, and logs
// the errors.
func (s *LoginService) Tick(ctx context.Context) {
	var wg sync.WaitGroup
	for p := range s.Managed {
		wg.Go(func() {
			if err := s.renew(ctx, p); err != nil {
				return
			}
			if _, err := s.Access(ctx, p); err != nil {
				s.logOnce(p+"/access", err.Error())
			} else {
				s.clearLog(p + "/access")
			}
		})
	}
	wg.Wait()
}

// logOnce logs when the text changes, then at most once an hour. The key is
// the program and the source of the text, so two sources do not reset each other.
func (s *LoginService) logOnce(key, text string) {
	now := s.now()
	s.logMu.Lock()
	prev, ok := s.seen[key]
	if ok && prev.text == text && now.Sub(prev.at) < logRepeat {
		s.logMu.Unlock()
		return
	}
	s.seen[key] = logSeen{text, now}
	s.logMu.Unlock()
	log.Printf("login %s: %s", key, text)
}

// ImportSeeds copies any valid managed login hand files (codex_auth.json,
// grok_auth.json) from SecretsDir into the secret store right away.
func (s *LoginService) ImportSeeds() {
	if s == nil {
		return
	}
	for prog := range s.Managed {
		ps := s.progs[prog]
		codec, spec := loginCodecs[prog], loginSpecs[prog]
		if ps == nil || codec == nil || spec.Program == "" {
			continue
		}
		ps.mu.Lock()
		st := s.readState(prog)
		cur := s.readCur(prog)
		_ = s.seed(prog, ps, codec, spec, &cur, &st)
		ps.mu.Unlock()
	}
}

// SeededHandFiles returns the filenames in SecretsDir (e.g. codex_auth.json,
// grok_auth.json) whose content is already verified in the secret store and
// can be deleted from disk.
func (s *LoginService) SeededHandFiles() []string {
	if s == nil || s.SecretsDir == "" || s.Store == nil {
		return nil
	}
	var out []string
	for prog := range s.Managed {
		spec := loginSpecs[prog]
		if spec.Secret == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.SecretsDir, spec.Secret))
		if err != nil || len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		sum := sha256.Sum256(raw)
		hash := hex.EncodeToString(sum[:])
		old, err := os.ReadFile(s.path(prog, ".seed.sha256"))
		if err != nil || strings.TrimSpace(string(old)) != hash {
			continue
		}
		if cur, err := s.Store.Read(signInSecret(prog)); err == nil && len(bytes.TrimSpace(cur)) > 0 {
			out = append(out, spec.Secret)
		}
	}
	slices.Sort(out)
	return out
}

// Reset removes per-program login state and seed markers when the owner
// empties the secret store.
func (s *LoginService) Reset() {
	if s == nil {
		return
	}
	for prog, ps := range s.progs {
		ps.mu.Lock()
		ps.pending, ps.pendingDone = nil, nil
		ps.fails, ps.lastTry, ps.wait = 0, time.Time{}, time.Time{}
		ps.signIns++
		_ = os.Remove(s.path(prog, ".state"))
		_ = os.Remove(s.path(prog, ".seed.sha256"))
		ps.mu.Unlock()
	}
}

// LogOnce is logOnce for callers outside the service (the sync loop).
func (s *LoginService) LogOnce(key, text string) { s.logOnce(key, text) }

// ClearLog forgets the last text of key, so the next text is logged.
func (s *LoginService) ClearLog(key string) { s.clearLog(key) }

func (s *LoginService) clearLog(key string) {
	s.logMu.Lock()
	delete(s.seen, key)
	s.logMu.Unlock()
}

func (s *LoginService) readState(prog string) loginState {
	st := loginState{Status: statusOK}
	if b, err := os.ReadFile(s.path(prog, ".state")); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	if st.Status != statusEnded {
		st.Status = statusOK
	}
	return st
}

func (s *LoginService) writeState(prog string, st loginState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return s.writeFile(s.path(prog, ".state"), b)
}

// writeFile writes a file with mode 600: temp file in the same dir, sync, rename.
func (s *LoginService) writeFile(dst string, data []byte) error {
	if s.writeHook != nil {
		if err := s.writeHook(dst); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, dst); err != nil {
		return err
	}
	ok = true
	if d, err := os.Open(s.Dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}
