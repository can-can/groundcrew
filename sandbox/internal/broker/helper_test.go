package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// helperFix is the portal with a helper and two adapters of folders: acme and beta.
type helperFix struct {
	*onboardingFix
	h    *Helper
	gate *Adapters
	at   time.Time // the time of the helper
}

func newHelperFix(t *testing.T) *helperFix {
	t.Helper()
	f := &helperFix{onboardingFix: newOnboardingFix(t, checkGood), at: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	manifests := t.TempDir()
	for name, title := range map[string]string{"acme": "The Acme", "beta": "Beta"} {
		must(t, os.MkdirAll(filepath.Join(manifests, name), 0o755))
		must(t, os.WriteFile(filepath.Join(manifests, name, "manifest.json"),
			[]byte(`{"protocol":"gc-adapter.v1","platform":"`+name+`","title":"`+title+`","kinds":{"task":["task_state"]}}`), 0o644))
	}
	f.gate = &Adapters{ManifestDir: manifests, SecretsDir: f.secrets, Dir: t.TempDir(), Removed: f.s.ForgetPart}
	f.a.Platforms = NewPlatforms(f.gate.Load()...)
	f.h = f.again()
	f.a.Helper = f.h
	f.coreDone()
	srv := httptest.NewServer(AdminHandler(f.a, pageKey))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

// again is the helper service after a new start of the broker.
func (f *helperFix) again() *Helper {
	file := filepath.Join(f.t.TempDir(), "settings", "helper.json")
	if f.h != nil {
		file = f.h.File
	}
	return &Helper{File: file, A: f.a, Now: func() time.Time { return f.at }}
}

// there is a helper that asked for work a moment ago.
func (f *helperFix) there(h *Helper) {
	f.t.Helper()
	if j, ok := h.Next(noWait()); ok {
		f.t.Fatalf("there is work: %+v", j)
	}
}

// noWait is a context of a caller that does not wait.
func noWait() context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	context.AfterFunc(ctx, cancel)
	return ctx
}

func (f *helperFix) install(name string) {
	f.t.Helper()
	must(f.t, os.WriteFile(filepath.Join(f.secrets, "adapter_"+name+"_token"), []byte(acmeToken+"\n"), 0o600))
}

// connect gives the adapter a stream.
func (f *helperFix) connect(name string) {
	pl, _ := f.a.Platforms.get(name)
	r := pl.(*remotePlatform)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conn = &adapterConn{closed: make(chan struct{}), calls: make(chan adapter.Call, 9), waits: map[string]*adapterWait{}}
}

func wantWork(t *testing.T, w *AdapterWork, want AdapterWork) {
	t.Helper()
	if w == nil || *w != want {
		t.Errorf("the work: %+v, want %+v", w, want)
	}
}

func TestHelperJob(t *testing.T) {
	f := newHelperFix(t)
	f.there(f.h)
	must(t, f.h.Ask("add", "acme"))
	wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "running", Text: "Waiting for the setup helper"})
	if w := f.h.Work("beta"); w != nil {
		t.Errorf("work for a different platform: %+v", w)
	}
	j, ok := f.h.Next(context.Background())
	if !ok || j != (HelperJob{Action: "add", Platform: "acme"}) {
		t.Fatalf("the job: %+v %v", j, ok)
	}
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "running", Text: "Getting the adapter", Done: 5, Total: 20}))
	wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "running", Text: "Getting the adapter", Done: 5, Total: 20})
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "done"}))
	if w := f.h.Work("acme"); w != nil {
		t.Errorf("work after the end: %+v", w)
	}

	// A fault stays until the next click. It has no secret, no address and no control character.
	must(t, f.h.Ask("add", "acme"))
	_, _ = f.h.Next(context.Background())
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "failed", Text: "no\x1b[31m space", Output: "a\nghp_" + strings.Repeat("a", 36) + " at 10.1.2.3\n" + strings.Repeat("long ", 2000)}))
	w := f.h.Work("acme")
	if w == nil || w.State != "failed" || strings.ContainsAny(w.Text, "\x1b\n") || !strings.HasPrefix(w.Output, "a\n") || strings.Contains(w.Output, "ghp_a") || strings.Contains(w.Output, "10.1.2.3") || len(w.Output) > 4200 {
		t.Errorf("the fault: %+v", w)
	}
	must(t, f.h.Ask("add", "acme"))
	wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "running", Text: "Waiting for the setup helper"})
}

// The cause of a fault is at the end: of a line, and of the output.
func TestHelperOutput(t *testing.T) {
	long := "Error response from daemon: " + strings.Repeat("sha256 ", 100) + "connect: connection refused"
	if out := helperLines("first\n" + long); !strings.HasPrefix(out, "first\nError response from daemon: ") || !strings.HasSuffix(out, "connect: connection refused") || len(out) > 400 {
		t.Errorf("a long line: %q", out)
	}
	out := helperLines(strings.Repeat(strings.Repeat("word ", 50)+"\n", 30) + "onboard: the cause")
	if !strings.HasSuffix(out, "\nonboard: the cause") || !strings.HasPrefix(out, "word ") || len(out) > helperOutput || len(out) < helperOutput-300 {
		t.Errorf("a long output has %d bytes: %q", len(out), out)
	}
}

// The helper hears of a click at once.
func TestHelperNextWaits(t *testing.T) {
	f := newHelperFix(t)
	got := make(chan HelperJob, 1)
	go func() {
		j, _ := f.h.Next(context.Background())
		got <- j
	}()
	for end := time.Now().Add(5 * time.Second); !f.h.Here() && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	must(t, f.h.Ask("add", "beta"))
	select {
	case j := <-got:
		if j != (HelperJob{Action: "add", Platform: "beta"}) {
			t.Errorf("the job: %+v", j)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait did not end")
	}
}

// A stop of the broker does not wait for the helper.
func TestHelperWaitEndsWithTheBroker(t *testing.T) {
	f := newHelperFix(t)
	ctx, stop := context.WithCancel(context.Background())
	f.h.Ctx = ctx
	end := make(chan bool, 1)
	go func() {
		_, ok := f.h.Next(context.Background())
		end <- ok
	}()
	for !f.h.Here() {
		time.Sleep(time.Millisecond)
	}
	stop()
	select {
	case ok := <-end:
		if ok {
			t.Error("a job at the stop")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the wait did not end")
	}
}

func TestHelperRefuses(t *testing.T) {
	f := newHelperFix(t)
	refused := func(what string, err error, text string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: %v, want %q", what, err, text)
		}
	}
	var busy errBusy
	err := f.h.Ask("add", "acme")
	refused("no helper", err, "The setup helper does not answer.")
	if !errors.As(err, &busy) || !strings.Contains(err.Error(), "sh scripts/onboard.sh platform add acme") {
		t.Errorf("no helper: %T %v", err, err)
	}
	f.there(f.h)
	for _, name := range []string{"", "nobody", "acme beta", "../acme", "acme;id"} {
		if err := f.h.Ask("add", name); !errors.Is(err, errNone) {
			t.Errorf("add %q: %v", name, err)
		}
	}
	var bad errBadInput
	if err := f.h.Ask("update", "acme"); !errors.As(err, &bad) {
		t.Errorf("a different action: %v", err)
	}
	refused("remove of an adapter that is not there", f.h.Ask("remove", "acme"), "The adapter of The Acme is not installed.")

	// One job at a time.
	must(t, f.h.Ask("add", "beta"))
	refused("the same click again", f.h.Ask("add", "beta"), "The setup helper adds the adapter of Beta now.")
	refused("a second job", f.h.Ask("add", "acme"), "The setup helper adds the adapter of Beta now.")
	j, _ := f.h.Next(context.Background())
	refused("a note about a different job", f.h.Note(HelperNote{HelperJob: HelperJob{"add", "acme"}, State: "done"}), "not the job")
	if err := f.h.Note(HelperNote{HelperJob: j, State: "wild"}); !errors.As(err, &bad) {
		t.Errorf("a wrong state: %v", err)
	}
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "done"}))
	refused("a note with no job", f.h.Note(HelperNote{HelperJob: j, State: "running"}), "not the job")

	// An adapter that works needs no add. One that does not answer can start again.
	f.install("acme")
	must(t, f.h.Ask("add", "acme"))
	j, _ = f.h.Next(context.Background())
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "done"}))
	f.connect("acme")
	refused("add of an installed adapter", f.h.Ask("add", "acme"), "The adapter of The Acme is installed.")

	// The runs of the platform continue: they need the adapter.
	f.svc.(*watch).begin(acmeKey("t1"), "claude")
	refused("remove with a run", f.h.Ask("remove", "acme"), "1 run of The Acme")
}

// The add of an adapter can start the broker again: the job continues.
func TestHelperAfterANewStartOfTheBroker(t *testing.T) {
	f := newHelperFix(t)
	f.there(f.h)
	must(t, f.h.Ask("add", "acme"))
	j, _ := f.h.Next(context.Background())
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "running", Text: "Starting the adapter"}))
	f.at = f.at.Add(5 * time.Minute) // a slow start
	h := f.again()
	f.a.Helper = h
	wantWork(t, h.Work("acme"), AdapterWork{Action: "add", State: "running", Text: "Starting the adapter"})
	must(t, h.Note(HelperNote{HelperJob: j, State: "running", Text: "The adapter answers"}))
	must(t, h.Note(HelperNote{HelperJob: j, State: "done"}))
	if w := f.again().Work("acme"); w != nil {
		t.Errorf("work after the end: %+v", w)
	}
}

// At the end of an update, a new helper takes the place of the one that waits for this
// end. The new one gets the job again.
func TestHelperWaitsForAnUpdate(t *testing.T) {
	f := newHelperFix(t)
	f.there(f.h)
	must(t, f.h.Ask("add", "acme"))
	j, _ := f.h.Next(context.Background())
	const text = "Waiting for the end of the install or update"
	for range 30 { // longer than the time limit of a helper that says nothing
		must(t, f.h.Note(HelperNote{HelperJob: j, State: "waiting", Text: text}))
		wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "running", Text: text})
		f.at = f.at.Add(5 * time.Second)
	}
	if got, ok := f.again().Next(noWait()); !ok || got != j {
		t.Errorf("the job of the new helper: %+v %v", got, ok)
	}
}

// A question for work can stay open when its helper is gone already. This one also gets
// the job of the next click, but it tells nothing about it.
func TestHelperGivesAJobUntilTheFirstNote(t *testing.T) {
	f := newHelperFix(t)
	f.there(f.h)
	must(t, f.h.Ask("add", "acme"))
	for _, who := range []string{"the helper that is gone", "the new helper"} {
		if j, ok := f.h.Next(noWait()); !ok || j != (HelperJob{"add", "acme"}) {
			t.Errorf("%s: %+v %v", who, j, ok)
		}
		wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "running", Text: "Waiting for the setup helper"})
	}
	// A helper that stops at the start of each job does not get it without an end.
	f.at = f.at.Add(70 * time.Second)
	f.there(f.h)
	wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "failed", Text: "The setup helper stopped before the end."})
}

// A run can start between the click and the start of a remove.
func TestHelperRemoveWithANewRun(t *testing.T) {
	f := newHelperFix(t)
	f.install("acme")
	f.connect("acme")
	f.there(f.h)
	must(t, f.h.Ask("remove", "acme"))
	f.svc.(*watch).begin(acmeKey("t1"), "claude")
	f.there(f.h)
	wantWork(t, f.h.Work("acme"), AdapterWork{Action: "remove", State: "failed", Text: "1 run of The Acme must end first."})
}

// A file that the broker cannot read does not stop it.
func TestHelperBadFile(t *testing.T) {
	f := newHelperFix(t)
	must(t, os.MkdirAll(filepath.Dir(f.h.File), 0o700))
	must(t, os.WriteFile(f.h.File, []byte("{"), 0o600))
	f.there(f.h)
	must(t, f.h.Ask("add", "acme"))
	files := StateFiles{Helper: f.h.File}
	must(t, files.Check())
	must(t, os.WriteFile(f.h.File, []byte("{"), 0o600))
	if files.Check() == nil {
		t.Error("the check of the state files reads no helper file")
	}
}

func TestHelperThatStopped(t *testing.T) {
	const stopped = "The setup helper stopped before the end."
	f := newHelperFix(t)
	f.there(f.h)
	must(t, f.h.Ask("add", "acme"))
	j, _ := f.h.Next(context.Background())
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "running", Text: "Getting the adapter"}))

	// It says nothing for some time.
	f.at = f.at.Add(50 * time.Second)
	wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "running", Text: "Getting the adapter"})
	f.at = f.at.Add(20 * time.Second)
	wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "failed", Text: stopped})
	if f.h.Here() {
		t.Error("the helper is there")
	}
	// It was only slow.
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "running", Text: "Starting the adapter"}))
	wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "running", Text: "Starting the adapter"})

	// It started again: the old job does not run anymore, and a new one can start.
	f.there(f.h)
	wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "failed", Text: stopped})
	must(t, f.h.Ask("add", "acme"))
	if got, ok := f.h.Next(context.Background()); !ok || got != j {
		t.Errorf("the new job: %+v %v", got, ok)
	}

	// Nobody took a job.
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "done"}))
	must(t, f.h.Ask("add", "acme"))
	f.at = f.at.Add(70 * time.Second)
	wantWork(t, f.h.Work("acme"), AdapterWork{Action: "add", State: "failed", Text: stopped})
}

func TestHelperRoutes(t *testing.T) {
	f := newHelperFix(t)
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/platforms/acme/adapter"}, {"DELETE", "/api/platforms/acme/adapter"}, {"GET", "/api/helper"}, {"POST", "/api/helper"},
	} {
		for _, k := range []string{"", "wrong", testToken} {
			if resp, _ := f.do(c.method, c.path, k, "{}", true); resp.StatusCode != 401 {
				t.Errorf("%s %s with key %q: %d", c.method, c.path, k, resp.StatusCode)
			}
		}
	}
	want := func(method, path, body string, status int, text string) {
		t.Helper()
		if resp, b := f.do(method, path, pageKey, body, true); resp.StatusCode != status || !strings.Contains(b, text) {
			t.Errorf("%s %s: %d %s, want %d %s", method, path, resp.StatusCode, b, status, text)
		}
	}
	want("POST", "/api/platforms/acme/adapter", "", 409, "The setup helper does not answer.")
	f.there(f.h)
	want("POST", "/api/platforms/nobody/adapter", "", 404, "")
	want("DELETE", "/api/platforms/acme/adapter", "", 409, "is not installed")
	if resp, _ := f.do("POST", "/api/platforms/acme/adapter", pageKey, "", false); resp.StatusCode != 403 {
		t.Errorf("a request of a different site: %d", resp.StatusCode)
	}
	want("POST", "/api/platforms/acme/adapter", "", 202, "")
	want("GET", "/api/helper", "", 200, `{"action":"add","platform":"acme"}`)
	want("POST", "/api/helper", "{", 400, "")
	want("POST", "/api/helper", `{"action":"add","platform":"acme","state":"running","text":"Getting the adapter","done":1,"total":2}`, 204, "")
	want("POST", "/api/helper", `{"action":"add","platform":"beta","state":"done"}`, 409, "")
	want("POST", "/api/helper", `{"action":"add","platform":"acme","state":"done"}`, 204, "")

	f.h.waitTime = 10 * time.Millisecond
	want("GET", "/api/helper", "", 204, "")
}

func TestOnboardingAddWithHelper(t *testing.T) {
	f := newHelperFix(t)
	command := "sh scripts/onboard.sh platform add acme"
	must(t, f.s.SetPart("acme", "yes"))
	if s := stepOf(t, f.view(), "acme_add"); s.Act != "" || s.Do != command || s.Who != "terminal" {
		t.Errorf("with no helper: %+v", s)
	}
	must(t, f.s.SetPart("acme", "no"))
	if s := stepOf(t, f.view(), "beta"); s.Act != "" || s.Detail != "Connect Beta so its tasks run in Groundcrew sandboxes." {
		t.Errorf("the question with no helper: %+v", s)
	}

	// With a helper the person clicks. The click is also the choice "yes".
	f.there(f.h)
	for id, state := range map[string]string{"beta": "ask", "acme": "skipped"} {
		if s := stepOf(t, f.view(), id); s.Act != "add_adapter" || s.State != state {
			t.Errorf("the question of %s with a helper: %+v", id, s)
		}
	}
	must(t, f.h.Ask("add", "acme"))
	v := f.view()
	wantParts(t, v, "acme/acme done, acme/acme_add running, beta/beta ask, macos/macos ask")
	wantNext(t, v, "acme_add")
	var busy errBusy
	if err := f.s.SetPart("acme", "no"); !errors.As(err, &busy) {
		t.Errorf("no during the add: %v", err)
	}
	j, _ := f.h.Next(context.Background())
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "running", Text: "Getting the adapter", Done: 5, Total: 20}))
	s := stepOf(t, f.view(), "acme_add")
	if want := (StepView{ID: "acme_add", Part: "acme", Who: "groundcrew", State: "running", Detail: "Getting the adapter", Progress: s.Progress}); s != want || s.Progress == nil || *s.Progress != (StepProgress{Done: 5, Total: 20}) {
		t.Errorf("the step %+v (%+v)\nwant %+v", s, s.Progress, want)
	}

	// The token is there, and the adapter starts: it is not "away".
	f.install("acme")
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "running", Text: "Starting the adapter"}))
	v = f.view()
	wantParts(t, v, "acme/acme done, acme/acme_add running, beta/beta ask, macos/macos ask")
	if s := stepOf(t, v, "acme_add"); s.Detail != "Starting the adapter" || s.Progress != nil {
		t.Errorf("the step: %+v", s)
	}

	// A fault: the cause, the last lines, and the button again.
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "failed", Text: "The adapter did not start.", Output: "line 1\nline 2"}))
	v = f.view()
	wantParts(t, v, "acme/acme done, acme/acme_add failed, beta/beta ask, macos/macos ask")
	want := StepView{ID: "acme_add", Part: "acme", Who: "person", State: "failed", Act: "add_adapter", Do: command, Where: "the Docker host", Detail: "The adapter did not start.", Output: "line 1\nline 2"}
	if s := stepOf(t, v, "acme_add"); s != want {
		t.Errorf("the step %+v\nwant %+v", s, want)
	}

	// The adapter came later, or a person started it in a terminal.
	f.connect("acme")
	pl, _ := f.a.Platforms.get("acme")
	entry := f.a.platformPages().entry("acme")
	entry.at, entry.page = time.Now().Add(time.Hour), &adapter.Page{Cards: []adapter.Card{{ID: "tokens", Title: "Token", Who: "person", State: "todo"}}}
	wantParts(t, f.view(), "acme/acme done, acme/acme_tokens todo, beta/beta ask, macos/macos ask")
	if w := f.a.platformPages().viewFor(pl); w.Adapter != nil || !w.CanRemove {
		t.Errorf("the platform: %+v", w)
	}

	// Beta waits for its button.
	must(t, f.s.SetPart("beta", "yes"))
	want = StepView{ID: "beta_add", Part: "beta", Who: "person", State: "todo", Act: "add_adapter", Do: "sh scripts/onboard.sh platform add beta", Where: "the Docker host", Detail: "This starts the adapter of Beta. Then the next steps come here."}
	if s := stepOf(t, f.view(), "beta_add"); s != want {
		t.Errorf("the step %+v\nwant %+v", s, want)
	}
}

// The page tells what each adapter of Groundcrew is for.
func TestAdapterAbout(t *testing.T) {
	dirs, err := os.ReadDir("../../../adapters")
	must(t, err)
	for _, d := range dirs {
		if _, ok := adapterAbout[d.Name()]; d.IsDir() && !ok {
			t.Errorf("no text about the adapter %s", d.Name())
		}
	}
	if got := aboutAdapter("multica", "Multica"); got != "Connects the Multica that you already run. This does not install Multica." {
		t.Errorf("multica: %q", got)
	}
}

// "Not now" after a fault takes the fault away.
func TestOnboardingNotNowAfterAFault(t *testing.T) {
	f := newHelperFix(t)
	f.there(f.h)
	must(t, f.h.Ask("add", "acme"))
	j, _ := f.h.Next(context.Background())
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "failed", Text: "No space."}))
	must(t, f.s.SetPart("acme", "no"))
	wantParts(t, f.view(), "acme/acme skipped, beta/beta ask, macos/macos ask")
	must(t, f.s.SetPart("acme", "yes"))
	if s := stepOf(t, f.view(), "acme_add"); s.State != "todo" {
		t.Errorf("the step: %+v", s)
	}
}

func TestPlatformListWithHelper(t *testing.T) {
	f := newHelperFix(t)
	f.install("acme")
	f.connect("acme")
	list := func() (v []PlatformView) {
		t.Helper()
		_, b := f.do("GET", "/api/platforms", pageKey, "", true)
		must(t, json.Unmarshal([]byte(b), &v))
		if len(v) != 1 {
			t.Fatalf("the list: %s", b)
		}
		return v
	}
	if v := list()[0]; v.CanRemove || v.Adapter != nil {
		t.Errorf("with no helper: %+v", v)
	}
	f.there(f.h)
	if v := list()[0]; !v.CanRemove {
		t.Errorf("with a helper: %+v", v)
	}
	if resp, b := f.do(http.MethodDelete, "/api/platforms/acme/adapter", pageKey, "", true); resp.StatusCode != 202 {
		t.Fatalf("remove: %d %s", resp.StatusCode, b)
	}
	j, _ := f.h.Next(context.Background())
	if j != (HelperJob{Action: "remove", Platform: "acme"}) {
		t.Errorf("the job: %+v", j)
	}
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "running", Text: "Stopping the adapter"}))
	if v := list()[0]; v.CanRemove || v.Adapter == nil || v.Adapter.Action != "remove" || v.Adapter.Text != "Stopping the adapter" {
		t.Errorf("during the remove: %+v", v)
	}
	// The page Setup does not call it a fault while it goes away.
	if s := stepOf(t, f.view(), "acme"); s.State != "running" || s.Detail != "Stopping the adapter" {
		t.Errorf("the part: %+v", s)
	}
	must(t, f.h.Note(HelperNote{HelperJob: j, State: "failed", Text: "A task runs."}))
	if v := list()[0]; !v.CanRemove || v.Adapter == nil || v.Adapter.State != "failed" {
		t.Errorf("after a fault: %+v", v)
	}
}

// A platform with no adapter of a folder cannot go away with a click.
func TestPlatformListNotAnAdapter(t *testing.T) {
	f := newHelperFix(t)
	f.a.Platforms = NewPlatforms(newFakePlatform("acme", allPlatformCaps(key.KindTask)))
	f.there(f.h)
	if v := f.a.platformPages().List(); len(v) != 1 || v[0].CanRemove {
		t.Errorf("the list: %+v", v)
	}
	if err := f.h.Ask("remove", "acme"); !errors.Is(err, errNone) {
		t.Errorf("remove: %v", err)
	}
}
