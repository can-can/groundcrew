package broker

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/fakeexecd"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// pages gives the page tasks of the present broker. stop ends them as a stop of
// the broker does.
func (b *brokerSite) pages() (p *PageRuns, stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	p = &PageRuns{BrokerURL: b.addr, Token: testToken, WorkRoot: b.work, File: b.home + "/tasks.json", Ctx: ctx, Continues: b.m.Continues,
		StopWait: 2 * time.Second, DropSandboxes: func(context.Context, key.Key) error { return nil }}
	b.t.Cleanup(func() { cancel(); p.Close() })
	return p, func() { cancel(); p.Close() }
}

// restart stops the broker and starts the next one. With hard, the page tasks
// write nothing at the stop.
func (b *brokerSite) restart(p *PageRuns, stop func(), hard bool) *PageRuns {
	b.t.Helper()
	var before []byte
	if hard {
		before, _ = os.ReadFile(p.File)
	}
	stop()
	b.kill()
	if hard {
		must(b.t, os.WriteFile(p.File, before, 0o600))
	}
	b.start()
	next, _ := b.pages()
	next.CleanUp(context.Background()) // as main does: it loads the history
	return next
}

func waitTask(t *testing.T, p *PageRuns, task, what string, f func(PageRunView) bool) PageRunView {
	t.Helper()
	var v PageRunView
	eventually(t, what, func() bool { v, _ = p.Get(task); return f(v) })
	return v
}

func taskEnded(v PageRunView) bool { return !v.Ended.IsZero() }

func TestTaskContinuesAfterABrokerStop(t *testing.T) {
	for _, hard := range []bool{false, true} {
		t.Run(fmt.Sprintf("hard=%v", hard), func(t *testing.T) {
			next := make(chan struct{})
			b := newSite(t, func(p *fakeexecd.Proc) int {
				fmt.Fprint(p.Stdout, "line 1\nline 2\n")
				time.Sleep(20 * time.Millisecond)
				fmt.Fprint(p.Stderr, "fault\npart")
				<-next
				fmt.Fprint(p.Stderr, " two\nline 5\nend")
				return 5
			}, nil)
			p, stop := b.pages()
			v, err := p.Start(PageRunSpec{Program: "claude", Prompt: "hello"})
			must(t, err)
			waitTask(t, p, v.Task, "the first output", func(v PageRunView) bool { return len(v.Output) == 4 })
			q := b.restart(p, stop, hard)
			if v := waitTask(t, q, v.Task, "the output again", func(v PageRunView) bool { return len(v.Output) == 4 }); v.State != "running" || v.Error != "" {
				t.Fatalf("after the start: %+v", v)
			}
			close(next)
			v = waitTask(t, q, v.Task, "the end", taskEnded)
			want := []string{"line 1", "line 2", "fault", "part two", "line 5", "end"}
			if !slices.Equal(v.Output, want) || v.Lines != 6 || v.FirstLine != 1 {
				t.Fatalf("output %q, lines %d", v.Output, v.Lines)
			}
			if v.ExitCode == nil || *v.ExitCode != 5 || v.State != "failed" || v.Error != "" || v.Runs != 1 {
				t.Fatalf("%+v", v)
			}
			if s := b.ex.Session(t); s.Starts() != 1 || len(s.Signals()) != 0 {
				t.Fatalf("%s %v", s, s.Signals())
			}
			// The next stop has nothing to continue.
			if q = b.restart(q, func() {}, false); true {
				if w, _ := q.Get(v.Task); w.State != "failed" || w.Error != "" || !slices.Equal(w.Output, v.Output) {
					t.Fatalf("after the end: %+v", w)
				}
			}
		})
	}
}

func TestTaskThatContinuesCanBeStopped(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	p, stop := b.pages()
	v, err := p.Start(PageRunSpec{Program: "claude", Prompt: "hello"})
	must(t, err)
	waitTask(t, p, v.Task, "the first output", func(v PageRunView) bool { return len(v.Output) == 1 })
	q := b.restart(p, stop, false)
	must(t, q.Stop(v.Task))
	v = waitTask(t, q, v.Task, "the end", taskEnded)
	if v.Error != "Stopped by the owner." || fmt.Sprint(b.ex.Session(t).Signals()) != "[SIGTERM]" {
		t.Fatalf("%+v, signals %v", v, b.ex.Session(t).Signals())
	}
}

// A task in a sandbox with an old execd ends with the broker, as before.
func TestTaskWithOldExecdEndsWithTheBroker(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	b.ex.Old = true
	p, stop := b.pages()
	v, err := p.Start(PageRunSpec{Program: "claude", Prompt: "hello"})
	must(t, err)
	waitTask(t, p, v.Task, "the first output", func(v PageRunView) bool { return len(v.Output) == 1 })
	q := b.restart(p, stop, false)
	if v, _ = q.Get(v.Task); v.State != "failed" || v.Error != "The broker stopped." {
		t.Fatalf("%+v", v)
	}
	if s := b.ex.Session(t).Signals(); len(s) == 0 || s[0] != "SIGTERM" {
		t.Fatalf("signals %v", s)
	}
}

// The broker does not know the run any more: the task is lost.
func TestTaskWhoseRunIsGone(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	p, stop := b.pages()
	v, err := p.Start(PageRunSpec{Program: "claude", Prompt: "hello"})
	must(t, err)
	waitTask(t, p, v.Task, "the first output", func(v PageRunView) bool { return len(v.Output) == 1 })
	stop()
	b.kill()
	must(t, os.Remove(b.file))
	b.start()
	q, _ := b.pages()
	if n := len(q.lostTasks()); n != 1 {
		t.Fatalf("%d lost tasks", n)
	}
	if v, _ = q.Get(v.Task); v.State != "failed" || v.Error != "The broker stopped." {
		t.Fatalf("%+v", v)
	}
}

// The program does not wait for the next write of the history file, with
// lines and with one line that has no end. Each line is one long word: the
// broker drops it before the search for secrets, which takes 8 µs for each byte
// with the race detector.
func TestTaskWithMuchOutput(t *testing.T) {
	const buffer = 3 << 20 // more than pageUnsavedMax
	const size = 2 * buffer
	const line = 64 << 10
	word := strings.Repeat("x", line-1)
	for name, chunk := range map[string]string{"lines": word + "\n", "one line": word + "x"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newSite(t, func(p *fakeexecd.Proc) int {
				for range size / len(chunk) {
					_, _ = io.WriteString(p.Stdout, chunk)
				}
				return 0
			}, nil)
			b.ex.Buffer = buffer
			p, _ := b.pages()
			p.SaveEvery = time.Hour
			v, err := p.Start(PageRunSpec{Program: "claude", Prompt: "hello"})
			must(t, err)
			v = waitTask(t, p, v.Task, "the end", taskEnded)
			if v.State != "done" || name == "lines" && v.Lines != size/line {
				t.Fatalf("%s %q, %d lines", v.State, v.Error, v.Lines)
			}
		})
	}
}

// The history file has no part of a line: it can have a part of a token.
func TestTaskHistoryHasNoOpenLine(t *testing.T) {
	b := newSite(t, func(p *fakeexecd.Proc) int {
		fmt.Fprint(p.Stdout, "ok\nthe key is sk-ant-")
		<-p.Killed
		return 0
	}, nil)
	p, stop := b.pages()
	v, err := p.Start(PageRunSpec{Program: "claude", Prompt: "hello"})
	must(t, err)
	waitTask(t, p, v.Task, "the output", func(v PageRunView) bool { return len(v.Output) == 2 })
	stop()
	f, err := os.ReadFile(p.File)
	must(t, err)
	if strings.Contains(string(f), "the key is") || !strings.Contains(string(f), `"stdout":3`) {
		t.Fatalf("%s", f)
	}
}
