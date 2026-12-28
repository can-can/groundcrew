package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

type fakeRun = func(ctx context.Context, body []byte, out io.Writer) (int, string, error)

func pageRuns(t *testing.T, run fakeRun) *PageRuns {
	return &PageRuns{WorkRoot: t.TempDir(), RunFunc: run}
}

// ended waits for the end of the run of the task.
func ended(t *testing.T, p *PageRuns, task string) PageRunView {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		v, ok := p.Get(task)
		if !ok {
			t.Fatalf("no run of the task %s", task)
		}
		if v.State != "running" {
			return v
		}
	}
	t.Fatalf("the run of the task %s did not end", task)
	return PageRunView{}
}

func startPage(t *testing.T, p *PageRuns, spec PageRunSpec) PageRunView {
	t.Helper()
	v, err := p.Start(spec)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// blocked is a run that ends when the test ends.
func blocked(t *testing.T) fakeRun {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	return func(context.Context, []byte, io.Writer) (int, string, error) {
		<-release
		return 0, "", nil
	}
}

func TestPageRunDone(t *testing.T) {
	var body []byte
	p := pageRuns(t, func(_ context.Context, b []byte, out io.Writer) (int, string, error) {
		body = b
		fmt.Fprint(out, "line 1\nline 2\n")
		return 0, "", nil
	})
	v := startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "do it"})
	if v.Task != "t1" || v.Program != "claude" || v.Agent != "claude" || v.Prompt != "do it" || v.Started.IsZero() {
		t.Fatalf("view %+v", v)
	}
	v = ended(t, p, "t1")
	if v.State != "done" || v.ExitCode == nil || *v.ExitCode != 0 || v.Error != "" {
		t.Fatalf("view %+v", v)
	}
	if !reflect.DeepEqual(v.Output, []string{"line 1", "line 2"}) {
		t.Fatalf("output %q", v.Output)
	}
	work := filepath.Join(p.WorkRoot, "ws", "local", "t1")
	config := filepath.Join(work, ".claude-home")
	for _, d := range []string{work, config} {
		if st, err := os.Stat(d); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Fatalf("folder %s: %v", d, err)
		}
	}
	var got wire.RunRequest
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	want := wire.RunRequest{
		Key:     key.Local("claude", "t1"),
		Argv:    []string{"-p", "--dangerously-skip-permissions", "--", "do it"},
		Env:     map[string]string{"CLAUDE_CONFIG_DIR": config},
		Cwd:     work,
		Paths:   []string{work, config},
		Program: "claude",
		NoWait:  true,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("request\n got %+v\nwant %+v", got, want)
	}
}

func TestPageRunNewTaskID(t *testing.T) {
	p := pageRuns(t, func(context.Context, []byte, io.Writer) (int, string, error) { return 0, "", nil })
	v := startPage(t, p, PageRunSpec{Program: "codex", Prompt: "x"})
	if len(v.Task) != 12 || v.Agent != "codex" {
		t.Fatalf("view %+v", v)
	}
	ended(t, p, v.Task)
}

func TestPageRunRefuses(t *testing.T) {
	p := pageRuns(t, func(context.Context, []byte, io.Writer) (int, string, error) {
		t.Error("a run started")
		return 0, "", nil
	})
	p.WorkRoot = filepath.Join(p.WorkRoot, "work")
	long := strings.Repeat("a", 65)
	for _, s := range []PageRunSpec{
		{Program: "grok", Prompt: "x"},
		{Program: "", Prompt: "x"},
		{Program: "claude", Prompt: " \n"},
		{Program: "claude", Prompt: "x", Task: "../x"},
		{Program: "claude", Prompt: "x", Task: long},
		{Program: "claude", Prompt: "x", Agent: "a/b"},
		{Program: "claude", Prompt: "x", Agent: long},
	} {
		if _, err := p.Start(s); err == nil {
			t.Errorf("%+v: no error", s)
		}
	}
	if _, err := os.Stat(p.WorkRoot); !os.IsNotExist(err) {
		t.Fatalf("the work root was made: %v", err)
	}
}

func TestPageRunFailed(t *testing.T) {
	p := pageRuns(t, func(context.Context, []byte, io.Writer) (int, string, error) { return 3, "", nil })
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	v := ended(t, p, "t1")
	if v.State != "failed" || v.ExitCode == nil || *v.ExitCode != 3 {
		t.Fatalf("view %+v", v)
	}
}

func TestPageRunError(t *testing.T) {
	p := pageRuns(t, func(context.Context, []byte, io.Writer) (int, string, error) {
		return 0, "", errors.New("broker returned 500: token=abcdef")
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	v := ended(t, p, "t1")
	if v.State != "failed" || v.ExitCode != nil || v.Error != "broker returned 500: token=[REDACTED]" {
		t.Fatalf("view %+v", v)
	}
}

func TestPageRunLimit(t *testing.T) {
	p := pageRuns(t, func(context.Context, []byte, io.Writer) (int, string, error) {
		return 1, "The program is at its usage limit.", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	v := ended(t, p, "t1")
	if v.State != "failed" || !strings.Contains(v.Error, "at its usage limit") {
		t.Fatalf("view %+v", v)
	}
}

func TestPageRunBusy(t *testing.T) {
	p := pageRuns(t, blocked(t))
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	_, err := p.Start(PageRunSpec{Program: "codex", Task: "t1", Prompt: "y"})
	var busy errBusy
	if !errors.As(err, &busy) {
		t.Fatalf("err=%v", err)
	}
}

func TestPageRunSameTaskAgain(t *testing.T) {
	p := pageRuns(t, func(context.Context, []byte, io.Writer) (int, string, error) { return 0, "", nil })
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "first"})
	ended(t, p, "t1")
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "second"})
	if v := ended(t, p, "t1"); v.Prompt != "second" {
		t.Fatalf("view %+v", v)
	}
}

// The program gets the full message from an artifact. The page shows only the
// words of the person.
func TestPageRunShowsTheWordsFromAnArtifact(t *testing.T) {
	var sent string
	p := pageRuns(t, func(_ context.Context, body []byte, _ io.Writer) (int, string, error) {
		sent = string(body)
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "first"})
	ended(t, p, "t1")
	msg := artifactIntro + "[Artifact edit request sent to agent]\nRequest: ask_1\n\nMake it green.\n\n---\nUse the tool."
	startPage(t, p, PageRunSpec{Task: "t1", Continue: true, From: fromArtifact, Prompt: msg})
	v := ended(t, p, "t1")
	if v.Prompt != "Make it green." || strings.Contains(strings.Join(v.Output, "\n"), "The owner sent this") {
		t.Errorf("view %+v", v)
	}
	if !strings.Contains(sent, "Use the skill artifacts") || !strings.Contains(sent, "Request: ask_1") {
		t.Errorf("the program got %s", sent)
	}
}

func TestPageRunSeconds(t *testing.T) {
	now := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)
	clock := make(chan time.Time, 1)
	clock <- now
	release := make(chan struct{})
	p := pageRuns(t, func(context.Context, []byte, io.Writer) (int, string, error) {
		<-release
		return 0, "", nil
	})
	p.Now = func() time.Time {
		v := <-clock
		clock <- v
		return v
	}
	set := func(v time.Time) { <-clock; clock <- v }
	if v := startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"}); v.Seconds != 0 || !v.Started.Equal(now) {
		t.Fatalf("view %+v", v)
	}
	set(now.Add(7 * time.Second))
	if v, _ := p.Get("t1"); v.Seconds != 7 {
		t.Fatalf("active: %d", v.Seconds)
	}
	close(release)
	ended(t, p, "t1")
	set(now.Add(time.Hour))
	if v, _ := p.Get("t1"); v.Seconds != 7 {
		t.Fatalf("ended: %d", v.Seconds)
	}
}

func TestPageRunBrokerStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := pageRuns(t, blocked(t))
	p.Ctx = ctx
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	cancel()
	v := ended(t, p, "t1")
	if v.State != "failed" || v.Error != "The broker stopped." || v.ExitCode != nil {
		t.Fatalf("view %+v", v)
	}
}

func TestPageRunKeepsTheLast2000Lines(t *testing.T) {
	p := pageRuns(t, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		for i := 1; i <= 2100; i++ {
			fmt.Fprintf(out, "line %d\n", i)
		}
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	v := ended(t, p, "t1")
	if len(v.Output) != 2000 || v.Output[0] != "line 101" || v.Output[1999] != "line 2100" {
		t.Fatalf("%d lines, first %q, last %q", len(v.Output), v.Output[0], v.Output[len(v.Output)-1])
	}
	if v.FirstLine != 101 || v.Lines != 2100 {
		t.Fatalf("first line %d, lines %d", v.FirstLine, v.Lines)
	}
}

func TestPageRunCutsLongLines(t *testing.T) {
	long := strings.Repeat("é", 5000)
	p := pageRuns(t, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		// A line in parts, and a last line with no end.
		for _, s := range []string{long[:3], long[3:], "\r\nnext", " part"} {
			fmt.Fprint(out, s)
		}
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	v := ended(t, p, "t1")
	want := []string{strings.Repeat("é", 3999) + "…", "next part"}
	if !reflect.DeepEqual(v.Output, want) {
		t.Fatalf("output %q", v.Output)
	}
}

func TestCutLine(t *testing.T) {
	pr := "Look: https://github.com/octo/app/pull/123"
	n := len(pr)
	for _, c := range []struct {
		s    string
		n    int
		more bool
		want string
	}{
		{"abc", 3, false, "abc"},
		{"abc\r", 3, false, "abc"},
		{"abcd", 3, false, "ab…"},
		{"éééé", 3, false, "éé…"},
		{"ab", 3, true, "ab…"},
		{"abc", 3, true, "ab…"},
		// A cut in the number must not give the link of a different pull request.
		{pr, n, false, pr},
		{pr, n - 1, false, "Look: https://github.com/octo/app/pull/…"},
		{pr + "4", n, false, "Look: https://github.com/octo/app/pull/…"},
		{pr, n + 1, true, "Look: https://github.com/octo/app/pull/…"},
		{pr + " is new", n + 1, false, pr + "…"},
		{pr, 12, false, "Look: https…"},
		{pr, 20, false, "Look: https://…"},
	} {
		if got := cutLine(c.s, c.n, c.more); got != c.want {
			t.Errorf("cutLine(%q, %d, %v)\n got %q\nwant %q", c.s, c.n, c.more, got, c.want)
		}
	}
}

// The memory and the history file have a limit also for a program with only
// long lines.
func TestTaskOutputHasASizeLimit(t *testing.T) {
	long := strings.Repeat("y", 3990)
	check := func(what string, out []string, first, last, atMost int) {
		t.Helper()
		size := 0
		for _, l := range out {
			size += len(l)
		}
		if size > atMost || size < atMost/2 || first+len(out)-1 != last || out[len(out)-1] != fmt.Sprintf("%d %s", last, long) {
			t.Errorf("%s: %d bytes, first %d, %d lines", what, size, first, len(out))
		}
	}
	// The lines go in with no redaction, which is slow with the race detector.
	var tail lineTail
	for i := 1; i <= 1000; i++ {
		tail.add(fmt.Sprintf("%d %s", i, long))
	}
	out, first, _ := tail.after(0)
	check("in memory", out, first, 1000, 1<<20)

	file := filepath.Join(t.TempDir(), "tasks.json")
	p := fileRuns(t, file, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		for i := 1; i <= 40; i++ {
			fmt.Fprintf(out, "%d %s\n", i, long)
		}
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	ended(t, p, "t1")
	p.Close()
	b, err := os.ReadFile(file)
	must(t, err)
	var h taskHistory
	must(t, json.Unmarshal(b, &h))
	s := h.Tasks[0]
	check("in the file", s.Output, s.FirstLine, 40, 64<<10)
	// The file has 50 tasks at most.
	if len(b) > 66<<10 {
		t.Errorf("one task has %d bytes in the file", len(b))
	}
	// The numbers of the lines stay after a start of the broker.
	v, _ := (&PageRuns{File: file}).Get("t1")
	check("after a start", v.Output, v.FirstLine, 40, 64<<10)
}

func TestPageRunKeepsTheLast50Tasks(t *testing.T) {
	p := pageRuns(t, func(context.Context, []byte, io.Writer) (int, string, error) { return 0, "", nil })
	for i := 1; i <= 51; i++ {
		task := fmt.Sprintf("t%d", i)
		startPage(t, p, PageRunSpec{Program: "claude", Task: task, Prompt: "x"})
		ended(t, p, task)
	}
	if _, ok := p.Get("t1"); ok {
		t.Error("t1 is there")
	}
	for _, task := range []string{"t2", "t51"} {
		if _, ok := p.Get(task); !ok {
			t.Errorf("%s is not there", task)
		}
	}
}

func decodeRequest(t *testing.T, body []byte) wire.RunRequest {
	t.Helper()
	var r wire.RunRequest
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// saveSession writes a session of the program, as Claude Code does it.
func saveSession(body []byte) {
	var r wire.RunRequest
	_ = json.Unmarshal(body, &r)
	if config := r.Env["CLAUDE_CONFIG_DIR"]; config != "" {
		dir := filepath.Join(config, "projects", "p")
		_ = os.MkdirAll(dir, 0o700)
		_ = os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte("{}\n"), 0o600)
	}
}

// recorder is a run that keeps each request and writes the lines of its turn.
type recorder struct {
	mu     sync.Mutex
	bodies [][]byte
	lines  [][]string
}

func (r *recorder) run(_ context.Context, body []byte, out io.Writer) (int, string, error) {
	saveSession(body)
	r.mu.Lock()
	n := len(r.bodies)
	r.bodies = append(r.bodies, body)
	r.mu.Unlock()
	if n < len(r.lines) {
		for _, l := range r.lines[n] {
			fmt.Fprintln(out, l)
		}
	}
	return 0, "", nil
}

func (r *recorder) request(t *testing.T, i int) wire.RunRequest {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	return decodeRequest(t, r.bodies[i])
}

func TestTaskWithRepo(t *testing.T) {
	r := &recorder{}
	p := pageRuns(t, r.run)
	v := startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x", Repo: "octo/app", Ref: "main"})
	if v.Repo != "octo/app" || v.Ref != "main" || v.From != "page" || v.Runs != 1 || !v.Ended.IsZero() {
		t.Fatalf("view %+v", v)
	}
	if v = ended(t, p, "t1"); v.Ended.IsZero() {
		t.Fatalf("view %+v", v)
	}
	got := r.request(t, 0)
	cwd := filepath.Join(p.WorkRoot, "ws", "local", "t1", "app")
	if got.Repo == nil || got.Repo.Name != "octo/app" || got.Repo.Ref != "main" || got.Cwd != cwd {
		t.Fatalf("request %+v repo %+v", got, got.Repo)
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		t.Fatalf("folder %s: %v", cwd, err)
	}
}

func TestTaskRefusesBadRepo(t *testing.T) {
	p := pageRuns(t, func(context.Context, []byte, io.Writer) (int, string, error) {
		t.Error("a run started")
		return 0, "", nil
	})
	p.WorkRoot = filepath.Join(p.WorkRoot, "work")
	for _, c := range []wire.Repo{
		{Name: "octo/app;x"}, {Name: "octo/$(x)"}, {Name: "octo/a b"}, {Name: "octo/app\n"},
		{Name: "octo/app", Ref: "a'b"}, {Name: "octo/app", Ref: "main\n"},
	} {
		_, err := p.Start(PageRunSpec{Program: "claude", Prompt: "x", Repo: c.Name, Ref: c.Ref})
		var bad errBadInput
		if want := wire.RepoOK(&c); !errors.As(err, &bad) || err.Error() != want.Error() {
			t.Errorf("%+v: err=%v, want %v", c, err, want)
		}
	}
	for _, s := range []PageRunSpec{
		{Program: "claude", Prompt: "x", Ref: "main"},
		{Program: "claude", Prompt: "x", From: "elsewhere"},
	} {
		if _, err := p.Start(s); err == nil {
			t.Errorf("%+v: no error", s)
		}
	}
	if _, err := os.Stat(p.WorkRoot); !os.IsNotExist(err) {
		t.Fatalf("the work root was made: %v", err)
	}
}

func TestTaskContinue(t *testing.T) {
	r := &recorder{lines: [][]string{{"one", "two"}, {"three", "four"}}}
	p := pageRuns(t, r.run)
	startPage(t, p, PageRunSpec{Program: "claude", Agent: "a1", Task: "t1", Prompt: "do it", Repo: "octo/app", Ref: "v1"})
	ended(t, p, "t1")
	v := startPage(t, p, PageRunSpec{
		Task: "t1", Prompt: "Do more", Continue: true, From: "command",
		// These values come from the first run.
		Program: "codex", Agent: "a2", Repo: "octo/other", Ref: "v2",
	})
	if v.State != "running" || v.Runs != 2 || v.Program != "claude" || v.Agent != "a1" || v.Repo != "octo/app" || v.Ref != "v1" ||
		v.From != "command" || v.Prompt != "Do more" || v.ExitCode != nil || !v.Ended.IsZero() {
		t.Fatalf("view %+v", v)
	}
	ended(t, p, "t1")
	first, got := r.request(t, 0), r.request(t, 1)
	if want := []string{"-p", "--dangerously-skip-permissions", "--continue", "--", "Do more"}; !reflect.DeepEqual(got.Argv, want) {
		t.Fatalf("argv %q", got.Argv)
	}
	if got.Key != first.Key || got.Cwd != first.Cwd || !reflect.DeepEqual(got.Repo, first.Repo) || !reflect.DeepEqual(got.Env, first.Env) || got.Program != "claude" {
		t.Fatalf("request %+v, first %+v", got, first)
	}
	all, ok := p.GetAfter("t1", 0)
	want := []string{"one", "two", "--- Do more ---", "three", "four"}
	if !ok || all.Runs != 2 || all.FirstLine != 1 || all.Lines != 5 || !reflect.DeepEqual(all.Output, want) {
		t.Fatalf("view %+v", all)
	}
	if rest, _ := p.GetAfter("t1", 2); rest.FirstLine != 3 || rest.Lines != 5 || !reflect.DeepEqual(rest.Output, want[2:]) {
		t.Fatalf("view %+v", rest)
	}
	if none, _ := p.GetAfter("t1", 9); len(none.Output) != 0 || none.Lines != 5 {
		t.Fatalf("view %+v", none)
	}
}

// The line with no end of a run is a line of its own before the next run.
func TestTaskContinueAfterOpenLine(t *testing.T) {
	p := pageRuns(t, func(_ context.Context, body []byte, out io.Writer) (int, string, error) {
		saveSession(body)
		fmt.Fprint(out, "no end")
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	ended(t, p, "t1")
	startPage(t, p, PageRunSpec{Task: "t1", Prompt: "two\n lines", Continue: true})
	want := []string{"no end", "--- two lines ---", "no end"}
	if v := ended(t, p, "t1"); !reflect.DeepEqual(v.Output, want) || v.Lines != 3 {
		t.Fatalf("view %+v", v)
	}
}

// lines counts only the lines that are complete, so a caller that asks for the
// lines after it gets the whole line later.
func TestTaskOpenLine(t *testing.T) {
	written, release := make(chan struct{}), make(chan struct{})
	p := pageRuns(t, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		fmt.Fprint(out, "one\ntwo ")
		close(written)
		<-release
		fmt.Fprint(out, "words\n")
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	<-written
	v, _ := p.GetAfter("t1", 0)
	close(release)
	if v.Lines != 1 || !reflect.DeepEqual(v.Output, []string{"one", "two "}) {
		t.Fatalf("active %+v", v)
	}
	ended(t, p, "t1")
	if rest, _ := p.GetAfter("t1", v.Lines); rest.FirstLine != 2 || !reflect.DeepEqual(rest.Output, []string{"two words"}) {
		t.Fatalf("ended %+v", rest)
	}
}

// The program gets the prompt as it is. The broker keeps and shows it with no
// secret values.
func TestTaskRedactsThePrompt(t *testing.T) {
	const ghp = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	r := &recorder{}
	p := pageRuns(t, r.run)
	p.File = filepath.Join(t.TempDir(), "tasks.json")
	t.Cleanup(p.busy.Wait)
	v := startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "use " + ghp})
	if v.Prompt != "use [REDACTED]" {
		t.Fatalf("prompt %q", v.Prompt)
	}
	ended(t, p, "t1")
	startPage(t, p, PageRunSpec{Task: "t1", Prompt: "again " + ghp, Continue: true})
	v = ended(t, p, "t1")
	if v.Prompt != "again [REDACTED]" || !reflect.DeepEqual(v.Output, []string{"--- again [REDACTED] ---"}) {
		t.Fatalf("view %+v", v)
	}
	for i, want := range []string{"use " + ghp, "again " + ghp} {
		if argv := r.request(t, i).Argv; argv[len(argv)-1] != want {
			t.Errorf("argv %q", argv)
		}
	}
	savedTask(t, p.File, "t1")
	b, err := os.ReadFile(p.File)
	if err != nil || strings.Contains(string(b), "ghp_") {
		t.Fatalf("%v: %s", err, b)
	}
}

func TestTaskContinueBusy(t *testing.T) {
	r := &recorder{}
	release := make(chan struct{})
	p := pageRuns(t, func(ctx context.Context, body []byte, out io.Writer) (int, string, error) {
		exit, limit, err := r.run(ctx, body, out)
		if decodeRequest(t, body).Argv[2] == "--continue" {
			<-release
		}
		return exit, limit, err
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	ended(t, p, "t1")
	// Of many starts at the same time, one wins.
	errs := make(chan error, 8)
	for range cap(errs) {
		go func() {
			_, err := p.Start(PageRunSpec{Task: "t1", Prompt: "y", Continue: true})
			errs <- err
		}()
	}
	won := 0
	for range cap(errs) {
		err := <-errs
		var busy errBusy
		switch {
		case err == nil:
			won++
		case !errors.As(err, &busy):
			t.Errorf("err=%v", err)
		}
	}
	v, _ := p.Get("t1")
	// The run writes in the folder of the task: it must end before the test,
	// because the end of the test deletes the folder.
	close(release)
	ended(t, p, "t1")
	if won != 1 || v.Runs != 2 {
		t.Fatalf("%d starts won, runs %d", won, v.Runs)
	}
}

// A task with no session of Claude Code continues with a new conversation:
// "claude --continue" fails there. This is so for a task from before each task
// had its own folder, and for a task whose first run did not start.
func TestTaskContinueWithNoSession(t *testing.T) {
	var argv []string
	p := pageRuns(t, func(_ context.Context, body []byte, _ io.Writer) (int, string, error) {
		argv = decodeRequest(t, body).Argv
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	ended(t, p, "t1")
	startPage(t, p, PageRunSpec{Task: "t1", Prompt: "more", Continue: true})
	v := ended(t, p, "t1")
	if want := []string{"-p", "--dangerously-skip-permissions", "--", "more"}; !reflect.DeepEqual(argv, want) {
		t.Fatalf("argv %q", argv)
	}
	if want := []string{"--- more ---", "There is no earlier conversation of this task. This run starts a new one with the files of the task."}; !reflect.DeepEqual(v.Output, want) {
		t.Fatalf("output %q", v.Output)
	}
}

// Two tasks of the same agent have no folder in common.
func TestTasksShareNoFolder(t *testing.T) {
	r := &recorder{}
	p := pageRuns(t, r.run)
	seen := map[string]bool{}
	for i, task := range []string{"t1", "t2"} {
		startPage(t, p, PageRunSpec{Program: "claude", Agent: "a1", Task: task, Prompt: "x"})
		ended(t, p, task)
		rq := r.request(t, i)
		mounts, err := MountsFor(rq.Key, rq.Paths, p.WorkRoot, filepath.EvalSymlinks)
		must(t, err)
		for _, m := range mounts {
			if seen[m.SubPath] {
				t.Errorf("the two tasks have the folder %s", m.SubPath)
			}
			seen[m.SubPath] = true
		}
	}
	if len(seen) != 2 {
		t.Fatalf("folders %v", seen)
	}
}

func TestTaskContinueNoTask(t *testing.T) {
	p := pageRuns(t, nil)
	for _, task := range []string{"t1", ""} {
		if _, err := p.Start(PageRunSpec{Task: task, Prompt: "x", Continue: true}); !errors.Is(err, errNoTask) {
			t.Errorf("task %q: err=%v", task, err)
		}
	}
}

func TestTaskList(t *testing.T) {
	p := pageRuns(t, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		fmt.Fprint(out, "a\nb\n")
		return 0, "", nil
	})
	if got := p.List(); got == nil || len(got) != 0 {
		t.Fatalf("list %+v", got)
	}
	for _, task := range []string{"t1", "t2", "t3"} {
		startPage(t, p, PageRunSpec{Program: "claude", Task: task, Prompt: "x"})
		ended(t, p, task)
	}
	// A continue is a new start.
	startPage(t, p, PageRunSpec{Task: "t2", Prompt: "y", Continue: true})
	ended(t, p, "t2")
	var tasks []string
	for _, v := range p.List() {
		tasks = append(tasks, v.Task)
		if v.Output == nil || len(v.Output) != 0 || v.Lines < 2 {
			t.Errorf("view %+v", v)
		}
	}
	if !reflect.DeepEqual(tasks, []string{"t2", "t3", "t1"}) {
		t.Fatalf("tasks %q", tasks)
	}
}

func TestTaskStop(t *testing.T) {
	p := pageRuns(t, func(ctx context.Context, _ []byte, out io.Writer) (int, string, error) {
		fmt.Fprint(out, "works\n")
		<-ctx.Done()
		return 143, "", nil
	})
	if err := p.Stop("t1"); !errors.Is(err, errNoTask) {
		t.Fatalf("err=%v", err)
	}
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	if err := p.Stop("t1"); err != nil {
		t.Fatal(err)
	}
	v := ended(t, p, "t1")
	if v.State != "failed" || v.Error != "Stopped by the owner." || v.ExitCode != nil {
		t.Fatalf("view %+v", v)
	}
	if err := p.Stop("t1"); err != nil {
		t.Fatal(err)
	}
}

// Stop ends the program in the sandbox, as the button Stop run of the page
// does: the run API, the relay and execd are the real path here. The program
// does not end at SIGTERM, and the task stays active until it ended.
func TestTaskStopEndsTheProgram(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 8)}
	started, kill := make(chan struct{}), make(chan struct{})
	execd := fakeExecd(t, seen, func(c *ws.Conn) {
		close(started)
		for {
			_, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			seen.gotFrame <- string(b)
			if strings.Contains(string(b), "SIGKILL") {
				<-kill
				_ = c.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":137}`))
				return
			}
		}
	})
	fr := &fakeRuns{run: Run{ID: "r1", Endpoint: Endpoint{Addr: strings.TrimPrefix(execd.URL, "http://") + "/proxy/44772"}}, ended: make(chan string, 1)}
	a := &Admin{}
	s := NewServer(a.Watch(fr), testToken)
	s.KillWait = 100 * time.Millisecond
	a.Stop = s.StopRun
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	p := &PageRuns{BrokerURL: srv.URL, Token: testToken, WorkRoot: t.TempDir(), EndStream: a.StopRunsOf}

	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	<-started
	if err := p.Stop("t1"); err != nil {
		t.Fatal(err)
	}
	for got := ""; !strings.Contains(got, "SIGKILL"); {
		select {
		case got = <-seen.gotFrame:
		case <-time.After(5 * time.Second):
			t.Fatal("the program got no SIGKILL")
		}
	}
	// The program did not end yet, so no other run of the task can start.
	time.Sleep(300 * time.Millisecond)
	_, err := p.Start(PageRunSpec{Task: "t1", Prompt: "y", Continue: true})
	var busy errBusy
	if v, _ := p.Get("t1"); v.State != "running" || !errors.As(err, &busy) {
		t.Fatalf("state %q, err %v", v.State, err)
	}
	close(kill)
	if v := ended(t, p, "t1"); v.State != "failed" || v.Error != "Stopped by the owner." {
		t.Fatalf("view %+v", v)
	}
	select {
	case <-fr.ended:
	default:
		t.Fatal("the run of the broker did not end")
	}
}

// slowRuns is a broker that makes the sandbox until release closes.
type slowRuns struct {
	*fakeRuns
	posted, release chan struct{}
}

func (s slowRuns) StartRun(ctx context.Context, r wire.RunRequest) (Run, error) {
	close(s.posted)
	<-s.release
	return s.fakeRuns.StartRun(ctx, r)
}

// A stop while the broker makes the sandbox: the program does not start, and
// the broker has no run after it.
func TestTaskStopBeforeTheProgramStarts(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 8)}
	execd := fakeExecd(t, seen, func(*ws.Conn) {})
	fr := &fakeRuns{run: Run{ID: "r1", Endpoint: Endpoint{Addr: strings.TrimPrefix(execd.URL, "http://") + "/proxy/44772"}}, ended: make(chan string, 1)}
	slow := slowRuns{fr, make(chan struct{}), make(chan struct{})}
	a := &Admin{}
	s := NewServer(a.Watch(slow), testToken)
	a.Stop = s.StopRun
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	p := &PageRuns{BrokerURL: srv.URL, Token: testToken, WorkRoot: t.TempDir(), EndStream: a.StopRunsOf}

	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	<-slow.posted
	if v := p.List()[0]; v.Stopping {
		t.Fatalf("view %+v", v)
	}
	must(t, p.Stop("t1"))
	if v := p.List()[0]; !v.Stopping || v.State != "running" {
		t.Fatalf("view %+v", v)
	}
	close(slow.release)
	v := ended(t, p, "t1")
	if v.State != "failed" || v.Error != "Stopped by the owner." || v.Stopping {
		t.Fatalf("view %+v", v)
	}
	select {
	case id := <-fr.ended:
		if id != "r1" {
			t.Fatalf("ended %s", id)
		}
	default:
		t.Fatal("the run of the broker did not end")
	}
	seen.mu.Lock()
	defer seen.mu.Unlock()
	if seen.ptyBody != nil {
		t.Fatalf("the program started: %v", seen.ptyBody)
	}
	if a.StopRunsOf(key.Local("claude", "t1")) {
		t.Fatal("the page has the run")
	}
}

// A continue can start before the onboarding saw the end of the first run. The
// later run is not the result of the first run.
func TestOnboardingFirstRunContinuedBeforeTheLook(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.run = writeHello(f.a.PageRuns, "hello\n")
	must(t, f.s.StartFirstRun("claude"))
	f.s.mu.Lock()
	task := f.s.st.FirstRun.Run.Task
	f.s.mu.Unlock()
	ended(t, f.a.PageRuns, task)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.run = func(context.Context, []byte, io.Writer) (int, string, error) {
		<-release
		return 1, "", nil
	}
	startPage(t, f.a.PageRuns, PageRunSpec{Task: task, Prompt: "more", Continue: true})
	v := f.view()
	wantStep(t, v, "first_run", "done", "")
	if v.FirstRun.Runs != 1 || v.FirstRun.State != "done" || len(v.FirstRun.Output) != 60 || v.FirstRun.Output[59] != "line 59" {
		t.Fatalf("first run %+v", v.FirstRun)
	}
}

func TestTaskCodexHome(t *testing.T) {
	r := &recorder{}
	p := pageRuns(t, r.run)
	startPage(t, p, PageRunSpec{Program: "codex", Task: "t1", Prompt: "x", Repo: "octo/app"})
	ended(t, p, "t1")
	config := r.request(t, 0).Env["CODEX_HOME"]
	if config != filepath.Join(p.WorkRoot, "ws", "local", "t1", ".codex-home") {
		t.Fatalf("config %q", config)
	}
	if _, err := os.Stat(filepath.Join(config, "config.toml")); err != nil {
		t.Fatal(err)
	}
	day := filepath.Join(config, "sessions", "2026", "12", "26")
	must(t, os.MkdirAll(day, 0o700))
	must(t, os.WriteFile(filepath.Join(day, "rollout-1.jsonl"), nil, 0o600))
	startPage(t, p, PageRunSpec{Task: "t1", Prompt: "y", Continue: true})
	ended(t, p, "t1")
	want := []string{"exec", "resume", "--last", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--", "y"}
	if got := r.request(t, 1).Argv; !reflect.DeepEqual(got, want) {
		t.Fatalf("argv %q", got)
	}
}

// A continue of the task of the first run does not change the result of the
// first run.
func TestOnboardingFirstRunStaysAfterContinue(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.run = writeHello(f.a.PageRuns, "hello\n")
	must(t, f.s.StartFirstRun("claude"))
	v := f.firstRunEnd()
	task := v.FirstRun.Task
	if len(v.FirstRun.Output) != 60 {
		t.Fatalf("%d lines", len(v.FirstRun.Output))
	}
	f.run = func(context.Context, []byte, io.Writer) (int, string, error) { return 1, "", nil }
	startPage(t, f.a.PageRuns, PageRunSpec{Task: task, Prompt: "more", Continue: true})
	ended(t, f.a.PageRuns, task)
	v = f.view()
	wantStep(t, v, "first_run", "done", "")
	if v.FirstRun.Runs != 1 || len(v.FirstRun.Output) != 50 || v.FirstRun.FirstLine != 11 {
		t.Fatalf("first run %+v", v.FirstRun)
	}
}

// With no RunFunc, the run goes to the run API of the broker.
func TestPageRunUsesTheRunAPI(t *testing.T) {
	up := ws.Upgrader{Subprotocols: []string{wire.Subprotocol}}
	for _, c := range []struct {
		name, limit429, limitFrame string
		exit                       int
		state, errText             string
		hasExit                    bool
	}{
		{name: "done", state: "done", hasExit: true},
		{name: "limit at the start", limit429: `{"code":"LIMIT","program":"claude","until":"2026-12-22T07:21:00Z","reason":"The 5-hour limit is used."}`,
			state: "failed", errText: "The program is at its usage limit until 2026-12-22 07:21 UTC: The 5-hour limit is used."},
		{name: "limit in the run", limitFrame: "weekly limit", exit: 1,
			state: "failed", errText: "The program is at its usage limit: weekly limit.", hasExit: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/runs", func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-GC-Token") != "secret" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if c.limit429 != "" {
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(c.limit429))
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"run_id":"r1"}`))
			})
			mux.HandleFunc("GET /v1/runs/r1/stream", func(w http.ResponseWriter, r *http.Request) {
				conn, err := up.Upgrade(w, r)
				if err != nil {
					return
				}
				defer conn.Close()
				_ = conn.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, "out\n"...))
				_ = conn.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stderr}, "err\n"...))
				if c.limitFrame != "" {
					_ = conn.WriteMessage(ws.TextMessage, textFrame(wire.TextFrame{Type: "limit", Error: c.limitFrame}))
				}
				code := c.exit
				_ = conn.WriteMessage(ws.TextMessage, textFrame(wire.TextFrame{Type: "exit", ExitCode: &code}))
				// Wait for the client to close, so that it reads all frames.
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()
			p := &PageRuns{BrokerURL: srv.URL, Token: "secret", WorkRoot: t.TempDir()}
			startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
			v := ended(t, p, "t1")
			if v.State != c.state || v.Error != c.errText || (v.ExitCode != nil) != c.hasExit {
				t.Fatalf("view %+v", v)
			}
			if c.limit429 == "" && !reflect.DeepEqual(v.Output, []string{"out", "err"}) {
				t.Fatalf("output %q", v.Output)
			}
		})
	}
}

func TestWorkFile(t *testing.T) {
	p := pageRuns(t, nil)
	work := filepath.Join(p.WorkRoot, "ws", "local", "t1")
	if err := os.MkdirAll(filepath.Join(work, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "hello.txt"), []byte("Hello, crew\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(p.WorkRoot, "ws", "local", "x")
	if err := os.WriteFile(outside, []byte("no"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A program in the sandbox can make a link to a file of the broker.
	if err := os.Symlink(outside, filepath.Join(work, "link")); err != nil {
		t.Fatal(err)
	}
	if size, ok := p.WorkFile("t1", "hello.txt"); !ok || size != 12 {
		t.Errorf("hello.txt: %d %v", size, ok)
	}
	if text := p.WorkLine("t1", "hello.txt"); text != "Hello, crew" {
		t.Errorf("hello.txt: %q", text)
	}
	// A pipe has no end: the broker does not wait for it.
	if err := syscall.Mkfifo(filepath.Join(work, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if text := p.WorkLine("t1", "pipe"); text != "" {
		t.Errorf("pipe: %q", text)
	}
	if err := os.WriteFile(filepath.Join(work, "long"), bytes.Repeat([]byte("ä"), 9000), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCountInString(p.WorkLine("t1", "long")); n != workLineMax+1 {
		t.Errorf("long: %d characters", n)
	}
	for _, c := range [][2]string{
		{"t1", "../x"}, {"t1", ".."}, {"t1", "."}, {"t1", ""}, {"t1", "sub"}, {"t1", "link"},
		{"t1", "none"}, {"..", "hello.txt"}, {"../local/t1", "hello.txt"}, {"", "x"},
	} {
		if size, ok := p.WorkFile(c[0], c[1]); ok || size != 0 {
			t.Errorf("WorkFile(%q, %q) = %d %v", c[0], c[1], size, ok)
		}
		if text := p.WorkLine(c[0], c[1]); text != "" {
			t.Errorf("WorkLine(%q, %q) = %q", c[0], c[1], text)
		}
	}
}

// The run env has the tokens of the program and of GitHub, so the output can
// have them. The page must not show them.
func TestPageRunRedactsTheOutput(t *testing.T) {
	const (
		oauth = "sk-ant-oat01-abcdefghijklmnopqrstuvwxyz012345"
		ghp   = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
		pat   = "github_pat_11ABCDEFG0abcdefghij_klmnopqrstuvwxyz"
		sk    = "sk-proj-abcdefghijklmnopqrstuvwxyz"
		jwt   = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2lnbmF0dXJl"
	)
	p := pageRuns(t, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		fmt.Fprintf(out, "CLAUDE_CODE_OAUTH_TOKEN=%s\n", oauth)
		fmt.Fprintf(out, "the key is %s here\n", oauth)
		fmt.Fprintf(out, "git uses %s now\n", ghp)
		fmt.Fprintf(out, "a %s b %s c %s d\n", pat, sk, jwt)
		fmt.Fprintf(out, `{"v":"x\n%s\n%s"}`+"\n", ghp, sk)
		fmt.Fprint(out, "a task-list-of-the-whole-team-today stays\n")
		// The token is in two parts, and the line has no end.
		fmt.Fprintf(out, "last %s", ghp[:20])
		fmt.Fprintf(out, "%s end", ghp[20:])
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	got := ended(t, p, "t1").Output
	want := []string{
		"CLAUDE_CODE_OAUTH_TOKEN=[REDACTED]",
		"the key is [REDACTED] here",
		"git uses [REDACTED] now",
		"a [REDACTED] b [REDACTED] c [REDACTED] d",
		`{"v":"x\n[REDACTED]\n[REDACTED]"}`,
		"a task-list-of-the-whole-team-today stays",
		"last [REDACTED] end",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("output\n got %q\nwant %q", got, want)
	}
}

// A line is redacted before it is cut, and the cut of a very long line leaves
// no part of a token.
func TestPageRunRedactsBeforeTheCut(t *testing.T) {
	ghp := "ghp_" + strings.Repeat("Q", 36)
	// The spaces of the second line. They are few, so the end of its kept
	// bytes is before the place of the cut after the redaction.
	var pad int
	p := pageRuns(t, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		// The token is across the place of the cut.
		fmt.Fprintf(out, "%s%s\n", strings.Repeat(". ", pageLineMax/2-5), ghp)
		// Many tokens become short text, so the end of the kept bytes comes
		// into view. The last token there is not whole.
		long := strings.Repeat("sk-ant-"+strings.Repeat("a", 1010)+" ", pagePartMax>>10)
		pad = pagePartMax - len(long) - len("sk-proj-ZZZZ")
		long += strings.Repeat(" ", pad) + "sk-proj-" + strings.Repeat("Z", 40)
		fmt.Fprintf(out, "%s\n", long)
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	got := ended(t, p, "t1").Output
	if len(got) != 2 {
		t.Fatalf("output %q", got)
	}
	for _, l := range got {
		if strings.Contains(l, "ghp_") || strings.Contains(l, "sk-") || utf8.RuneCountInString(l) > pageLineMax {
			t.Errorf("line %q", l)
		}
	}
	if want := strings.Repeat("[REDACTED] ", pagePartMax>>10) + strings.Repeat(" ", pad) + "…"; got[1] != want {
		t.Errorf("line\n got %q\nwant %q", got[1], want)
	}
}

// While a run is active, the end of the line with no end can be the start of a
// token.
func TestPageRunHoldsBackTheOpenWord(t *testing.T) {
	written, release := make(chan struct{}), make(chan struct{})
	p := pageRuns(t, func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		fmt.Fprint(out, "the value is eyJhbGciOiJSUzI1NiJ9.eyJzdWIi")
		close(written)
		<-release
		return 0, "", nil
	})
	startPage(t, p, PageRunSpec{Program: "claude", Task: "t1", Prompt: "x"})
	<-written
	v, _ := p.Get("t1")
	close(release)
	if !reflect.DeepEqual(v.Output, []string{"the value is "}) {
		t.Fatalf("active: %q", v.Output)
	}
	if v = ended(t, p, "t1"); !reflect.DeepEqual(v.Output, []string{"the value is eyJhbGciOiJSUzI1NiJ9.eyJzdWIi"}) {
		t.Fatalf("ended: %q", v.Output)
	}
}
