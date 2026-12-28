package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

type fakeLimitUsage struct {
	mu   sync.Mutex
	view *UsageView
	n    int
}

func (f *fakeLimitUsage) Last(string) *UsageView { f.mu.Lock(); defer f.mu.Unlock(); return f.view }
func (f *fakeLimitUsage) Refresh(context.Context, string) *UsageView {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	return f.view
}

type limitWaker struct {
	noPlatform
	mu     sync.Mutex
	calls  []string
	cancel func(ctx context.Context, ws, task string) error
}

func (*limitWaker) Name() string { return key.PlatformMultica }
func (*limitWaker) Has(kind key.Kind, c adapter.Capability) bool {
	if c == adapter.CapCancel {
		return kind == key.KindIssue || kind == key.KindChat || kind == key.KindAutopilot || kind == key.KindTask
	}
	return kind == key.KindIssue && c == adapter.CapWake
}
func (*limitWaker) On() bool { return true }
func (f *limitWaker) Wake(_ context.Context, k key.Key, e WakeEvent) error {
	f.mu.Lock()
	f.calls = append(f.calls, k.Scope+"/"+k.TaskID+"/"+k.Agent+": "+e.Text)
	f.mu.Unlock()
	if e.Done != nil {
		e.Done()
	}
	return nil
}
func (f *limitWaker) CancelRun(ctx context.Context, k key.Key, externalRunID string) error {
	f.mu.Lock()
	fn := f.cancel
	f.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, k.Scope, externalRunID)
}

var (
	limitT0     = time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)
	limIssueKey = key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "iss1"}
	limTaskKey  = key.Local("claude", "t1")
)

func newLimits(t *testing.T) (*LimitService, *time.Time, *limitWaker) {
	now := limitT0
	w := &limitWaker{}
	l := &LimitService{File: filepath.Join(t.TempDir(), "s", "state.json"), Platforms: NewPlatforms(w), Now: func() time.Time { return now }}
	return l, &now, w
}

func TestLimitBlockEndsAtTheResetAndWakesTheIssue(t *testing.T) {
	l, now, w := newLimits(t)
	b := l.Hit(limIssueKey, "claude", "weekly limit", limitT0.Add(2*time.Hour))
	if !b.Until.Equal(limitT0.Add(2 * time.Hour)) {
		t.Fatalf("until %v", b.Until)
	}
	l.Wait(limTaskKey, "claude")
	if _, ok := l.Blocked("claude"); !ok {
		t.Fatal("claude is not blocked")
	}
	if _, ok := l.Blocked("codex"); ok {
		t.Fatal("codex is blocked")
	}
	if v := l.View(); len(v.Blocks) != 1 || len(v.Waits) != 2 {
		t.Fatalf("view %+v", v)
	}
	*now = limitT0.Add(time.Hour)
	l.Tick(context.Background())
	if _, ok := l.Blocked("claude"); !ok || len(w.calls) != 0 {
		t.Fatalf("the block ended early; wakes %v", w.calls)
	}
	*now = limitT0.Add(2*time.Hour + time.Second)
	l.Tick(context.Background())
	if _, ok := l.Blocked("claude"); ok {
		t.Fatal("the block did not end")
	}
	// Only the issue gets a wake-up; the command line task asks again itself.
	if len(w.calls) != 1 || !strings.HasPrefix(w.calls[0], "ws1/iss1/ag1: The usage limit of claude ended.") {
		t.Fatalf("wakes %q", w.calls)
	}
	if v := l.View(); len(v.Blocks) != 0 || len(v.Waits) != 0 {
		t.Fatalf("view after the reset %+v", v)
	}
}

func TestLimitWithNoResetTimeUsesTheUsageThenTheDefault(t *testing.T) {
	l, _, _ := newLimits(t)
	if b := l.Hit(limIssueKey, "grok", "", time.Time{}); !b.Until.Equal(limitT0.Add(limitDefaultBlock)) {
		t.Fatalf("default block: %v", b.Until)
	}
	l.Usage = &fakeLimitUsage{view: &UsageView{Limited: true, Windows: []UsageWindow{
		{Name: "5 hours", UsedPercent: 40, Resets: limitT0.Add(time.Hour)},
		{Name: "7 days", UsedPercent: 100, Resets: limitT0.Add(30 * time.Hour)},
	}}}
	if b := l.Hit(limIssueKey, "codex", "", limitT0.Add(-time.Minute)); !b.Until.Equal(limitT0.Add(30 * time.Hour)) {
		t.Fatalf("block from the usage: %v", b.Until)
	}
	// A later hit with a shorter time does not make the block shorter.
	if b := l.Hit(limIssueKey, "codex", "", limitT0.Add(time.Hour)); !b.Until.Equal(limitT0.Add(30 * time.Hour)) {
		t.Fatalf("block got shorter: %v", b.Until)
	}
}

func TestLimitBlockEndsEarlyWhenTheUsageIsFree(t *testing.T) {
	l, now, w := newLimits(t)
	u := &fakeLimitUsage{view: &UsageView{Limited: true, Windows: []UsageWindow{{Name: "7 days", UsedPercent: 100, Resets: limitT0.Add(48 * time.Hour)}}}}
	l.Usage = u
	l.Hit(limIssueKey, "claude", "weekly limit", limitT0.Add(48*time.Hour))
	l.Tick(context.Background())
	l.Tick(context.Background())
	if u.n != 1 {
		t.Fatalf("usage reads in one probe time: %d", u.n)
	}
	if _, ok := l.Blocked("claude"); !ok {
		t.Fatal("the block ended with a full window")
	}
	u.mu.Lock()
	u.view = &UsageView{Windows: []UsageWindow{{Name: "7 days", UsedPercent: 17, Resets: limitT0.Add(48 * time.Hour)}}}
	u.mu.Unlock()
	*now = limitT0.Add(limitProbeEvery)
	l.Tick(context.Background())
	if _, ok := l.Blocked("claude"); ok || len(w.calls) != 1 {
		t.Fatalf("the stale block stayed; wakes %v", w.calls)
	}
	// A usage read with an error is not "free".
	if usageFree(&UsageView{Error: "HTTP 500", Windows: []UsageWindow{{UsedPercent: 1}}}) || usageFree(&UsageView{}) || usageFree(nil) {
		t.Fatal("usageFree accepts a read with no data")
	}
}

// A service refuses work when a very small part of the limit is left: that is no reset.
func TestLimitBlockStaysWhenAlmostNothingIsLeft(t *testing.T) {
	l, now, w := newLimits(t)
	u := &fakeLimitUsage{view: &UsageView{Windows: []UsageWindow{{Name: "7 days", UsedPercent: 99.8, Resets: limitT0.Add(21 * time.Hour)}}}}
	l.Usage = u
	l.Hit(limIssueKey, "agy", "Individual quota reached", limitT0.Add(21*time.Hour))
	*now = limitT0.Add(time.Hour)
	l.Tick(context.Background())
	if _, ok := l.Blocked("agy"); !ok || len(w.calls) != 0 {
		t.Fatalf("the block ended with 0.2%% left; wakes %q", w.calls)
	}
	*now = limitT0.Add(21*time.Hour + time.Second)
	l.Tick(context.Background())
	if _, ok := l.Blocked("agy"); ok || len(w.calls) != 1 {
		t.Fatalf("the block did not end at the reset; wakes %q", w.calls)
	}
}

func TestLimitStateStaysThroughARestartAndReleaseIsManual(t *testing.T) {
	l, _, w := newLimits(t)
	l.Hit(limIssueKey, "claude", "weekly limit", limitT0.Add(2*time.Hour))
	l2 := &LimitService{File: l.File, Platforms: NewPlatforms(w), Now: l.Now}
	if b, ok := l2.Blocked("claude"); !ok || b.Reason != "weekly limit" {
		t.Fatalf("after the restart: %+v %v", b, ok)
	}
	if err := l2.Release(context.Background(), "codex"); err == nil {
		t.Fatal("release of a program with no block gave no error")
	}
	if err := l2.Release(context.Background(), "claude"); err != nil {
		t.Fatal(err)
	}
	if _, ok := l2.Blocked("claude"); ok || len(w.calls) != 1 {
		t.Fatalf("after Run now: wakes %v", w.calls)
	}
}

// The adapter is away at the reset: the wait stays in the file, and each next broker
// sends the wake-up with the same ID until the ack.
func TestALimitWakeUpStaysUntilTheAck(t *testing.T) {
	acme := newFakePlatform("acme", allPlatformCaps(key.KindTask))
	acme.holdDone, acme.wakeErr = true, errors.New("the disk is full")
	now, file := limitT0, filepath.Join(t.TempDir(), "limits.json")
	broker := func() *LimitService {
		return &LimitService{File: file, Platforms: NewPlatforms(acme), Now: func() time.Time { return now }}
	}
	kept := func() limitState {
		var st limitState
		b, err := os.ReadFile(file)
		must(t, err)
		must(t, json.Unmarshal(b, &st))
		return st
	}
	l := broker()
	l.Hit(acmeBot, "claude", "", now.Add(time.Hour))
	now = now.Add(time.Hour + time.Second)
	l.Tick(t.Context())
	if len(acme.wakes) != 0 || len(kept().Waits) != 1 {
		t.Fatal("a wake-up that had an error is lost")
	}
	acme.wakeErr = nil
	for range 3 { // one event, not one for each look
		l.Tick(t.Context())
	}
	if _, ok := l.Blocked("claude"); ok || len(acme.wakes) != 1 || len(l.View().Blocks) != 0 {
		t.Fatalf("after the reset: %d wake-ups, view %+v", len(acme.wakes), l.View())
	}
	first := acme.wakes[0].ev
	if st := kept(); len(st.Waits) != 1 || len(st.Blocks) != 1 || len(st.Wakes) != 0 {
		t.Fatalf("with no ack: %+v", st)
	}

	l = broker()
	l.Tick(t.Context())
	if len(acme.wakes) != 2 || acme.wakes[1].ev.ID != first.ID {
		t.Fatalf("the next broker: %+v", acme.wakes)
	}
	// A run of the task gets to the limit again before the ack: that is a new wait.
	l.Hit(acmeBot, "claude", "", now.Add(time.Hour))
	acme.wakes[1].ev.Done()
	if !l.Wait(acmeBot, "claude") || len(kept().Waits) != 1 {
		t.Fatal("the ack of the first wake-up took the second wait away")
	}
	now = now.Add(2 * time.Hour)
	l.Tick(t.Context())
	if len(acme.wakes) != 3 || acme.wakes[2].ev.ID == first.ID {
		t.Fatalf("the second reset: %+v", acme.wakes)
	}
	acme.wakes[2].ev.Done()
	if st := kept(); len(st.Waits)+len(st.Blocks) != 0 || len(st.Wakes[acmeBot.ID()]) != 2 {
		t.Fatalf("after the ack: %+v", st)
	}

	// The person takes the platform away: nobody waits for the ack.
	l.Hit(acmeBot, "claude", "", now.Add(time.Hour))
	now = now.Add(2 * time.Hour)
	l.Tick(t.Context())
	acme.mu.Lock()
	acme.off = true
	acme.mu.Unlock()
	l.Tick(t.Context())
	if st := kept(); len(st.Waits)+len(st.Blocks) != 0 {
		t.Fatalf("with the platform off: %+v", st)
	}
}

func TestLimitWakeHasADailyMaximum(t *testing.T) {
	l, now, w := newLimits(t)
	for i := 0; i < limitWakeDailyMax+3; i++ {
		l.Hit(limIssueKey, "claude", "", now.Add(time.Minute))
		*now = now.Add(2 * time.Minute)
		l.Tick(context.Background())
	}
	if len(w.calls) != limitWakeDailyMax {
		t.Fatalf("wakes %d, want %d", len(w.calls), limitWakeDailyMax)
	}
}

func TestRunStartIsRefusedAtALimit(t *testing.T) {
	l, _, _ := newLimits(t)
	fr := &fakeRuns{run: Run{ID: "r1"}, ended: make(chan string, 1)}
	s := NewServer(fr, testToken)
	s.Limits = l
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	if resp := postRun(t, srv.URL, testToken, wire.RunRequest{Key: limTaskKey}); resp.StatusCode != 201 {
		t.Fatalf("with no block: %d", resp.StatusCode)
	}
	l.Hit(limIssueKey, "claude", "weekly limit", limitT0.Add(time.Hour))
	l.Now = func() time.Time { return limitT0 }
	resp := postRunKeep(t, srv.URL, wire.RunRequest{Key: limTaskKey, Program: "claude"})
	defer resp.Body.Close()
	var out map[string]string
	b, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(b, &out)
	if resp.StatusCode != 429 || out["code"] != "LIMIT" || out["program"] != "claude" || out["until"] != "2026-12-14T07:00:00Z" || out["reason"] != "weekly limit" || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("status %d body %s", resp.StatusCode, b)
	}
	if v := l.View(); len(v.Waits) != 2 {
		t.Fatalf("the refused task does not wait: %+v", v.Waits)
	}
	// A different program still runs.
	if resp := postRun(t, srv.URL, testToken, wire.RunRequest{Key: limTaskKey, Program: "codex"}); resp.StatusCode != 201 {
		t.Fatalf("codex: %d", resp.StatusCode)
	}
}

// A failed run makes Multica wake the agent that gave the work, and its comment
// starts a new run of the agent at the limit: a loop. So only the first refused
// run of a task fails. The next ones are cancelled, because the broker wakes the
// issue after the reset.
func TestARefusedRunOfATaskThatWaitsIsCancelled(t *testing.T) {
	type cancel struct{ ws, task string }
	setup := func(t *testing.T) (*LimitService, *Server, *limitWaker, *[]cancel, func(wire.RunRequest) string) {
		l, _, w := newLimits(t)
		s := NewServer(&fakeRuns{run: Run{ID: "r1"}, ended: make(chan string, 1)}, testToken)
		s.Limits = l
		var calls []cancel
		w.cancel = func(_ context.Context, ws, task string) error {
			calls = append(calls, cancel{ws, task})
			return nil
		}
		s.Platforms = NewPlatforms(w)
		srv := httptest.NewServer(s.Handler())
		t.Cleanup(srv.Close)
		return l, s, w, &calls, func(rq wire.RunRequest) string {
			resp := postRunKeep(t, srv.URL, rq)
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != 429 || !strings.Contains(string(b), `"code":"LIMIT"`) {
				t.Fatalf("status %d body %s", resp.StatusCode, b)
			}
			return string(b)
		}
	}
	run := func(task string) wire.RunRequest {
		return wire.RunRequest{Key: limIssueKey, Program: "claude", Env: map[string]string{"MULTICA_TASK_ID": task}}
	}
	other := key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag2", Kind: key.KindIssue, TaskID: "iss1"}

	t.Run("from the second refusal", func(t *testing.T) {
		l, _, _, calls, post := setup(t)
		l.Hit(other, "claude", "5-hour limit", limitT0.Add(time.Hour))
		post(run("t1"))
		if len(*calls) != 0 {
			t.Fatalf("the first refused run was cancelled: %v", *calls)
		}
		post(run("t2"))
		post(run("t3"))
		if len(*calls) != 2 || (*calls)[0] != (cancel{"ws1", "t2"}) || (*calls)[1] != (cancel{"ws1", "t3"}) {
			t.Fatalf("cancelled %v", *calls)
		}
	})
	t.Run("the run that hit the limit is the first", func(t *testing.T) {
		l, _, _, calls, post := setup(t)
		l.Hit(limIssueKey, "claude", "5-hour limit", limitT0.Add(time.Hour))
		post(run("t2"))
		if len(*calls) != 1 {
			t.Fatalf("cancelled %v", *calls)
		}
	})
	t.Run("not when no wake-up comes", func(t *testing.T) {
		l, s, w, calls, post := setup(t)
		l.Hit(limIssueKey, "claude", "5-hour limit", limitT0.Add(time.Hour))
		for i := 0; i < limitWakeDailyMax; i++ {
			l.st.Wakes[limIssueKey.ID()] = append(l.st.Wakes[limIssueKey.ID()], limitT0)
		}
		post(run("t2")) // the wake-ups of the day are used
		delete(l.st.Wakes, limIssueKey.ID())
		l.Platforms = nil
		post(run("t3")) // no Multica
		post(wire.RunRequest{Key: limTaskKey, Program: "claude", Env: map[string]string{"MULTICA_TASK_ID": "t4"}})
		post(wire.RunRequest{Key: limTaskKey, Program: "claude", Env: map[string]string{"MULTICA_TASK_ID": "t5"}}) // not an issue
		l.Platforms = NewPlatforms(w)
		post(wire.RunRequest{Key: limIssueKey, Program: "claude"}) // no task ID
		rq := run("t6")
		rq.NoWait = true
		post(rq)
		s.Platforms = nil
		post(run("t7"))
		if len(*calls) != 0 {
			t.Fatalf("cancelled %v", *calls)
		}
	})
	t.Run("a fault of Multica does not change the answer", func(t *testing.T) {
		l, _, w, _, post := setup(t)
		l.Hit(limIssueKey, "claude", "5-hour limit", limitT0.Add(time.Hour))
		w.cancel = func(context.Context, string, string) error { return errors.New("HTTP 500") }
		post(run("t2"))
	})
}

func TestRelaySendsTheLimitFrameBeforeExit(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 16)}
	ex := fakeExecd(t, seen, func(ec *ws.Conn) {
		go readFrames(ec, seen)
		ev := `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"seven_day","utilization":1.0,"resetsAt":1797314400}}` + "\n" +
			`{"type":"result","is_error":true,"result":"You've hit your weekly limit"}` + "\n"
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, ev...))
		_ = ec.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":1}`))
		time.Sleep(200 * time.Millisecond)
	})
	ep := Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772"}
	fr := &fakeRuns{run: Run{ID: "r1", Key: limIssueKey, Program: "claude", SandboxID: "sb-1", Command: "exec claude", Endpoint: ep}, ended: make(chan string, 1)}
	l, _, _ := newLimits(t)
	s := NewServer(fr, testToken)
	s.Limits = l
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	c, _, err := (&ws.Dialer{Subprotocols: []string{wire.Subprotocol}}).Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/runs/r1/stream", map[string][]string{"X-GC-Token": {testToken}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var text []wire.TextFrame
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			break
		}
		var f wire.TextFrame
		if mt == ws.TextMessage && json.Unmarshal(b, &f) == nil && (f.Type == "limit" || f.Type == "exit") {
			text = append(text, f)
		}
	}
	if len(text) != 2 || text[0].Type != "limit" || text[1].Type != "exit" {
		t.Fatalf("frames %+v", text)
	}
	if text[0].Data != time.Unix(1797314400, 0).UTC().Format(time.RFC3339) || text[0].Error == "" {
		t.Fatalf("limit frame %+v", text[0])
	}
	if b, ok := l.Blocked("claude"); !ok || !b.Until.Equal(time.Unix(1797314400, 0)) {
		t.Fatalf("block %+v %v", b, ok)
	}
}

// A task of the page does not run again by itself after the limit, so the page
// must not show it as a task that waits.
func TestPageTaskDoesNotWaitAtALimit(t *testing.T) {
	const cause = "The program is at its usage limit until 2026-12-14 07:00 UTC: weekly limit."

	t.Run("before the start", func(t *testing.T) {
		l, _, _ := newLimits(t)
		s := NewServer(&fakeRuns{run: Run{ID: "r1"}}, testToken)
		s.Limits = l
		srv := httptest.NewServer(s.Handler())
		defer srv.Close()
		l.Hit(limIssueKey, "claude", "weekly limit", limitT0.Add(time.Hour))
		p := &PageRuns{BrokerURL: srv.URL, Token: testToken, WorkRoot: t.TempDir()}
		startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
		if v := ended(t, p, "t1"); v.State != "failed" || v.Error != cause {
			t.Errorf("view %+v", v)
		}
		if v := l.View(); len(v.Blocks) != 1 || len(v.Waits) != 1 || v.Waits[0].Key != limIssueKey {
			t.Errorf("limits %+v", v)
		}
		// The answer does not say that the task waits.
		resp := postRunKeep(t, srv.URL, wire.RunRequest{Key: limTaskKey, NoWait: true})
		defer resp.Body.Close()
		if b, _ := io.ReadAll(resp.Body); resp.StatusCode != 429 || strings.Contains(string(b), "waits") {
			t.Errorf("status %d body %s", resp.StatusCode, b)
		}
	})

	t.Run("in the run", func(t *testing.T) {
		seen := &execdSeen{gotFrame: make(chan string, 16)}
		ex := fakeExecd(t, seen, func(ec *ws.Conn) {
			go readFrames(ec, seen)
			ev := `{"type":"result","is_error":true,"result":"You've hit your weekly limit"}` + "\n"
			_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, ev...))
			_ = ec.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":1}`))
			time.Sleep(200 * time.Millisecond)
		})
		ep := Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772"}
		fr := &fakeRuns{run: Run{ID: "r1", Key: limTaskKey, Program: "claude", SandboxID: "sb-1", Command: "exec claude", Endpoint: ep, NoWait: true}, ended: make(chan string, 1)}
		l, _, _ := newLimits(t)
		l.Usage = &fakeLimitUsage{view: &UsageView{Windows: []UsageWindow{{UsedPercent: 100, Resets: limitT0.Add(time.Hour)}}}}
		s := NewServer(fr, testToken)
		s.Limits = l
		srv := httptest.NewServer(s.Handler())
		defer srv.Close()
		p := &PageRuns{BrokerURL: srv.URL, Token: testToken, WorkRoot: t.TempDir()}
		startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
		if v := ended(t, p, "t1"); v.State != "failed" || !strings.HasPrefix(v.Error, "The program is at its usage limit until 2026-12-14 07:00 UTC: ") {
			t.Errorf("view %+v", v)
		}
		if v := l.View(); len(v.Blocks) != 1 || len(v.Waits) != 0 {
			t.Errorf("limits %+v", v)
		}
	})

	t.Run("the manager", func(t *testing.T) {
		m, _ := newTestManager(t, &fakeSandboxes{})
		rq := req("/work/ws/a/b/workdir")
		for _, want := range []bool{false, true} {
			rq.NoWait = want
			run, err := m.StartRun(context.Background(), rq)
			must(t, err)
			m.EndRun(run.ID)
			if run.NoWait != want {
				t.Errorf("run %+v", run)
			}
		}
	})
}

// With no reset time from the provider, the time of the block is only the time
// when the broker permits runs again. The task must not call it the reset.
func TestLimitWithNoResetTime(t *testing.T) {
	const text = "The program is at its usage limit: used. Groundcrew permits runs again at 2026-12-14 06:15 UTC."
	l, now, _ := newLimits(t)
	if b := l.Hit(limIssueKey, "claude", "used", time.Time{}); !b.Guess || !b.Until.Equal(limitT0.Add(15*time.Minute)) {
		t.Fatalf("block %+v", b)
	}
	s := NewServer(&fakeRuns{run: Run{ID: "r1"}}, testToken)
	s.Limits = l
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	p := &PageRuns{BrokerURL: srv.URL, Token: testToken, WorkRoot: t.TempDir()}
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	if v := ended(t, p, "t1"); v.Error != text {
		t.Errorf("before the start: %q", v.Error)
	}
	resp := postRunKeep(t, srv.URL, wire.RunRequest{Key: limTaskKey, NoWait: true})
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); !strings.Contains(string(b), `"guess":true`) || strings.Contains(string(b), "until 2026") {
		t.Errorf("body %s", b)
	}

	// The provider gives the time later.
	if b := l.Hit(limIssueKey, "claude", "used", limitT0.Add(time.Hour)); b.Guess || !b.Until.Equal(limitT0.Add(time.Hour)) {
		t.Errorf("block %+v", b)
	}
	// The mark belongs to the time that the block has.
	if b := l.Hit(limIssueKey, "claude", "used", time.Time{}); b.Guess || !b.Until.Equal(limitT0.Add(time.Hour)) {
		t.Errorf("block %+v", b)
	}
	*now = limitT0.Add(50 * time.Minute)
	if b := l.Hit(limIssueKey, "claude", "used", time.Time{}); !b.Guess || !b.Until.Equal(limitT0.Add(65*time.Minute)) {
		t.Errorf("block %+v", b)
	}

	// In the run: the frame has the mark.
	ex := fakeExecd(t, &execdSeen{gotFrame: make(chan string, 16)}, func(ec *ws.Conn) {
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, `{"type":"result","is_error":true,"result":"You've hit your weekly limit"}`+"\n"...))
		_ = ec.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":1}`))
		time.Sleep(200 * time.Millisecond)
	})
	ep := Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772"}
	s2 := NewServer(&fakeRuns{run: Run{ID: "r1", Key: limTaskKey, Program: "claude", Endpoint: ep, NoWait: true}, ended: make(chan string, 1)}, testToken)
	s2.Limits, _, _ = newLimits(t)
	srv2 := httptest.NewServer(s2.Handler())
	defer srv2.Close()
	p = &PageRuns{BrokerURL: srv2.URL, Token: testToken, WorkRoot: t.TempDir()}
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	if v := ended(t, p, "t1"); strings.Contains(v.Error, "until") || !strings.HasSuffix(v.Error, ". Groundcrew permits runs again at 2026-12-14 06:15 UTC.") {
		t.Errorf("in the run: %q", v.Error)
	}
}
