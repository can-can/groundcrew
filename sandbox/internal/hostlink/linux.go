package hostlink

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Linux is the Runner of a Linux machine. There is no VM below it: the machine
// itself is the place of the jobs, and a command runs as the user of the host
// agent, in its home folder. The broker sees one place that is always on. Its
// folder is gc-jobs, and the file .place in it has its name.
type Linux struct {
	Home string // "": the home folder of the user
}

// killWait is the time between TERM and KILL.
const killWait = 5 * time.Second

func (l *Linux) home() string { return cmp.Or(l.Home, os.Getenv("HOME")) }

func (l *Linux) jobs() string { return filepath.Join(l.home(), "gc-jobs") }

func (l *Linux) placeFile() string { return filepath.Join(l.jobs(), ".place") }

// place gives the name of the place ("": there is none).
func (l *Linux) place() (string, error) {
	b, err := os.ReadFile(l.placeFile())
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(b)), err
}

// Gate does the commands for a VM with the folder of the jobs. A stop does
// nothing: the machine is not a VM of the broker.
func (l *Linux) Gate(_ context.Context, verb, name string, _, _ int) (string, error) {
	have, err := l.place()
	if err != nil {
		return "", err
	}
	if verb != "list" && !VMNameRe.MatchString(name) {
		return "", errors.New("bad VM name")
	}
	switch verb {
	case "list":
		if have == "" {
			return "", nil
		}
		return have + " running\n", nil
	case "create":
		if have != "" && have != name {
			return "", fmt.Errorf("this machine has the place %s already", have)
		}
		if err := os.MkdirAll(l.jobs(), 0o700); err != nil {
			return "", err
		}
		return "", os.WriteFile(l.placeFile(), []byte(name+"\n"), 0o600)
	case "start":
		if have != name {
			return "", fmt.Errorf("this machine has no place %s", name)
		}
		return "", nil
	case "stop":
		return "", nil
	case "delete":
		if have != name {
			return "", nil
		}
		return "", l.delete()
	}
	return "", fmt.Errorf("command %q is not allowed", verb)
}

// delete removes the folder of the jobs. The place goes last: a delete that
// breaks off runs again.
func (l *Linux) delete() error {
	entries, err := os.ReadDir(l.jobs())
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == filepath.Base(l.placeFile()) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(l.jobs(), e.Name())); err != nil {
			return err
		}
	}
	return os.RemoveAll(l.jobs())
}

// Exec starts a command in its own process group.
func (l *Linux) Exec(_ context.Context, vm, command string) (Proc, error) {
	have, err := l.place()
	if err != nil {
		return nil, err
	}
	if !VMNameRe.MatchString(vm) || have != vm {
		return nil, fmt.Errorf("this machine has no place %s", vm)
	}
	// No context: the command ends by itself or by Kill.
	cmd := exec.Command("/bin/bash", "-c", command)
	cmd.Dir = l.home()
	cmd.Env = append(os.Environ(), "HOME="+l.home())
	if os.Getenv("LANG") == "" { // a service has none
		cmd.Env = append(cmd.Env, "LANG=C.UTF-8")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
		return nil, err
	}
	return &linuxProc{cmd: cmd, in: in, out: out, err: errp, ended: make(chan struct{})}, nil
}

type linuxProc struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	out, err io.Reader
	kill     sync.Once
	ended    chan struct{} // Wait has the result
}

func (p *linuxProc) Stdin() io.WriteCloser { return p.in }
func (p *linuxProc) Stdout() io.Reader     { return p.out }
func (p *linuxProc) Stderr() io.Reader     { return p.err }

func (p *linuxProc) Wait() (int, error) {
	err := p.cmd.Wait()
	close(p.ended)
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if c := ee.ExitCode(); c >= 0 {
			return c, nil
		}
		return 137, nil // a signal ended it
	}
	return -1, err
}

// Kill stops the process group of the command. A job is in a group of its own
// (vmLaunch of the broker), so it continues when the command that follows it
// stops.
func (p *linuxProc) Kill() {
	p.kill.Do(func() {
		select {
		case <-p.ended:
			return // the process ID can belong to a different process now
		default:
		}
		group := -p.cmd.Process.Pid
		_ = syscall.Kill(group, syscall.SIGTERM)
		select {
		case <-p.ended:
		case <-time.After(killWait):
			_ = syscall.Kill(group, syscall.SIGKILL)
		}
	})
}
