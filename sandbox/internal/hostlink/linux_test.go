package hostlink

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const linuxPlace = "gc-0123456789abcdef"

func newLinux(t *testing.T) *Linux {
	t.Helper()
	l := &Linux{Home: t.TempDir()}
	if _, err := l.Gate(t.Context(), "create", linuxPlace, 1, 1024); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestALinuxMachineIsOnePlaceThatIsOn(t *testing.T) {
	l := &Linux{Home: t.TempDir()}
	gate := func(verb, name string) (string, error) { return l.Gate(t.Context(), verb, name, 1, 1024) }
	if out, err := gate("list", ""); out != "" || err != nil {
		t.Fatalf("a new machine: %q, %v", out, err)
	}
	if _, err := gate("start", linuxPlace); err == nil {
		t.Fatal("a start with no place gave no error")
	}
	for _, verb := range []string{"create", "create", "start", "stop"} {
		if _, err := gate(verb, linuxPlace); err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		if out, err := gate("list", ""); out != linuxPlace+" running\n" || err != nil {
			t.Fatalf("after %s: %q, %v", verb, out, err)
		}
	}
	if _, err := gate("create", "gc-ffffffffffffffff"); err == nil {
		t.Fatal("a second place was made")
	}
	if _, err := gate("create", "../x"); err == nil {
		t.Fatal("a bad name was accepted")
	}
	if err := os.WriteFile(filepath.Join(l.Home, "gc-jobs", "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := gate("delete", "gc-ffffffffffffffff"); err != nil {
		t.Fatal(err)
	}
	if out, _ := gate("list", ""); out == "" {
		t.Fatal("the delete of a different place removed this one")
	}
	if _, err := gate("delete", linuxPlace); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(l.Home, "gc-jobs")); !os.IsNotExist(err) {
		t.Fatalf("the folder of the jobs is there: %v", err)
	}
}

func TestLinuxExecRunsInTheHomeFolder(t *testing.T) {
	l := newLinux(t)
	p, err := l.Exec(t.Context(), linuxPlace, `pwd; echo "$HOME"; cat; echo no >&2; exit 7`)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.WriteString(p.Stdin(), "in"); p.Stdin().Close() }()
	out, _ := io.ReadAll(p.Stdout())
	errs, _ := io.ReadAll(p.Stderr())
	code, err := p.Wait()
	if err != nil || code != 7 || string(out) != l.Home+"\n"+l.Home+"\nin" || string(errs) != "no\n" {
		t.Fatalf("code %d, %v, out %q, err %q", code, err, out, errs)
	}
	p.Kill() // after the end: nothing
	if _, err := l.Exec(t.Context(), "gc-ffffffffffffffff", "true"); err == nil {
		t.Fatal("a command ran in a place that is not there")
	}
}

// A job starts with "set -m" and nohup (vmLaunch): the stop of the command that
// follows it, or of the host agent, must not stop the job.
func TestLinuxKillStopsTheCommandButNotAJob(t *testing.T) {
	l := newLinux(t)
	p, err := l.Exec(t.Context(), linuxPlace, `set -m
nohup bash -c "sleep 1.5; echo done > job" </dev/null >/dev/null 2>&1 &
set +m
(sleep 60; echo late > child) & echo started; wait`)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 8)
	if _, err := io.ReadFull(p.Stdout(), b); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, p.Stdout()) }()
	start := time.Now()
	waited := make(chan int)
	go func() { c, _ := p.Wait(); waited <- c }()
	p.Kill()
	select {
	case c := <-waited:
		if c == 0 {
			t.Fatal("a command that was stopped has the exit code 0")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the command did not stop")
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("the stop took %s", d)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for {
		if b, _ := os.ReadFile(filepath.Join(l.Home, "job")); strings.TrimSpace(string(b)) == "done" {
			return
		}
		if ctx.Err() != nil {
			t.Fatal("the job stopped too")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
