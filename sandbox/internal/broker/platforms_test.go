package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/testplan"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

type fakeWake struct {
	key key.Key
	ev  WakeEvent
}

// fakePlatform is a small Platform for core tests.
type fakePlatform struct {
	name  string
	title string
	caps  map[key.Kind][]adapter.Capability
	relay [2]string

	mu       sync.Mutex
	off      bool
	offSince time.Time
	offOK    bool
	states   map[string]adapter.TaskState
	stateErr map[string]error
	replied  func(k key.Key, since time.Time) (bool, error)
	wakeErr  error
	holdDone bool
	wakes    []fakeWake
	wakeCh   chan fakeWake
	labels   map[string]Label
	task     func(k key.Key) (PlatformTask, error)
	steps    func(k key.Key, run string, after int) ([]adapter.Step, int, error)
}

func newFakePlatform(name string, caps map[key.Kind][]adapter.Capability) *fakePlatform {
	title := name
	if len(title) > 0 {
		title = strings.ToUpper(title[:1]) + title[1:]
	}
	return &fakePlatform{
		name:     name,
		title:    title,
		caps:     caps,
		states:   map[string]adapter.TaskState{},
		stateErr: map[string]error{},
		labels:   map[string]Label{},
		wakeCh:   make(chan fakeWake, 16),
	}
}

func allPlatformCaps(kind key.Kind) map[key.Kind][]adapter.Capability {
	return map[key.Kind][]adapter.Capability{
		kind: {adapter.CapTaskState, adapter.CapWake, adapter.CapHumanReply, adapter.CapCancel, adapter.CapTranscript},
	}
}

func (f *fakePlatform) Name() string  { return f.name }
func (f *fakePlatform) Title() string { return f.title }

func (f *fakePlatform) Has(kind key.Kind, c adapter.Capability) bool {
	return slices.Contains(f.caps[kind], c)
}

func (f *fakePlatform) On() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.off
}

func (f *fakePlatform) Relay() (string, string) { return f.relay[0], f.relay[1] }
func (f *fakePlatform) ToolsVolume() string     { return "" }

func (f *fakePlatform) OffSince() (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.off {
		return time.Time{}, false
	}
	return f.offSince, f.offOK
}

func (f *fakePlatform) TaskState(_ context.Context, k key.Key) (adapter.TaskState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.stateErr[k.TaskID]; err != nil {
		return "", err
	}
	if st, ok := f.states[k.TaskID]; ok {
		return st, nil
	}
	return "", errors.New("unknown task")
}

func (f *fakePlatform) PersonReplied(_ context.Context, k key.Key, since time.Time) (bool, error) {
	f.mu.Lock()
	fn := f.replied
	f.mu.Unlock()
	if fn == nil {
		return false, nil
	}
	return fn(k, since)
}

func (f *fakePlatform) Wake(_ context.Context, k key.Key, e WakeEvent) error {
	f.mu.Lock()
	err := f.wakeErr
	hold := f.holdDone
	if err == nil {
		w := fakeWake{key: k, ev: e}
		f.wakes = append(f.wakes, w)
		f.mu.Unlock()
		if !hold && e.Done != nil {
			e.Done()
		}
		f.wakeCh <- w
		return nil
	}
	f.mu.Unlock()
	return err
}

func (f *fakePlatform) waitWake(t *testing.T) fakeWake {
	t.Helper()
	select {
	case w := <-f.wakeCh:
		return w
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Wake")
		return fakeWake{}
	}
}

func (f *fakePlatform) CancelRun(context.Context, key.Key, string) error { return nil }

func (f *fakePlatform) Label(k key.Key) Label {
	f.mu.Lock()
	defer f.mu.Unlock()
	if l, ok := f.labels[k.TaskID]; ok {
		return l
	}
	return Label{Platform: f.name, Kind: string(k.Kind)}
}

func (f *fakePlatform) Task(_ context.Context, k key.Key) (PlatformTask, error) {
	f.mu.Lock()
	fn := f.task
	f.mu.Unlock()
	if fn == nil {
		return PlatformTask{Label: f.Label(k), Runs: []adapter.TaskRun{}}, nil
	}
	return fn(k)
}

func (f *fakePlatform) Steps(_ context.Context, k key.Key, run string, after int) ([]adapter.Step, int, error) {
	f.mu.Lock()
	fn := f.steps
	f.mu.Unlock()
	if fn == nil {
		return []adapter.Step{}, after, nil
	}
	return fn(k, run, after)
}

func acmeKey(task string) key.Key {
	return key.Key{Platform: "acme", Scope: "team1", Agent: "bot1", Kind: key.KindTask, TaskID: task}
}

func TestPlatformsLookupAndCan(t *testing.T) {
	ctx := context.Background()
	acme := newFakePlatform("acme", map[key.Kind][]adapter.Capability{
		key.KindTask: {adapter.CapTaskState, adapter.CapWake, adapter.CapTranscript},
	})
	off := newFakePlatform("beta", allPlatformCaps(key.KindTask))
	off.off = true
	off.offOK = true
	ps := NewPlatforms(acme, off)
	ps.Adapters = &Adapters{Dir: t.TempDir()}

	// Nil Platforms always gives noPlatform.
	t.Run("nil Platforms", func(t *testing.T) {
		var nilP *Platforms
		for _, k := range []key.Key{acmeKey("t1"), key.Local("claude", "t1"), key.ProbeKey("agy"), testKey} {
			pl := nilP.Of(k)
			if pl == nil || pl.On() || pl.Has(k.Kind, adapter.CapTaskState) || nilP.Can(k, adapter.CapWake) {
				t.Errorf("%+v: on=%t has=%t can=%t", k, pl.On(), pl.Has(k.Kind, adapter.CapTaskState), nilP.Can(k, adapter.CapWake))
			}
		}
	})

	// local and groundcrew always give noPlatform.
	t.Run("local and groundcrew", func(t *testing.T) {
		for _, k := range []key.Key{key.Local("claude", "t1"), key.ProbeKey("agy"), key.BuildVM(), key.MacCheck("mini")} {
			pl := ps.Of(k)
			if pl.On() || pl.Has(k.Kind, adapter.CapTaskState) || ps.Can(k, adapter.CapWake) {
				t.Errorf("%+v: on=%t has=%t", k, pl.On(), pl.Has(k.Kind, adapter.CapTaskState))
			}
			if _, ok := pl.OffSince(); ok {
				t.Errorf("%+v: OffSince ok=true", k)
			}
		}
	})

	// A platform that this broker does not know is away: Has and On are true,
	// OffSince is false, and each question gives errPlatformAway. Its wake-ups wait.
	t.Run("away platform", func(t *testing.T) {
		k := key.Key{Platform: "ghost", Scope: "s1", Agent: "a1", Kind: key.KindTask, TaskID: "t1"}
		pl := ps.Of(k)
		if !pl.On() || !pl.Has(k.Kind, adapter.CapTaskState) || !pl.Has(k.Kind, adapter.CapWake) {
			t.Fatalf("away: on=%t hasState=%t hasWake=%t", pl.On(), pl.Has(k.Kind, adapter.CapTaskState), pl.Has(k.Kind, adapter.CapWake))
		}
		if _, ok := pl.OffSince(); ok {
			t.Fatal("away: OffSince ok=true")
		}
		if _, err := pl.TaskState(ctx, k); !errors.Is(err, errPlatformAway) {
			t.Errorf("TaskState: %v", err)
		}
		if _, err := pl.PersonReplied(ctx, k, time.Now()); !errors.Is(err, errPlatformAway) {
			t.Errorf("PersonReplied: %v", err)
		}
		if err := pl.Wake(ctx, k, WakeEvent{ID: "e1", Type: adapter.JobsCompleted, Done: func() { t.Error("the wake-up is done") }}); err != nil {
			t.Errorf("Wake: %v", err)
		}
		if err := pl.CancelRun(ctx, k, "r1"); !errors.Is(err, errPlatformAway) {
			t.Errorf("CancelRun: %v", err)
		}
		if _, err := pl.Task(ctx, k); !errors.Is(err, errPlatformAway) {
			t.Errorf("Task: %v", err)
		}
		if _, _, err := pl.Steps(ctx, k, "r1", 0); !errors.Is(err, errPlatformAway) {
			t.Errorf("Steps: %v", err)
		}
	})

	// Can checks On && Has.
	t.Run("Can table", func(t *testing.T) {
		cases := []struct {
			name string
			k    key.Key
			c    adapter.Capability
			want bool
		}{
			{"registered has cap", acmeKey("t1"), adapter.CapWake, true},
			{"registered lacks cap", acmeKey("t1"), adapter.CapCancel, false},
			{"registered wrong kind", key.Key{Platform: "acme", Scope: "s", Agent: "a", Kind: key.KindJob, TaskID: "t1"}, adapter.CapWake, false},
			{"registered off", key.Key{Platform: "beta", Scope: "s", Agent: "a", Kind: key.KindTask, TaskID: "t1"}, adapter.CapWake, false},
			{"local", key.Local("claude", "t1"), adapter.CapWake, false},
			{"away", key.Key{Platform: "ghost", Scope: "s", Agent: "a", Kind: key.KindTask, TaskID: "t1"}, adapter.CapWake, true},
		}
		for _, tc := range cases {
			if got := ps.Can(tc.k, tc.c); got != tc.want {
				t.Errorf("%s: Can=%t, want %t", tc.name, got, tc.want)
			}
		}
	})

	// Labels: local and groundcrew are built by Platforms; registered platforms
	// get Platform, Kind, and WorkspaceID/IssueID when they have CapTranscript.
	t.Run("Labels", func(t *testing.T) {
		acme.labels["t1"] = Label{Issue: "ACME-1", Title: "Fix it"}
		got := ps.Label(acmeKey("t1"))
		want := Label{Platform: "acme", Issue: "ACME-1", Title: "Fix it", Kind: "task", WorkspaceID: "team1", IssueID: "t1"}
		if got != want {
			t.Errorf("acme label:\n got %+v\nwant %+v", got, want)
		}
		// Kind with no CapTranscript does not get WorkspaceID/IssueID.
		noTr := ps.Label(key.Key{Platform: "acme", Scope: "team1", Agent: "bot1", Kind: key.KindJob, TaskID: "j1"})
		if noTr.Platform != "acme" || noTr.WorkspaceID != "" || noTr.IssueID != "" {
			t.Errorf("non-transcript label: %+v", noTr)
		}
		if got := ps.Label(key.Local("claude", "t9")); got != (Label{Platform: key.PlatformLocal, Kind: "task", Task: "t9"}) {
			t.Errorf("local label: %+v", got)
		}
		if got := ps.Label(key.ProbeKey("agy")); got != (Label{Platform: key.PlatformCore, Kind: "probe", Agent: "agy"}) {
			t.Errorf("probe label: %+v", got)
		}
		if got := ps.Label(key.MacCheck("mini")); got != (Label{Platform: key.PlatformCore, Kind: "mac_check", Agent: "mini"}) {
			t.Errorf("mac_check label: %+v", got)
		}
	})
}

func TestGCWithOtherPlatformAndAwayPlatform(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	kClosed := acmeKey("closed")
	kOpen := acmeKey("open")
	kErr := acmeKey("err")
	kAway := key.Key{Platform: "ghost", Scope: "s1", Agent: "a1", Kind: key.KindTask, TaskID: "t1"}

	useWorkRoot(t, m,
		"ws/p-acme/"+kClosed.ID(),
		"ws/p-acme/"+kOpen.ID(),
		"ws/p-acme/"+kErr.ID(),
		"ws/p-ghost/"+kAway.ID(),
	)
	runClosed := startAndEnd(t, m, kClosed, filepath.Join(m.cfg.WorkRoot, "ws", "p-acme", kClosed.ID(), "w"))
	runOpen := startAndEnd(t, m, kOpen, filepath.Join(m.cfg.WorkRoot, "ws", "p-acme", kOpen.ID(), "w"))
	runErr := startAndEnd(t, m, kErr, filepath.Join(m.cfg.WorkRoot, "ws", "p-acme", kErr.ID(), "w"))
	runAway := startAndEnd(t, m, kAway, filepath.Join(m.cfg.WorkRoot, "ws", "p-ghost", kAway.ID(), "w"))

	acme := newFakePlatform("acme", allPlatformCaps(key.KindTask))
	acme.states["closed"] = adapter.TaskClosed
	acme.states["open"] = adapter.TaskOpen
	acme.stateErr["err"] = errors.New("boom")

	ps := NewPlatforms(acme)
	ps.Adapters = &Adapters{Dir: t.TempDir()}
	g := NewGC(m, ps, 30*time.Minute)
	// Well past idleDelete: only closed is deleted; open, err and away are paused, never deleted.
	must(t, g.Tick(context.Background(), time.Now().Add(48*time.Hour)))
	if !slices.Equal(fs.deletes, []string{runClosed.SandboxID}) {
		t.Fatalf("deletes = %v, want [%s]", fs.deletes, runClosed.SandboxID)
	}
	for _, id := range []string{runOpen.SandboxID, runErr.SandboxID, runAway.SandboxID} {
		if !slices.Contains(fs.pauses, id) {
			t.Errorf("sandbox %s was not paused: pauses=%v", id, fs.pauses)
		}
	}
}

func TestTartGCWithOtherPlatform(t *testing.T) {
	tm, g, _ := newTart(t)
	ctx := context.Background()
	kClosed, kOpen, kErr := acmeKey("closed"), acmeKey("open"), acmeKey("err")
	for _, k := range []key.Key{kClosed, kOpen, kErr} {
		must(t, tm.withVM(ctx, k, 0, func(VMConn) error { return nil }))
	}
	acme := newFakePlatform("acme", allPlatformCaps(key.KindTask))
	acme.states["closed"] = adapter.TaskClosed
	acme.states["open"] = adapter.TaskOpen
	acme.stateErr["err"] = errors.New("down")

	gc := &TartGC{T: tm, Platforms: NewPlatforms(acme), IdleStop: time.Hour}
	if err := gc.Tick(ctx, time.Now()); err == nil {
		t.Fatal("want error from kErr")
	}
	if _, ok := g.vms[vmName(kClosed.ID())]; ok {
		t.Fatal("closed acme VM was not deleted")
	}
	if _, ok := g.vms[vmName(kOpen.ID())]; !ok {
		t.Fatal("open acme VM was deleted")
	}
	if _, ok := g.vms[vmName(kErr.ID())]; !ok {
		t.Fatal("error acme VM was deleted")
	}
}

func TestJobWakeupDoneAndRestartSameIDWithOtherPlatform(t *testing.T) {
	state, wd := t.TempDir(), t.TempDir()
	k := acmeKey("t-wake")
	acme := newFakePlatform("acme", allPlatformCaps(key.KindTask))
	acme.holdDone = true

	p, _, _ := newTwoHostPool(t)
	s := &JobService{
		Pool:        p,
		Exec:        func(context.Context, *TartManager, *jobRun, *os.File) (int, error) { return 0, nil },
		Tick:        5 * time.Millisecond,
		StateDir:    state,
		Platforms:   NewPlatforms(acme),
		WakeBackoff: 5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.Restore(ctx)
	go func() { s.Run(ctx); close(done) }()

	tok := s.Grant(JobGrant{Key: k, Workdir: wd, GHToken: "g", UID: os.Getuid(), GID: os.Getgid()})
	j, err := s.Submit(tok, specCmd("echo ok"), nil)
	must(t, err)
	if !j.Wake {
		t.Fatal("acme task job must report Wake=true")
	}
	w1 := acme.waitWake(t)
	if w1.key != k || w1.ev.Type != adapter.JobsCompleted || w1.ev.ID == "" {
		t.Fatalf("first wake: %+v", w1)
	}
	cancel()
	<-done
	s.Stop(time.Second)

	// Done has not run: state.json still keeps the wake-up.
	b, err := os.ReadFile(filepath.Join(state, "state.json"))
	must(t, err)
	var st savedState
	must(t, json.Unmarshal(b, &st))
	if len(st.Wakes) != 1 || len(st.Wakes[0].Jobs) != 1 || st.Wakes[0].Jobs[0].ID != j.ID {
		t.Fatalf("state.json before Done: %+v", st.Wakes)
	}

	// A new broker on this state sends the wake-up again with the exact same ID,
	// even with no job ending after the start.
	acme2 := newFakePlatform("acme", allPlatformCaps(key.KindTask))
	acme2.holdDone = true
	p2, _, _ := newTwoHostPool(t)
	s2 := &JobService{Pool: p2, StateDir: state, Platforms: NewPlatforms(acme2), WakeBackoff: 5 * time.Millisecond}
	s2.Restore(context.Background())
	t.Cleanup(s2.Drain)

	w2 := acme2.waitWake(t)
	if w2.ev.ID != w1.ev.ID || w2.ev.Type != adapter.JobsCompleted || w2.key != k {
		t.Fatalf("after restart: got (%s, %s, %+v), want ID %s", w2.ev.ID, w2.ev.Type, w2.key, w1.ev.ID)
	}

	// Calling Done removes the wake-up from state.json.
	w2.ev.Done()
	b2, err := os.ReadFile(filepath.Join(state, "state.json"))
	must(t, err)
	var st2 savedState
	must(t, json.Unmarshal(b2, &st2))
	if len(st2.Wakes) != 0 {
		t.Fatalf("state.json after Done still has wakes: %+v", st2.Wakes)
	}
}

// Two wake-ups of one task have no ack when the broker stops. The next one sends the
// same two, not one with the jobs of both. A fault of the disk loses no wake-up.
func TestWakeUpsOfJobsStayApartAndAreTriedAgain(t *testing.T) {
	state, wd := t.TempDir(), t.TempDir()
	acme := newFakePlatform("acme", allPlatformCaps(key.KindTask))
	acme.holdDone = true
	broker := func() *JobService {
		p, _, _ := newTwoHostPool(t)
		s := &JobService{Pool: p, StateDir: state, Platforms: NewPlatforms(acme), WakeBackoff: time.Millisecond}
		s.Restore(t.Context())
		return s
	}
	s := broker()
	end := func(id string) {
		mkJobDir(t, wd, id)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.pending[acmeBot.ID()] = []pendingJob{{job: Job{ID: id, State: JobPassed, Dir: filepath.Join(wd, ".macos-jobs", id)}, dir: filepath.Join(wd, ".macos-jobs", id)}}
		s.wakeKeys[acmeBot.ID()] = acmeBot
		s.wakeIfDone(acmeBot)
		s.save()
	}
	ids := map[string]int{}
	end("0123456789abcdef")
	ids[acme.waitWake(t).ev.ID]++
	acme.mu.Lock()
	acme.wakeErr = errors.New("the disk is full")
	acme.mu.Unlock()
	end("1123456789abcdef")
	time.Sleep(20 * time.Millisecond) // more than the first tries
	acme.mu.Lock()
	acme.wakeErr = nil
	acme.mu.Unlock()
	ids[acme.waitWake(t).ev.ID]++
	s.Drain()

	s = broker()
	for range 2 {
		ids[acme.waitWake(t).ev.ID]++
	}
	s.Drain()
	if len(ids) != 2 {
		t.Fatalf("the wake-ups of the next broker have different IDs: %v", ids)
	}
	for id, n := range ids {
		if n != 2 {
			t.Errorf("the wake-up %s came %d times", id, n)
		}
	}
	for _, w := range acme.wakes[2:] {
		w.ev.Done()
	}
	var st savedState
	b, err := os.ReadFile(filepath.Join(state, "state.json"))
	must(t, err)
	must(t, json.Unmarshal(b, &st))
	if len(st.Wakes) != 0 {
		t.Errorf("after the ack: %+v", st.Wakes)
	}
}

func TestLimitsAndCancelWithOtherPlatform(t *testing.T) {
	f := newGate(t)
	now := limitT0
	l := &LimitService{File: filepath.Join(t.TempDir(), "limits.json"), Platforms: f.ps, Now: func() time.Time { return now }}
	f.server.Limits = l
	var cancels []adapter.CancelParams
	events := make(chan adapter.Event, 1)
	f.connect(&adapter.Client{
		Event: func(_ context.Context, e adapter.Event) error { events <- e; return nil },
		Calls: map[string]func(context.Context, json.RawMessage) (any, error){
			adapter.RunCancelMethod: adapter.Method(func(_ context.Context, p adapter.CancelParams) (struct{}, error) {
				cancels = append(cancels, p)
				return struct{}{}, nil
			}),
		}})
	l.Hit(acmeBot, "claude", "5-hour limit", now.Add(time.Hour))

	// The refused run of a task that waits is cancelled before the answer.
	b, _ := json.Marshal(wire.RunRequest{Key: acmeBot, Program: "claude", ExternalRunID: "ext-9"})
	if code, answer := f.do("POST", "/v1/runs", acmeToken, string(b)); code != http.StatusTooManyRequests {
		t.Fatalf("HTTP %d %s", code, answer)
	}
	if len(cancels) != 1 || cancels[0].ExternalRunID != "ext-9" || cancels[0].Key.Core() != acmeBot {
		t.Fatalf("cancels: %+v", cancels)
	}

	// After the reset, the task gets limit.reset.
	now = now.Add(2 * time.Hour)
	l.Tick(context.Background())
	e := <-events
	if e.Key.Core() != acmeBot || e.Type != adapter.LimitReset || !strings.HasPrefix(e.Text, adapter.LimitWakeIntro) {
		t.Fatalf("limit wake: %+v", e)
	}
}

func TestArtifactsWithOtherPlatform(t *testing.T) {
	s, _, c := startArtifacts(t)
	acme := newFakePlatform("acme", allPlatformCaps(key.KindTask))
	s.Platforms = NewPlatforms(acme)
	s.Agents = []string{"acme/bot1"}
	k := acmeKey("t-art")

	if got := deliver(t, c, wakeOf(k, "owner", "comment")); got != "resumed" {
		t.Fatalf("deliver = %q", got)
	}
	w := acme.waitWake(t)
	if w.key != k || w.ev.Type != adapter.ArtifactCommented || w.ev.ID == "" || !strings.HasPrefix(w.ev.Text, artifactIntro) {
		t.Fatalf("artifact wake: %+v", w)
	}
}

func TestJobTriesWithOtherPlatform(t *testing.T) {
	acme := newFakePlatform("acme", allPlatformCaps(key.KindTask))
	var repliedAt time.Time
	var asks int
	acme.replied = func(k key.Key, since time.Time) (bool, error) {
		asks++
		return k == acmeKey("t-try") && repliedAt.After(since), nil
	}
	p, _, _ := newTwoHostPool(t)
	s := &JobService{
		Pool:      p,
		Runner:    NewTestRunner([]byte("x")),
		Platforms: NewPlatforms(acme),
		Tick:      5 * time.Millisecond,
		Exec: func(_ context.Context, _ *TartManager, jr *jobRun, _ *os.File) (int, error) {
			dir := filepath.Join(jr.dir, "artifacts", "test")
			must(t, os.MkdirAll(dir, 0o755))
			b, _ := json.Marshal(testplan.Results{Items: []testplan.ItemResult{item("a.yaml", testplan.Failed)}})
			must(t, os.WriteFile(filepath.Join(dir, "results.json"), b, 0o644))
			return 1, nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; s.Stop(time.Second) })

	tok := s.Grant(JobGrant{Key: acmeKey("t-try"), Workdir: t.TempDir(), GHToken: "g", UID: os.Getuid(), GID: os.Getgid()})
	for range MaxTestTries {
		sp := planSpec()
		only("a.yaml")(sp.Test)
		j, err := s.Submit(tok, sp, nil)
		must(t, err)
		_, err = s.Wait(context.Background(), tok, j.ID, 5*time.Second)
		must(t, err)
	}

	// Fourth try asks PersonReplied and is refused before a reply.
	sp := planSpec()
	only("a.yaml")(sp.Test)
	if _, err := s.Submit(tok, sp, nil); err == nil || !strings.Contains(err.Error(), "failed 3 times in a row") || asks != 1 {
		t.Fatalf("before reply: err=%v asks=%d", err, asks)
	}
	// After a reply, a new try is permitted.
	repliedAt = time.Now().Add(time.Minute)
	if _, err := s.Submit(tok, sp, nil); err != nil || asks != 2 {
		t.Fatalf("after reply: err=%v asks=%d", err, asks)
	}
}

func TestTaskPageWithOtherPlatform(t *testing.T) {
	f := newPageFix(t)
	acme := newFakePlatform("acme", allPlatformCaps(key.KindTask))
	noTranscript := newFakePlatform("quiet", map[key.Kind][]adapter.Capability{key.KindTask: {adapter.CapWake}})
	f.a.Platforms = NewPlatforms(acme, noTranscript)

	runAt := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	acme.task = func(k key.Key) (PlatformTask, error) {
		return PlatformTask{
			Label: Label{Platform: "acme", Issue: "ACME-9", Title: "Ship it", Kind: "task", WorkspaceID: k.Scope, IssueID: k.TaskID},
			Runs:  []adapter.TaskRun{{ID: "run-1", Agent: "Bot", Status: "completed", From: "comment", Text: "Go", Queued: runAt}},
		}, nil
	}
	acme.steps = func(k key.Key, run string, after int) ([]adapter.Step, int, error) {
		if run != "run-1" {
			return nil, after, errors.New("dial tcp 10.0.0.9:8080: refused")
		}
		return []adapter.Step{{N: 2, At: runAt, Kind: "say", Text: "Done."}}, 2, nil
	}

	got := getJSON[IssueTask](t, f, "/api/platforms/acme/tasks/team1/task-9", 200)
	if got.Label.Platform != "acme" || got.Label.Issue != "ACME-9" || len(got.Runs) != 1 || got.Runs[0].ID != "run-1" {
		t.Fatalf("task: %+v", got)
	}
	steps := getJSON[struct {
		Last  int
		Steps []adapter.Step
	}](t, f, "/api/platforms/acme/tasks/team1/task-9/runs/run-1?after=1", 200)
	if steps.Last != 2 || len(steps.Steps) != 1 || steps.Steps[0].Text != "Done." {
		t.Fatalf("steps: %+v", steps)
	}
	// Faults never leak an address.
	if r, b := f.do("GET", "/api/platforms/acme/tasks/team1/task-9/runs/missing", pageKey, "", false); r.StatusCode != 502 || strings.Contains(b, "10.0.0.9") {
		t.Fatalf("fault: %d %s", r.StatusCode, b)
	}
	// Unknown platform, platform with no transcript, or bad IDs give 404.
	for _, p := range []string{
		"/api/platforms/unknown/tasks/team1/task-9",
		"/api/platforms/quiet/tasks/team1/task-9",
		"/api/platforms/acme/tasks/bad.id/task-9",
		"/api/platforms/acme/tasks/team1/task-9/runs/bad.run",
	} {
		if r, _ := f.do("GET", p, pageKey, "", false); r.StatusCode != 404 {
			t.Errorf("%s: status %d, want 404", p, r.StatusCode)
		}
	}
}
