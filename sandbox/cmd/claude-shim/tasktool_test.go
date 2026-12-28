package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

const (
	ttToken = "mat_0123456789abcdef0123456789abcdef01234567"
	ttBrief = "Rules of the owner.\n\n<!-- BEGIN MULTICA-RUNTIME (auto-managed; do not edit) -->\n" +
		"# Multica Agent Runtime\n\nYou are a coding agent in the Multica platform.\n\n" +
		"### Workflow\n\n**Every issue turn runs the same workflow.** Read it with `multica issue get`.\n" +
		"<!-- END MULTICA-RUNTIME -->\n"
)

// ttWorld is an adapter and a broker for the shim.
type ttWorld struct {
	t   *testing.T
	env map[string]string
	dir string

	mu       sync.Mutex
	adapter  []int // the next status of the PUT; none: 200
	on       bool  // the answer of the adapter
	oldBroke bool  // the broker does not know task_tool
	skills   []string
	lose     func() // the broker starts again before the stream is open, one time
	puts     []map[string]string
	runs     []wire.RunRequest
	bodies   []string
	calls    []string // the order of all that happened
	stdin    string
	file     string // CLAUDE.md when the program started
}

func newTTWorld(t *testing.T) *ttWorld {
	w := &ttWorld{t: t, dir: t.TempDir(), on: true}
	if err := os.WriteFile(filepath.Join(w.dir, "CLAUDE.md"), []byte(ttBrief), 0o644); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	note := func(s string) { w.mu.Lock(); defer w.mu.Unlock(); w.calls = append(w.calls, s) }
	mux.HandleFunc("PUT /v1/multica/runs/{id}", func(rw http.ResponseWriter, r *http.Request) {
		note("put " + r.PathValue("id") + " " + r.Header.Get("X-GC-Token"))
		w.mu.Lock()
		defer w.mu.Unlock()
		if len(w.adapter) > 0 {
			code := w.adapter[0]
			w.adapter = w.adapter[1:]
			http.Error(rw, "no", code)
			return
		}
		var in map[string]string
		_ = json.NewDecoder(r.Body).Decode(&in)
		w.puts = append(w.puts, in)
		_ = json.NewEncoder(rw).Encode(map[string]bool{"task_tool": w.on})
	})
	mux.HandleFunc("DELETE /v1/multica/runs/{id}", func(rw http.ResponseWriter, r *http.Request) {
		note("forget " + r.PathValue("id"))
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/runs", func(rw http.ResponseWriter, r *http.Request) {
		note("run")
		b, _ := io.ReadAll(r.Body)
		w.mu.Lock()
		defer w.mu.Unlock()
		var in wire.RunRequest
		_ = json.Unmarshal(b, &in)
		w.runs, w.bodies = append(w.runs, in), append(w.bodies, string(b))
		rw.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(rw).Encode(map[string]any{"run_id": "r1", "task_tool": in.TaskTool && !w.oldBroke, "skills": w.skills})
	})
	mux.HandleFunc("DELETE /v1/runs/{id}", func(rw http.ResponseWriter, r *http.Request) {
		note("release " + r.PathValue("id"))
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /v1/runs/r1/stream", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		lose := w.lose
		w.lose = nil
		w.mu.Unlock()
		if lose != nil {
			lose()
			http.Error(rw, "unknown run", http.StatusNotFound)
			return
		}
		note("start")
		c, err := (&ws.Upgrader{Subprotocols: []string{wire.Subprotocol}}).Upgrade(rw, r)
		if err != nil {
			return
		}
		defer c.Close()
		b, _ := os.ReadFile(filepath.Join(w.dir, "CLAUDE.md"))
		w.mu.Lock()
		w.file = string(b)
		w.mu.Unlock()
		for {
			mt, b, err := c.ReadMessage()
			if err != nil || mt == ws.TextMessage {
				break
			}
			w.mu.Lock()
			w.stdin += string(b[1:])
			w.mu.Unlock()
		}
		_ = c.WriteMessage(ws.TextMessage, exitFrame(0))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	w.env = env(t, srv.URL)
	w.env["GC_ADAPTER_URL"] = srv.URL + "/"
	w.env["MULTICA_TOKEN"] = ttToken
	w.env["MULTICA_AGENT_NAME"] = "Ada"
	w.env["MULTICA_CLI_PATH"] = "/usr/local/bin/multica"
	w.env["DAEMON_ID_FILE"] = "/run/secrets/multica_daemon_id"
	w.env["CODEX_HOME"] = "/opt/multica-codex"
	w.env["GH_CONFIG_DIR"] = "/work/ws/.multica-shims/empty-gh-config"
	w.env["MY_KEY"] = "x"
	w.env["MY_URL"] = "https://multica.example"
	m := filepath.Join(w.dir, markerRel)
	if err := os.MkdirAll(filepath.Dir(m), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m, []byte(`{"managed_by":"`+markerName+`","agent_id":"ag","issue_id":"iss-1"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	oldWait, oldPause := adapterWait, adapterPause
	adapterWait, adapterPause = 300*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { adapterWait, adapterPause = oldWait, oldPause })
	return w
}

const ttStdin = `{"type":"user","text":"Read it with multica issue get iss-1 --output json now"}` + "\n"

func (w *ttWorld) run(prog string, args ...string) (code int, stderr string) {
	w.t.Helper()
	var out, errb bytes.Buffer
	code = RunProgram(prog, strings.NewReader(ttStdin), &out, &errb, w.env, args, w.dir, make(chan os.Signal))
	w.mu.Lock()
	defer w.mu.Unlock()
	return code, errb.String()
}

func TestTaskToolRun(t *testing.T) {
	w := newTTWorld(t)
	code, errb := w.run(wire.ProgramClaude, "-p")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errb)
	}
	if got, want := strings.Join(w.calls, ", "), "put t1 secret, run, start, forget t1"; got != want {
		t.Errorf("the order: %s\nwant       %s", got, want)
	}
	if p := w.puts[0]; p["token"] != ttToken || p["workspace_id"] != "ws" || p["agent_id"] != "ag" || p["kind"] != "issue" || p["task_id"] != "iss-1" {
		t.Errorf("the adapter got %v", p)
	}
	// Nothing of Multica gets to the broker: no token, no variable, no address.
	r := w.runs[0]
	if !r.TaskTool || r.ExternalRunID != "t1" || r.AgentName != "Ada" || r.Env["MY_KEY"] != "x" || r.Env["MY_URL"] != "https://multica.example" || r.Env["CLAUDE_CONFIG_DIR"] == "" {
		t.Errorf("the request: %+v", r)
	}
	if r.Env["CODEX_HOME"] != "" || r.Env["GH_CONFIG_DIR"] != "" {
		t.Errorf("the sandbox gets a folder of the daemon: %v", r.Env)
	}
	if strings.Contains(w.bodies[0], ttToken) || strings.Contains(w.bodies[0], "MULTICA_") || strings.Contains(w.bodies[0], "GC_ADAPTER_URL") || strings.Contains(w.bodies[0], "DAEMON_ID_FILE") {
		t.Errorf("the request has something of Multica: %s", w.bodies[0])
	}
	if !strings.Contains(w.file, "# Your task") || !strings.Contains(w.file, "Rules of the owner.") || strings.Contains(w.file, "`multica issue get`") {
		t.Errorf("CLAUDE.md at the start of the program:\n%s", w.file)
	}
	if !strings.Contains(w.stdin, "gc-task show iss-1 now") {
		t.Errorf("the input: %s", w.stdin)
	}
	// This Multica has fewer sections than the known one: the run goes on, with a line for the log.
	if !strings.Contains(errb, "the instructions of Multica changed: ") {
		t.Errorf("stderr: %q", errb)
	}
}

// Each of these runs is as with an adapter that has no gc-task.
// The broker gets the folder for the skills, and the instructions name the skills that
// it put there.
func TestSkillsOfTheBroker(t *testing.T) {
	w := newTTWorld(t)
	w.skills = []string{"usage", "connector"}
	if code, stderr := w.run("claude", "-p"); code != 0 {
		t.Fatalf("%d %s", code, stderr)
	}
	if got, want := w.runs[0].SkillsDir, filepath.Join(w.dir, ".claude/skills"); got != want {
		t.Errorf("folder %q, want %q", got, want)
	}
	if !strings.Contains(w.file, "skills for your tools (discovered automatically): usage, connector.\n") {
		t.Errorf("the instructions do not name the skills:\n%s", w.file)
	}
}

func TestTaskToolOff(t *testing.T) {
	for name, c := range map[string]struct {
		prepare func(*ttWorld)
		calls   string
		stderr  string
	}{
		"the switch is off":        {func(w *ttWorld) { w.on = false }, "put t1 secret, run, start", ""},
		"an old adapter":           {func(w *ttWorld) { w.adapter = []int{404} }, "put t1 secret, run, start", ""},
		"the adapter refuses":      {func(w *ttWorld) { w.adapter = []int{400} }, "put t1 secret, run, start", "HTTP 400: no"},
		"no adapter in the daemon": {func(w *ttWorld) { delete(w.env, "GC_ADAPTER_URL") }, "run, start", ""},
		"an autopilot": {func(w *ttWorld) {
			_ = os.Remove(filepath.Join(w.dir, markerRel))
			w.env["MULTICA_AUTOPILOT_RUN_ID"] = "auto-1"
		}, "run, start", ""},
		"an old broker": {func(w *ttWorld) { w.oldBroke = true }, "put t1 secret, run, release r1, run, start, forget t1", ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := newTTWorld(t)
			c.prepare(w)
			code, errb := w.run(wire.ProgramClaude, "-p", "multica issue get iss-1")
			if code != 0 || !strings.Contains(errb, c.stderr) || c.stderr == "" && errb != "" {
				t.Fatalf("code %d: %q", code, errb)
			}
			if got := strings.Join(w.calls, ", "); got != c.calls {
				t.Errorf("the order: %s\nwant       %s", got, c.calls)
			}
			last := w.runs[len(w.runs)-1]
			if last.TaskTool || last.Env["MULTICA_TOKEN"] != ttToken || last.Argv[1] != "multica issue get iss-1" || strings.Contains(w.bodies[len(w.bodies)-1], "task_tool") {
				t.Errorf("the request: %s", w.bodies[len(w.bodies)-1])
			}
			if w.file != ttBrief || w.stdin != ttStdin {
				t.Errorf("a text changed:\n%s\n%s", w.file, w.stdin)
			}
		})
	}
}

func TestTaskToolWaitsForTheAdapter(t *testing.T) {
	w := newTTWorld(t)
	w.adapter = []int{503, 502}
	if code, errb := w.run(wire.ProgramClaude, "-p"); code != 0 || !w.runs[0].TaskTool || len(w.puts) != 1 {
		t.Fatalf("code %d: %s %v", code, errb, w.calls)
	}

	// The adapter does not come back: the run goes on without gc-task.
	w = newTTWorld(t)
	w.env["GC_ADAPTER_URL"] = "http://127.0.0.1:1"
	if code, errb := w.run(wire.ProgramClaude, "-p"); code != 0 || w.runs[0].TaskTool || !strings.Contains(errb, "the adapter does not take the run") {
		t.Fatalf("code %d: %s", code, errb)
	}

	// The answers of the adapter do not come, but it can have the token: the shim tells it
	// at the end of the run that the run ended.
	w = newTTWorld(t)
	w.adapter = slices.Repeat([]int{502}, 10000)
	if code, _ := w.run(wire.ProgramClaude, "-p"); code != 0 || w.runs[0].TaskTool || w.calls[len(w.calls)-1] != "forget t1" {
		t.Fatalf("code %d: %v", code, w.calls[len(w.calls)-3:])
	}

	// Multica cancels the task during the wait.
	w = newTTWorld(t)
	w.env["GC_ADAPTER_URL"] = "http://127.0.0.1:1"
	sigs := make(chan os.Signal, 1)
	sigs <- syscall.SIGTERM
	var out, errb bytes.Buffer
	if code := RunProgram(wire.ProgramClaude, strings.NewReader(""), &out, &errb, w.env, nil, w.dir, sigs); code != 1 || len(w.runs) != 0 {
		t.Fatalf("code %d runs %d: %s", code, len(w.runs), errb.String())
	}
}

// The prompt of agy is an argument. Its hook runs multica, so it goes away.
func TestTaskToolRunOfAgy(t *testing.T) {
	w := newTTWorld(t)
	delete(w.env, "CLAUDE_CONFIG_DIR")
	useWorkPrefix(t, filepath.Dir(w.dir))
	w.env["MULTICA_TASK_CONFIG_ROOT"] = w.dir
	hooks := filepath.Join(w.dir, ".agents", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(hooks), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooks, []byte(`{"multica":{"PreInvocation":[{"type":"command","command":"multica __multica_antigravity_hook"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, errb := w.run(wire.ProgramAgy, "-p", "Read it with `multica issue get iss-1 --output json`."); code != 0 {
		t.Fatalf("code %d: %s", code, errb)
	}
	if got := w.runs[0].Argv[1]; got != "Read it with `gc-task show iss-1`." {
		t.Errorf("the prompt: %s", got)
	}
	if _, err := os.Stat(hooks); !os.IsNotExist(err) {
		t.Errorf("the hook of Multica is there: %v", err)
	}
}

// The files cannot change: the program must not start with the texts of Multica in a
// sandbox that has no multica.
func TestTaskToolBadFolder(t *testing.T) {
	w := newTTWorld(t)
	file := filepath.Join(w.dir, "CLAUDE.md")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", file); err != nil {
		t.Fatal(err)
	}
	code, errb := w.run(wire.ProgramClaude, "-p")
	if code != 1 || !strings.Contains(errb, "change the instructions of Multica") {
		t.Fatalf("code %d: %s", code, errb)
	}
	if got, want := strings.Join(w.calls, ", "), "put t1 secret, run, release r1, forget t1"; got != want {
		t.Errorf("the order: %s\nwant       %s", got, want)
	}
}

// The broker starts again after its answer: the client starts the run a second time.
func TestTaskToolBrokerStartsAgain(t *testing.T) {
	for name, c := range map[string]struct {
		old, then bool // an old broker, before and after
		code      int
		calls     string
		tool      bool
	}{
		"the same version":       {false, false, 0, "put t1 secret, run, run, start, forget t1", true},
		"an old version":         {true, true, 0, "put t1 secret, run, release r1, run, run, release r1, run, start, forget t1", false},
		"an update":              {true, false, 0, "put t1 secret, run, release r1, run, run, release r1, run, start, forget t1", false},
		"back to an old version": {false, true, 1, "put t1 secret, run, run, release r1, forget t1", true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newTTWorld(t)
			w.oldBroke = c.old
			w.lose = func() { w.mu.Lock(); defer w.mu.Unlock(); w.oldBroke = c.then }
			code, errb := w.run(wire.ProgramClaude, "-p")
			if code != c.code {
				t.Fatalf("code %d: %s", code, errb)
			}
			if got := strings.Join(w.calls, ", "); got != c.calls {
				t.Errorf("the order: %s\nwant       %s", got, c.calls)
			}
			last := w.runs[len(w.runs)-1]
			if last.TaskTool != c.tool || (last.Env["MULTICA_TOKEN"] == "") != c.tool {
				t.Errorf("the request: %+v", last)
			}
			if c.code == 0 && strings.Contains(w.stdin, "gc-task show") != c.tool {
				t.Errorf("the input: %s", w.stdin)
			}
		})
	}
}
