package main

import (
	"bytes"
	"encoding/json"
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

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/localrun"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// step is the answer of the fake broker to one POST /v1/runs.
type step struct {
	// status429 is the JSON body of a 429 answer. Empty: the run starts.
	status429 string
	// frames are the frames of the stream of the run.
	frames func(c *ws.Conn)
}

type fakeBroker struct {
	srv   *httptest.Server
	mu    sync.Mutex
	reqs  []wire.RunRequest
	token string
	steps []step
}

func newBroker(t *testing.T, steps ...step) *fakeBroker {
	fb := &fakeBroker{steps: steps}
	up := ws.Upgrader{Subprotocols: []string{wire.Subprotocol}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/runs", func(w http.ResponseWriter, r *http.Request) {
		var req wire.RunRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		fb.mu.Lock()
		n := len(fb.reqs)
		fb.reqs = append(fb.reqs, req)
		fb.token = r.Header.Get("X-GC-Token")
		fb.mu.Unlock()
		if n >= len(fb.steps) {
			http.Error(w, "no more steps", http.StatusInternalServerError)
			return
		}
		if b := fb.steps[n].status429; b != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(b))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"run_id": "r" + string(rune('0'+n))})
	})
	mux.HandleFunc("GET /v1/runs/{id}/stream", func(w http.ResponseWriter, r *http.Request) {
		n := int(r.PathValue("id")[1] - '0')
		c, err := up.Upgrade(w, r)
		if err != nil {
			return
		}
		defer c.Close()
		fb.steps[n].frames(c)
		// Wait for the client to close, so that it reads all frames.
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	})
	fb.srv = httptest.NewServer(mux)
	t.Cleanup(fb.srv.Close)
	return fb
}

func (fb *fakeBroker) requests() []wire.RunRequest {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	return append([]wire.RunRequest(nil), fb.reqs...)
}

func text(c *ws.Conn, f wire.TextFrame) {
	b, _ := json.Marshal(f)
	_ = c.WriteMessage(ws.TextMessage, b)
}

func exit(c *ws.Conn, code int) { text(c, wire.TextFrame{Type: "exit", ExitCode: &code}) }

func output(c *ws.Conn, stream byte, s string) {
	_ = c.WriteMessage(ws.BinaryMessage, append([]byte{stream}, s...))
}

// fixed is the time of the tests.
var fixed = time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)

// setup points the command at a temporary work root and a fake clock. It
// returns the env of the command and a function that gives the waits that
// the command made.
func setup(t *testing.T, url string) (map[string]string, func() []time.Duration) {
	dir := t.TempDir()
	tf := filepath.Join(dir, "tok")
	if err := os.WriteFile(tf, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var waits []time.Duration
	oldRoot, oldNow, oldAfter := workRoot, now, after
	workRoot = filepath.Join(dir, "work")
	now = func() time.Time { return fixed }
	after = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		waits = append(waits, d)
		mu.Unlock()
		ch := make(chan time.Time, 1)
		ch <- fixed.Add(d)
		return ch
	}
	t.Cleanup(func() { workRoot, now, after = oldRoot, oldNow, oldAfter })
	return map[string]string{"BROKER_URL": url, "GC_TOKEN_FILE": tf}, func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Duration(nil), waits...)
	}
}

func isDir(t *testing.T, p string) {
	t.Helper()
	if st, err := os.Stat(p); err != nil || !st.IsDir() {
		t.Fatalf("%s is not a folder: %v", p, err)
	}
}

func TestProgramArgv(t *testing.T) {
	for _, c := range []struct {
		program, model string
		cont           bool
		want           []string
	}{
		{"claude", "", false, []string{"-p", "--dangerously-skip-permissions", "--", "do it"}},
		{"claude", "sonnet", false, []string{"-p", "--dangerously-skip-permissions", "--model", "sonnet", "--", "do it"}},
		{"claude", "sonnet", true, []string{"-p", "--dangerously-skip-permissions", "--continue", "--model", "sonnet", "--", "Continue the task."}},
		{"codex", "", false, []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--", "do it"}},
		{"codex", "gpt-5", false, []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--model", "gpt-5", "--", "do it"}},
		{"codex", "", true, []string{"exec", "resume", "--last", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--", "Continue the task."}},
	} {
		if got := programArgv(c.program, c.model, prompt(c.cont), c.cont); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s model=%q cont=%v: got %q, want %q", c.program, c.model, c.cont, got, c.want)
		}
	}
}

func TestNormalRunClaude(t *testing.T) {
	fb := newBroker(t, step{frames: func(c *ws.Conn) {
		output(c, wire.Stdout, "the result\n")
		output(c, wire.Stderr, "a warning\n")
		exit(c, 3)
	}})
	env, waits := setup(t, fb.srv.URL)
	var out, errb bytes.Buffer
	code := Main([]string{"run", "--direct", "--task", "t1", "--model", "sonnet", "fix", "the", "bug"}, env, &out, &errb, make(chan os.Signal))
	if code != 3 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if out.String() != "the result\n" || !strings.Contains(errb.String(), "a warning\n") {
		t.Fatalf("out=%q err=%q", out.String(), errb.String())
	}
	reqs := fb.requests()
	if len(reqs) != 1 || len(waits()) != 0 {
		t.Fatalf("requests=%d waits=%v", len(reqs), waits())
	}
	work := filepath.Join(workRoot, "ws", "local", "t1")
	config := filepath.Join(workRoot, "claude", "claude")
	want := wire.RunRequest{
		Key:     key.Local("claude", "t1"),
		Argv:    []string{"-p", "--dangerously-skip-permissions", "--model", "sonnet", "--", "fix the bug"},
		Env:     map[string]string{"CLAUDE_CONFIG_DIR": config},
		Cwd:     work,
		Paths:   []string{work, config},
		Program: "claude",
	}
	if !reflect.DeepEqual(reqs[0], want) {
		t.Fatalf("request\n got %+v\nwant %+v", reqs[0], want)
	}
	if fb.token != "secret" {
		t.Fatalf("token=%q", fb.token)
	}
	isDir(t, work)
	isDir(t, config)
}

func TestNormalRunCodex(t *testing.T) {
	fb := newBroker(t, step{frames: func(c *ws.Conn) { exit(c, 0) }})
	env, _ := setup(t, fb.srv.URL)
	var out, errb bytes.Buffer
	code := Main([]string{"run", "--direct", "--program", "codex", "--agent", "dev", "--task", "t2", "hello"}, env, &out, &errb, make(chan os.Signal))
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	work := filepath.Join(workRoot, "ws", "local", "t2")
	config := filepath.Join(work, ".codex-home")
	want := wire.RunRequest{
		Key:     key.Local("dev", "t2"),
		Argv:    []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--", "hello"},
		Env:     map[string]string{"CODEX_HOME": config},
		Cwd:     work,
		Paths:   []string{work, config},
		Program: "codex",
	}
	if got := fb.requests()[0]; !reflect.DeepEqual(got, want) {
		t.Fatalf("request\n got %+v\nwant %+v", got, want)
	}
	isDir(t, work)
	isDir(t, config)
	if _, err := os.Stat(filepath.Join(config, "config.toml")); err != nil {
		t.Fatalf("the Codex config: %v", err)
	}
}

func TestNewTaskIDWhenNoTaskFlag(t *testing.T) {
	fb := newBroker(t, step{frames: func(c *ws.Conn) { exit(c, 0) }})
	env, _ := setup(t, fb.srv.URL)
	var out, errb bytes.Buffer
	if code := Main([]string{"run", "--direct", "hello"}, env, &out, &errb, make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	req := fb.requests()[0]
	id := req.Key.TaskID
	if len(id) != 12 || req.Key.Validate() != nil {
		t.Fatalf("task id %q", id)
	}
	if req.Cwd != filepath.Join(workRoot, "ws", "local", id) || !strings.Contains(errb.String(), "task "+id) {
		t.Fatalf("cwd=%q err=%q", req.Cwd, errb.String())
	}
}

func Test429ThenSuccess(t *testing.T) {
	fb := newBroker(t,
		step{status429: `{"code":"LIMIT","program":"claude","until":"2026-12-14T07:21:00Z","reason":"The 5-hour limit is used.","error":"x"}`},
		step{frames: func(c *ws.Conn) { output(c, wire.Stdout, "done\n"); exit(c, 0) }},
	)
	env, waits := setup(t, fb.srv.URL)
	var out, errb bytes.Buffer
	code := Main([]string{"run", "--direct", "--task", "t1", "do it"}, env, &out, &errb, make(chan os.Signal))
	if code != 0 || out.String() != "done\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	line := "claude is at its usage limit until 07:21 UTC: The 5-hour limit is used. The task waits and runs again then.\n"
	if !strings.Contains(errb.String(), line) {
		t.Fatalf("err=%q", errb.String())
	}
	if w := waits(); len(w) != 1 || w[0] != 81*time.Minute+limitMargin {
		t.Fatalf("waits=%v", w)
	}
	reqs := fb.requests()
	if len(reqs) != 2 || !reflect.DeepEqual(reqs[0], reqs[1]) {
		t.Fatalf("the second request must be the same as the first: %+v", reqs)
	}
}

func TestLimitFrameThenContinue(t *testing.T) {
	for _, program := range []string{"claude", "codex"} {
		t.Run(program, func(t *testing.T) {
			fb := newBroker(t,
				step{frames: func(c *ws.Conn) {
					output(c, wire.Stdout, "part 1\n")
					// No end time: the wait is the default.
					text(c, wire.TextFrame{Type: "limit", Error: "weekly limit"})
					exit(c, 1)
				}},
				// A limit at the start of the continue run keeps the continue argv.
				step{status429: `{"code":"LIMIT","program":"x","until":"2026-12-15T01:00:00Z","reason":""}`},
				step{frames: func(c *ws.Conn) { output(c, wire.Stdout, "part 2\n"); exit(c, 0) }},
			)
			env, waits := setup(t, fb.srv.URL)
			var out, errb bytes.Buffer
			code := Main([]string{"run", "--direct", "--program", program, "--task", "t1", "do it"}, env, &out, &errb, make(chan os.Signal))
			if code != 0 || out.String() != "part 1\npart 2\n" {
				t.Fatalf("code=%d out=%q err=%q", code, out.String(), errb.String())
			}
			for _, line := range []string{
				program + " is at its usage limit: weekly limit. The task waits 15 minutes and runs again then.\n",
				program + " is at its usage limit until 2026-12-15 01:00 UTC. The task waits and runs again then.\n",
			} {
				if !strings.Contains(errb.String(), line) {
					t.Fatalf("no line %q in %q", line, errb.String())
				}
			}
			if w := waits(); len(w) != 2 || w[0] != limitDefaultWait || w[1] != 19*time.Hour+limitMargin {
				t.Fatalf("waits=%v", w)
			}
			reqs := fb.requests()
			if len(reqs) != 3 {
				t.Fatalf("requests=%d", len(reqs))
			}
			if !reflect.DeepEqual(reqs[0].Argv, programArgv(program, "", "do it", false)) {
				t.Fatalf("first argv %q", reqs[0].Argv)
			}
			for _, r := range reqs[1:] {
				if !reflect.DeepEqual(r.Argv, programArgv(program, "", localrun.ContinuePrompt, true)) {
					t.Fatalf("continue argv %q", r.Argv)
				}
				if r.Key != reqs[0].Key || r.Cwd != reqs[0].Cwd {
					t.Fatalf("the continue run must use the same key and work folder: %+v", r)
				}
			}
		})
	}
}

func TestLimitInThePastWaitsTheDefault(t *testing.T) {
	fb := newBroker(t,
		step{status429: `{"code":"LIMIT","program":"claude","until":"2026-12-14T05:00:00Z","reason":"r"}`},
		step{frames: func(c *ws.Conn) { exit(c, 0) }},
	)
	env, waits := setup(t, fb.srv.URL)
	var out, errb bytes.Buffer
	if code := Main([]string{"run", "--direct", "x"}, env, &out, &errb, make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if w := waits(); len(w) != 1 || w[0] != limitDefaultWait {
		t.Fatalf("waits=%v", w)
	}
}

// The time of the broker is not a reset time when the provider gave none.
func TestLimitLineWithNoResetTime(t *testing.T) {
	for name, st := range map[string]step{
		"429": {status429: `{"code":"LIMIT","program":"claude","until":"2026-12-14T07:21:00Z","reason":"used","guess":true}`},
		"frame": {frames: func(c *ws.Conn) {
			text(c, wire.TextFrame{Type: "limit", Data: "2026-12-14T07:21:00Z", Error: "used", Guess: true})
			exit(c, 1)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			fb := newBroker(t, st)
			env, _ := setup(t, fb.srv.URL)
			var out, errb bytes.Buffer
			Main([]string{"run", "--direct", "--no-wait", "--task", "t9", "do it"}, env, &out, &errb, make(chan os.Signal))
			if line := "claude is at its usage limit: used. Groundcrew permits runs again at 07:21 UTC. Run again later with --task t9.\n"; !strings.Contains(errb.String(), line) {
				t.Fatalf("err=%q", errb.String())
			}
		})
	}
}

func TestNoWait(t *testing.T) {
	for name, st := range map[string]step{
		"429": {status429: `{"code":"LIMIT","program":"claude","until":"2026-12-14T07:21:00Z","reason":"used"}`},
		"frame": {frames: func(c *ws.Conn) {
			text(c, wire.TextFrame{Type: "limit", Data: "2026-12-14T07:21:00Z", Error: "used"})
			exit(c, 1)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			fb := newBroker(t, st)
			env, waits := setup(t, fb.srv.URL)
			var out, errb bytes.Buffer
			code := Main([]string{"run", "--direct", "--no-wait", "--task", "t9", "do it"}, env, &out, &errb, make(chan os.Signal))
			if code != exitLimit {
				t.Fatalf("code=%d err=%q", code, errb.String())
			}
			line := "claude is at its usage limit until 07:21 UTC: used. Run again later with --task t9.\n"
			if !strings.Contains(errb.String(), line) {
				t.Fatalf("err=%q", errb.String())
			}
			if len(fb.requests()) != 1 || len(waits()) != 0 {
				t.Fatalf("requests=%d waits=%v", len(fb.requests()), waits())
			}
			// The broker must not show the task as one that waits.
			if !fb.requests()[0].NoWait {
				t.Fatal("the request does not say that the command does not wait")
			}
		})
	}
}

func TestSignalEndsTheWait(t *testing.T) {
	for sig, want := range map[os.Signal]int{syscall.SIGINT: 130, syscall.SIGTERM: 143} {
		fb := newBroker(t, step{status429: `{"code":"LIMIT","program":"claude","until":"2026-12-14T07:21:00Z","reason":"used"}`})
		env, _ := setup(t, fb.srv.URL)
		// The wait does not end by itself.
		after = func(time.Duration) <-chan time.Time { return nil }
		sigs := make(chan os.Signal, 1)
		sigs <- sig
		var out, errb bytes.Buffer
		if code := Main([]string{"run", "--direct", "do it"}, env, &out, &errb, sigs); code != want {
			t.Fatalf("%v: code=%d err=%q", sig, code, errb.String())
		}
		if len(fb.requests()) != 1 {
			t.Fatalf("requests=%d", len(fb.requests()))
		}
	}
}

// A 429 that is not a usage limit, and other broker errors, are failures.
func TestBrokerErrorIsAFailure(t *testing.T) {
	fb := newBroker(t, step{status429: `{"code":"OTHER"}`})
	env, waits := setup(t, fb.srv.URL)
	var out, errb bytes.Buffer
	if code := Main([]string{"run", "--direct", "do it"}, env, &out, &errb, make(chan os.Signal)); code != exitFailure {
		t.Fatalf("code=%d", code)
	}
	if !strings.Contains(errb.String(), "groundcrew: broker returned 429") || len(waits()) != 0 {
		t.Fatalf("err=%q waits=%v", errb.String(), waits())
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"start"},
		{"run"},
		{"run", "--program", "grok", "x"},
		{"run", "--nope", "x"},
	} {
		var out, errb bytes.Buffer
		if code := Main(args, map[string]string{}, &out, &errb, make(chan os.Signal)); code != exitUsage {
			t.Errorf("%q: code=%d", args, code)
		}
		if !strings.Contains(errb.String(), "Usage: groundcrew run") {
			t.Errorf("%q: err=%q", args, errb.String())
		}
	}
}

func TestInvalidNamesMakeNoFolderAndNoRequest(t *testing.T) {
	fb := newBroker(t)
	env, _ := setup(t, fb.srv.URL)
	for _, args := range [][]string{
		{"run", "--direct", "--task", "../x", "p"},
		{"run", "--direct", "--agent", "a/b", "p"},
	} {
		var out, errb bytes.Buffer
		if code := Main(args, env, &out, &errb, make(chan os.Signal)); code != exitFailure {
			t.Errorf("%q: code=%d err=%q", args, code, errb.String())
		}
	}
	if _, err := os.Stat(workRoot); !os.IsNotExist(err) {
		t.Fatalf("the work root was made: %v", err)
	}
	if len(fb.requests()) != 0 {
		t.Fatalf("requests=%d", len(fb.requests()))
	}
}

// prompt is the prompt of a first run or of a run after a usage limit.
func prompt(cont bool) string {
	if cont {
		return localrun.ContinuePrompt
	}
	return "do it"
}
