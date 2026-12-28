package hostlink

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTart(t *testing.T) (*Tart, string) {
	t.Helper()
	d := t.TempDir()
	for _, sub := range []string{"vms", "home", "logs"} {
		if err := os.MkdirAll(filepath.Join(d, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin, _ := filepath.Abs("testdata/fake-tart")
	t.Setenv("FAKE_TART_DIR", d)
	setVM(t, d, "gc-base", "stopped")
	return &Tart{Bin: bin, Base: "gc-base", LogDir: filepath.Join(d, "logs"), RunPrefix: []string{},
		PidDir: d, StartWait: 5 * time.Second, Poll: 20 * time.Millisecond, Logf: t.Logf}, d
}

func setVM(t *testing.T, d, name, state string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(d, "vms", name), []byte(state+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func calls(t *testing.T, d string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(d, "calls"))
	return string(b)
}

const vm2 = "gc-00000000000000bb"

func TestTartList(t *testing.T) {
	tt, d := newTart(t)
	setVM(t, d, vm, "running")
	setVM(t, d, vm2, "stopped")
	setVM(t, d, "other-vm", "running")
	out, err := tt.Gate(context.Background(), "list", "", 0, 0)
	if err != nil || out != vm+" running\n"+vm2+" stopped\n" {
		t.Fatalf("%q %v", out, err)
	}
}

func TestTartCreate(t *testing.T) {
	tt, d := newTart(t)
	ctx := context.Background()
	if _, err := tt.Gate(ctx, "create", vm, 4, 8192); err != nil {
		t.Fatal(err)
	}
	c := calls(t, d)
	if !strings.Contains(c, "clone gc-base "+vm+"\n") || !strings.Contains(c, "set "+vm+" --cpu 4 --memory 8192\n") {
		t.Fatalf("calls:\n%s", c)
	}
	if _, err := tt.Gate(ctx, "create", vm, 4, 8192); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Fatalf("second create: %v", err)
	}
	os.Remove(filepath.Join(d, "vms", "gc-base"))
	if _, err := tt.Gate(ctx, "create", vm2, 4, 8192); err == nil || !strings.Contains(err.Error(), "no base image gc-base") {
		t.Fatalf("create with no base: %v", err)
	}
}

func TestTartStartWaitsForTheGuestAgent(t *testing.T) {
	tt, d := newTart(t)
	ctx := context.Background()
	setVM(t, d, vm, "stopped")
	notReady := filepath.Join(d, "exec-not-ready")
	os.WriteFile(notReady, nil, 0o644)
	go func() { time.Sleep(300 * time.Millisecond); os.Remove(notReady) }()
	start := time.Now()
	if _, err := tt.Gate(ctx, "start", vm, 0, 0); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 250*time.Millisecond {
		t.Fatal("start did not wait for the guest agent")
	}
	if !strings.Contains(calls(t, d), "run "+vm+" --no-graphics --no-audio --no-clipboard\n") {
		t.Fatalf("calls:\n%s", calls(t, d))
	}
	// A VM that runs is not started a second time.
	if _, err := tt.Gate(ctx, "start", vm, 0, 0); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(calls(t, d), "run "+vm); n != 1 {
		t.Fatalf("%d run calls", n)
	}
	if _, err := tt.Gate(ctx, "stop", vm, 0, 0); err != nil {
		t.Fatal(err)
	}
	c := calls(t, d)
	if !strings.Contains(c, "exec "+vm+" /bin/sync\n") || !strings.Contains(c, "stop --timeout 60 "+vm+"\n") {
		t.Fatalf("calls:\n%s", c)
	}
}

func TestTartStartErrors(t *testing.T) {
	tt, d := newTart(t)
	ctx := context.Background()
	if _, err := tt.Gate(ctx, "start", vm, 0, 0); err == nil || !strings.Contains(err.Error(), "no VM "+vm) {
		t.Fatalf("%v", err)
	}
	setVM(t, d, vm, "stopped")
	os.WriteFile(filepath.Join(d, "run-fail"), nil, 0o644)
	tt.EarlyExit = 100 * time.Millisecond
	_, err := tt.Gate(ctx, "start", vm, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "did not start") || !strings.Contains(err.Error(), "exceeds the system limit") {
		t.Fatalf("%v", err)
	}
	os.Remove(filepath.Join(d, "run-fail"))
	os.WriteFile(filepath.Join(d, "exec-not-ready"), nil, 0o644)
	tt.StartWait = 300 * time.Millisecond
	_, err = tt.Gate(ctx, "start", vm, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("%v", err)
	}
}

func TestTartStopAndDelete(t *testing.T) {
	tt, d := newTart(t)
	ctx := context.Background()
	// No VM: no error (the result is what the caller wants).
	for _, v := range []string{"stop", "delete"} {
		if _, err := tt.Gate(ctx, v, vm, 0, 0); err != nil {
			t.Fatalf("%s: %v", v, err)
		}
	}
	setVM(t, d, vm, "running")
	if _, err := tt.Gate(ctx, "delete", vm, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "vms", vm)); err == nil {
		t.Fatal("the VM is there after delete")
	}
	if c := calls(t, d); !strings.Contains(c, "stop --timeout 30 "+vm+"\n") {
		t.Fatalf("calls:\n%s", c)
	}
}

func TestTartRefusesBadNames(t *testing.T) {
	tt, d := newTart(t)
	ctx := context.Background()
	for _, n := range []string{"gc-base", "", "gc-00000000000000aa --dir=/", "-x"} {
		for _, v := range []string{"create", "start", "stop", "delete"} {
			if _, err := tt.Gate(ctx, v, n, 4, 8192); err == nil {
				t.Errorf("%s %q: no error", v, n)
			}
		}
		if _, err := tt.Exec(ctx, n, "true"); err == nil {
			t.Errorf("exec %q: no error", n)
		}
	}
	if _, err := tt.Gate(ctx, "connect", vm, 0, 0); err == nil {
		t.Error("connect: no error")
	}
	if c := calls(t, d); c != "" {
		t.Fatalf("tart was called:\n%s", c)
	}
}

func TestTartExec(t *testing.T) {
	tt, d := newTart(t)
	setVM(t, d, vm, "running")
	p, err := tt.Exec(context.Background(), vm, `read -r a; echo "got $a in $(basename "$PWD")"; echo problem >&2; exit 7`)
	if err != nil {
		t.Fatal(err)
	}
	go func() { io.WriteString(p.Stdin(), "hello\n"); p.Stdin().Close() }()
	errc := make(chan string, 1)
	go func() { b, _ := io.ReadAll(p.Stderr()); errc <- string(b) }()
	out, _ := io.ReadAll(p.Stdout())
	serr := <-errc
	code, werr := p.Wait()
	if string(out) != "got hello in home\n" || serr != "problem\n" || code != 7 || werr != nil {
		t.Fatalf("out %q, stderr %q, code %d, %v", out, serr, code, werr)
	}
	if m, _ := filepath.Glob(d + "/gc-exec-*.pid"); len(m) != 0 {
		t.Fatalf("pid files stay: %v", m)
	}
}

func TestTartExecOnStoppedVM(t *testing.T) {
	tt, d := newTart(t)
	setVM(t, d, vm, "stopped")
	p, err := tt.Exec(context.Background(), vm, "true")
	if err != nil {
		t.Fatal(err)
	}
	p.Stdin().Close()
	go io.Copy(io.Discard, p.Stdout())
	b, _ := io.ReadAll(p.Stderr())
	code, _ := p.Wait()
	if code == 0 || !strings.Contains(string(b), "not running") {
		t.Fatalf("code %d, stderr %q", code, b)
	}
}

// A kill of "tart exec" does not stop the command in the VM (trial result),
// so Kill stops the process tree in the VM first.
func TestTartKillStopsTheProcessTree(t *testing.T) {
	tt, d := newTart(t)
	setVM(t, d, vm, "running")
	// A child in its own process group (as the job script makes) and a grandchild.
	cmd := `set -m; bash -c 'sleep 30111 & exec sleep 30222' & set +m; exec sleep 30333`
	p, err := tt.Exec(context.Background(), vm, cmd)
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, p.Stdout())
	go io.Copy(io.Discard, p.Stderr())
	count := func() int {
		out, _ := exec.Command("ps", "-eo", "args=").Output()
		n := 0
		for _, ln := range strings.Split(string(out), "\n") {
			switch strings.TrimSpace(ln) {
			case "sleep 30111", "sleep 30222", "sleep 30333":
				n++
			}
		}
		return n
	}
	waitFor(t, "the command runs", func() bool { return count() == 3 })
	done := make(chan struct{})
	go func() { p.Kill(); p.Kill(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Kill did not return")
	}
	if n := count(); n != 0 {
		t.Fatalf("%d processes of the command still run", n)
	}
	if code, _ := p.Wait(); code == 0 {
		t.Fatal("exit code 0 after Kill")
	}
}

// A stop in the first moment, before the wrapper wrote the process ID.
func TestTartKillWaitsForThePidFile(t *testing.T) {
	out, err := exec.Command("/bin/bash", "-c", `f=$(mktemp -u); F="$f" /bin/bash -c 'sleep 0.7; echo $$ > "$F.tmp"; mv "$F.tmp" "$F"; exec sleep 30555' & /bin/bash -c "$0" "$f"; sleep 0.3; ps -eo args= | grep -c '^sleep 30555$'`, killTree).CombinedOutput()
	if strings.TrimSpace(string(out)) != "0" {
		t.Fatalf("the command still runs: %s %v", out, err)
	}
}
