package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// workOf is the work root of the tests with the history file file: a next
// broker has the same one.
func workOf(file string) string { return filepath.Join(filepath.Dir(file), "work") }

// fileRuns is a PageRuns with the history file file.
func fileRuns(t *testing.T, file string, run fakeRun) *PageRuns {
	p := pageRuns(t, run)
	p.File, p.WorkRoot = file, workOf(file)
	// The last write ends before the folder of the test is removed.
	t.Cleanup(p.busy.Wait)
	return p
}

// savedTask waits until the history file shows the end of the run of the task.
func savedTask(t *testing.T, file, task string) PageRunView {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if v, ok := (&PageRuns{File: file}).Get(task); ok && v.State == "done" {
			return v
		}
	}
	t.Fatalf("the file has no end of the run of the task %s", task)
	return PageRunView{}
}

func TestTaskHistoryFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings", "tasks.json")
	p := fileRuns(t, file, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		fmt.Fprint(out, "one\ntwo\n")
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x", Repo: "octo/app", From: "command"})
	want := ended(t, p, "t1")
	got := savedTask(t, file, "t1")
	if !reflect.DeepEqual(got.Output, []string{"one", "two"}) || got.Lines != 2 || got.FirstLine != 1 || got.Runs != 1 ||
		got.Repo != "octo/app" || got.From != "command" || got.Seconds != want.Seconds || !got.Ended.Equal(want.Ended) ||
		got.ExitCode == nil || *got.ExitCode != 0 {
		t.Fatalf("view %+v", got)
	}
	st, err := os.Stat(file)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	// The task can continue after a start of the broker.
	p2 := fileRuns(t, file, func(context.Context, []byte, io.Writer) (int, string, error) { return 0, "", nil })
	startPage(t, p2, PageRunSpec{Task: "t1", Prompt: "more", Continue: true})
	if v := ended(t, p2, "t1"); v.Runs != 2 || v.Lines != 4 || v.Program != "claude" {
		t.Fatalf("view %+v", v)
	}
}

// A task that runs when the broker stops is failed after the next start, and
// its last lines are there.
func TestTaskHistoryActiveTask(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	written, release := make(chan struct{}), make(chan struct{})
	p := fileRuns(t, file, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		fmt.Fprint(out, "one\n")
		close(written)
		<-release
		return 0, "", nil
	})
	t.Cleanup(func() { close(release) })
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	<-written
	// The start of the run is in the file.
	v, ok := (&PageRuns{File: file}).Get("t1")
	if !ok || v.State != "failed" || v.Error != "The broker stopped." || v.Ended.IsZero() || v.ExitCode != nil {
		t.Fatalf("view %+v", v)
	}
	p.Close()
	v, _ = (&PageRuns{File: file}).Get("t1")
	if v.State != "failed" || v.Error != "The broker stopped." || !reflect.DeepEqual(v.Output, []string{"one"}) {
		t.Fatalf("view %+v", v)
	}
}

// Close of a service that did not read the file leaves the file as it is.
func TestTaskHistoryCloseWithNoUse(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	must(t, os.WriteFile(file, []byte("{}"), 0o600))
	(&PageRuns{File: file}).Close()
	if b, err := os.ReadFile(file); err != nil || string(b) != "{}" {
		t.Fatalf("%q %v", b, err)
	}
}

func TestTaskHistoryKeeps50Tasks(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	p := fileRuns(t, file, func(context.Context, []byte, io.Writer) (int, string, error) { return 0, "", nil })
	for i := 1; i <= 55; i++ {
		task := fmt.Sprintf("t%d", i)
		startPage(t, p, PageRunSpec{Program: "claude", Task: task, Prompt: "x"})
		ended(t, p, task)
	}
	savedTask(t, file, "t55")
	b, err := os.ReadFile(file)
	must(t, err)
	var h taskHistory
	must(t, json.Unmarshal(b, &h))
	if len(h.Tasks) != 50 || h.Tasks[0].Task != "t6" || h.Tasks[49].Task != "t55" {
		t.Fatalf("%d tasks", len(h.Tasks))
	}
}

func TestTaskHistoryKeeps200Lines(t *testing.T) {
	lines := make([]string, 300)
	for i := range lines {
		lines[i] = fmt.Sprintf("line %d", i+1)
	}
	file := filepath.Join(t.TempDir(), "tasks.json")
	b, err := json.Marshal(taskHistory{Tasks: []PageRunView{{Task: "t1", Program: "claude", State: "done", Output: lines, Lines: 300}}})
	must(t, err)
	must(t, os.WriteFile(file, b, 0o600))
	v, ok := (&PageRuns{File: file}).Get("t1")
	if !ok || len(v.Output) != 200 || v.Output[0] != "line 101" || v.FirstLine != 101 || v.Lines != 300 {
		t.Fatalf("view %+v", v)
	}

	// A write keeps the last 200 lines also.
	p := fileRuns(t, file, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		fmt.Fprint(out, strings.Repeat("x\n", 300))
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t2", Prompt: "x"})
	ended(t, p, "t2")
	if v := savedTask(t, file, "t2"); len(v.Output) != 200 || v.FirstLine != 101 || v.Lines != 300 {
		t.Fatalf("%d lines, first %d, lines %d", len(v.Output), v.FirstLine, v.Lines)
	}
}

// The numbers of the lines stay when the broker stops in the middle of a line.
func TestTaskHistoryLineNumbers(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	written, release := make(chan struct{}), make(chan struct{})
	p := fileRuns(t, file, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		for i := 1; i <= 300; i++ {
			fmt.Fprintf(out, "line %d\n", i)
		}
		fmt.Fprint(out, "line 301 and ")
		close(written)
		<-release
		return 0, "", nil
	})
	t.Cleanup(func() { close(release) })
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	<-written
	before, _ := p.GetAfter("t1", 300)
	p.Close()
	after, _ := (&PageRuns{File: file}).GetAfter("t1", 300)
	want := []string{"line 301 and "}
	if before.FirstLine != 301 || !reflect.DeepEqual(before.Output, want) || after.FirstLine != 301 || !reflect.DeepEqual(after.Output, want) || after.Lines != 301 {
		t.Fatalf("before %+v\nafter %+v", before, after)
	}
	all, _ := (&PageRuns{File: file}).Get("t1")
	if all.FirstLine != 102 || all.Output[0] != "line 102" {
		t.Fatalf("first line %d, %q", all.FirstLine, all.Output[0])
	}
}

// While a task is active, the broker saves its new output from time to time.
func TestTaskHistorySavesActiveOutput(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	release := make(chan struct{})
	p := fileRuns(t, file, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		fmt.Fprint(out, "one\n")
		<-release
		return 0, "", nil
	})
	p.SaveEvery = 5 * time.Millisecond
	t.Cleanup(func() { close(release) })
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if v, ok := (&PageRuns{File: file}).Get("t1"); ok && reflect.DeepEqual(v.Output, []string{"one"}) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the output is not in the file")
		}
	}
	// With no new output, there is no new write.
	time.Sleep(50 * time.Millisecond)
	must(t, os.Remove(file))
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("a write with no new output: %v", err)
	}
}

// A history file that cannot be read gets another name, so it is not lost.
func TestTaskHistoryBadFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tasks.json")
	must(t, os.WriteFile(file, []byte("{"), 0o600))
	var logged []string
	p := fileRuns(t, file, func(context.Context, []byte, io.Writer) (int, string, error) { return 0, "", nil })
	p.Log = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	ended(t, p, "t1")
	p.busy.Wait()
	if b, err := os.ReadFile(file + ".bad"); err != nil || string(b) != "{" || len(logged) != 1 {
		t.Fatalf("%q %v, log %q", b, err, logged)
	}
}

func TestOnboardingBadStateFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "onboarding.json")
	must(t, os.WriteFile(file, []byte("{"), 0o600))
	var logged []string
	s := &OnboardingService{File: file, Log: func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }}
	must(t, s.SkipGitHub(true))
	if b, err := os.ReadFile(file + ".bad"); err != nil || string(b) != "{" || len(logged) != 1 {
		t.Fatalf("%q %v, log %q", b, err, logged)
	}
}

// The first run of the onboarding says the same after a start of the broker,
// with a history file also.
func TestOnboardingFirstRunBrokerRestartWithHistory(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.a.PageRuns.File = filepath.Join(t.TempDir(), "tasks.json")
	t.Cleanup(f.a.PageRuns.busy.Wait)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.run = func(context.Context, []byte, io.Writer) (int, string, error) {
		<-release
		return 0, "", nil
	}
	must(t, f.s.StartFirstRun("claude"))
	s2 := &OnboardingService{File: f.s.File, A: f.a, Store: f.s.Store, GitHub: f.s.GitHub, Runs: &PageRuns{WorkRoot: t.TempDir(), File: f.a.PageRuns.File}}
	// s2 writes the state file: its own copy, not the file of f.
	b, err := os.ReadFile(f.s.File)
	must(t, err)
	s2.File = filepath.Join(t.TempDir(), "onboarding.json")
	must(t, os.WriteFile(s2.File, b, 0o600))
	wantStep(t, s2.View(context.Background()), "first_run", "failed", "The broker stopped.")
}

// A file that is not good, and a write that fails, are one line in the log.
func TestTaskHistoryFaults(t *testing.T) {
	var logged []string
	logf := func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	file := filepath.Join(t.TempDir(), "tasks.json")
	must(t, os.WriteFile(file, []byte("{"), 0o600))
	p := &PageRuns{File: file, Log: logf}
	if got := p.List(); len(got) != 0 || len(logged) != 1 {
		t.Fatalf("list %+v, log %q", got, logged)
	}
	logged = nil
	notFolder := filepath.Join(t.TempDir(), "file")
	must(t, os.WriteFile(notFolder, nil, 0o600))
	p = &PageRuns{File: filepath.Join(notFolder, "tasks.json"), Log: logf}
	p.List()
	logged = nil
	p.Close()
	if len(logged) != 1 {
		t.Fatalf("log %q", logged)
	}
}
