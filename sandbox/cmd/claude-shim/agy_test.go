package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/ws"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// newEnv is the task env of an agy or grok run (no CLAUDE_CONFIG_DIR).
func newEnv(t *testing.T, url string) map[string]string {
	e := env(t, url)
	delete(e, "CLAUDE_CONFIG_DIR")
	e["MULTICA_TASK_CONFIG_ROOT"] = "/work/ws/ws/t1/multica-config"
	return e
}

// useWorkPrefix makes dir the /work/ prefix for one test.
func useWorkPrefix(t *testing.T, dir string) {
	old := workPrefix
	workPrefix = dir + "/"
	t.Cleanup(func() { workPrefix = old })
}

func TestProgramForNew(t *testing.T) {
	if ProgramFor("/usr/local/bin/agy-shim") != wire.ProgramAgy {
		t.Fatal("agy")
	}
	if ProgramFor("grok-shim") != wire.ProgramGrok {
		t.Fatal("grok")
	}
}

func TestRewriteLogFileForms(t *testing.T) {
	base := "/work/tmp/t1"
	a, s, d, err := rewriteAgyLogFile([]string{"-p", "x", "--log-file", "/tmp/multica-agy-log-1.log"}, base)
	want := []string{"-p", "x", "--log-file", base + "/gc-agy/multica-agy-log-1.log"}
	if err != nil || !reflect.DeepEqual(a, want) || s != want[3] || d != "/tmp/multica-agy-log-1.log" {
		t.Fatalf("space form: %q %q %q %v", a, s, d, err)
	}
	a, s, d, err = rewriteAgyLogFile([]string{"--log-file=/tmp/l.log"}, base)
	if err != nil || !reflect.DeepEqual(a, []string{"--log-file=" + base + "/gc-agy/l.log"}) || s != base+"/gc-agy/l.log" || d != "/tmp/l.log" {
		t.Fatalf("equals form: %q %q %q %v", a, s, d, err)
	}
	in := []string{"-p", "x"}
	a, s, d, err = rewriteAgyLogFile(in, base)
	if err != nil || !reflect.DeepEqual(a, in) || s != "" || d != "" {
		t.Fatalf("no log file: %q %q %q %v", a, s, d, err)
	}
	if _, _, _, err = rewriteAgyLogFile([]string{"-p", "x", "--log-file"}, base); err == nil {
		t.Fatal("no value: want error")
	}
}

func TestAgyNoTaskConfigRoot(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	for _, v := range []string{"", "/tmp/x", "/work", "/work/", "/work/../tmp/x", "relative/x"} {
		e := newEnv(t, fb.srv.URL)
		e["MULTICA_TASK_CONFIG_ROOT"] = v
		var out, errb bytes.Buffer
		code := RunProgram(wire.ProgramAgy, strings.NewReader(""), &out, &errb, e, []string{"-p", "x"}, "/work/ws/ws/t1/workdir", make(chan os.Signal))
		if code != 1 || !strings.Contains(errb.String(), "MULTICA_TASK_CONFIG_ROOT must be under /work/") {
			t.Fatalf("%q: code=%d err=%q", v, code, errb.String())
		}
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

// The log must reach the daemon on each way the run can end.
func TestAgyLogCopiedOnFailure(t *testing.T) {
	// writeLog runs in the broker goroutine, so it uses t.Errorf (not t.Fatal).
	writeLog := func(p string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Errorf("mkdir: %v", err)
			return
		}
		if err := os.WriteFile(p, []byte("provider error: quota\n"), 0o644); err != nil {
			t.Errorf("write log: %v", err)
		}
	}
	cases := map[string]struct {
		handle   func(c *ws.Conn, sandboxLog string)
		signal   bool
		wantCode int
	}{
		"exit frame": {handle: func(c *ws.Conn, p string) {
			writeLog(p)
			c.WriteMessage(ws.TextMessage, exitFrame(1))
			time.Sleep(50 * time.Millisecond)
		}, wantCode: 1},
		"error frame": {handle: func(c *ws.Conn, p string) {
			writeLog(p)
			c.WriteMessage(ws.TextMessage, []byte(`{"type":"error","code":"EXECD_GONE","error":"gone"}`))
			time.Sleep(50 * time.Millisecond)
		}, wantCode: 1},
		"closed": {handle: func(c *ws.Conn, p string) {
			writeLog(p)
		}, wantCode: 1},
		"sigterm": {handle: func(c *ws.Conn, p string) {
			writeLog(p)
			for {
				mt, b, err := c.ReadMessage()
				if err != nil {
					return
				}
				var f wire.TextFrame
				if mt == ws.TextMessage && json.Unmarshal(b, &f) == nil && f.Type == "signal" {
					return
				}
			}
		}, signal: true, wantCode: 143},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			useWorkPrefix(t, work)
			configRoot := filepath.Join(work, "ws", "t1", "multica-config")
			daemonLog := filepath.Join(t.TempDir(), "multica-agy-log-7.log")
			sandboxLog := filepath.Join(configRoot, "gc-agy", "multica-agy-log-7.log")
			fb := newBroker(t, func(c *ws.Conn) { tc.handle(c, sandboxLog) })
			e := newEnv(t, fb.srv.URL)
			e["MULTICA_TASK_CONFIG_ROOT"] = configRoot
			sigs := make(chan os.Signal, 1)
			if tc.signal {
				go func() { time.Sleep(200 * time.Millisecond); sigs <- syscall.SIGTERM }()
			}
			pr, pw := io.Pipe()
			defer pw.Close()
			var out, errb bytes.Buffer
			args := []string{"-p", "x", "--log-file", daemonLog, "--add-dir", "/work/ws/ws/t1/workdir"}
			code := RunProgram(wire.ProgramAgy, pr, &out, &errb, e, args, "/work/ws/ws/t1/workdir", sigs)
			if code != tc.wantCode {
				t.Fatalf("code=%d err=%q", code, errb.String())
			}
			fb.mu.Lock()
			argv := fb.req.Argv
			fb.mu.Unlock()
			if len(argv) != 6 || argv[3] != sandboxLog {
				t.Fatalf("argv %q", argv)
			}
			b, err := os.ReadFile(daemonLog)
			if err != nil || string(b) != "provider error: quota\n" {
				t.Fatalf("daemon log %q %v", b, err)
			}
			if st, _ := os.Stat(daemonLog); st.Mode().Perm() != 0o600 {
				t.Fatalf("mode %v", st.Mode().Perm())
			}
			if _, err := os.Stat(sandboxLog); !os.IsNotExist(err) {
				t.Fatalf("sandbox log not removed: %v", err)
			}
		})
	}
}

func TestCopyBackAgyLogMissingIsNotError(t *testing.T) {
	d := filepath.Join(t.TempDir(), "d.log")
	if err := copyBackAgyLog(filepath.Join(t.TempDir(), "none.log"), d); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d); !os.IsNotExist(err) {
		t.Fatal("daemon log made")
	}
}

func TestProbesRunLocal(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	type call struct {
		path string
		argv []string
	}
	var got []call
	old := execLocal
	execLocal = func(path string, argv, env []string) error {
		got = append(got, call{path, argv})
		return nil
	}
	defer func() { execLocal = old }()
	probes := []struct {
		prog string
		args []string
		path string
	}{
		{wire.ProgramAgy, []string{"--version"}, localAgy},
		{wire.ProgramAgy, []string{"-p", "/some-skill"}, localAgy},
		{wire.ProgramGrok, []string{"--version"}, localGrok},
	}
	for _, p := range probes {
		e := map[string]string{"PATH": "/bin", "BROKER_URL": fb.srv.URL} // no task env
		var out, errb bytes.Buffer
		if code := RunProgram(p.prog, strings.NewReader(""), &out, &errb, e, p.args, "/tmp/probe", make(chan os.Signal)); code != 0 {
			t.Fatalf("%v: code=%d err=%q", p.args, code, errb.String())
		}
	}
	if len(got) != len(probes) {
		t.Fatalf("calls %v", got)
	}
	for i, p := range probes {
		want := append([]string{p.prog}, p.args...)
		if got[i].path != p.path || !reflect.DeepEqual(got[i].argv, want) {
			t.Fatalf("call %d: %q %q", i, got[i].path, got[i].argv)
		}
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

func TestGrokRunGoesToBroker(t *testing.T) {
	old := execLocal
	execLocal = func(string, []string, []string) error { t.Fatal("exec called"); return nil }
	defer func() { execLocal = old }()
	fb := newBroker(t, func(c *ws.Conn) { c.WriteMessage(ws.TextMessage, exitFrame(0)) })
	pr, pw := io.Pipe()
	defer pw.Close()
	var out, errb bytes.Buffer
	args := []string{"--no-auto-update", "agent", "--always-approve", "--effort", "high", "stdio"}
	if code := RunProgram(wire.ProgramGrok, pr, &out, &errb, newEnv(t, fb.srv.URL), args, "/work/ws/ws/t1/workdir", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.req.Program != wire.ProgramGrok || !reflect.DeepEqual(fb.req.Argv, args) {
		t.Fatalf("req %q %q", fb.req.Program, fb.req.Argv)
	}
	wantPaths := []string{"/work/ws/ws/t1/workdir", "/work/ws/ws/t1/multica-config"}
	if !reflect.DeepEqual(fb.req.Paths, wantPaths) {
		t.Fatalf("paths %q", fb.req.Paths)
	}
}

func TestAgyRefusesWarmPoolChild(t *testing.T) {
	old := execLocal
	execLocal = func(string, []string, []string) error { t.Fatal("exec called"); return nil }
	defer func() { execLocal = old }()
	fb := newBroker(t, func(c *ws.Conn) {})
	for _, prog := range []string{wire.ProgramAgy, wire.ProgramGrok} {
		e := newEnv(t, fb.srv.URL)
		delete(e, "MULTICA_AGENT_ID")
		e["MULTICA_TASK_ENV_FILE"] = "/tmp/multica-warm-1/task-env.json"
		var out, errb bytes.Buffer
		code := RunProgram(prog, strings.NewReader(""), &out, &errb, e, []string{"x"}, "/w", make(chan os.Signal))
		if code != 1 || !strings.Contains(errb.String(), "MULTICA_WARM_POOL=0") {
			t.Fatalf("%s: code=%d err=%q", prog, code, errb.String())
		}
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

// runAgy runs agy with a fake broker. prepare runs in the broker before the
// exit frame (code). It returns the shim exit code, stderr and the daemon log.
func runAgy(t *testing.T, daemonLog string, code int, prepare func(configRoot, sandboxLog string)) (int, string) {
	work := t.TempDir()
	useWorkPrefix(t, work)
	configRoot := filepath.Join(work, "ws", "t1", "multica-config")
	if err := os.MkdirAll(configRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	sandboxLog := filepath.Join(configRoot, "gc-agy", filepath.Base(daemonLog))
	fb := newBroker(t, func(c *ws.Conn) {
		prepare(configRoot, sandboxLog)
		c.WriteMessage(ws.TextMessage, exitFrame(code))
		time.Sleep(50 * time.Millisecond)
	})
	e := newEnv(t, fb.srv.URL)
	e["MULTICA_TASK_CONFIG_ROOT"] = configRoot
	pr, pw := io.Pipe()
	defer pw.Close()
	var out, errb bytes.Buffer
	args := []string{"-p", "x", "--log-file", daemonLog}
	got := RunProgram(wire.ProgramAgy, pr, &out, &errb, e, args, "/work/ws/ws/t1/workdir", make(chan os.Signal))
	return got, errb.String()
}

// secretFile is a file outside the work mount, as the broker token.
func secretFile(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte("SECRET-TOKEN"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func checkNoSecret(t *testing.T, daemonLog string) {
	b, err := os.ReadFile(daemonLog)
	if err == nil && strings.Contains(string(b), "SECRET") {
		t.Fatalf("daemon log has the secret: %q", b)
	}
}

func TestAgyLogSymlinkNotFollowed(t *testing.T) {
	secret := secretFile(t)
	daemonLog := filepath.Join(t.TempDir(), "multica-agy-log-8.log")
	code, errs := runAgy(t, daemonLog, 3, func(_, sandboxLog string) {
		if err := os.MkdirAll(filepath.Dir(sandboxLog), 0o700); err != nil {
			t.Errorf("mkdir: %v", err)
		}
		if err := os.Symlink(secret, sandboxLog); err != nil {
			t.Errorf("symlink: %v", err)
		}
	})
	if code != 3 || !strings.Contains(errs, "agy-shim: copy back log:") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
	checkNoSecret(t, daemonLog)
}

func TestAgyLogDirSymlinkNotFollowed(t *testing.T) {
	secret := secretFile(t)
	daemonLog := filepath.Join(t.TempDir(), "multica-agy-log-9.log")
	// The outside dir has a regular file with the log name.
	outside := filepath.Dir(secret)
	if err := os.WriteFile(filepath.Join(outside, "multica-agy-log-9.log"), []byte("SECRET-TOKEN"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, errs := runAgy(t, daemonLog, 4, func(configRoot, _ string) {
		if err := os.Symlink(outside, filepath.Join(configRoot, "gc-agy")); err != nil {
			t.Errorf("symlink: %v", err)
		}
	})
	if code != 4 || !strings.Contains(errs, "agy-shim: copy back log:") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
	checkNoSecret(t, daemonLog)
}

func TestAgyLogCopyErrorKeepsExitCode(t *testing.T) {
	daemonLog := filepath.Join(t.TempDir(), "no-such-dir", "multica-agy-log-10.log")
	code, errs := runAgy(t, daemonLog, 5, func(_, sandboxLog string) {
		if err := os.MkdirAll(filepath.Dir(sandboxLog), 0o700); err != nil {
			t.Errorf("mkdir: %v", err)
		}
		if err := os.WriteFile(sandboxLog, []byte("x"), 0o600); err != nil {
			t.Errorf("write: %v", err)
		}
	})
	if code != 5 || strings.Count(errs, "agy-shim: copy back log:") != 1 {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

func TestCopyBackAgyLogExistingDaemonFile(t *testing.T) {
	work := t.TempDir()
	sandboxLog := filepath.Join(work, "tmp", "gc-agy", "l.log")
	os.MkdirAll(filepath.Dir(sandboxLog), 0o700)
	if err := os.WriteFile(sandboxLog, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	daemonLog := filepath.Join(t.TempDir(), "l.log")
	if err := os.WriteFile(daemonLog, []byte("old content"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyBackAgyLog(sandboxLog, daemonLog); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(daemonLog)
	st, _ := os.Stat(daemonLog)
	if string(b) != "new" || st.Mode().Perm() != 0o600 {
		t.Fatalf("%q %v", b, st.Mode().Perm())
	}
}

func TestCopyBackAgyLogCutsBigLog(t *testing.T) {
	old := agyLogMax
	agyLogMax = 4
	defer func() { agyLogMax = old }()
	work := t.TempDir()
	sandboxLog := filepath.Join(work, "tmp", "gc-agy", "l.log")
	os.MkdirAll(filepath.Dir(sandboxLog), 0o700)
	if err := os.WriteFile(sandboxLog, []byte("0123456789"), 0o644); err != nil {
		t.Fatal(err)
	}
	daemonLog := filepath.Join(t.TempDir(), "l.log")
	err := copyBackAgyLog(sandboxLog, daemonLog)
	if err == nil || !strings.Contains(err.Error(), "cut") {
		t.Fatalf("err %v", err)
	}
	if b, _ := os.ReadFile(daemonLog); string(b) != "0123" {
		t.Fatalf("%q", b)
	}
}

func TestCopyBackAgyLogFifoDoesNotHang(t *testing.T) {
	work := t.TempDir()
	sandboxLog := filepath.Join(work, "tmp", "gc-agy", "l.log")
	os.MkdirAll(filepath.Dir(sandboxLog), 0o700)
	if err := syscall.Mkfifo(sandboxLog, 0o600); err != nil {
		t.Fatal(err)
	}
	daemonLog := filepath.Join(t.TempDir(), "l.log")
	done := make(chan error, 1)
	go func() { done <- copyBackAgyLog(sandboxLog, daemonLog) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("copy hangs on a FIFO")
	}
	if _, err := os.Stat(daemonLog); !os.IsNotExist(err) {
		t.Fatal("daemon log made")
	}
}

// The live case: the daemon sets MULTICA_TASK_CONFIG_ROOT and does not set
// MULTICA_AGENT_TEMP_BASE (it is a daemon setting, not a task value).
func TestAgyLogInConfigRootWithoutTempBase(t *testing.T) {
	work := t.TempDir()
	useWorkPrefix(t, work)
	configRoot := filepath.Join(work, "ws", "t1", "multica-config")
	if err := os.MkdirAll(configRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	fb := newBroker(t, func(c *ws.Conn) { c.WriteMessage(ws.TextMessage, exitFrame(0)) })
	e := newEnv(t, fb.srv.URL)
	e["MULTICA_TASK_CONFIG_ROOT"] = configRoot
	delete(e, "MULTICA_AGENT_TEMP_BASE")
	pr, pw := io.Pipe()
	defer pw.Close()
	var out, errb bytes.Buffer
	args := []string{"-p", "x", "--log-file", "/tmp/multica-agy-log-11.log"}
	if code := RunProgram(wire.ProgramAgy, pr, &out, &errb, e, args, "/work/ws/ws/t1/workdir", make(chan os.Signal)); code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	want := []string{"-p", "x", "--log-file", filepath.Join(configRoot, "gc-agy", "multica-agy-log-11.log")}
	if !reflect.DeepEqual(fb.req.Argv, want) {
		t.Fatalf("argv %q", fb.req.Argv)
	}
}

func TestNewCLIRefusesTaskEnvWithoutAgentID(t *testing.T) {
	old := execLocal
	execLocal = func(string, []string, []string) error { t.Fatal("exec called"); return nil }
	defer func() { execLocal = old }()
	fb := newBroker(t, func(c *ws.Conn) {})
	for _, prog := range []string{wire.ProgramAgy, wire.ProgramGrok} {
		for _, k := range []string{"MULTICA_TASK_ID", "MULTICA_TOKEN", "MULTICA_TASK_CONFIG_ROOT"} {
			e := map[string]string{"PATH": "/bin", "BROKER_URL": fb.srv.URL, k: "s3cret-value"}
			var out, errb bytes.Buffer
			code := RunProgram(prog, strings.NewReader(""), &out, &errb, e, []string{"x"}, "/w", make(chan os.Signal))
			want := prog + "-shim: task env without MULTICA_AGENT_ID; refusing to run locally"
			if code == 0 || !strings.Contains(errb.String(), want) || strings.Contains(errb.String(), "s3cret-value") {
				t.Fatalf("%s %s: code=%d err=%q", prog, k, code, errb.String())
			}
		}
	}
	if fb.posts != 0 {
		t.Fatal("broker was called")
	}
}
