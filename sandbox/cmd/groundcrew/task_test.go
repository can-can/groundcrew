package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// answer is one answer of the fake task API.
type answer struct {
	status int // 0: 200, or 201 for a POST of a task
	body   string
	// drop closes the connection with no answer.
	drop bool
}

// taskAPI is a fake of the task routes of the broker. Each route has a list of
// answers; the last one repeats.
type taskAPI struct {
	srv     *httptest.Server
	mu      sync.Mutex
	answers map[string][]answer
	calls   []string // "METHOD path?query"
	bodies  []string // the bodies of the POST requests
	tokens  []string
	// seen runs before the answer to a request.
	seen func(call string)
}

func newTaskAPI(t *testing.T, answers map[string][]answer) *taskAPI {
	a := &taskAPI{answers: answers}
	a.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		a.mu.Lock()
		a.calls = append(a.calls, r.Method+" "+r.URL.RequestURI())
		a.tokens = append(a.tokens, r.Header.Get("X-GC-Token"))
		if r.Method == http.MethodPost {
			a.bodies = append(a.bodies, string(body))
		}
		route := r.Method + " " + r.URL.Path
		list := a.answers[route]
		var ans answer
		switch {
		case len(list) == 0:
			ans = answer{status: http.StatusTeapot, body: `{"error":"no answer for this route"}`}
		default:
			ans = list[0]
			if len(list) > 1 {
				a.answers[route] = list[1:]
			}
		}
		seen := a.seen
		a.mu.Unlock()
		if seen != nil {
			seen(route)
		}
		if ans.drop {
			panic(http.ErrAbortHandler)
		}
		if ans.status == 0 {
			ans.status = http.StatusOK
			if route == "POST /v1/tasks" {
				ans.status = http.StatusCreated
			}
		}
		w.WriteHeader(ans.status)
		_, _ = io.WriteString(w, ans.body)
	}))
	// With a connection that is used again, the client of Go sends a GET a second
	// time by itself when the connection closes.
	a.srv.Config.SetKeepAlivesEnabled(false)
	a.srv.Start()
	t.Cleanup(a.srv.Close)
	return a
}

func (a *taskAPI) count(prefix string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, c := range a.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// taskAnswer gives the JSON of a task t1 with these values in addition.
func taskAnswer(state string, extra map[string]any) answer {
	v := map[string]any{"task": "t1", "program": "claude", "repo": "", "state": state,
		"seconds": 5, "exit_code": nil, "error": "", "output": []string{}, "first_line": 1, "lines": 0}
	for k, x := range extra {
		v[k] = x
	}
	b, _ := json.Marshal(v)
	return answer{body: string(b)}
}

// lines are the values of an answer with complete lines from the line first.
func lines(first int, out ...string) map[string]any {
	return map[string]any{"output": out, "first_line": first, "lines": first + len(out) - 1}
}

func with(m map[string]any, k string, v any) map[string]any {
	m[k] = v
	return m
}

const (
	postTask = "POST /v1/tasks"
	getTask  = "GET /v1/tasks/t1"
	stopTask = "POST /v1/tasks/t1/stop"
)

// followAPI is a fake that takes a new task and then gives these answers.
func followAPI(t *testing.T, gets ...answer) *taskAPI {
	return newTaskAPI(t, map[string][]answer{postTask: {taskAnswer("running", nil)}, getTask: gets})
}

// run runs the command against the fake.
func (a *taskAPI) run(t *testing.T, args ...string) (code int, out, errOut string) {
	t.Helper()
	env, _ := setup(t, a.srv.URL)
	var o, e bytes.Buffer
	code = Main(args, env, &o, &e, make(chan os.Signal))
	return code, o.String(), e.String()
}

func TestRunFollowsTheTask(t *testing.T) {
	a := followAPI(t,
		taskAnswer("running", lines(1, "one", "two")),
		taskAnswer("done", with(lines(3, "three"), "exit_code", 0)))
	code, out, errOut := a.run(t, "run", "fix", "the", "bug")
	if code != 0 || out != "one\ntwo\nthree\n" || errOut != "task t1\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	want := []string{postTask, getTask + "?after=0", getTask + "?after=2"}
	if strings.Join(a.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls %q, want %q", a.calls, want)
	}
	if want := `{"program":"claude","prompt":"fix the bug"}`; a.bodies[0] != want {
		t.Fatalf("body %s, want %s", a.bodies[0], want)
	}
	if a.tokens[0] != "secret" {
		t.Fatalf("token %q", a.tokens[0])
	}
}

func TestRunWaitsOneSecondBetweenReads(t *testing.T) {
	a := followAPI(t, taskAnswer("running", nil), taskAnswer("running", nil), taskAnswer("done", nil))
	env, waits := setup(t, a.srv.URL)
	var out, errb bytes.Buffer
	if code := Main([]string{"run", "x"}, env, &out, &errb, make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if w := waits(); len(w) != 2 || w[0] != time.Second || w[1] != time.Second {
		t.Fatalf("waits=%v", w)
	}
}

func TestRunExitCodeOfTheTask(t *testing.T) {
	for _, c := range []struct {
		name string
		end  map[string]any
		code int
		err  string
	}{
		{"exit code", map[string]any{"exit_code": 3}, 3, ""},
		{"no exit code", map[string]any{"error": "The broker stopped."}, 1, "groundcrew: The broker stopped.\n"},
		{"usage limit with the exit code 0", map[string]any{"exit_code": 0, "error": "At its usage limit."}, 1, "groundcrew: At its usage limit.\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, _, errOut := followAPI(t, taskAnswer("failed", c.end)).run(t, "run", "x")
			if code != c.code || errOut != "task t1\n"+c.err {
				t.Fatalf("code=%d err=%q", code, errOut)
			}
		})
	}
}

func TestRunContinue(t *testing.T) {
	a := newTaskAPI(t, map[string][]answer{
		postTask: {taskAnswer("running", lines(1, "old", "--- more ---"))},
		getTask: {
			taskAnswer("done", lines(1, "old")),
			taskAnswer("done", lines(2, "--- more ---", "new")),
		},
	})
	code, out, errOut := a.run(t, "run", "--task", "t1", "more")
	// The lines of the earlier runs are not printed again.
	if code != 0 || out != "--- more ---\nnew\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if len(a.bodies) != 1 || !strings.Contains(a.bodies[0], `"task":"t1"`) || !strings.Contains(a.bodies[0], `"continue":true`) {
		t.Fatalf("bodies %q", a.bodies)
	}
	if want := getTask + "?after=1"; a.calls[2] != want {
		t.Fatalf("calls %q", a.calls)
	}
}

func TestRunContinueUnknownTask(t *testing.T) {
	no := answer{status: 404, body: `{"error":"there is no task with this ID"}`}
	a := newTaskAPI(t, map[string][]answer{postTask: {no}, getTask: {no}})
	code, _, errOut := a.run(t, "run", "--task", "t1", "more")
	if code != exitUsage || errOut != "groundcrew: there is no task with this ID\n" {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
}

func TestRunRepoFlags(t *testing.T) {
	a := followAPI(t, taskAnswer("done", nil))
	if code, _, errOut := a.run(t, "run", "--program", "codex", "--repo", "octo/app", "--ref", "main", "x"); code != 0 {
		t.Fatalf("code=%d err=%q", code, errOut)
	}
	want := `{"program":"codex","prompt":"x","repo":"octo/app","ref":"main"}`
	if a.bodies[0] != want {
		t.Fatalf("body %s, want %s", a.bodies[0], want)
	}
}

func TestRunRefused(t *testing.T) {
	for _, status := range []int{400, 409} {
		a := newTaskAPI(t, map[string][]answer{postTask: {{status: status, body: `{"error":"Connect Claude Code on the Setup page first."}`}}})
		code, out, errOut := a.run(t, "run", "x")
		if code != exitUsage || out != "" || errOut != "groundcrew: Connect Claude Code on the Setup page first.\n" {
			t.Fatalf("%d: code=%d out=%q err=%q", status, code, out, errOut)
		}
		if a.count("GET") != 0 {
			t.Fatalf("calls %q", a.calls)
		}
	}
}

func TestRunBrokerFaultAtTheStart(t *testing.T) {
	for name, ans := range map[string]answer{
		"status 500": {status: 500, body: `{"error":"make the folder: no space"}`},
		"no answer":  {drop: true},
	} {
		t.Run(name, func(t *testing.T) {
			a := newTaskAPI(t, map[string][]answer{postTask: {ans}})
			code, _, errOut := a.run(t, "run", "x")
			// A second request could start the task two times.
			if code != exitFailure || a.count("POST") != 1 || !strings.HasPrefix(errOut, "groundcrew: ") ||
				!strings.HasSuffix(errOut, ". The task can have started. Look with: groundcrew status\n") {
				t.Fatalf("code=%d calls=%q err=%q", code, a.calls, errOut)
			}
		})
	}
}

func TestRunLostLines(t *testing.T) {
	a := followAPI(t,
		taskAnswer("running", lines(1, "1", "2", "3")),
		taskAnswer("done", with(lines(10, "10"), "exit_code", 0)))
	code, out, errOut := a.run(t, "run", "x")
	if code != 0 || out != "1\n2\n3\n10\n" || errOut != "task t1\n[... 6 lines are not shown ...]\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestRunLineWithNoEnd(t *testing.T) {
	a := followAPI(t,
		taskAnswer("running", map[string]any{"output": []string{"one", "tw"}, "first_line": 1, "lines": 1}),
		taskAnswer("running", map[string]any{"output": []string{"two"}, "first_line": 2, "lines": 1}),
		// The task ended: the last line is printed also when it has no end.
		taskAnswer("done", map[string]any{"output": []string{"two", "end"}, "first_line": 2, "lines": 2}))
	code, out, errOut := a.run(t, "run", "x")
	if code != 0 || out != "one\ntwo\nend\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestRunRepeatedAnswers(t *testing.T) {
	same := taskAnswer("running", lines(1, "one", "two"))
	late := taskAnswer("running", lines(8, "eight"))
	a := followAPI(t, same, same, late, late, taskAnswer("done", lines(8, "eight")))
	code, out, errOut := a.run(t, "run", "x")
	if code != 0 || out != "one\ntwo\neight\n" || strings.Count(errOut, "not shown") != 1 {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestRunNoFollow(t *testing.T) {
	a := followAPI(t)
	code, out, errOut := a.run(t, "run", "--no-follow", "x")
	if code != 0 || out != "" || errOut != "task t1\n" || a.count("") != 1 {
		t.Fatalf("code=%d out=%q err=%q calls=%q", code, out, errOut, a.calls)
	}
}

func TestRunSignalStopsTheTask(t *testing.T) {
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM} {
		a := newTaskAPI(t, map[string][]answer{
			postTask: {taskAnswer("running", nil)},
			getTask:  {taskAnswer("running", nil)},
			stopTask: {{status: 204}},
		})
		sigs := make(chan os.Signal, 1)
		a.seen = func(route string) {
			if route == getTask {
				sigs <- sig
			}
		}
		env, _ := setup(t, a.srv.URL)
		// The wait does not end by itself.
		after = func(time.Duration) <-chan time.Time { return nil }
		var out, errb bytes.Buffer
		if code := Main([]string{"run", "x"}, env, &out, &errb, sigs); code != 130 {
			t.Fatalf("%v: code=%d err=%q", sig, code, errb.String())
		}
		if a.count(stopTask) != 1 || !strings.Contains(errb.String(), "task t1 stops\n") {
			t.Fatalf("calls=%q err=%q", a.calls, errb.String())
		}
	}
}

func TestFollow(t *testing.T) {
	for _, c := range []struct {
		args  []string
		first string
	}{{[]string{"follow", "t1"}, "?after=0"}, {[]string{"follow", "t1", "2"}, "?after=2"}} {
		a := newTaskAPI(t, map[string][]answer{getTask: {taskAnswer("failed", with(lines(3, "three"), "exit_code", 4))}})
		code, out, _ := a.run(t, c.args...)
		if code != 4 || !strings.HasSuffix(out, "three\n") || a.calls[0] != getTask+c.first {
			t.Errorf("%q: code=%d out=%q calls=%q", c.args, code, out, a.calls)
		}
	}
}

// Ctrl-C ends only the display.
func TestFollowSignalKeepsTheTask(t *testing.T) {
	a := newTaskAPI(t, map[string][]answer{getTask: {taskAnswer("running", nil)}})
	sigs := make(chan os.Signal, 1)
	a.seen = func(string) { sigs <- syscall.SIGINT }
	env, _ := setup(t, a.srv.URL)
	after = func(time.Duration) <-chan time.Time { return nil }
	var out, errb bytes.Buffer
	if code := Main([]string{"follow", "t1"}, env, &out, &errb, sigs); code != 130 || a.count(stopTask) != 0 {
		t.Fatalf("code=%d calls=%q err=%q", code, a.calls, errb.String())
	}
}

func TestFollowUnknownTask(t *testing.T) {
	a := newTaskAPI(t, map[string][]answer{"GET /v1/tasks/no": {{status: 404, body: `{"error":"there is no task with this ID"}`}}})
	for _, id := range []string{"no", "a/b"} {
		if code, _, errOut := a.run(t, "follow", id); code != exitUsage || !strings.Contains(errOut, "there is no task with this ID") {
			t.Errorf("%q: code=%d err=%q", id, code, errOut)
		}
	}
	if a.count("") != 1 {
		t.Fatalf("calls %q", a.calls)
	}
}

// clock makes each wait move the time of the command. The function that it
// gives moves the time, too.
func clock() (advance func(time.Duration) time.Time) {
	var mu sync.Mutex
	at := fixed
	advance = func(d time.Duration) time.Time {
		mu.Lock()
		defer mu.Unlock()
		at = at.Add(d)
		return at
	}
	now = func() time.Time { return advance(0) }
	after = func(d time.Duration) <-chan time.Time {
		ch := make(chan time.Time, 1)
		ch <- advance(d)
		return ch
	}
	return advance
}

func TestRunShortConnectionFault(t *testing.T) {
	drop, bad := answer{drop: true}, answer{status: 502, body: "bad gateway"}
	a := followAPI(t,
		taskAnswer("running", lines(1, "one")),
		drop, bad, drop,
		taskAnswer("running", lines(2, "two")),
		drop,
		taskAnswer("done", lines(3, "three")))
	env, _ := setup(t, a.srv.URL)
	clock()
	var out, errb bytes.Buffer
	code := Main([]string{"run", "x"}, env, &out, &errb, make(chan os.Signal))
	if code != 0 || out.String() != "one\ntwo\nthree\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	// One line for each fault.
	if n := strings.Count(errb.String(), "tries again for 60 seconds"); n != 2 {
		t.Fatalf("%d lines in %q", n, errb.String())
	}
}

func TestRunLongConnectionFault(t *testing.T) {
	a := followAPI(t, answer{drop: true})
	env, _ := setup(t, a.srv.URL)
	clock()
	var out, errb bytes.Buffer
	code := Main([]string{"run", "x"}, env, &out, &errb, make(chan os.Signal))
	if code != 3 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if d := now().Sub(fixed); d != time.Minute {
		t.Fatalf("the command tried for %v", d)
	}
	want := "groundcrew: no answer from the broker for 60 seconds. The task can still run. To see it again: groundcrew status t1\n"
	if !strings.HasSuffix(errb.String(), want) || strings.Count(errb.String(), "tries again") != 1 {
		t.Fatalf("err=%q", errb.String())
	}
}

// The 60 seconds of a fault include the time of the first request that failed.
func TestRunFaultStartsWithTheFirstFailedRequest(t *testing.T) {
	a := followAPI(t, answer{drop: true})
	env, _ := setup(t, a.srv.URL)
	advance := clock()
	var once sync.Once
	a.seen = func(route string) {
		if route == getTask {
			once.Do(func() { advance(30 * time.Second) })
		}
	}
	var out, errb bytes.Buffer
	if code := Main([]string{"run", "x"}, env, &out, &errb, make(chan os.Signal)); code != 3 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if d := now().Sub(fixed); d != time.Minute {
		t.Fatalf("the command tried for %v", d)
	}
}

// An answer that a second try does not change ends the command at once.
func TestRunTaskGoneWhileItFollows(t *testing.T) {
	for status, want := range map[int]int{404: exitUsage, 401: exitFailure} {
		a := followAPI(t, answer{status: status, body: `{"error":"a text"}`})
		code, _, errOut := a.run(t, "run", "x")
		if code != want || a.count("GET") != 1 || !strings.Contains(errOut, "a text") {
			t.Fatalf("%d: code=%d calls=%q err=%q", status, code, a.calls, errOut)
		}
	}
}

func TestSignalBeforeThePost(t *testing.T) {
	for _, args := range [][]string{{"run", "x"}, {"run", "--task", "t1", "x"}} {
		a := followAPI(t, taskAnswer("done", nil))
		env, _ := setup(t, a.srv.URL)
		sigs := make(chan os.Signal, 1)
		sigs <- syscall.SIGINT
		var out, errb bytes.Buffer
		if code := Main(args, env, &out, &errb, sigs); code != 130 {
			t.Fatalf("%q: code=%d err=%q", args, code, errb.String())
		}
		if a.count("") != 0 {
			t.Fatalf("%q: calls %q", args, a.calls)
		}
	}
}

// Ctrl-C ends each command at once, also when the broker does not answer.
func TestSignalEndsARequest(t *testing.T) {
	const started = "The task can have started. Look with: groundcrew status"
	for _, c := range []struct {
		args    []string
		hang    string // the route with no answer
		started bool   // the broker can have started a task
	}{
		{[]string{"run", "x"}, postTask, true},
		{[]string{"run", "--no-follow", "x"}, postTask, true},
		{[]string{"run", "--task", "t1", "x"}, getTask, false},
		{[]string{"status"}, "GET /v1/tasks", false},
		{[]string{"status", "t1"}, getTask, false},
		{[]string{"stop", "t1"}, stopTask, false},
		{[]string{"report-client"}, "POST /v1/client", false},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			a := newTaskAPI(t, nil)
			sigs := make(chan os.Signal, 1)
			release := make(chan struct{})
			// Before the server closes: it waits for its handlers.
			t.Cleanup(func() { close(release) })
			a.seen = func(route string) {
				if route == c.hang {
					sigs <- syscall.SIGINT
					<-release
				}
			}
			env, _ := setup(t, a.srv.URL)
			done := make(chan int, 1)
			var out, errb bytes.Buffer
			go func() { done <- Main(c.args, env, &out, &errb, sigs) }()
			select {
			case code := <-done:
				if code != 130 || a.count("") != 1 || strings.Contains(errb.String(), started) != c.started {
					t.Fatalf("code=%d calls=%q err=%q", code, a.calls, errb.String())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the command did not end")
			}
		})
	}
}

func TestRunSignalAndTheStopFails(t *testing.T) {
	a := newTaskAPI(t, map[string][]answer{
		postTask: {taskAnswer("running", nil)},
		getTask:  {taskAnswer("running", nil)},
		stopTask: {{status: 500, body: `{"error":"a fault"}`}},
	})
	sigs := make(chan os.Signal, 1)
	a.seen = func(route string) {
		if route == getTask {
			sigs <- syscall.SIGINT
		}
	}
	env, _ := setup(t, a.srv.URL)
	after = func(time.Duration) <-chan time.Time { return nil }
	var out, errb bytes.Buffer
	code := Main([]string{"run", "x"}, env, &out, &errb, sigs)
	want := "groundcrew: the task t1 did not get the stop: a fault. Stop it with: groundcrew stop t1\n"
	if code != 130 || !strings.HasSuffix(errb.String(), want) {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
}

func TestDirectFlagRule(t *testing.T) {
	a := newTaskAPI(t, nil)
	for _, args := range [][]string{
		{"run", "--model", "x", "p"},
		{"run", "--agent", "dev", "p"},
		{"run", "--no-wait", "p"},
	} {
		code, _, errOut := a.run(t, args...)
		if code != exitUsage || errOut != "This flag needs --direct.\n" {
			t.Errorf("%q: code=%d err=%q", args, code, errOut)
		}
	}
	// The direct form has no repository, and it always follows.
	for _, args := range [][]string{
		{"run", "--direct", "--repo", "octo/app", "p"},
		{"run", "--direct", "--ref", "main", "p"},
		{"run", "--direct", "--no-follow", "p"},
	} {
		code, _, errOut := a.run(t, args...)
		if code != exitUsage || !strings.Contains(errOut, "does not go with --direct") {
			t.Errorf("%q: code=%d err=%q", args, code, errOut)
		}
	}
	if a.count("") != 0 {
		t.Fatalf("calls %q", a.calls)
	}
}

func TestStatus(t *testing.T) {
	var out []string
	for i := 1; i <= 25; i++ {
		out = append(out, "line "+string(rune('a'+i-1)))
	}
	a := newTaskAPI(t, map[string][]answer{
		getTask: {taskAnswer("done", with(lines(1, out...), "repo", "octo/app"))},
		"GET /v1/tasks": {{body: `{"tasks":[
			{"task":"t2","state":"running","program":"codex","repo":"","seconds":7},
			{"task":"t1","state":"done","program":"claude","repo":"octo/app","seconds":5}]}`}},
	})
	code, got, errOut := a.run(t, "status", "t1")
	want := "t1 done claude octo/app 5 s\n" + strings.Join(out[5:], "\n") + "\n"
	if code != 0 || got != want || errOut != "" {
		t.Fatalf("code=%d out=%q err=%q", code, got, errOut)
	}
	code, got, errOut = a.run(t, "status")
	want = "t2 running codex - 7 s\nt1 done claude octo/app 5 s\n"
	if code != 0 || got != want || errOut != "" {
		t.Fatalf("code=%d out=%q err=%q", code, got, errOut)
	}
}

func TestStatusNoTasks(t *testing.T) {
	a := newTaskAPI(t, map[string][]answer{"GET /v1/tasks": {{body: `{"tasks":[]}`}}})
	code, out, errOut := a.run(t, "status")
	if code != 0 || out != "" || errOut != "There are no tasks.\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestStatusFailedTaskShowsTheError(t *testing.T) {
	a := newTaskAPI(t, map[string][]answer{getTask: {taskAnswer("failed", map[string]any{"error": "The broker stopped."})}})
	code, out, errOut := a.run(t, "status", "t1")
	if code != 0 || out != "t1 failed claude - 5 s\n" || errOut != "groundcrew: The broker stopped.\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
}

func TestStop(t *testing.T) {
	a := newTaskAPI(t, map[string][]answer{
		stopTask:                 {{status: 204}},
		"POST /v1/tasks/no/stop": {{status: 404, body: `{"error":"there is no task with this ID"}`}},
	})
	code, out, errOut := a.run(t, "stop", "t1")
	if code != 0 || out != "" || errOut != "task t1 stops\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	// A text that is not a task ID makes no request.
	for _, id := range []string{"no", "..", "a/b"} {
		code, _, errOut = a.run(t, "stop", id)
		if code != exitUsage || errOut != "groundcrew: there is no task with this ID\n" {
			t.Errorf("%q: code=%d err=%q", id, code, errOut)
		}
	}
	if a.count("") != 2 {
		t.Fatalf("calls %q", a.calls)
	}
}

func TestReportClient(t *testing.T) {
	a := newTaskAPI(t, map[string][]answer{"POST /v1/client": {{status: 204}}})
	code, out, errOut := a.run(t, "report-client", "--cli", "abc1234", "--skill", "", "--skill-current", "1")
	if code != 0 || out != "" || errOut != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errOut)
	}
	if want := `{"cli":"abc1234","skill":"","skill_current":"1"}`; a.bodies[0] != want {
		t.Fatalf("body %s, want %s", a.bodies[0], want)
	}
}

func TestTaskCommandUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"run"},
		{"run", "--program", "grok", "x"},
		{"status", "a", "b"},
		{"stop"},
		{"follow"},
		{"follow", "t1", "x"},
		{"follow", "t1", "-1"},
		{"follow", "t1", "1", "2"},
		{"report-client", "--nope"},
		{"report-client", "more"},
	} {
		var out, errb bytes.Buffer
		if code := Main(args, map[string]string{}, &out, &errb, make(chan os.Signal)); code != exitUsage {
			t.Errorf("%q: code=%d err=%q", args, code, errb.String())
		}
	}
}

func TestHelpListsTheCommands(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Main([]string{"help"}, nil, &out, &errb, make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d", code)
	}
	for _, s := range []string{"groundcrew run", "--direct", "--repo", "--no-follow", "groundcrew status", "groundcrew follow", "groundcrew stop", "groundcrew report-client",
		"the task continues after Ctrl-C"} {
		if !strings.Contains(errb.String(), s) {
			t.Errorf("no %q in the help", s)
		}
	}
}

func TestBrokerAddressInTheBrokerContainer(t *testing.T) {
	old := brokerTokenFile
	t.Cleanup(func() { brokerTokenFile = old })
	brokerTokenFile = filepath.Join(t.TempDir(), "broker_token")
	if got := taskBrokerURL(map[string]string{}); got != "http://broker:8090" {
		t.Fatalf("with no token file: %q", got)
	}
	if err := os.WriteFile(brokerTokenFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := taskBrokerURL(map[string]string{}); got != "http://127.0.0.1:8090" {
		t.Fatalf("with the token file: %q", got)
	}
	if got := taskBrokerURL(map[string]string{"BROKER_URL": "http://x:1"}); got != "http://x:1" {
		t.Fatalf("with BROKER_URL: %q", got)
	}
}
