package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/fakeexecd"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

func init() { runclient.BrokerRetryPause = 10 * time.Millisecond }

// brokerSite is a broker that can stop and start again behind one address, with
// a real Manager and a fake execd.
type brokerSite struct {
	*listFixture
	ex     *fakeexecd.Execd
	addr   string // of the broker, always the same
	set    func(*Server)
	exits  chan int // OnRunEnd
	noExit atomic.Int32

	mu     sync.Mutex
	target string
	conns  map[net.Conn]bool
	server *Server
	m      *Manager
	http   *httptest.Server
}

func newSite(t *testing.T, program func(p *fakeexecd.Proc) int, set func(*Server)) *brokerSite {
	t.Helper()
	b := &brokerSite{ex: fakeexecd.New(t, program), set: set, exits: make(chan int, 8), conns: map[net.Conn]bool{}}
	b.listFixture = &listFixture{t: t, fs: &fakeSandboxes{endpoint: Endpoint{Addr: b.ex.Addr()}}, home: t.TempDir(), work: t.TempDir(), secret: t.TempDir()}
	b.file = b.home + "/.runs/state.json"
	must(t, os.MkdirAll(b.workdir(), 0o755))
	must(t, os.WriteFile(b.secret+"/claude_oauth_token", []byte("cc-tok"), 0o600))
	must(t, os.WriteFile(b.secret+"/gh_pat", []byte("gh-tok"), 0o600))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	b.addr = "http://" + ln.Addr().String()
	t.Cleanup(func() { ln.Close(); b.cut() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go b.pipe(c)
		}
	}()
	// EndRun writes the list after OnRunEnd. The folder is removed after this.
	t.Cleanup(func() {
		time.Sleep(50 * time.Millisecond)
		b.m.list.saveMu.Lock()
		//lint:ignore SA2001 this waits for a save that is not complete
		b.m.list.saveMu.Unlock()
	})
	b.start()
	return b
}

func (b *brokerSite) pipe(c net.Conn) {
	defer c.Close()
	b.mu.Lock()
	target := b.target
	b.mu.Unlock()
	if target == "" {
		return
	}
	d, err := net.Dial("tcp", target)
	if err != nil {
		return
	}
	defer d.Close()
	b.mu.Lock()
	b.conns[c], b.conns[d] = true, true
	killed := b.target != target
	b.mu.Unlock()
	if killed {
		return
	}
	go func() { _, _ = io.Copy(d, c); d.Close(); c.Close() }()
	_, _ = io.Copy(c, d)
	b.mu.Lock()
	delete(b.conns, c)
	delete(b.conns, d)
	b.mu.Unlock()
}

// cut breaks the connections between the clients and the broker.
func (b *brokerSite) cut() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for c := range b.conns {
		c.Close()
	}
}

// sandboxes gives the sandboxes that Create made to the next broker.
func (b *brokerSite) sandboxes() {
	b.fs.mu.Lock()
	b.fs.list = nil
	for i, c := range b.fs.creates {
		b.fs.list = append(b.fs.list, SandboxInfo{ID: fmt.Sprintf("sb-%d", i+1), State: "Running", Metadata: c.Metadata, CreatedAt: time.Now()})
	}
	b.fs.mu.Unlock()
}

// start starts a broker with the state that is on the disk.
func (b *brokerSite) start() {
	b.sandboxes()
	m, runs := b.next()
	s := NewServer(m, testToken)
	s.Lease, s.RestoredLease, s.KillWait = time.Hour, time.Hour, 200*time.Millisecond
	s.OnRunEnd = func(_ key.Key, _ string, exit int) { b.exits <- exit }
	s.OnNoExit = func(key.Key) { b.noExit.Add(1) }
	if b.set != nil {
		b.set(s)
	}
	s.Restored(runs, b.gone)
	srv := httptest.NewServer(s.Handler())
	b.t.Cleanup(srv.Close)
	b.mu.Lock()
	b.server, b.m, b.http, b.target = s, m, srv, strings.TrimPrefix(srv.URL, "http://")
	b.mu.Unlock()
}

// kill stops the broker as SIGKILL does: it does no more work for its runs.
func (b *brokerSite) kill() {
	b.mu.Lock()
	b.target = ""
	s := b.server
	b.mu.Unlock()
	// It writes no list over the one of the next broker.
	b.m.list.saveMu.Lock()
	b.t.Cleanup(b.m.list.saveMu.Unlock)
	b.cut() // a broker that is killed gives no answer
	s.mu.Lock()
	for _, lr := range s.live {
		lr.mu.Lock()
		lr.ending = true
		if lr.lease != nil {
			lr.lease.Stop()
		}
		lr.mu.Unlock()
	}
	s.mu.Unlock()
	b.ex.Drop()
}

func (b *brokerSite) body(program string) []byte {
	r := req(b.workdir())
	r.Program = program
	j, _ := json.Marshal(r)
	return j
}

type clientResult struct {
	res       runclient.Result
	err       error
	out, errb bytes.Buffer
}

// run starts a client.
func (b *brokerSite) run(stdin io.Reader, sigs chan os.Signal) chan *clientResult {
	done := make(chan *clientResult, 1)
	go func() {
		r := &clientResult{}
		r.res, r.err = runclient.Client{URL: b.addr, Token: testToken}.Run(stdin, &r.out, &r.errb, "/v1/runs", b.body("claude"), sigs)
		done <- r
	}()
	return done
}

func wait[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(20 * time.Second):
		t.Fatalf("no %s", what)
		panic("")
	}
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !f(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not true in 10 s: %s", what)
		}
	}
}

// pattern gives n bytes of text lines that are different for each seed.
func pattern(seed byte, n int) []byte {
	r := rand.NewChaCha8([32]byte{seed})
	b := make([]byte, n)
	_, _ = r.Read(b)
	for i := range b {
		if b[i] = 'a' + b[i]%26; i%200 == 199 {
			b[i] = '\n'
		}
	}
	return b
}

// The main test: connections break and the broker is killed at random times.
// The input and the two outputs stay complete, and the program runs one time.
func TestStream2NoByteIsLost(t *testing.T) {
	const n = 6 << 20
	for seed := byte(1); seed <= 4; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			in, out, errb := pattern(seed, n), pattern(seed+10, n), pattern(seed+20, n/2)
			b := newSite(t, func(p *fakeexecd.Proc) int {
				var wg sync.WaitGroup
				write := func(w io.Writer, data []byte) {
					for len(data) > 0 {
						k := min(len(data), 1+rand.IntN(60<<10))
						_, _ = w.Write(data[:k])
						data = data[k:]
						time.Sleep(time.Duration(rand.IntN(4)) * time.Millisecond)
					}
				}
				wg.Go(func() { write(p.Stdout, out) })
				wg.Go(func() { write(p.Stderr, errb) })
				got, _ := io.ReadAll(p.Stdin)
				wg.Wait()
				if !bytes.Equal(got, in) {
					fmt.Fprintf(p.Stderr, "input: %d bytes, sha %x", len(got), sha256.Sum256(got))
					return 9
				}
				return 7
			}, func(s *Server) { s.Lease, s.RestoredLease = 3*time.Second, 3*time.Second })
			done := b.run(bytes.NewReader(in), nil)
			breaks := 0
			for begin := time.Now(); ; {
				if time.Since(begin) > time.Minute {
					s := b.ex.Session(t)
					t.Fatalf("not at the end after %d breaks: %s", breaks, s)
				}
				select {
				case r := <-done:
					if r.err != nil || r.res.ExitCode != 7 {
						t.Fatalf("after %d breaks: exit %d, %v; stderr ends with %q", breaks, r.res.ExitCode, r.err, r.errb.Bytes()[max(r.errb.Len()-90, 0):])
					}
					if !bytes.Equal(r.out.Bytes(), out) || !bytes.Equal(r.errb.Bytes(), errb) {
						t.Fatalf("after %d breaks: stdout %d of %d, stderr %d of %d bytes, not equal", breaks, r.out.Len(), len(out), r.errb.Len(), len(errb))
					}
					// A break after the exit frame: the broker sees the exit at
					// the end of the lease.
					if code := wait(t, "end of the run", b.exits); code != 7 {
						t.Fatalf("OnRunEnd %d", code)
					}
					if s := b.ex.Session(t); s.Starts() != 1 || !s.Acked() || len(s.Signals()) != 0 {
						t.Fatalf("%s, signals %v", s, s.Signals())
					}
					if breaks < 5 {
						t.Fatalf("only %d breaks", breaks)
					}
					t.Logf("%d breaks", breaks)
					return
				case <-time.After(time.Duration(5+rand.IntN(60)) * time.Millisecond):
				}
				if breaks == 40 { // a slow computer must also get to the end
					continue
				}
				breaks++
				kind := rand.IntN(3)
				if !b.ex.Started() {
					// In this process, a killed broker continues the start of
					// the run, next to the new one. A real one does not.
					kind = 0
				}
				switch kind {
				case 0:
					b.cut()
				case 1:
					b.ex.Drop()
				case 2:
					b.kill()
					time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
					b.start()
				}
			}
		})
	}
}

// A client that has all output, but whose confirmation was lost, must confirm
// again. If not, a program with a full buffer waits always.
func TestStream2ConfirmsAgain(t *testing.T) {
	b := newSite(t, func(p *fakeexecd.Proc) int {
		_, _ = p.Stdout.Write(make([]byte, fakeexecd.Limit))
		fmt.Fprint(p.Stdout, "end") // it waits for room
		return 0
	}, nil)
	id := b.post()
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	for n := 0; n < fakeexecd.Limit; { // all output, and no confirmation
		mt, m, err := c.ReadMessage()
		must(t, err)
		if mt == ws.BinaryMessage {
			n += len(m) - 1
		}
	}
	c.Close()
	var out bytes.Buffer
	res, err := runclient.Client{URL: b.addr, Token: testToken}.Resume(strings.NewReader(""), &out, io.Discard, id, runclient.Position{Stdout: fakeexecd.Limit}, nil)
	if err != nil || res.ExitCode != 0 || out.String() != "end" {
		t.Fatalf("%+v %v %q", res, err, out.String())
	}
}

func dialRaw(b *brokerSite, id, stdout string, protocols ...string) (*ws.Conn, *http.Response, error) {
	if protocols == nil {
		protocols = []string{wire.Subprotocol2, wire.Subprotocol}
	}
	d := ws.Dialer{Subprotocols: protocols}
	return d.Dial("ws"+strings.TrimPrefix(b.addr, "http")+"/v1/runs/"+id+"/stream?stdout="+stdout, http.Header{"X-GC-Token": {testToken}})
}

// post starts a run and gives its ID.
func (b *brokerSite) post() string {
	b.t.Helper()
	var r struct {
		ID string `json:"run_id"`
	}
	resp := postRunKeep(b.t, b.addr, json.RawMessage(b.body("claude")))
	defer resp.Body.Close()
	must(b.t, json.NewDecoder(resp.Body).Decode(&r))
	if r.ID == "" {
		b.t.Fatalf("no run: HTTP %d", resp.StatusCode)
	}
	return r.ID
}

// untilSignal is a program that ends with 0 at SIGTERM, as an agent program
// does.
func untilSignal(p *fakeexecd.Proc) int {
	fmt.Fprint(p.Stdout, "hello")
	select {
	case <-p.Signals:
	case <-p.Killed:
	}
	return 0
}

func readText(t *testing.T, c *ws.Conn) (out string, frames []wire.TextFrame) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			return out, frames
		}
		if mt == ws.BinaryMessage {
			out += string(b[1:])
			continue
		}
		var f wire.TextFrame
		_ = json.Unmarshal(b, &f)
		frames = append(frames, f)
		if f.Type == "exit" || f.Type == "error" {
			return out, frames
		}
	}
}

func TestStream2LeaseStopsTheProgram(t *testing.T) {
	const lease = 300 * time.Millisecond
	b := newSite(t, untilSignal, func(s *Server) { s.Lease = lease })
	id := b.post()
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	eventually(t, "start", func() bool { return b.ex.Session(t).Starts() == 1 })
	c.Close()
	time.Sleep(lease / 2)
	if s := b.ex.Session(t).Signals(); len(s) != 0 || len(b.exits) != 0 {
		t.Fatalf("in the lease: signals %v", s)
	}
	if code := wait(t, "end of the run", b.exits); code != -1 {
		t.Fatalf("exit %d, want -1: the program did not end alone", code)
	}
	if s := b.ex.Session(t); fmt.Sprint(s.Signals()) != "[SIGTERM]" || !s.Acked() {
		t.Fatalf("signals %v, confirmed %v", s.Signals(), s.Acked())
	}
	eventually(t, "no run in the manager", func() bool { _, ok, _ := b.m.AttachRun(context.Background(), id); return !ok })
	_, resp, err := dialRaw(b, id, "5")
	if err == nil || resp == nil || resp.StatusCode != http.StatusGone {
		t.Fatalf("a client after the lease: %v %v", resp, err)
	}
	if len(b.exits) != 0 || b.noExit.Load() != 0 {
		t.Fatal("the run ended two times")
	}
}

func TestStream2ComesBackInTheLease(t *testing.T) {
	b := newSite(t, untilSignal, func(s *Server) { s.Lease = 400 * time.Millisecond })
	id := b.post()
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	for i := range 4 {
		time.Sleep(20 * time.Millisecond)
		c.Close()
		time.Sleep(200 * time.Millisecond)
		if c, _, err = dialRaw(b, id, "0"); err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
	}
	time.Sleep(500 * time.Millisecond)
	if s := b.ex.Session(t).Signals(); len(s) != 0 {
		t.Fatalf("signals %v with a client", s)
	}
	must(t, c.WriteMessage(ws.TextMessage, []byte(`{"type":"signal","signal":"SIGTERM"}`)))
	out, fr := readText(t, c)
	if out != "hello" || len(fr) == 0 || fr[len(fr)-1].Type != "exit" {
		t.Fatalf("%q %+v", out, fr)
	}
	must(t, c.WriteMessage(ws.TextMessage, []byte(`{"type":"exit_ack"}`)))
	c.Close()
	if code := wait(t, "end", b.exits); code != 0 {
		t.Fatalf("exit %d", code)
	}
}

// A shim that is dead after a broker start: the program stops.
func TestStream2NobodyComesBackAfterAStart(t *testing.T) {
	b := newSite(t, untilSignal, func(s *Server) { s.RestoredLease = 300 * time.Millisecond })
	c, _, err := dialRaw(b, b.post(), "0")
	must(t, err)
	b.kill()
	c.Close()
	b.start()
	if code := wait(t, "end", b.exits); code != -1 || fmt.Sprint(b.ex.Session(t).Signals()) != "[SIGTERM]" {
		t.Fatalf("exit %d, signals %v", code, b.ex.Session(t).Signals())
	}
}

func TestStream2OwnerStops(t *testing.T) {
	for _, client := range []bool{true, false} {
		b := newSite(t, untilSignal, nil)
		var id string
		var done chan *clientResult
		if client {
			done = b.run(strings.NewReader(""), nil)
			eventually(t, "run", func() bool {
				b.server.mu.Lock()
				defer b.server.mu.Unlock()
				for id = range b.server.live {
				}
				if id == "" {
					return false
				}
				lr := b.server.live[id]
				lr.mu.Lock()
				defer lr.mu.Unlock()
				// The client sends the end of its input after the first frame of the broker.
				return lr.shim != nil && strings.Contains(b.ex.Session(t).String(), "(closed true)")
			})
		} else {
			id = b.post()
			c, _, err := dialRaw(b, id, "0")
			must(t, err)
			c.Close()
			time.Sleep(50 * time.Millisecond)
		}
		at := time.Now()
		if !b.server.StopRun(id) {
			t.Fatal("StopRun: false")
		}
		if client {
			if r := wait(t, "result", done); r.err == nil || !strings.Contains(r.err.Error(), "OWNER_STOPPED") {
				t.Fatalf("client: %+v %v", r.res, r.err)
			}
		}
		if code := wait(t, "end", b.exits); code != -1 || time.Since(at) > 5*time.Second {
			t.Fatalf("exit %d after %s", code, time.Since(at))
		}
		if b.server.StopRun(id) {
			t.Fatal("StopRun after the end: true")
		}
	}
}

func TestStream2ProgramThatIgnoresSIGTERM(t *testing.T) {
	b := newSite(t, func(p *fakeexecd.Proc) int {
		// It also waits for room for its output.
		for {
			if _, err := p.Stdout.Write(make([]byte, 64<<10)); err != nil {
				return 1
			}
		}
	}, func(s *Server) { s.Lease = 100 * time.Millisecond })
	c, _, err := dialRaw(b, b.post(), "0")
	must(t, err)
	c.Close()
	if code := wait(t, "end", b.exits); code != 137 || fmt.Sprint(b.ex.Session(t).Signals()) != "[SIGTERM SIGKILL]" {
		t.Fatalf("exit %d, signals %v", code, b.ex.Session(t).Signals())
	}
}

// A run in a sandbox with an old execd works, and is not in the list. A client
// of an old shim works with a new execd.
func TestStream2OldPartner(t *testing.T) {
	echo := func(p *fakeexecd.Proc) int {
		in, _ := io.ReadAll(p.Stdin)
		fmt.Fprintf(p.Stdout, "out:%s", in)
		fmt.Fprint(p.Stderr, "err")
		return 3
	}
	b := newSite(t, echo, nil)
	b.ex.Old = true
	r := wait(t, "result", b.run(strings.NewReader("in"), nil))
	if r.err != nil || r.res.ExitCode != 3 || r.out.String() != "out:in" || r.errb.String() != "err" {
		t.Fatalf("old execd: %+v %v %q %q", r.res, r.err, r.out.String(), r.errb.String())
	}
	if _, err := os.Stat(b.file); err == nil {
		t.Fatal("the run was in the list")
	}

	b = newSite(t, echo, nil)
	c, _, err := dialRaw(b, b.post(), "0", wire.Subprotocol)
	must(t, err)
	must(t, c.WriteMessage(ws.BinaryMessage, []byte("\x00in")))
	must(t, c.WriteMessage(ws.TextMessage, []byte(`{"type":"stdin_close"}`)))
	out, fr := readText(t, c)
	if !strings.Contains(out, "out:in") || *fr[len(fr)-1].ExitCode != 3 {
		t.Fatalf("old shim: %q %+v", out, fr)
	}
}

// The old shim that leaves: the program stops at once, as before.
func TestStream2OldShimLeaves(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	c, _, err := dialRaw(b, b.post(), "0", wire.Subprotocol)
	must(t, err)
	time.Sleep(50 * time.Millisecond)
	c.Close()
	if code := wait(t, "end", b.exits); code != -1 {
		t.Fatalf("exit %d", code)
	}
}

func TestStream2ExitWithNoClient(t *testing.T) {
	end := make(chan struct{})
	quick := func(p *fakeexecd.Proc) int { fmt.Fprint(p.Stdout, "x"); <-end; return 0 }
	b := newSite(t, quick, func(s *Server) { s.Lease = time.Second })
	id := b.post()
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	c.Close()
	close(end)
	time.Sleep(100 * time.Millisecond)
	c, _, err = dialRaw(b, id, "0") // it gets the exit, and dies before the confirmation
	must(t, err)
	if out, fr := readText(t, c); out != "x" || fr[len(fr)-1].Type != "exit" {
		t.Fatalf("%q %+v", out, fr)
	}
	c.Close()
	// Nobody comes any more. The program ended alone, so its code counts.
	if code := wait(t, "end", b.exits); code != 0 || len(b.ex.Session(t).Signals()) != 0 {
		t.Fatalf("exit %d, signals %v", code, b.ex.Session(t).Signals())
	}
}

func TestStream2ExecdStartsAgain(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	done := b.run(strings.NewReader(""), nil)
	eventually(t, "start", func() bool { b.server.mu.Lock(); defer b.server.mu.Unlock(); return len(b.server.live) == 1 })
	time.Sleep(50 * time.Millisecond)
	b.ex.Forget()
	if r := wait(t, "result", done); r.err == nil || !strings.Contains(r.err.Error(), "ended the run") {
		t.Fatalf("%+v %v", r.res, r.err)
	}
	if code := wait(t, "end", b.exits); code != -1 || b.noExit.Load() != 1 {
		t.Fatalf("exit %d, OnNoExit %d times", code, b.noExit.Load())
	}
}

func TestStream2SignalInTheBreak(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	sigs := make(chan os.Signal, 1)
	done := b.run(strings.NewReader(""), sigs)
	eventually(t, "start", func() bool { b.server.mu.Lock(); defer b.server.mu.Unlock(); return len(b.server.live) == 1 })
	time.Sleep(50 * time.Millisecond)
	b.kill()
	time.Sleep(30 * time.Millisecond)
	sigs <- syscall.SIGTERM
	time.Sleep(30 * time.Millisecond)
	b.start()
	r := wait(t, "result", done)
	if r.err != nil || r.res.ExitCode != 0 || !r.res.Signaled {
		t.Fatalf("%+v %v", r.res, r.err)
	}
	if s := b.ex.Session(t).Signals(); len(s) == 0 || s[0] != "SIGTERM" {
		t.Fatalf("signals %v", s)
	}
}

// Multica kills a shim some seconds after its signal. The program stops with
// no lease, also when it does not end at once.
func TestStream2SignalThenKilled(t *testing.T) {
	b := newSite(t, func(p *fakeexecd.Proc) int {
		<-p.Killed
		return 137
	}, nil) // the lease is 1 hour
	c, _, err := dialRaw(b, b.post(), "0")
	must(t, err)
	must(t, c.WriteMessage(ws.TextMessage, []byte(`{"type":"signal","signal":"SIGTERM"}`)))
	eventually(t, "signal", func() bool { return len(b.ex.Session(t).Signals()) == 1 })
	c.Close()
	if code := wait(t, "end", b.exits); code != 137 {
		t.Fatalf("exit %d", code)
	}
}

// A task is cancelled while the broker is away, and Multica kills its shim. The
// process that the shim leaves stops the run at the next broker.
func TestStream2StopWhileTheBrokerIsAway(t *testing.T) {
	b := newSite(t, untilSignal, nil) // the leases are 1 hour
	away := make(chan string, 2)
	sigs := make(chan os.Signal, 2)
	leave := make(chan struct{})
	done := make(chan error, 1)
	cl := runclient.Client{URL: b.addr, Token: testToken, Leave: leave, Away: func(id string) { away <- id }}
	go func() {
		_, err := cl.Run(strings.NewReader(""), io.Discard, io.Discard, "/v1/runs", b.body("claude"), sigs)
		done <- err
	}()
	eventually(t, "start", func() bool { return b.ex.Started() && b.ex.Session(t).Starts() == 1 })
	time.Sleep(50 * time.Millisecond)
	b.kill()
	time.Sleep(30 * time.Millisecond)
	sigs <- syscall.SIGTERM
	id := wait(t, "call of Away", away)
	close(leave) // the shim is gone
	if err := wait(t, "end of the client", done); !errors.Is(err, runclient.ErrLeft) {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- runclient.Client{URL: b.addr, Token: testToken}.Stop(id) }()
	time.Sleep(50 * time.Millisecond)
	b.start()
	must(t, wait(t, "end of Stop", stopped))
	wait(t, "end of the run", b.exits)
	if s := b.ex.Session(t).Signals(); fmt.Sprint(s) != "[SIGTERM]" || len(away) != 0 {
		t.Fatalf("signals %v, more calls of Away %d", s, len(away))
	}
	// For the update, the run is not lost.
	if u := b.server.UpdateRuns(); u.Restored != 1 || u.Back != 1 || u.Lost != 0 {
		t.Fatalf("%+v", u)
	}
	must(t, runclient.Client{URL: b.addr, Token: testToken}.Stop(id)) // it ended
	if err := (runclient.Client{URL: b.addr, Token: "bad"}).Stop(id); err == nil {
		t.Fatal("a bad token stops a run")
	}
}

// The broker starts again between the POST and the stream: the client starts
// the run again, and one program runs.
func TestStream2BrokerStartBeforeTheStream(t *testing.T) {
	b := newSite(t, func(p *fakeexecd.Proc) int { return 4 }, nil)
	ids := 0
	done := make(chan *clientResult, 1)
	go func() {
		r := &clientResult{}
		c := runclient.Client{URL: b.addr, Token: testToken, OnStart: func(string) {
			if ids++; ids == 1 {
				b.kill()
				b.start()
			}
		}}
		r.res, r.err = c.Run(strings.NewReader(""), &r.out, &r.errb, "/v1/runs", b.body("claude"), nil)
		done <- r
	}()
	if r := wait(t, "result", done); r.err != nil || r.res.ExitCode != 4 || ids != 2 {
		t.Fatalf("%+v %v, %d starts", r.res, r.err, ids)
	}
	if n := b.ex.Session(t).Starts(); n != 1 {
		t.Fatalf("the program started %d times", n)
	}
}

func TestStream2LimitOverTwoConnections(t *testing.T) {
	ev := `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"seven_day","utilization":1.0,"resetsAt":1797314400}}` + "\n" +
		`{"type":"result","is_error":true,"result":"You've hit your weekly limit"}` + "\n"
	next := make(chan struct{})
	l, _, _ := newLimits(t)
	hits := atomic.Int32{}
	b := newSite(t, func(p *fakeexecd.Proc) int {
		fmt.Fprint(p.Stdout, ev[:40])
		<-next
		fmt.Fprint(p.Stdout, ev[40:])
		return 1
	}, func(s *Server) { s.Limits = l; s.OnRunQuotaHit = func(Run, string, time.Time) { hits.Add(1) } })
	done := b.run(strings.NewReader(""), nil)
	eventually(t, "start", func() bool { b.server.mu.Lock(); defer b.server.mu.Unlock(); return len(b.server.live) == 1 })
	time.Sleep(50 * time.Millisecond)
	b.cut()
	time.Sleep(50 * time.Millisecond)
	close(next)
	r := wait(t, "result", done)
	if r.err != nil || r.res.ExitCode != 1 || r.res.Limit == nil || r.res.Limit.Until.IsZero() || r.out.String() != ev {
		t.Fatalf("%+v %v %q", r.res, r.err, r.out.String())
	}
	eventually(t, "one report", func() bool { return hits.Load() == 1 })
}

func TestStream2CacheGuardCountsOnce(t *testing.T) {
	ev := string(assistantEvent("msg_1", 120_000, 0))
	next := make(chan struct{})
	b := newSite(t, func(p *fakeexecd.Proc) int {
		fmt.Fprint(p.Stdout, ev)
		<-next
		fmt.Fprint(p.Stdout, string(assistantEvent("msg_2", 120_000, 0)))
		select {
		case <-p.Signals:
		case <-p.Killed:
		}
		return 143
	}, func(s *Server) {
		s.CacheGuard = CacheGuardConfig{MaxCacheWrite: 200_000, MaxCold5mRewrites: 9, Cold5mThreshold: 100_000}
	})
	id := b.post()
	for range 3 { // each connection gets the first event again: no confirmation
		c, _, err := dialRaw(b, id, "0")
		must(t, err)
		time.Sleep(30 * time.Millisecond)
		c.Close()
	}
	if s := b.ex.Session(t).Signals(); len(s) != 0 {
		t.Fatalf("the guard counted the event more than one time: %v", s)
	}
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	close(next)
	_, fr := readText(t, c)
	if len(fr) == 0 || fr[len(fr)-1].Code != "CACHE_THRASH" {
		t.Fatalf("%+v", fr)
	}
	if code := wait(t, "end", b.exits); code != 143 {
		t.Fatalf("exit %d", code)
	}
}

func TestStream2ClientGivesUp(t *testing.T) {
	old := runclient.ResumeWait
	runclient.ResumeWait = 300 * time.Millisecond
	defer func() { runclient.ResumeWait = old }()
	b := newSite(t, untilSignal, nil)
	done := b.run(strings.NewReader(""), nil)
	eventually(t, "start", func() bool { b.server.mu.Lock(); defer b.server.mu.Unlock(); return len(b.server.live) == 1 })
	time.Sleep(50 * time.Millisecond)
	b.kill()
	r := wait(t, "result", done)
	if r.err == nil || !strings.Contains(r.err.Error(), "no connection to the broker for 300ms") || r.out.String() != "hello" {
		t.Fatalf("%v %q", r.err, r.out.String())
	}
}

func TestStream2PageShowsTheRestoredRun(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	id := b.post()
	_, _, err := dialRaw(b, id, "0")
	must(t, err)
	b.kill()
	b.sandboxes()
	_, runs := b.next()
	a := &Admin{}
	a.Restored(runs)
	if a.PlatformRuns(key.PlatformMultica) != 1 || a.runs[id] == nil || a.runs[id].since.IsZero() || !a.runs[id].streamed {
		t.Fatalf("%+v", a.runs)
	}
	if errors.Is(a.StopRun(id), errNone) {
		t.Fatal("the owner cannot stop the run")
	}
}
