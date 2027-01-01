package adapter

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
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

func TestMain(m *testing.M) {
	EventRetry, ConnectPause, ConnectPauseMax = 5*time.Millisecond, time.Millisecond, 5*time.Millisecond
	m.Run()
}

// fakeBroker keeps each event until its ack, as the broker does.
type fakeBroker struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	open     []Event
	loseAcks int                 // so many acks get an error
	onAck    func(*http.Request) // runs before the answer to an ack
	live     chan string
	cut      chan struct{} // ends the stream
	streams  int
	acks     []string
	answers  map[string]Answer
	off      []bool
	tokens   []string
	features string
	files    map[string][]byte
}

func newFakeBroker(t *testing.T) *fakeBroker {
	f := &fakeBroker{t: t, live: make(chan string, 100), cut: make(chan struct{}), answers: map[string]Answer{}, files: map[string][]byte{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/adapters/acme/stream", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.streams++
		f.tokens = append(f.tokens, r.Header.Get("X-GC-Token"))
		open := slices.Clone(f.open)
		feats := f.features
		f.mu.Unlock()
		if feats != "" {
			w.Header().Set(FeaturesHeader, feats)
		}
		for _, e := range open {
			b, _ := json.Marshal(e)
			fmt.Fprintf(w, "event: event\ndata: %s\n\n", b)
		}
		w.(http.Flusher).Flush()
		for {
			select {
			case s := <-f.live:
				_, _ = io.WriteString(w, s)
				w.(http.Flusher).Flush()
			case <-f.cut:
				return
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("POST /v1/adapters/acme/ack", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			IDs []string `json:"ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if f.onAck != nil {
			f.onAck(r)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.loseAcks > 0 {
			f.loseAcks--
			http.Error(w, "no", 500)
			return
		}
		f.acks = append(f.acks, body.IDs...)
		f.open = slices.DeleteFunc(f.open, func(e Event) bool { return slices.Contains(body.IDs, e.ID) })
		w.WriteHeader(204)
	})
	mux.HandleFunc("POST /v1/adapters/acme/calls/{id}", func(w http.ResponseWriter, r *http.Request) {
		var a Answer
		_ = json.NewDecoder(r.Body).Decode(&a)
		f.mu.Lock()
		f.answers[r.PathValue("id")] = a
		f.mu.Unlock()
		w.WriteHeader(204)
	})
	mux.HandleFunc("PUT /v1/adapters/acme/off", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Off bool }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.off = append(f.off, body.Off)
		f.mu.Unlock()
		w.WriteHeader(204)
	})
	mux.HandleFunc("PUT /v1/adapters/acme/files/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-GC-Token") != "tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.files[r.PathValue("id")] = b
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /v1/adapters/acme/files/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-GC-Token") != "tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		b, ok := f.files[r.PathValue("id")]
		f.mu.Unlock()
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = w.Write(b)
	})
	mux.HandleFunc("POST /v1/skills/render", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-GC-Token") != "tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req SkillsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(req.Agents) > 0 && req.Agents[0].Agent == "fail" {
			http.Error(w, "bad agent", http.StatusBadRequest)
			return
		}
		ans := SkillsAnswer{
			Version: "test-ver",
			Skills:  map[string]SkillText{"usage": {Description: "Usage", Content: "body"}},
			Agents:  make([][]string, len(req.Agents)),
		}
		for i := range req.Agents {
			ans.Agents[i] = []string{"usage"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ans)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeBroker) add(e Event) {
	b, _ := json.Marshal(e)
	f.mu.Lock()
	f.open = append(f.open, e)
	f.mu.Unlock()
	f.live <- fmt.Sprintf("event: event\ndata: %s\n\n", b)
}

func (f *fakeBroker) wait(what string, ok func() bool) {
	f.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		f.mu.Lock()
		done := ok()
		f.mu.Unlock()
		if done {
			return
		}
	}
	f.t.Fatalf("timeout: %s", what)
}

// start runs c to the end of the test, and sees that no goroutine stays.
func (f *fakeBroker) start(c *Client) *Client {
	c.URL, c.Platform = f.srv.URL, "acme"
	if c.Token == nil {
		c.Token = func() (string, error) { return "tok", nil }
	}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- c.Run(ctx) }()
	f.t.Cleanup(func() {
		cancel()
		select {
		case err := <-ended:
			if !errors.Is(err, context.Canceled) {
				f.t.Errorf("Run gave %v", err)
			}
		case <-time.After(5 * time.Second):
			f.t.Error("Run did not end")
		}
	})
	return c
}

func ev(id, task string) Event {
	return Event{ID: id, Type: JobsCompleted, Key: Key{Platform: "acme", Scope: "s", Agent: "a", Kind: key.KindTask, TaskID: task}, Text: "go"}
}

func TestEventAgainAfterACutAndALostAck(t *testing.T) {
	f := newFakeBroker(t)
	f.open, f.loseAcks = []Event{ev("e1", "t1")}, 1
	var mu sync.Mutex
	got := map[string]int{}
	release := make(chan struct{})
	f.start(&Client{Event: func(ctx context.Context, e Event) error {
		mu.Lock()
		got[e.ID]++
		mu.Unlock()
		if e.ID == "e2" {
			<-release
		}
		return nil
	}})
	f.wait("the ack of e1 after a lost one", func() bool { return slices.Contains(f.acks, "e1") })

	// The stream is cut while e2 is in work, so e2 comes again.
	f.add(ev("e2", "t1"))
	f.wait("e2 in work", func() bool { mu.Lock(); defer mu.Unlock(); return got["e2"] == 1 })
	f.cut <- struct{}{}
	f.wait("a new stream", func() bool { return f.streams == 2 })
	close(release)
	f.wait("the ack of e2", func() bool { return slices.Contains(f.acks, "e2") && len(f.open) == 0 })

	// The broker lost the ack of e2, for example in a stop. The client gives it again.
	f.mu.Lock()
	f.acks = nil
	f.mu.Unlock()
	f.add(ev("e2", "t1"))
	f.wait("the second ack of e2", func() bool { return slices.Contains(f.acks, "e2") })
	mu.Lock()
	defer mu.Unlock()
	if got["e1"] != 1 || got["e2"] != 1 {
		t.Errorf("the work was done %v times", got)
	}
}

// The broker has the ack and sends the event again before the client has the answer.
func TestAnEventThatComesAgainDuringItsAckGetsOneMore(t *testing.T) {
	f := newFakeBroker(t)
	f.open = []Event{ev("e1", "t1")}
	var works atomic.Int32
	next := make(chan struct{})
	var once sync.Once
	f.onAck = func(r *http.Request) {
		once.Do(func() {
			f.add(ev("e1", "t1"))
			f.add(ev("e2", "t2")) // when this one is in work, the client has the second e1
			select {
			case <-next:
			case <-r.Context().Done():
			}
		})
	}
	f.start(&Client{Event: func(_ context.Context, e Event) error {
		if e.ID == "e2" {
			close(next)
		} else {
			works.Add(1)
		}
		return nil
	}})
	acks := func() (n int) {
		for _, id := range f.acks {
			if id == "e1" {
				n++
			}
		}
		return n
	}
	f.wait("the second ack of e1", func() bool { return acks() == 2 })
	if n := works.Load(); n != 1 {
		t.Errorf("the work was done %d times", n)
	}
}

// The adapter does the work of an event and stops before the ack, as in an update that
// replaces the broker and the adapter.
func TestAnEventIsDoneOneTimeAlsoAfterAStart(t *testing.T) {
	f := newFakeBroker(t)
	f.open, f.loseAcks = []Event{ev("e1", "t1")}, 1_000_000
	file := filepath.Join(t.TempDir(), "events.json")
	var works atomic.Int32
	work := func(context.Context, Event) error { works.Add(1); return nil }
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	c := &Client{URL: f.srv.URL, Platform: "acme", Token: func() (string, error) { return "tok", nil }, Event: work, DoneFile: file}
	go func() { defer close(ended); _ = c.Run(ctx) }()
	f.wait("a lost ack", func() bool { return f.loseAcks < 1_000_000 })
	cancel()
	<-ended

	f.mu.Lock()
	f.loseAcks = 0
	f.mu.Unlock()
	f.start(&Client{Event: work, DoneFile: file})
	f.wait("the ack", func() bool { return len(f.open) == 0 })
	if n := works.Load(); n != 1 {
		t.Errorf("the work was done %d times", n)
	}
	// A bad file is not a reason to stop.
	if err := os.WriteFile(file, []byte("no JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := newFakeBroker(t)
	g.open = []Event{ev("e2", "t1")}
	g.start(&Client{Event: work, DoneFile: file})
	g.wait("the ack of e2", func() bool { return len(g.open) == 0 })
}

func TestEventsOfOneKeyInOrder(t *testing.T) {
	f := newFakeBroker(t)
	var mu sync.Mutex
	var got []string
	bad := 3
	f.start(&Client{Event: func(ctx context.Context, e Event) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, e.ID)
		if e.ID == "a1" && bad > 0 {
			bad--
			return errors.New("the platform is away")
		}
		return nil
	}})
	for _, e := range []Event{ev("a1", "a"), ev("a2", "a"), ev("b1", "b")} {
		f.add(e)
	}
	// An event of the first moment can come two times, so there can be more acks.
	f.wait("all acks", func() bool { return len(f.acks) >= 3 && len(f.open) == 0 })
	if f.acks[0] != "b1" {
		t.Errorf("acks %v: the error of a1 held b1", f.acks)
	}
	mu.Lock()
	defer mu.Unlock()
	if s := strings.Join(slices.DeleteFunc(got, func(id string) bool { return id == "b1" }), " "); s != "a1 a1 a1 a1 a2" {
		t.Errorf("events %s", s)
	}
}

// More events than slots have an error at the same time. They do not hold a good one.
func TestEventsWithAnErrorGiveTheirSlot(t *testing.T) {
	f := newFakeBroker(t)
	f.start(&Client{Event: func(ctx context.Context, e Event) error {
		if e.ID == "good" {
			return nil
		}
		return errors.New("away")
	}})
	for i := range eventsAtOnce + 2 {
		f.add(ev(fmt.Sprint("bad", i), fmt.Sprint("t", i)))
	}
	f.add(ev("good", "t"))
	f.wait("the good event", func() bool { return slices.Contains(f.acks, "good") })
}

func TestCalls(t *testing.T) {
	f := newFakeBroker(t)
	f.start(&Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		TaskStateMethod: Method(func(_ context.Context, p TaskParams) (StateResult, error) {
			if p.Key.TaskID == "gone" {
				return StateResult{}, errors.New("no such task")
			}
			return StateResult{TaskClosed}, nil
		}),
	}})
	for _, q := range []string{
		`{"id":"c1","method":"task.state","params":{"key":{"platform":"acme","task_id":"t1"}}}`,
		`{"id":"c2","method":"task.state","params":{"key":{"task_id":"gone"}}}`,
		`{"id":"c3","method":"task.state","params":{"key":7}}`,
		`{"id":"c4","method":"task.other","params":{}}`,
	} {
		f.live <- "event: call\ndata: " + q + "\n\n"
	}
	f.live <- "event: ping\ndata: {}\n\n"
	f.wait("four answers", func() bool { return len(f.answers) == 4 })
	if a := f.answers["c1"]; string(a.Result) != `{"state":"closed"}` || a.Error != "" {
		t.Errorf("c1: %s %q", a.Result, a.Error)
	}
	for id, want := range map[string]string{"c2": "no such task", "c3": "bad params", "c4": "unknown method task.other"} {
		if a := f.answers[id]; !strings.Contains(a.Error, want) || a.Result != nil {
			t.Errorf("%s: %s %q, want the error %q", id, a.Result, a.Error, want)
		}
	}
}

func TestANewTokenCountsAtOnce(t *testing.T) {
	f := newFakeBroker(t)
	var mu sync.Mutex
	tok := "one"
	c := f.start(&Client{Token: func() (string, error) { mu.Lock(); defer mu.Unlock(); return tok, nil }})
	f.wait("a stream", func() bool { return f.streams == 1 })
	mu.Lock()
	tok = "two"
	mu.Unlock()
	f.cut <- struct{}{}
	f.wait("a new stream", func() bool { return f.streams == 2 })
	if s := strings.Join(f.tokens, " "); s != "one two" {
		t.Errorf("tokens %s", s)
	}
	for _, off := range []bool{true, false} {
		if err := c.SetOff(t.Context(), off); err != nil {
			t.Error(err)
		}
	}
	if !slices.Equal(f.off, []bool{true, false}) {
		t.Errorf("off %v", f.off)
	}
}

// A network that loses packets gives no error, so the client looks at the pings.
func TestAQuietStreamEnds(t *testing.T) {
	old := StreamQuiet
	StreamQuiet = 30 * time.Millisecond
	f := newFakeBroker(t)
	t.Cleanup(func() { StreamQuiet = old })
	f.start(&Client{})
	f.wait("a second stream", func() bool { return f.streams >= 2 })
}

func TestSkillsClientAndFrames(t *testing.T) {
	f := newFakeBroker(t)
	// An old client (nil SkillsChanged) ignores skills and unknown frames and still answers calls.
	c := f.start(&Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		TaskStateMethod: Method(func(_ context.Context, _ TaskParams) (StateResult, error) {
			return StateResult{TaskOpen}, nil
		}),
	}})
	f.wait("first stream", func() bool { return f.streams == 1 })
	f.live <- "event: unknown_future\ndata: {\"x\":1}\n\n"
	f.live <- "event: skills\ndata: {}\n\n"
	f.live <- `event: call` + "\n" + `data: {"id":"c1","method":"task.state","params":{"key":{"platform":"acme","task_id":"t1"}}}` + "\n\n"
	f.wait("call answer after unknown and skills frames", func() bool { return len(f.answers) == 1 })

	ans, err := c.Skills(t.Context(), SkillsRequest{Agents: []SkillsAgent{{Scope: "s", Agent: "a", Name: "Ada"}}})
	if err != nil || ans.Version != "test-ver" || len(ans.Agents) != 1 || !slices.Equal(ans.Agents[0], []string{"usage"}) || ans.Skills["usage"].Content != "body" {
		t.Fatalf("Skills: %+v %v", ans, err)
	}
	if _, err := c.Skills(t.Context(), SkillsRequest{Agents: []SkillsAgent{{Scope: "s", Agent: "fail"}}}); err == nil {
		t.Error("bad Skills request had no error")
	}

	// A client with SkillsChanged gets the frame.
	f2 := newFakeBroker(t)
	got := make(chan struct{}, 2)
	f2.start(&Client{SkillsChanged: func() { got <- struct{}{} }})
	f2.wait("second stream", func() bool { return f2.streams == 1 })
	f2.live <- "event: skills\ndata: {}\n\n"
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for SkillsChanged")
	}
}

func TestNilEventHandlerSendsAck(t *testing.T) {
	f := newFakeBroker(t)
	f.open = []Event{ev("e1", "t1")}
	f.start(&Client{})
	f.wait("the ack of e1", func() bool { return slices.Contains(f.acks, "e1") && len(f.open) == 0 })
}

func TestDoneFileRetriesLostAck(t *testing.T) {
	f := newFakeBroker(t)
	f.open, f.loseAcks = []Event{ev("e1", "t1")}, 1
	file := filepath.Join(t.TempDir(), "events.json")
	if err := os.WriteFile(file, []byte(`["e1"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	var works atomic.Int32
	f.start(&Client{Event: func(context.Context, Event) error { works.Add(1); return nil }, DoneFile: file})
	f.wait("the ack of e1 after a transient error", func() bool { return len(f.open) == 0 })
	if n := works.Load(); n != 0 {
		t.Errorf("the work ran %d times", n)
	}
}

func TestFilesFeaturesAndTaskToolUnsupported(t *testing.T) {
	f := newFakeBroker(t)
	f.features = FeatureTaskTool
	c := f.start(&Client{})
	f.wait("connected with features", func() bool { has, _ := c.HasFeature(FeatureTaskTool); return has })

	const fid = "0123456789abcdef0123456789abcdef"
	if err := c.PutFile(t.Context(), fid, strings.NewReader("hello file")); err != nil {
		t.Fatalf("PutFile: %v", err)
	}
	rc, err := c.GetFile(t.Context(), fid)
	if err != nil {
		t.Fatalf("GetFile: %v", err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || string(got) != "hello file" {
		t.Fatalf("GetFile body = %q, err = %v", got, err)
	}
	if _, err := c.GetFile(t.Context(), "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err == nil {
		t.Errorf("GetFile missing ID should fail")
	}

	// Unhandled task.tool answers "unsupported".
	f.live <- `event: call` + "\n" + `data: {"id":"t1","method":"task.tool","params":{"op":"show"}}` + "\n\n"
	f.wait("task.tool answer", func() bool { _, ok := f.answers["t1"]; return ok })
	if a := f.answers["t1"]; a.Error != ErrUnsupported.Error() {
		t.Errorf("unhandled task.tool error = %q, want %q", a.Error, ErrUnsupported.Error())
	}

	// Reconnecting to an old broker (no feature header) clears HasFeature.
	f.mu.Lock()
	f.features = ""
	f.mu.Unlock()
	f.cut <- struct{}{}
	f.wait("reconnected without features", func() bool {
		has, connected := c.HasFeature(FeatureTaskTool)
		return f.streams >= 2 && connected && !has
	})
}
