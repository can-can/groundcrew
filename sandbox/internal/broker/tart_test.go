package broker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// fakeGate is a Tart host with a limit of one running issue VM.
type fakeGate struct {
	mu      sync.Mutex
	vms     map[string]bool // name -> running
	log     []string
	conn    *fakeVMConn
	listErr error // when set, List fails with it
}

func newFakeGate() *fakeGate {
	return &fakeGate{vms: map[string]bool{}, conn: &fakeVMConn{}}
}

func (g *fakeGate) note(s string) { g.log = append(g.log, s) }

func (g *fakeGate) List(context.Context) ([]VMInfo, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.listErr != nil {
		return nil, g.listErr
	}
	var out []VMInfo
	for n, r := range g.vms {
		out = append(out, VMInfo{Name: n, Running: r})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (g *fakeGate) Create(_ context.Context, name string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.vms[name] = false
	g.note("create " + name)
	return nil
}

func (g *fakeGate) Start(_ context.Context, name string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for n, r := range g.vms {
		if r && n != name {
			return errors.New("limit of running VMs")
		}
	}
	if !g.vms[name] {
		g.note("start " + name)
	}
	g.vms[name] = true
	return nil
}

func (g *fakeGate) Stop(_ context.Context, name string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.vms[name] = false
	g.note("stop " + name)
	return nil
}

func (g *fakeGate) Delete(_ context.Context, name string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.vms, name)
	g.note("delete " + name)
	return nil
}

func (g *fakeGate) Dial(context.Context, string) (VMConn, error) { return g.conn, nil }

type fakeVMConn struct {
	mu     sync.Mutex
	cmds   []string
	stdins [][]byte
	// hook, when set, runs after stdin is read and before the command is
	// recorded. It can block to hold a command open.
	hook func(cmd string, stdin []byte)
}

func (c *fakeVMConn) Run(_ context.Context, cmd string, stdin io.Reader) ([]byte, error) {
	var in []byte
	if stdin != nil {
		in, _ = io.ReadAll(stdin)
	}
	if c.hook != nil {
		c.hook(cmd, in)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cmds = append(c.cmds, cmd)
	c.stdins = append(c.stdins, in)
	return nil, nil
}

func (c *fakeVMConn) Start(cmd string) (VMProc, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cmds = append(c.cmds, "START "+cmd)
	return nil, errors.New("this fake has no process")
}

func (c *fakeVMConn) Close() error { return nil }

func (c *fakeVMConn) ran(sub string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, x := range c.cmds {
		if strings.Contains(x, sub) {
			return true
		}
	}
	return false
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func issueKey(issue string) key.Key {
	return key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: issue}
}

func newTart(t *testing.T) (*TartManager, *fakeGate, TartConfig) {
	t.Helper()
	g := newFakeGate()
	cfg := TartConfig{StateDir: filepath.Join(t.TempDir(), "tart")}
	return NewTartManager(g, cfg), g, cfg
}

func TestTartWithVMCreatesAndStartsTheVM(t *testing.T) {
	tm, g, cfg := newTart(t)
	k := issueKey("i1")
	name := vmName(k.ID())
	called := false
	must(t, tm.withVM(context.Background(), k, 0, func(c VMConn) error {
		called = true
		if !tm.hasRun() {
			t.Error("the VM place is not in use during the job")
		}
		return nil
	}))
	if !called || !g.vms[name] || tm.hasRun() {
		t.Fatalf("called=%v vms=%v hasRun=%v", called, g.vms, tm.hasRun())
	}
	if strings.Join(g.log, ",") != "create "+name+",start "+name {
		t.Fatalf("gate calls: %v", g.log)
	}
	if !g.conn.ran("true") {
		t.Fatal("the VM was not checked before the job")
	}
	if !tm.hasKey(k.ID()) {
		t.Fatalf("no key file in %s", cfg.StateDir)
	}
}

func TestTartPlaceOneVMAtATime(t *testing.T) {
	tm, g, _ := newTart(t)
	ctx := context.Background()
	a, b := issueKey("i1"), issueKey("i2")
	nA, nB := vmName(a.ID()), vmName(b.ID())
	must(t, tm.withVM(ctx, a, 0, func(VMConn) error {
		// Another key must wait, then fail: the VM of i1 has a job.
		err := tm.withVM(ctx, b, 200*time.Millisecond, func(VMConn) error { return nil })
		if err == nil || !strings.Contains(err.Error(), "in use") {
			t.Errorf("want a place error, got %v", err)
		}
		return nil
	}))
	// Now i1 is idle: its VM is stopped and i2 starts.
	must(t, tm.withVM(ctx, b, 0, func(VMConn) error { return nil }))
	if g.vms[nA] || !g.vms[nB] {
		t.Fatalf("want only %s running: %v", nB, g.vms)
	}
	// Back to i1: no second create.
	must(t, tm.withVM(ctx, a, 0, func(VMConn) error { return nil }))
	creates := 0
	for _, l := range g.log {
		if l == "create "+nA {
			creates++
		}
	}
	if creates != 1 {
		t.Fatalf("VM %s created %d times: %v", nA, creates, g.log)
	}
}

type fakeIssues map[string]string

func (fakeIssues) Name() string  { return key.PlatformMultica }
func (fakeIssues) Title() string { return "Multica" }
func (fakeIssues) Has(kind key.Kind, c adapter.Capability) bool {
	return kind == key.KindIssue && c == adapter.CapTaskState
}
func (fakeIssues) On() bool                    { return true }
func (fakeIssues) Relay() (string, string)     { return "", "" }
func (fakeIssues) ToolsVolume() string         { return "" }
func (fakeIssues) OffSince() (time.Time, bool) { return time.Time{}, false }
func (f fakeIssues) TaskState(_ context.Context, k key.Key) (adapter.TaskState, error) {
	if s, ok := f[k.TaskID]; ok {
		if s == "done" || s == "cancelled" {
			return adapter.TaskClosed, nil
		}
		return adapter.TaskOpen, nil
	}
	return "", errors.New("no issue")
}
func (fakeIssues) PersonReplied(context.Context, key.Key, time.Time) (bool, error) {
	return false, errNoPlatform
}
func (fakeIssues) Wake(context.Context, key.Key, WakeEvent) error   { return errNoPlatform }
func (fakeIssues) CancelRun(context.Context, key.Key, string) error { return errNoPlatform }
func (fakeIssues) Label(k key.Key) Label                            { return Label{Kind: string(k.Kind)} }
func (fakeIssues) Task(context.Context, key.Key) (PlatformTask, error) {
	return PlatformTask{}, errNoPlatform
}
func (fakeIssues) Steps(_ context.Context, _ key.Key, _ string, after int) ([]adapter.Step, int, error) {
	return nil, after, errNoPlatform
}

func TestTartGCStopsIdleAndDeletesDone(t *testing.T) {
	tm, g, cfg := newTart(t)
	ctx := context.Background()
	a, b := issueKey("i1"), issueKey("i2")
	for _, k := range []key.Key{a, b} {
		must(t, tm.withVM(ctx, k, 0, func(VMConn) error { return nil }))
	}
	nA, nB := vmName(a.ID()), vmName(b.ID())
	gc := &TartGC{T: tm, Platforms: NewPlatforms(fakeIssues{"i1": "done", "i2": "in_progress"}), IdleStop: time.Hour}
	must(t, gc.Tick(ctx, time.Now()))
	if _, ok := g.vms[nA]; ok {
		t.Fatalf("VM of the done issue was not deleted: %v", g.vms)
	}
	if !g.vms[nB] {
		t.Fatalf("VM of the open issue must still run: %v", g.vms)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, a.ID()+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("key file of the deleted VM is still there: %v", err)
	}
	// After the idle time the VM of the open issue is stopped, not deleted,
	// and the stop is in the log.
	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	err := gc.Tick(ctx, time.Now().Add(2*time.Hour))
	log.SetOutput(os.Stderr)
	must(t, err)
	if r, ok := g.vms[nB]; !ok || r {
		t.Fatalf("want %s stopped and kept: %v", nB, g.vms)
	}
	if !strings.Contains(logBuf.String(), "tart gc: stopped idle VM "+nB) {
		t.Fatalf("idle stop not logged: %q", logBuf.String())
	}
	// A job in the VM blocks the delete even when the issue is done.
	gc.Platforms = NewPlatforms(fakeIssues{"i2": "done"})
	must(t, tm.withVM(ctx, b, 0, func(VMConn) error {
		must(t, gc.Tick(ctx, time.Now().Add(3*time.Hour)))
		if !g.vms[nB] {
			t.Errorf("VM with a job was stopped or deleted: %v", g.vms)
		}
		return nil
	}))
}

func TestTartGCBuildVMRetention(t *testing.T) {
	tm, g, _ := newTart(t)
	ctx := context.Background()
	bk := key.Key{Platform: key.PlatformCore, Scope: "ws", Agent: "ag", Kind: key.KindBuild, TaskID: "macos"}
	must(t, tm.withVM(ctx, bk, 0, func(VMConn) error { return nil }))
	name := vmName(bk.ID())
	gc := &TartGC{T: tm, Platforms: NewPlatforms(fakeIssues{}), IdleStop: 30 * time.Minute}

	// Idle 1h: VM is stopped to free RAM, but disk is kept for hot builds.
	must(t, gc.Tick(ctx, time.Now().Add(time.Hour)))
	if running, ok := g.vms[name]; !ok || running {
		t.Fatalf("want build VM stopped and kept at 1h: %v", g.vms)
	}
	// Idle 25h (past non-build idleDelete=24h): still kept (buildIdleDelete=72h).
	must(t, gc.Tick(ctx, time.Now().Add(25*time.Hour)))
	if _, ok := g.vms[name]; !ok {
		t.Fatalf("build VM deleted too early at 25h: %v", g.vms)
	}
	// Idle 73h (past buildIdleDelete=72h): deleted cleanly.
	must(t, gc.Tick(ctx, time.Now().Add(73*time.Hour)))
	if _, ok := g.vms[name]; ok {
		t.Fatalf("build VM was not deleted at 73h: %v", g.vms)
	}
}

func TestAgentSet(t *testing.T) {
	use := AgentSet([]string{"Mia", " ", "ios dev"})
	for name, want := range map[string]bool{"Mia": true, "mia": true, "iOS Dev": true, "Bob": false, "": false} {
		if got := use(wire.RunRequest{Key: key.Key{Platform: key.PlatformMultica}, AgentName: name}); got != want {
			t.Errorf("agent %q: %v, want %v", name, got, want)
		}
	}
}

// A host agent that connects again makes the broker read the VMs again. The
// VM in use must stay on.
func TestRebuildKeepsTheVMInUse(t *testing.T) {
	g := newFakeGate()
	tm := NewTartManager(g, TartConfig{StateDir: t.TempDir()})
	used, other := "gc-00000000000000aa", "gc-00000000000000bb"
	g.vms[used], g.vms[other] = true, true
	if _, err := tm.acquireWait(context.Background(), used, 0); err != nil {
		t.Fatal(err)
	}
	if err := tm.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !g.vms[used] {
		t.Fatal("Rebuild stopped the VM in use")
	}
	if g.vms[other] {
		t.Fatal("Rebuild left a second VM on")
	}
	tm.release()
	// Idle: the warm VM stays on too.
	if err := tm.Rebuild(context.Background()); err != nil || !g.vms[used] {
		t.Fatalf("idle Rebuild: on=%v err=%v", g.vms[used], err)
	}
}

// A Mac that is not connected is not a clean-up failure: the page shows it.
func TestTartGCSkipsAMacThatIsNotConnected(t *testing.T) {
	g := newFakeGate()
	g.listErr = &hostlink.ErrNotConnected{Host: "mini"}
	gc := &TartGC{T: NewTartManager(g, TartConfig{StateDir: t.TempDir()}), IdleStop: time.Minute}
	if err := gc.Tick(context.Background(), time.Now()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	g.listErr = errors.New("tart failed")
	if err := gc.Tick(context.Background(), time.Now()); err == nil {
		t.Fatal("another list error must be reported")
	}
}
