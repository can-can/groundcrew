package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// The program of a task can continue in its sandbox after the broker stopped.
// These tests look at each way in which the broker can stop, and at the next
// start.

// dropper is a DropSandboxes that fails while err is set.
type dropper struct {
	mu   sync.Mutex
	err  error
	keys []key.Key
}

func (d *dropper) drop(_ context.Context, k key.Key) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.keys = append(d.keys, k)
	return d.err
}

func (d *dropper) set(err error) { d.mu.Lock(); d.err = err; d.mu.Unlock() }

func (d *dropper) seen() []key.Key { d.mu.Lock(); defer d.mu.Unlock(); return slices.Clone(d.keys) }

func quick(context.Context, []byte, io.Writer) (int, string, error) { return 0, "", nil }

// staysClosed reports if a continue of the task is refused because of its old
// sandbox.
func staysClosed(p *PageRuns, task string) bool {
	_, err := p.Start(PageRunSpec{Task: task, Prompt: "more", Continue: true})
	return errors.Is(err, errOldSandbox)
}

func TestLostTaskAfterAHardStop(t *testing.T) {
	short := pageCleanPause
	t.Cleanup(func() { pageCleanPause = short })
	pageCleanPause = 5 * time.Millisecond
	file := filepath.Join(t.TempDir(), "tasks.json")

	p := fileRuns(t, file, quick)
	startPage(t, p, PageRunSpec{Program: "claude", Task: "ended", Prompt: "x"})
	ended(t, p, "ended")
	p.busy.Wait()
	p.RunFunc = blocked(t)
	startPage(t, p, PageRunSpec{Program: "claude", Agent: "a1", Task: "lost", Prompt: "x"})
	// The broker is gone now: no Close.

	// OpenSandbox does not answer at the next start. The task stays closed,
	// also after one more start of the broker.
	d := &dropper{err: errors.New("no answer")}
	for range 2 {
		p = fileRuns(t, file, quick)
		p.DropSandboxes = d.drop
		if v, _ := p.Get("lost"); v.State != "failed" || v.Error != "The broker stopped." {
			t.Fatalf("view %+v", v)
		}
		if !staysClosed(p, "lost") {
			t.Fatal("a continue is possible before the old sandbox is deleted")
		}
		if staysClosed(p, "ended") {
			t.Fatal("a continue of the other task is refused")
		}
		ended(t, p, "ended")
		p.busy.Wait()
	}
	done := make(chan struct{})
	go func() { p.CleanUp(context.Background()); close(done) }()
	for end := time.Now().Add(10 * time.Second); len(d.seen()) < 3; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the broker does not try again")
		}
	}
	if !staysClosed(p, "lost") {
		t.Fatal("a continue is possible after a delete that failed")
	}
	d.set(nil)
	<-done
	for _, k := range d.seen() {
		if k != (key.Local("a1", "lost")) {
			t.Fatalf("the broker deleted the sandbox of %+v", k)
		}
	}
	startPage(t, p, PageRunSpec{Task: "lost", Prompt: "more", Continue: true})
	if v := ended(t, p, "lost"); v.State != "done" || v.Runs != 2 {
		t.Fatalf("view %+v", v)
	}
	p.busy.Wait()
	if n := len((&PageRuns{File: file, WorkRoot: workOf(file)}).lostTasks()); n != 0 {
		t.Fatalf("%d tasks in the file have an old sandbox", n)
	}
}

// The sandbox of a Claude task from before each task had its own folder has the
// folder of all tasks. It goes away before the task continues.
func TestOldClaudeTaskGetsANewSandbox(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	b, err := json.Marshal(taskHistory{Tasks: []PageRunView{
		{Task: "old", Program: "claude", Agent: "claude", State: "done"},
		{Task: "new", Program: "claude", Agent: "claude", State: "done"},
		{Task: "codex", Program: "codex", Agent: "codex", State: "done"},
	}})
	must(t, err)
	must(t, os.WriteFile(file, b, 0o600))
	must(t, os.MkdirAll(filepath.Join(workOf(file), "ws", "local", "new", ".claude-home"), 0o700))
	p, d := fileRuns(t, file, quick), &dropper{}
	p.DropSandboxes = d.drop
	if !staysClosed(p, "old") {
		t.Fatal("the task continues in its old sandbox")
	}
	p.CleanUp(context.Background())
	if keys := d.seen(); len(keys) != 1 || keys[0].TaskID != "old" {
		t.Fatalf("deleted %+v", keys)
	}
	startPage(t, p, PageRunSpec{Task: "old", Prompt: "more", Continue: true})
	if v := ended(t, p, "old"); v.State != "done" || v.Runs != 2 {
		t.Fatalf("view %+v", v)
	}
}

// With no answer from OpenSandbox, the clean-up ends when the broker stops.
func TestCleanUpEndsWithTheBroker(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	b, err := json.Marshal(taskHistory{Tasks: []PageRunView{{Task: "t1", Program: "claude", Agent: "claude", State: "running"}}})
	must(t, err)
	must(t, os.WriteFile(file, b, 0o600))
	p := fileRuns(t, file, quick)
	p.DropSandboxes = func(ctx context.Context, _ key.Key) error { <-ctx.Done(); return ctx.Err() }
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	p.CleanUp(ctx)
	if !staysClosed(p, "t1") {
		t.Fatal("the task can continue")
	}
}

// At a normal stop, the broker waits a short time for the end of the program.
// Only a program that did not end is a danger after the next start.
func TestStopOfTheBroker(t *testing.T) {
	for name, c := range map[string]struct {
		run      func(ctx context.Context) (int, string, error)
		byPerson bool // the person stopped the task before the broker stopped
		lost     bool
	}{
		"the program ends": {run: func(ctx context.Context) (int, string, error) {
			<-ctx.Done()
			time.Sleep(30 * time.Millisecond)
			return 143, "", nil
		}},
		"the program did not start": {run: func(ctx context.Context) (int, string, error) {
			<-ctx.Done()
			return -1, "", runclient.ErrUnwanted
		}},
		"the broker refused the run": {run: func(ctx context.Context) (int, string, error) {
			<-ctx.Done()
			return -1, "", &runclient.StatusError{Code: 409}
		}},
		"the connection broke": {lost: true, run: func(ctx context.Context) (int, string, error) {
			<-ctx.Done()
			return -1, "", errors.New("connection closed without exit frame")
		}},
		"the program does not end": {lost: true, run: func(context.Context) (int, string, error) {
			select {}
		}},
		"the person stopped it before": {lost: true, byPerson: true, run: func(context.Context) (int, string, error) {
			select {}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			file := filepath.Join(t.TempDir(), "tasks.json")
			p := pageRuns(t, func(ctx context.Context, _ []byte, _ io.Writer) (int, string, error) { return c.run(ctx) })
			p.File, p.WorkRoot, p.Ctx, p.StopWait = file, workOf(file), ctx, 300*time.Millisecond
			startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
			if c.byPerson {
				must(t, p.Stop("t1"))
			}
			cancel()
			start := time.Now()
			p.Close()
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("the stop took %s", d)
			}
			next := &PageRuns{File: file, WorkRoot: workOf(file)}
			if v, _ := next.Get("t1"); v.State != "failed" || v.Error != "The broker stopped." && !c.byPerson {
				t.Fatalf("view %+v", v)
			}
			if got := len(next.lostTasks()) == 1; got != c.lost {
				t.Fatalf("lost %v, want %v", got, c.lost)
			}
		})
	}
}

// A broker that stops starts no run.
func TestStartWhileTheBrokerStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := pageRuns(t, quick)
	p.Ctx = ctx
	cancel()
	var busy errBusy
	if _, err := p.Start(PageRunSpec{Program: "claude", Prompt: "x"}); !errors.As(err, &busy) || len(p.List()) != 0 {
		t.Fatalf("err=%v, tasks %+v", err, p.List())
	}
}

// The clean-up takes only the sandboxes of the key. The home stays, and the
// next run gets a new sandbox.
func TestDropSandboxes(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	k := key.Local("claude", "t1")
	info := func(id string, k key.Key, instance string, extra bool) SandboxInfo {
		meta := map[string]string{MetaKey: k.ID(), MetaInstance: instance}
		if extra {
			meta[MetaExtra] = "true"
		}
		kj, _ := json.Marshal(k)
		mj, _ := json.Marshal([]Mount{{"ws/local/t1", "/work/ws/local/t1"}, {"claude/claude", "/work/claude/claude"}})
		PutMeta(meta, MetaKeyJSON, kj)
		PutMeta(meta, MetaMounts, mj)
		return SandboxInfo{ID: id, State: "Running", Metadata: meta}
	}
	fs.list = []SandboxInfo{info("task", k, "main", false), info("task-extra", k, "main", true),
		info("issue", testKey, "main", false), info("other-broker", k, "smoke", false)}
	must(t, m.Rebuild(context.Background()))
	must(t, os.MkdirAll(filepath.Join(home, k.ID()), 0o700))

	fs.deleteErr = errors.New("no answer")
	if err := m.DropSandboxes(context.Background(), k); err == nil {
		t.Fatal("no error for a delete that failed")
	}
	fs.deleteErr = &apiError{Status: 404}
	fs.deletes = nil
	must(t, m.DropSandboxes(context.Background(), k))
	// Both are gone, so there is nothing more to delete.
	fs.deleteErr = nil
	must(t, m.DropSandboxes(context.Background(), k))
	must(t, m.DropSandboxes(context.Background(), key.Local("claude", "none")))
	if len(fs.deletes) != 0 {
		t.Fatalf("deletes %v", fs.deletes)
	}
	if st, err := os.Stat(filepath.Join(home, k.ID())); err != nil || !st.IsDir() {
		t.Fatalf("the home is gone: %v", err)
	}
	r := req("/work/ws/local/t1")
	r.Key = k
	run, err := m.StartRun(context.Background(), r)
	must(t, err)
	if run.SandboxID != "sb-1" {
		t.Fatalf("run in the sandbox %s", run.SandboxID)
	}
	// The folders of the old sandbox do not come back.
	if got := volumeMounts(fs.creates[0]); !slices.Contains(got, "ws/local/t1@/work/ws/local/t1") || slices.Contains(got, "claude/claude@/work/claude/claude") {
		t.Fatalf("mounts %v", got)
	}
	var busy errBusy
	if err := m.DropSandboxes(context.Background(), k); !errors.As(err, &busy) {
		t.Fatalf("err=%v", err)
	}
	m.EndRun(run.ID)
	must(t, m.DropSandboxes(context.Background(), k))
	if !reflect.DeepEqual(fs.deletes, []string{"sb-1"}) {
		t.Fatalf("deletes %v", fs.deletes)
	}
}

// At a normal stop, the stop frame goes through the real path (the run API, the
// relay and execd), and Close waits until the program ended.
func TestStopOfTheBrokerSendsTheStopFrame(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 8)}
	started := make(chan struct{})
	execd := fakeExecd(t, seen, func(c *ws.Conn) {
		close(started)
		for {
			_, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			if strings.Contains(string(b), "SIGTERM") {
				time.Sleep(50 * time.Millisecond) // the program saves its session
				_ = c.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":143}`))
				return
			}
		}
	})
	fr := &fakeRuns{run: Run{ID: "r1", Endpoint: Endpoint{Addr: strings.TrimPrefix(execd.URL, "http://") + "/proxy/44772"}}, ended: make(chan string, 1)}
	a := &Admin{}
	s := NewServer(a.Watch(fr), testToken)
	a.Stop = s.StopRun
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	file := filepath.Join(t.TempDir(), "tasks.json")
	p := &PageRuns{BrokerURL: srv.URL, Token: testToken, WorkRoot: workOf(file), EndStream: a.StopRunsOf, Ctx: ctx, File: file}
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	<-started
	cancel()
	p.Close()
	next := &PageRuns{File: file, WorkRoot: workOf(file)}
	if v, _ := next.Get("t1"); v.State != "failed" || v.Error != "The broker stopped." || len(next.lostTasks()) != 0 {
		t.Fatalf("view %+v, lost %v", v, next.lostTasks())
	}
}

// The program can also stay in its sandbox while the broker lives: the
// connection to the sandbox broke, or the program did not end after a stop. The
// run API, the relay and execd are the real path here.
func TestLostTaskWhileTheBrokerLives(t *testing.T) {
	pause, wait := pageCleanPause, pageStopWait
	t.Cleanup(func() { pageCleanPause, pageStopWait = pause, wait })
	pageCleanPause = 5 * time.Millisecond
	byTask := func(p *PageRuns, _ *Admin) error { return p.Stop("t1") }
	byRun := func(_ *PageRuns, a *Admin) error { return a.StopRun("r1") }
	for name, c := range map[string]struct {
		stop    func(*PageRuns, *Admin) error // nil: nobody stops the run
		exit    string                        // the frame at the SIGTERM; empty: execd closes the connection
		hangs   bool                          // the broker keeps the run
		errText string
		lost    bool
	}{
		"the connection breaks":                {errText: "EXECD_GONE", lost: true},
		"the connection breaks after a stop":   {stop: byTask, errText: "Stopped by the owner.", lost: true},
		"no end after a stop":                  {stop: byTask, hangs: true, errText: "Stopped by the owner.", lost: true},
		"the program ends after a stop":        {stop: byTask, exit: `{"type":"exit","exit_code":0}`, errText: "Stopped by the owner."},
		"the program ends after a stop of run": {stop: byRun, exit: `{"type":"exit","exit_code":143}`, errText: "OWNER_STOPPED"},
	} {
		t.Run(name, func(t *testing.T) {
			pageStopWait = 10 * time.Second
			if c.hangs {
				pageStopWait = 50 * time.Millisecond
			}
			started := make(chan struct{}, 8)
			execd := fakeExecd(t, &execdSeen{gotFrame: make(chan string, 8)}, func(conn *ws.Conn) {
				started <- struct{}{}
				if c.stop == nil {
					return
				}
				for {
					_, b, err := conn.ReadMessage()
					if err != nil {
						return
					}
					if strings.Contains(string(b), "SIGTERM") {
						if c.exit != "" {
							time.Sleep(50 * time.Millisecond) // the program saves its session
							_ = conn.WriteMessage(ws.TextMessage, []byte(c.exit))
						}
						return
					}
				}
			})
			fr := &fakeRuns{run: Run{ID: "r1", Key: key.Local("claude", "t1"),
				Endpoint: Endpoint{Addr: strings.TrimPrefix(execd.URL, "http://") + "/proxy/44772"}}, ended: make(chan string, 1)}
			a, d := &Admin{}, &dropper{err: errors.New("no answer")}
			s := NewServer(a.Watch(fr), testToken)
			a.Stop = s.StopRun
			srv := httptest.NewServer(s.Handler())
			defer srv.Close()
			file := filepath.Join(t.TempDir(), "tasks.json")
			p := &PageRuns{BrokerURL: srv.URL, Token: testToken, File: file, WorkRoot: workOf(file), DropSandboxes: d.drop}
			p.EndStream = func(k key.Key) bool { return a.StopRunsOf(k) || c.hangs }
			s.OnNoExit = p.NoExit
			t.Cleanup(p.busy.Wait)
			startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
			<-started
			if c.stop != nil {
				for end := time.Now().Add(5 * time.Second); c.stop(p, a) != nil; time.Sleep(time.Millisecond) {
					if time.Now().After(end) {
						t.Fatal("the run does not stop")
					}
				}
			}
			if v := ended(t, p, "t1"); v.State != "failed" || !strings.Contains(v.Error, c.errText) {
				t.Fatalf("view %+v", v)
			}
			if c.lost != (len(p.lostTasks()) == 1) {
				t.Fatalf("lost %v, want %v", p.lostTasks(), c.lost)
			}
			if !c.lost {
				p.busy.Wait()
				if len(d.seen()) != 0 {
					t.Fatalf("the broker deleted the sandbox of %+v", d.seen())
				}
				return
			}
			if !staysClosed(p, "t1") {
				t.Fatal("a continue is possible before the sandbox is deleted")
			}
			d.set(nil)
			p.busy.Wait()
			if len(d.seen()) == 0 || d.seen()[0] != fr.run.Key || len(p.lostTasks()) != 0 {
				t.Fatalf("deleted %+v, lost %v", d.seen(), p.lostTasks())
			}
			p.RunFunc, p.EndStream = quick, nil
			startPage(t, p, PageRunSpec{Task: "t1", Prompt: "more", Continue: true})
			if v := ended(t, p, "t1"); v.State != "done" {
				t.Fatalf("view %+v", v)
			}
		})
	}
}
