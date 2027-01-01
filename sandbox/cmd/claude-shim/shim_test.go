package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/ws"

	"github.com/can-can/groundcrew/sandbox/internal/runclient"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// madeDirs records the dirs Run asked mkdirAll for (tests have no /work).
var (
	madeMu   sync.Mutex
	madeDirs []string
)

func TestMain(m *testing.M) {
	mkdirAll = func(p string, mode os.FileMode) error {
		madeMu.Lock()
		defer madeMu.Unlock()
		madeDirs = append(madeDirs, p)
		return nil
	}
	// Their program is the test itself here.
	leaveStop = func(string) {}
	startGuard = func(string, map[string]string) *guard { return nil }
	os.Exit(m.Run())
}

func TestShimMakesClaudeConfigDir(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) { c.WriteMessage(ws.TextMessage, exitFrame(0)) })
	e := env(t, fb.srv.URL)
	e["CLAUDE_CONFIG_DIR"] = "/work/claude/new-agent/"
	madeMu.Lock()
	madeDirs = nil
	madeMu.Unlock()
	var out, errb bytes.Buffer
	pr, pw := io.Pipe()
	defer pw.Close()
	if code := Run(pr, &out, &errb, e, nil, "/w", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	madeMu.Lock()
	defer madeMu.Unlock()
	if len(madeDirs) != 1 || madeDirs[0] != "/work/claude/new-agent" {
		t.Fatalf("made %v", madeDirs)
	}
}

type fakeBroker struct {
	srv     *httptest.Server
	mu      sync.Mutex
	req     wire.RunRequest
	runBody []byte
	posts   int
	token   string
	// probes records POST /v1/probes: count, body, and the status to answer
	// (0 means 201 with a run id).
	probes      int
	probeBody   []byte
	probeStatus int
	done        chan struct{}
}

func newBroker(t *testing.T, handle func(c *ws.Conn)) *fakeBroker {
	fb := &fakeBroker{done: make(chan struct{})}
	up := ws.Upgrader{Subprotocols: []string{wire.Subprotocol}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/runs", func(w http.ResponseWriter, r *http.Request) {
		fb.mu.Lock()
		fb.posts++
		fb.token = r.Header.Get("X-GC-Token")
		fb.runBody, _ = io.ReadAll(r.Body)
		_ = json.Unmarshal(fb.runBody, &fb.req)
		fb.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"run_id": "r1"})
	})
	mux.HandleFunc("POST /v1/probes", func(w http.ResponseWriter, r *http.Request) {
		fb.mu.Lock()
		fb.probes++
		fb.token = r.Header.Get("X-GC-Token")
		fb.probeBody, _ = io.ReadAll(r.Body)
		st := fb.probeStatus
		fb.mu.Unlock()
		if st != 0 {
			http.Error(w, "nope", st)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]string{"run_id": "r1"})
	})
	mux.HandleFunc("GET /v1/runs/r1/stream", func(w http.ResponseWriter, r *http.Request) {
		c, err := up.Upgrade(w, r)
		if err != nil {
			return
		}
		defer c.Close()
		handle(c)
		close(fb.done)
	})
	fb.srv = httptest.NewServer(mux)
	t.Cleanup(fb.srv.Close)
	return fb
}

func exitFrame(code int) []byte {
	b, _ := json.Marshal(wire.TextFrame{Type: "exit", ExitCode: &code})
	return b
}

func env(t *testing.T, url string) map[string]string {
	tf := filepath.Join(t.TempDir(), "tok")
	os.WriteFile(tf, []byte("secret\n"), 0o600)
	return map[string]string{
		"BROKER_URL": url, "GC_TOKEN_FILE": tf,
		"MULTICA_WORKSPACE_ID": "ws", "MULTICA_AGENT_ID": "ag", "MULTICA_TASK_ID": "t1",
		"MULTICA_SERVER_URL": "http://x", "MULTICA_TOKEN": "tok", "PATH": "/bin",
		"CLAUDE_CONFIG_DIR": "/work/claude/ag1",
	}
}

func TestShimStreamsStdoutStderrAndExitCode(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {
		c.WriteMessage(ws.BinaryMessage, []byte{wire.Stdout, 'a'})
		c.WriteMessage(ws.BinaryMessage, []byte{wire.Stderr, 'b'})
		c.WriteMessage(ws.BinaryMessage, []byte{wire.Replay, 0, 0, 0, 0, 0, 0, 0, 0, 'z'})
		c.WriteMessage(ws.TextMessage, exitFrame(3))
		time.Sleep(50 * time.Millisecond)
	})
	var out, errb bytes.Buffer
	pr, _ := io.Pipe()
	code := Run(pr, &out, &errb, env(t, fb.srv.URL), []string{"-p"}, "/work/x", make(chan os.Signal))
	if code != 3 || out.String() != "a" || errb.String() != "b" {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	if fb.token != "secret" || fb.req.Argv[0] != "-p" || fb.req.Cwd != "/work/x" {
		t.Fatalf("req %+v tok %q", fb.req, fb.token)
	}
}

func TestShimSendsStdinThenStdinClose(t *testing.T) {
	got := make(chan []string, 1)
	fb := newBroker(t, func(c *ws.Conn) {
		var seq []string
		for {
			mt, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			if mt == ws.BinaryMessage {
				seq = append(seq, "b:"+string(b))
			} else {
				var f wire.TextFrame
				json.Unmarshal(b, &f)
				seq = append(seq, "t:"+f.Type)
				if f.Type == "stdin_close" {
					break
				}
			}
		}
		got <- seq
		c.WriteMessage(ws.TextMessage, exitFrame(0))
	})
	var out, errb bytes.Buffer
	code := Run(strings.NewReader("hi"), &out, &errb, env(t, fb.srv.URL), nil, "/w", make(chan os.Signal))
	if code != 0 {
		t.Fatal(code, errb.String())
	}
	seq := <-got
	if len(seq) != 2 || seq[0] != "b:\x00hi" || seq[1] != "t:stdin_close" {
		t.Fatalf("%q", seq)
	}
}

func TestShimLargeStdin(t *testing.T) {
	data := make([]byte, 2<<20)
	rand.Read(data)
	got := make(chan []byte, 1)
	fb := newBroker(t, func(c *ws.Conn) {
		var buf []byte
		for {
			mt, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			if mt == ws.BinaryMessage && b[0] == wire.Stdin {
				buf = append(buf, b[1:]...)
			} else if mt == ws.TextMessage {
				break
			}
		}
		got <- buf
		c.WriteMessage(ws.TextMessage, exitFrame(0))
	})
	var out, errb bytes.Buffer
	if code := Run(bytes.NewReader(data), &out, &errb, env(t, fb.srv.URL), nil, "/w", make(chan os.Signal)); code != 0 {
		t.Fatal(code, errb.String())
	}
	if !bytes.Equal(<-got, data) {
		t.Fatal("stdin mismatch")
	}
}

func TestShimForwardsSIGTERM(t *testing.T) {
	gotSig := make(chan string, 1)
	fb := newBroker(t, func(c *ws.Conn) {
		for {
			mt, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			if mt == ws.TextMessage {
				var f wire.TextFrame
				json.Unmarshal(b, &f)
				if f.Type == "signal" {
					gotSig <- string(b)
					return
				}
			}
		}
	})
	sigs := make(chan os.Signal, 1)
	pr, _ := io.Pipe()
	var out, errb bytes.Buffer
	codeC := make(chan int, 1)
	go func() { codeC <- Run(pr, &out, &errb, env(t, fb.srv.URL), nil, "/w", sigs) }()
	time.Sleep(200 * time.Millisecond)
	sigs <- syscall.SIGTERM
	if s := <-gotSig; s != `{"type":"signal","signal":"SIGTERM"}` {
		t.Fatal(s)
	}
	select {
	case c := <-codeC:
		if c != 143 {
			t.Fatal(c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout")
	}
}

// The broker restarts (some seconds with no listener). A run that starts in
// this time must wait for the broker and then run, and must start only once.
func TestShimWaitsForABrokerThatRestarts(t *testing.T) {
	oldWait, oldPause := runclient.BrokerWait, runclient.BrokerRetryPause
	runclient.BrokerWait, runclient.BrokerRetryPause = 10*time.Second, 20*time.Millisecond
	defer func() { runclient.BrokerWait, runclient.BrokerRetryPause = oldWait, oldPause }()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // nothing listens now

	fb := newBroker(t, func(c *ws.Conn) { _ = c.WriteMessage(ws.TextMessage, exitFrame(7)) })
	real := fb.srv.URL // the fake broker; a forwarder on addr comes up later
	go func() {
		time.Sleep(300 * time.Millisecond)
		l2, err := net.Listen("tcp", addr)
		if err != nil {
			t.Errorf("listen again: %v", err)
			return
		}
		t.Cleanup(func() { l2.Close() })
		for {
			c, err := l2.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				up, err := net.Dial("tcp", strings.TrimPrefix(real, "http://"))
				if err != nil {
					return
				}
				defer up.Close()
				go func() { _, _ = io.Copy(up, c) }()
				_, _ = io.Copy(c, up)
			}()
		}
	}()
	var out, errb bytes.Buffer
	start := time.Now()
	code := Run(strings.NewReader(""), &out, &errb, env(t, "http://"+addr), nil, "/w", make(chan os.Signal))
	fb.mu.Lock()
	posts := fb.posts
	fb.mu.Unlock()
	if code != 7 || posts != 1 || time.Since(start) < 250*time.Millisecond {
		t.Fatalf("code=%d posts=%d after %v err=%q", code, posts, time.Since(start), errb.String())
	}
}

// A signal ends the wait for the broker.
func TestShimStopsTheWaitOnASignal(t *testing.T) {
	oldWait := runclient.BrokerWait
	runclient.BrokerWait = time.Minute
	defer func() { runclient.BrokerWait = oldWait }()
	sigs := make(chan os.Signal, 1)
	sigs <- syscall.SIGTERM
	var out, errb bytes.Buffer
	start := time.Now()
	code := Run(strings.NewReader(""), &out, &errb, env(t, "http://127.0.0.1:1"), nil, "/w", sigs)
	if code == 0 || time.Since(start) > 5*time.Second {
		t.Fatalf("code=%d after %v", code, time.Since(start))
	}
}

func TestShimBrokerDown(t *testing.T) {
	oldWait, oldPause := runclient.BrokerWait, runclient.BrokerRetryPause
	runclient.BrokerWait, runclient.BrokerRetryPause = 200*time.Millisecond, 20*time.Millisecond
	defer func() { runclient.BrokerWait, runclient.BrokerRetryPause = oldWait, oldPause }()
	var out, errb bytes.Buffer
	pr, _ := io.Pipe()
	code := Run(pr, &out, &errb, env(t, "http://127.0.0.1:1"), nil, "/w", make(chan os.Signal))
	lines := strings.Split(strings.TrimRight(errb.String(), "\n"), "\n")
	if code != 1 || len(lines) != 1 || !strings.HasPrefix(lines[0], "claude-shim:") {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
}

func TestShimEnvFilter(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {
		c.WriteMessage(ws.TextMessage, exitFrame(0))
		time.Sleep(50 * time.Millisecond)
	})
	e := env(t, fb.srv.URL)
	e["MULTICA_TASK_CONFIG_ROOT"] = "/work/cfg"
	pr, _ := io.Pipe()
	var out, errb bytes.Buffer
	Run(pr, &out, &errb, e, nil, "/work/x", make(chan os.Signal))
	r := fb.req.Env
	if _, ok := r["MULTICA_SERVER_URL"]; ok {
		t.Fatal("server url leaked")
	}
	if _, ok := r["PATH"]; ok {
		t.Fatal("PATH leaked")
	}
	if r["MULTICA_TOKEN"] != "tok" || r["CLAUDE_CONFIG_DIR"] != "/work/claude/ag1" {
		t.Fatalf("%v", r)
	}
	want := map[string]bool{"/work/x": true, "/work/cfg": true, "/work/claude/ag1": true}
	if len(fb.req.Paths) != 3 {
		t.Fatalf("%v", fb.req.Paths)
	}
	for _, p := range fb.req.Paths {
		if !want[p] {
			t.Fatalf("%v", fb.req.Paths)
		}
	}
	if fb.req.Key.Kind != "task" {
		t.Fatalf("%+v", fb.req.Key)
	}
}

func TestShimRequiresClaudeConfigDir(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	for _, v := range []string{"", "/tmp/x", "/work/claude", "/work/claude/", "/work/claude/../x", "/work/claude2/a"} {
		e := env(t, fb.srv.URL)
		e["CLAUDE_CONFIG_DIR"] = v
		var out, errb bytes.Buffer
		pr, _ := io.Pipe()
		code := Run(pr, &out, &errb, e, nil, "/w", make(chan os.Signal))
		want := "claude-shim: CLAUDE_CONFIG_DIR must be under /work/claude/ (set it in the agent custom env)\n"
		if code != 1 || errb.String() != want {
			t.Fatalf("%q: code=%d err=%q", v, code, errb.String())
		}
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

func TestShimRejectsInvalidKey(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	e := env(t, fb.srv.URL)
	e["MULTICA_TASK_ID"] = "t|1"
	var out, errb bytes.Buffer
	pr, _ := io.Pipe()
	code := Run(pr, &out, &errb, e, nil, "/w", make(chan os.Signal))
	if code != 1 || !strings.HasPrefix(errb.String(), "claude-shim:") || strings.Count(errb.String(), "\n") != 1 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

// C1: the daemon probes `claude-shim --version` with its own env (no task
// env, no CLAUDE_CONFIG_DIR). The shim must exec the local claude and do
// nothing else.
func TestShimVersionExecsLocalClaude(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	var gotPath string
	var gotArgv, gotEnv []string
	old := execLocal
	execLocal = func(path string, argv, env []string) error {
		gotPath, gotArgv, gotEnv = path, argv, env
		return nil
	}
	defer func() { execLocal = old }()
	e := map[string]string{"PATH": "/bin", "BROKER_URL": fb.srv.URL} // no CLAUDE_CONFIG_DIR, no task env
	var out, errb bytes.Buffer
	code := Run(strings.NewReader(""), &out, &errb, e, []string{"--version"}, "/tmp/multica-probe-1", make(chan os.Signal))
	if code != 0 || errb.Len() != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if gotPath != "/usr/local/bin/claude" || len(gotArgv) != 2 || gotArgv[0] != "claude" || gotArgv[1] != "--version" {
		t.Fatalf("exec %q %q", gotPath, gotArgv)
	}
	if len(gotEnv) != 2 {
		t.Fatalf("env %q", gotEnv)
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

func TestShimVersionExecFailure(t *testing.T) {
	old := execLocal
	execLocal = func(string, []string, []string) error { return errors.New("no such file") }
	defer func() { execLocal = old }()
	var out, errb bytes.Buffer
	code := Run(strings.NewReader(""), &out, &errb, map[string]string{}, []string{"--version"}, "/tmp", make(chan os.Signal))
	if code != 1 || !strings.HasPrefix(errb.String(), "claude-shim:") || strings.Count(errb.String(), "\n") != 1 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
}

// Only the exact argv `--version` is local; anything else goes to the sandbox.
func TestShimOtherArgsWithVersionGoToBroker(t *testing.T) {
	old := execLocal
	execLocal = func(string, []string, []string) error { t.Fatal("exec called"); return nil }
	defer func() { execLocal = old }()
	fb := newBroker(t, func(c *ws.Conn) { c.WriteMessage(ws.TextMessage, exitFrame(0)) })
	var out, errb bytes.Buffer
	pr, pw := io.Pipe()
	defer pw.Close()
	if code := Run(pr, &out, &errb, env(t, fb.srv.URL), []string{"-p", "--version"}, "/w", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if fb.posts != 1 {
		t.Fatalf("posts=%d", fb.posts)
	}
}

// The daemon model probe (exact argv, no task env) goes to the local claude
// with no login env, and not to the broker.
func TestShimListModelsProbeExecsLocalClaude(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	var gotPath string
	var gotArgv, gotEnv []string
	old := execLocal
	execLocal = func(path string, argv, env []string) error {
		gotPath, gotArgv, gotEnv = path, argv, env
		return nil
	}
	defer func() { execLocal = old }()
	e := map[string]string{"PATH": "/bin", "BROKER_URL": fb.srv.URL, "CLAUDE_CODE_OAUTH_TOKEN": "x", "ANTHROPIC_API_KEY": "y"}
	var out, errb bytes.Buffer
	code := Run(strings.NewReader("{}\n"), &out, &errb, e, append([]string{}, claudeListModelsArgv...), "/tmp/multica-probe-1", make(chan os.Signal))
	if code != 0 || errb.Len() != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	want := append([]string{"claude"}, claudeListModelsArgv...)
	if gotPath != "/usr/local/bin/claude" || strings.Join(gotArgv, " ") != strings.Join(want, " ") {
		t.Fatalf("exec %q %q", gotPath, gotArgv)
	}
	for _, kv := range gotEnv {
		if strings.HasPrefix(kv, "CLAUDE_CODE_OAUTH_TOKEN=") || strings.HasPrefix(kv, "ANTHROPIC_API_KEY=") {
			t.Fatalf("login env given to the local claude: %q", gotEnv)
		}
	}
	if len(gotEnv) != 2 {
		t.Fatalf("env %q", gotEnv)
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

// The probe argv with a task env is a task: it goes to the sandbox.
func TestShimListModelsArgvWithTaskEnvGoesToBroker(t *testing.T) {
	old := execLocal
	execLocal = func(string, []string, []string) error { t.Fatal("exec called"); return nil }
	defer func() { execLocal = old }()
	fb := newBroker(t, func(c *ws.Conn) { c.WriteMessage(ws.TextMessage, exitFrame(0)) })
	var out, errb bytes.Buffer
	pr, pw := io.Pipe()
	defer pw.Close()
	if code := Run(pr, &out, &errb, env(t, fb.srv.URL), append([]string{}, claudeListModelsArgv...), "/w", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if fb.posts != 1 {
		t.Fatalf("posts=%d", fb.posts)
	}
}

// Only the exact probe argv is local: one more argument is not a probe.
func TestShimListModelsOtherArgvNotLocal(t *testing.T) {
	old := execLocal
	execLocal = func(string, []string, []string) error { t.Fatal("exec called"); return nil }
	defer func() { execLocal = old }()
	args := append(append([]string{}, claudeListModelsArgv...), "--model", "claude-fable-5-2")
	var out, errb bytes.Buffer
	code := Run(strings.NewReader(""), &out, &errb, map[string]string{"PATH": "/bin"}, args, "/tmp", make(chan os.Signal))
	if code != 1 || !strings.Contains(errb.String(), "MULTICA_WORKSPACE_ID is empty") {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
}

// C2: a pooled (warm) child gets MULTICA_TASK_ENV_FILE instead of the task env.
func TestShimRefusesWarmPoolChild(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	e := env(t, fb.srv.URL)
	e["MULTICA_TASK_ENV_FILE"] = "/tmp/multica-claude-warm-1/task-env.json"
	var out, errb bytes.Buffer
	code := Run(strings.NewReader(""), &out, &errb, e, []string{"-p"}, "/w", make(chan os.Signal))
	lines := strings.Split(strings.TrimRight(errb.String(), "\n"), "\n")
	if code != 1 || len(lines) != 1 || !strings.HasPrefix(lines[0], "claude-shim:") || !strings.Contains(lines[0], "MULTICA_WARM_POOL=0") {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

// I4: custom_env reaches the sandbox; the denylist does not.
func TestShimForwardsCustomEnvExceptDenylist(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {
		c.WriteMessage(ws.TextMessage, exitFrame(0))
		time.Sleep(50 * time.Millisecond)
	})
	e := env(t, fb.srv.URL)
	for k, v := range map[string]string{
		"MY_API_BASE": "https://x", "NODE_OPTIONS": "--max-old-space-size=4096",
		"HOME": "/home/node", "TMPDIR": "/tmp/x", "TMP": "/t", "TEMP": "/t", "USER": "node", "SHELL": "/bin/sh",
		"PWD": "/w", "OLDPWD": "/", "HOSTNAME": "h", "LD_PRELOAD": "/x.so", "DYLD_INSERT_LIBRARIES": "/y",
		"BASH_ENV": "/e", "ENV": "/e", "EXECD_ACCESS_TOKEN": "t", "MULTICA_CLAUDE_PATH": "/usr/local/bin/claude-shim",
		"MULTICA_WORKSPACES_ROOT": "/work/ws", "MULTICA_DAEMON_DEVICE_NAME": "d", "CLAUDE_CODE_OAUTH_TOKEN": "x",
		"GH_TOKEN": "x", "DISABLE_TELEMETRY": "0", "DO_NOT_TRACK": "0", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "0",
		"BAD-NAME": "x",
	} {
		e[k] = v
	}
	pr, _ := io.Pipe()
	var out, errb bytes.Buffer
	if code := Run(pr, &out, &errb, e, nil, "/work/x", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	r := fb.req.Env
	if r["MY_API_BASE"] != "https://x" || r["NODE_OPTIONS"] != "--max-old-space-size=4096" || r["MULTICA_TOKEN"] != "tok" || r["CLAUDE_CONFIG_DIR"] != "/work/claude/ag1" {
		t.Fatalf("missing forwarded keys: %v", r)
	}
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "TMP", "TEMP", "USER", "SHELL", "PWD", "OLDPWD", "HOSTNAME",
		"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "BASH_ENV", "ENV", "EXECD_ACCESS_TOKEN", "BROKER_URL", "GC_TOKEN_FILE",
		"MULTICA_SERVER_URL", "MULTICA_CLAUDE_PATH", "MULTICA_WORKSPACES_ROOT", "MULTICA_DAEMON_DEVICE_NAME",
		"CLAUDE_CODE_OAUTH_TOKEN", "GH_TOKEN", "DISABLE_TELEMETRY", "DO_NOT_TRACK", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "BAD-NAME"} {
		if _, ok := r[k]; ok {
			t.Errorf("%s forwarded", k)
		}
	}
}

// The daemon gives a task the path of its own multica program, and the prompt of
// Multica tells the agent to use it. The sandbox has this program in the tools folder.
func TestShimSendsThePathOfMulticaInTheSandbox(t *testing.T) {
	for _, tc := range []struct{ name, daemon, want string }{
		{"path of the daemon", "/usr/local/bin/multica", "/opt/gc-tools/bin/multica"},
		{"no path", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := map[string]string{"MULTICA_TASK_ID": "t1"}
			if tc.daemon != "" {
				e["MULTICA_CLI_PATH"] = tc.daemon
			}
			got, there := forwardEnv(e)["MULTICA_CLI_PATH"]
			if got != tc.want || there != (tc.want != "") {
				t.Errorf("MULTICA_CLI_PATH = %q (there: %t), want %q", got, there, tc.want)
			}
		})
	}
}

// I3: the daemon's --mcp-config file is in the agent /tmp, not in the sandbox.
func TestShimInlinesMcpConfigFile(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {
		c.WriteMessage(ws.TextMessage, exitFrame(0))
		time.Sleep(50 * time.Millisecond)
	})
	f := filepath.Join(t.TempDir(), "mcp-config.json")
	cfg := `{"mcpServers":{"x":{"command":"npx","args":["-y","x"]}}}`
	os.WriteFile(f, []byte(cfg+"\n"), 0o600)
	pr, _ := io.Pipe()
	var out, errb bytes.Buffer
	args := []string{"-p", "--mcp-config", f, "--mcp-config=" + f, "--mcp-config", `{"mcpServers":{}}`}
	if code := Run(pr, &out, &errb, env(t, fb.srv.URL), args, "/work/x", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	got := fb.req.Argv
	want := []string{"-p", "--mcp-config", cfg, "--mcp-config=" + cfg, "--mcp-config", `{"mcpServers":{}}`}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv %q", got)
	}
}

func TestShimMcpConfigUnreadable(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	var out, errb bytes.Buffer
	code := Run(strings.NewReader(""), &out, &errb, env(t, fb.srv.URL), []string{"--mcp-config", "/nonexistent/mcp.json"}, "/w", make(chan os.Signal))
	if code != 1 || !strings.HasPrefix(errb.String(), "claude-shim:") || strings.Count(errb.String(), "\n") != 1 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

// L2: an exit frame without exit_code fails closed.
func TestShimExitWithoutCodeIsFailure(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {
		c.WriteMessage(ws.TextMessage, []byte(`{"type":"exit"}`))
		time.Sleep(50 * time.Millisecond)
	})
	pr, _ := io.Pipe()
	var out, errb bytes.Buffer
	if code := Run(pr, &out, &errb, env(t, fb.srv.URL), nil, "/w", make(chan os.Signal)); code != 1 {
		t.Fatalf("code=%d", code)
	}
}

// M2: STDIN_* error frames are not fatal; the real exit code still wins.
func TestShimStdinErrorIsNotFatal(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {
		c.WriteMessage(ws.TextMessage, []byte(`{"type":"error","code":"STDIN_WRITE_FAILED","error":"broken pipe"}`))
		c.WriteMessage(ws.TextMessage, []byte(`{"type":"error","code":"STDIN_CLOSE_FAILED","error":"x"}`))
		c.WriteMessage(ws.BinaryMessage, []byte{wire.Stdout, 'o'})
		c.WriteMessage(ws.TextMessage, exitFrame(7))
		time.Sleep(50 * time.Millisecond)
	})
	pr, _ := io.Pipe()
	var out, errb bytes.Buffer
	if code := Run(pr, &out, &errb, env(t, fb.srv.URL), nil, "/w", make(chan os.Signal)); code != 7 || out.String() != "o" {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}

func TestShimOtherErrorIsFatal(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {
		c.WriteMessage(ws.TextMessage, []byte(`{"type":"error","code":"EXECD_GONE","error":"gone"}`))
		time.Sleep(50 * time.Millisecond)
	})
	pr, _ := io.Pipe()
	var out, errb bytes.Buffer
	if code := Run(pr, &out, &errb, env(t, fb.srv.URL), nil, "/w", make(chan os.Signal)); code != 1 || !strings.Contains(errb.String(), "EXECD_GONE") {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
}

// L1: a broker that accepts the connection but never answers must not hang the shim.
func TestShimPostTimeout(t *testing.T) {
	old := runclient.PostTimeout
	runclient.PostTimeout = 200 * time.Millisecond
	defer func() { runclient.PostTimeout = old }()
	block := make(chan struct{})
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked.Add(1); <-block }))
	defer srv.Close()
	defer close(block)
	defer func() {
		if n := asked.Load(); n != 1 {
			t.Errorf("a request that got to the broker was sent %d times", n)
		}
	}()
	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run(strings.NewReader(""), &out, &errb, env(t, srv.URL), nil, "/w", make(chan os.Signal))
	}()
	select {
	case c := <-done:
		if c != 1 {
			t.Fatalf("code=%d", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shim hangs on a silent broker")
	}
}

func TestShimStreamHandshakeTimeout(t *testing.T) {
	old, oldWait := runclient.HandshakeTimeout, runclient.ResumeWait
	runclient.HandshakeTimeout, runclient.ResumeWait = 200*time.Millisecond, 200*time.Millisecond
	defer func() { runclient.HandshakeTimeout, runclient.ResumeWait = old, oldWait }()
	block := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/runs", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"run_id": "r1"})
	})
	mux.HandleFunc("GET /v1/runs/r1/stream", func(w http.ResponseWriter, r *http.Request) { <-block })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	defer close(block)
	var out, errb bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run(strings.NewReader(""), &out, &errb, env(t, srv.URL), nil, "/w", make(chan os.Signal))
	}()
	select {
	case c := <-done:
		if c != 1 {
			t.Fatalf("code=%d", c)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shim hangs on a silent stream handshake")
	}
}

// The broker can send a limit frame before the exit frame. The shim ignores
// it: the result is the exit code only.
func TestShimIgnoresLimitFrame(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {
		b, _ := json.Marshal(wire.TextFrame{Type: "limit", Data: "2026-12-14T07:21:00Z", Error: "usage limit"})
		c.WriteMessage(ws.TextMessage, b)
		c.WriteMessage(ws.TextMessage, exitFrame(1))
	})
	var out, errb bytes.Buffer
	pr, pw := io.Pipe()
	defer pw.Close()
	if code := Run(pr, &out, &errb, env(t, fb.srv.URL), nil, "/w", make(chan os.Signal)); code != 1 {
		t.Fatalf("code=%d", code)
	}
	if out.Len() != 0 || errb.Len() != 0 {
		t.Fatalf("out=%q err=%q", out.String(), errb.String())
	}
}

// The person sets nothing in Multica: the folder comes from the agent ID.
func TestShimDefaultClaudeConfigDir(t *testing.T) {
	const agent = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	fb := newBroker(t, func(c *ws.Conn) { c.WriteMessage(ws.TextMessage, exitFrame(0)) })
	e := env(t, fb.srv.URL)
	delete(e, "CLAUDE_CONFIG_DIR")
	e["MULTICA_AGENT_ID"] = agent
	madeMu.Lock()
	madeDirs = nil
	madeMu.Unlock()
	var out, errb bytes.Buffer
	pr, pw := io.Pipe()
	defer pw.Close()
	if code := Run(pr, &out, &errb, e, nil, "/w", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	want := "/work/claude/" + agent
	madeMu.Lock()
	defer madeMu.Unlock()
	if len(madeDirs) != 1 || madeDirs[0] != want {
		t.Fatalf("made %v", madeDirs)
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.req.Env["CLAUDE_CONFIG_DIR"] != want || !reflect.DeepEqual(fb.req.Paths, []string{"/w", want}) {
		t.Fatalf("env %q paths %q", fb.req.Env["CLAUDE_CONFIG_DIR"], fb.req.Paths)
	}
}

func TestShimRefusesBadAgentIDForTheDefaultFolder(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	for _, id := range []string{"", "..", "../x", "a/b", "a b", strings.Repeat("a", 129)} {
		e := env(t, fb.srv.URL)
		delete(e, "CLAUDE_CONFIG_DIR")
		e["MULTICA_AGENT_ID"] = id
		madeMu.Lock()
		madeDirs = nil
		madeMu.Unlock()
		var out, errb bytes.Buffer
		code := Run(strings.NewReader(""), &out, &errb, e, nil, "/w", make(chan os.Signal))
		madeMu.Lock()
		made := len(madeDirs)
		madeMu.Unlock()
		if code != 1 || made != 0 || !strings.Contains(errb.String(), "MULTICA_AGENT_ID") && !strings.Contains(errb.String(), "agent_id") {
			t.Fatalf("%q: code=%d made=%d err=%q", id, code, made, errb.String())
		}
	}
	// A value that is there keeps its check, also an empty one.
	e := env(t, fb.srv.URL)
	e["CLAUDE_CONFIG_DIR"] = ""
	var out, errb bytes.Buffer
	if code := Run(strings.NewReader(""), &out, &errb, e, nil, "/w", make(chan os.Signal)); code != 1 || !strings.Contains(errb.String(), "CLAUDE_CONFIG_DIR must be under") {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

func TestShimSendsAgentNameExternalRunIDAndPlatform(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) { c.WriteMessage(ws.TextMessage, exitFrame(0)) })
	e := env(t, fb.srv.URL)
	e["MULTICA_AGENT_NAME"] = "My Agent"
	e["MULTICA_TASK_ID"] = "task-77"
	var out, errb bytes.Buffer
	pr, pw := io.Pipe()
	defer pw.Close()
	if code := Run(pr, &out, &errb, e, []string{"-p"}, "/w", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	fb.mu.Lock()
	raw := fb.runBody
	fb.mu.Unlock()
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal body: %v", err)
	}
	if body["agent_name"] != "My Agent" {
		t.Fatalf("agent_name = %v, raw = %s", body["agent_name"], raw)
	}
	if body["external_run_id"] != "task-77" {
		t.Fatalf("external_run_id = %v, raw = %s", body["external_run_id"], raw)
	}
	km, _ := body["key"].(map[string]any)
	if km["platform"] != "multica" {
		t.Fatalf("key.platform = %v, raw = %s", km["platform"], raw)
	}
}
