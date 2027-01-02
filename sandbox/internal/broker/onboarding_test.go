package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

const checkGood = `{"at":"2026-12-22T08:00:00Z","programs":[{"program":"claude","ok":true},{"program":"codex","ok":true}]}`

// onboardingFix is a service with a fake GitHub, a fake run function and the
// result of a program check. It starts with the sign-in of claude and with no
// GitHub token.
type onboardingFix struct {
	*pageFix
	s        *OnboardingService
	secrets  string // the secrets folder
	ghAsked  *atomic.Int32
	run      fakeRun // set it before a run starts
	runCount atomic.Int32
}

func newOnboardingFix(t *testing.T, check string) *onboardingFix {
	t.Helper()
	pf := newPageFix(t)
	f := &onboardingFix{pageFix: pf, secrets: pf.m.cfg.SecretsDir}
	pf.a.Version = "85e5dc0"
	pf.m.Store = testSecrets(t, pf.m.cfg.SecretsDir)
	checkFile := filepath.Join(t.TempDir(), "check.json")
	// The result is from the sandbox image that the broker has.
	check = strings.Replace(check, `{"at":`, `{"image":"`+pf.m.imageSpec()+`","at":`, 1)
	must(t, os.WriteFile(checkFile, []byte(check), 0o600))
	pf.a.Settings = &SettingsService{Check: &ProgramCheck{M: pf.m, File: checkFile}}
	pf.a.PageRuns = pageRuns(t, func(ctx context.Context, body []byte, out io.Writer) (int, string, error) {
		f.runCount.Add(1)
		return f.run(ctx, body, out)
	})
	gh, n := fakeGitHub(t)
	f.ghAsked = n
	f.s = &OnboardingService{File: filepath.Join(t.TempDir(), "settings", "onboarding.json"), A: pf.a, Store: pf.m.Store, GitHub: gh, Runs: pf.a.PageRuns}
	pf.a.Onboarding = f.s
	return f
}

func (f *onboardingFix) signOut() {
	f.t.Helper()
	must(f.t, os.Remove(filepath.Join(f.secrets, "claude_oauth_token")))
	must(f.t, f.m.Store.Delete(signInSecret(wire.ProgramClaude)))
}

func (f *onboardingFix) view() OnboardingView { return f.s.View(context.Background()) }

// checkedView is view after the check of the GitHub token ended.
func (f *onboardingFix) checkedView() OnboardingView { return checkedView(f.t, f.s) }

func checkedView(t *testing.T, s *OnboardingService) OnboardingView {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if v := s.View(context.Background()); stepOf(t, v, "github").State != "running" {
			return v
		}
	}
	t.Fatal("the check of the GitHub token did not end")
	return OnboardingView{}
}

func stepOf(t *testing.T, v OnboardingView, id string) StepView {
	t.Helper()
	for _, s := range v.Steps {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("no step %s", id)
	return StepView{}
}

func wantStep(t *testing.T, v OnboardingView, id, state, detail string) {
	t.Helper()
	if s := stepOf(t, v, id); s.State != state || s.Detail != detail {
		t.Errorf("step %s: %q, %q; want %q, %q", id, s.State, s.Detail, state, detail)
	}
}

// wantNext checks the next step; "" is no next step.
func wantNext(t *testing.T, v OnboardingView, id string) {
	t.Helper()
	got := ""
	if v.Next != nil {
		got = *v.Next
	}
	if got != id {
		t.Errorf("next %q, want %q", got, id)
	}
}

// firstRunEnd waits for the end of the first run.
func (f *onboardingFix) firstRunEnd() OnboardingView {
	f.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if v := f.view(); stepOf(f.t, v, "first_run").State != "running" {
			return v
		}
	}
	f.t.Fatal("the first run did not end")
	return OnboardingView{}
}

// writeHello is a run that writes text to hello.txt in its work folder.
func writeHello(root *PageRuns, text string) fakeRun {
	return func(_ context.Context, body []byte, out io.Writer) (int, string, error) {
		var rq wire.RunRequest
		if err := json.Unmarshal(body, &rq); err != nil {
			return -1, "", err
		}
		if !strings.HasPrefix(rq.Cwd, root.WorkRoot) || !strings.Contains(strings.Join(rq.Argv, " "), FirstRunPrompt) {
			return -1, "", fmt.Errorf("request %+v", rq)
		}
		for i := range 60 {
			fmt.Fprintf(out, "line %d\n", i)
		}
		return 0, "", os.WriteFile(filepath.Join(rq.Cwd, "hello.txt"), []byte(text), 0o600)
	}
}

func TestOnboardingNewInstallation(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.signOut()
	v := f.view()
	want := []struct{ id, who, state string }{
		{"engine", "terminal", "done"}, {"settings", "terminal", "done"}, {"images", "terminal", "done"}, {"services", "terminal", "done"},
		{"sandbox_check", "groundcrew", "done"}, {"sign_in", "person", "todo"}, {"github", "person", "todo"}, {"first_run", "person", "todo"},
	}
	if len(v.Steps) != len(want) {
		t.Fatalf("%d steps", len(v.Steps))
	}
	for i, w := range want {
		s := v.Steps[i]
		if s.ID != w.id || s.Part != "core" || s.Who != w.who || s.State != w.state {
			t.Errorf("step %d: %+v, want %+v", i, s, w)
		}
		if w.who == "terminal" && (s.Detail != "The broker runs." || s.Do != "" || s.Where != "") {
			t.Errorf("step %+v", s)
		}
		if w.who == "person" && !strings.HasPrefix(s.Say, "Open the portal. It shows your step: ") {
			t.Errorf("step %s says %q", s.ID, s.Say)
		}
	}
	wantStep(t, v, "sign_in", "todo", "claude: missing; codex: missing")
	wantNext(t, v, "sign_in")
	if v.Version != "85e5dc0" || v.Engine != nil || v.AgentSeen != nil || v.FirstRun != nil || v.FirstRunFile != nil || v.ActiveRuns != 0 {
		t.Errorf("view %+v", v)
	}
}

func TestOnboardingProgramCheckFailed(t *testing.T) {
	f := newOnboardingFix(t, `{"at":"2026-12-22T08:00:00Z","programs":[{"program":"claude","ok":true},{"program":"codex","error":"codex: not found"},{"program":"agy","error":"x"}]}`)
	v := f.view()
	wantStep(t, v, "sandbox_check", "failed", "codex: codex: not found")
	wantNext(t, v, "sandbox_check")

	f = newOnboardingFix(t, `{"at":"2026-12-22T08:00:00Z","error":"the check sandbox did not start","programs":[]}`)
	wantStep(t, f.view(), "sandbox_check", "failed", "the check sandbox did not start")

	// A program that is not necessary for the first run does not count.
	f = newOnboardingFix(t, `{"at":"2026-12-22T08:00:00Z","programs":[{"program":"claude","ok":true},{"program":"codex","ok":true},{"program":"agy","error":"x"}]}`)
	wantStep(t, f.view(), "sandbox_check", "done", "")
}

// The daily check does not open the step again on a complete installation.
func TestOnboardingProgramCheckRunsAgain(t *testing.T) {
	for _, c := range []struct{ name, check, before, during string }{
		{"good", checkGood, "done", "done"},
		{"codex did not start", `{"at":"2026-12-22T08:00:00Z","programs":[{"program":"claude","ok":true},{"program":"codex","error":"x"}]}`, "failed", "running"},
		{"no sandbox", `{"at":"2026-12-22T08:00:00Z","error":"x","programs":[]}`, "failed", "running"},
	} {
		f := newOnboardingFix(t, c.check)
		if s := stepOf(t, f.view(), "sandbox_check"); s.State != c.before {
			t.Errorf("%s: %+v before the check", c.name, s)
		}
		if !f.a.Settings.Check.begin() {
			t.Fatal("a check runs already")
		}
		if s := stepOf(t, f.view(), "sandbox_check"); s.State != c.during || s.Detail != "" {
			t.Errorf("%s: %+v during the check, want %s", c.name, s, c.during)
		}
	}
}

// No sandbox can start while the secret store is locked. That is no fault: the check
// starts when the store is open.
func TestTheProgramCheckWaitsForTheSecretStore(t *testing.T) {
	quickPassphrases(t)
	f, l := newOnboardingFix(t, checkGood), newLockFix(t, nil)
	c, fs, _ := newProgramCheck(t, func(conn *ws.Conn) {
		siOut(conn, wire.Stdout, "GCCHECK OK claude 2\nGCCHECK OK codex 1\n")
		siExit(conn, 0)
	})
	c.Locked = l.lock.Locked
	f.a.Lock, f.a.Settings.Check = l.lock, c
	s := stepOf(t, f.view(), "sandbox_check")
	if s.State != "todo" || s.Who != "person" || !strings.Contains(s.Say, "choose a passphrase") {
		t.Fatalf("a new installation: %+v", s)
	}
	if c.due() || c.Start(context.Background()) || len(fs.creates) != 0 {
		t.Fatal("a check starts while the store is locked")
	}
	must(t, l.lock.SetupPassphrase("a long passphrase"))
	wantStep(t, f.view(), "sandbox_check", "running", "")
	for end := time.Now().Add(10 * time.Second); stepOf(t, f.view(), "sandbox_check").State == "running"; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the check did not end")
		}
	}
	wantStep(t, f.view(), "sandbox_check", "done", "")
}

// With no result of a check, the service starts one check. Many views at the
// same time do not start more.
func TestOnboardingStartsOneProgramCheck(t *testing.T) {
	c, fs, _ := newProgramCheck(t, func(conn *ws.Conn) {
		siOut(conn, wire.Stdout, "GCCHECK OK claude 2\nGCCHECK OK codex 1\n")
		siExit(conn, 0)
	})
	f := newOnboardingFix(t, checkGood)
	f.a.Settings.Check = c
	wantStep(t, f.view(), "sandbox_check", "running", "")
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { f.view() })
	}
	wg.Wait()
	for end := time.Now().Add(10 * time.Second); stepOf(t, f.view(), "sandbox_check").State == "running"; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the check did not end")
		}
	}
	wantStep(t, f.view(), "sandbox_check", "done", "")
	if len(fs.creates) != 1 {
		t.Fatalf("%d check sandboxes, want 1", len(fs.creates))
	}
}

// A sign-in that ends soon is a good sign-in. One that ended is not.
func TestOnboardingSignInStates(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	wantStep(t, f.view(), "sign_in", "done", "")
	// The secret store has the time when it got the token.
	name := signInSecret(wire.ProgramClaude)
	soon := time.Now().Add(-claudeTokenLife + claudeTokenSoon/2)
	putSecretAt(t, f.m.Store, name, "sk-ant-oat01-x", soon)
	wantStep(t, f.view(), "sign_in", "done", "")
	ended := time.Now().Add(-claudeTokenLife - time.Hour)
	putSecretAt(t, f.m.Store, name, "sk-ant-oat01-x", ended)
	wantStep(t, f.view(), "sign_in", "todo", "claude: ended; codex: missing")
}

func TestOnboardingGitHubToken(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	ctx := context.Background()
	if err := f.s.SetGitHub(ctx, "bad"); err == nil || err.Error() != "GitHub refused the token" {
		t.Fatalf("refused token: %v", err)
	}
	if _, err := f.s.Store.Get(secretGitHubToken); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the store has a refused token: %v", err)
	}
	wantStep(t, f.view(), "github", "todo", "")

	must(t, f.s.SkipGitHub(true))
	must(t, f.s.SetGitHub(ctx, " good\n"))
	if v, err := f.s.Store.Get(secretGitHubToken); err != nil || v != "good" {
		t.Fatalf("store: %q, %v", v, err)
	}
	asked := f.ghAsked.Load()
	for range 3 {
		wantStep(t, f.checkedView(), "github", "done", "")
	}
	// The answer of the save is kept.
	if n := f.ghAsked.Load() - asked; n != 0 {
		t.Errorf("3 views after the save asked GitHub %d times, want 0", n)
	}
	// The save ended the skip.
	must(t, f.s.Store.Delete(secretGitHubToken))
	wantStep(t, f.view(), "github", "todo", "")

	// A token that GitHub does not accept anymore.
	must(t, f.s.Store.Set(secretGitHubToken, "bad"))
	v := f.checkedView()
	wantStep(t, v, "github", "failed", "GitHub refused the token")
	// A skip does not work while a token is saved, so the text has no skip.
	if s := stepOf(t, v, "github").Say; s != "Open the portal. It shows your step: GitHub refused the token. Give a new token." {
		t.Errorf("the step with a refused token says %q", s)
	}
}

// Only a refused token asks for a new token. The other faults have their cause
// on the page.
func TestOnboardingGitHubCheckFailed(t *testing.T) {
	const say = "Open the portal. It shows your step: the check of GitHub failed. The page shows the cause."
	f := newOnboardingFix(t, checkGood)
	must(t, f.s.Store.Set(secretGitHubToken, "other")) // the fake GitHub answers HTTP 500
	v := f.checkedView()
	wantStep(t, v, "github", "failed", "GitHub answered HTTP 500")
	if s := stepOf(t, v, "github").Say; s != say {
		t.Errorf("after HTTP 500 the step says %q", s)
	}

	// The token cannot be read.
	breakSecret(t, f.s.Store, secretGitHubToken)
	s := stepOf(t, f.view(), "github")
	if s.State != "failed" || !strings.HasPrefix(s.Detail, "gh token: ") || s.Say != say {
		t.Errorf("unreadable token: %+v", s)
	}
}

// A view does not wait for GitHub, and many views ask GitHub one time.
func TestOnboardingViewDoesNotWaitForGitHub(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	var asked atomic.Int32
	answer := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user" { // the list of the repositories
			return
		}
		asked.Add(1)
		select {
		case <-answer:
		case <-time.After(2 * time.Second):
		}
	}))
	t.Cleanup(srv.Close)
	f.s.GitHub = &GitHubCheck{Base: srv.URL}
	must(t, f.s.Store.Set(secretGitHubToken, "good"))

	start := time.Now()
	v := f.view()
	if d := time.Since(start); d > time.Second { // GitHub answers after 2 seconds
		t.Errorf("the view took %s", d)
	}
	wantStep(t, v, "github", "running", "Groundcrew checks the token with GitHub.")
	if s := stepOf(t, v, "github").Say; s != "Read the status again after some seconds." {
		t.Errorf("a check that runs says %q", s)
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { f.view() })
	}
	wg.Wait()
	close(answer)
	wantStep(t, f.checkedView(), "github", "done", "")
	if n := asked.Load(); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

// brokenState makes the state file of f a file that cannot be written, and
// collects the lines of the log.
func (f *onboardingFix) brokenState() *[]string {
	f.t.Helper()
	notFolder := filepath.Join(f.t.TempDir(), "file")
	must(f.t, os.WriteFile(notFolder, nil, 0o600))
	f.s.File = filepath.Join(notFolder, "onboarding.json")
	lines := &[]string{}
	f.s.Log = func(format string, args ...any) { *lines = append(*lines, fmt.Sprintf(format, args...)) }
	return lines
}

// A token that is saved works also when the state file cannot be written.
func TestOnboardingGitHubTokenStateFileFault(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	lines := f.brokenState()
	if err := f.s.SetGitHub(context.Background(), "good"); err != nil {
		t.Fatalf("SetGitHub: %v", err)
	}
	if v, err := f.s.Store.Get(secretGitHubToken); err != nil || v != "good" {
		t.Fatalf("store: %q, %v", v, err)
	}
	if all := strings.Join(*lines, "\n"); !strings.Contains(all, "not a directory") {
		t.Errorf("log %q", all)
	}
}

// A skip that is not saved does not stay in memory.
func TestOnboardingGitHubSkipStateFileFault(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.brokenState()
	if err := f.s.SkipGitHub(true); err == nil {
		t.Fatal("no error")
	}
	wantStep(t, f.view(), "github", "todo", "")
}

// Many starts at the same time give one run.
func TestOnboardingFirstRunStartsOnce(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	release := make(chan struct{})
	f.run = func(context.Context, []byte, io.Writer) (int, string, error) {
		<-release
		return 0, "", nil
	}
	errs := make([]error, 20)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Go(func() { errs[i] = f.s.StartFirstRun("claude") })
	}
	wg.Wait()
	started := 0
	for _, err := range errs {
		var busy errBusy
		switch {
		case err == nil:
			started++
		case !errors.As(err, &busy):
			t.Errorf("start: %v", err)
		}
	}
	if started != 1 {
		t.Errorf("%d starts, want 1", started)
	}
	close(release)
	f.firstRunEnd()
	if n := f.runCount.Load(); n != 1 {
		t.Errorf("%d runs, want 1", n)
	}
}

// The sign-in of codex only is a good sign-in.
func TestOnboardingOnlyCodexSignIn(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.signOut()
	logins := NewLoginService(t.TempDir(), f.secrets, []string{wire.ProgramCodex})
	must(t, os.WriteFile(filepath.Join(f.secrets, "codex_auth.json"), lcCodexLogin(t, time.Now(), time.Now().Add(240*time.Hour), nil), 0o600))
	_, err := logins.Access(context.Background(), wire.ProgramCodex)
	must(t, err)
	f.a.Logins = logins
	f.run = writeHello(f.s.Runs, "hello")
	wantStep(t, f.view(), "sign_in", "done", "")
	must(t, f.s.StartFirstRun("codex"))
	v := f.firstRunEnd()
	wantStep(t, v, "first_run", "done", "")
	if v.FirstRun == nil || v.FirstRun.Program != "codex" {
		t.Errorf("run %+v", v.FirstRun)
	}
}

// Host checks with no step do not replace the good checks.
func TestOnboardingAPIHostChecksWithNoStep(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	srv := httptest.NewServer(AdminHandler(f.a, false))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	good := `{"repo":"abc1234","steps":[{"id":"images","state":"done"}]}`
	if resp, b := f.do("POST", "/api/onboarding/host", pageKey, good, true); resp.StatusCode != 200 {
		t.Fatalf("good checks: %d %s", resp.StatusCode, b)
	}
	for _, body := range []string{`{}`, `{"steps":[]}`, `{"steps":[{"id":"first_run","state":"done"}]}`} {
		resp, b := f.do("POST", "/api/onboarding/host", pageKey, body, true)
		if resp.StatusCode != 400 || strings.TrimSpace(b) != `{"error":"The host checks have no step."}` {
			t.Errorf("%s: %d %s", body, resp.StatusCode, b)
		}
		wantStep(t, f.view(), "images", "old", "The images are from the commit 85e5dc0. The repository folder is at the commit abc1234.")
	}
}

func TestOnboardingGitHubSkip(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	wantNext(t, f.view(), "github")
	must(t, f.s.SkipGitHub(true))
	v := f.view()
	wantStep(t, v, "github", "skipped", "")
	wantNext(t, v, "first_run")
	if s := stepOf(t, v, "github").Say; s != "" {
		t.Errorf("a skipped step says %q", s)
	}
	// The skip stays through a broker start.
	s2 := &OnboardingService{File: f.s.File, A: f.a, Store: f.s.Store, GitHub: f.s.GitHub, Runs: f.s.Runs}
	wantStep(t, s2.View(context.Background()), "github", "skipped", "")
	must(t, f.s.SkipGitHub(false))
	wantStep(t, f.view(), "github", "todo", "")

	// A skip does not delete a token.
	must(t, f.s.SetGitHub(context.Background(), "good"))
	must(t, f.s.SkipGitHub(true))
	wantStep(t, f.checkedView(), "github", "done", "")
}

func TestOnboardingGitHubFileToken(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	must(t, os.WriteFile(filepath.Join(f.secrets, "gh_pat"), []byte("good\n"), 0o600))
	wantStep(t, f.checkedView(), "github", "done", "")
}

func TestOnboardingFirstRun(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	must(t, f.s.SkipGitHub(true))
	f.run = writeHello(f.s.Runs, "I am claude in a sandbox.\n")
	must(t, f.s.StartFirstRun("claude"))
	v := f.firstRunEnd()
	wantStep(t, v, "first_run", "done", "")
	wantNext(t, v, "macos")
	if v.FirstRunFile == nil || v.FirstRunFile.Name != "hello.txt" || v.FirstRunFile.Bytes != 26 {
		t.Fatalf("file %+v", v.FirstRunFile)
	}
	if v.FirstRun == nil || v.FirstRun.Program != "claude" || v.FirstRun.Agent != "claude" || len(v.FirstRun.Output) != 60 {
		t.Fatalf("run %+v", v.FirstRun)
	}
	if st, err := os.Stat(f.s.File); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v, %v", st, err)
	}

	// A broker start: the runs in memory are gone, and the clean-up can
	// delete the work folder.
	s2 := &OnboardingService{File: f.s.File, A: f.a, Store: f.s.Store, GitHub: f.s.GitHub, Runs: &PageRuns{WorkRoot: t.TempDir()}}
	v2 := s2.View(context.Background())
	wantStep(t, v2, "first_run", "done", "")
	wantNext(t, v2, "macos")
	if v2.FirstRunFile == nil || v2.FirstRunFile.Bytes != 26 {
		t.Fatalf("file %+v", v2.FirstRunFile)
	}
	if v2.FirstRun == nil || v2.FirstRun.Task != v.FirstRun.Task || !reflect.DeepEqual(v2.FirstRun.Output, v.FirstRun.Output[10:]) {
		t.Fatalf("run %+v", v2.FirstRun)
	}
}

// The onboarding of the portal is open from a new installation until the person leaves it.
func TestOnboardingFlow(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	again := func() *OnboardingService {
		return &OnboardingService{File: f.s.File, A: f.a, Store: f.s.Store, GitHub: f.s.GitHub, Runs: &PageRuns{WorkRoot: t.TempDir()}}
	}
	want := func(s *OnboardingService, open bool, when string) {
		t.Helper()
		if v := s.View(context.Background()); v.Flow != open {
			t.Errorf("%s: open %v, want %v", when, v.Flow, open)
		}
	}
	want(f.s, true, "a new installation")
	f.run = writeHello(f.s.Runs, "hello")
	must(t, f.s.StartFirstRun("claude"))
	f.firstRunEnd()
	want(f.s, true, "after the first run")
	want(again(), true, "after a start of the broker")
	must(t, f.s.SetFlow(false))
	want(f.s, false, "the person left")
	want(again(), false, "the person left, after a start of the broker")
	must(t, f.s.StartFirstRun("claude"))
	f.firstRunEnd()
	want(f.s, false, "a second first run")
	must(t, f.s.SetFlow(true))
	want(f.s, true, "opened again")

	// The state file of an earlier version has no value.
	old := again()
	old.File = filepath.Join(t.TempDir(), "onboarding.json")
	must(t, os.WriteFile(old.File, []byte(`{"github_skipped":true,"first_run":{"run":{"task":"t1","state":"done"},"file_bytes":5}}`), 0o600))
	want(old, false, "an installation that did its first run before")
	old = again()
	old.File = filepath.Join(t.TempDir(), "onboarding.json")
	must(t, os.WriteFile(old.File, []byte(`{"github_skipped":true,"first_run":{"run":{"task":"t1","state":"failed"}}}`), 0o600))
	want(old, true, "an installation with a first run that failed")

	// A file that cannot be written: the person hears it, and the state stays.
	bad := &OnboardingService{File: filepath.Join(f.s.File, "no", "x.json"), A: f.a, Store: f.s.Store, GitHub: f.s.GitHub, Runs: &PageRuns{WorkRoot: t.TempDir()}}
	if bad.SetFlow(false) == nil {
		t.Error("a state file that cannot be written gives no error")
	}
	want(bad, true, "after a write that failed")
}

func TestOnboardingAPIFlow(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	srv := httptest.NewServer(AdminHandler(f.a, false))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	for _, c := range []struct {
		body   string
		page   bool
		status int
	}{{`{"open":false}`, false, 403}, {`{}`, true, 400}, {`{"open":"no"}`, true, 400}, {`{"open":false}`, true, 204}} {
		if resp, b := f.do("POST", "/api/onboarding/flow", pageKey, c.body, c.page); resp.StatusCode != c.status {
			t.Errorf("%s, page %v: %d %s, want %d", c.body, c.page, resp.StatusCode, b, c.status)
		}
	}
	if _, b := f.do("GET", "/api/onboarding", pageKey, "", true); !strings.Contains(b, `"flow":false`) || !strings.Contains(b, `"first_run_prompt":"Write the file hello.txt`) {
		t.Errorf("the view: %s", b)
	}
}

// The page shows the sentence of the agent: one short line, with no secret.
func TestOnboardingFirstRunText(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.run = writeHello(f.s.Runs, "\n I am Claude\tin a <b>sandbox</b>. ghp_"+strings.Repeat("a", 36)+"\x1b[0m\nmore\n")
	must(t, f.s.StartFirstRun("claude"))
	v := f.firstRunEnd()
	text := v.FirstRunFile.Text
	if !strings.HasPrefix(text, "I am Claude in a <b>sandbox</b>.") || strings.Contains(text, "ghp_a") || strings.ContainsAny(text, "\n\x1b") || strings.Contains(text, "more") {
		t.Errorf("the text: %q", text)
	}
	// The clean-up can delete the folder: the text stays.
	s2 := &OnboardingService{File: f.s.File, A: f.a, Store: f.s.Store, GitHub: f.s.GitHub, Runs: &PageRuns{WorkRoot: t.TempDir()}}
	if v2 := s2.View(context.Background()); v2.FirstRunFile == nil || v2.FirstRunFile.Text != text {
		t.Errorf("the text after a start: %+v", v2.FirstRunFile)
	}
}

// The end of a first run goes to the state file also when no page asks.
func TestOnboardingFirstRunEndIsKept(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.run = writeHello(f.s.Runs, "hello")
	must(t, f.s.StartFirstRun("claude"))
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if b, _ := os.ReadFile(f.s.File); strings.Contains(string(b), `"state": "done"`) {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the state file does not have the end of the run")
		}
	}
}

func TestOnboardingFirstRunNoFile(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	ends := func(run fakeRun, detail string) {
		t.Helper()
		f.run = run
		must(t, f.s.StartFirstRun("claude"))
		v := f.firstRunEnd()
		wantStep(t, v, "first_run", "failed", detail)
		if v.FirstRunFile != nil {
			t.Errorf("file %+v", v.FirstRunFile)
		}
	}
	const noFile = "The run ended, but the file hello.txt is not there."
	ends(func(context.Context, []byte, io.Writer) (int, string, error) { return 0, "", nil }, noFile)
	ends(writeHello(f.s.Runs, ""), noFile)
	ends(func(context.Context, []byte, io.Writer) (int, string, error) { return 3, "", nil }, "exit code 3")
	ends(func(context.Context, []byte, io.Writer) (int, string, error) { return 1, "At the limit.", nil }, "At the limit.")
	ends(func(context.Context, []byte, io.Writer) (int, string, error) { return -1, "", errors.New("no broker") }, "no broker")
}

func TestOnboardingFirstRunNeedsSignIn(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	var noSignIn errNoSignIn
	if err := f.s.StartFirstRun("codex"); !errors.As(err, &noSignIn) {
		t.Fatalf("codex with only a claude sign-in: %v", err)
	}
	f.signOut()
	if err := f.s.StartFirstRun("claude"); !errors.As(err, &noSignIn) {
		t.Fatalf("no sign-in: %v", err)
	}
	var bad errBadInput
	if err := f.s.StartFirstRun("grok"); !errors.As(err, &bad) {
		t.Fatalf("grok: %v", err)
	}
	if f.runCount.Load() != 0 || f.view().FirstRun != nil {
		t.Fatal("a run started")
	}
}

func TestOnboardingFirstRunActive(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	release := make(chan struct{})
	f.run = func(context.Context, []byte, io.Writer) (int, string, error) {
		<-release
		return 0, "", nil
	}
	must(t, f.s.StartFirstRun("claude"))
	v := f.view()
	wantStep(t, v, "first_run", "running", "")
	if s := stepOf(t, v, "first_run").Say; s != "" {
		t.Errorf("a run that is active says %q", s)
	}
	var busy errBusy
	if err := f.s.StartFirstRun("claude"); !errors.As(err, &busy) {
		t.Errorf("second start: %v", err)
	}
	// The broker started again before the run ended.
	b, err := os.ReadFile(f.s.File)
	must(t, err)
	file := filepath.Join(t.TempDir(), "onboarding.json")
	must(t, os.WriteFile(file, b, 0o600))
	s2 := &OnboardingService{File: file, A: f.a, Store: f.s.Store, GitHub: f.s.GitHub, Runs: &PageRuns{WorkRoot: t.TempDir()}}
	wantStep(t, s2.View(context.Background()), "first_run", "failed", "The broker stopped.")
	close(release)
	f.firstRunEnd()
}

func TestOnboardingImagesOld(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.s.SetHost(HostChecks{Engine: EngineView{Name: "Docker 29", Tested: true}, Repo: "abc1234", Steps: []StepView{{ID: "images", State: "done"}}})
	v := f.view()
	wantStep(t, v, "images", "old", "The images are from the commit 85e5dc0. The repository folder is at the commit abc1234.")
	wantNext(t, v, "images")
	if s := stepOf(t, v, "images"); s.Do != "sh scripts/onboard.sh install" || s.Where != "the Docker host" {
		t.Errorf("step %+v", s)
	}
	if v.Engine == nil || *v.Engine != (EngineView{Name: "Docker 29", Tested: true}) || v.AgentSeen == nil {
		t.Errorf("view %+v", v)
	}
	for _, c := range []struct{ repo, version string }{
		{"85e5dc0", "85e5dc0"}, {"85e5dc0f12", "85e5dc0"}, {"85e5dc0", "85e5dc0f12"}, {"", "85e5dc0"}, {"abc1234", "dev"}, {"abc1234", ""},
	} {
		f.a.Version = c.version
		f.s.SetHost(HostChecks{Repo: c.repo, Steps: []StepView{{ID: "images", State: "done", Detail: "ok"}}})
		wantStep(t, f.view(), "images", "done", "ok")
	}
}

// In a release, the steps show the command groundcrew and version numbers.
func TestOnboardingOfARelease(t *testing.T) {
	f := newOnboardingFix(t, `{"at":"2026-12-22T08:00:00Z","error":"x","programs":[]}`)
	f.a.Commands, f.a.Version = Commands{Prefix: "groundcrew"}, "0.1.0"
	f.s.SetHost(HostChecks{Repo: "0.2.0", Steps: []StepView{{ID: "images", State: "done"}}})
	v := f.view()
	wantStep(t, v, "images", "old", "The version 0.1.0 runs. The installed files are of the version 0.2.0.")
	if s := stepOf(t, v, "images"); s.Do != "groundcrew install" || s.Where != "the Docker host" {
		t.Errorf("step %+v", s)
	}
	if s := stepOf(t, v, "sandbox_check").Say; !strings.HasSuffix(s, ": groundcrew logs broker.") {
		t.Errorf("say %q", s)
	}
	if v.Commands != (CommandsView{Install: "groundcrew install", Update: "groundcrew update", Open: "groundcrew open"}) {
		t.Errorf("commands %+v", v.Commands)
	}
}

func TestOnboardingHostChecksAreFiltered(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.s.SetHost(HostChecks{Steps: []StepView{
		{ID: "first_run", State: "done"},
		{ID: "engine", State: "skipped"},
		{ID: "images", State: "todo", Who: "person", Part: "x", Detail: "No image.", Say: "say", Do: "rm", Where: "here"},
	}})
	v := f.view()
	if len(v.Steps) != 8 {
		t.Fatalf("%d steps", len(v.Steps))
	}
	wantStep(t, v, "first_run", "todo", "")
	wantStep(t, v, "engine", "done", "The broker runs.")
	want := StepView{ID: "images", Part: "core", Who: "terminal", State: "todo", Detail: "No image.", Do: "sh scripts/onboard.sh install", Where: "the Docker host"}
	if got := stepOf(t, v, "images"); got != want {
		t.Errorf("step %+v, want %+v", got, want)
	}
}

// The broker answers, so its engine, its settings and its service are good.
// An old check of the script does not change that.
func TestOnboardingBrokerProvesHostSteps(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.s.SetHost(HostChecks{Steps: []StepView{
		{ID: "engine", State: "done", Detail: "Docker answers."},
		{ID: "settings", State: "done"},
		{ID: "images", State: "done", Detail: "The three images are there."},
		{ID: "services", State: "running", Detail: "The broker starts."},
	}})
	v := f.view()
	wantStep(t, v, "engine", "done", "Docker answers.")
	wantStep(t, v, "settings", "done", "The broker runs.")
	wantStep(t, v, "images", "done", "The three images are there.")
	wantStep(t, v, "services", "done", "The broker runs.")
	if s := stepOf(t, v, "services"); s.Do != "" || s.Where != "" {
		t.Errorf("step %+v", s)
	}
	wantNext(t, v, "github")
}

// Host checks with no good check of the images do not make the step done.
func TestOnboardingImagesNotChecked(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	engine := StepView{ID: "engine", State: "done"}
	for _, steps := range [][]StepView{{engine}, {engine, {ID: "images", State: "skipped", Detail: "x"}}} {
		must(t, f.s.SetHost(HostChecks{Repo: "85e5dc0", Steps: steps}))
		v := f.view()
		wantStep(t, v, "images", "todo", "The script gave no check of this step.")
		wantNext(t, v, "images")
		if s := stepOf(t, v, "images"); s.Do != "sh scripts/onboard.sh install" || s.Where != "the Docker host" {
			t.Errorf("step %+v", s)
		}
	}
}

func TestOnboardingAPI(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	// The routes of the services are made with the handler.
	srv := httptest.NewServer(AdminHandler(f.a, false))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	release := make(chan struct{})
	f.run = func(ctx context.Context, body []byte, out io.Writer) (int, string, error) {
		<-release
		return writeHello(f.s.Runs, "hello")(ctx, body, out)
	}

	routes := []struct{ method, path string }{
		{"GET", "/api/onboarding"}, {"POST", "/api/onboarding/host"}, {"POST", "/api/onboarding/github"}, {"POST", "/api/onboarding/first-run"},
	}
	for _, r := range routes {
		if resp, _ := f.do(r.method, r.path, "", "{}", true); resp.StatusCode != 401 {
			t.Errorf("%s %s without the key: %d", r.method, r.path, resp.StatusCode)
		}
	}
	const token = "ghp-text-that-must-not-show"
	send := func(path, body string, status int, text string) string {
		t.Helper()
		resp, b := f.do("POST", path, pageKey, body, true)
		if resp.StatusCode != status || !strings.Contains(b, text) {
			t.Errorf("POST %s %s: %d %s; want %d %q", path, body, resp.StatusCode, b, status, text)
		}
		if strings.Contains(b, token) || strings.Contains(b, "cc-tok") {
			t.Errorf("POST %s shows a token", path)
		}
		return b
	}
	for _, r := range routes[1:] {
		send(r.path, "no JSON", 400, "bad request body")
	}
	b := send("/api/onboarding/host", `{"engine":{"name":"Docker 29","tested":true},"repo":"85e5dc0","steps":[{"id":"engine","state":"done","detail":"Docker answers."},{"id":"images","state":"done"}]}`, 200, `"engine":{"name":"Docker 29","tested":true}`)
	if !strings.Contains(b, "Docker answers.") {
		t.Errorf("answer %s", b)
	}
	send("/api/onboarding/github", `{"token":"a b"}`, 400, "The token must be one line with no space in it.")
	send("/api/onboarding/github", `{}`, 400, "The token must be one line with no space in it.")
	send("/api/onboarding/github", `{"token":"bad"}`, 400, "GitHub refused the token")
	send("/api/onboarding/github", `{"token":"`+token+`"}`, 400, "HTTP 500")
	send("/api/onboarding/github", `{"skip":true}`, 204, "")
	send("/api/onboarding/github", `{"token":"good"}`, 204, "")

	send("/api/onboarding/first-run", `{"program":"grok"}`, 400, "claude or codex")
	send("/api/onboarding/first-run", `{"program":"codex"}`, 409, "sign-in")
	send("/api/onboarding/first-run", `{"program":"claude"}`, 202, "")
	send("/api/onboarding/first-run", `{"program":"claude"}`, 409, "active")
	close(release)
	f.firstRunEnd()

	must(t, f.s.Store.Set(secretGitHubToken, token))
	resp, b := f.do("GET", "/api/onboarding", pageKey, "", false)
	if resp.StatusCode != 200 || strings.Contains(b, token) || strings.Contains(b, "cc-tok") {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	must(t, f.s.Store.Set(secretGitHubToken, "good"))
	f.checkedView()
	_, b = f.do("GET", "/api/onboarding", pageKey, "", false)
	if !strings.Contains(b, `"next":"macos"`) || !strings.Contains(b, `"first_run_file":{"name":"hello.txt","bytes":5,"text":"hello"}`) {
		t.Errorf("GET: %s", b)
	}
}

func sourceOf(t *testing.T, v OnboardingView) string {
	t.Helper()
	b, err := json.Marshal(stepOf(t, v, "github"))
	must(t, err)
	var s struct{ Source string }
	must(t, json.Unmarshal(b, &s))
	return s.Source
}

// A skip wins over a token that is refused or cannot be read, not over a good
// token.
func TestOnboardingGitHubSkipWins(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	must(t, f.s.Store.Set(secretGitHubToken, "bad"))
	v := f.checkedView()
	wantStep(t, v, "github", "failed", "GitHub refused the token")
	must(t, f.s.SkipGitHub(true))
	v = f.view()
	wantStep(t, v, "github", "skipped", "")
	wantNext(t, v, "first_run")
	if s := stepOf(t, v, "github").Say; s != "" {
		t.Errorf("a skipped step says %q", s)
	}

	breakSecret(t, f.s.Store, secretGitHubToken)
	v = f.view()
	wantStep(t, v, "github", "skipped", "")
	if s := sourceOf(t, v); s != "page" {
		t.Errorf("source of a token that cannot be read: %q", s)
	}

	must(t, f.s.Store.Delete(secretGitHubToken))
	must(t, f.s.Store.Set(secretGitHubToken, "good"))
	for end := time.Now().Add(10 * time.Second); stepOf(t, f.view(), "github").State != "done"; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a good token is not done after a skip")
		}
	}
}

// DELETE removes the token of the page. A token file is used again.
func TestOnboardingAPIGitHubRemove(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	srv := httptest.NewServer(AdminHandler(f.a, false))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	must(t, f.s.Store.Set(secretGitHubToken, "bad"))
	v := f.checkedView()
	if s := sourceOf(t, v); s != "page" {
		t.Errorf("source %q, want page", s)
	}
	remove := func(key string, page bool, want int) {
		t.Helper()
		if resp, b := f.do("DELETE", "/api/onboarding/github", key, "", page); resp.StatusCode != want {
			t.Errorf("DELETE: %d %s, want %d", resp.StatusCode, b, want)
		}
	}
	remove("", true, 401)
	remove(pageKey, false, 403)
	if _, err := f.s.Store.Get(secretGitHubToken); err != nil {
		t.Fatalf("a refused request removed the token: %v", err)
	}
	remove(pageKey, true, 204)
	remove(pageKey, true, 204)
	if _, err := f.s.Store.Get(secretGitHubToken); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the token is there: %v", err)
	}
	v = f.view()
	wantStep(t, v, "github", "todo", "")
	if s := sourceOf(t, v); s != "" {
		t.Errorf("source with no token: %q", s)
	}

	must(t, os.WriteFile(filepath.Join(f.secrets, "gh_pat"), []byte("good\n"), 0o600))
	must(t, f.s.Store.Set(secretGitHubToken, "bad"))
	remove(pageKey, true, 204)
	v = f.checkedView()
	wantStep(t, v, "github", "done", "")
	if s := sourceOf(t, v); s != "file" {
		t.Errorf("source %q, want file", s)
	}
}

// One network fault does not open a good GitHub step.
func TestOnboardingGitHubNoAnswerAfterGood(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	t.Cleanup(srv.Close)
	now := time.Now()
	f.s.GitHub = &GitHubCheck{Base: srv.URL, Now: func() time.Time { return now }}
	must(t, f.s.SetGitHub(context.Background(), "tok"))
	down.Store(true)
	now = now.Add(time.Hour)
	const detail = "The last check of the token did not get a result from GitHub."
	for end := time.Now().Add(10 * time.Second); stepOf(t, f.view(), "github").Detail != detail; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("step %+v", stepOf(t, f.view(), "github"))
		}
	}
	wantStep(t, f.view(), "github", "done", detail)
}

// A result of a different sandbox image, or of no known image, is not a result
// for this broker.
func TestOnboardingProgramCheckOldImage(t *testing.T) {
	for name, image := range map[string]string{"an older image": `"image":"img:0",`, "no revision": ""} {
		c, fs, _ := newProgramCheck(t, func(conn *ws.Conn) {
			siOut(conn, wire.Stdout, "GCCHECK OK claude 2\nGCCHECK OK codex 1\n")
			siExit(conn, 0)
		})
		must(t, os.WriteFile(c.File, []byte(`{`+image+`"at":"2026-12-22T08:00:00Z","programs":[{"program":"claude","ok":true},{"program":"codex","ok":true}]}`), 0o600))
		f := newOnboardingFix(t, checkGood)
		f.a.Settings.Check = c
		if s := stepOf(t, f.view(), "sandbox_check"); s.State != "running" {
			t.Errorf("%s: %+v, want running", name, s)
		}
		for end := time.Now().Add(10 * time.Second); stepOf(t, f.view(), "sandbox_check").State != "done"; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: the step is not done", name)
			}
		}
		if len(fs.creates) != 1 {
			t.Errorf("%s: %d check sandboxes, want 1", name, len(fs.creates))
		}
	}
}

// The broker checks a new sandbox image at its start, not after the first
// pause.
func TestProgramCheckRunsAtStartForANewImage(t *testing.T) {
	c, _, _ := newProgramCheck(t, func(conn *ws.Conn) { siExit(conn, 0) })
	at := time.Now().UTC().Format(time.RFC3339)
	must(t, os.WriteFile(c.File, []byte(`{"image":"img:0","at":"`+at+`","programs":[]}`), 0o600))
	before := c.View().At
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if v := c.View(); !v.Running && !v.At.Equal(before) {
			return
		}
		if time.Now().After(end) {
			t.Fatal("no check at the start")
		}
	}
}

func TestOnboardingProgramCheckFailedSay(t *testing.T) {
	f := newOnboardingFix(t, `{"at":"2026-12-22T08:00:00Z","error":"x","programs":[]}`)
	const say = "The sandbox check failed, and Groundcrew tries it again. To see the cause, read the log on the Docker host: docker compose logs broker."
	if s := stepOf(t, f.view(), "sandbox_check").Say; s != say {
		t.Errorf("say %q", s)
	}
}

// A failed check gets a new try after 5 minutes, then 15, then each hour. A good
// check is due after one day.
func TestProgramCheckRetries(t *testing.T) {
	var good atomic.Bool
	c, _, _ := newProgramCheck(t, func(conn *ws.Conn) {
		out := "GCCHECK OK claude 2\n"
		if good.Load() {
			out += "GCCHECK OK codex 1\n"
		}
		siOut(conn, wire.Stdout, out)
		siExit(conn, 0)
	})
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c.Now = func() time.Time { return now }
	next := func(after time.Duration) {
		t.Helper()
		if !c.Check(context.Background()) {
			t.Fatal("the check did not run")
		}
		now = now.Add(after - time.Second)
		if c.due() {
			t.Errorf("due before %s", after)
		}
		now = now.Add(time.Second)
		if !c.due() {
			t.Errorf("not due after %s", after)
		}
	}
	for _, after := range []time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour, time.Hour} {
		next(after)
	}
	good.Store(true)
	next(24 * time.Hour)
	good.Store(false)
	next(5 * time.Minute)
}

// coreDone completes the core part.
func (f *onboardingFix) coreDone() {
	f.t.Helper()
	must(f.t, f.s.SkipGitHub(true))
	f.run = writeHello(f.s.Runs, "hello")
	must(f.t, f.s.StartFirstRun("claude"))
	wantStep(f.t, f.firstRunEnd(), "first_run", "done", "")
}

// again is the service after a start of the broker.
func (f *onboardingFix) again() *OnboardingService {
	return &OnboardingService{File: f.s.File, A: f.a, Store: f.s.Store, GitHub: f.s.GitHub, Runs: f.s.Runs}
}

// partSteps gives the steps that are not of the core part as "part/ID state".
func partSteps(v OnboardingView) string {
	var out []string
	for _, s := range v.Steps {
		if s.Part != "core" {
			out = append(out, s.Part+"/"+s.ID+" "+s.State)
		}
	}
	return strings.Join(out, ", ")
}

func wantParts(t *testing.T, v OnboardingView, want string) {
	t.Helper()
	if got := partSteps(v); got != want {
		t.Errorf("steps of the parts %q, want %q", got, want)
	}
}

// withTestPlatform gives f the platform Multica, whose adapter is not installed. install
// makes the token of the adapter, as the command "platform add" does.
func (f *onboardingFix) withTestPlatform() (install func()) {
	f.t.Helper()
	dir := f.t.TempDir()
	must(f.t, os.MkdirAll(filepath.Join(dir, "multica"), 0o755))
	must(f.t, os.WriteFile(filepath.Join(dir, "multica", "manifest.json"),
		[]byte(`{"protocol":"gc-adapter.v1","platform":"multica","title":"Multica","kinds":{"issue":["task_state"]}}`), 0o644))
	gate := &Adapters{ManifestDir: dir, SecretsDir: f.t.TempDir(), Dir: f.t.TempDir(), Removed: f.s.ForgetPart}
	f.a.Platforms = NewPlatforms(gate.Load()...)
	pages := f.a.platformPages()
	f.t.Cleanup(func() { // a read in the background can write the state file
		eventually(f.t, "the end of the page reads", func() bool {
			pages.mu.Lock()
			defer pages.mu.Unlock()
			for _, e := range pages.entries {
				if e.busy {
					return false
				}
			}
			return true
		})
	})
	return func() {
		must(f.t, os.WriteFile(filepath.Join(gate.SecretsDir, "adapter_multica_token"), []byte(strings.Repeat("m", 40)), 0o600))
	}
}

// The questions come only after the core part is complete.
func TestOnboardingPartsAsk(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.withTestPlatform()
	wantParts(t, f.view(), "")
	must(t, f.s.SkipGitHub(true))
	wantParts(t, f.view(), "")
	release := make(chan struct{})
	f.run = func(ctx context.Context, body []byte, out io.Writer) (int, string, error) {
		<-release
		return writeHello(f.s.Runs, "hello")(ctx, body, out)
	}
	must(t, f.s.StartFirstRun("claude"))
	wantParts(t, f.view(), "")
	close(release)
	v := f.firstRunEnd()
	wantParts(t, v, "multica/multica ask, macos/macos ask")
	wantNext(t, v, "multica")
	for id, name := range map[string]string{"multica": "Multica", "macos": "A Mac for iOS tests"} {
		s := stepOf(t, v, id)
		want := "The core part is complete, and Groundcrew works now. " + name + " is an optional part. Choose it, or \"Not now\", on the page Setup of the portal. This part can wait."
		if s.Who != "person" || s.Say != want || s.Do != "" || s.Where != "" || s.Source != "" {
			t.Errorf("step %+v", s)
		}
	}
}

// Each choice changes the step and next, and stays through a broker start.
func TestOnboardingPartsChoice(t *testing.T) {
	for _, c := range []struct{ multica, macos, steps, next string }{
		{"yes", "", "multica/multica done, multica/multica_add todo, macos/macos ask", "multica_add"},
		{"no", "", "multica/multica skipped, macos/macos ask", "macos"},
		{"", "yes", "multica/multica ask, macos/macos done", "multica"},
		{"", "no", "multica/multica ask, macos/macos skipped", "multica"},
		{"no", "no", "multica/multica skipped, macos/macos skipped", ""},
		{"yes", "yes", "multica/multica done, multica/multica_add todo, macos/macos done", "multica_add"},
	} {
		f := newOnboardingFix(t, checkGood)
		f.withTestPlatform()
		f.coreDone()
		for part, choice := range map[string]string{"multica": c.multica, "macos": c.macos} {
			if choice != "" {
				must(t, f.s.SetPart(part, choice))
			}
		}
		for _, v := range []OnboardingView{f.view(), f.again().View(context.Background())} {
			wantParts(t, v, c.steps)
			wantNext(t, v, c.next)
			for _, s := range v.Steps {
				if (s.State == "done" || s.State == "skipped") && s.Say != "" {
					t.Errorf("a closed step says %q", s.Say)
				}
			}
		}
	}

	// "No" is not permanent, and "yes" can go back while the part is not complete.
	f := newOnboardingFix(t, checkGood)
	f.withTestPlatform()
	f.coreDone()
	for _, c := range []struct{ choice, state, source string }{{"no", "skipped", ""}, {"yes", "done", "page"}, {"no", "skipped", ""}} {
		must(t, f.s.SetPart("multica", c.choice))
		if s := stepOf(t, f.view(), "multica"); s.State != c.state || s.Source != c.source {
			t.Errorf("after %s: %+v", c.choice, s)
		}
	}
}

// A core step that opens again hides only the questions with no choice.
func TestOnboardingPartsCoreOpensAgain(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.coreDone()
	must(t, f.s.SetPart("macos", "no"))
	must(t, f.s.SetHost(HostChecks{Repo: "abc1234", Steps: []StepView{{ID: "images", State: "done"}}}))
	v := f.view()
	wantNext(t, v, "images")
	wantParts(t, v, "macos/macos skipped")
}

// A part that is set up by files counts as yes, also with a choice from before.
func TestOnboardingPartsByFiles(t *testing.T) {
	const detail = "The files of this installation set up this part."
	f := newOnboardingFix(t, checkGood)
	f.coreDone()
	must(t, f.s.SetPart("macos", "no"))
	f.s.HasMac = func() bool { return true }
	v := f.view()
	wantStep(t, v, "macos", "done", detail)
	wantNext(t, v, "")
	if s := stepOf(t, v, "macos"); s.Source != "file" {
		t.Errorf("source %+v", s)
	}
	var done errPartDone
	if err := f.s.SetPart("macos", "no"); !errors.As(err, &done) {
		t.Errorf("no: %v", err)
	}
	must(t, f.s.SetPart("macos", "yes"))
	f.s.HasMac = func() bool { return false }
	wantStep(t, f.view(), "macos", "done", "")
}

// The other steps of a part follow its question after a yes.
func TestOnboardingPartsMoreSteps(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	state := "todo"
	f.withTestPlatform()
	one := func(id string) func() []StepView {
		return func() []StepView { return []StepView{{ID: id, Who: "person", State: state}} }
	}
	f.s.MacSteps = one("mac_added")
	wantNext(t, f.view(), "github")
	f.coreDone()
	wantParts(t, f.view(), "multica/multica ask, macos/macos ask")

	must(t, f.s.SetPart("macos", "yes"))
	v := f.view()
	wantParts(t, v, "multica/multica ask, macos/macos done, macos/mac_added todo")
	// A question does not hide an open step of a part that the person started.
	wantNext(t, v, "mac_added")
	state = "running"
	wantNext(t, f.view(), "mac_added")
	state = "done"
	wantNext(t, f.view(), "multica")
	// A question is not a closed step: the part is not complete.
	state = "ask"
	must(t, f.s.SetPart("macos", "no"))
	must(t, f.s.SetPart("macos", "yes"))
	state = "todo"
	must(t, f.s.SetPart("multica", "yes"))
	v = f.view()
	wantParts(t, v, "multica/multica done, multica/multica_add todo, macos/macos done, macos/mac_added todo")
	wantNext(t, v, "multica_add")

	must(t, f.s.SetPart("macos", "no"))
	wantParts(t, f.view(), "multica/multica done, multica/multica_add todo, macos/macos skipped")
}

// A choice that is not saved does not stay in memory.
func TestOnboardingPartsStateFileFault(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.withTestPlatform()
	f.coreDone()
	must(t, f.s.SetPart("multica", "no"))
	f.brokenState()
	if err := f.s.SetPart("multica", "yes"); err == nil {
		t.Fatal("no error")
	}
	wantStep(t, f.view(), "multica", "skipped", adapterAbout["multica"])
}

func TestOnboardingAPIParts(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	install := f.withTestPlatform()
	f.coreDone()
	srv := httptest.NewServer(AdminHandler(f.a, false))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	f.s.HasMac = func() bool { return true }
	for _, c := range []struct {
		key, body string
		page      bool
		status    int
		text      string
	}{
		{"", `{"part":"multica","choice":"yes"}`, true, 401, ""},
		{pageKey, `{"part":"multica","choice":"yes"}`, false, 403, ""},
		{pageKey, `no JSON`, true, 400, "bad request body"},
		{pageKey, `{"part":"core","choice":"no"}`, true, 400, "The part must be multica or macos."},
		{pageKey, `{"part":"skills","choice":"no"}`, true, 400, "The part must be multica or macos."},
		{pageKey, `{"choice":"no"}`, true, 400, "The part must be multica or macos."},
		{pageKey, `{"part":"multica","choice":"maybe"}`, true, 400, "The choice must be yes or no."},
		{pageKey, `{"part":"multica"}`, true, 400, "The choice must be yes or no."},
		{pageKey, `{"part":"macos","choice":"no"}`, true, 409, "The files of this installation set up this part."},
	} {
		resp, b := f.do("POST", "/api/onboarding/parts", c.key, c.body, c.page)
		if resp.StatusCode != c.status || !strings.Contains(b, c.text) {
			t.Errorf("%s: %d %s; want %d %q", c.body, resp.StatusCode, b, c.status, c.text)
		}
		wantStep(t, f.view(), "multica", "ask", adapterAbout["multica"])
	}
	for choice, state := range map[string]string{"yes": "done", "no": "skipped"} {
		if resp, b := f.do("POST", "/api/onboarding/parts", pageKey, `{"part":"multica","choice":"`+choice+`"}`, true); resp.StatusCode != 204 {
			t.Errorf("%s: %d %s", choice, resp.StatusCode, b)
		}
		wantStep(t, f.view(), "multica", state, adapterAbout["multica"])
	}
	install()
	if resp, b := f.do("POST", "/api/onboarding/parts", pageKey, `{"part":"multica","choice":"no"}`, true); resp.StatusCode != 409 || !strings.Contains(b, "The adapter of Multica is installed.") {
		t.Errorf("no for an installed adapter: %d %s", resp.StatusCode, b)
	}
}

// The page proposes the LAN addresses of the Docker host for the Macs.
func TestOnboardingHostAddresses(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	if v := f.view(); v.Addresses == nil || len(v.Addresses) != 0 {
		t.Fatalf("%#v", v.Addresses)
	}
	many := []string{"127.0.0.1", "192.0.2.20", "x' y", "fe80::1", "192.0.2.20", "169.254.3.4", "0.0.0.0"}
	for i := range 20 {
		many = append(many, "192.0.2."+strconv.Itoa(100+i))
	}
	must(t, f.s.SetHost(HostChecks{Steps: []StepView{{ID: "engine", State: "done"}}, Addresses: many}))
	if v := f.view().Addresses; len(v) != 8 || v[0] != "192.0.2.20" || v[1] != "192.0.2.100" {
		t.Fatalf("%q", v)
	}
}

// Given a GitHub token in the secret store. When GitHub tells its end time
// and its repositories. Then the onboarding names the repositories and the
// end date, and the step warns 14 days before the end.
func TestOnboardingShowsWhatTheGitHubTokenReaches(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	now := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	f.s.Now = func() time.Time { return now }
	if f.view().GitHub != nil {
		t.Fatal("a view of GitHub with no token")
	}
	f.s.GitHub = gitHubWithRepos(t, "2027-03-27 12:00:00 UTC", `[{"full_name":"ada/shop-app"},{"full_name":"ada/shop-api"}]`, "")
	must(t, f.s.SetGitHub(context.Background(), "good"))
	v := f.view()
	wantStep(t, v, "github", "done", "")
	g := v.GitHub
	if g == nil || g.Login != "ada" || !g.ReposKnown || g.RepoCount != 2 || g.MoreRepos || !slices.Equal(g.Repos, []string{"ada/shop-app", "ada/shop-api"}) {
		t.Fatalf("GitHub = %+v", g)
	}
	if g.Ends == nil || !g.Ends.Equal(time.Date(2027, 3, 27, 12, 0, 0, 0, time.UTC)) || g.EndsSoon {
		t.Fatalf("the end of the token: %+v", g)
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), `"good"`) {
		t.Fatal("the view has the token")
	}
	// 12 days before the end.
	now = time.Date(2027, 3, 15, 12, 0, 0, 0, time.UTC)
	v = f.view()
	wantStep(t, v, "github", "done", "The GitHub token ends on 27 March 2027. After that, the agents cannot push.")
	if !v.GitHub.EndsSoon {
		t.Fatal("ends_soon is false 12 days before the end")
	}

	// A token that reaches no repository.
	f.s.GitHub = gitHubWithRepos(t, "", `[]`, "")
	must(t, f.s.SetGitHub(context.Background(), "good"))
	v = f.view()
	wantStep(t, v, "github", "done", "GitHub accepts the token, but lists no repository for it.")
	if g := v.GitHub; g == nil || !g.ReposKnown || g.RepoCount != 0 || g.Ends != nil || g.Repos == nil {
		t.Fatalf("GitHub = %+v", g)
	}
	// With no token there is no view.
	must(t, f.s.RemoveGitHub())
	if f.view().GitHub != nil {
		t.Fatal("a view of GitHub after the token was removed")
	}
}
