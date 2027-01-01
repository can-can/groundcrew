package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

const (
	rnCodexFile = loginBoxHome + "/.codex/auth.json"
	rnGrokFile  = loginBoxHome + "/.grok/auth.json"
)

// rnLogins gives a login of prog that is due, and the same login after a renewal.
func rnLogins(t *testing.T, prog string) (old, renewed []byte) {
	t.Helper()
	if prog == wire.ProgramCodex {
		return lcCodexLogin(t, lcNow.Add(-8*24*time.Hour), lcNow.Add(5*time.Hour), nil),
			lcCodexLogin(t, lcNow, lcNow.Add(240*time.Hour), func(_, tk map[string]any) { tk["refresh_token"] = "new-codex-refresh" })
	}
	grok := func(k, refresh string, end time.Duration) []byte {
		return lcGrokLogin(t, func(o map[string]any) {
			o["key"], o["refresh_token"], o["expires_at"] = k, refresh, lcNow.Add(end).Format(time.RFC3339Nano)
		})
	}
	return grok(lcGrokKey, lcGrokRefresh, 10*time.Minute), grok("new-grok-key", "new-grok-refresh", 6*time.Hour)
}

// rnTime limits a renewal of a test: a program that waits for the broker makes
// the test fail, and not hang.
func rnTime(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// rnProgram plays an official program: it answers the requests of the broker
// with the lines of answers. After the first request, it writes its login file.
func rnProgram(f **siFix, file string, login []byte, answers ...string) func(c *ws.Conn) {
	return func(c *ws.Conn) {
		for i, a := range answers {
			if rpcLine(c).Method == "" {
				return
			}
			if i == 0 && login != nil {
				(*f).boxes.mu.Lock()
				(*f).boxes.files[file] = login
				(*f).boxes.mu.Unlock()
			}
			siOut(c, wire.Stdout, a+"\n")
		}
		untilInputEnd(c)
	}
}

const (
	rnCodexOK      = `{"id":2,"result":{"account":{"type":"chatgpt","email":"owner@example.com"},"requiresOpenaiAuth":true}}`
	rnCodexRefused = `{"id":2,"result":{"account":null,"requiresOpenaiAuth":true}}`
	rnCodexDown    = `{"id":2,"error":{"code":-32603,"message":"workspace routing discovery failed"}}`
	rnHello        = `{"id":1,"result":{}}`
	rnGrokHello    = `{"jsonrpc":"2.0","id":1,"result":{"authMethods":[{"id":"cached_token"},{"id":"browser"}]}}`
	rnGrokRefused  = `{"jsonrpc":"2.0","id":1,"result":{"authMethods":[{"id":"browser"}]}}`
)

func newRnFix(t *testing.T, script func(c *ws.Conn)) *siFix {
	t.Helper()
	f := newSiFix(t, script)
	f.s.M.renewNow = func() time.Time { return lcNow }
	return f
}

// The official program renews its login in a sandbox for this one renewal. The
// sandbox gets the login and nothing else, and it can reach only the hosts of
// the provider.
func TestRenewLogin(t *testing.T) {
	for _, tc := range []struct {
		prog, file, command string
		answers             []string
		hosts               []string
	}{
		{wire.ProgramCodex, rnCodexFile, "exec codex app-server", []string{rnHello, rnCodexOK}, []string{"auth.openai.com", "api.openai.com", "chatgpt.com"}},
		{wire.ProgramGrok, rnGrokFile, "export GROK_AUTH_EARLY_INVALIDATION_SECS=3600; exec grok --no-auto-update agent stdio", []string{rnGrokHello},
			[]string{"auth.x.ai", "api.x.ai", "cli-chat-proxy.grok.com"}},
	} {
		t.Run(tc.prog, func(t *testing.T) {
			old, renewed := rnLogins(t, tc.prog)
			var f *siFix
			f = newRnFix(t, rnProgram(&f, tc.file, renewed, tc.answers...))
			got, done, err := f.s.M.RenewLogin(rnTime(t), tc.prog, old)
			if err != nil || !bytes.Equal(got, renewed) || done == nil {
				t.Fatalf("login %q, done %t, error %v", got, done != nil, err)
			}
			if c, d := f.boxes.counts(); c != 1 || d != 0 {
				t.Fatalf("before done: creates %d, deletes %d; want 1 and 0", c, d)
			}
			done()
			f.oneSandbox()
			spec := f.boxes.creates[0]
			if len(spec.Volumes) != 0 || len(spec.Env) != 0 || spec.Image != "img:1" || spec.Metadata[MetaRenew] != tc.prog || spec.Metadata[MetaRenewOf] != loginDigest(old) || spec.Metadata[MetaSignIn] != "" || spec.Metadata[MetaInstance] != "main" {
				t.Fatalf("spec %+v", spec)
			}
			var hosts []string
			for _, r := range spec.NetworkPolicy.Egress {
				hosts = append(hosts, r.Target)
			}
			if spec.NetworkPolicy.DefaultAction != "deny" || !slices.Equal(hosts, tc.hosts) {
				t.Fatalf("policy %s %v", spec.NetworkPolicy.DefaultAction, hosts)
			}
			if len(f.boxes.uploads) != 1 || f.boxes.uploads[0].path != tc.file || f.boxes.uploads[0].data != string(old) || f.boxes.uploads[0].mode != 0o600 {
				t.Fatalf("uploads: %d", len(f.boxes.uploads))
			}
			f.seen.mu.Lock()
			query, cmd := f.seen.query, f.seen.ptyBody["command"]
			f.seen.mu.Unlock()
			if !strings.Contains(query, "pty=0") || !strings.HasSuffix(cmd, tc.command) || !strings.Contains(cmd, "export DISABLE_TELEMETRY='1'; ") {
				t.Fatalf("query %q, command %q", query, cmd)
			}
			for _, secret := range append(lsAllTokens, "owner@example.com") {
				if strings.Contains(f.logs.String(), secret) {
					t.Fatalf("the log has a secret:\n%s", f.logs.String())
				}
			}
		})
	}
}

// The login file tells if the renewal worked. The answers of the program tell
// only if the provider refused the login.
func TestRenewLoginResults(t *testing.T) {
	oldCodex, newCodex := rnLogins(t, wire.ProgramCodex)
	oldGrok, _ := rnLogins(t, wire.ProgramGrok)
	for name, tc := range map[string]struct {
		prog, file   string
		old, written []byte
		answers      []string
		ended        bool
		want         []byte
	}{
		"codex: renewed, and then an error":        {wire.ProgramCodex, rnCodexFile, oldCodex, newCodex, []string{rnHello, rnCodexDown}, false, newCodex},
		"codex: the provider refused":              {wire.ProgramCodex, rnCodexFile, oldCodex, oldCodex, []string{rnHello, rnCodexRefused}, true, nil},
		"codex: no connection":                     {wire.ProgramCodex, rnCodexFile, oldCodex, oldCodex, []string{rnHello, rnCodexDown}, false, nil},
		"codex: the program knows no such request": {wire.ProgramCodex, rnCodexFile, oldCodex, oldCodex, []string{rnHello, `{"id":2,"error":{"code":-32601}}`}, false, nil},
		"grok: the provider refused":               {wire.ProgramGrok, rnGrokFile, oldGrok, []byte("{}"), []string{rnGrokRefused}, true, nil},
		"grok: no connection":                      {wire.ProgramGrok, rnGrokFile, oldGrok, oldGrok, []string{rnGrokHello}, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var f *siFix
			f = newRnFix(t, rnProgram(&f, tc.file, tc.written, tc.answers...))
			got, done, err := f.s.M.RenewLogin(rnTime(t), tc.prog, tc.old)
			if !bytes.Equal(got, tc.want) || (err == nil) != (tc.want != nil) || (done != nil) != (tc.want != nil) || errors.Is(err, ErrLoginEnded) != tc.ended {
				t.Fatalf("login %q, done %t, error %v", got, done != nil, err)
			}
			if done != nil {
				done()
			}
			f.oneSandbox()
			if err != nil {
				lcNoSecret(t, err, lsAllTokens...)
			}
		})
	}
}

// rnBox is a sandbox of a renewal that a broker left.
func rnBox(id, prog, instance string, age time.Duration) SandboxInfo {
	k := key.SignInKey(prog)
	kj, _ := json.Marshal(k)
	meta := map[string]string{MetaKey: k.ID(), MetaInstance: instance, MetaRenew: prog}
	PutMeta(meta, MetaKeyJSON, kj)
	return SandboxInfo{ID: id, State: "Running", Metadata: meta, CreatedAt: lcNow.Add(-age)}
}

// A refresh token works once. When the broker stops during a renewal (each
// update does this), the new login is only in the sandbox. The next broker
// takes it from there, and does not send the old token again.
func TestRenewLoginAfterABrokerStop(t *testing.T) {
	old, renewed := rnLogins(t, wire.ProgramGrok)
	expired := lcGrokLogin(t, func(o map[string]any) {
		o["key"], o["refresh_token"] = "new-grok-key", "new-grok-refresh"
		o["expires_at"] = lcNow.Add(-time.Hour).Format(time.RFC3339Nano)
	})
	for name, tc := range map[string]struct {
		box     SandboxInfo
		file    []byte
		want    []byte // nil: an error, and the broker tries again later
		creates int
		deletes string
	}{
		"the program renewed it":           {rnBox("left", "grok", "main", 10*time.Second), renewed, renewed, 0, "left"},
		"the new login expired since then": {rnBox("left", "grok", "main", 8*time.Hour), expired, expired, 0, "left"},
		"the program can still run":        {rnBox("left", "grok", "main", 10*time.Second), old, nil, 0, ""},
		"the program did not renew it":     {rnBox("left", "grok", "main", 6*time.Minute), old, renewed, 1, "left,sb-1"},
		"no file for a short time":         {rnBox("left", "grok", "main", 2*time.Minute), nil, nil, 0, ""},
		"a renewal of a different program": {rnBox("left", "codex", "main", 6*time.Minute), old, renewed, 1, "sb-1"},
		"a renewal of a different broker":  {rnBox("left", "grok", "smoke", 6*time.Minute), old, renewed, 1, "sb-1"},
	} {
		t.Run(name, func(t *testing.T) {
			var f *siFix
			f = newRnFix(t, rnProgram(&f, rnGrokFile, renewed, rnGrokHello))
			f.boxes.list = []SandboxInfo{tc.box}
			if tc.file != nil {
				f.boxes.files[rnGrokFile] = tc.file
			}
			got, done, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old)
			if !bytes.Equal(got, tc.want) || (err == nil) != (tc.want != nil) || (done != nil) != (tc.want != nil) || errors.Is(err, ErrLoginEnded) {
				t.Fatalf("login %q, done %t, error %v", got, done != nil, err)
			}
			if done != nil {
				done()
			}
			if c, _ := f.boxes.counts(); c != tc.creates || strings.Join(f.boxes.deletes, ",") != tc.deletes {
				t.Fatalf("creates %d, deletes %v; want %d, %s", c, f.boxes.deletes, tc.creates, tc.deletes)
			}
		})
	}
}

// When the broker cannot read the login file after the renewal, the sandbox
// has the only copy of the new login. It stays, and the next try reads it.
func TestRenewLoginKeepsTheSandboxWithTheOnlyCopy(t *testing.T) {
	old, _ := rnLogins(t, wire.ProgramCodex)
	var f *siFix
	f = newRnFix(t, rnProgram(&f, rnCodexFile, nil, rnHello, rnCodexOK))
	if _, _, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramCodex, old); err == nil || errors.Is(err, ErrLoginEnded) {
		t.Fatalf("error %v", err)
	}
	if c, d := f.boxes.counts(); c != 1 || d != 0 {
		t.Fatalf("creates %d, deletes %d; want 1 and 0", c, d)
	}
}

// The time limit of a renewal ends the program. The file can have the new login.
func TestRenewLoginTimeLimit(t *testing.T) {
	old, renewed := rnLogins(t, wire.ProgramCodex)
	var f *siFix
	f = newRnFix(t, func(c *ws.Conn) {
		rpcLine(c)
		f.boxes.mu.Lock()
		f.boxes.files[rnCodexFile] = renewed
		f.boxes.mu.Unlock()
		for { // no answer; it ends at the SIGTERM
			mt, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			if mt == ws.TextMessage && strings.Contains(string(b), "SIGTERM") {
				siExit(c, 143)
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	got, done, err := f.s.M.RenewLogin(ctx, wire.ProgramCodex, old)
	if err != nil || !bytes.Equal(got, renewed) || done == nil {
		t.Fatalf("login %q, done %t, error %v", got, done != nil, err)
	}
	done()
	f.oneSandbox()
}

// The clean-up of the sign-in sandboxes deletes the sandbox of a renewal only
// when it is old: a new one can have the only copy of a login. A rebuild of
// the key table does not adopt it.
func TestCleanUpOfRenewSandboxes(t *testing.T) {
	f := newRnFix(t, func(*ws.Conn) {})
	f.boxes.list = []SandboxInfo{rnBox("new", "grok", "main", 29*time.Minute), rnBox("old", "grok", "main", 31*time.Minute), rnBox("other", "grok", "smoke", time.Hour)}
	must(t, f.s.M.Rebuild(t.Context()))
	if len(f.s.M.keys) != 0 {
		t.Fatalf("Rebuild adopted %v", f.s.M.keys)
	}
	must(t, f.s.M.DeleteSignInSandboxes(t.Context(), nil))
	if got := strings.Join(f.boxes.deletes, ","); got != "old" {
		t.Fatalf("deleted %q", got)
	}
}

// F1: The broker writes the new login to the store before it deletes the
// renewal sandbox, so a stop during the delete or a failed write never loses
// the refresh token.
func TestRenewLoginStoresBeforeDelete(t *testing.T) {
	old, renewed := rnLogins(t, wire.ProgramGrok)
	var f *siFix
	f = newRnFix(t, rnProgram(&f, rnGrokFile, renewed, rnGrokHello))
	f.logins.Renew = f.s.M.RenewLogin
	must(t, f.logins.Install(wire.ProgramGrok, old))
	failWrite := true
	deletedBeforeWrite := false
	f.logins.writeHook = func(dst string) error {
		if strings.HasSuffix(dst, ".json") {
			if _, d := f.boxes.counts(); d != 0 {
				deletedBeforeWrite = true
			}
			if failWrite {
				return errors.New("disk full")
			}
		}
		return nil
	}
	f.logins.Tick(rnTime(t))
	if deletedBeforeWrite {
		t.Fatal("sandbox deleted before the store write")
	}
	if _, d := f.boxes.counts(); d != 0 {
		t.Fatalf("sandbox deleted after failed store write: deletes=%d", d)
	}
	failWrite = false
	if _, err := f.logins.Access(rnTime(t), wire.ProgramGrok); err != nil {
		t.Fatal(err)
	}
	f.wait("sandbox delete after store write", func() bool {
		_, d := f.boxes.counts()
		return d == 1
	})
}

// F2: A Grok login without user_id or create_time gets them from its token
// before upload, and Grok is marked ended only when the program also took the
// login out of its file.
func TestRenewLoginGrokIdentityAndRefusal(t *testing.T) {
	tok := jwtWith(map[string]any{"sub": "user-7", "iat": 1796802425, "exp": lcNow.Add(10 * time.Minute).Unix()})
	old := lcGrokLogin(t, func(o map[string]any) {
		o["key"] = tok
		o["expires_at"] = lcNow.Add(10 * time.Minute).Format(time.RFC3339Nano)
	})
	_, renewed := rnLogins(t, wire.ProgramGrok)
	t.Run("fills identity before upload", func(t *testing.T) {
		var f *siFix
		f = newRnFix(t, rnProgram(&f, rnGrokFile, renewed, rnGrokHello))
		_, done, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old)
		if err != nil {
			t.Fatal(err)
		}
		done()
		var top map[string]map[string]any
		must(t, json.Unmarshal([]byte(f.boxes.uploads[0].data), &top))
		o := top[lcGrokScope]
		if o["user_id"] != "user-7" || o["create_time"] != time.Unix(1796802425, 0).UTC().Format(time.RFC3339) || o["refresh_token"] != lcGrokRefresh {
			t.Fatalf("uploaded login missing fields: %+v", o)
		}
	})
	t.Run("not ended when file still holds valid login", func(t *testing.T) {
		var f *siFix
		f = newRnFix(t, rnProgram(&f, rnGrokFile, old, rnGrokRefused))
		_, _, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old)
		if err == nil || errors.Is(err, ErrLoginEnded) {
			t.Fatalf("want temporary error, got %v", err)
		}
	})
}

// F3: Do not delete a renewal sandbox when the program may still be renewing
// (dropped WebSocket without exit, failed session start, or slow create).
func TestRenewLoginKeepsSandboxWhenProgramMayStillRun(t *testing.T) {
	old, renewed := rnLogins(t, wire.ProgramCodex)
	t.Run("connection closes without exit", func(t *testing.T) {
		var f *siFix
		f = newRnFix(t, func(c *ws.Conn) {
			rpcLine(c)
			f.boxes.mu.Lock()
			f.boxes.files[rnCodexFile] = old
			f.boxes.mu.Unlock()
			c.Close() // connection drops while program can still renew
		})
		if _, _, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramCodex, old); err == nil || errors.Is(err, ErrLoginEnded) {
			t.Fatalf("err = %v", err)
		}
		if c, d := f.boxes.counts(); c != 1 || d != 0 {
			t.Fatalf("creates %d, deletes %d; want 1 and 0", c, d)
		}
	})
	t.Run("startSession fails", func(t *testing.T) {
		f := newRnFix(t, func(*ws.Conn) {})
		f.boxes.address = func() error { return errors.New("execd busy") }
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		if _, _, err := f.s.M.RenewLogin(ctx, wire.ProgramCodex, old); err == nil {
			t.Fatal("want error")
		}
		if c, d := f.boxes.counts(); c != 1 || d != 0 {
			t.Fatalf("creates %d, deletes %d; want 1 and 0", c, d)
		}
	})
	t.Run("slow create kept for 5 minutes", func(t *testing.T) {
		var f *siFix
		f = newRnFix(t, rnProgram(&f, rnCodexFile, renewed, rnHello, rnCodexOK))
		f.boxes.list = []SandboxInfo{rnBox("left", wire.ProgramCodex, "main", 3*time.Minute)}
		f.boxes.files[rnCodexFile] = old
		if _, _, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramCodex, old); err == nil {
			t.Fatal("want wait error")
		}
		if c, d := f.boxes.counts(); c != 0 || d != 0 {
			t.Fatalf("creates %d, deletes %d; want 0 and 0", c, d)
		}
	})
	t.Run("upload fails deletes sandbox", func(t *testing.T) {
		f := newRnFix(t, func(*ws.Conn) {})
		f.boxes.uploadErr = errors.New("upload failed")
		if _, _, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramCodex, old); err == nil {
			t.Fatal("want error")
		}
		f.oneSandbox()
	})
}

// F4: Sweep keeps an unread renewal sandbox older than 30 minutes while the
// stored login is due, and leftRenewal counts renewLost from the first failed
// read instead of sandbox creation.
func TestRenewLoginUnreadOldSandboxAndFirstMiss(t *testing.T) {
	old, renewed := rnLogins(t, wire.ProgramGrok)
	t.Run("sweep keeps old renewal sandbox while login is due", func(t *testing.T) {
		f := newRnFix(t, func(*ws.Conn) {})
		f.s.M.Logins = f.logins
		must(t, f.logins.Install(wire.ProgramGrok, old))
		f.boxes.list = []SandboxInfo{rnBox("unread", wire.ProgramGrok, "main", 45*time.Minute)}
		must(t, f.s.M.DeleteSignInSandboxes(t.Context(), nil))
		if len(f.boxes.deletes) != 0 {
			t.Fatalf("deleted unread renewal sandbox of due login: %v", f.boxes.deletes)
		}
		fresh := lcGrokLogin(t, func(o map[string]any) {
			o["key"], o["refresh_token"] = "fresh-key", "fresh-refresh"
			o["expires_at"] = lcNow.Add(5 * time.Hour).Format(time.RFC3339Nano)
		})
		must(t, f.logins.Install(wire.ProgramGrok, fresh))
		must(t, f.s.M.DeleteSignInSandboxes(t.Context(), nil))
		if strings.Join(f.boxes.deletes, ",") != "unread" {
			t.Fatalf("did not delete old sandbox after fresh sign-in: %v", f.boxes.deletes)
		}
	})
	t.Run("miss counts from first failed read", func(t *testing.T) {
		var f *siFix
		f = newRnFix(t, rnProgram(&f, rnGrokFile, renewed, rnGrokHello))
		now := lcNow
		f.s.M.renewNow = func() time.Time { return now }
		f.boxes.list = []SandboxInfo{rnBox("left", wire.ProgramGrok, "main", 20*time.Minute)}
		f.boxes.downloadErr = errors.New("execd temporarily down")
		if _, _, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old); err == nil {
			t.Fatal("want error")
		}
		if c, d := f.boxes.counts(); c != 0 || d != 0 {
			t.Fatalf("first miss: creates %d, deletes %d; want 0 and 0", c, d)
		}
		now = now.Add(9 * time.Minute)
		if _, _, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old); err == nil {
			t.Fatal("want error at 9m")
		}
		if c, d := f.boxes.counts(); c != 0 || d != 0 {
			t.Fatalf("at 9m: creates %d, deletes %d; want 0 and 0", c, d)
		}
		now = now.Add(2 * time.Minute) // 11m since first miss -> delete and renew
		f.boxes.downloadErr = nil
		got, done, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old)
		if err != nil || !bytes.Equal(got, renewed) || done == nil {
			t.Fatalf("at 11m: got %q, done %t, err %v", got, done != nil, err)
		}
		done()
		if strings.Join(f.boxes.deletes, ",") != "left,sb-1" {
			t.Fatalf("deletes %v", f.boxes.deletes)
		}
	})
}

// F7: Provider error text in renewal answers does not reach the log.
func TestRenewLoginLogHasNoProviderText(t *testing.T) {
	old, _ := rnLogins(t, wire.ProgramCodex)
	var f *siFix
	f = newRnFix(t, rnProgram(&f, rnCodexFile, old, rnHello, `{"id":2,"error":{"code":-32603,"message":"owner@example.com account locked","data":"acct-99"}}`))
	if _, _, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramCodex, old); err == nil {
		t.Fatal("want error")
	}
	s := f.logs.String()
	if !strings.Contains(s, "error -32603") || strings.Contains(s, "owner@example.com") || strings.Contains(s, "acct-99") {
		t.Fatalf("log:\n%s", s)
	}
}

// F9: A left renewal sandbox from an older login is deleted and never replaces
// a newer sign-in.
func TestRenewLoginIgnoresSandboxOfOlderLogin(t *testing.T) {
	old1, renewed1 := rnLogins(t, wire.ProgramGrok)
	old2 := lcGrokLogin(t, func(o map[string]any) {
		o["key"], o["refresh_token"] = "acct2-key", "acct2-refresh"
		o["expires_at"] = lcNow.Add(10 * time.Minute).Format(time.RFC3339Nano)
	})
	renewed2 := lcGrokLogin(t, func(o map[string]any) {
		o["key"], o["refresh_token"] = "acct2-new-key", "acct2-new-refresh"
		o["expires_at"] = lcNow.Add(6 * time.Hour).Format(time.RFC3339Nano)
	})
	var f *siFix
	f = newRnFix(t, rnProgram(&f, rnGrokFile, renewed2, rnGrokHello))
	box := rnBox("from-old1", wire.ProgramGrok, "main", 10*time.Second)
	box.Metadata[MetaRenewOf] = loginDigest(old1)
	f.boxes.list = []SandboxInfo{box}
	f.boxes.files[rnGrokFile] = renewed1
	got, done, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old2)
	if err != nil || !bytes.Equal(got, renewed2) || done == nil {
		t.Fatalf("got %q, done %t, err %v; want renewed2", got, done != nil, err)
	}
	done()
	if strings.Join(f.boxes.deletes, ",") != "from-old1,sb-1" {
		t.Fatalf("deletes %v", f.boxes.deletes)
	}
}

// F11: A left renewal sandbox in state Failed is deleted at once instead of
// blocking renewals for 10 minutes.
func TestRenewLoginDeletesFailedSandbox(t *testing.T) {
	old, renewed := rnLogins(t, wire.ProgramGrok)
	var f *siFix
	f = newRnFix(t, rnProgram(&f, rnGrokFile, renewed, rnGrokHello))
	failed := rnBox("dead", wire.ProgramGrok, "main", 10*time.Second)
	failed.State = "Failed"
	f.boxes.list = []SandboxInfo{failed}
	got, done, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old)
	if err != nil || !bytes.Equal(got, renewed) || done == nil {
		t.Fatalf("got %q, done %t, err %v", got, done != nil, err)
	}
	done()
	if !slices.Contains(f.boxes.deletes, "dead") {
		t.Fatalf("deletes %v", f.boxes.deletes)
	}
}

// I1: A left renewal sandbox whose CreatedAt is zero (omitted by OpenSandbox)
// is kept for renewRest from first observation instead of deleted at once.
func TestRenewLoginZeroCreatedAtKeepsSandbox(t *testing.T) {
	old, renewed := rnLogins(t, wire.ProgramGrok)
	var f *siFix
	f = newRnFix(t, rnProgram(&f, rnGrokFile, renewed, rnGrokHello))
	now := lcNow
	f.s.M.renewNow = func() time.Time { return now }
	box := rnBox("no-ts", wire.ProgramGrok, "main", 0)
	box.CreatedAt = time.Time{}
	f.boxes.list = []SandboxInfo{box}
	f.boxes.files[rnGrokFile] = old
	if _, _, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old); err == nil {
		t.Fatal("want wait error on first observation")
	}
	if c, d := f.boxes.counts(); c != 0 || d != 0 {
		t.Fatalf("at 0m: creates %d, deletes %d; want 0 and 0", c, d)
	}
	now = now.Add(4 * time.Minute)
	if _, _, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old); err == nil {
		t.Fatal("want wait error at 4m")
	}
	if c, d := f.boxes.counts(); c != 0 || d != 0 {
		t.Fatalf("at 4m: creates %d, deletes %d; want 0 and 0", c, d)
	}
	now = now.Add(2 * time.Minute) // 6m since first observation -> delete and renew
	got, done, err := f.s.M.RenewLogin(rnTime(t), wire.ProgramGrok, old)
	if err != nil || !bytes.Equal(got, renewed) || done == nil {
		t.Fatalf("at 6m: got %q, done %t, err %v", got, done != nil, err)
	}
	done()
	if strings.Join(f.boxes.deletes, ",") != "no-ts,sb-1" {
		t.Fatalf("deletes %v", f.boxes.deletes)
	}
}

// I3: When the secret store cannot be read (not os.ErrNotExist), Sweep keeps
// an unread renewal sandbox older than 30 minutes instead of deleting it.
func TestSweepKeepsRenewalSandboxOnStoreReadError(t *testing.T) {
	f := newRnFix(t, func(*ws.Conn) {})
	f.s.M.Logins = f.logins
	// Replace the login file path with a directory so os.ReadFile returns EISDIR.
	must(t, os.MkdirAll(filepath.Join(f.store, "grok.json"), 0o700))
	f.boxes.list = []SandboxInfo{rnBox("unread", wire.ProgramGrok, "main", 45*time.Minute)}
	must(t, f.s.M.DeleteSignInSandboxes(t.Context(), nil))
	if len(f.boxes.deletes) != 0 {
		t.Fatalf("deleted renewal sandbox during store read error: %v", f.boxes.deletes)
	}
}
