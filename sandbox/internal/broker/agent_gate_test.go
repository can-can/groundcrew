package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
)

const agVM = "gc-00000000000000aa"

// newAgentGate makes the full path of a macOS job with no SSH: AgentGate, the
// host link, the host agent, and the Tart runner with a fake tart program
// that runs the commands on this machine.
func newAgentGate(t *testing.T) (*AgentGate, string) {
	t.Helper()
	srv := &hostlink.Server{Tokens: map[string][sha256.Size]byte{"mini": hostlink.TokenHash("tok")}, OpenTimeout: 2 * time.Second}
	ts := httptest.NewTLSServer(srv.Handler())
	t.Cleanup(ts.Close)
	_, d := startHostAgent(t, srv, ts, "mini", "tok")
	return &AgentGate{Link: srv, Host: "mini", Size: func() (int, int, int) { return 4, 8192, 0 }}, d
}

// startHostAgent connects a host agent to the TLS server ts.
func startHostAgent(t *testing.T, srv *hostlink.Server, ts *httptest.Server, name, token string) (stop func(), dir string) {
	t.Helper()
	sum := sha256.Sum256(ts.Certificate().Raw)
	return startHostAgentAt(t, srv, ts.Listener.Addr().String(), hex.EncodeToString(sum[:]), name, token)
}

// startHostAgentAt connects the host agent of a Mac with a fake tart program. It
// gives a function that stops the agent, and the folder of the fake tart.
func startHostAgentAt(t *testing.T, srv *hostlink.Server, addr, cert, name, token string) (stop func(), dir string) {
	t.Helper()
	d := t.TempDir()
	for _, sub := range []string{"vms", "home", "logs"} {
		if err := os.MkdirAll(filepath.Join(d, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FAKE_TART_DIR", d)
	if err := os.WriteFile(filepath.Join(d, "vms", "gc-base"), []byte("stopped\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin, _ := filepath.Abs("../hostlink/testdata/fake-tart")
	a := &hostlink.Agent{Name: name, BrokerAddr: addr, Token: token, TokenStore: "memory", CertSHA256: cert,
		Runner: &hostlink.Tart{Bin: bin, LogDir: filepath.Join(d, "logs"), RunPrefix: []string{}, Poll: 20 * time.Millisecond, Logf: t.Logf},
		Logf:   t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = a.Run(ctx); close(done) }()
	stop = func() { cancel(); <-done }
	t.Cleanup(stop)
	for i := 0; !srv.Connected(name); i++ {
		if i > 300 {
			t.Fatal("the host agent did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return stop, d
}

func TestAgentGateIsAVMGate(t *testing.T) {
	g, d := newAgentGate(t)
	var _ VMGate = g
	ctx := context.Background()
	if err := g.Create(ctx, agVM); err != nil {
		t.Fatal(err)
	}
	if err := g.Start(ctx, agVM); err != nil {
		t.Fatal(err)
	}
	vms, err := g.List(ctx)
	if err != nil || len(vms) != 1 || vms[0] != (VMInfo{Name: agVM, Running: true}) {
		t.Fatalf("%+v %v", vms, err)
	}
	calls, _ := os.ReadFile(filepath.Join(d, "calls"))
	if !strings.Contains(string(calls), "set "+agVM+" --cpu 4 --memory 8192\n") {
		t.Fatalf("calls:\n%s", calls)
	}
	if err := g.Stop(ctx, agVM); err != nil {
		t.Fatal(err)
	}
	if vms, _ := g.List(ctx); len(vms) != 1 || vms[0].Running {
		t.Fatalf("after stop: %+v", vms)
	}
	if err := g.Delete(ctx, agVM); err != nil {
		t.Fatal(err)
	}
	if vms, _ := g.List(ctx); len(vms) != 0 {
		t.Fatalf("after delete: %+v", vms)
	}
	if err := g.Start(ctx, "gc-base"); err == nil {
		t.Fatal("a name that is not an issue VM was accepted")
	}
}

func agentConn(t *testing.T) VMConn {
	t.Helper()
	g, _ := newAgentGate(t)
	ctx := context.Background()
	if err := g.Create(ctx, agVM); err != nil {
		t.Fatal(err)
	}
	if err := g.Start(ctx, agVM); err != nil {
		t.Fatal(err)
	}
	c, err := g.Dial(ctx, agVM)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestAgentVMConnRun(t *testing.T) {
	c := agentConn(t)
	ctx := context.Background()
	// A shell line, as the broker code gives to SSH today: paths from the home folder.
	if _, err := c.Run(ctx, "mkdir -p gc-jobs/tmp && umask 077 && cat > gc-jobs/tmp/x.patch", strings.NewReader("the patch\n")); err != nil {
		t.Fatal(err)
	}
	out, err := c.Run(ctx, "cat gc-jobs/tmp/x.patch", nil)
	if err != nil || string(out) != "the patch\n" {
		t.Fatalf("%q %v", out, err)
	}
	out, err = c.Run(ctx, "echo partial; echo the reason >&2; exit 3", nil)
	if err == nil || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "the reason") || string(out) != "partial\n" {
		t.Fatalf("%q %v", out, err)
	}
	// A command with much output and input at the same time does not block.
	big := bytes.Repeat([]byte("0123456789abcdef"), 1<<16)
	out, err = c.Run(ctx, "cat", bytes.NewReader(big))
	if err != nil || !bytes.Equal(out, big) {
		t.Fatalf("%d bytes back, %v", len(out), err)
	}
}

func TestAgentVMConnRunStopsWithTheContext(t *testing.T) {
	c := agentConn(t)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Run(ctx, "sleep 30444", nil)
	if err != context.DeadlineExceeded {
		t.Fatalf("%v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("Run did not return at the time limit")
	}
}

func TestAgentVMConnStart(t *testing.T) {
	c := agentConn(t)
	p, err := c.Start(`read -r a; echo "out $a"; echo "err $a" >&2; exit 5`)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	go func() { _, _ = io.WriteString(p.Stdin(), "x\n"); p.Stdin().Close() }()
	errc := make(chan string, 1)
	go func() { b, _ := io.ReadAll(p.Stderr()); errc <- string(b) }()
	out, _ := io.ReadAll(p.Stdout())
	code, err := p.Wait()
	if string(out) != "out x\n" || <-errc != "err x\n" || code != 5 || err != nil {
		t.Fatalf("out %q code %d %v", out, code, err)
	}
}

func TestAgentGateHostNotConnected(t *testing.T) {
	g := &AgentGate{Link: &hostlink.Server{}, Host: "mini"}
	_, err := g.List(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Mac mini is not connected") {
		t.Fatalf("%v", err)
	}
	c, err := g.Dial(context.Background(), agVM)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Run(context.Background(), "true", nil); err == nil || !strings.Contains(err.Error(), "Mac mini is not connected") {
		t.Fatalf("%v", err)
	}
	if g.Online() {
		t.Fatal("Online is true with no host agent")
	}
}

// A new build VM gets the disk size of the gate: the host agent runs
// "tart set --disk-size" after the clone. With no size, it does not.
func TestAgentGateSetsTheDiskOfANewVM(t *testing.T) {
	g, d := newAgentGate(t)
	ctx := context.Background()
	if err := g.Create(ctx, agVM); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(d, "calls"))
	if strings.Contains(string(b), "--disk-size") {
		t.Fatalf("a disk size with no setting:\n%s", b)
	}
	g.Size = func() (int, int, int) { return 4, 8192, 250 }
	if err := g.Create(ctx, "gc-00000000000000bb"); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(d, "calls"))
	if !strings.Contains(string(b), "clone gc-base gc-00000000000000bb\n") || !strings.Contains(string(b), "set gc-00000000000000bb --disk-size 250\n") {
		t.Fatalf("calls:\n%s", b)
	}
	// The host agent refuses a size that is not possible.
	g.Size = func() (int, int, int) { return 4, 8192, 5 }
	if err := g.Create(ctx, "gc-00000000000000cc"); err == nil || !strings.Contains(err.Error(), "bad disk value") {
		t.Fatalf("error %v", err)
	}
}

// The broker asks this Mac about its host agent and its VM image.
func TestAgentGateImage(t *testing.T) {
	g, _ := newAgentGate(t)
	ctx := context.Background()
	if info, err := g.AgentInfo(ctx); err != nil || info.Old() {
		t.Fatalf("%+v %v", info, err)
	}
	// The image is there: the two verbs say so, and no build starts.
	for _, f := range []func(context.Context) (hostlink.ImageStatus, error){g.ImageStatus, g.ImageBuild} {
		if st, err := f(ctx); err != nil || st.State != hostlink.ImageReady {
			t.Fatalf("%+v %v", st, err)
		}
	}
}
