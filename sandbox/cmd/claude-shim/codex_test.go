package main

import (
	"bytes"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/ws"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

func codexEnv(t *testing.T, url string) map[string]string {
	e := env(t, url)
	delete(e, "CLAUDE_CONFIG_DIR")
	e["CODEX_HOME"] = "/work/ws/ws/t1/codex-home"
	e["MULTICA_TASK_CONFIG_ROOT"] = "/work/ws/ws/t1"
	return e
}

func TestProgramFor(t *testing.T) {
	for name, want := range map[string]string{
		"/usr/local/bin/codex-shim":  wire.ProgramCodex,
		"codex-shim":                 wire.ProgramCodex,
		"/usr/local/bin/claude-shim": wire.ProgramClaude,
		"claude-shim":                wire.ProgramClaude,
	} {
		if got := ProgramFor(name); got != want {
			t.Errorf("ProgramFor(%q)=%q want %q", name, got, want)
		}
	}
}

func TestCodexShimSendsProgramAndCodexHome(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) { c.WriteMessage(ws.TextMessage, exitFrame(0)) })
	madeMu.Lock()
	madeDirs = nil
	madeMu.Unlock()
	var out, errb bytes.Buffer
	pr, pw := io.Pipe()
	defer pw.Close()
	args := []string{"app-server", "--listen", "stdio://"}
	if code := RunProgram(wire.ProgramCodex, pr, &out, &errb, codexEnv(t, fb.srv.URL), args, "/work/ws/ws/t1/workdir", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.req.Program != wire.ProgramCodex {
		t.Fatalf("program %q", fb.req.Program)
	}
	if !reflect.DeepEqual(fb.req.Argv, args) {
		t.Fatalf("argv %q", fb.req.Argv)
	}
	wantPaths := []string{"/work/ws/ws/t1/workdir", "/work/ws/ws/t1", "/work/ws/ws/t1/codex-home"}
	if !reflect.DeepEqual(fb.req.Paths, wantPaths) {
		t.Fatalf("paths %q want %q", fb.req.Paths, wantPaths)
	}
	if fb.req.Env["CODEX_HOME"] != "/work/ws/ws/t1/codex-home" {
		t.Fatalf("CODEX_HOME not forwarded: %q", fb.req.Env["CODEX_HOME"])
	}
	madeMu.Lock()
	defer madeMu.Unlock()
	if len(madeDirs) != 0 {
		t.Fatalf("codex run made dirs %v", madeDirs)
	}
}

func TestCodexShimRequiresCodexHomeUnderWs(t *testing.T) {
	for _, h := range []string{"", "/home/node/.codex", "/work/ws/", "/work/claude/x"} {
		fb := newBroker(t, func(c *ws.Conn) {})
		e := codexEnv(t, fb.srv.URL)
		e["CODEX_HOME"] = h
		var out, errb bytes.Buffer
		code := RunProgram(wire.ProgramCodex, strings.NewReader(""), &out, &errb, e, []string{"app-server"}, "/work/ws/ws/t1/workdir", make(chan os.Signal))
		if code != 1 || errb.String() != codexHomeMsg+"\n" {
			t.Fatalf("CODEX_HOME=%q: code=%d err=%q", h, code, errb.String())
		}
		if fb.posts != 0 {
			t.Fatalf("CODEX_HOME=%q: broker was called", h)
		}
	}
}

func TestCodexShimProbesExecLocalCodex(t *testing.T) {
	for _, args := range [][]string{{"--version"}, {"debug", "models"}, {"debug", "models", "--bundled"}} {
		fb := newBroker(t, func(c *ws.Conn) {})
		var gotPath string
		var gotArgv []string
		old := execLocal
		execLocal = func(path string, argv, env []string) error {
			gotPath, gotArgv = path, argv
			return nil
		}
		e := map[string]string{"PATH": "/bin", "BROKER_URL": fb.srv.URL} // no task env
		var out, errb bytes.Buffer
		code := RunProgram(wire.ProgramCodex, strings.NewReader(""), &out, &errb, e, args, "/tmp", make(chan os.Signal))
		execLocal = old
		if code != 0 || errb.Len() != 0 {
			t.Fatalf("%q: code=%d err=%q", args, code, errb.String())
		}
		want := append([]string{"codex"}, args...)
		if gotPath != "/usr/local/bin/codex" || !reflect.DeepEqual(gotArgv, want) {
			t.Fatalf("%q: exec %q %q", args, gotPath, gotArgv)
		}
		if fb.posts != 0 {
			t.Fatalf("%q: broker was called", args)
		}
	}
}

func TestCodexShimRefusesWarmPoolChild(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	e := codexEnv(t, fb.srv.URL)
	e["MULTICA_TASK_ENV_FILE"] = "/tmp/x/task-env.json"
	var out, errb bytes.Buffer
	code := RunProgram(wire.ProgramCodex, strings.NewReader(""), &out, &errb, e, []string{"app-server"}, "/work/ws/ws/t1/workdir", make(chan os.Signal))
	if code != 1 || errb.String() != warmPoolMsg+"\n" || fb.posts != 0 {
		t.Fatalf("code=%d err=%q posts=%d", code, errb.String(), fb.posts)
	}
}

func TestClaudeShimSendsClaudeProgram(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) { c.WriteMessage(ws.TextMessage, exitFrame(0)) })
	var out, errb bytes.Buffer
	pr, pw := io.Pipe()
	defer pw.Close()
	if code := Run(pr, &out, &errb, env(t, fb.srv.URL), nil, "/w", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.req.Program != wire.ProgramClaude {
		t.Fatalf("program %q", fb.req.Program)
	}
}
