package broker

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
)

// AgentGate is the VMGate of a Mac. Its host agent (gc-host) connects to
// the broker; there is no SSH and the broker has no key for the Mac. The host
// agent runs tart there, and commands in a VM go through "tart exec".
type AgentGate struct {
	Link *hostlink.Server
	Host string // the name of the Mac at the broker
	// Size gives the size of a new VM. The gate asks for each new VM, so a
	// change is good for the next one. diskGB 0: the size of the base image.
	Size func() (cpu, memoryMB, diskGB int)
}

// Online reports if the host agent of this Mac is connected.
func (g *AgentGate) Online() bool { return g.Link.Connected(g.Host) }

func (g *AgentGate) List(ctx context.Context) ([]VMInfo, error) {
	out, err := g.Link.Gate(ctx, g.Host, "list", "", 0, 0)
	if err != nil {
		return nil, err
	}
	var vms []VMInfo
	for _, ln := range strings.Split(out, "\n") {
		f := strings.Fields(ln)
		if len(f) == 2 && vmNameRe.MatchString(f[0]) {
			vms = append(vms, VMInfo{Name: f[0], Running: f[1] == "running"})
		}
	}
	return vms, nil
}

func (g *AgentGate) Create(ctx context.Context, name string) error {
	cpu, memoryMB, diskGB := g.Size()
	return g.Link.Create(ctx, g.Host, name, cpu, memoryMB, diskGB)
}

func (g *AgentGate) verb(ctx context.Context, verb, name string) error {
	_, err := g.Link.Gate(ctx, g.Host, verb, name, 0, 0)
	return err
}

func (g *AgentGate) Start(ctx context.Context, name string) error { return g.verb(ctx, "start", name) }
func (g *AgentGate) Stop(ctx context.Context, name string) error  { return g.verb(ctx, "stop", name) }
func (g *AgentGate) Delete(ctx context.Context, name string) error {
	return g.verb(ctx, "delete", name)
}

// Dial makes no connection: each command in the VM gets its own stream.
func (g *AgentGate) Dial(_ context.Context, name string) (VMConn, error) {
	if err := checkVMName(name); err != nil {
		return nil, err
	}
	return &agentVMConn{g: g, vm: name}, nil
}

type agentVMConn struct {
	g  *AgentGate
	vm string
}

func (c *agentVMConn) Run(ctx context.Context, cmd string, stdin io.Reader) ([]byte, error) {
	e, err := c.g.Link.Exec(ctx, c.g.Host, c.vm, cmd)
	if err != nil {
		return nil, err
	}
	defer e.Close()
	stop := context.AfterFunc(ctx, func() { e.Close() })
	defer stop()
	go func() {
		if stdin != nil {
			_, _ = io.Copy(e.Stdin(), stdin)
		}
		_ = e.Stdin().Close()
	}()
	var stderr limitedBuf
	errDone := make(chan struct{})
	go func() { _, _ = io.Copy(&stderr, e.Stderr()); close(errDone) }()
	out, _ := io.ReadAll(e.Stdout())
	<-errDone
	code, err := e.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err == nil && code != 0 {
		err = fmt.Errorf("exit status %d", code)
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return out, fmt.Errorf("%w: %s", err, msg)
		}
		return out, err
	}
	return out, nil
}

func (c *agentVMConn) Start(cmd string) (VMProc, error) {
	e, err := c.g.Link.Exec(context.Background(), c.g.Host, c.vm, cmd)
	if err != nil {
		return nil, err // not a nil *ExecStream in the interface
	}
	return e, nil
}

func (c *agentVMConn) Close() error { return nil }

// AgentInfo gives the version and the verbs of the host agent of this Mac.
func (g *AgentGate) AgentInfo(ctx context.Context) (hostlink.AgentInfo, error) {
	return g.Link.AgentInfo(ctx, g.Host)
}

// ImageStatus gives the state of the VM image of this Mac.
func (g *AgentGate) ImageStatus(ctx context.Context) (hostlink.ImageStatus, error) {
	return g.Link.ImageStatus(ctx, g.Host)
}

// ImageBuild starts the build of the VM image when there is no image and no
// build runs. It does not wait for the end.
func (g *AgentGate) ImageBuild(ctx context.Context) (hostlink.ImageStatus, error) {
	return g.Link.ImageBuild(ctx, g.Host)
}
