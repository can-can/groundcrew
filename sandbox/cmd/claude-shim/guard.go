package main

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/runclient"
)

// guardArg starts the shim only to end a run whose shim was killed:
// "claude-shim --shim-guard".
const guardArg = "--shim-guard"

const (
	// guardAnswered and guardEnd are lines from the shim to its guard. Each other
	// line is the ID of its run.
	guardAnswered = "answered"
	guardEnd      = "end"
	// grokEndTime is how long Grok has for its end after its input closed. It needs
	// about 0.1 seconds. Then the broker stops it.
	grokEndTime = 5 * time.Second
	// grokWait is how long a run waits for the end of the run before it. It is longer
	// than grokEndTime and a stop by the broker with SIGTERM.
	grokWait = 10 * time.Second
)

// guard is the process that ends the run of a shim that was killed.
//
// Multica closes the input of Grok when it has the answer, and kills the process group
// of the shim with SIGKILL in the next line of its code. The shim has no time to pass
// the end of the input on. To the broker, that looks like a broken connection: it
// waits for the client until the end of the lease, and then stops the program. So each
// Grok run has a guard, in a session of its own. The kernel closes the pipe from the
// shim when the shim dies, and the guard then ends the run in its place.
//
// The methods of a nil guard do nothing.
type guard struct {
	mu   sync.Mutex
	pipe io.WriteCloser
	once sync.Once
}

// startGuard gives the guard of a Grok run of the key, or nil when it does not start:
// then the lease of the broker ends a run whose shim was killed. It first waits for the
// end of the run before it, because two programs must not write the same session.
var startGuard = func(keyID string, env map[string]string) *guard {
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	cmd := exec.Command(self, guardArg)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	// Only these names: Multica 0.19 and later kills each process that has the
	// MULTICA_RUN_SCOPE of a run when the program of the run ends.
	for _, k := range []string{"BROKER_URL", "GC_TOKEN_FILE", "GC_ADAPTER_URL", "MULTICA_TASK_ID"} {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	if lock := lockRun(filepath.Join(os.TempDir(), "gc-grok-"+keyID+".lock"), grokWait); lock != nil {
		// The guard has the lock until it ends, also when the shim is killed.
		defer lock.Close()
		cmd.ExtraFiles = []*os.File{lock}
	}
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return nil
	}
	if cmd.Start() != nil {
		return nil
	}
	_ = cmd.Process.Release()
	return &guard{pipe: pipe}
}

// lockRun takes the lock at path, or gives nil after the time limit.
func lockRun(path string, limit time.Duration) *os.File {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil
	}
	for end := time.Now().Add(limit); ; time.Sleep(20 * time.Millisecond) {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return f
		}
		if !time.Now().Before(end) {
			f.Close()
			return nil
		}
	}
}

func (g *guard) tell(line string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	_, _ = io.WriteString(g.pipe, line+"\n")
}

// started is runclient.Client.OnStart.
func (g *guard) started(runID string) { g.tell(runID) }

// end tells the guard that the shim ends by itself: there is nothing to do.
func (g *guard) end() {
	g.tell(guardEnd)
	if g != nil {
		g.pipe.Close()
	}
}

// output is out, and tells the guard about the first output.
func (g *guard) output(out io.Writer) io.Writer {
	if g == nil {
		return out
	}
	return writerFunc(func(b []byte) (int, error) {
		g.once.Do(func() { g.tell(guardAnswered) })
		return out.Write(b)
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

// runGuard is the process of the guard. It reads the lines of the shim from pipe.
func runGuard(pipe io.Reader, env map[string]string, endTime time.Duration) error {
	id, answered := "", false
	for sc := bufio.NewScanner(pipe); sc.Scan(); {
		switch l := sc.Text(); l {
		case guardEnd:
			return nil
		case guardAnswered:
			answered = true
		default:
			id, answered = l, false
		}
	}
	// The shim was killed. It did not tell the adapter that the run ended.
	defer forgetToken(env)
	if id == "" {
		return nil
	}
	tok, err := os.ReadFile(env["GC_TOKEN_FILE"])
	if err != nil {
		return err
	}
	c := runclient.Client{URL: env["BROKER_URL"], Token: strings.TrimSpace(string(tok))}
	if answered { // without an answer, a connection could be the one that starts the program
		ctx, cancel := context.WithTimeout(context.Background(), endTime)
		defer cancel()
		c.Leave = ctx.Done()
		// The guard is now the client of the run, with an input that is at its end.
		if _, err := c.Resume(strings.NewReader(""), io.Discard, io.Discard, id, runclient.Position{}, nil); err == nil {
			return nil
		}
	}
	return c.Stop(id)
}
