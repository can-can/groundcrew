package broker

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/fakeexecd"
)

// These tests start the real shim as the Multica daemon does, with the real broker and
// a program that talks as `grok agent stdio` does. Multica (server/pkg/agent/grok.go)
// closes the input of Grok after the answer, and kills the process group of the shim
// with SIGKILL in the next line of its code.

// grokHome is the session of the fake Grok. It writes the last turn only when it ends
// by itself, so a program that is stopped too early loses it.
type grokHome struct {
	mu      sync.Mutex
	turns   []string
	running int
	overlap bool
	ends    chan string
	onEOF   func(p *fakeexecd.Proc) // what it does before it ends
}

func (h *grokHome) program(p *fakeexecd.Proc) int {
	h.mu.Lock()
	if h.running++; h.running > 1 {
		h.overlap = true
	}
	turns := append([]string(nil), h.turns...)
	h.mu.Unlock()
	defer func() { h.mu.Lock(); h.running--; h.mu.Unlock() }()
	lines := make(chan string)
	go func() {
		defer close(lines)
		for sc := bufio.NewScanner(p.Stdin); sc.Scan(); {
			lines <- sc.Text()
		}
	}()
	for {
		select {
		case s := <-p.Signals:
			h.ends <- s
			return 143
		case <-p.Killed:
			h.ends <- "SIGKILL"
			return 137
		case l, ok := <-lines:
			if !ok {
				if h.onEOF != nil {
					h.onEOF(p)
				}
				h.mu.Lock()
				h.turns = turns
				h.mu.Unlock()
				h.ends <- "alone"
				return 0
			}
			turns = append(turns, l)
			fmt.Fprintf(p.Stdout, "answer to %s\n", strings.Join(turns, "+"))
		}
	}
}

// newGrokSite is a broker with the normal lease, and the shim.
func newGrokSite(t *testing.T, h *grokHome) (*brokerSite, string) {
	t.Helper()
	h.ends = make(chan string, 8)
	b := newSite(t, h.program, func(s *Server) { s.Lease = leaseTime })
	must(t, os.WriteFile(filepath.Join(b.secret, "grok_auth.json"), []byte(`{"k":"v"}`), 0o600))
	bin := filepath.Join(t.TempDir(), "grok-shim")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/claude-shim").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return b, bin
}

// daemon is one task of the Multica daemon.
type daemon struct {
	t     *testing.T
	cmd   *exec.Cmd
	stdin io.WriteCloser
	out   *bufio.Reader
	errb  bytes.Buffer
}

func startShim(t *testing.T, b *brokerSite, bin string) *daemon {
	t.Helper()
	tok := filepath.Join(t.TempDir(), "token")
	must(t, os.WriteFile(tok, []byte(testToken), 0o600))
	d := &daemon{t: t, cmd: exec.Command(bin, "--no-auto-update", "agent", "--always-approve", "stdio")}
	d.cmd.Dir = b.workdir()
	d.cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + b.home, "BROKER_URL=" + b.addr, "GC_TOKEN_FILE=" + tok,
		"MULTICA_WORKSPACE_ID=ws", "MULTICA_AGENT_ID=ag", "MULTICA_TASK_ID=t1"}
	d.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	d.cmd.Stderr = &d.errb
	var err error
	d.stdin, err = d.cmd.StdinPipe()
	must(t, err)
	out, err := d.cmd.StdoutPipe()
	must(t, err)
	d.out = bufio.NewReader(out)
	must(t, d.cmd.Start())
	t.Cleanup(d.kill)
	return d
}

func (d *daemon) ask(text, want string) {
	d.t.Helper()
	_, err := fmt.Fprintln(d.stdin, text)
	must(d.t, err)
	got := make(chan string, 1)
	go func() { l, _ := d.out.ReadString('\n'); got <- l }()
	if l := wait(d.t, "answer", got); l != want+"\n" {
		d.t.Fatalf("the answer is %q, want %q", l, want)
	}
}

func (d *daemon) kill() {
	_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGKILL)
	_ = d.cmd.Wait()
}

// end is what Multica does after the answer of Grok.
func (d *daemon) end() {
	d.stdin.Close()
	d.kill()
}

type safeLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *safeLog) Write(p []byte) (int, error) { l.mu.Lock(); defer l.mu.Unlock(); return l.b.Write(p) }
func (l *safeLog) String() string              { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func catchLog(t *testing.T) *safeLog {
	l := &safeLog{}
	log.SetOutput(io.MultiWriter(os.Stderr, l))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return l
}

func TestGrokRunEndsAfterItsAnswer(t *testing.T) {
	h := &grokHome{}
	b, bin := newGrokSite(t, h)
	logs := catchLog(t)
	d := startShim(t, b, bin)
	d.ask("one", "answer to one")
	d.end()
	began := time.Now()
	if how := wait(t, "end of Grok", h.ends); how != "alone" {
		t.Fatalf("Grok ended with %s, want alone", how)
	}
	if code := wait(t, "end of the run", b.exits); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Fatalf("the run ended after %s", took)
	}
	if s := logs.String(); strings.Contains(s, "no client for") || strings.Contains(s, "SIGTERM") {
		t.Fatalf("the log has a stop:\n%s", s)
	}
	if s := b.ex.Session(t); len(s.Signals()) != 0 || !s.Acked() {
		t.Fatalf("signals %v, %s", s.Signals(), s)
	}
}

// The next run of the task starts at once. Grok needs some time for its end, and the
// next one must have the complete session.
func TestNextGrokRunHasTheSession(t *testing.T) {
	h := &grokHome{onEOF: func(*fakeexecd.Proc) { time.Sleep(700 * time.Millisecond) }}
	b, bin := newGrokSite(t, h)
	said := ""
	for _, turn := range []string{"one", "two", "three"} {
		said = strings.TrimPrefix(said+"+"+turn, "+")
		d := startShim(t, b, bin)
		d.ask(turn, "answer to "+said)
		d.end()
	}
	for range 3 {
		if how := wait(t, "end of Grok", h.ends); how != "alone" {
			t.Fatalf("Grok ended with %s, want alone", how)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.overlap {
		t.Fatal("two programs had the session at the same time")
	}
}

// A connection that breaks is not the end: the shim lives, and the run continues.
func TestGrokRunContinuesAfterABreak(t *testing.T) {
	h := &grokHome{}
	b, bin := newGrokSite(t, h)
	d := startShim(t, b, bin)
	d.ask("one", "answer to one")
	for range 3 {
		b.cut()
		time.Sleep(300 * time.Millisecond)
	}
	d.ask("two", "answer to one+two")
	s := b.ex.Session(t)
	if len(h.ends) != 0 || len(s.Signals()) != 0 || s.Starts() != 1 {
		t.Fatalf("ends %d, %s", len(h.ends), s)
	}
	d.end()
	if how := wait(t, "end of Grok", h.ends); how != "alone" {
		t.Fatalf("Grok ended with %s, want alone", how)
	}
}

// A Grok that does not end after its input gets the normal stop, some seconds later.
func TestGrokThatHangsIsStopped(t *testing.T) {
	h := &grokHome{onEOF: func(p *fakeexecd.Proc) { <-p.Signals }}
	b, bin := newGrokSite(t, h)
	d := startShim(t, b, bin)
	d.ask("one", "answer to one")
	d.end()
	if code := wait(t, "end of the run", b.exits); code != -1 && code != 0 {
		t.Fatalf("exit %d", code)
	}
	if s := b.ex.Session(t).Signals(); fmt.Sprint(s) != "[SIGTERM]" {
		t.Fatalf("signals %v", s)
	}
}
