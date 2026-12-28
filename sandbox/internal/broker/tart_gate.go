package broker

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"sync"
)

// VMInfo is one issue VM on the Tart host.
type VMInfo struct {
	Name    string
	Running bool
}

// VMGate controls the build VMs on one Mac. The real one is AgentGate: it
// talks to the host agent (gc-host) of the Mac.
type VMGate interface {
	List(ctx context.Context) ([]VMInfo, error)
	Create(ctx context.Context, name string) error
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
	Delete(ctx context.Context, name string) error
	// Dial opens a connection into the running VM.
	Dial(ctx context.Context, name string) (VMConn, error)
}

// VMConn runs commands in one VM, as the VM user, in its home folder.
type VMConn interface {
	// Run runs a short command with stdin and returns its stdout.
	Run(ctx context.Context, cmd string, stdin io.Reader) ([]byte, error)
	// Start starts a long command with pipes.
	Start(cmd string) (VMProc, error)
	Close() error
}

// VMProc is a command that runs in a VM.
type VMProc interface {
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Stderr() io.Reader
	// Wait returns the exit code (-1 if the VM gave none).
	Wait() (int, error)
	Close() error
}

var vmNameRe = regexp.MustCompile(`^gc-[0-9a-f]{16}$`)

func checkVMName(name string) error {
	if !vmNameRe.MatchString(name) {
		return fmt.Errorf("invalid VM name %q", name)
	}
	return nil
}

// limitedBuf keeps the first 2 KiB written to it.
type limitedBuf struct {
	mu sync.Mutex
	b  []byte
}

func (l *limitedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := 2048 - len(l.b); room > 0 {
		l.b = append(l.b, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

func (l *limitedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.b)
}
