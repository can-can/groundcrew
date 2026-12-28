package broker

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

func newProgramCheck(t *testing.T, script func(c *ws.Conn)) (*ProgramCheck, *fakeSandboxes, *execdSeen) {
	t.Helper()
	seen := &execdSeen{gotFrame: make(chan string, 64)}
	ex := fakeExecd(t, seen, script)
	fs := &fakeSandboxes{endpoint: Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772", Header: http.Header{"X-Execd-Access-Token": {"etok"}}}}
	m := NewManager(fs, Config{Image: "img:1", SecretsDir: t.TempDir(), HomeRoot: t.TempDir(), Instance: "main", EvalSymlinks: noLinks})
	return &ProgramCheck{M: m, File: filepath.Join(t.TempDir(), "check.json"), startPause: time.Millisecond}, fs, seen
}

// The check makes one sandbox with no network and no sign-in, reads one line
// for each program, and deletes the sandbox.
func TestProgramCheck(t *testing.T) {
	c, fs, seen := newProgramCheck(t, func(conn *ws.Conn) {
		siOut(conn, wire.Stdout, "GCCHECK OK claude 2.1.0 (Claude Code)\nGCCHECK OK codex codex-cli 0.1\n")
		siOut(conn, wire.Stdout, "GCCHECK FAIL agy sh: agy: not found\n")
		siExit(conn, 0)
	})
	if !c.Check(context.Background()) {
		t.Fatal("the check did not run")
	}
	v := c.View()
	if v.Error != "" || v.Running || v.At.IsZero() || len(v.Programs) != 4 {
		t.Fatalf("view %+v", v)
	}
	want := []ProgramCheckResult{
		{Program: "claude", OK: true, Version: "2.1.0 (Claude Code)"},
		{Program: "codex", OK: true, Version: "codex-cli 0.1"},
		{Program: "agy", Error: "sh: agy: not found"},
		{Program: "grok", Error: "no answer"},
	}
	for i, w := range want {
		if v.Programs[i] != w {
			t.Errorf("program %d: %+v, want %+v", i, v.Programs[i], w)
		}
	}
	if len(fs.creates) != 1 || len(fs.deletes) != 1 {
		t.Fatalf("creates %d, deletes %d; want 1 and 1", len(fs.creates), len(fs.deletes))
	}
	s := fs.creates[0]
	if s.Metadata[MetaCheck] != "1" || s.Metadata[MetaKey] != "" || s.NetworkPolicy == nil || s.NetworkPolicy.DefaultAction != "deny" || len(s.NetworkPolicy.Egress) != 0 || len(s.Volumes) != 0 {
		t.Fatalf("spec %+v", s)
	}
	seen.mu.Lock()
	cmd := seen.ptyBody["command"]
	seen.mu.Unlock()
	if !strings.Contains(cmd, "claude codex agy grok") || !strings.Contains(cmd, "--version") {
		t.Fatalf("command %q", cmd)
	}
	// The result stays through a restart.
	c2 := &ProgramCheck{M: c.M, File: c.File}
	if v2 := c2.View(); !v2.At.Equal(v.At) || len(v2.Programs) != 4 || v2.Programs[0] != want[0] {
		t.Fatalf("view from the file %+v", v2)
	}
}

// A check with no answer from the sandbox records the fault.
func TestProgramCheckNoAnswer(t *testing.T) {
	c, fs, _ := newProgramCheck(t, func(conn *ws.Conn) {})
	c.Check(context.Background())
	v := c.View()
	if v.Error == "" || len(v.Programs) != 4 || v.Programs[0].Error != "no answer" {
		t.Fatalf("view %+v", v)
	}
	if len(fs.deletes) != 1 {
		t.Fatalf("deletes %d, want 1", len(fs.deletes))
	}
}

// A check that the stop of the broker cut has no result: the next broker must
// not show a fault of the sandbox. After Close, no check writes the file.
func TestProgramCheckAtTheStopOfTheBroker(t *testing.T) {
	begun := make(chan struct{}, 2)
	release := make(chan struct{})
	c, fs, _ := newProgramCheck(t, func(conn *ws.Conn) {
		begun <- struct{}{}
		<-release
		siExit(conn, 0)
	})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-begun; cancel() }()
	c.Check(ctx)
	if v := c.View(); !v.At.IsZero() || v.Error != "" || v.Running {
		t.Errorf("view %+v", v)
	}
	if len(fs.deletes) != 1 {
		t.Errorf("deletes %d, want 1", len(fs.deletes))
	}

	// The check from the page button does not end with the broker context.
	c.Close()
	close(release)
	c.Check(context.Background())
	if _, err := os.Stat(c.File); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file is there: %v", err)
	}
}
