package hostlink

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Tart is the Runner that uses the tart program on this Mac. It never gives
// text from the broker to a shell on the Mac: a VM name is one argument of
// tart, and a command for a VM is one argument of bash in the VM. The build of
// the VM image uses only the scripts in this program (imagebuild.go).
type Tart struct {
	Bin    string // the tart program
	Base   string // the base image (default gc-base)
	LogDir string // the output of "tart run" of each VM
	// RunPrefix is put before "tart run" and before the build of the VM image
	// (nil: caffeinate -i, so the Mac does not sleep while they run).
	RunPrefix []string
	StartWait time.Duration // limit for a VM start (default 180 s)
	EarlyExit time.Duration // after this time, a VM that does not run has failed (default 10 s)
	Poll      time.Duration // default 1 s
	PidDir    string        // folder in the VM for the process ID files (default /tmp)
	// ImageSilence: a build of the VM image with no output for this time is
	// stopped (default 2 h).
	ImageSilence time.Duration
	Logf         func(format string, a ...any)

	imageMu      sync.Mutex // one request about the VM image at a time
	imageWatched imageRun   // the build that has a watcher
}

func (t *Tart) logf(format string, v ...any) {
	if t.Logf != nil {
		t.Logf(format, v...)
		return
	}
	log.Printf(format, v...)
}

func (t *Tart) base() string {
	if t.Base != "" {
		return t.Base
	}
	return "gc-base"
}

func (t *Tart) runPrefix() []string {
	if t.RunPrefix == nil {
		return []string{"/usr/bin/caffeinate", "-i"}
	}
	return append([]string{}, t.RunPrefix...)
}

// tart runs one tart command and returns its stdout.
func (t *Tart) tart(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, t.Bin, args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		return out.String(), fmt.Errorf("tart %s: %v: %s", args[0], err, msg)
	}
	return out.String(), nil
}

// states returns the state (running, stopped, suspended) of each local VM.
func (t *Tart) states(ctx context.Context) (map[string]string, []string, error) {
	out, err := t.tart(ctx, "list", "--source", "local")
	if err != nil {
		return nil, nil, err
	}
	m := map[string]string{}
	var names []string
	for _, ln := range strings.Split(out, "\n") {
		f := strings.Fields(ln)
		if len(f) >= 3 && f[0] == "local" {
			m[f[1]] = f[len(f)-1]
			names = append(names, f[1])
		}
	}
	return m, names, nil
}

func (t *Tart) Gate(ctx context.Context, verb, name string, cpu, memMB int) (string, error) {
	if !gateVerbs[verb] {
		return "", fmt.Errorf("command %q is not allowed", verb)
	}
	if verb != "list" && !VMNameRe.MatchString(name) {
		return "", errors.New("bad VM name")
	}
	st, names, err := t.states(ctx)
	if err != nil {
		return "", err
	}
	switch verb {
	case "list":
		var b strings.Builder
		for _, n := range names {
			if VMNameRe.MatchString(n) {
				b.WriteString(n + " " + st[n] + "\n")
			}
		}
		return b.String(), nil
	case "create":
		if cpu < 1 || cpu > 99 || memMB < 1024 || memMB > 999999 {
			return "", errors.New("bad CPU or memory value")
		}
		if st[name] != "" {
			return "", fmt.Errorf("VM %s exists", name)
		}
		if st[t.base()] == "" {
			return "", fmt.Errorf("no base image %s", t.base())
		}
		if _, err := t.tart(ctx, "clone", t.base(), name); err != nil {
			return "", err
		}
		if _, err := t.tart(ctx, "set", name, "--cpu", strconv.Itoa(cpu), "--memory", strconv.Itoa(memMB)); err != nil {
			return "", err
		}
	case "start":
		if st[name] == "" {
			return "", fmt.Errorf("no VM %s", name)
		}
		if err := t.start(ctx, name, st[name] == "running"); err != nil {
			return "", err
		}
	case "stop":
		if st[name] == "running" {
			// Flush the guest disk first: the checkouts of the jobs are in the VM.
			_, _ = t.tart(ctx, "exec", name, "/bin/sync")
			_, _ = t.tart(ctx, "stop", "--timeout", "60", name)
		}
	case "delete":
		if st[name] != "" {
			_, _ = t.tart(ctx, "stop", "--timeout", "30", name)
			if _, err := t.tart(ctx, "delete", name); err != nil {
				return "", err
			}
		}
	}
	return "ok\n", nil
}

// GrowDisk sets the disk of a VM that is stopped to gb GB. Tart only makes a
// disk bigger, and macOS in the VM makes its volume bigger at the next start.
func (t *Tart) GrowDisk(ctx context.Context, name string, gb int) {
	if !VMNameRe.MatchString(name) || gb < 20 || gb > 4000 {
		return
	}
	if _, err := t.tart(ctx, "set", name, "--disk-size", strconv.Itoa(gb)); err != nil {
		t.logf("host agent: the disk of VM %s stays at the size of the base image: %v", name, err)
	}
}

// start starts the VM if it does not run, then waits until a command in the
// VM gets an answer (the guest agent is ready).
func (t *Tart) start(ctx context.Context, name string, running bool) error {
	logPath := filepath.Join(t.LogDir, name+".log")
	if !running {
		if err := os.MkdirAll(t.LogDir, 0o755); err != nil {
			return err
		}
		lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		argv := append(t.runPrefix(), t.Bin, "run", name, "--no-graphics", "--no-audio", "--no-clipboard")
		// Not CommandContext: the VM runs after this call, and after a
		// restart of the host agent (its own process group).
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stdout, cmd.Stderr = lf, lf
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		err = cmd.Start()
		lf.Close()
		if err != nil {
			return fmt.Errorf("start VM %s: %w", name, err)
		}
		go func() { _ = cmd.Wait() }()
	}
	poll := or(t.Poll, time.Second)
	begin := time.Now()
	limit := or(t.StartWait, 180*time.Second)
	for {
		ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := t.tart(ectx, "exec", name, "/usr/bin/true")
		cancel()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(begin) > or(t.EarlyExit, 10*time.Second) {
			if st, _, err := t.states(ctx); err == nil && st[name] != "running" {
				// "tart run" ended (for example: the limit of 2 macOS VMs).
				b, _ := os.ReadFile(logPath)
				if len(b) > 400 {
					b = b[len(b)-400:]
				}
				return fmt.Errorf("VM %s did not start: %s", name, strings.Join(strings.Fields(string(b)), " "))
			}
		}
		if time.Since(begin) > limit {
			return fmt.Errorf("VM %s did not answer in %s", name, limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

// execWrap runs in the VM as: bash -c execWrap <pid file> <command>. It
// writes its process ID, so Kill can find the process tree.
const execWrap = `echo $$ > "$0.tmp" && mv "$0.tmp" "$0"; /bin/bash -c "$1"; rc=$?; rm -f "$0"; exit $rc`

// killTree runs in the VM as: bash -c killTree <pid file>. A stop can come
// before the wrapper wrote the file, so it waits a short time for the file.
const killTree = `for i in 1 2 3 4 5 6 7 8 9 10; do [ -s "$0" ] && break; sleep 0.3; done
p=$(cat "$0" 2>/dev/null) || exit 0
[ -n "$p" ] || exit 0
tree() { echo "$1"; for c in $(pgrep -P "$1" 2>/dev/null); do tree "$c"; done; }
all=$(tree "$p")
kill -TERM $all 2>/dev/null
for i in 1 2 3 4 5 6; do kill -0 $all 2>/dev/null || break; sleep 0.5; done
kill -KILL $all 2>/dev/null
rm -f "$0"; exit 0`

func (t *Tart) Exec(_ context.Context, vm, command string) (Proc, error) {
	if !VMNameRe.MatchString(vm) {
		return nil, errors.New("bad VM name")
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	dir := t.PidDir
	if dir == "" {
		dir = "/tmp"
	}
	pidFile := dir + "/gc-exec-" + hex.EncodeToString(b) + ".pid"
	// No context: the command ends by itself or by Kill.
	cmd := exec.Command(t.Bin, "exec", "-i", vm, "/bin/bash", "-c", execWrap, pidFile, command)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	errp, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("tart exec: %w", err)
	}
	return &tartProc{t: t, vm: vm, pidFile: pidFile, cmd: cmd, in: in, out: out, err: errp}, nil
}

type tartProc struct {
	t        *Tart
	vm       string
	pidFile  string
	cmd      *exec.Cmd
	in       io.WriteCloser
	out, err io.Reader
	kill     sync.Once
}

func (p *tartProc) Stdin() io.WriteCloser { return p.in }
func (p *tartProc) Stdout() io.Reader     { return p.out }
func (p *tartProc) Stderr() io.Reader     { return p.err }

func (p *tartProc) Wait() (int, error) {
	err := p.cmd.Wait()
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if c := ee.ExitCode(); c >= 0 {
			return c, nil
		}
		return 137, nil // "tart exec" was killed
	}
	return -1, err
}

// Kill stops the process tree of the command in the VM, then "tart exec". A
// kill of "tart exec" alone leaves the command in the VM.
func (p *tartProc) Kill() {
	p.kill.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := p.t.tart(ctx, "exec", p.vm, "/bin/bash", "-c", killTree, p.pidFile); err != nil {
			p.t.logf("host agent: stop of a command in VM %s: %v", p.vm, err)
		}
		_ = p.cmd.Process.Kill()
	})
}
