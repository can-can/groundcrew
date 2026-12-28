package multica

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
)

// setupFix is an adapter with a fake Multica. Both tokens are of the user ua, and
// the daemon is d1.
type setupFix struct {
	t     *testing.T
	srv   *skillSrv
	sp    *skillSrvSpace
	set   *Settings
	m     *Setup
	mp    *Platform
	file  string            // the file of Setup
	first adapter.FirstTask // what the broker says about the first issue
	later atomic.Int64      // the clock of the adapter is this much later
}

func newSetupFix(t *testing.T) *setupFix {
	t.Helper()
	f := &setupFix{t: t, set: newSettings(t), file: filepath.Join(t.TempDir(), "multica-setup.json")}
	f.srv, f.sp = newSkillSrv(t)
	f.runtimes(Runtime{ID: "r1", DaemonID: "d1", Status: "online", OwnerID: "ua", DeviceInfo: "groundcrew · 0.17.1"})
	f.start()
	return f
}

// start is a start of the adapter: only the files stay.
func (f *setupFix) start() {
	f.set = again(f.set)
	f.set.now = func() time.Time { return time.Now().Add(time.Duration(f.later.Load())) }
	f.set.View() // the adapter reads the settings at its start
	f.mp = New(f.set, f.file, "")
	f.m = f.mp.Setup
}

// cards gives the cards of the page.
func (f *setupFix) cards() []adapter.Card {
	f.t.Helper()
	page, err := f.mp.Page(context.Background(), adapter.PageParams{FirstTask: f.first})
	must(f.t, err)
	must(f.t, page.Check())
	return page.Cards
}

// states gives the cards in short: "tokens todo, runtime todo".
func (f *setupFix) states() string {
	f.t.Helper()
	var out []string
	for _, c := range f.cards() {
		out = append(out, c.ID+" "+c.State)
	}
	return strings.Join(out, ", ")
}

// step gives the step of a card, and makes sure that the card shows it.
func (f *setupFix) step(id string) step {
	f.t.Helper()
	// The background checks can change the step between two reads, so the step
	// must be the same before and after the read of the cards.
	s := f.readStep(id)
	cards := f.cards()
	for now := f.readStep(id); now != s; now = f.readStep(id) {
		s, cards = now, f.cards()
	}
	for _, c := range cards {
		if c.ID != id {
			continue
		}
		if c.State != s.State || c.Who != s.Who || c.Say != s.Say || s.Detail != "" && !cardHasText(c, s.Detail) {
			f.t.Errorf("the card %+v does not show the step %+v", c, s)
		}
		return s
	}
	f.t.Fatalf("no card %s", id)
	return s
}

func (f *setupFix) readStep(id string) step {
	f.t.Helper()
	tokens, runtime := f.m.connection()
	switch id {
	case "tokens":
		return tokens
	case "runtime":
		return runtime
	case "first_issue":
		return issueStep(f.first)
	}
	return step{}
}

func (f *setupFix) runtimes(r ...Runtime) {
	f.srv.mu.Lock()
	defer f.srv.mu.Unlock()
	f.sp.runtimes = r
}

func (f *setupFix) user(token, user string) {
	f.srv.mu.Lock()
	defer f.srv.mu.Unlock()
	f.srv.users[token] = user
}

// use saves settings on the page. The daemon has tokA, the broker tokB.
func (f *setupFix) use() {
	f.t.Helper()
	f.user(tokB, "ua")
	usePage(f.t, f.set, Config{BaseURL: f.srv.URL, DaemonToken: tokA, BrokerToken: tokB})
	f.m.sync()
}

func (f *setupFix) report(state, id, fault string) {
	f.t.Helper()
	if !f.set.setReport(DaemonReport{State: state, DaemonID: id, Error: fault}) {
		f.t.Fatal("bad report")
	}
}

func (f *setupFix) look() { f.m.look(context.Background()) }

func (f *setupFix) want(id, state, detail string) {
	f.t.Helper()
	if s := f.step(id); s.State != state || s.Detail != detail {
		f.t.Errorf("step %s: %s %q, want %s %q", id, s.State, s.Detail, state, detail)
	}
}

func (f *setupFix) wantStates(want string) {
	f.t.Helper()
	if got := f.states(); got != want {
		f.t.Errorf("states %s\nwant   %s", got, want)
	}
}

// online is a good connection.
func (f *setupFix) online() {
	f.t.Helper()
	f.use()
	f.report("running", "d1", "")
	f.look()
	f.want("runtime", "done", "Multica shows the runtime groundcrew in 1 workspace.")
}

func TestSetupNoSettings(t *testing.T) {
	f := newSetupFix(t)
	f.m.sync()
	f.look()
	f.wantStates("tokens todo, runtime todo, first_issue todo")
	for id, who := range map[string]string{"tokens": "person", "runtime": "groundcrew", "first_issue": "person"} {
		if s := f.step(id); s.Who != who || s.Say == "" {
			t.Errorf("%+v", s)
		}
	}
	if s := f.step("tokens").Say; s != "Open the portal. The page Setup shows your step: give the address of your Multica and two tokens." {
		t.Errorf("say %q", s)
	}
}

// A person connects a new Multica on the page.
func TestSetupGood(t *testing.T) {
	f := newSetupFix(t)
	f.use()
	f.want("tokens", "done", "")
	f.want("runtime", "running", "The Multica daemon starts.")
	f.look()
	f.want("runtime", "running", "The Multica daemon starts.")
	f.report("starting", "", "")
	f.want("runtime", "running", "The Multica daemon starts.")
	f.report("running", "d1", "")
	f.want("runtime", "running", "The Multica daemon runs. Groundcrew waits for the runtime in Multica.")
	f.srv.mu.Lock()
	f.srv.spaces = append(f.srv.spaces, &skillSrvSpace{id: "w2", name: "Beta", roles: map[string]string{"ua": "member"}, runtimes: f.sp.runtimes},
		&skillSrvSpace{id: "w3", name: "Gamma", roles: map[string]string{"ua": "member"}})
	f.srv.mu.Unlock()
	f.look()
	f.want("runtime", "done", "Multica shows the runtime groundcrew in 2 workspaces.")
	f.want("first_issue", "todo", "")
	for _, id := range []string{"tokens", "runtime", "first_issue"} {
		if s := f.step(id); (s.State == "done") != (s.Say == "") {
			t.Errorf("say of %+v", s)
		}
	}
	if len(f.srv.takeWrites()) != 0 {
		t.Error("the check wrote to Multica")
	}
}

func TestSetupRefusedTokens(t *testing.T) {
	const daemon = "Multica refused the token for the daemon (HTTP 401). Give a new token"
	const broker = "Multica refused the token for the broker (HTTP 401). Give a new token"
	for name, c := range map[string]struct {
		bad  []string
		want string
	}{
		"daemon": {[]string{tokA}, daemon + "#."},
		"broker": {[]string{tokB}, broker + "#."},
		"both":   {[]string{tokA, tokB}, daemon + "#. " + broker + "#."},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSetupFix(t)
			f.use()
			for _, token := range c.bad {
				f.user(token, "")
			}
			f.look()
			f.want("tokens", "failed", strings.ReplaceAll(c.want, "#", ""))
			f.want("runtime", "failed", strings.ReplaceAll(c.want, "#", " in the step above"))
			if s := f.step("tokens").Say; !strings.HasPrefix(s, "Open the portal. The page Setup shows your step: ") {
				t.Errorf("say %q", s)
			}
			// New settings end it, before the next check.
			f.user(tokA, "ua")
			f.use()
			f.want("tokens", "done", "")
			f.want("runtime", "running", "The Multica daemon starts.")
		})
	}
}

func TestSetupRuntimeFailed(t *testing.T) {
	offline := Runtime{ID: "r1", DaemonID: "d1", Status: "offline", OwnerID: "ua"}
	other := Runtime{ID: "r1", DaemonID: "d1", Status: "offline", OwnerID: "uz"}
	const cannotSee = "The broker token cannot see the runtime. Use a token of the same user, or of an admin."
	const otherUser = "This runtime belongs to another Multica user."
	for name, c := range map[string]struct {
		prepare func(f *setupFix)
		now     string // "": it runs in the first 3 minutes
		after   string
	}{
		"supervisor": {func(f *setupFix) { f.report("failed", "", "exec format error") }, "exec format error", "exec format error"},
		"starts again after an error": {func(f *setupFix) {
			f.report("failed", "", "exec format error")
			f.report("starting", "", "")
		}, "exec format error", "exec format error"},
		"no text": {func(f *setupFix) { f.report("failed", "", "") }, "The Multica daemon failed.", "The Multica daemon failed."},
		"control characters": {func(f *setupFix) { f.report("failed", "", "\x1b[31mbad\x1b[0m\n"+strings.Repeat("x", 400)) },
			"[31mbad[0m " + strings.Repeat("x", 287), "[31mbad[0m " + strings.Repeat("x", 287)},
		"no workspace": {func(f *setupFix) {
			f.report("running", "d1", "")
			f.srv.mu.Lock()
			f.srv.users[tokA] = "alone"
			f.srv.mu.Unlock()
			f.runtimes()
		}, "The user of the daemon token is in no workspace.", "The user of the daemon token is in no workspace."},
		"cannot see": {func(f *setupFix) { f.report("running", "d9", "") }, cannotSee, cannotSee},
		"other user, by the text": {func(f *setupFix) {
			f.report("failed", "", "register: HTTP 403: this daemon's runtimes are registered to another user; remove them")
		}, otherUser, otherUser},
		"other user, by the owner": {func(f *setupFix) {
			f.report("running", "d1", "")
			f.look()
			f.runtimes(other)
			f.report("failed", "", "failed to register runtimes")
		}, otherUser, otherUser},
		"no report":     {func(f *setupFix) { f.runtimes(offline) }, "", "The Multica daemon did not report in 3 minutes."},
		"starts slowly": {func(f *setupFix) { f.report("starting", "", "") }, "", "The Multica daemon did not start in 3 minutes."},
		"offline": {func(f *setupFix) {
			f.report("running", "d1", "")
			f.runtimes(offline)
		}, "", "Multica shows the runtime as offline."},
		"other user, not failed": {func(f *setupFix) {
			f.report("running", "d1", "")
			f.runtimes(other)
		}, "", otherUser},
		"no answer": {func(f *setupFix) {
			f.report("running", "d1", "")
			f.srv.before = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(503); return true }
		}, "", "Multica does not answer: HTTP 503."},
		"no answer, and the daemon failed": {func(f *setupFix) {
			f.report("failed", "", "level=error msg=x")
			f.srv.before = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(503); return true }
		}, "Multica does not answer: HTTP 503.", "Multica does not answer: HTTP 503."},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSetupFix(t)
			f.use()
			c.prepare(f)
			f.look()
			s := f.step("runtime")
			if c.now == "" && (s.State != "running" || s.Detail == "") || c.now != "" && (s.State != "failed" || s.Detail != c.now) || s.Say == "" {
				t.Errorf("now %+v, want %q", s, c.now)
			}
			f.later.Store(int64(3*time.Minute + time.Second))
			f.look()
			s = f.step("runtime")
			if s.State != "failed" || s.Detail != c.after || s.Say == "" || s.Who != "groundcrew" {
				t.Errorf("after 3 minutes %+v, want %q", s, c.after)
			}
			f.want("tokens", "done", "")
		})
	}
}

// Multica can stop after the runtime was online.
func TestSetupGoesOfflineAndComesBack(t *testing.T) {
	f := newSetupFix(t)
	f.online()
	f.later.Store(int64(time.Hour))
	f.look()
	f.want("runtime", "done", "Multica shows the runtime groundcrew in 1 workspace.")
	f.srv.mu.Lock()
	f.srv.before = func(w http.ResponseWriter, _ *http.Request) bool { w.WriteHeader(502); return true }
	f.srv.mu.Unlock()
	f.look()
	f.want("runtime", "running", "Multica does not answer: HTTP 502. Groundcrew tries it again.")
	f.want("tokens", "done", "")
	f.later.Store(int64(time.Hour + 4*time.Minute))
	f.look()
	f.want("runtime", "failed", "Multica does not answer: HTTP 502.")
	f.srv.mu.Lock()
	f.srv.before = nil
	f.srv.mu.Unlock()
	f.look()
	f.want("runtime", "done", "Multica shows the runtime groundcrew in 1 workspace.")
	// The report of the supervisor counts at once, with no new check.
	f.report("failed", "", "The daemon does not answer on its health port.")
	f.want("runtime", "failed", "The daemon does not answer on its health port.")
	f.report("running", "d1", "")
	f.want("runtime", "done", "Multica shows the runtime groundcrew in 1 workspace.")
}

// A backend that hangs does not slow the page.
func TestSetupViewDoesNotWait(t *testing.T) {
	f := newSetupFix(t)
	hang := make(chan struct{})
	asked := make(chan struct{}, 100)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		select {
		case <-hang:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(hang) })
	usePage(t, f.set, Config{BaseURL: srv.URL, DaemonToken: tokA, BrokerToken: tokB})
	f.m.limit = 100 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.m.Run(ctx); close(done) }()
	<-asked
	begin := time.Now()
	for range 20 {
		f.cards()
	}
	if d := time.Since(begin); d > time.Second {
		t.Errorf("20 pages took %s", d)
	}
	f.waitDetail("runtime", "Multica does not answer: no answer in 100ms. Groundcrew tries it again.")
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run does not end")
	}
	// The backend is off.
	srv.CloseClientConnections()
	off := httptest.NewServer(nil)
	off.Close()
	usePage(t, f.set, Config{BaseURL: off.URL, DaemonToken: tokA, BrokerToken: tokB})
	f.m.sync()
	f.look()
	if s := f.step("runtime"); s.State != "running" || s.Detail != "Multica does not answer: the connection was refused. Groundcrew tries it again." {
		t.Errorf("%+v", s)
	}
}

func (f *setupFix) waitDetail(id, detail string) {
	f.t.Helper()
	var s step
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if s = f.step(id); s.Detail == detail {
			return
		}
	}
	f.t.Fatalf("step %+v, want the detail %q", s, detail)
}

// The background checks are frequent only while the connection does not work.
func TestSetupRun(t *testing.T) {
	f := newSetupFix(t)
	f.m.tick, f.m.rest = 10*time.Millisecond, time.Hour
	var on atomic.Int64
	f.set.SetOff = func(_ context.Context, off bool) error {
		if off {
			t.Error("the adapter says that the person took Multica away")
		}
		if on.Add(1) == 1 {
			return errors.New("the broker does not answer")
		}
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.m.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(50 * time.Millisecond)
	if n := f.srv.count(); n != 0 || on.Load() != 0 {
		t.Errorf("%d requests, and %d to the broker, with no settings", n, on.Load())
	}
	f.user(tokB, "ua")
	usePage(t, f.set, Config{BaseURL: f.srv.URL, DaemonToken: tokA, BrokerToken: tokB})
	for end := time.Now().Add(10 * time.Second); f.srv.count() < 20; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no checks")
		}
	}
	f.report("running", "d1", "")
	f.waitDetail("runtime", "Multica shows the runtime groundcrew in 1 workspace.")
	time.Sleep(100 * time.Millisecond)
	n := f.srv.count()
	time.Sleep(200 * time.Millisecond)
	if d := f.srv.count() - n; d != 0 {
		t.Errorf("%d requests while the connection works", d)
	}
	if on.Load() != 2 {
		t.Errorf("the broker got %d times that there is a connection, want 2: one with a fault, one good", on.Load())
	}
	// A failure makes the checks frequent again.
	f.report("failed", "", "x")
	for end := time.Now().Add(10 * time.Second); f.srv.count() == n; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no check after a failure")
		}
	}
}

func (s *skillSrv) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

func TestIssueStep(t *testing.T) {
	f := newSetupFix(t)
	const look = " Open the issue in Multica to see the cause."
	for _, c := range []struct {
		first              adapter.FirstTask
		state, detail, say string
	}{
		{adapter.FirstTask{}, "todo", "", "give an issue to this agent"},
		{adapter.FirstTask{State: "running"}, "running", "A run of an issue is active.", "after some seconds"},
		{adapter.FirstTask{State: "failed", Exit: 1}, "failed", "The run ended with exit code 1." + look, "Open the issue in Multica to see the cause"},
		{adapter.FirstTask{State: "failed", Exit: -1}, "failed", "The run ended with no exit code." + look, "Open the issue in Multica to see the cause"},
		{adapter.FirstTask{State: "not_started"}, "failed", `The run did not start. Look at "Needs you" on the page Now.`, `"Needs you" on the page Now`},
		{adapter.FirstTask{State: "passed"}, "done", "The first issue passed.", ""},
	} {
		f.first = c.first
		f.want("first_issue", c.state, c.detail)
		if s := f.step("first_issue"); s.Who != "person" || !strings.Contains(s.Say, c.say) || c.say == "" && s.Say != "" {
			t.Errorf("%+v: %+v", c.first, s)
		}
	}
}

// The results are for one Multica.
func TestSetupOtherMultica(t *testing.T) {
	other := Config{BaseURL: "http://127.0.0.1:1", DaemonToken: tokA, BrokerToken: tokB}
	for name, c := range map[string]struct {
		change       func(f *setupFix)
		runtimeStays bool
		since        bool // the runs of before do not count for the first issue
	}{
		"removed, then a different one": {func(f *setupFix) {
			remove(t, f.set)
			f.m.sync()
			f.wantStates("tokens todo, runtime todo, first_issue todo")
			f.start() // and a start of the adapter between them
			f.m.sync()
			usePage(t, f.set, other)
		}, false, true},
		"a different address": {func(f *setupFix) { usePage(t, f.set, other) }, false, true},
		// A daemon with a new token starts again.
		"a new daemon token": {func(f *setupFix) {
			usePage(t, f.set, Config{BaseURL: f.srv.URL, DaemonToken: tokB, BrokerToken: tokB})
		}, false, true},
		// A new broker token does not start the daemon again, so everything stays.
		"a new broker token": {func(f *setupFix) {
			f.user(tokA, "ua")
			usePage(t, f.set, Config{BaseURL: f.srv.URL, DaemonToken: tokA, BrokerToken: tokA})
		}, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSetupFix(t)
			f.online()
			before := time.Now()
			c.change(f)
			for _, when := range []string{"at once", "after the next check"} {
				if s := f.step("runtime"); (s.State == "done") != (c.runtimeStays && when != "at once") {
					t.Errorf("%s: %+v", when, s)
				}
				f.m.sync()
				f.look()
			}
			page, err := f.mp.Page(context.Background(), adapter.PageParams{})
			must(t, err)
			if got := page.Since.After(before); got != c.since {
				t.Errorf("since %s, the change was after %s", page.Since, before)
			}
		})
	}
}

// An installation that files set up, with an earlier version of the broker.
func TestSetupOldInstallation(t *testing.T) {
	f := newSetupFix(t)
	f.set.Env = Env{BaseURL: f.srv.URL + "/", DaemonToken: tokA, BrokerToken: tokA}
	f.start()
	noFailed := func(when string) {
		t.Helper()
		if s := f.states(); strings.Contains(s, "failed") {
			t.Errorf("%s: %s", when, s)
		}
	}
	noFailed("before the first check")
	f.m.sync()
	f.look()
	noFailed("before the report")
	f.report("failed", "", "dial tcp: connection refused") // Multica starts also
	noFailed("after the start of the computer")
	f.report("running", "d1", "")
	f.look()
	const done = "tokens done, runtime done, first_issue todo, sandboxes done"
	f.wantStates(done)
	// At the next start, Multica tells it before the daemon reports.
	f.start()
	f.m.sync()
	f.look()
	f.wantStates(done)
	// But a daemon that then says that it failed is not hidden for ever.
	f.report("failed", "", "bad")
	f.later.Store(int64(4 * time.Minute))
	f.want("runtime", "failed", "bad")
}

// With file settings, the daemon can use a sign-in of the person. Then the
// token of the file has no meaning.
func TestSetupFileTokens(t *testing.T) {
	f := newSetupFix(t)
	f.set.Env = Env{BaseURL: f.srv.URL, DaemonToken: mulBad, BrokerToken: tokA}
	f.start()
	f.m.sync()
	f.report("running", "d1", "")
	f.look()
	f.want("tokens", "done", "")
	f.want("runtime", "done", "Multica shows the runtime groundcrew in 1 workspace.")
	f.runtimes(Runtime{ID: "r1", DaemonID: "d1", Status: "offline"})
	f.look()
	f.want("tokens", "done", "")
	f.later.Store(int64(4 * time.Minute))
	f.want("tokens", "failed", "Multica refused the token for the daemon (HTTP 401). Give a new token.")

	f.later.Store(0)
	f.set.Env = Env{BaseURL: f.srv.URL, BrokerToken: tokA}
	f.start()
	f.m.sync()
	f.report("failed", "", "There is no token for the daemon.")
	f.look()
	f.want("tokens", "todo", "There is no token for the daemon.")
	f.want("runtime", "failed", "There is no token for the daemon.")

	f.set.Env = Env{BaseURL: f.srv.URL, DaemonToken: tokA}
	f.start()
	f.m.sync()
	f.report("running", "d1", "")
	f.look()
	f.want("tokens", "todo", "There is no token for the broker.")
	f.want("runtime", "todo", "Groundcrew waits for the Multica settings.")
	f.wantStates("tokens todo, runtime todo, first_issue todo")
}

// Saved settings that cannot be used are not removed settings.
func TestSetupFault(t *testing.T) {
	f := newSetupFix(t)
	f.online()
	f.first = adapter.FirstTask{State: "passed"}
	good, err := os.ReadFile(f.set.File)
	must(t, err)
	must(t, os.WriteFile(f.set.File, []byte("{"), 0o600))
	f.start()
	f.m.sync()
	f.look()
	f.wantStates("tokens failed, runtime todo, first_issue done")
	if s := f.step("tokens"); !strings.HasPrefix(s.Detail, "The saved Multica settings cannot be used: the file ") {
		t.Errorf("%+v", s)
	}
	must(t, os.WriteFile(f.set.File, good, 0o600))
	f.start()
	f.m.sync()
	f.report("running", "d1", "")
	f.look()
	f.wantStates("tokens done, runtime done, first_issue done, sandboxes done")
}

// The names come from other people.
func TestSetupDeviceName(t *testing.T) {
	for info, want := range map[string]string{
		"a\x1b[31m\nb\u202e · 0.17.1":    "Multica shows the runtime a[31m b in 1 workspace.",
		strings.Repeat("é", 90) + " · 1": "Multica shows the runtime " + strings.Repeat("é", 60) + "… in 1 workspace.",
		"":                               "Multica shows the runtime in 1 workspace.",
	} {
		f := newSetupFix(t)
		f.runtimes(Runtime{ID: "r1", DaemonID: "d1", Status: "online", OwnerID: "ua", DeviceInfo: info})
		f.use()
		f.report("running", "d1", "")
		f.look()
		f.want("runtime", "done", want)
	}
}

// A new broker process gives the daemon the same settings, so the supervisor
// (which does not compare the generation) keeps the daemon.
func TestSetupBrokerStartKeepsTheDaemon(t *testing.T) {
	f := newSetupFix(t)
	f.use()
	file := &Settings{File: filepath.Join(t.TempDir(), "none"), Env: Env{BaseURL: "http://m.example", AppURL: "http://w.example", DaemonToken: tokA, BrokerToken: tokB}}
	for _, set := range []*Settings{f.set, file} {
		before, _, err := set.daemonNow()
		must(t, err)
		after, _, err := again(set).daemonNow()
		must(t, err)
		after.Generation = before.Generation
		if after != before || !after.On {
			t.Errorf("before %+v, after %+v", before, after)
		}
	}
}

// The daemon starts again a long time after the runtime was online: it has
// 3 minutes again, and a retry does not start the time again.
func TestSetupDaemonStartsAgain(t *testing.T) {
	const starts = "The Multica daemon starts."
	online := "Multica shows the runtime groundcrew in 1 workspace."
	offline := Runtime{ID: "r1", DaemonID: "d1", Status: "offline", OwnerID: "ua"}
	f := newSetupFix(t)
	f.online()
	f.later.Store(int64(time.Hour))
	f.report("starting", "", "")
	f.want("runtime", "running", starts)
	f.look() // Multica still says online
	f.want("runtime", "running", starts)
	f.runtimes(offline)
	f.look()
	f.want("runtime", "running", starts)
	f.later.Store(int64(time.Hour + 2*time.Minute))
	f.report("starting", "", "")
	f.want("runtime", "running", starts)
	f.later.Store(int64(time.Hour + 4*time.Minute))
	f.report("starting", "", "")
	f.want("runtime", "failed", "The Multica daemon did not start in 3 minutes.")
	// It runs at last: Multica gets time to show it.
	f.report("running", "d1", "")
	f.want("runtime", "running", "The Multica daemon runs. Groundcrew waits for the runtime in Multica.")
	f.runtimes(Runtime{ID: "r1", DaemonID: "d1", Status: "online", OwnerID: "ua", DeviceInfo: "groundcrew · 0.17.1"})
	f.look()
	f.want("runtime", "done", online)

	// The daemon has a sign-in of the person, and the token of the file is dead.
	f = newSetupFix(t)
	f.set.Env = Env{BaseURL: f.srv.URL, DaemonToken: mulBad, BrokerToken: tokA}
	f.start()
	f.m.sync()
	f.report("running", "d1", "")
	f.look()
	f.want("runtime", "done", online)
	f.later.Store(int64(time.Hour))
	f.runtimes(offline)
	for _, look := range []bool{false, true} {
		f.report("starting", "", "")
		if look {
			f.look()
		}
		f.want("tokens", "done", "")
		f.want("runtime", "running", starts)
	}
	// A real error of the daemon is not hidden by the dead token.
	f.report("failed", "", "exec format error")
	const refused, daemon = "Multica refused the token for the daemon (HTTP 401). Give a new token", " The error of the daemon: exec format error"
	f.want("tokens", "failed", refused+"."+daemon)
	f.want("runtime", "failed", refused+" in the step above."+daemon)
}

// The time and the faults, with no Multica.
func TestMulticaFacts(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
	report := func(state, last string, since time.Time) *DaemonReport {
		return &DaemonReport{State: state, DaemonID: map[bool]string{true: "d1"}[state == "running"], LastError: last, Since: since}
	}
	good, dead := lookResult{daemonID: "d1", spaces: 1, seen: true}, lookResult{daemonID: "d1", seen: true, daemonCode: 401}
	deadOnline := dead
	deadOnline.spaces = 1
	for name, c := range map[string]struct {
		facts knownFacts
		want  string // late, online, refused, the fault
	}{
		"broker starts":                       {knownFacts{began: ago(1)}, ""},
		"broker starts, no report":            {knownFacts{began: ago(4)}, "late "},
		"exactly 3 minutes":                   {knownFacts{began: ago(3)}, "late "},
		"broker starts, online":               {knownFacts{began: ago(1), look: good}, "online "},
		"changed, online, no report":          {knownFacts{began: ago(60), changed: ago(1), look: good}, ""},
		"changed long ago":                    {knownFacts{began: ago(60), changed: ago(4)}, "late "},
		"online for an hour":                  {knownFacts{began: ago(60), report: report("running", "", ago(59)), look: good}, "late online "},
		"other daemon":                        {knownFacts{began: ago(1), report: report("running", "", ago(1)), look: lookResult{daemonID: "d2", spaces: 1}}, ""},
		"starts again":                        {knownFacts{began: ago(60), report: report("starting", "", ago(1)), look: good}, ""},
		"starts for a long time":              {knownFacts{began: ago(60), report: report("starting", "", ago(4)), look: good}, "late "},
		"offline since a short time":          {knownFacts{began: ago(60), down: ago(1), report: report("running", "", ago(59))}, ""},
		"error in the first minutes":          {knownFacts{began: ago(1), report: report("failed", "x", ago(1))}, ""},
		"error after a save":                  {knownFacts{began: ago(2), changed: ago(1), report: report("failed", "x", ago(1))}, "x"},
		"error later":                         {knownFacts{began: ago(60), report: report("failed", "x", ago(1))}, "x"},
		"error, starts again":                 {knownFacts{began: ago(60), report: report("starting", "x", ago(1))}, "x"},
		"error with no text":                  {knownFacts{began: ago(60), report: report("failed", "", ago(1))}, "The Multica daemon failed."},
		"no token in the first minutes":       {knownFacts{began: ago(1), report: report("failed", errDaemonToken, ago(1))}, errDaemonToken},
		"file, dead token, online":            {knownFacts{began: ago(60), file: true, report: report("running", "", ago(59)), look: deadOnline}, "late online "},
		"file, dead token, starts again":      {knownFacts{began: ago(60), file: true, report: report("starting", "", ago(1)), look: dead}, ""},
		"file, dead token, starts for long":   {knownFacts{began: ago(60), file: true, report: report("starting", "", ago(4)), look: dead}, "late refused "},
		"file, dead token, error":             {knownFacts{began: ago(60), file: true, report: report("failed", "x", ago(1)), look: dead}, "refused x"},
		"page, dead token, online":            {knownFacts{began: ago(60), report: report("running", "", ago(59)), look: deadOnline}, "late online refused "},
		"page, dead token, in the first time": {knownFacts{began: ago(1), look: dead}, "refused "},
	} {
		c.facts.now = now
		v := c.facts.judge()
		got := ""
		for _, p := range []struct {
			on   bool
			text string
		}{{v.late, "late "}, {v.online, "online "}, {v.refused, "refused "}, {true, v.fault}} {
			if p.on {
				got += p.text
			}
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestMulticaCause(t *testing.T) {
	wrap := func(err error) error { return fmt.Errorf("multica: workspaces request: %w", err) }
	for want, err := range map[string]error{
		"the connection was refused":                            wrap(&net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}),
		"the name is not known":                                 wrap(&net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "multica-private.invalid", Server: "127.0.0.11:53", IsNotFound: true}}),
		"the network has no way to it":                          wrap(&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}),
		"the TLS certificate is not good":                       wrap(&tls.CertificateVerificationError{Err: x509.HostnameError{Certificate: &x509.Certificate{}, Host: "multica-private.invalid"}}),
		"no answer in 10 seconds":                               wrap(context.DeadlineExceeded),
		"HTTP 503":                                              &statusError{What: "workspaces", Status: 503},
		"the request failed, or the answer is not from Multica": errors.New("multica: bad workspaces JSON from multica-private.invalid"),
	} {
		if got := requestCause(err, 10*time.Second); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}

// No open step tells the address: the steps go to agents also.
func TestSetupStepsHaveNoAddress(t *testing.T) {
	f := newSetupFix(t)
	f.online()
	f.srv.Close()
	host := strings.TrimPrefix(f.srv.URL, "http://")
	f.report("failed", "", `Get "`+f.srv.URL+`/api/me": dial tcp `+host+`: connect: connection refused`)
	check := func(id, detail string) {
		t.Helper()
		f.want(id, "failed", detail)
		for _, c := range f.cards() {
			if c.State != "failed" {
				continue // the card "tokens" is done: it shows the address to the person
			}
			b, err := json.Marshal(c)
			must(t, err)
			if strings.Contains(string(b), "127.0.0.1") {
				t.Errorf("the card has the address: %s", b)
			}
		}
	}
	check("runtime", `Get "[address]": dial tcp [address]: connect: connection refused`)
	f.look()
	check("runtime", "Multica does not answer: the connection was refused.")
	// The end of a long text can be a part of a host name.
	f.m.last = nil
	f.report("failed", "", strings.Repeat("a ", 140)+"dial multica-private-host.example.com")
	if s := f.step("runtime"); strings.Contains(s.Detail, "multica-private") {
		t.Errorf("%+v", s)
	}
}
