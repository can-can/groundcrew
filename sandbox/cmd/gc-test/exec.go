package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var errTimeout = errors.New("the time limit")

// command is one program that the runner starts. The program gets its own
// process group, so a time limit or a cancel stops its children also.
type command struct {
	name  string
	args  []string
	dir   string
	env   []string      // added to the environment
	log   string        // file for stdout and stderr ("": returned)
	limit time.Duration // 0: 2 minutes
}

// do runs c and gives its output (stdout and stderr; with a log file, the
// output is in the file only). The code is -1 when the program did not end
// by itself.
func (r *runner) do(ctx context.Context, c command) (out string, code int, err error) {
	limit := c.limit
	if limit == 0 {
		limit = 2 * time.Minute
	}
	x := exec.Command(c.name, c.args...)
	x.Dir = c.dir
	if x.Dir == "" {
		x.Dir = r.root
	}
	x.Env = append(os.Environ(), c.env...)
	x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	x.WaitDelay = 5 * time.Second
	var buf bytes.Buffer
	var w io.Writer = &buf
	if c.log != "" {
		if err := os.MkdirAll(filepath.Dir(c.log), 0o755); err != nil {
			return "", -1, err
		}
		f, err := os.OpenFile(c.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return "", -1, err
		}
		defer f.Close()
		w = f
	}
	x.Stdout, x.Stderr = w, w
	if err := x.Start(); err != nil {
		return "", -1, err
	}
	done := make(chan error, 1)
	go func() { done <- x.Wait() }()
	t := time.NewTimer(limit)
	defer t.Stop()
	var why error
	select {
	case err = <-done:
	case <-t.C:
		why = fmt.Errorf("%w of %s", errTimeout, limit)
	case <-ctx.Done():
		why = ctx.Err()
	}
	if why != nil {
		killGroup(x.Process.Pid, done)
		if c.log != "" {
			fmt.Fprintf(w, "\ngc-test: stopped %s: %v\n", filepath.Base(c.name), why)
		}
		return buf.String(), -1, why
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
		return buf.String(), 0, nil
	case errors.As(err, &ee):
		return buf.String(), ee.ExitCode(), nil
	case errors.Is(err, exec.ErrWaitDelay):
		return buf.String(), x.ProcessState.ExitCode(), nil
	}
	return buf.String(), -1, err
}

// killGroup stops a process group: first with TERM, then with KILL.
func killGroup(pid int, done <-chan error) {
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-done
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL) // a child that did not stop
}

// xcrun runs a short xcrun command. An exit code that is not 0 is an error.
func (r *runner) xcrun(ctx context.Context, limit time.Duration, args ...string) (string, error) {
	out, code, err := r.do(ctx, command{name: "xcrun", args: args, limit: limit})
	if err == nil && code != 0 {
		err = fmt.Errorf("xcrun %s: exit %d: %s", strings.Join(args, " "), code, tail(out, 300))
	}
	return out, err
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = "..." + strings.ToValidUTF8(s[len(s)-n:], "")
	}
	return s
}

// lines reads the lines of a file (a long line is cut).
func lines(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	rd := bufio.NewReaderSize(f, 64<<10)
	for {
		b, isPrefix, err := rd.ReadLine()
		if err != nil {
			return out
		}
		out = append(out, string(b))
		for isPrefix && err == nil {
			_, isPrefix, err = rd.ReadLine()
		}
	}
}
