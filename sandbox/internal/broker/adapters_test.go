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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

func init() {
	adapter.EventRetry, adapter.ConnectPause, adapter.ConnectPauseMax = 5*time.Millisecond, time.Millisecond, 5*time.Millisecond
}

const (
	masterToken = "the-token-of-the-broker"
	acmeToken   = "acme-token-acme-token-acme-token-1"
	otherToken  = "other-token-other-token-other-token"
)

// gateFix is a broker with the adapters acme and other. Its folders stay for the
// next broker.
type gateFix struct {
	t         *testing.T
	manifests string
	secrets   string
	home      string // of the manager
	dir       string

	a    *Adapters
	ps   *Platforms
	acme Platform
	fs   *fakeSandboxes
	m    *Manager

	server *Server
	srv    *httptest.Server
	stop   chan struct{}
}

func newGate(t *testing.T) *gateFix {
	f := &gateFix{t: t, manifests: t.TempDir(), secrets: t.TempDir(), home: t.TempDir()}
	f.dir = filepath.Join(f.home, ".adapters")
	for name, tok := range map[string]string{"acme": acmeToken, "other": otherToken} {
		f.manifest(name, fmt.Sprintf(`{"protocol":"gc-adapter.v1","platform":%q,"title":"The %s",
			"kinds":{"task":["task_state","async_wake","human_reply","cancel_run","transcript"],"session":[]}}`, name, name))
		must(t, os.WriteFile(filepath.Join(f.secrets, "adapter_"+name+"_token"), []byte(tok+"\n"), 0o600))
	}
	must(t, os.WriteFile(filepath.Join(f.secrets, "claude_oauth_token"), []byte("cc-tok"), 0o600))
	f.start()
	return f
}

func (f *gateFix) manifest(folder, text string) {
	f.t.Helper()
	must(f.t, os.MkdirAll(filepath.Join(f.manifests, folder), 0o755))
	must(f.t, os.WriteFile(filepath.Join(f.manifests, folder, "manifest.json"), []byte(text), 0o644))
}

// start starts a broker with the state that is on the disk.
func (f *gateFix) start() {
	f.t.Helper()
	if f.srv != nil {
		close(f.stop)
		f.srv.Close()
	}
	f.stop = make(chan struct{})
	f.a = &Adapters{ManifestDir: f.manifests, SecretsDir: f.secrets, Dir: f.dir, Stopping: f.stop, ping: 5 * time.Millisecond}
	f.ps = NewPlatforms(f.a.Load()...)
	f.ps.Adapters = f.a
	f.acme = f.ps.Of(acmeBot)
	f.fs = &fakeSandboxes{}
	f.m = NewManager(f.fs, Config{Image: "img:1", Relay: f.ps.Relay, SecretsDir: f.secrets, HomeRoot: f.home, WorkRoot: "/work", EvalSymlinks: noLinks})
	f.server = NewServer(f.m, masterToken)
	f.server.Adapters, f.server.Platforms = f.a, f.ps
	f.srv = httptest.NewServer(f.server.Handler())
	stop, srv := f.stop, f.srv
	f.t.Cleanup(func() {
		if f.stop == stop {
			close(stop)
		}
		srv.Close()
	})
}

// connect runs c as the adapter acme until the result is called.
func (f *gateFix) connect(c *adapter.Client) (leave func()) {
	f.t.Helper()
	c.URL, c.Platform = f.srv.URL, "acme"
	c.Token = func() (string, error) { return acmeToken, nil }
	ctx, cancel := context.WithCancel(context.Background())
	done, before := make(chan struct{}), f.connected()
	go func() { defer close(done); _ = c.Run(ctx) }()
	leave = sync.OnceFunc(func() { cancel(); <-done })
	f.t.Cleanup(leave)
	eventually(f.t, "the stream of the adapter", func() bool { now := f.connected(); return now != nil && now != before })
	return leave
}

func (f *gateFix) connected() *adapterConn {
	p := f.a.Of("acme")
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.conn
}

func (f *gateFix) files() []string {
	files, _ := filepath.Glob(filepath.Join(f.dir, "acme", "events", "*"))
	return files
}

// do sends a request and gives its status and body.
func (f *gateFix) do(method, path, token, body string) (int, string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rq, err := http.NewRequestWithContext(ctx, method, f.srv.URL+path, strings.NewReader(body))
	must(f.t, err)
	rq.Header.Set("X-GC-Token", token)
	resp, err := http.DefaultClient.Do(rq)
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode, string(b)
}

// seen records the events of an adapter.
type seen struct {
	mu  sync.Mutex
	ids []string
	err error
}

func (s *seen) event(_ context.Context, e adapter.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.ids = append(s.ids, e.ID)
	return nil
}

func (s *seen) list() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.ids, " ")
}

func wakeUp(id string, done func()) WakeEvent {
	return WakeEvent{ID: id, Type: adapter.JobsCompleted, Text: "the jobs ended", Done: done}
}

func TestAdapterGetsAWakeUp(t *testing.T) {
	f := newGate(t)
	var got adapter.Event
	f.connect(&adapter.Client{Event: func(_ context.Context, e adapter.Event) error { got = e; return nil }})
	done := make(chan int, 2)
	must(t, f.acme.Wake(t.Context(), acmeBot, wakeUp("e1", func() { done <- len(f.files()) })))
	if left := <-done; left != 0 { // the core forgets the cause after the event is gone
		t.Errorf("%d files at the end of the event", left)
	}
	if got.ID != "e1" || got.Type != adapter.JobsCompleted || got.Text != "the jobs ended" || got.Key.Core() != acmeBot || time.Since(got.At) > time.Minute {
		t.Errorf("event %+v", got)
	}
	if len(done) != 0 {
		t.Error("the end ran two times")
	}
}

func TestWakeUpsWaitForTheAdapterAndTheNextBroker(t *testing.T) {
	f := newGate(t)
	var want []string
	for i := range 12 { // more than 9: the order is not the one of the IDs
		id := fmt.Sprintf("e%d", i)
		want = append(want, id)
		must(t, f.acme.Wake(t.Context(), acmeBot, wakeUp(id, func() { t.Error("the end of an event of the last broker ran") })))
	}
	f.start()
	// The core of the new broker has the cause still, and sends one again.
	done := make(chan struct{}, 2)
	must(t, f.acme.Wake(t.Context(), acmeBot, wakeUp("e3", func() { done <- struct{}{} })))
	if n := len(f.files()); n != 12 {
		t.Fatalf("%d files", n)
	}
	s := &seen{}
	f.connect(&adapter.Client{Event: s.event})
	eventually(t, "the acks", func() bool { return len(f.files()) == 0 })
	if got := s.list(); got != strings.Join(want, " ") {
		t.Errorf("events %s", got)
	}
	<-done
	f.start()
	f.connect(&adapter.Client{Event: s.event})
	must(t, f.acme.Wake(t.Context(), acmeBot, wakeUp("last", nil)))
	eventually(t, "the last event", func() bool { return len(f.files()) == 0 })
	if got := s.list(); got != strings.Join(want, " ")+" last" {
		t.Errorf("events after the next start %s", got)
	}
}

func TestAnEventWithAFaultDoesNotHoldTheOthers(t *testing.T) {
	f := newGate(t)
	second := acmeBot
	second.TaskID = "2"
	s := &seen{}
	f.connect(&adapter.Client{Event: func(ctx context.Context, e adapter.Event) error {
		if e.Key.TaskID == "1" {
			return errors.New("the task is locked")
		}
		return s.event(ctx, e)
	}})
	must(t, f.acme.Wake(t.Context(), acmeBot, wakeUp("bad", func() { t.Error("the event has an ack") })))
	must(t, f.acme.Wake(t.Context(), second, wakeUp("good", nil)))
	eventually(t, "the ack of the good event", func() bool { return len(f.files()) == 1 })
	if s.list() != "good" || !strings.HasSuffix(f.files()[0], "-bad.json") {
		t.Errorf("events %s, files %v", s.list(), f.files())
	}
}

func TestOldEventsGoAway(t *testing.T) {
	f := newGate(t)
	dir := filepath.Join(f.dir, "acme", "events")
	must(t, os.MkdirAll(dir, 0o700))
	put := func(seq int, id string, age time.Duration) {
		b, _ := json.Marshal(adapter.Event{ID: id, Type: adapter.LimitReset, At: time.Now().Add(-age), Key: adapter.KeyOf(acmeBot)})
		must(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%020d-%s.json", seq, id)), b, 0o600))
	}
	put(1, "old", 15*24*time.Hour)
	for i := range eventsMax {
		put(i+2, fmt.Sprintf("n%d", i), time.Hour)
	}
	// Files that are not events stay, and stop nothing.
	must(t, os.WriteFile(filepath.Join(dir, "00000000000000000001-broken.json"), []byte("{"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, ".tmp-1"), []byte("{"), 0o600))
	f.start()
	ends := make(chan string, 10)
	for _, id := range []string{"old", "n0", "n1"} { // the core sends them again
		must(t, f.acme.Wake(t.Context(), acmeBot, wakeUp(id, func() { ends <- id })))
	}
	must(t, f.acme.Wake(t.Context(), acmeBot, wakeUp("new", nil)))
	if a, b := <-ends, <-ends; a != "old" || b != "n0" || len(ends) != 0 {
		t.Errorf("the events %s and %s went away, and %d more", a, b, len(ends))
	}
	if n := len(f.a.Of("acme").events.after(0)); n != eventsMax {
		t.Errorf("%d events stay", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "00000000000000000001-old.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file of the old event: %v", err)
	}
	// An event that is not on the disk is an error: the core tries it again.
	if err := f.acme.Wake(t.Context(), acmeBot, wakeUp("../x", nil)); err == nil {
		t.Error("a bad ID is good")
	}
	must(t, os.RemoveAll(dir))
	must(t, os.WriteFile(dir, nil, 0o600))
	if err := f.acme.Wake(t.Context(), acmeBot, wakeUp("lost", nil)); err == nil {
		t.Error("an event with no file is good")
	}
	if es := f.a.Of("acme").events.after(0); es[len(es)-1].ID != "new" {
		t.Error("an event with no file is in the queue")
	}
}

func TestAdapterAnswersCalls(t *testing.T) {
	f := newGate(t)
	if _, err := f.acme.TaskState(t.Context(), acmeBot); !errors.Is(err, errPlatformAway) {
		t.Fatalf("a call with no stream: %v", err)
	}
	since := time.Now().Add(-time.Hour).UTC()
	var canceled adapter.CancelParams
	f.connect(&adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskStateMethod: adapter.Method(func(_ context.Context, p adapter.TaskParams) (any, error) {
			switch p.Key.TaskID {
			case "1":
				return adapter.StateResult{State: adapter.TaskOpen}, nil
			case "2":
				return adapter.StateResult{State: adapter.TaskClosed}, nil
			case "3":
				return adapter.StateResult{State: "gone"}, nil
			case "4":
				return "closed", nil
			case "5":
				return nil, nil
			}
			return nil, errors.New("HTTP 502\nfrom the platform")
		}),
		adapter.TaskRepliedMethod: adapter.Method(func(_ context.Context, p adapter.RepliedParams) (adapter.RepliedResult, error) {
			return adapter.RepliedResult{Replied: p.Since.Equal(since)}, nil
		}),
		adapter.RunCancelMethod: adapter.Method(func(_ context.Context, p adapter.CancelParams) (struct{}, error) {
			canceled = p
			return struct{}{}, nil
		}),
		adapter.TaskRunsMethod: adapter.Method(func(_ context.Context, p adapter.TaskParams) (adapter.Task, error) {
			return adapter.Task{Label: adapter.Label{Name: "#1", URL: "javascript:alert(1)"}, WorkDirs: []string{"/work/ws/p-other/x", "/work/ws/p-acme/../a/b", "/work/ws/p-acme/x"},
				Runs: []adapter.TaskRun{{ID: "r1", Agent: "bot", Text: strings.Repeat("x", 2<<20)}}}, nil
		}),
		adapter.TaskStepsMethod: adapter.Method(func(_ context.Context, p adapter.StepsParams) (adapter.StepsResult, error) {
			return adapter.StepsResult{Steps: []adapter.Step{{N: p.After + 1, Text: p.Run}}, Last: p.After + 1}, nil
		}),
	}})
	for id, want := range map[string]string{"1": "open", "2": "closed", "3": `unknown task state "gone"`, "4": "is not good", "5": `unknown task state ""`, "6": "The acme: HTTP 502 from the platform"} {
		k := acmeBot
		k.TaskID = id
		st, err := f.acme.TaskState(t.Context(), k)
		if err != nil && (st != "" || !strings.Contains(err.Error(), want)) || err == nil && string(st) != want {
			t.Errorf("task %s: %q %v, want %s", id, st, err, want)
		}
	}
	if yes, err := f.acme.PersonReplied(t.Context(), acmeBot, since); !yes || err != nil {
		t.Errorf("replied %v %v", yes, err)
	}
	if err := f.acme.CancelRun(t.Context(), acmeBot, "ext-1"); err != nil || canceled.ExternalRunID != "ext-1" || canceled.Key.Core() != acmeBot {
		t.Errorf("cancel %+v %v", canceled, err)
	}
	task, err := f.acme.Task(t.Context(), acmeBot) // more than the limit of a small answer
	if err != nil || len(task.Runs) != 1 || task.Label.Issue != "#1" || task.Label.URL != "" || task.Label.Kind != "task" || !slices.Equal(task.WorkDirs, []string{"/work/ws/p-acme/x"}) {
		t.Errorf("task %+.300v %v", task, err)
	}
	if steps, last, err := f.acme.Steps(t.Context(), acmeBot, "r1", 4); err != nil || last != 5 || len(steps) != 1 || steps[0].Text != "r1" {
		t.Errorf("steps %+v %d %v", steps, last, err)
	}
	if n := len(f.connected().waits); n != 0 {
		t.Errorf("%d calls wait still", n)
	}
	if code, _ := f.do("POST", "/v1/adapters/acme/calls/unknown", acmeToken, `{}`); code != 404 {
		t.Errorf("an answer that nobody waits for: HTTP %d", code)
	}
}

func TestTheCardsOfAnAdapter(t *testing.T) {
	f := newGate(t)
	page := f.acme.(Pager)
	if _, err := page.Page(t.Context(), adapter.PageParams{}); !errors.Is(err, errPlatformAway) {
		t.Errorf("the cards of an adapter that is away: %v", err)
	}
	leave := f.connect(&adapter.Client{}) // it has no cards
	if got, err := page.Page(t.Context(), adapter.PageParams{}); err != nil || len(got.Cards) != 0 {
		t.Errorf("an adapter with no cards: %+v %v", got, err)
	}
	if _, err := page.Act(t.Context(), adapter.ActParams{}); err == nil {
		t.Error("an action with no handler has no error")
	}
	leave()
	eventually(t, "the end of the stream", func() bool { return f.connected() == nil })

	size := 1
	f.connect(&adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.PageViewMethod: adapter.Method(func(_ context.Context, p adapter.PageParams) (adapter.Page, error) {
			return adapter.Page{Cards: []adapter.Card{{ID: "connect", Tag: fmt.Sprint(p.Runs), Say: strings.Repeat("x", size)}}}, nil
		}),
		adapter.PageActionMethod: adapter.Method(func(_ context.Context, p adapter.ActParams) (adapter.ActResult, error) {
			return adapter.ActResult{Text: p.Card + " " + p.Action + " " + p.Fields["token"]}, nil
		}),
	}})
	if got, err := page.Page(t.Context(), adapter.PageParams{Runs: 3}); err != nil || len(got.Cards) != 1 || got.Cards[0].Tag != "3" {
		t.Errorf("cards %+v %v", got, err)
	}
	if got, err := page.Act(t.Context(), adapter.ActParams{Card: "connect", Action: "save", Fields: map[string]string{"token": "t"}}); err != nil || got.Text != "connect save t" {
		t.Errorf("action %+v %v", got, err)
	}
	size, f.a.callTime = adapterAnswerMax, 50*time.Millisecond
	if _, err := page.Page(t.Context(), adapter.PageParams{}); err == nil {
		t.Error("a page that is too large is good")
	}
}

func TestAdapterThatDoesNotAnswer(t *testing.T) {
	f := newGate(t)
	f.a.callTime = 20 * time.Millisecond
	asked := make(chan struct{}, 9)
	hold := map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskStateMethod: func(ctx context.Context, _ json.RawMessage) (any, error) {
			asked <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		},
		adapter.TaskRepliedMethod: func(context.Context, json.RawMessage) (any, error) {
			return strings.Repeat("x", adapterAnswerMax), nil
		},
	}
	leave := f.connect(&adapter.Client{Calls: hold})
	if _, err := f.acme.TaskState(t.Context(), acmeBot); !errors.Is(err, errPlatformAway) {
		t.Errorf("no answer: %v", err)
	}
	if yes, err := f.acme.PersonReplied(t.Context(), acmeBot, time.Now()); yes || err == nil {
		t.Errorf("an answer that is too large: %v %v", yes, err)
	}
	f.a.callTime = time.Hour
	for len(asked) > 0 {
		<-asked
	}
	ask := func() chan error {
		for {
			out := make(chan error, 1)
			go func() { _, err := f.acme.TaskState(context.Background(), acmeBot); out <- err }()
			select {
			case <-asked:
				return out
			case err := <-out: // the adapter was not connected at this moment
				if !errors.Is(err, errPlatformAway) {
					t.Fatal(err)
				}
			}
		}
	}

	// A second stream ends the first one, and its calls.
	first, out := f.connected(), ask()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rq, _ := http.NewRequestWithContext(ctx, "GET", f.srv.URL+"/v1/adapters/acme/stream", nil)
	rq.Header.Set("X-GC-Token", acmeToken)
	resp, err := http.DefaultClient.Do(rq)
	must(t, err)
	defer resp.Body.Close()
	if err := <-out; !errors.Is(err, errPlatformAway) {
		t.Errorf("a call of the first stream: %v", err)
	}
	<-first.closed
	cancel()

	// The adapter leaves.
	out = ask()
	leave()
	if err := <-out; !errors.Is(err, errPlatformAway) {
		t.Errorf("a call of a stream that broke: %v", err)
	}
	eventually(t, "the end of the stream", func() bool { return f.connected() == nil })
	if !f.acme.On() || !f.acme.Has(key.KindTask, adapter.CapTaskState) {
		t.Error("an adapter that is away is not a platform that is off")
	}
}

func TestTheStreamEndsWithTheBroker(t *testing.T) {
	f := newGate(t)
	f.connect(&adapter.Client{})
	c := f.connected()
	close(f.stop)
	select {
	case <-c.closed:
	case <-time.After(5 * time.Second):
		t.Error("the stream holds the stop of the broker")
	}
	f.stop = nil
}

// The portal has the cards of an adapter when it connects, with no first look that says
// that the platform is away.
func TestThePageOfAnAdapterThatConnects(t *testing.T) {
	f := newGate(t)
	admin := &Admin{M: f.m, Platforms: f.ps}
	f.a.Connected = admin.ReadPlatformPage
	since := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	view := func() PlatformView {
		all := admin.platformPages().List()
		return all[slices.IndexFunc(all, func(v PlatformView) bool { return v.Name == "acme" })]
	}
	// An update asks this one time and more, so also the first answer must be true.
	if v := view(); v.Connected || v.AwaySince == nil {
		t.Errorf("before the adapter: %+v", v)
	}
	leave := f.connect(&adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.PageViewMethod: adapter.Method(func(context.Context, adapter.PageParams) (adapter.Page, error) {
			return adapter.Page{Since: since}, nil
		}),
	}})
	defer leave()
	eventually(t, "the page", func() bool { return admin.platformPages().Since("acme").Equal(since) })
	if v := view(); !v.Connected || v.AwaySince != nil || v.Page == nil {
		t.Errorf("with the adapter: %+v", v)
	}
	leave()
	eventually(t, "the end of the stream", func() bool { return f.connected() == nil })
	if v := view(); v.Connected || v.AwaySince == nil || v.Page != nil {
		t.Errorf("after the adapter: %+v", v)
	}
	admin.ReadPlatformPage("local") // it has no page
	admin.ReadPlatformPage("nobody")
}

func TestNamesOfTasksFromAnAdapter(t *testing.T) {
	f := newGate(t)
	f.a.labelTime = time.Millisecond
	if l := f.acme.Label(acmeBot); l != (Label{Platform: "acme", Kind: "task"}) {
		t.Errorf("a name with no adapter: %+v", l)
	}
	calls := make(chan int, 1000)
	bad := make(chan struct{})
	leave := f.connect(&adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskLabelsMethod: adapter.Method(func(_ context.Context, p adapter.LabelsParams) (adapter.LabelsResult, error) {
			calls <- len(p.Keys)
			var res adapter.LabelsResult
			select {
			case <-bad:
				return res, nil // no name for each key
			default:
			}
			for _, k := range p.Keys {
				res.Labels = append(res.Labels, adapter.Label{Name: "#" + k.TaskID, URL: "https://acme.example/" + k.TaskID, Scope: "The space"})
			}
			return res, nil
		}),
	}})
	keys := make([]key.Key, 250)
	for i := range keys {
		keys[i] = acmeBot
		keys[i].TaskID = fmt.Sprint(i)
	}
	eventually(t, "the names", func() bool {
		good := 0
		for _, k := range keys { // ask for all: one new name for each look takes too long
			if f.acme.Label(k).Issue == "#"+k.TaskID {
				good++
			}
		}
		return good == len(keys)
	})
	for len(calls) > 0 {
		if n := <-calls; n > adapterLabelsMax {
			t.Errorf("%d names in one call", n)
		}
	}
	want := Label{Platform: "acme", Issue: "#7", URL: "https://acme.example/7", Workspace: "The space", Kind: "task"}
	if l := f.acme.Label(keys[7]); l != want {
		t.Errorf("name %+v", l)
	}
	close(bad)
	f.acme.Label(keys[7])
	<-calls
	time.Sleep(5 * time.Millisecond)
	leave()
	if l := f.acme.Label(keys[7]); l != want {
		t.Errorf("the last known name %+v", l)
	}
}

func TestOnlyThePersonTakesAPlatformOff(t *testing.T) {
	f := newGate(t)
	setOff := func(off bool) {
		t.Helper()
		c := &adapter.Client{URL: f.srv.URL, Platform: "acme", Token: func() (string, error) { return acmeToken, nil }}
		must(t, c.SetOff(t.Context(), off))
	}
	if _, ok := f.acme.OffSince(); ok || !f.acme.On() {
		t.Error("a new platform is off")
	}
	setOff(true)
	first, ok := f.acme.OffSince()
	if !ok || f.acme.On() || time.Since(first) > time.Minute {
		t.Errorf("off since %v %v", first, ok)
	}
	f.start()
	setOff(true) // the time of the first one stays
	if at, ok := f.acme.OffSince(); !ok || !at.Equal(first) {
		t.Errorf("off since %v %v after a start, not %v", at, ok, first)
	}
	setOff(false)
	f.start()
	if _, ok := f.acme.OffSince(); ok {
		t.Error("the platform is off again after a start")
	}
	must(t, os.WriteFile(filepath.Join(f.dir, "acme", "off"), []byte("yes"), 0o600))
	f.start()
	if _, ok := f.acme.OffSince(); ok {
		t.Error("a bad file takes the platform off")
	}
	if code, _ := f.do("PUT", "/v1/adapters/acme/off", acmeToken, `{}`); code != 400 {
		t.Errorf("no value: HTTP %d", code)
	}
}

func TestManifests(t *testing.T) {
	f := newGate(t)
	good := `{"protocol":"gc-adapter.v1","platform":%q,"title":"T","kinds":{"task":[]}}`
	f.manifest("name", fmt.Sprintf(good, "different"))
	f.manifest("local", fmt.Sprintf(good, "local"))
	f.manifest("groundcrew", fmt.Sprintf(good, "groundcrew"))
	f.manifest("old", strings.Replace(fmt.Sprintf(good, "old"), "v1", "v0", 1))
	must(t, os.MkdirAll(filepath.Join(f.manifests, "empty"), 0o755))
	must(t, os.WriteFile(filepath.Join(f.manifests, "README.md"), nil, 0o644))
	a := &Adapters{ManifestDir: f.manifests, SecretsDir: f.secrets, Dir: f.dir}
	ps := a.Load()
	var names []string
	for _, p := range ps {
		names = append(names, p.Name()+" "+p.Title())
	}
	if got := strings.Join(names, ", "); got != "acme The acme, other The other" {
		t.Errorf("platforms %s", got)
	}
	if p := ps[0]; !p.Has(key.KindTask, adapter.CapWake) || p.Has(key.KindSession, adapter.CapWake) || p.Has(key.KindJob, adapter.CapWake) {
		t.Error("the capabilities are not the ones of the manifest")
	}
	none := &Adapters{ManifestDir: filepath.Join(f.manifests, "not-there")}
	if ps := none.Load(); ps != nil {
		t.Errorf("no folder: %v", ps)
	}

	// A platform with no manifest: nothing of it is lost and nothing is deleted.
	gone := f.a.Of("gone")
	if !gone.On() || !gone.Has(key.KindTask, adapter.CapTaskState) {
		t.Error("a platform with no manifest is off")
	}
	k := key.Key{Platform: "gone", Scope: "s", Agent: "a", Kind: key.KindTask, TaskID: "1"}
	if _, err := gone.TaskState(t.Context(), k); !errors.Is(err, errPlatformAway) {
		t.Errorf("state %v", err)
	}
	must(t, gone.Wake(t.Context(), k, wakeUp("e1", nil)))
	must(t, os.WriteFile(filepath.Join(f.secrets, "adapter_gone_token"), []byte(strings.Repeat("g", 40)), 0o600))
	if code, _ := f.do("GET", "/v1/adapters/gone/stream", strings.Repeat("g", 40), ""); code != 404 {
		t.Errorf("the stream of a platform with no manifest: HTTP %d", code)
	}
	f.manifest("gone", fmt.Sprintf(good, "gone"))
	f.start()
	if n := len(f.a.Of("gone").events.after(0)); n != 1 {
		t.Errorf("%d events when the manifest is back", n)
	}
}

func TestTokensOfAdapters(t *testing.T) {
	f := newGate(t)
	for _, rt := range []struct{ method, path, body string }{
		{"POST", "/v1/adapters/acme/ack", `{"ids":["x"]}`},
		{"PUT", "/v1/adapters/acme/off", `{"off":false}`},
		{"POST", "/v1/adapters/acme/calls/x", `{}`},
	} {
		for token, want := range map[string]int{"": 401, "x": 401, masterToken: 401, otherToken: 401, acmeToken: 204} {
			if strings.HasSuffix(rt.path, "/calls/x") && want == 204 {
				want = 404
			}
			if code, b := f.do(rt.method, rt.path, token, rt.body); code != want {
				t.Errorf("%s %s with %q: HTTP %d %s", rt.method, rt.path, token, code, b)
			}
		}
	}
	for _, path := range []string{"/v1/adapters/..%2f..%2fx/stream", "/v1/adapters/nobody/stream", "/v1/adapters/ACME/stream"} {
		if code, _ := f.do("GET", path, acmeToken, ""); code != 401 {
			t.Errorf("%s: HTTP %d", path, code)
		}
	}
	// The routes of the command groundcrew do not know these tokens.
	other := NewServer(f.m, masterToken)
	other.Adapters, other.Onboarding = f.a, newOnboardingFix(t, checkGood).s
	for token, want := range map[string]int{acmeToken: 401, masterToken: 200} {
		rq := httptest.NewRequest("GET", "/v1/tasks", nil)
		rq.Header.Set("X-GC-Token", token)
		w := httptest.NewRecorder()
		if other.Handler().ServeHTTP(w, rq); w.Code != want {
			t.Errorf("the tasks with the token %q: HTTP %d %s, want %d", token, w.Code, w.Body, want)
		}
	}
	ack := func(token string) int {
		code, _ := f.do("POST", "/v1/adapters/acme/ack", token, `{"ids":[]}`)
		return code
	}
	file := filepath.Join(f.secrets, "adapter_acme_token")
	next := strings.Repeat("n", adapterTokenMin)
	must(t, os.WriteFile(file, []byte(next), 0o600))
	if ack(acmeToken) != 401 || ack(next) != 204 {
		t.Error("a new token does not count at once")
	}
	must(t, os.WriteFile(file, []byte(next[1:]), 0o600))
	if ack(next[1:]) != 401 {
		t.Error("a short token is good")
	}
	must(t, os.Remove(file))
	if ack(next) != 401 || ack("") != 401 {
		t.Error("a deleted token is good")
	}
}

func TestThePlatformsOfAnInstallation(t *testing.T) {
	f := newGate(t)
	names := func() (list []string) {
		for _, p := range f.ps.All() {
			list = append(list, p.Name())
		}
		return list
	}
	if got := names(); !slices.Equal(got, []string{"acme", "other"}) {
		t.Errorf("platforms %v", got)
	}
	must(t, os.Remove(filepath.Join(f.secrets, "adapter_other_token")))
	if got := names(); !slices.Equal(got, []string{"acme"}) {
		t.Errorf("platforms with a token: %v", got)
	}
}

func TestRunsOfAdapters(t *testing.T) {
	f := newGate(t)
	run := func(token string, k key.Key, cwd string) (int, string) {
		b, _ := json.Marshal(wire.RunRequest{Key: k, Program: "claude", Argv: []string{"-p", "x"}, Cwd: cwd, Paths: []string{cwd}})
		return f.do("POST", "/v1/runs", token, string(b))
	}
	other := otherBot
	local := key.Local("bot", "1")
	session, job, multica := acmeBot, acmeBot, multicaBot
	session.Kind, job.Kind = key.KindSession, key.KindJob
	acmeDir := "/work/ws/p-acme/" + acmeBot.ID() + "/repo"
	for _, c := range []struct {
		name, token string
		k           key.Key
		cwd         string
		want        int
	}{
		{"its own task", acmeToken, acmeBot, acmeDir, 201},
		{"its own session", acmeToken, session, "/work/ws/p-acme/" + session.ID(), 201},
		{"a kind that is not in the manifest", acmeToken, job, "/work/ws/p-acme/" + job.ID(), 400},
		{"a different platform", acmeToken, other, "/work/ws/p-other/" + other.ID(), 403},
		{"a Multica task", acmeToken, multica, "/work/ws/a/b/workdir", 403},
		{"a local task", acmeToken, local, "/work/ws/local/1", 403},
		{"the path of a Multica task", acmeToken, acmeBot, "/work/ws/a/b/workdir", 400},
		{"the path of a local task", acmeToken, acmeBot, "/work/ws/local/1", 400},
		{"the path of a different platform", acmeToken, acmeBot, "/work/ws/p-other/" + other.ID(), 400},
		{"the token of the broker for an adapter", masterToken, acmeBot, acmeDir, 403},
		{"the token of the broker for Multica", masterToken, multica, "/work/ws/a/b/workdir", 201},
		{"no token", "", acmeBot, acmeDir, 401},
	} {
		if code, b := run(c.token, c.k, c.cwd); code != c.want {
			t.Errorf("%s: HTTP %d %s, want %d", c.name, code, b, c.want)
		}
	}
	id := func(token string, k key.Key, cwd string) string {
		_, b := run(token, k, cwd)
		var res struct {
			ID string `json:"run_id"`
		}
		must(t, json.Unmarshal([]byte(b), &res))
		return res.ID
	}
	mine, theirs := id(acmeToken, acmeBot, acmeDir), id(masterToken, multica, "/work/ws/a/b/workdir")
	_, unknown := f.do("DELETE", "/v1/runs/nothing", acmeToken, "")
	for _, method := range []string{"GET", "DELETE"} {
		path := map[string]string{"GET": "/stream"}[method]
		for _, c := range []struct{ token, run string }{{acmeToken, theirs}, {otherToken, mine}, {otherToken, theirs}} {
			if code, b := f.do(method, "/v1/runs/"+c.run+path, c.token, ""); code != 404 || b != unknown {
				t.Errorf("%s of a run of a different platform: HTTP %d %s", method, code, b)
			}
		}
		if code, _ := f.do(method, "/v1/runs/"+mine+path, "x", ""); code != 401 {
			t.Errorf("%s with a bad token: HTTP %d", method, code)
		}
	}
	for tok, run := range map[string]string{acmeToken: mine, masterToken: theirs} {
		if code, b := f.do("DELETE", "/v1/runs/"+run, tok, ""); code != 204 {
			t.Errorf("the platform cannot end its own run: HTTP %d %s", code, b)
		}
	}
}

// The program claude-shim asks for the models with the token that it has: the one of
// the broker, or the one of its adapter.
func TestModelProbesOfAdapters(t *testing.T) {
	f := newGate(t)
	must(t, os.WriteFile(filepath.Join(f.secrets, "agy_auth.json"), []byte(testGrokAuth), 0o600))
	const body = `{"program":"agy","argv":["models"]}`
	for token, want := range map[string]int{masterToken: 201, acmeToken: 201, otherToken: 201, "": 401, "x": 401} {
		code, b := f.do("POST", "/v1/probes", token, body)
		if code != want {
			t.Errorf("token %q: HTTP %d %s, want %d", token, code, b, want)
		}
		if code != 201 {
			continue
		}
		var res struct {
			ID string `json:"run_id"`
		}
		must(t, json.Unmarshal([]byte(b), &res))
		if code, b := f.do("GET", "/v1/runs/"+res.ID+"/stream", token, ""); code == 404 || code == 401 {
			t.Errorf("the stream: HTTP %d %s", code, b)
		}
		_, b = f.do("POST", "/v1/probes", token, body) // the broker forgets a run whose end was read
		must(t, json.Unmarshal([]byte(b), &res))
		if code, b := f.do("DELETE", "/v1/runs/"+res.ID, token, ""); code != 204 {
			t.Errorf("the end: HTTP %d %s", code, b)
		}
	}
	// A probe is not a run with a key: nobody can start one as a run.
	b, _ := json.Marshal(wire.RunRequest{Key: key.ProbeKey("agy"), Program: "agy", Argv: []string{"models"}, Cwd: "/work/ws/x", Paths: []string{"/work/ws/x"}})
	for _, token := range []string{masterToken, acmeToken} {
		if code, _ := f.do("POST", "/v1/runs", token, string(b)); code != 400 && code != 403 {
			t.Errorf("a run with the key of a probe: HTTP %d", code)
		}
	}
}

// The jobs of a task end while its adapter is away, and the broker stops before
// the job service knows that the event is on its way.
func TestTheEndOfJobsReachesAnAdapterOneTime(t *testing.T) {
	f := newGate(t)
	state := t.TempDir()
	saved := func() int {
		var st savedState
		b, err := os.ReadFile(filepath.Join(state, "state.json"))
		must(t, err)
		must(t, json.Unmarshal(b, &st))
		return len(st.Wakes)
	}
	broker := func() (*JobService, func()) {
		p, _, _ := newTwoHostPool(t)
		s := &JobService{Pool: p, Tick: 5 * time.Millisecond, StateDir: state, Platforms: f.ps,
			Exec: func(context.Context, *TartManager, *jobRun, *os.File) (int, error) { return 0, nil }}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		s.Restore(ctx)
		go func() { defer close(done); s.Run(ctx) }()
		return s, func() { cancel(); <-done; s.Stop(time.Second) }
	}
	s, stop := broker()
	tok := s.Grant(JobGrant{Key: acmeBot, Workdir: t.TempDir(), GHToken: "g", UID: os.Getuid(), GID: os.Getgid()})
	j, err := s.Submit(tok, specCmd("true"), nil)
	must(t, err)
	if !j.Wake {
		t.Error("the agent does not know that its task gets a wake-up")
	}
	eventually(t, "the event on the disk", func() bool { return len(f.files()) == 1 })
	stop()
	if saved() != 1 {
		t.Fatal("the job service forgot the wake-up before the adapter has it")
	}

	f.start()
	_, stop = broker()
	defer stop()
	got := &seen{}
	f.connect(&adapter.Client{Event: got.event})
	eventually(t, "the ack", func() bool { return len(f.files()) == 0 && saved() == 0 })
	if ids := strings.Fields(got.list()); len(ids) != 1 {
		t.Errorf("events %v", ids)
	}
}

func TestTheCleanUpAsksTheAdapter(t *testing.T) {
	f := newGate(t)
	f.a.callTime = 50 * time.Millisecond
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	root := useWorkRoot(t, m)
	sandbox := map[string]string{} // by the name of the task
	for _, name := range []string{"acme closed", "acme open", "acme strange", "acme fault", "acme silent", "other closed", "gone closed"} {
		platform, task, _ := strings.Cut(name, " ")
		k := key.Key{Platform: platform, Scope: "s", Agent: "bot", Kind: key.KindTask, TaskID: task}
		dir := filepath.Join(root, "ws", "p-"+platform, k.ID())
		must(t, os.MkdirAll(dir, 0o755))
		sandbox[name] = startAndEnd(t, m, k, dir).SandboxID
	}
	f.connect(&adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskStateMethod: adapter.Method(func(ctx context.Context, p adapter.TaskParams) (adapter.StateResult, error) {
			switch p.Key.TaskID {
			case "fault":
				return adapter.StateResult{State: adapter.TaskClosed}, errors.New("HTTP 404")
			case "silent":
				<-ctx.Done()
			}
			return adapter.StateResult{State: adapter.TaskState(p.Key.TaskID)}, nil
		}),
	}})
	g := NewGC(m, f.ps, 30*time.Minute)
	clean := func(after time.Duration, want ...string) {
		t.Helper()
		fs.deletes = nil
		must(t, g.Tick(t.Context(), time.Now().Add(after)))
		var ids []string
		for _, w := range want {
			ids = append(ids, sandbox[w])
		}
		if !slices.Equal(fs.deletes, ids) {
			t.Errorf("after %v: %v went away, want %v of %v", after, fs.deletes, want, sandbox)
		}
	}
	clean(72*time.Hour, "acme closed")
	if n := len(fs.pauses); n != len(sandbox)-1 {
		t.Errorf("%d idle sandboxes are paused", n)
	}
	if code, b := f.do("PUT", "/v1/adapters/other/off", otherToken, `{"off":true}`); code != 204 {
		t.Fatalf("off: HTTP %d %s", code, b)
	}
	clean(23 * time.Hour)
	clean(25*time.Hour, "other closed")
}

// An agent of an adapter with the ID and the name of an agent of Multica, on the
// real way: its request with its token.
func TestAnAdapterDoesNotGetTheRightsOfMultica(t *testing.T) {
	f := newGate(t)
	for name, v := range map[string]string{"gh_pat_bot": "multica-pat", "gh_pat_my-bot": "multica-pat"} {
		must(t, os.WriteFile(filepath.Join(f.secrets, name), []byte(v), 0o600))
	}
	jobs := &JobService{Platforms: f.ps}
	f.m.cfg.JobsURL, f.m.Jobs = "http://192.168.215.1:18081", jobs
	f.m.JobAgents, f.m.LinuxJobAgents = AgentSet([]string{"bot", "My Bot"}), AgentSet([]string{"bot", "My Bot"})
	run := func(token string, k key.Key, cwd string) (env string, g JobGrant) {
		t.Helper()
		b, _ := json.Marshal(wire.RunRequest{Key: k, AgentName: "My Bot", Program: "claude", Argv: []string{"-p", "x"}, Cwd: cwd, Paths: []string{cwd}})
		if code, answer := f.do("POST", "/v1/runs", token, string(b)); code != 201 {
			t.Fatalf("%s: HTTP %d %s", k.Platform, code, answer)
		}
		env = f.fs.uploads[len(f.fs.uploads)-1].data
		_, tok, _ := strings.Cut(env, "GC_JOBS_TOKEN='")
		tok, _, _ = strings.Cut(tok, "'")
		g, err := jobs.GrantOf(tok)
		must(t, err)
		return env, g
	}
	if env, g := run(masterToken, multicaBot, "/work/ws/a/b/workdir"); g.NoMacOS || !g.Linux || !strings.Contains(env, "multica-pat") {
		t.Errorf("the agent of Multica: %+v", g)
	}
	env, g := run(acmeToken, acmeBot, "/work/ws/p-acme/"+acmeBot.ID()+"/repo")
	if !g.NoMacOS || g.Linux || g.GHToken != "" || strings.Contains(env, "multica-pat") || strings.Contains(env, "GH_TOKEN") {
		t.Errorf("the agent of the adapter has rights of the agent of Multica: %+v", g)
	}
	for _, e := range []func(key.Key) bool{(&WebFetchService{Agents: []string{"bot"}}).OnFor, (&ArtifactService{Agents: []string{"bot"}}).OnFor} {
		if e(acmeBot) {
			t.Error("the agent of the adapter has a tool of the agent of Multica")
		}
	}
}

// A sandbox can reach only the address of its own platform.
func TestTheRelayOfAnAdapter(t *testing.T) {
	const acme, multica = "http://192.168.215.1:19001", "http://192.168.215.1:18080"
	t.Setenv("GC_ACME_URL", acme)
	t.Setenv("GC_MULTICA_RELAY_URL", multica)
	t.Setenv("GC_OTHER_URL", "not an address")
	f := newGate(t)
	for name, relay := range map[string]string{
		"acme": `{"from":"GC_ACME_URL","to":"ACME_URL"}`, "other": `{"from":"GC_OTHER_URL","to":"OTHER_URL"}`,
		"multica": `{"from":"GC_MULTICA_RELAY_URL","to":"MULTICA_SERVER_URL"}`,
	} {
		f.manifest(name, fmt.Sprintf(`{"protocol":"gc-adapter.v1","platform":%q,"title":"T","kinds":{"task":[]},"relay":%s}`, name, relay))
	}
	f.start()
	f.m.cfg.JobsURL = "http://192.168.215.1:18081"
	ports := func(k key.Key) (ports []int, env string) {
		t.Helper()
		cwd := "/work/ws/p-" + k.Platform + "/" + k.ID()
		switch k.Platform {
		case key.PlatformMultica:
			cwd = "/work/ws/a/b"
		case key.PlatformLocal:
			cwd = "/work/ws/local/1"
		}
		_, err := f.m.StartRun(t.Context(), wire.RunRequest{Key: k, Argv: []string{"-p", "x"}, Cwd: cwd, Env: map[string]string{"MULTICA_SERVER_URL": "http://evil"}})
		must(t, err)
		for _, e := range f.fs.creates[len(f.fs.creates)-1].NetworkPolicy.Egress {
			if e.Target == "192.168.215.1" {
				ports = append(ports, e.Ports...)
			}
		}
		for line := range strings.Lines(f.fs.uploads[len(f.fs.uploads)-1].data) {
			if strings.Contains(line, "192.168.215.1") || strings.Contains(line, "evil") {
				env += line
			}
		}
		return ports, env
	}
	for _, c := range []struct {
		k     key.Key
		ports []int
		env   string
	}{
		{acmeBot, []int{19001, 18081}, "ACME_URL='" + acme + "'\n"},
		{multicaBot, []int{18080, 18081}, "MULTICA_SERVER_URL='" + multica + "'\n"},
		{otherBot, []int{18081}, ""},
		{key.Local("bot", "1"), []int{18081}, ""},
	} {
		if p, env := ports(c.k); !slices.Equal(p, c.ports) || env != c.env {
			t.Errorf("%s: ports %v, env %q", c.k.Platform, p, env)
		}
	}
	must(t, f.a.Of("acme").setOff(true, time.Now()))
	if url, _ := f.ps.Relay(acmeBot); url != "" {
		t.Errorf("a platform that is off has the address %s", url)
	}
}

// A sandbox of a platform whose manifest has "tools": true gets the read-only
// tools volume groundcrew-tools-<platform> at /opt/gc-tools. Local sandboxes and
// platforms without tools do not get it, MetaMounts never has it, and a sandbox
// created before tools is replaced at its next run.
func TestTheToolsVolumeOfAnAdapter(t *testing.T) {
	f := newGate(t)
	f.manifest("acme", `{"protocol":"gc-adapter.v1","platform":"acme","title":"The acme","kinds":{"task":[]},"tools":true}`)
	f.manifest("other", `{"protocol":"gc-adapter.v1","platform":"other","title":"The other","kinds":{"task":[]}}`)
	f.start()
	f.m.cfg.ToolsVolume = f.ps.ToolsVolume

	createFor := func(k key.Key) CreateSpec {
		t.Helper()
		cwd := "/work/ws/p-" + k.Platform + "/" + k.ID()
		if k.Platform == key.PlatformLocal {
			cwd = "/work/ws/local/1"
		}
		run, err := f.m.StartRun(t.Context(), wire.RunRequest{Key: k, Argv: []string{"-p", "x"}, Cwd: cwd})
		must(t, err)
		f.m.EndRun(run.ID)
		return f.fs.creates[len(f.fs.creates)-1]
	}

	// Platform with tools: gets read-only volume, MetaMounts does not have it.
	acmeSpec := createFor(acmeBot)
	wantVol := Volume{Name: "tools", ClaimName: "groundcrew-tools-acme", MountPath: "/opt/gc-tools", ReadOnly: true}
	if !slices.Contains(acmeSpec.Volumes, wantVol) {
		t.Fatalf("acme volumes %+v, want %+v", acmeSpec.Volumes, wantVol)
	}
	if mj, ok := GetMeta(acmeSpec.Metadata, MetaMounts); !ok || strings.Contains(string(mj), "gc-tools") || strings.Contains(string(mj), "tools") {
		t.Errorf("MetaMounts must not contain tools: %q", mj)
	}
	cb, err := createBody(acmeSpec, "tok")
	must(t, err)
	rawAcme, _ := json.Marshal(cb)
	if !strings.Contains(string(rawAcme), `"readOnly":true`) {
		t.Errorf("acme createBody JSON missing readOnly: %s", rawAcme)
	}

	// Platform without tools and local: no tools volume, no "readOnly" in JSON.
	for _, k := range []key.Key{otherBot, key.Local("bot", "1")} {
		sp := createFor(k)
		if len(sp.Volumes) != 2 {
			t.Errorf("%s: got %d volumes %+v, want 2", k.Platform, len(sp.Volumes), sp.Volumes)
		}
		cb, err := createBody(sp, "tok")
		must(t, err)
		raw, _ := json.Marshal(cb)
		if strings.Contains(string(raw), "readOnly") {
			t.Errorf("%s: JSON must not contain readOnly: %s", k.Platform, raw)
		}
	}

	// A sandbox made with no tools is marked old and replaced at the next run once
	// tools are enabled for its platform.
	fs2 := &fakeSandboxes{}
	m2 := NewManager(fs2, Config{Image: "img:1", Relay: f.ps.Relay, SecretsDir: f.secrets, HomeRoot: t.TempDir(), WorkRoot: "/work", EvalSymlinks: noLinks})
	cwd := "/work/ws/p-acme/" + acmeBot.ID()
	r1, err := m2.StartRun(t.Context(), wire.RunRequest{Key: acmeBot, Argv: []string{"-p", "x"}, Cwd: cwd})
	must(t, err)
	m2.EndRun(r1.ID)
	if len(fs2.creates) != 1 || slices.Contains(fs2.creates[0].Volumes, wantVol) {
		t.Fatalf("initial sandbox without tools: %+v", fs2.creates)
	}
	m2.cfg.ToolsVolume = f.ps.ToolsVolume
	if st := m2.sandboxStates(nil)[acmeBot.ID()]; !st.old {
		t.Errorf("sandbox created without tools should be marked old: %+v", st)
	}
	r2, err := m2.StartRun(t.Context(), wire.RunRequest{Key: acmeBot, Argv: []string{"-p", "x"}, Cwd: cwd})
	must(t, err)
	m2.EndRun(r2.ID)
	if len(fs2.deletes) != 1 || fs2.deletes[0] != r1.SandboxID || len(fs2.creates) != 2 || !slices.Contains(fs2.creates[1].Volumes, wantVol) {
		t.Fatalf("expected replacement with tools: deletes=%v creates=%+v", fs2.deletes, fs2.creates)
	}
	if st := m2.sandboxStates(nil)[acmeBot.ID()]; st.old {
		t.Errorf("fresh sandbox with tools should not be marked old: %+v", st)
	}
}

// The page of a task of an adapter, also while the adapter is away.
func TestTheTaskPageOfAnAdapter(t *testing.T) {
	g := newGate(t)
	f := newPageFix(t)
	f.a.Platforms = g.ps
	const page = "/api/platforms/acme/tasks/s/1"
	if got := getJSON[IssueTask](t, f, page, 200); got.Error != "The acme does not answer, so there is no transcript now." || got.Runs == nil {
		t.Errorf("the adapter is away: %+v", got)
	}
	leave := g.connect(&adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskRunsMethod: adapter.Method(func(_ context.Context, p adapter.TaskParams) (adapter.Task, error) {
			return adapter.Task{Label: adapter.Label{Name: "#1", Title: "Fix it", Status: "open"}, Runs: []adapter.TaskRun{{ID: "r1", Agent: "bot", Status: "completed"}}}, nil
		}),
		adapter.TaskStepsMethod: adapter.Method(func(_ context.Context, p adapter.StepsParams) (adapter.StepsResult, error) {
			return adapter.StepsResult{Steps: []adapter.Step{{N: 3, Kind: "say", Text: "Done."}}, Last: 3}, nil
		}),
	}})
	if got := getJSON[IssueTask](t, f, page, 200); got.Error != "" || got.Label.Platform != "acme" || got.Label.Title != "Fix it" || len(got.Runs) != 1 {
		t.Errorf("task %+v", got)
	}
	if got := getJSON[adapter.StepsResult](t, f, page+"/runs/r1?after=2", 200); got.Last != 3 || len(got.Steps) != 1 {
		t.Errorf("steps %+v", got)
	}
	leave()
	// The adapter says why there is nothing: the page shows its words, but no token.
	g.connect(&adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskRunsMethod: adapter.Method(func(context.Context, adapter.TaskParams) (adapter.Task, error) {
			return adapter.Task{}, errors.New("Acme refused the request, token=abcdef.")
		}),
	}})
	if got := getJSON[IssueTask](t, f, page, 200); !strings.HasPrefix(got.Error, "Acme refused the request, token=[REDACTED]") || got.Label.Platform != "acme" {
		t.Errorf("a fault of the adapter: %+v", got)
	}
	if r, _ := f.do("GET", "/api/platforms/gone/tasks/s/1", pageKey, "", false); r.StatusCode != 404 {
		t.Errorf("a platform with no manifest: HTTP %d", r.StatusCode)
	}
}

// The broker reads the results of the jobs only in the work folders of the platform.
func TestTheWorkFoldersOfAPlatform(t *testing.T) {
	for _, c := range []struct {
		platform, dir string
		want          bool
	}{
		{"acme", "/work/ws/p-acme/0123/repo", true},
		{"acme", "/work/ws/p-acme/0123", true},
		{"acme", "/work/ws/p-acme", false},
		{"acme", "/work/ws/p-acme/../p-other/0123", false},
		{"acme", "/work/ws/p-other/0123", false},
		{"acme", "/work/ws/a/b/workdir", false},
		{"acme", "/work/ws/local/1", false},
		{"multica", "/work/ws/a/b/workdir", true},
		{"multica", "/work/ws/local/1", false},
		{"multica", "/work/ws/p-acme/0123", false},
		{"multica", "/work/ws", false},
		{"multica", "/etc/ws/a/b", false},
		{"multica", "ws/a/b/c/d", false},
	} {
		if got := (&remotePlatform{name: c.platform}).ownFolder(c.dir); got != c.want {
			t.Errorf("%s of %s: %t", c.dir, c.platform, got)
		}
	}
}

func TestSkillsRenderForAdapters(t *testing.T) {
	f := newGate(t)
	f.server.Version = "v1.2.3"
	f.server.Skills = &SkillService{
		WebFetch:    &WebFetchService{Agents: []string{"bot", "acme/mia"}},
		Connector:   &ConnectorService{BaseURL: "http://conn", TokenFile: "tok", Agents: []string{"all"}},
		Audio:       &AudioService{APIKey: "k", Agents: []string{"other/mia"}},
		Macs:        func() (int, int, int) { return 1, 1, 8 },
		CanSendJobs: AgentSet([]string{"My Bot", "acme/My Bot", "other/mia"}),
	}

	// Adapter token renders only its own platform's agents (D14).
	c := &adapter.Client{URL: f.srv.URL, Platform: "acme", Token: func() (string, error) { return acmeToken, nil }}
	ans, err := c.Skills(t.Context(), adapter.SkillsRequest{Agents: []adapter.SkillsAgent{
		{Scope: "repo1", Agent: "mia", Name: "My Bot"},
		{Scope: "repo1", Agent: "bot", Name: "Bot"},
		{Scope: "repo1", Agent: "spy", Name: "other/mia"},
	}})
	must(t, err)
	if ans.Version != "v1.2.3" {
		t.Errorf("version %q, want v1.2.3", ans.Version)
	}
	wantAgents := [][]string{
		{"usage", "web-fetch", "connector", "macos-run"},
		{"usage", "connector"},
		{"usage", "connector"},
	}
	if len(ans.Agents) != len(wantAgents) {
		t.Fatalf("agents %v, want %v", ans.Agents, wantAgents)
	}
	for i, w := range wantAgents {
		if !slices.Equal(ans.Agents[i], w) {
			t.Errorf("agents[%d] = %v, want %v", i, ans.Agents[i], w)
		}
	}
	// Only skills that at least one agent gets are in ans.Skills; wakes is true.
	if len(ans.Skills) != 4 {
		t.Errorf("skills keys %v, want 4", ans.Skills)
	}
	if _, hasAudio := ans.Skills["audio"]; hasAudio {
		t.Error("acme got audio skill text that none of its agents get")
	}
	if !strings.Contains(ans.Skills["macos-run"].Content, "wakes") {
		t.Errorf("macos-run should be rendered with wakes=true, got: %s", ans.Skills["macos-run"].Content)
	}

	// The broker knows no agents of its own.
	if code, body := f.do("POST", "/v1/skills/render", masterToken, `{"agents":[]}`); code != 403 {
		t.Errorf("token of the broker: HTTP %d %s, want 403", code, body)
	}

	// Empty list and limit of 500 agents succeed.
	if code, body := f.do("POST", "/v1/skills/render", acmeToken, `{"agents":[]}`); code != 200 {
		t.Errorf("empty agents: HTTP %d %s", code, body)
	}
	big := adapter.SkillsRequest{Agents: make([]adapter.SkillsAgent, adapter.SkillsAgentsMax)}
	for i := range big.Agents {
		big.Agents[i] = adapter.SkillsAgent{Scope: "s", Agent: fmt.Sprintf("a%d", i)}
	}
	if ans, err := c.Skills(t.Context(), big); err != nil || len(ans.Agents) != adapter.SkillsAgentsMax {
		t.Errorf("500 agents: %d %v", len(ans.Agents), err)
	}

	// Errors: 401 without good token, 400 for bad body, bad ID, or >500 agents.
	for _, tok := range []string{"", "wrong"} {
		if code, _ := f.do("POST", "/v1/skills/render", tok, `{"agents":[]}`); code != 401 {
			t.Errorf("token %q: HTTP %d, want 401", tok, code)
		}
	}
	tooMany := adapter.SkillsRequest{Agents: append(big.Agents, adapter.SkillsAgent{Scope: "s", Agent: "extra"})}
	tooManyBytes, _ := json.Marshal(tooMany)
	for name, body := range map[string]string{
		"bad json":    "{",
		"empty scope": `{"agents":[{"scope":"","agent":"a"}]}`,
		"bad scope":   `{"agents":[{"scope":"a/b","agent":"a"}]}`,
		"empty agent": `{"agents":[{"scope":"s","agent":""}]}`,
		"other/agent": `{"agents":[{"scope":"s","agent":"other/mia"}]}`,
		"501 agents":  string(tooManyBytes),
	} {
		if code, resp := f.do("POST", "/v1/skills/render", acmeToken, body); code != 400 {
			t.Errorf("%s: HTTP %d %s, want 400", name, code, resp)
		}
	}
}

func TestSkillsChangedFrame(t *testing.T) {
	f := newGate(t)
	got := make(chan struct{}, 10)
	f.connect(&adapter.Client{SkillsChanged: func() { got <- struct{}{} }})

	waitFrame := func(what string) {
		t.Helper()
		select {
		case <-got:
		case <-time.After(5 * time.Second):
			t.Fatalf("timeout waiting for %s", what)
		}
	}
	// Frame at the start of the stream.
	waitFrame("initial skills frame")

	// Frame after a change.
	f.a.SkillsChanged()
	waitFrame("skills frame after change")

	// A client that connects late (after a change while it was away) still gets a frame at connect.
	f.a.SkillsChanged()
	late := make(chan struct{}, 10)
	c2 := &adapter.Client{
		URL:           f.srv.URL,
		Platform:      "other",
		Token:         func() (string, error) { return otherToken, nil },
		SkillsChanged: func() { late <- struct{}{} },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = c2.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-late:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for initial skills frame on late client")
	}
}
