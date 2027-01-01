package hostlink

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// Runner does the work on the Mac. The real one is Tart.
type Runner interface {
	// Gate runs one VM command (list, create, start, stop, delete) and
	// returns its output.
	Gate(ctx context.Context, verb, name string, cpu, memMB int) (string, error)
	// Exec starts one bash command in a VM.
	Exec(ctx context.Context, vm, cmd string) (Proc, error)
}

// DiskSizer is a Runner that can make the disk of a new VM bigger.
type DiskSizer interface {
	// GrowDisk sets the disk of the VM to gb GB when that is more than it
	// has. An error is only logged: the VM keeps the size of the base image.
	GrowDisk(ctx context.Context, name string, gb int)
}

// Proc is a command that runs in a VM. Read Stdout and Stderr to the end
// before Wait.
type Proc interface {
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Stderr() io.Reader
	Wait() (int, error)
	// Kill stops the command and all its processes in the VM. A second call
	// waits for the end of the first one.
	Kill()
}

var (
	// ErrRefused: the broker does not know this name and token.
	ErrRefused = errors.New("the broker refused the name or the token")
	// ErrWrongCert: the server is not the broker that the configuration names.
	ErrWrongCert = errors.New("the certificate of the broker is not the configured one")
)

// Agent is the host side. It connects out to the broker and listens on no port.
type Agent struct {
	Name       string // the name of this Mac at the broker
	Version    string // of this program; the broker shows it
	BrokerAddr string // host:port of the broker
	Token      string
	TokenStore string // where this machine keeps the token (Hello)
	CertSHA256 string // hex SHA-256 of the broker certificate
	Runner     Runner
	// Dial, when set, makes the connection to BrokerAddr (a mesh network).
	// When nil the agent dials BrokerAddr over IPv4.
	Dial func(ctx context.Context, addr string) (net.Conn, error)

	PingEvery  time.Duration // default 20 s
	AskEvery   time.Duration // between two questions of Ask; default 5 s
	MinBackoff time.Duration // default 1 s
	MaxBackoff time.Duration // default 30 s
	Logf       func(format string, a ...any)

	active sync.WaitGroup // the operations in progress

	// For tests of the failure cases.
	dropOpens atomic.Bool
	mute      atomic.Bool
}

func (a *Agent) logf(format string, v ...any) {
	if a.Logf != nil {
		a.Logf(format, v...)
		return
	}
	log.Printf(format, v...)
}

func or(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// dialTLS connects to the broker over TLS. The certificate must be the configured
// one; no CA and no host name are part of the check. It sets wrongCert when the
// certificate is a different one.
func (a *Agent) dialTLS(ctx context.Context, wrongCert *atomic.Bool) (net.Conn, error) {
	want, err := hex.DecodeString(strings.ToLower(strings.ReplaceAll(a.CertSHA256, ":", "")))
	if err != nil || len(want) != sha256.Size {
		wrongCert.Store(true)
		return nil, fmt.Errorf("%w: cert_sha256 is not 64 hex characters", ErrWrongCert)
	}
	var raw net.Conn
	if a.Dial != nil {
		dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		raw, err = a.Dial(dctx, a.BrokerAddr)
		cancel()
	} else {
		nd := net.Dialer{Timeout: 10 * time.Second}
		// tcp4: a .local name also gives a link-local IPv6 address, and
		// the broker port is published for IPv4 only.
		raw, err = nd.DialContext(ctx, "tcp4", a.BrokerAddr)
	}
	if err != nil {
		return nil, err
	}
	tc := tls.Client(raw, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // the fingerprint check below is the verification
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || !sameCert(cs.PeerCertificates[0], want) {
				wrongCert.Store(true)
				return ErrWrongCert
			}
			return nil
		},
	})
	if err := tc.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	return tc, nil
}

// dial opens a WebSocket to the broker over TLS (dialTLS).
func (a *Agent) dial(ctx context.Context, path string, q url.Values) (*ws.Conn, error) {
	var wrongCert atomic.Bool
	d := ws.Dialer{HandshakeTimeout: 20 * time.Second,
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return a.dialTLS(ctx, &wrongCert) }}
	h := http.Header{"Authorization": {"Bearer " + a.Token}}
	q.Set("name", a.Name)
	// TLS is in the dial function, so the URL has the plain scheme.
	c, resp, err := d.DialContext(ctx, "ws://"+a.BrokerAddr+path+"?"+q.Encode(), h)
	if err != nil {
		switch {
		case wrongCert.Load():
			return nil, ErrWrongCert
		case resp != nil && resp.StatusCode == http.StatusUnauthorized:
			return nil, ErrRefused
		case resp != nil:
			return nil, fmt.Errorf("the broker answered %s", resp.Status)
		}
		return nil, err
	}
	return c, nil
}

func sameCert(c *x509.Certificate, want []byte) bool {
	got := sha256.Sum256(c.Raw)
	return subtle.ConstantTimeCompare(got[:], want) == 1
}

// Run keeps the connection to the broker until ctx ends. It returns an error
// only when a retry cannot help (ErrRefused, ErrWrongCert).
func (a *Agent) Run(ctx context.Context) error {
	lo, hi := or(a.MinBackoff, time.Second), or(a.MaxBackoff, 30*time.Second)
	wait := lo
	for {
		connected, err := a.session(ctx)
		if ctx.Err() != nil {
			a.drain()
			return nil
		}
		if errors.Is(err, ErrRefused) || errors.Is(err, ErrWrongCert) {
			a.logf("host agent: %v", err)
			return err
		}
		if connected {
			wait = lo
		}
		a.logf("host agent: no connection to the broker (%v); the next try is in %s", err, wait)
		select {
		case <-ctx.Done():
			a.drain()
			return nil
		case <-time.After(wait):
		}
		wait = min(2*wait, hi)
	}
}

// drain waits for the operations in progress after ctx ended: each command
// in a VM is stopped there. The limit is below the stop time that launchd gives.
func (a *Agent) drain() {
	done := make(chan struct{})
	go func() { a.active.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(25 * time.Second):
		a.logf("host agent: stop with operations in progress")
	}
}

// session is one life of the control connection.
func (a *Agent) session(ctx context.Context) (connected bool, err error) {
	c, err := a.dial(ctx, ControlPath, url.Values{})
	if err != nil {
		return false, err
	}
	defer c.Close()
	a.logf("host agent: connected to the broker at %s as %s", a.BrokerAddr, a.Name)
	hello, _ := json.Marshal(Hello{Op: "hello", Version: a.Version, Verbs: a.verbs(), TokenStore: a.TokenStore})
	if err := c.WriteMessage(ws.TextMessage, hello); err != nil {
		return true, err
	}
	every := or(a.PingEvery, 20*time.Second)
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		ping, _ := json.Marshal(Open{Op: "ping"})
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				c.Close()
				return
			case <-t.C:
				if a.mute.Load() {
					continue
				}
				if c.WriteMessage(ws.TextMessage, ping) != nil {
					c.Close()
					return
				}
			}
		}
	}()
	for {
		_ = c.SetReadDeadline(time.Now().Add(3 * every))
		_, b, err := c.ReadMessage()
		if err != nil {
			return true, err
		}
		var o Open
		if json.Unmarshal(b, &o) != nil || o.Op != "open" || a.dropOpens.Load() {
			continue
		}
		a.active.Add(1)
		go func() { defer a.active.Done(); a.serve(ctx, o) }()
	}
}

// verbs are the gate verbs that this host agent knows.
func (a *Agent) verbs() []string {
	out := slices.Collect(maps.Keys(gateVerbs))
	if _, ok := a.Runner.(ImageBuilder); ok {
		out = slices.AppendSeq(out, maps.Keys(imageVerbs))
	}
	slices.Sort(out)
	return out
}

// check refuses a message that the broker must never send. The broker checks
// the same things; the host agent does not trust that.
func (a *Agent) check(o Open) error {
	switch o.Kind {
	case "gate":
		if _, ok := a.Runner.(ImageBuilder); ok && imageVerbs[o.Verb] {
			if o != (Open{Op: o.Op, ID: o.ID, Kind: o.Kind, Verb: o.Verb}) {
				return fmt.Errorf("command %q has no parameter", o.Verb)
			}
			return nil
		}
		if !gateVerbs[o.Verb] {
			return fmt.Errorf("command %q is not allowed", o.Verb)
		}
		if o.Verb == "list" {
			return nil
		}
		if !VMNameRe.MatchString(o.Name) {
			return errors.New("bad VM name")
		}
		if o.Verb == "create" && (o.CPU < 1 || o.CPU > 99 || o.MemoryMB < 1024 || o.MemoryMB > 999999) {
			return errors.New("bad CPU or memory value")
		}
		if o.DiskGB != 0 && (o.Verb != "create" || o.DiskGB < 20 || o.DiskGB > 4000) {
			return errors.New("bad disk value")
		}
		return nil
	case "exec":
		if !VMNameRe.MatchString(o.Name) {
			return errors.New("bad VM name")
		}
		if o.Cmd == "" {
			return errors.New("no command")
		}
		return nil
	}
	return fmt.Errorf("kind %q is not allowed", o.Kind)
}

// gateLimit is the time limit of one gate command (start waits for the VM).
const gateLimit = 10 * time.Minute

// gate runs one gate command that check accepted.
func (a *Agent) gate(ctx context.Context, o Open) (string, error) {
	if imageVerbs[o.Verb] {
		ib := a.Runner.(ImageBuilder)
		do := ib.ImageStatus
		if o.Verb == verbImageBuild {
			do = ib.ImageBuild
		}
		st, err := do(ctx)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(st)
		return string(b), err
	}
	out, err := a.Runner.Gate(ctx, o.Verb, o.Name, o.CPU, o.MemoryMB)
	if ds, ok := a.Runner.(DiskSizer); ok && err == nil && o.Verb == "create" && o.DiskGB > 0 {
		ds.GrowDisk(ctx, o.Name, o.DiskGB)
	}
	return out, err
}

// serve opens the stream of one operation and does the operation.
func (a *Agent) serve(ctx context.Context, o Open) {
	c, err := a.dial(ctx, StreamPath, url.Values{"id": {o.ID}})
	if err != nil {
		a.logf("host agent: cannot open the stream for %s %s %s: %v", o.Kind, o.Verb, o.Name, err)
		return
	}
	defer c.Close()
	send := func(v any) {
		b, _ := json.Marshal(v)
		_ = c.WriteMessage(ws.TextMessage, b)
	}
	cerr := a.check(o)
	if cerr != nil {
		a.logf("host agent: refused a message from the broker: %v", cerr)
	}
	if o.Kind != "exec" {
		res := GateResult{}
		if cerr != nil {
			res.Error = cerr.Error()
		} else {
			gctx, cancel := context.WithTimeout(ctx, gateLimit)
			out, err := a.gate(gctx, o)
			cancel()
			res.OK, res.Out = err == nil, out
			if err != nil {
				res.Error = err.Error()
				a.logf("host agent: %s %s: %v", o.Verb, o.Name, err)
			}
		}
		send(res)
		_ = c.CloseNormal()
		return
	}
	var p Proc
	if cerr == nil {
		p, cerr = a.Runner.Exec(ctx, o.Name, o.Cmd)
	}
	if cerr != nil {
		send(Ctl{Type: "exit", Code: -1, Error: cerr.Error()})
		_ = c.CloseNormal()
		return
	}
	var ended atomic.Bool
	// The host agent stops: stop the command in the VM too.
	stopKill := context.AfterFunc(ctx, p.Kill)
	go func() { // broker to host
		for {
			mt, b, err := c.ReadMessage()
			if err != nil {
				// The broker closed the stream, or the network broke.
				if !ended.Load() {
					p.Kill()
				}
				return
			}
			if mt == ws.TextMessage {
				var ctl Ctl
				if json.Unmarshal(b, &ctl) == nil && ctl.Type == "stdin_close" {
					_ = p.Stdin().Close()
				}
				continue
			}
			if len(b) > 1 && b[0] == FrameStdin {
				// A command that ended does not read: not an error of the stream.
				_, _ = p.Stdin().Write(b[1:])
			}
		}
	}()
	var wg sync.WaitGroup
	pump := func(r io.Reader, kind byte) {
		defer wg.Done()
		buf := make([]byte, 1+chunk)
		buf[0] = kind
		for {
			n, err := r.Read(buf[1:])
			if n > 0 {
				if c.WriteMessage(ws.BinaryMessage, buf[:1+n]) != nil {
					p.Kill()
					_, _ = io.Copy(io.Discard, r)
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	wg.Add(2)
	go pump(p.Stdout(), FrameStdout)
	go pump(p.Stderr(), FrameStderr)
	wg.Wait()
	code, werr := p.Wait()
	ended.Store(true)
	if !stopKill() {
		// The host agent stops, and Kill runs. A second call waits for its end,
		// so drain waits for it too.
		defer p.Kill()
	}
	ctl := Ctl{Type: "exit", Code: code}
	if werr != nil {
		ctl.Error = werr.Error()
	}
	send(ctl)
	_ = c.CloseNormal()
}
