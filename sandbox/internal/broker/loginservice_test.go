package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// lsEnv is a login service with a fake renewal in place of the official programs.
type lsEnv struct {
	t       *testing.T
	svc     *LoginService
	store   string
	secrets string
	reqs    atomic.Int32
	mu      sync.Mutex
	asked   [][]byte // the login of each renewal
	renew   func(ctx context.Context, prog string, login []byte) ([]byte, func(), error)
	logs    *lockedBuf
}

var lsAllTokens = []string{lcGrokRefresh, lcGrokKey, lcCodexRefresh, lcCodexID, "new-grok-key", "new-grok-refresh", "new-codex-refresh", "new-codex-id"}

var (
	errNoRenew = errors.New("the program did not answer")
	errRefused = &loginEndedError{"the provider refused the sign-in"}
)

func newLsEnv(t *testing.T, progs ...string) *lsEnv {
	t.Helper()
	e := &lsEnv{t: t, logs: &lockedBuf{}}
	e.store = filepath.Join(t.TempDir(), "store")
	e.secrets = t.TempDir()
	if len(progs) == 0 {
		progs = []string{"grok", "codex"}
	}
	e.svc = NewLoginService(e.store, e.secrets, progs)
	e.svc.Renew = e.doRenew
	e.svc.Now = func() time.Time { return lcNow }
	log.SetOutput(e.logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return e
}

func (e *lsEnv) doRenew(ctx context.Context, prog string, login []byte) ([]byte, func(), error) {
	e.reqs.Add(1)
	e.mu.Lock()
	e.asked = append(e.asked, login)
	e.mu.Unlock()
	if e.renew == nil {
		return nil, nil, errNoRenew
	}
	return e.renew(ctx, prog, login)
}

func (e *lsEnv) grok(exp time.Duration) []byte {
	return lcGrokLogin(e.t, func(o map[string]any) {
		o["expires_at"] = lcNow.Add(exp).Format(time.RFC3339Nano)
	})
}

// newGrok is a login after a renewal. It ends in one hour.
func (e *lsEnv) newGrok() []byte {
	return lcGrokLogin(e.t, func(o map[string]any) {
		o["key"], o["refresh_token"] = "new-grok-key", "new-grok-refresh"
		o["expires_at"] = lcNow.Add(time.Hour).Format(time.RFC3339Nano)
	})
}

// answer makes each renewal end with login or err.
func (e *lsEnv) answer(login []byte, err error) {
	e.renew = func(context.Context, string, []byte) ([]byte, func(), error) { return login, nil, err }
}

func (e *lsEnv) tick() { e.svc.Tick(context.Background()) }

func (e *lsEnv) putSecret(name string, b []byte) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.secrets, name), b, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *lsEnv) readStore(name string) string {
	b, err := os.ReadFile(filepath.Join(e.store, name))
	if err != nil {
		e.t.Fatalf("read %s: %v", name, err)
	}
	return string(b)
}

func (e *lsEnv) state() loginState {
	var st loginState
	if err := json.Unmarshal([]byte(e.readStore("grok.state")), &st); err != nil {
		e.t.Fatal(err)
	}
	return st
}

func (e *lsEnv) access(prog string) ([]byte, error) {
	return e.svc.Access(context.Background(), prog)
}

func lsHas(t *testing.T, b []byte, s string, want bool) {
	t.Helper()
	if strings.Contains(string(b), s) != want {
		t.Fatalf("contains %q = %v, want %v", s, !want, want)
	}
}

func TestSeedFromSecret(t *testing.T) {
	e := newLsEnv(t)
	sec := e.grok(2 * time.Hour)
	e.putSecret("grok_auth.json", sec)
	got, err := e.access("grok")
	if err != nil {
		t.Fatal(err)
	}
	lsHas(t, got, lcGrokRefresh, false)
	lsHas(t, got, lcGrokKey, true)
	if e.readStore("grok.json") != string(sec) {
		t.Fatal("store differs from the secret")
	}
	sum := sha256.Sum256(sec)
	if strings.TrimSpace(e.readStore("grok.seed.sha256")) != hex.EncodeToString(sum[:]) {
		t.Fatal("seed value wrong")
	}
	if e.state().Status != "ok" {
		t.Fatal("state not ok")
	}
	for _, n := range []string{"grok.json", "grok.seed.sha256", "grok.state"} {
		st, err := os.Stat(filepath.Join(e.store, n))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode: %v %v", n, st, err)
		}
	}
	if st, _ := os.Stat(e.store); st.Mode().Perm() != 0o700 {
		t.Fatalf("store dir mode %v", st.Mode().Perm())
	}
}

func TestNoSeedWhenSame(t *testing.T) {
	e := newLsEnv(t)
	e.putSecret("grok_auth.json", e.grok(2*time.Hour))
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
	changed := lcGrokLogin(t, func(o map[string]any) {
		o["key"] = "refreshed-key"
		o["expires_at"] = lcNow.Add(3 * time.Hour).Format(time.RFC3339Nano)
	})
	if err := os.WriteFile(filepath.Join(e.store, "grok.json"), changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
	if e.readStore("grok.json") != string(changed) {
		t.Fatal("store was replaced by the secret")
	}
}

func TestMissingSecretKeepsCurrent(t *testing.T) {
	e := newLsEnv(t)
	e.putSecret("grok_auth.json", e.grok(2*time.Hour))
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(e.secrets, "grok_auth.json"))
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
}

func TestNoLogin(t *testing.T) {
	e := newLsEnv(t)
	_, err := e.access("grok")
	var noSignIn *NoSignInError
	if !errors.As(err, &noSignIn) || noSignIn.Program != "grok" {
		t.Fatalf("err = %v", err)
	}
	if errors.Is(err, ErrLoginEnded) {
		t.Fatal("must not be ended")
	}
	if _, err := e.svc.Access(context.Background(), "agy"); err == nil {
		t.Fatal("unmanaged program must fail")
	}
}

func TestInvalidSeedRefused(t *testing.T) {
	e := newLsEnv(t)
	good := e.grok(2 * time.Hour)
	e.putSecret("grok_auth.json", good)
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
	e.logs.Reset()
	e.putSecret("grok_auth.json", []byte("{}"))
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
	if e.readStore("grok.json") != string(good) {
		t.Fatal("current login changed")
	}
	if n := e.lines(); n != 1 {
		t.Fatalf("want 1 log line, got %d: %q", n, e.logs.String())
	}
}

// The loop of the broker renews a login before it ends. The new login is in
// the store, and no sandbox gets its refresh token.
func TestRefreshWhenDue(t *testing.T) {
	e := newLsEnv(t)
	e.answer(e.newGrok(), nil)
	old := e.grok(10 * time.Minute)
	e.putSecret("grok_auth.json", old)
	e.tick()
	if e.reqs.Load() != 1 || !bytes.Equal(e.asked[0], old) {
		t.Fatalf("renewals = %d", e.reqs.Load())
	}
	got, err := e.access("grok")
	must(t, err)
	lsHas(t, got, "new-grok-key", true)
	lsHas(t, got, "new-grok-refresh", false)
	if !strings.Contains(e.readStore("grok.json"), "new-grok-refresh") {
		t.Fatal("store lacks the new refresh token")
	}
	st := e.state()
	if st.Status != "ok" || st.LastRefresh != lcNow.Format(time.RFC3339) || st.LastError != "" {
		t.Fatalf("state = %+v", st)
	}
	e.tick()
	if e.reqs.Load() != 1 {
		t.Fatal("a second renewal with a fresh login")
	}
}

// A renewal can take a minute. A run that starts in this time gets the login
// that is still good. When the login is over, the run waits for the new one.
func TestAccessDuringARenewal(t *testing.T) {
	e := newLsEnv(t, "grok")
	started, release := make(chan struct{}, 1), make(chan struct{})
	e.renew = func(context.Context, string, []byte) ([]byte, func(), error) {
		started <- struct{}{}
		<-release
		return e.newGrok(), nil, nil
	}
	e.putSecret("grok_auth.json", e.grok(10*time.Minute))
	done := make(chan struct{})
	go func() { e.tick(); close(done) }()
	<-started
	got, err := e.access("grok")
	must(t, err)
	lsHas(t, got, lcGrokKey, true)
	e.svc.Now = func() time.Time { return lcNow.Add(9*time.Minute + 30*time.Second) } // 30 s are left
	fresh := make(chan []byte)
	go func() {
		b, err := e.access("grok")
		if err != nil {
			t.Error(err)
		}
		fresh <- b
	}()
	select {
	case <-fresh:
		t.Fatal("the run did not wait")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	lsHas(t, <-fresh, "new-grok-key", true)
	<-done
	if e.reqs.Load() != 1 {
		t.Fatalf("renewals = %d", e.reqs.Load())
	}
}

// The owner signs in on the page while a renewal runs. The result of the
// renewal is for the old sign-in, so it does not replace the new one.
func TestARenewalDoesNotReplaceANewSignIn(t *testing.T) {
	for name, result := range map[string]error{"renewed": nil, "refused": errRefused, "no answer": errNoRenew} {
		t.Run(name, func(t *testing.T) {
			e := newLsEnv(t, "grok")
			mine := lcGrokLogin(t, func(o map[string]any) {
				o["key"], o["expires_at"] = "owner-new-key", lcNow.Add(2*time.Hour).Format(time.RFC3339Nano)
			})
			cleaned := make(chan struct{}, 1)
			e.renew = func(context.Context, string, []byte) ([]byte, func(), error) {
				must(t, e.svc.Install("grok", mine))
				if result != nil {
					return nil, nil, result
				}
				return e.newGrok(), func() { cleaned <- struct{}{} }, nil
			}
			e.putSecret("grok_auth.json", e.grok(10*time.Minute))
			e.tick()
			if e.reqs.Load() != 1 || e.readStore("grok.json") != string(mine) {
				t.Fatal("the renewal replaced the new sign-in")
			}
			if result == nil {
				select {
				case <-cleaned:
				case <-time.After(time.Second):
					t.Fatal("obsolete renewal sandbox was not cleaned up")
				}
			}
			if st := e.state(); st.Status != "ok" || st.LastError != "" {
				t.Fatalf("state = %+v", st)
			}
		})
	}
}

// Each failed renewal starts a program in a sandbox. While the login is still
// good, the broker waits 1, 2, 4, 8, then 15 minutes after each failure. A new
// sign-in ends the wait.
func TestTheWaitAfterFailedRenewals(t *testing.T) {
	e := newLsEnv(t, "codex")
	now := lcNow
	e.svc.Now = func() time.Time { return now }
	e.answer(nil, errNoRenew)
	e.putSecret("codex_auth.json", lcCodexLogin(t, lcNow, lcNow.Add(5*time.Hour), nil))
	var at []int
	for i := range 60 {
		before := e.reqs.Load()
		e.tick()
		if e.reqs.Load() != before {
			at = append(at, i)
		}
		now = now.Add(time.Minute)
	}
	if want := []int{0, 1, 3, 7, 15, 30, 45}; !slices.Equal(at, want) {
		t.Fatalf("renewals at the minutes %v, want %v", at, want)
	}
	must(t, e.svc.Install("codex", lcCodexLogin(t, now, now.Add(5*time.Hour), func(_, tk map[string]any) {
		tk["refresh_token"] = "owner-new-refresh"
	})))
	before := e.reqs.Load()
	e.tick()
	if e.reqs.Load() != before+1 {
		t.Fatal("a new sign-in did not end the wait")
	}
}

func TestNotDueNoRequest(t *testing.T) {
	e := newLsEnv(t)
	e.putSecret("grok_auth.json", e.grok(2*time.Hour))
	e.tick()
	if e.reqs.Load() != 0 {
		t.Fatal("unexpected renewal")
	}
}

func TestRefreshWritesStoreFirst(t *testing.T) {
	e := newLsEnv(t)
	e.answer(e.newGrok(), nil)
	e.putSecret("grok_auth.json", e.grok(-time.Minute))
	var hookRan, returned bool
	e.svc.afterStore = func() {
		hookRan = true
		if returned {
			t.Error("Access had returned")
		}
		if !strings.Contains(e.readStore("grok.json"), "new-grok-refresh") {
			t.Error("store not written when the hook ran")
		}
	}
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
	returned = true
	if !hookRan {
		t.Fatal("hook did not run")
	}
}

// The caller (a run start request, or the loop at a broker stop) cancels its
// context after the provider took the old refresh token. The new login must
// still go to the store: the old token is dead.
func TestRefreshNotCancelledByCaller(t *testing.T) {
	e := newLsEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stored := make(chan struct{})
	e.svc.afterStore = func() { close(stored) }
	e.renew = func(ctx context.Context, _ string, _ []byte) ([]byte, func(), error) {
		cancel()
		if end, ok := ctx.Deadline(); ctx.Err() != nil || !ok || time.Until(end) > renewTime {
			return nil, nil, errors.New("the renewal was cancelled, or has no time limit")
		}
		return e.newGrok(), nil, nil
	}
	e.putSecret("grok_auth.json", e.grok(-time.Minute))
	if _, err := e.svc.Access(ctx, "grok"); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-stored:
	case <-time.After(2 * time.Second):
		t.Fatal("the renewal did not finish")
	}
	if !strings.Contains(e.readStore("grok.json"), "new-grok-refresh") {
		t.Fatal("the new login is not in the store")
	}
}

func TestEnded(t *testing.T) {
	e := newLsEnv(t)
	e.answer(nil, errRefused)
	e.putSecret("grok_auth.json", e.grok(10*time.Minute))
	e.tick()
	_, err := e.access("grok")
	if !errors.Is(err, ErrLoginEnded) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "the sign-in ended") {
		t.Fatalf("text = %v", err)
	}
	st := e.state()
	if st.Status != "ended" || st.LastError != "the provider refused the sign-in" {
		t.Fatalf("state = %+v", st)
	}
	n := e.reqs.Load()
	e.tick()
	if e.reqs.Load() != n {
		t.Fatal("a renewal of an ended login")
	}
}

func TestTransientKeepsToken(t *testing.T) {
	e := newLsEnv(t)
	now := lcNow
	e.svc.Now = func() time.Time { return now }
	e.answer(nil, errNoRenew)
	e.putSecret("grok_auth.json", e.grok(10*time.Minute))
	e.tick()
	got, err := e.access("grok")
	must(t, err)
	lsHas(t, got, lcGrokKey, true)
	if st := e.state(); st.Status != "ok" || st.LastError != errNoRenew.Error() {
		t.Fatalf("state = %+v", st)
	}
	e.answer(e.newGrok(), nil)
	now = now.Add(time.Minute)
	e.tick()
	if len(e.asked) != 2 || !bytes.Equal(e.asked[0], e.asked[1]) || !strings.Contains(string(e.asked[1]), lcGrokRefresh) {
		t.Fatalf("%d renewals, or the second one had a different login", len(e.asked))
	}
	if st := e.state(); st.LastError != "" {
		t.Fatalf("last_error not cleared: %+v", st)
	}
}

// The broker takes only a complete login with new tokens.
func TestRenewalGivesNoNewLogin(t *testing.T) {
	e := newLsEnv(t)
	sec := e.grok(10 * time.Minute)
	for name, login := range map[string][]byte{
		"not json": []byte("not json"), "empty": nil, "the same login": sec,
		"no refresh token": lcGrokLogin(t, func(o map[string]any) {
			o["key"], o["refresh_token"], o["expires_at"] = "x", "", lcNow.Add(5*time.Hour).Format(time.RFC3339Nano)
		}),
	} {
		e.svc = NewLoginService(e.store, e.secrets, []string{"grok"})
		e.svc.Renew, e.svc.Now = e.doRenew, func() time.Time { return lcNow }
		e.answer(login, nil)
		e.putSecret("grok_auth.json", sec)
		before := e.reqs.Load()
		e.tick()
		if st := e.state(); e.reqs.Load() != before+1 || st.Status != "ok" || st.LastError == "" {
			t.Fatalf("%s: %d renewals, state %+v", name, e.reqs.Load()-before, st)
		}
		if e.readStore("grok.json") != string(sec) {
			t.Fatalf("%s: store changed", name)
		}
	}
}

// A renewal can give a new login that expired already: the broker was off for a
// long time after it. The provider takes only its refresh token now, so the
// broker stores it and renews it again, but not more than one time a minute.
func TestRenewalGivesAnExpiredLogin(t *testing.T) {
	e := newLsEnv(t, "grok")
	now := lcNow
	e.svc.Now = func() time.Time { return now }
	expired := lcGrokLogin(t, func(o map[string]any) {
		o["key"], o["refresh_token"] = "expired-key", "expired-refresh"
		o["expires_at"] = lcNow.Add(-time.Hour).Format(time.RFC3339Nano)
	})
	e.answer(expired, nil)
	e.putSecret("grok_auth.json", e.grok(-2*time.Hour))
	if _, err := e.access("grok"); err == nil || errors.Is(err, ErrLoginEnded) {
		t.Fatalf("error %v", err)
	}
	if st := e.state(); e.readStore("grok.json") != string(expired) || st.Status != "ok" || st.LastError == "" {
		t.Fatalf("state %+v, store %s", st, e.readStore("grok.json"))
	}
	e.answer(e.newGrok(), nil)
	e.tick()
	if n := e.reqs.Load(); n != 1 {
		t.Fatalf("%d renewals in the first minute", n)
	}
	now = now.Add(time.Minute)
	b, err := e.access("grok")
	if err != nil {
		t.Fatal(err)
	}
	lsHas(t, b, "new-grok-key", true)
	if st := e.state(); e.reqs.Load() != 2 || st.LastError != "" {
		t.Fatalf("%d renewals, state %+v", e.reqs.Load(), st)
	}
}

func TestExpiredAndRefreshFails(t *testing.T) {
	e := newLsEnv(t)
	e.answer(nil, errNoRenew)
	e.putSecret("grok_auth.json", e.grok(-time.Minute))
	_, err := e.access("grok")
	if err == nil || errors.Is(err, ErrLoginEnded) || !strings.Contains(err.Error(), "the renewal failed; the broker tries again") {
		t.Fatalf("err = %v", err)
	}
	if e.state().Status != "ok" {
		t.Fatal("state must stay ok")
	}
}

func TestNewSeedAfterEnded(t *testing.T) {
	e := newLsEnv(t)
	e.answer(nil, errRefused)
	e.putSecret("grok_auth.json", e.grok(10*time.Minute))
	e.tick()
	// the same secret does not undo "ended"
	if _, err := e.access("grok"); !errors.Is(err, ErrLoginEnded) {
		t.Fatal(err)
	}
	e.putSecret("grok_auth.json", lcGrokLogin(t, func(o map[string]any) {
		o["key"] = "owner-new-key"
		o["expires_at"] = lcNow.Add(2 * time.Hour).Format(time.RFC3339Nano)
	}))
	got, err := e.access("grok")
	if err != nil {
		t.Fatal(err)
	}
	lsHas(t, got, "owner-new-key", true)
	if st := e.state(); st.Status != "ok" || st.LastError != "" {
		t.Fatalf("state = %+v", st)
	}
}

func TestStoreDirNotWritable(t *testing.T) {
	e := newLsEnv(t)
	blocker := filepath.Join(t.TempDir(), "file")
	os.WriteFile(blocker, nil, 0o600)
	e.svc.Dir = filepath.Join(blocker, "store")
	e.putSecret("grok_auth.json", e.grok(2*time.Hour))
	if _, err := e.access("grok"); err == nil {
		t.Fatal("want an error")
	}
}

func TestNoTokenInLogs(t *testing.T) {
	e := newLsEnv(t)
	var errs []string
	run := func(prog string) {
		e.tick()
		if _, err := e.access(prog); err != nil {
			errs = append(errs, err.Error())
		}
	}
	e.answer(nil, errRefused)
	e.putSecret("grok_auth.json", e.grok(10*time.Minute))
	run("grok")
	e.putSecret("grok_auth.json", []byte(`{"x":"`+lcGrokRefresh+`"}`))
	run("grok")
	e.answer([]byte("not json "+lcCodexRefresh), nil)
	e.putSecret("codex_auth.json", lcCodexLogin(t, lcNow.Add(-8*24*time.Hour), lcNow.Add(5*time.Hour), nil))
	run("codex")
	e.answer([]byte(`{"tokens":{"refresh_token":"`+lcCodexRefresh+`"}}`), nil)
	e.svc.Now = func() time.Time { return lcNow.Add(2 * time.Hour) }
	run("codex")
	all := e.logs.String() + strings.Join(errs, "\n") + e.readStore("codex.state")
	if e.reqs.Load() != 3 || strings.TrimSpace(e.logs.String()) == "" {
		t.Fatalf("%d renewals, log %q", e.reqs.Load(), e.logs.String())
	}
	for _, tok := range lsAllTokens {
		if strings.Contains(all, tok) {
			t.Fatalf("token %q leaked", tok)
		}
	}
}

func TestCodexRefresh(t *testing.T) {
	e := newLsEnv(t)
	e.answer(lcCodexLogin(t, lcNow, lcNow.Add(240*time.Hour), func(_, tk map[string]any) {
		tk["refresh_token"], tk["id_token"] = "new-codex-refresh", "new-codex-id"
	}), nil)
	e.putSecret("codex_auth.json", lcCodexLogin(t, lcNow.Add(-8*24*time.Hour), lcNow.Add(5*time.Hour), nil))
	e.tick()
	got, err := e.access("codex")
	must(t, err)
	if e.reqs.Load() != 1 || !strings.Contains(string(e.asked[0]), lcCodexRefresh) {
		t.Fatalf("renewals = %d", e.reqs.Load())
	}
	if !strings.Contains(e.readStore("codex.json"), "new-codex-refresh") {
		t.Fatal("store lacks the new tokens")
	}
	var top struct {
		Tokens struct {
			Refresh string `json:"refresh_token"`
			ID      string `json:"id_token"`
		} `json:"tokens"`
	}
	must(t, json.Unmarshal(got, &top))
	if top.Tokens.Refresh != "" || top.Tokens.ID != "new-codex-id" {
		t.Fatalf("access login = %+v", top.Tokens)
	}
}

func TestConcurrentAccess(t *testing.T) {
	e := newLsEnv(t)
	e.answer(e.newGrok(), nil)
	e.putSecret("grok_auth.json", e.grok(-time.Minute))
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.access("grok"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if e.reqs.Load() != 1 {
		t.Fatalf("requests = %d", e.reqs.Load())
	}
}

func TestProgramsDoNotBlockEachOther(t *testing.T) {
	e := newLsEnv(t)
	release := make(chan struct{})
	renewed := make(chan string, 2)
	e.renew = func(_ context.Context, prog string, _ []byte) ([]byte, func(), error) {
		if prog == "grok" {
			<-release
		}
		renewed <- prog
		return nil, nil, errNoRenew
	}
	e.putSecret("grok_auth.json", e.grok(10*time.Minute))
	e.putSecret("codex_auth.json", lcCodexLogin(t, lcNow, lcNow.Add(5*time.Hour), nil))
	done := make(chan struct{})
	go func() { e.tick(); close(done) }()
	if prog := <-renewed; prog != "codex" {
		t.Fatalf("%s was first", prog)
	}
	if _, ok := e.svc.Current("grok"); !ok {
		t.Fatal("Current blocked or failed during a refresh")
	}
	close(release)
	<-done
}

func TestCurrent(t *testing.T) {
	e := newLsEnv(t)
	if _, ok := e.svc.Current("grok"); ok {
		t.Fatal("no store must give false")
	}
	e.answer(nil, errRefused)
	e.putSecret("grok_auth.json", e.grok(2*time.Hour))
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
	got, ok := e.svc.Current("grok")
	if !ok {
		t.Fatal("want ok")
	}
	lsHas(t, got, lcGrokRefresh, false)
	lsHas(t, got, lcGrokKey, true)
	if e.reqs.Load() != 0 {
		t.Fatal("Current made a renewal")
	}
	// make it ended
	e.putSecret("grok_auth.json", e.grok(10*time.Minute))
	e.tick()
	if _, ok := e.svc.Current("grok"); ok {
		t.Fatal("ended must give false")
	}
}

func TestLogRuleRepeatsHourly(t *testing.T) {
	e := newLsEnv(t, "codex")
	now := lcNow
	e.svc.Now = func() time.Time { return now }
	e.answer(nil, errNoRenew)
	e.putSecret("codex_auth.json", lcCodexLogin(t, lcNow, lcNow.Add(5*time.Hour), nil))
	log.Print("run r1 not streamed within 2m0s; ending it") // of an earlier test
	for range 60 {
		e.tick()
		now = now.Add(time.Minute)
	}
	if e.reqs.Load() < 3 || e.lines() != 1 {
		t.Fatalf("want 1 line, got %d after %d renewals: %q", e.lines(), e.reqs.Load(), e.logs.String())
	}
	for range 16 {
		e.tick()
		now = now.Add(time.Minute)
	}
	if e.lines() != 2 {
		t.Fatalf("want 2 lines after an hour, got %d", e.lines())
	}
}

// lines counts the lines of the login service. The log is one for all tests, and a
// run that an earlier test left writes its line 2 minutes later, also during this test.
func (e *lsEnv) lines() int { return len(loginLine.FindAllString(e.logs.String(), -1)) }

var loginLine = regexp.MustCompile(`(?m)^\S+ \S+ login `)

func TestTickLogRuleExpiredProviderDown(t *testing.T) {
	e := newLsEnv(t, "grok")
	e.answer(nil, errNoRenew)
	e.putSecret("grok_auth.json", e.grok(-time.Minute))
	for i := 0; i < 4; i++ {
		e.svc.Tick(context.Background())
	}
	if e.lines() != 2 {
		t.Fatalf("want 2 lines, got %d: %q", e.lines(), e.logs.String())
	}
}

func TestTickLogRuleEndedAndInvalidSecret(t *testing.T) {
	e := newLsEnv(t, "grok")
	e.answer(nil, errRefused)
	e.putSecret("grok_auth.json", e.grok(10*time.Minute))
	e.svc.Tick(context.Background())
	e.putSecret("grok_auth.json", []byte("{}"))
	e.svc.Tick(context.Background())
	n := e.lines()
	for i := 0; i < 4; i++ {
		e.svc.Tick(context.Background())
	}
	if e.lines() != n || n != 3 {
		t.Fatalf("lines %d then %d: %q", n, e.lines(), e.logs.String())
	}
}

func TestSeedHashLast(t *testing.T) {
	e := newLsEnv(t, "grok")
	e.answer(nil, errRefused)
	e.putSecret("grok_auth.json", e.grok(10*time.Minute))
	e.tick()
	e.putSecret("grok_auth.json", lcGrokLogin(t, func(o map[string]any) {
		o["key"] = "owner-new-key"
		o["expires_at"] = lcNow.Add(2 * time.Hour).Format(time.RFC3339Nano)
	}))
	e.svc.writeHook = func(dst string) error {
		if strings.HasSuffix(dst, ".state") {
			return errors.New("injected")
		}
		return nil
	}
	if _, err := e.access("grok"); err == nil {
		t.Fatal("want an error")
	}
	e.svc.writeHook = nil
	got, err := e.access("grok")
	if err != nil {
		t.Fatalf("new seed refused after a failed state write: %v", err)
	}
	lsHas(t, got, "owner-new-key", true)
	if e.state().Status != "ok" {
		t.Fatal("state not ok")
	}
}

func TestPendingLoginAfterStoreWriteFails(t *testing.T) {
	e := newLsEnv(t, "grok")
	e.putSecret("grok_auth.json", e.grok(-time.Minute))
	moved := e.store + ".moved"
	e.renew = func(context.Context, string, []byte) ([]byte, func(), error) {
		// The store breaks while the program renews the login.
		os.Rename(e.store, moved)
		os.WriteFile(e.store, nil, 0o600)
		return e.newGrok(), nil, nil
	}
	got, err := e.access("grok")
	if err != nil {
		t.Fatal(err)
	}
	lsHas(t, got, "new-grok-key", true)
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
	if e.reqs.Load() != 1 {
		t.Fatalf("requests = %d, want 1", e.reqs.Load())
	}
	// The store works again.
	os.Remove(e.store)
	os.Rename(moved, e.store)
	got, err = e.access("grok")
	if err != nil {
		t.Fatal(err)
	}
	lsHas(t, got, "new-grok-key", true)
	if !strings.Contains(e.readStore("grok.json"), "new-grok-refresh") {
		t.Fatal("pending login not written")
	}
	if e.reqs.Load() != 1 {
		t.Fatalf("requests = %d, want 1", e.reqs.Load())
	}
	if st := e.state(); st.LastError != "" || st.Status != "ok" {
		t.Fatalf("state = %+v", st)
	}
}

// F5: When a login expired during an outage, Access waits at most 1 minute
// before trying again (not 15 minutes), and returns a retryable error rather
// than ErrLoginEnded.
func TestExpiredLoginRetriesAfterOneMinute(t *testing.T) {
	e := newLsEnv(t, "grok")
	now := lcNow
	e.svc.Now = func() time.Time { return now }
	e.answer(nil, errNoRenew)
	e.putSecret("grok_auth.json", e.grok(25*time.Minute))
	// Push backoff to 15 minutes while still valid, then cross expiry.
	for range 30 {
		e.tick()
		now = now.Add(time.Minute)
	}
	_, err := e.access("grok")
	if err == nil || errors.Is(err, ErrLoginEnded) || !strings.Contains(err.Error(), "the renewal failed; the broker tries again") {
		t.Fatalf("want retryable renewal error, got %v", err)
	}
	// Provider recovers; within 1 minute (not 15), Access retries and succeeds.
	e.answer(lcGrokLogin(t, func(o map[string]any) {
		o["key"], o["refresh_token"] = "new-grok-key", "new-grok-refresh"
		o["expires_at"] = now.Add(2 * time.Hour).Format(time.RFC3339Nano)
	}), nil)
	now = now.Add(time.Minute)
	got, err := e.access("grok")
	if err != nil {
		t.Fatalf("after 1 minute of recovery: %v", err)
	}
	lsHas(t, got, "new-grok-key", true)
}

// F6: Cancelling the context of Access unblocks the caller promptly, while the
// renewal in progress still completes and saves the new login.
func TestAccessCancelUnblocksWhileRenewalFinishes(t *testing.T) {
	e := newLsEnv(t, "grok")
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	e.renew = func(ctx context.Context, _ string, _ []byte) ([]byte, func(), error) {
		close(started)
		<-release
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return e.newGrok(), nil, nil
	}
	e.svc.afterStore = func() { close(done) }
	e.putSecret("grok_auth.json", e.grok(-time.Minute))
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := e.svc.Access(ctx, "grok")
		errCh <- err
	}()
	<-started
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	case <-time.After(300 * time.Millisecond):
		close(release)
		t.Fatal("Access blocked after caller cancel")
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("renewal did not finish after caller cancel")
	}
	if !strings.Contains(e.readStore("grok.json"), "new-grok-refresh") {
		t.Fatal("new login not stored")
	}
}

// F6: A fast Grok renewal runs OnRenewed right away, even while Codex renewal
// is still blocked in Tick.
func TestTickSyncsFastProgramWithoutWaitingForSlow(t *testing.T) {
	e := newLsEnv(t)
	releaseCodex := make(chan struct{})
	synced := make(chan struct{}, 2)
	e.svc.OnRenewed = func() { synced <- struct{}{} }
	e.renew = func(_ context.Context, prog string, _ []byte) ([]byte, func(), error) {
		if prog == "codex" {
			<-releaseCodex
			return nil, nil, errNoRenew
		}
		return e.newGrok(), nil, nil
	}
	e.putSecret("grok_auth.json", e.grok(10*time.Minute))
	e.putSecret("codex_auth.json", lcCodexLogin(t, lcNow, lcNow.Add(5*time.Hour), nil))
	done := make(chan struct{})
	go func() { e.tick(); close(done) }()
	select {
	case <-synced:
	case <-time.After(time.Second):
		close(releaseCodex)
		t.Fatal("OnRenewed waited for slow codex renewal")
	}
	close(releaseCodex)
	<-done
}

// M1: When a renewal returns an unusable login with a cleanup hook AND the
// owner signs in during the renewal, the cleanup hook still runs.
func TestARenewalDoesNotLeakCleanupWhenInvalidAndReplaced(t *testing.T) {
	e := newLsEnv(t, "grok")
	old := e.grok(10 * time.Minute)
	mine := lcGrokLogin(t, func(o map[string]any) {
		o["key"], o["expires_at"] = "owner-new-key", lcNow.Add(2*time.Hour).Format(time.RFC3339Nano)
	})
	cleaned := make(chan struct{}, 1)
	e.renew = func(context.Context, string, []byte) ([]byte, func(), error) {
		must(t, e.svc.Install("grok", mine))
		// Same tokens fails newerLogin, but still returns a cleanup hook.
		return old, func() { cleaned <- struct{}{} }, nil
	}
	e.putSecret("grok_auth.json", old)
	e.tick()
	select {
	case <-cleaned:
	case <-time.After(time.Second):
		t.Fatal("cleanup hook was leaked")
	}
}

// M4: Current returns the fresh pending access login when the store write
// failed after renewal, rather than the stale token still on disk.
func TestCurrentUsesPendingLogin(t *testing.T) {
	e := newLsEnv(t, "grok")
	e.putSecret("grok_auth.json", e.grok(-time.Minute))
	moved := e.store + ".moved"
	e.renew = func(context.Context, string, []byte) ([]byte, func(), error) {
		os.Rename(e.store, moved)
		os.WriteFile(e.store, nil, 0o600)
		return e.newGrok(), nil, nil
	}
	if _, err := e.access("grok"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Remove(e.store)
		os.Rename(moved, e.store)
	})
	cur, ok := e.svc.Current("grok")
	if !ok {
		t.Fatal("Current returned false for pending login")
	}
	lsHas(t, cur, "new-grok-key", true)
	lsHas(t, cur, "new-grok-refresh", false)
}
