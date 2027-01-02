package hostlink

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testaddr"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// fakeRunner is a Runner with no tart. The command "cat" copies stdin to
// stdout; "fail7" writes to stdout and stderr and ends with code 7; "big N"
// writes N bytes of 'x'; "hang" runs until Kill.
type fakeRunner struct {
	mu     sync.Mutex
	gates  []string
	killed atomic.Int32
	// Kill goes on for killTime after the command ended.
	killTime  time.Duration
	killEnded atomic.Int32
}

func (f *fakeRunner) Gate(_ context.Context, verb, name string, cpu, mem int) (string, error) {
	f.mu.Lock()
	f.gates = append(f.gates, fmt.Sprintf("%s %s %d %d", verb, name, cpu, mem))
	f.mu.Unlock()
	switch verb {
	case "list":
		return "gc-00000000000000aa running\n", nil
	case "delete":
		return "", errors.New("no VM " + name)
	}
	return "ok\n", nil
}

type fakeProc struct {
	f            *fakeRunner
	inR          *io.PipeReader
	inW          *io.PipeWriter
	outR, errR   *io.PipeReader
	outW, errW   *io.PipeWriter
	done         chan struct{}
	code         int
	killOnce     sync.Once
	killedSignal chan struct{}
}

func (p *fakeProc) Stdin() io.WriteCloser { return p.inW }
func (p *fakeProc) Stdout() io.Reader     { return p.outR }
func (p *fakeProc) Stderr() io.Reader     { return p.errR }
func (p *fakeProc) Wait() (int, error)    { <-p.done; return p.code, nil }
func (p *fakeProc) Kill() {
	p.killOnce.Do(func() {
		p.f.killed.Add(1)
		close(p.killedSignal)
		p.inR.CloseWithError(io.ErrClosedPipe)
		p.outR.CloseWithError(io.ErrClosedPipe)
		time.Sleep(p.f.killTime)
		p.f.killEnded.Add(1)
	})
}

func (f *fakeRunner) Exec(_ context.Context, vm, cmd string) (Proc, error) {
	if cmd == "nostart" {
		return nil, errors.New("VM " + vm + " does not run")
	}
	p := &fakeProc{f: f, done: make(chan struct{}), killedSignal: make(chan struct{})}
	p.inR, p.inW = io.Pipe()
	p.outR, p.outW = io.Pipe()
	p.errR, p.errW = io.Pipe()
	go func() {
		defer close(p.done)
		defer p.outW.Close()
		defer p.errW.Close()
		switch {
		case cmd == "cat":
			_, _ = io.Copy(p.outW, p.inR)
		case cmd == "fail7":
			_, _ = io.WriteString(p.outW, "to out")
			_, _ = io.WriteString(p.errW, "to err")
			p.code = 7
		case strings.HasPrefix(cmd, "big "):
			var n int
			fmt.Sscanf(cmd, "big %d", &n)
			buf := bytes.Repeat([]byte("x"), 64<<10)
			for n > 0 {
				k := min(n, len(buf))
				if _, err := p.outW.Write(buf[:k]); err != nil {
					return
				}
				n -= k
			}
		case cmd == "hang":
			_, _ = io.WriteString(p.outW, "started\n")
			<-p.killedSignal
			p.code = 137
		}
	}()
	return p, nil
}

const vm = "gc-00000000000000aa"

type pair struct {
	srv    *Server
	ts     *httptest.Server
	runner *fakeRunner
	agent  *Agent
	done   chan error
}

func certSHA(ts *httptest.Server) string {
	s := sha256.Sum256(ts.Certificate().Raw)
	return hex.EncodeToString(s[:])
}

func newServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	srv := &Server{Tokens: map[string][sha256.Size]byte{"mini": TokenHash("secret-token")},
		OpenTimeout: 300 * time.Millisecond, PingEvery: 100 * time.Millisecond}
	ts := httptest.NewTLSServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts
}

func startAgent(t *testing.T, ts *httptest.Server, name, token, sha string, set ...func(*Agent)) (*Agent, *fakeRunner, chan error) {
	t.Helper()
	r := &fakeRunner{}
	a := &Agent{Name: name, BrokerAddr: ts.Listener.Addr().String(), Token: token, CertSHA256: sha,
		Runner: r, PingEvery: 100 * time.Millisecond, MinBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
		Logf: t.Logf}
	for _, f := range set {
		f(a)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return a, r, done
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for range 300 {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", what)
}

func newPair(t *testing.T) *pair {
	t.Helper()
	srv, ts := newServer(t)
	a, r, done := startAgent(t, ts, "mini", "secret-token", certSHA(ts))
	waitFor(t, "the agent connects", func() bool { return srv.Connected("mini") })
	return &pair{srv: srv, ts: ts, runner: r, agent: a, done: done}
}

func TestGateRoundTrip(t *testing.T) {
	p := newPair(t)
	ctx := context.Background()
	out, err := p.srv.Gate(ctx, "mini", "list", "", 0, 0)
	if err != nil || out != "gc-00000000000000aa running\n" {
		t.Fatalf("list: %q, %v", out, err)
	}
	if _, err := p.srv.Gate(ctx, "mini", "create", vm, 4, 8192); err != nil {
		t.Fatal(err)
	}
	p.runner.mu.Lock()
	got := strings.Join(p.runner.gates, "|")
	p.runner.mu.Unlock()
	if got != "list  0 0|create "+vm+" 4 8192" {
		t.Fatalf("runner calls: %s", got)
	}
	_, err = p.srv.Gate(ctx, "mini", "delete", vm, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "no VM "+vm) || !strings.Contains(err.Error(), "Mac mini") {
		t.Fatalf("delete error: %v", err)
	}
}

func TestGateRefusesBadInput(t *testing.T) {
	p := newPair(t)
	for _, c := range [][2]string{{"start", "gc-1; rm -rf /"}, {"start", ""}, {"connect", vm}, {"run", vm}} {
		if _, err := p.srv.Gate(context.Background(), "mini", c[0], c[1], 0, 0); err == nil {
			t.Fatalf("%v: no error", c)
		}
	}
	p.runner.mu.Lock()
	defer p.runner.mu.Unlock()
	if len(p.runner.gates) != 0 {
		t.Fatalf("the runner got: %v", p.runner.gates)
	}
}

// The host agent checks a message again: a broker with a defect (or a person
// with the broker key) cannot give it a name that is not a VM name.
func TestAgentChecksOpenMessages(t *testing.T) {
	a := &Agent{Runner: &fakeRunner{}}
	for _, o := range []Open{
		{Kind: "gate", Verb: "start", Name: "gc-base"},
		{Kind: "gate", Verb: "exec", Name: vm},
		{Kind: "exec", Name: "x", Cmd: "true"},
		{Kind: "exec", Name: vm, Cmd: ""},
		{Kind: "gate", Verb: "create", Name: vm, CPU: 0, MemoryMB: 8192},
		{Kind: "gate", Verb: "create", Name: vm, CPU: 4, MemoryMB: 100},
		{Kind: "shell", Name: vm},
	} {
		if a.check(o) == nil {
			t.Errorf("accepted: %+v", o)
		}
	}
	for _, o := range []Open{
		{Kind: "gate", Verb: "list"},
		{Kind: "gate", Verb: "create", Name: vm, CPU: 4, MemoryMB: 8192},
		{Kind: "exec", Name: vm, Cmd: "true"},
	} {
		if err := a.check(o); err != nil {
			t.Errorf("refused: %+v: %v", o, err)
		}
	}
}

func TestExecStreams(t *testing.T) {
	p := newPair(t)
	e, err := p.srv.Exec(context.Background(), "mini", vm, "fail7")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var out, errb []byte
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); out, _ = io.ReadAll(e.Stdout()) }()
	go func() { defer wg.Done(); errb, _ = io.ReadAll(e.Stderr()) }()
	wg.Wait()
	code, err := e.Wait()
	if string(out) != "to out" || string(errb) != "to err" || code != 7 || err != nil {
		t.Fatalf("out %q, err %q, code %d, %v", out, errb, code, err)
	}
}

func TestExecStdinAndEOF(t *testing.T) {
	p := newPair(t)
	e, err := p.srv.Exec(context.Background(), "mini", vm, "cat")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	go io.Copy(io.Discard, e.Stderr())
	go func() {
		_, _ = io.WriteString(e.Stdin(), "line 1\n")
		_, _ = io.WriteString(e.Stdin(), "line 2\n")
		e.Stdin().Close()
	}()
	out, _ := io.ReadAll(e.Stdout())
	code, err := e.Wait()
	if string(out) != "line 1\nline 2\n" || code != 0 || err != nil {
		t.Fatalf("out %q, code %d, %v", out, code, err)
	}
	if _, err := e.Stdin().Write([]byte("x")); err == nil {
		t.Fatal("a write after Close gave no error")
	}
}

func TestExecLargeDataBothWays(t *testing.T) {
	p := newPair(t)
	data := make([]byte, 20<<20)
	_, _ = rand.Read(data)
	want := sha256.Sum256(data)
	e, err := p.srv.Exec(context.Background(), "mini", vm, "cat")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	go io.Copy(io.Discard, e.Stderr())
	go func() {
		_, _ = e.Stdin().Write(data)
		e.Stdin().Close()
	}()
	h := sha256.New()
	n, _ := io.Copy(h, e.Stdout())
	if n != int64(len(data)) || !bytes.Equal(h.Sum(nil), want[:]) {
		t.Fatalf("got %d bytes, the hash is equal: %v", n, bytes.Equal(h.Sum(nil), want[:]))
	}
	if code, err := e.Wait(); code != 0 || err != nil {
		t.Fatalf("code %d, %v", code, err)
	}
}

func TestExecStartErrorComesBack(t *testing.T) {
	p := newPair(t)
	e, err := p.srv.Exec(context.Background(), "mini", vm, "nostart")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	go io.Copy(io.Discard, e.Stderr())
	_, _ = io.ReadAll(e.Stdout())
	code, err := e.Wait()
	if code != -1 || err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Fatalf("code %d, %v", code, err)
	}
}

func TestBrokerCloseKillsTheCommand(t *testing.T) {
	p := newPair(t)
	e, err := p.srv.Exec(context.Background(), "mini", vm, "hang")
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	if _, err := io.ReadFull(e.Stdout(), buf); err != nil || string(buf) != "started\n" {
		t.Fatalf("%q %v", buf, err)
	}
	e.Close()
	waitFor(t, "the host agent kills the command", func() bool { return p.runner.killed.Load() == 1 })
	if _, err := e.Wait(); err == nil {
		t.Fatal("Wait gave no error after Close")
	}
}

func TestWrongTokenRefused(t *testing.T) {
	srv, ts := newServer(t)
	_, _, done := startAgent(t, ts, "mini", "wrong", certSHA(ts))
	select {
	case err := <-done:
		done <- err
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not end")
	}
	if srv.Connected("mini") {
		t.Fatal("connected with a wrong token")
	}
}

func TestUnknownNameRefused(t *testing.T) {
	_, ts := newServer(t)
	_, _, done := startAgent(t, ts, "studio", "secret-token", certSHA(ts))
	select {
	case err := <-done:
		done <- err
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not end")
	}
}

func TestWrongCertificateRefused(t *testing.T) {
	srv, ts := newServer(t)
	_, _, done := startAgent(t, ts, "mini", "secret-token", strings.Repeat("ab", 32))
	select {
	case err := <-done:
		done <- err
		if !errors.Is(err, ErrWrongCert) {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not end")
	}
	if srv.Connected("mini") {
		t.Fatal("connected to a broker with a wrong certificate")
	}
}

func TestSecondAgentWithTheSameNameRefused(t *testing.T) {
	p := newPair(t)
	_, r2, _ := startAgent(t, p.ts, "mini", "secret-token", certSHA(p.ts))
	time.Sleep(300 * time.Millisecond)
	// The first agent stays; its runner gets the work.
	if _, err := p.srv.Gate(context.Background(), "mini", "start", vm, 0, 0); err != nil {
		t.Fatal(err)
	}
	p.runner.mu.Lock()
	n1 := len(p.runner.gates)
	p.runner.mu.Unlock()
	r2.mu.Lock()
	n2 := len(r2.gates)
	r2.mu.Unlock()
	if n1 != 1 || n2 != 0 {
		t.Fatalf("first agent got %d, second got %d", n1, n2)
	}
}

func TestNotConnected(t *testing.T) {
	srv, _ := newServer(t)
	_, err := srv.Gate(context.Background(), "mini", "list", "", 0, 0)
	var nc *ErrNotConnected
	if !errors.As(err, &nc) || err.Error() != "Mac mini is not connected" {
		t.Fatalf("%v", err)
	}
}

func TestAgentConnectsAgainAfterServerRestart(t *testing.T) {
	srv := &Server{Tokens: map[string][sha256.Size]byte{"mini": TokenHash("secret-token")}, PingEvery: 100 * time.Millisecond}
	ts := testaddr.Server(t, srv.Handler())
	ts.StartTLS()
	addr := ts.Listener.Addr().String()
	cert := ts.TLS.Certificates
	_, _, _ = startAgent(t, ts, "mini", "secret-token", certSHA(ts))
	waitFor(t, "first connection", func() bool { return srv.Connected("mini") })
	srv.Close() // a hijacked connection is not closed by the test server
	ts.Close()
	waitFor(t, "the server sees the disconnect", func() bool { return !srv.Connected("mini") })

	// A new broker process on the same address with the same certificate.
	srv2 := &Server{Tokens: srv.Tokens, PingEvery: 100 * time.Millisecond}
	var ln net.Listener
	var err error
	waitFor(t, "the port is free", func() bool { ln, err = net.Listen("tcp", addr); return err == nil })
	ts2 := &httptest.Server{Listener: ln, Config: &http.Server{Handler: srv2.Handler()}}
	ts2.TLS = ts.TLS.Clone()
	ts2.TLS.Certificates = cert
	ts2.StartTLS()
	defer ts2.Close()
	waitFor(t, "the agent connects again", func() bool { return srv2.Connected("mini") })
	if out, err := srv2.Gate(context.Background(), "mini", "list", "", 0, 0); err != nil || out == "" {
		t.Fatalf("list after the restart: %q %v", out, err)
	}
}

// An agent that dies after "open" never opens the stream.
func TestOpenWithNoStreamTimesOut(t *testing.T) {
	p := newPair(t)
	p.agent.dropOpens.Store(true)
	start := time.Now()
	_, err := p.srv.Gate(context.Background(), "mini", "list", "", 0, 0)
	if err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Fatalf("%v", err)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 2*time.Second {
		t.Fatalf("gave up after %s", d)
	}
	p.srv.mu.Lock()
	n := len(p.srv.pending)
	p.srv.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d streams still wait", n)
	}
}

// A dead network gives no close: each side must see the silence.
func TestSilentPeerIsDropped(t *testing.T) {
	p := newPair(t)
	p.agent.mute.Store(true) // the agent stops its keep-alive
	waitFor(t, "the broker drops the silent agent", func() bool { return !p.srv.Connected("mini") })
}

func TestOnConnectIsCalled(t *testing.T) {
	srv, ts := newServer(t)
	got := make(chan string, 1)
	srv.OnConnect = func(n string) { got <- n }
	startAgent(t, ts, "mini", "secret-token", certSHA(ts))
	select {
	case n := <-got:
		if n != "mini" {
			t.Fatal(n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("OnConnect was not called")
	}
}

func TestReadTokens(t *testing.T) {
	h := TokenHash("abc")
	p := t.TempDir() + "/tokens"
	good := "# name and SHA-256 of the token\nmini " + hex.EncodeToString(h[:]) + "\n\nstudio " + strings.Repeat("0f", 32) + "\n"
	if err := os.WriteFile(p, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := ReadTokens(p)
	if err != nil || len(m) != 2 || m["mini"] != h {
		t.Fatalf("%v %v", m, err)
	}
	for _, bad := range []string{"mini abc\n", "Mini " + strings.Repeat("0f", 32) + "\n", "mini\n",
		"mini " + strings.Repeat("0f", 32) + "\nmini " + strings.Repeat("0e", 32) + "\n"} {
		if err := os.WriteFile(p, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadTokens(p); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if _, err := ReadTokens(p + ".none"); err == nil {
		t.Error("a missing file gave no error")
	}
}

// A stop of the host agent (an update, a restart of the Mac) must not leave
// a command in a VM with no owner.
func TestStopOfTheAgentKillsItsCommands(t *testing.T) {
	srv, ts := newServer(t)
	r := &fakeRunner{killTime: 300 * time.Millisecond}
	a := &Agent{Name: "mini", BrokerAddr: ts.Listener.Addr().String(), Token: "secret-token", CertSHA256: certSHA(ts),
		Runner: r, PingEvery: 100 * time.Millisecond, Logf: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	waitFor(t, "the agent connects", func() bool { return srv.Connected("mini") })
	e, err := srv.Exec(context.Background(), "mini", vm, "hang")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	buf := make([]byte, 8)
	if _, err := io.ReadFull(e.Stdout(), buf); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	if n := r.killed.Load(); n != 1 {
		t.Fatalf("killed %d commands when Run returned", n)
	}
	if r.killEnded.Load() != 1 {
		t.Fatal("Run returned before the end of Kill")
	}
}

// The host agent stops after a command ended, and before its stream is closed:
// there is nothing to kill.
func TestStopOfTheAgentAfterTheEndOfACommand(t *testing.T) {
	exit, stopped := make(chan struct{}), make(chan struct{})
	accept := func(f func(c *ws.Conn)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if c, err := (&ws.Upgrader{}).Upgrade(w, r); err == nil {
				defer c.Close()
				f(c)
				<-stopped
			}
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+ControlPath, accept(func(c *ws.Conn) {
		_ = c.WriteMessage(ws.TextMessage, []byte(`{"op":"open","id":"1","kind":"exec","name":"`+vm+`","cmd":"fail7"}`))
	}))
	mux.HandleFunc("GET "+StreamPath, accept(func(c *ws.Conn) {
		for {
			mt, _, err := c.ReadMessage()
			if err != nil {
				return
			}
			if mt == ws.TextMessage { // the exit code; the close of the agent gets no answer
				close(exit)
				return
			}
		}
	}))
	ts := httptest.NewTLSServer(mux)
	defer ts.Close()
	defer close(stopped)
	r := &fakeRunner{}
	a := &Agent{Name: "mini", BrokerAddr: ts.Listener.Addr().String(), Token: "secret-token", CertSHA256: certSHA(ts), Runner: r, Logf: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	select {
	case <-exit:
	case <-time.After(5 * time.Second):
		t.Fatal("no exit code")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
	if n := r.killed.Load(); n != 0 {
		t.Fatalf("killed %d commands that ended", n)
	}
}

// A Mac that loses power gives no close on its streams. When the control
// connection ends, the broker ends the streams of that Mac, so a job does not
// wait for ever.
func TestControlEndEndsTheStreams(t *testing.T) {
	p := newPair(t)
	e, err := p.srv.Exec(context.Background(), "mini", vm, "hang")
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	buf := make([]byte, 8)
	if _, err := io.ReadFull(e.Stdout(), buf); err != nil {
		t.Fatal(err)
	}
	p.agent.mute.Store(true) // the control connection goes silent; the stream stays open
	done := make(chan error, 1)
	go func() { _, err := e.Wait(); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Wait gave no error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the stream stayed open after the control connection ended")
	}
	waitFor(t, "the host agent stops the command", func() bool { return p.runner.killed.Load() == 1 })
}

// The stream of one Mac cannot be opened with the token of another Mac.
func TestStreamIDIsBoundToTheHost(t *testing.T) {
	srv, ts := newServer(t)
	srv.Tokens["other"] = TokenHash("other-token")
	a, _, _ := startAgent(t, ts, "mini", "secret-token", certSHA(ts))
	waitFor(t, "the agent connects", func() bool { return srv.Connected("mini") })
	a.dropOpens.Store(true)
	go srv.Gate(context.Background(), "mini", "list", "", 0, 0)
	var id string
	waitFor(t, "the stream waits", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		for k := range srv.pending {
			id = k
		}
		return id != ""
	})
	thief := &Agent{Name: "other", BrokerAddr: ts.Listener.Addr().String(), Token: "other-token", CertSHA256: certSHA(ts)}
	if c, err := thief.dial(context.Background(), StreamPath, url.Values{"id": {id}}); err == nil {
		c.Close()
		t.Fatal("another Mac opened the stream")
	}
}

// A frame that is too large ends only its own connection. The largest frame of a
// host agent and a frame at the limit pass.
func TestAFrameThatIsTooLargeEndsOnlyItsConnection(t *testing.T) {
	if maxFrame <= 1+chunk {
		t.Fatalf("the limit %d is not above the frame of a host agent", maxFrame)
	}
	srv, ts := newServer(t)
	srv.PingEvery, srv.OpenTimeout = 10*time.Second, 5*time.Second
	srv.Tokens["bad"] = TokenHash("bad-token")
	// Not the short time limit of the other tests: on a slow computer, the large
	// frame takes longer than that, and the good Mac would leave by itself.
	startAgent(t, ts, "mini", "secret-token", certSHA(ts), func(a *Agent) { a.PingEvery = 10 * time.Second })
	waitFor(t, "the agent connects", func() bool { return srv.Connected("mini") })
	good, err := srv.Exec(context.Background(), "mini", vm, "cat")
	if err != nil {
		t.Fatal(err)
	}
	defer good.Close()

	// The Mac "bad" has a good token and sends what it wants.
	bad := &Agent{Name: "bad", BrokerAddr: ts.Listener.Addr().String(), Token: "bad-token", CertSHA256: certSHA(ts)}
	ctl, err := bad.dial(context.Background(), ControlPath, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	defer ctl.Close()
	waitFor(t, "the bad Mac connects", func() bool { return srv.Connected("bad") })
	// exec gives the output of a command that sends one frame of n bytes.
	exec := func(n int) (string, error) {
		sent := make(chan error, 1)
		go func() {
			_, b, err := ctl.ReadMessage()
			var o Open
			if err == nil {
				err = json.Unmarshal(b, &o)
			}
			var c *ws.Conn
			if err == nil {
				c, err = bad.dial(context.Background(), StreamPath, url.Values{"id": {o.ID}})
			}
			sent <- err
			if err != nil {
				return
			}
			defer c.Close()
			_ = c.WriteMessage(ws.BinaryMessage, append([]byte{FrameStdout}, bytes.Repeat([]byte("x"), n-1)...))
			_ = c.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","code":0}`))
			_, _, _ = c.ReadMessage() // until the broker closes the stream
		}()
		e, err := srv.Exec(context.Background(), "bad", vm, "x")
		if serr := <-sent; serr != nil || err != nil {
			t.Fatalf("%v %v", serr, err)
		}
		defer e.Close()
		go io.Copy(io.Discard, e.Stderr())
		out, _ := io.ReadAll(e.Stdout())
		_, err = e.Wait()
		return string(out), err
	}
	if out, err := exec(maxFrame); err != nil || len(out) != maxFrame-1 {
		t.Fatalf("a frame at the limit: %d bytes, %v", len(out), err)
	}
	if out, err := exec(maxFrame + 1); err == nil || out != "" {
		t.Fatalf("a frame above the limit: %d bytes, %v", len(out), err)
	}
	if !srv.Connected("bad") {
		t.Fatal("a stream ended the control connection")
	}
	_ = ctl.WriteMessage(ws.TextMessage, bytes.Repeat([]byte("x"), maxFrame+1))
	waitFor(t, "the control connection ends", func() bool { return !srv.Connected("bad") })

	// The other Mac and its command continue.
	if _, err := io.WriteString(good.Stdin(), "hello"); err != nil {
		t.Fatal(err)
	}
	_ = good.Stdin().Close()
	if out, _ := io.ReadAll(good.Stdout()); string(out) != "hello" || !srv.Connected("mini") {
		t.Fatalf("the other Mac: %q, connected %v", out, srv.Connected("mini"))
	}
}

// The host opens the stream at the moment the broker gives up: the stream
// must not stay open with no reader.
func TestLateStreamIsClosed(t *testing.T) {
	srv := &Server{}
	ch := make(chan *ws.Conn, 1)
	closed := make(chan struct{})
	srv.abandon(ch, func(*ws.Conn) { close(closed) })
	ch <- &ws.Conn{}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("a late stream was not closed")
	}
}

// With a Dial function (the mesh), the agent does not resolve the broker
// name by itself: the function makes the connection.
func TestAgentUsesTheDialFunction(t *testing.T) {
	srv, ts := newServer(t)
	var got atomic.Value
	a := &Agent{Name: "mini", BrokerAddr: "multica-stack:8093", Token: "secret-token", CertSHA256: certSHA(ts),
		Runner: &fakeRunner{}, PingEvery: 100 * time.Millisecond, MinBackoff: 20 * time.Millisecond, MaxBackoff: 100 * time.Millisecond, Logf: t.Logf,
		Dial: func(ctx context.Context, addr string) (net.Conn, error) {
			got.Store(addr)
			var d net.Dialer
			return d.DialContext(ctx, "tcp", ts.Listener.Addr().String())
		}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, "the agent connects through the function", func() bool { return srv.Connected("mini") })
	if got.Load() != "multica-stack:8093" {
		t.Fatalf("dial address %v", got.Load())
	}
}

func hashHex(token string) string {
	h := TokenHash(token)
	return hex.EncodeToString(h[:])
}

// The broker adds and removes the token of a Mac while it runs.
func TestSetAndRemoveToken(t *testing.T) {
	srv, ts := newServer(t)
	srv.SetToken("air", hashHex("one"))
	startAgent(t, ts, "air", "one", certSHA(ts))
	waitFor(t, "air connects", func() bool { return srv.Connected("air") })
	srv.mu.Lock()
	first := srv.hosts["air"]
	srv.mu.Unlock()
	conn := func() *hostConn {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return srv.hosts["air"]
	}
	// The same token again changes nothing.
	srv.SetToken("air", hashHex("one"))
	if conn() != first {
		t.Fatal("the same token ended the connection")
	}

	// A new token ends the connection of the old one, and what runs on it.
	e, err := srv.Exec(context.Background(), "air", vm, "hang")
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, e.Stderr())
	go io.Copy(io.Discard, e.Stdout())
	srv.SetToken("air", hashHex("two"))
	if srv.Connected("air") {
		t.Fatal("the old token has a connection")
	}
	if _, err := e.Wait(); err == nil {
		t.Fatal("the command of the old connection goes on")
	}
	_, _, second := startAgent(t, ts, "air", "two", certSHA(ts))
	waitFor(t, "air connects with the new token", func() bool { return srv.Connected("air") })

	srv.RemoveToken("air")
	if srv.Connected("air") {
		t.Fatal("the removed Mac is connected")
	}
	select {
	case err := <-second:
		second <- err // for the clean-up of startAgent
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the removed Mac was not refused")
	}
}

// SetToken and RemoveToken do not touch the token of the token file.
func TestTheTokenOfTheFileStaysGood(t *testing.T) {
	p := newPair(t)
	p.srv.mu.Lock()
	first := p.srv.hosts["mini"]
	p.srv.mu.Unlock()
	p.srv.SetToken("mini", hashHex("page"))
	p.srv.RemoveToken("mini")
	p.srv.SetToken("mini", "not a hash")
	p.srv.mu.Lock()
	defer p.srv.mu.Unlock()
	if first == nil || p.srv.hosts["mini"] != first {
		t.Fatal("the connection with the token of the file ended")
	}
	if p.srv.valid("mini", TokenHash("page")) || !p.srv.valid("mini", TokenHash("secret-token")) || p.srv.valid("air", [sha256.Size]byte{}) {
		t.Fatal("wrong tokens are good")
	}
}

// hijackHook calls f in the moment when a connection becomes a WebSocket.
type hijackHook struct {
	http.ResponseWriter
	f func()
}

func (h hijackHook) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.f()
	return h.ResponseWriter.(http.Hijacker).Hijack()
}

// The token ends while the host agent connects: after the check of the token,
// and before the connection is there.
func TestTheTokenEndsWhileAnAgentConnects(t *testing.T) {
	srv := &Server{}
	srv.SetToken("air", hashHex("one"))
	srv.OnConnect = func(string) { t.Error("the Mac connected") }
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.Handler().ServeHTTP(hijackHook{w, func() { srv.RemoveToken("air") }}, r)
	}))
	t.Cleanup(ts.Close)
	_, _, done := startAgent(t, ts, "air", "one", certSHA(ts))
	select {
	case err := <-done:
		done <- err // for the clean-up of startAgent
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the agent with the removed token goes on")
	}
	if srv.Connected("air") {
		t.Fatal("the removed Mac is connected")
	}
}

// slowClose is a connection whose Close waits, as the last write to a Mac that
// does not answer.
type slowClose struct {
	net.Conn
	closing chan struct{} // gets a value when a Close starts
	release chan struct{} // closed: Close goes on
}

func (c slowClose) Close() error {
	select {
	case c.closing <- struct{}{}:
	default:
	}
	<-c.release
	return c.Conn.Close()
}

type slowHijack struct {
	http.ResponseWriter
	conn slowClose
}

func (h slowHijack) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := h.ResponseWriter.(http.Hijacker).Hijack()
	h.conn.Conn = c
	return h.conn, rw, err
}

// The end of a token closes the connection of one Mac. A Mac that does not
// answer must not stop the server for the other Macs in this time.
func TestASlowCloseDoesNotHoldTheServer(t *testing.T) {
	for name, end := range map[string]func(*Server){
		"RemoveToken": func(s *Server) { s.RemoveToken("air") },
		"SetToken":    func(s *Server) { s.SetToken("air", hashHex("two")) },
	} {
		t.Run(name, func(t *testing.T) {
			srv := &Server{}
			srv.SetToken("air", hashHex("one"))
			conn := slowClose{closing: make(chan struct{}, 1), release: make(chan struct{})}
			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				srv.Handler().ServeHTTP(slowHijack{w, conn}, r)
			}))
			t.Cleanup(ts.Close)
			startAgent(t, ts, "air", "one", certSHA(ts))
			waitFor(t, "air connects", func() bool { return srv.Connected("air") })
			ended, off := make(chan struct{}), make(chan bool, 1)
			go func() { end(srv); close(ended) }()
			<-conn.closing
			go func() { off <- !srv.Connected("air") }()
			select {
			case ok := <-off:
				if !ok {
					t.Error("the Mac is connected")
				}
			case <-time.After(2 * time.Second):
				t.Error("the server is locked while it closes the connection")
			}
			close(conn.release)
			<-ended
		})
	}
}

// A Mac joins again: the old token is good until the new one is used.
func TestTheNextTokenTakesThePlaceOfTheOldOne(t *testing.T) {
	srv, ts := newServer(t)
	srv.SetToken("air", hashHex("one"))
	_, _, first := startAgent(t, ts, "air", "one", certSHA(ts))
	waitFor(t, "air connects", func() bool { return srv.Connected("air") })
	srv.SetNextToken("air", hashHex("two"), time.Now().Add(time.Minute))
	if !srv.Connected("air") || !srv.valid("air", TokenHash("one")) {
		t.Fatal("the old token ended before the new one was used")
	}
	// The old agent is still connected when the new one comes.
	_, _, second := startAgent(t, ts, "air", "two", certSHA(ts))
	select {
	case err := <-first:
		first <- err // for the clean-up of startAgent
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("%v", err)
		}
	case err := <-second:
		second <- err
		t.Fatalf("the new agent ended: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the old token is good after the first use of the new one")
	}
	waitFor(t, "air connects with the new token", func() bool { return srv.Connected("air") })
	if srv.valid("air", TokenHash("one")) || !srv.valid("air", TokenHash("two")) {
		t.Fatal("the wrong token is good")
	}
}

// The owner of the server saves the change of the token.
func TestOnNewToken(t *testing.T) {
	srv, ts := newServer(t)
	got := make(chan string, 1)
	srv.OnNewToken = func(name, hash string) { got <- name + " " + hash; srv.SetToken(name, hash) }
	srv.SetToken("air", hashHex("one"))
	srv.SetNextToken("air", hashHex("two"), time.Now().Add(time.Minute))
	startAgent(t, ts, "air", "two", certSHA(ts))
	waitFor(t, "air connects", func() bool { return srv.Connected("air") })
	if v := <-got; v != "air "+hashHex("two") {
		t.Fatalf("%q", v)
	}
}

func TestTheNextTokenEnds(t *testing.T) {
	srv, _ := newServer(t)
	srv.SetToken("air", hashHex("one"))
	srv.SetNextToken("air", hashHex("two"), time.Now().Add(-time.Second))
	if srv.valid("air", TokenHash("two")) || !srv.valid("air", TokenHash("one")) {
		t.Fatal("after its end: the new token is good, or the old one is not")
	}
	for name, end := range map[string]func(){
		"SetToken":    func() { srv.SetToken("air", hashHex("three")) },
		"RemoveToken": func() { srv.RemoveToken("air") },
		"no hash":     func() { srv.SetNextToken("air", "x", time.Now().Add(time.Minute)) },
	} {
		srv.SetNextToken("air", hashHex("two"), time.Now().Add(time.Minute))
		if !srv.valid("air", TokenHash("two")) {
			t.Fatal("the new token is not good")
		}
		if end(); srv.valid("air", TokenHash("two")) {
			t.Errorf("%s: the new token is good", name)
		}
	}
}

// Only the added routes work with no token.
func TestRoutesWithNoToken(t *testing.T) {
	srv := &Server{Routes: func(mux *http.ServeMux) {
		mux.HandleFunc("GET /open", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "open") })
	}}
	ts := httptest.NewTLSServer(srv.Handler())
	defer ts.Close()
	for path, want := range map[string]int{"/open": 200, ControlPath: 401, StreamPath: 401, "/": 404} {
		resp, err := ts.Client().Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}
