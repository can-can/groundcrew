package broker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

type fakeStatus struct {
	noPlatform
	status string
	err    error
	calls  int
}

func (*fakeStatus) Name() string { return key.PlatformMultica }
func (*fakeStatus) Has(kind key.Kind, c adapter.Capability) bool {
	return kind == key.KindIssue && c == adapter.CapTaskState
}
func (*fakeStatus) On() bool { return true }

func (f *fakeStatus) TaskState(ctx context.Context, k key.Key) (adapter.TaskState, error) {
	f.calls++
	if f.err != nil {
		return "", f.err
	}
	switch f.status {
	case "done", "cancelled":
		return adapter.TaskClosed, nil
	case "backlog", "todo", "in_progress", "in_review", "blocked":
		return adapter.TaskOpen, nil
	default:
		return adapter.TaskState(f.status), nil
	}
}

func newGC(m *Manager, pl Platform) *GC {
	if pl == nil {
		return NewGC(m, nil, 30*time.Minute)
	}
	return NewGC(m, NewPlatforms(pl), 30*time.Minute)
}

// startAndEnd makes one idle sandbox for k with mounts under WorkRoot.
func startAndEnd(t *testing.T, m *Manager, k key.Key, paths ...string) Run {
	t.Helper()
	r := req(paths...)
	r.Key = k
	run, err := m.StartRun(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	m.EndRun(run.ID)
	return run
}

// useWorkRoot points WorkRoot at a temp dir holding the env roots.
func useWorkRoot(t *testing.T, m *Manager, envRoots ...string) string {
	t.Helper()
	root := t.TempDir()
	m.cfg.WorkRoot = root
	for _, e := range envRoots {
		if err := os.MkdirAll(filepath.Join(root, e), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestRebuildNoDuplicates(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	kj, _ := json.Marshal(testKey)
	mj, _ := json.Marshal([]Mount{{"ws/a/b", "/work/ws/a/b"}})
	meta := map[string]string{MetaKey: testKey.ID(), MetaInstance: "main", MetaSpec: specID(m.cfg.Image, m.networkPolicy(req("/w")), "")}
	PutMeta(meta, MetaKeyJSON, kj)
	PutMeta(meta, MetaMounts, mj)
	fs.list = []SandboxInfo{
		{ID: "old-1", State: "Running", Metadata: meta},
		{ID: "foreign", State: "Running", Metadata: map[string]string{"x": "y"}},
		{ID: "bad", State: "Running", Metadata: map[string]string{MetaKey: "zz", MetaKeyJSON: "!!"}},
	}
	if err := m.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	run, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	if run.SandboxID != "old-1" || len(fs.creates) != 0 || len(fs.deletes) != 0 {
		t.Fatalf("run %+v creates %d deletes %v", run, len(fs.creates), fs.deletes)
	}
}

func TestRebuildTwoPrimariesKeepsNewest(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	kj, _ := json.Marshal(testKey)
	mj, _ := json.Marshal([]Mount{{"ws/a/b", "/work/ws/a/b"}})
	meta := func() map[string]string {
		x := map[string]string{MetaKey: testKey.ID(), MetaInstance: "main"}
		PutMeta(x, MetaKeyJSON, kj)
		PutMeta(x, MetaMounts, mj)
		return x
	}
	t0 := time.Now()
	fs.list = []SandboxInfo{
		{ID: "new", Metadata: meta(), CreatedAt: t0},
		{ID: "old", Metadata: meta(), CreatedAt: t0.Add(-time.Hour)},
	}
	if err := m.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	ks := m.keys[testKey.ID()]
	if ks.primary.id != "new" || len(ks.extras) != 1 || ks.extras[0].id != "old" || !ks.extras[0].extra {
		t.Fatalf("primary %+v extras %+v", ks.primary, ks.extras)
	}
}

func TestStartRunResumesPaused(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	r1 := startAndEnd(t, m, testKey, "/work/ws/a/b/workdir")
	m.keys[testKey.ID()].primary.paused = true
	r2, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil || r2.SandboxID != r1.SandboxID || !reflect.DeepEqual(fs.resumes, []string{r1.SandboxID}) {
		t.Fatalf("r2 %+v err %v resumes %v", r2, err, fs.resumes)
	}
}

func TestGCPausesIdle(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	useWorkRoot(t, m, "ws/a/b")
	run := startAndEnd(t, m, testKey, filepath.Join(m.cfg.WorkRoot, "ws/a/b/workdir"))
	st := &fakeStatus{status: "in_progress"}
	g := newGC(m, st)
	now := time.Now()
	if err := g.Tick(context.Background(), now.Add(10*time.Minute)); err != nil || len(fs.pauses) != 0 {
		t.Fatalf("early pause %v %v", fs.pauses, err)
	}
	if err := g.Tick(context.Background(), now.Add(31*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fs.pauses, []string{run.SandboxID}) || len(fs.deletes) != 0 {
		t.Fatalf("pauses %v deletes %v", fs.pauses, fs.deletes)
	}
	// Already paused: no second pause.
	_ = g.Tick(context.Background(), now.Add(41*time.Minute))
	if len(fs.pauses) != 1 {
		t.Fatalf("pauses %v", fs.pauses)
	}
}

func TestGCDeletesDoneIssue(t *testing.T) {
	for _, status := range []string{"done", "cancelled"} {
		fs := &fakeSandboxes{}
		m, home := newTestManager(t, fs)
		useWorkRoot(t, m, "ws/a/b")
		run := startAndEnd(t, m, testKey, filepath.Join(m.cfg.WorkRoot, "ws/a/b/workdir"))
		if _, err := os.Stat(filepath.Join(home, testKey.ID())); err != nil {
			t.Fatal(err)
		}
		if err := newGC(m, &fakeStatus{status: status}).Tick(context.Background(), time.Now()); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(fs.deletes, []string{run.SandboxID}) {
			t.Fatalf("%s: deletes %v", status, fs.deletes)
		}
		if _, err := os.Lstat(filepath.Join(home, testKey.ID())); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: home not removed: %v", status, err)
		}
	}
}

func TestGCKeepsBusyDoneIssue(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	useWorkRoot(t, m, "ws/a/b")
	r := req(filepath.Join(m.cfg.WorkRoot, "ws/a/b/workdir"))
	run, err := m.StartRun(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	st := &fakeStatus{status: "done"}
	if err := newGC(m, st).Tick(context.Background(), time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(fs.deletes) != 0 || len(fs.pauses) != 0 {
		t.Fatalf("busy key touched: %v %v", fs.deletes, fs.pauses)
	}
	if _, err := os.Stat(filepath.Join(home, testKey.ID())); err != nil {
		t.Fatal(err)
	}
	m.EndRun(run.ID)
}

func TestGCDeletesWhenEnvRootGone(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	root := useWorkRoot(t, m, "ws/a/b")
	run := startAndEnd(t, m, testKey, filepath.Join(root, "ws/a/b/workdir"))
	st := &fakeStatus{status: "in_progress"}
	g := newGC(m, st)
	if err := g.Tick(context.Background(), time.Now()); err != nil || len(fs.deletes) != 0 {
		t.Fatalf("deleted while env root exists: %v %v", fs.deletes, err)
	}
	if err := os.RemoveAll(filepath.Join(root, "ws/a/b")); err != nil {
		t.Fatal(err)
	}
	if err := g.Tick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fs.deletes, []string{run.SandboxID}) {
		t.Fatalf("deletes %v", fs.deletes)
	}
	if _, err := os.Lstat(filepath.Join(home, testKey.ID())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("home not removed: %v", err)
	}
}

func TestGCDeletesIdleChatAfter24h(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	useWorkRoot(t, m, "ws/a/b")
	chat := key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindChat, TaskID: "c1"}
	run := startAndEnd(t, m, chat, filepath.Join(m.cfg.WorkRoot, "ws/a/b/workdir"))
	st := &fakeStatus{err: errors.New("must not be called")}
	g := newGC(m, st)
	now := time.Now()
	if err := g.Tick(context.Background(), now.Add(23*time.Hour)); err != nil || len(fs.deletes) != 0 {
		t.Fatalf("early delete %v %v", fs.deletes, err)
	}
	if err := g.Tick(context.Background(), now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fs.deletes, []string{run.SandboxID}) || st.calls != 0 {
		t.Fatalf("deletes %v status calls %d", fs.deletes, st.calls)
	}
}

// With no status, nobody knows if the issue is open: nothing is deleted, but
// an idle sandbox stops to use memory, and its next run resumes it.
func TestGCPausesOnStatusError(t *testing.T) {
	ctx := context.Background()
	for _, st := range []*fakeStatus{{err: errors.New("boom")}, {status: "weird"}} {
		fs := &fakeSandboxes{}
		m, home := newTestManager(t, fs)
		useWorkRoot(t, m, "ws/a/b")
		folder := filepath.Join(m.cfg.WorkRoot, "ws/a/b/workdir")
		first := startAndEnd(t, m, testKey, folder)
		g := newGC(m, st)
		now := time.Now()
		must(t, g.Tick(ctx, now.Add(10*time.Minute)))
		if len(fs.pauses) != 0 {
			t.Fatalf("%+v: paused too early", st)
		}
		must(t, g.Tick(ctx, now.Add(48*time.Hour)))
		must(t, g.Tick(ctx, now.Add(49*time.Hour)))
		if len(fs.deletes) != 0 || !reflect.DeepEqual(fs.pauses, []string{first.SandboxID}) {
			t.Fatalf("%+v: deletes %v pauses %v", st, fs.deletes, fs.pauses)
		}
		if _, err := os.Stat(filepath.Join(home, testKey.ID())); err != nil {
			t.Fatal(err)
		}
		// The next run resumes it, and a sandbox with a run is not paused.
		run, err := m.StartRun(ctx, req(folder))
		if err != nil || run.SandboxID != first.SandboxID || !reflect.DeepEqual(fs.resumes, []string{first.SandboxID}) {
			t.Fatalf("%+v: run %+v %v, resumes %v", st, run, err, fs.resumes)
		}
		must(t, g.Tick(ctx, now.Add(72*time.Hour)))
		if len(fs.deletes) != 0 || len(fs.pauses) != 1 {
			t.Fatalf("%+v: with a run: deletes %v pauses %v", st, fs.deletes, fs.pauses)
		}
		m.EndRun(run.ID)
	}
}

func TestGCSkipsOnLstatError(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	root := useWorkRoot(t, m, "ws/a/b")
	startAndEnd(t, m, testKey, filepath.Join(root, "ws/a/b/workdir"))
	// ws/a is a file: Lstat of ws/a/b gives ENOTDIR, not ENOENT.
	_ = os.RemoveAll(filepath.Join(root, "ws/a"))
	if err := os.WriteFile(filepath.Join(root, "ws/a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = newGC(m, &fakeStatus{status: "done"}).Tick(context.Background(), time.Now())
	if len(fs.deletes) != 0 {
		t.Fatalf("deleted on Lstat error: %v", fs.deletes)
	}
}

func TestGCDeletesIdleExtra(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	useWorkRoot(t, m, "ws/a/b", "ws/c/d")
	r1, _ := m.StartRun(context.Background(), req(filepath.Join(m.cfg.WorkRoot, "ws/a/b/w")))
	r2, _ := m.StartRun(context.Background(), req(filepath.Join(m.cfg.WorkRoot, "ws/c/d/w")))
	ks := m.keys[testKey.ID()]
	// Simulate an extra whose delete failed at EndRun: no run, still listed.
	ks.mu.Lock()
	ks.active -= 1
	ks.extras[0].active = 0
	ks.mu.Unlock()
	_ = r2
	g := newGC(m, &fakeStatus{status: "in_progress"})
	if err := g.Tick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fs.deletes, []string{r2.SandboxID}) {
		t.Fatalf("deletes %v", fs.deletes)
	}
	m.EndRun(r1.ID)
}

func TestRemoveHomeRefusesBadKeyAndSymlink(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	if err := m.removeHome("../etc"); err == nil {
		t.Fatal("bad key accepted")
	}
	if err := m.removeHome("ABCDEF0123456789"); err == nil {
		t.Fatal("uppercase accepted")
	}
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	id := "0123456789abcdef"
	if err := os.Symlink(target, filepath.Join(home, id)); err != nil {
		t.Fatal(err)
	}
	if err := m.removeHome(id); err == nil {
		t.Fatal("symlink accepted")
	}
	if _, err := os.Stat(filepath.Join(target, "keep")); err != nil {
		t.Fatal("followed the symlink")
	}
	if err := m.removeHome("fedcba9876543210"); err != nil {
		t.Fatalf("missing home: %v", err)
	}
}

func TestGCSkipsWhenWorkVolumeMissing(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	root := useWorkRoot(t, m, "ws/a/b")
	startAndEnd(t, m, testKey, filepath.Join(root, "ws/a/b/workdir"))
	// The volume is not mounted: <WorkRoot>/ws is gone.
	if err := os.RemoveAll(filepath.Join(root, "ws")); err != nil {
		t.Fatal(err)
	}
	_ = newGC(m, &fakeStatus{status: "in_progress"}).Tick(context.Background(), time.Now())
	if len(fs.deletes) != 0 {
		t.Fatalf("deleted with volume missing: %v", fs.deletes)
	}
	// Parent ws/a is gone but ws exists: also skip.
	if err := os.MkdirAll(filepath.Join(root, "ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = newGC(m, &fakeStatus{status: "in_progress"}).Tick(context.Background(), time.Now())
	if len(fs.deletes) != 0 {
		t.Fatalf("deleted with parent missing: %v", fs.deletes)
	}
}

func TestGCKeepsWhenOnlyOneEnvRootGone(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	root := useWorkRoot(t, m, "ws/a/b", "ws/a/c")
	startAndEnd(t, m, testKey, filepath.Join(root, "ws/a/b/w"), filepath.Join(root, "ws/a/c/w"))
	if err := os.RemoveAll(filepath.Join(root, "ws/a/b")); err != nil {
		t.Fatal(err)
	}
	g := newGC(m, &fakeStatus{status: "in_progress"})
	if err := g.Tick(context.Background(), time.Now()); err != nil || len(fs.deletes) != 0 {
		t.Fatalf("deleted with one root left: %v %v", fs.deletes, err)
	}
	if err := os.RemoveAll(filepath.Join(root, "ws/a/c")); err != nil {
		t.Fatal(err)
	}
	if err := g.Tick(context.Background(), time.Now()); err != nil || len(fs.deletes) != 1 {
		t.Fatalf("want delete when all gone: %v %v", fs.deletes, err)
	}
}

func TestGCDeleteTreats404AsGone(t *testing.T) {
	fs := &fakeSandboxes{deleteErr: &apiError{Status: 404}}
	m, home := newTestManager(t, fs)
	useWorkRoot(t, m, "ws/a/b")
	startAndEnd(t, m, testKey, filepath.Join(m.cfg.WorkRoot, "ws/a/b/w"))
	if err := newGC(m, &fakeStatus{status: "done"}).Tick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, testKey.ID())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("home kept after 404 delete: %v", err)
	}
}

func TestGCRetriesHomeRemoval(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	useWorkRoot(t, m, "ws/a/b")
	startAndEnd(t, m, testKey, filepath.Join(m.cfg.WorkRoot, "ws/a/b/w"))
	h := filepath.Join(home, testKey.ID())
	// Make removeHome refuse: the home is a symlink.
	if err := os.RemoveAll(h); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), h); err != nil {
		t.Fatal(err)
	}
	g := newGC(m, &fakeStatus{status: "done"})
	if err := g.Tick(context.Background(), time.Now()); err == nil {
		t.Fatal("want home removal error")
	}
	if len(fs.deletes) != 1 {
		t.Fatalf("deletes %v", fs.deletes)
	}
	// The home becomes a real dir; the next tick removes it though no sandbox is left.
	if err := os.Remove(h); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(h, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := g.Tick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(h); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("home not removed on retry: %v", err)
	}
}

func TestStartRunResume404CreatesNew(t *testing.T) {
	fs := &fakeSandboxes{resumeErr: &apiError{Status: 404}}
	m, _ := newTestManager(t, fs)
	r1 := startAndEnd(t, m, testKey, "/work/ws/a/b/workdir")
	m.keys[testKey.ID()].primary.paused = true
	r2, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil || r2.SandboxID == r1.SandboxID || len(fs.creates) != 2 {
		t.Fatalf("r2 %+v err %v creates %d", r2, err, len(fs.creates))
	}
	// Other resume errors keep failing.
	fs.resumeErr = errors.New("boom")
	m.keys[testKey.ID()].primary.paused = true
	m.EndRun(r2.ID)
	if _, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir")); err == nil {
		t.Fatal("want error on non-404 resume failure")
	}
}

func TestRebuildIgnoresOtherInstance(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	kj, _ := json.Marshal(testKey)
	mj, _ := json.Marshal([]Mount{{"ws/a/b", "/work/ws/a/b"}})
	meta := func(inst string) map[string]string {
		x := map[string]string{MetaKey: testKey.ID()}
		if inst != "" {
			x[MetaInstance] = inst
		}
		PutMeta(x, MetaKeyJSON, kj)
		PutMeta(x, MetaMounts, mj)
		return x
	}
	fs.list = []SandboxInfo{
		{ID: "smoke-1", State: "Running", Metadata: meta("smoke")},
		{ID: "none-1", State: "Running", Metadata: meta("")},
	}
	if err := m.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(m.keys) != 0 {
		t.Fatalf("adopted sandboxes of another instance: %+v", m.keys)
	}
	run, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	if run.SandboxID == "smoke-1" || run.SandboxID == "none-1" || len(fs.creates) != 1 {
		t.Fatalf("run %+v creates %d", run, len(fs.creates))
	}
	if got := fs.creates[0].Metadata[MetaInstance]; got != "main" {
		t.Fatalf("created sandbox instance %q, want main", got)
	}
}

// orphanHome makes a key home with one file and no sandbox.
func orphanHome(t *testing.T, home string, marker bool) string {
	t.Helper()
	id := "2222222222222222"
	dir := filepath.Join(home, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if marker {
		if err := os.WriteFile(filepath.Join(dir, homePendingMarker), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

func TestRebuildKeepsHomeWithoutMarker(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	id := orphanHome(t, home, false)
	if err := m.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.keys[id] != nil {
		t.Fatalf("home without marker is tracked: %+v", m.keys[id])
	}
	g := newGC(m, &fakeStatus{status: "in_progress"})
	if err := g.Tick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, id, "f")); err != nil {
		t.Fatalf("home file removed: %v", err)
	}
}

func TestRebuildMarksHomeWithMarker(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	id := orphanHome(t, home, true)
	if err := m.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.keys[id] == nil || !m.keys[id].homePending {
		t.Fatalf("home with marker is not pending: %+v", m.keys[id])
	}
	g := newGC(m, &fakeStatus{status: "in_progress"})
	if err := g.Tick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("home kept: %v", err)
	}
}

func TestDeleteKeyWritesMarkerFirst(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	useWorkRoot(t, m, "ws/a/b")
	startAndEnd(t, m, testKey, filepath.Join(m.cfg.WorkRoot, "ws/a/b/workdir"))
	fs.deleteErr = errors.New("boom")
	id := testKey.ID()
	g := newGC(m, &fakeStatus{status: "done"})
	if err := g.deleteKey(context.Background(), m.keys[id], id); err == nil {
		t.Fatal("deleteKey did not fail")
	}
	if _, err := os.Lstat(filepath.Join(home, id, homePendingMarker)); err != nil {
		t.Fatalf("marker missing: %v", err)
	}
}

func TestStartRunRemovesMarker(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	useWorkRoot(t, m, "ws/a/b")
	id := testKey.ID()
	if err := os.MkdirAll(filepath.Join(home, id), 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, id, homePendingMarker)
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	startAndEnd(t, m, testKey, filepath.Join(m.cfg.WorkRoot, "ws/a/b/workdir"))
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker kept: %v", err)
	}
}

func TestDeleteKeyContinuesWhenMarkerFails(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	useWorkRoot(t, m, "ws/a/b")
	run := startAndEnd(t, m, testKey, filepath.Join(m.cfg.WorkRoot, "ws/a/b/workdir"))
	h := filepath.Join(home, testKey.ID())
	// The home is a symlink: the marker write fails.
	if err := os.RemoveAll(h); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), h); err != nil {
		t.Fatal(err)
	}
	g := newGC(m, &fakeStatus{status: "done"})
	_ = g.Tick(context.Background(), time.Now()) // the Tick error is expected: removeHome refuses the symlink
	if !reflect.DeepEqual(fs.deletes, []string{run.SandboxID}) {
		t.Fatalf("deletes %v", fs.deletes)
	}
}

func TestSetHomePendingDoesNotFollowSymlink(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	id := testKey.ID()
	if err := os.MkdirAll(filepath.Join(home, id), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, id, homePendingMarker)
	if err := os.Symlink(outside, marker); err != nil {
		t.Fatal(err)
	}
	if err := m.setHomePending(id, true); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "keep" {
		t.Fatalf("outside file changed: %q %v", b, err)
	}
	if st, err := os.Lstat(marker); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("marker is not a regular file: %v %v", st, err)
	}
}

// With no Multica, an issue sandbox is deleted by idle time.
func TestGCDeletesIdleIssueWithNoMultica(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	useWorkRoot(t, m, "ws/a/b")
	run := startAndEnd(t, m, testKey, filepath.Join(m.cfg.WorkRoot, "ws/a/b/workdir"))
	g := NewGC(m, nil, 0)
	now := time.Now()
	if err := g.Tick(context.Background(), now.Add(23*time.Hour)); err != nil || len(fs.deletes) != 0 {
		t.Fatalf("early delete %v %v", fs.deletes, err)
	}
	if err := g.Tick(context.Background(), now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fs.deletes, []string{run.SandboxID}) {
		t.Fatalf("deletes %v", fs.deletes)
	}
}
