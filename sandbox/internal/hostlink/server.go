package hostlink

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// Server is the broker side: it accepts host agents and opens streams to them.
type Server struct {
	// Tokens has the SHA-256 of the token of each host name in the token file.
	// It does not change while the server runs: SetToken gives a name one more
	// token. A name with no token cannot connect.
	Tokens map[string][sha256.Size]byte
	// OpenTimeout is how long the broker waits for the host to open a stream
	// (default 30 s).
	OpenTimeout time.Duration
	// PingEvery is the keep-alive interval (default 20 s). A side that hears
	// nothing for 3 intervals closes the connection.
	PingEvery time.Duration
	// OnConnect is called (in a new goroutine) when a host connects.
	OnConnect func(name string)
	// OnNewToken is called when a host agent connects with the token of
	// SetNextToken for the first time. hash is its SHA-256 in hex. The function
	// saves it and calls SetToken with it. nil: only SetToken is called.
	OnNewToken func(name, hash string)
	// Routes adds the routes that need no token to the handler (nil: none).
	Routes func(mux *http.ServeMux)

	mu      sync.Mutex
	added   map[string][sha256.Size]byte // the tokens of SetToken
	next    map[string]nextToken         // the tokens of SetNextToken
	hosts   map[string]*hostConn
	pending map[string]pendingStream
}

// nextToken is a token that takes the place of the one of SetToken at its first
// use. It ends when no host agent uses it before end.
type nextToken struct {
	hash [sha256.Size]byte
	end  time.Time
}

// pendingStream is a stream that the broker asked for and the host did not
// open yet.
type pendingStream struct {
	host string
	ch   chan *ws.Conn
}

type hostConn struct {
	c     *ws.Conn
	token [sha256.Size]byte // the hash of the token that opened the connection
	wm    sync.Mutex        // one writer at a time on the control connection
	// The open streams of this host (under Server.mu). They end with the
	// control connection: a Mac that loses power closes nothing.
	streams map[*ws.Conn]struct{}
	info    AgentInfo // from the hello of the agent (under Server.mu)
	// heard is closed when info has its value: after the first message of the
	// agent, or when none came in helloWait.
	heard     chan struct{}
	heardOnce sync.Once
}

func (h *hostConn) settle() { h.heardOnce.Do(func() { close(h.heard) }) }

// helloWait is how long the broker waits for the first message of an agent. An
// old agent sends its first message, a keep-alive, after 20 s.
const helloWait = 5 * time.Second

// AgentInfo is what a host agent told about itself when it connected.
type AgentInfo struct {
	Version string   // the version of gc-host ("" for an old agent)
	Verbs   []string // the gate verbs that it knows (none for an old agent)
	// TokenStore is that of Hello.
	TokenStore string
}

// Old reports that the agent sent no hello: it is from before the verbs about
// the VM image. Its jobs work as before.
func (i AgentInfo) Old() bool { return len(i.Verbs) == 0 }

// Can reports if the agent knows the verb.
func (i AgentInfo) Can(verb string) bool { return slices.Contains(i.Verbs, verb) }

func (h *hostConn) send(o Open) error {
	b, _ := json.Marshal(o)
	h.wm.Lock()
	defer h.wm.Unlock()
	return h.c.WriteMessage(ws.TextMessage, b)
}

func (s *Server) openTimeout() time.Duration {
	if s.OpenTimeout > 0 {
		return s.OpenTimeout
	}
	return 30 * time.Second
}

func (s *Server) pingEvery() time.Duration {
	if s.PingEvery > 0 {
		return s.PingEvery
	}
	return 20 * time.Second
}

// TokenHash is the form of a token in Server.Tokens.
func TokenHash(token string) [sha256.Size]byte {
	return sha256.Sum256([]byte(strings.TrimSpace(token)))
}

// valid reports if token is the hash of a good token of name. Holds s.mu.
func (s *Server) valid(name string, token [sha256.Size]byte) bool {
	good := false
	for _, tokens := range []map[string][sha256.Size]byte{s.Tokens, s.added} {
		want, ok := tokens[name]
		// Compare also for an unknown name, so the time does not show which names exist.
		same := subtle.ConstantTimeCompare(token[:], want[:]) == 1
		good = good || ok && same
	}
	return s.isNext(name, token) || good
}

// isNext reports if token is the hash of the next token of name, before its
// end. Holds s.mu.
func (s *Server) isNext(name string, token [sha256.Size]byte) bool {
	n, ok := s.next[name]
	same := subtle.ConstantTimeCompare(token[:], n.hash[:]) == 1
	return ok && same && time.Now().Before(n.end)
}

// SetToken gives the host name a token while the server runs. hash is its
// SHA-256 in hex. It replaces the token of an earlier SetToken; a token in
// Tokens stays good, and a token of SetNextToken ends. A connection with a token
// that is not good now ends.
func (s *Server) SetToken(name, hash string) {
	h, ok := parseHash(hash)
	s.mu.Lock()
	if s.added == nil {
		s.added = map[string][sha256.Size]byte{}
	}
	if ok {
		s.added[name] = h
	} else {
		log.Printf("host link: the token of the Mac %s is not a SHA-256 in hex; it is not used", name)
		delete(s.added, name)
	}
	delete(s.next, name)
	c := s.dropBadToken(name)
	s.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// SetNextToken gives the host name a second good token. The token of SetToken
// stays good until a host agent connects with the new one. When none does so
// before end, the new token ends and the old one stays.
func (s *Server) SetNextToken(name, hash string, end time.Time) {
	h, ok := parseHash(hash)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok {
		delete(s.next, name)
		return
	}
	if s.next == nil {
		s.next = map[string]nextToken{}
	}
	s.next[name] = nextToken{h, end}
}

// RemoveToken ends the tokens of SetToken and SetNextToken, and the connection
// that used one of them.
func (s *Server) RemoveToken(name string) {
	s.mu.Lock()
	delete(s.added, name)
	delete(s.next, name)
	c := s.dropBadToken(name)
	s.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// dropBadToken takes the place of name away if its token is not good now, and
// gives the connection to close (nil: none; a request that connects sees in
// control that it lost its place). Holds s.mu: the caller closes the connection
// after the unlock, because a close writes to the network and can wait.
func (s *Server) dropBadToken(name string) *ws.Conn {
	h := s.hosts[name]
	if h == nil || s.valid(name, h.token) {
		return nil
	}
	delete(s.hosts, name)
	return h.c
}

func parseHash(s string) (hash [sha256.Size]byte, ok bool) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return hash, false
	}
	return [sha256.Size]byte(b), true
}

// auth returns the host name of a request with a correct token, or "", and the
// hash of the token.
func (s *Server) auth(r *http.Request) (string, [sha256.Size]byte) {
	name := r.URL.Query().Get("name")
	tok, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	got := TokenHash(tok)
	s.mu.Lock()
	good := s.valid(name, got)
	s.mu.Unlock()
	if !good || !found || tok == "" || !HostNameRe.MatchString(name) {
		return "", got
	}
	return name, got
}

// Handler serves ControlPath, StreamPath and Routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	if s.Routes != nil {
		s.Routes(mux)
	}
	mux.HandleFunc("GET "+ControlPath, s.control)
	mux.HandleFunc("GET "+StreamPath, s.stream)
	return mux
}

func (s *Server) control(w http.ResponseWriter, r *http.Request) {
	name, token := s.auth(r)
	if name == "" {
		log.Printf("host link: a connection with a wrong name or token was refused (%s)", r.RemoteAddr)
		http.Error(w, "refused", http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	first := s.isNext(name, token)
	s.mu.Unlock()
	if first {
		// The old token ends here, and the old host agent loses its place.
		use := s.OnNewToken
		if use == nil {
			use = s.SetToken
		}
		use(name, hex.EncodeToString(token[:]))
	}
	s.mu.Lock()
	if s.hosts == nil {
		s.hosts = map[string]*hostConn{}
	}
	if s.hosts[name] != nil {
		s.mu.Unlock()
		log.Printf("host link: a second agent with the name %s was refused (%s)", name, r.RemoteAddr)
		http.Error(w, "this host name is connected", http.StatusConflict)
		return
	}
	// Keep the place while the upgrade runs.
	h := &hostConn{heard: make(chan struct{}), token: token}
	s.hosts[name] = h
	_ = s.dropBadToken(name) // the token can end after auth; h has no connection yet
	s.mu.Unlock()
	drop := func() {
		s.mu.Lock()
		if s.hosts[name] == h {
			delete(s.hosts, name)
		}
		s.mu.Unlock()
	}
	up := ws.Upgrader{ReadLimit: maxFrame}
	c, err := up.Upgrade(w, r)
	if err != nil {
		drop()
		return
	}
	s.mu.Lock()
	h.c = c
	lost := s.hosts[name] != h
	s.mu.Unlock()
	if lost { // the token ended
		c.Close()
		return
	}
	log.Printf("host link: Mac %s connected (%s)", name, r.RemoteAddr)
	if s.OnConnect != nil {
		go s.OnConnect(name)
	}
	wait := time.AfterFunc(helloWait, h.settle)
	done := make(chan struct{})
	go func() { // keep-alive to the host
		t := time.NewTicker(s.pingEvery())
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if h.send(Open{Op: "ping"}) != nil {
					c.Close()
					return
				}
			}
		}
	}()
	for { // the host sends its hello, then only keep-alives
		_ = c.SetReadDeadline(time.Now().Add(3 * s.pingEvery()))
		_, b, err := c.ReadMessage()
		if err != nil {
			break
		}
		var m Hello
		if json.Unmarshal(b, &m) == nil && m.Op == "hello" {
			s.mu.Lock()
			h.info = AgentInfo{Version: cleanText(m.Version, 64), Verbs: m.Verbs, TokenStore: cleanText(m.TokenStore, 16)}
			s.mu.Unlock()
		}
		h.settle()
	}
	close(done)
	c.Close()
	drop()
	wait.Stop()
	h.settle()
	s.mu.Lock()
	open := h.streams
	h.streams = nil
	s.mu.Unlock()
	for sc := range open {
		sc.Close()
	}
	log.Printf("host link: Mac %s disconnected", name)
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	name, _ := s.auth(r)
	if name == "" {
		http.Error(w, "refused", http.StatusUnauthorized)
		return
	}
	id := r.URL.Query().Get("id")
	s.mu.Lock()
	p := s.pending[id]
	if p.host != name { // a stream belongs to the Mac that was asked for it
		p = pendingStream{}
	} else {
		delete(s.pending, id)
	}
	s.mu.Unlock()
	ch := p.ch
	if ch == nil {
		http.Error(w, "no such stream", http.StatusNotFound)
		return
	}
	up := ws.Upgrader{ReadLimit: maxFrame}
	c, err := up.Upgrade(w, r)
	if err != nil {
		close(ch)
		return
	}
	ch <- c
}

// Connected reports if the host agent of name is connected.
func (s *Server) Connected(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hosts[name]
	return h != nil && h.c != nil
}

// AgentInfo gives the version and the verbs of the host agent. In the first
// moment of a connection it waits for the hello, 5 s at most.
func (s *Server) AgentInfo(ctx context.Context, host string) (AgentInfo, error) {
	s.mu.Lock()
	h := s.hosts[host]
	if h == nil || h.c == nil {
		s.mu.Unlock()
		return AgentInfo{}, &ErrNotConnected{host}
	}
	s.mu.Unlock()
	select {
	case <-h.heard:
	case <-ctx.Done():
		return AgentInfo{}, ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hosts[host] != h {
		return AgentInfo{}, &ErrNotConnected{host}
	}
	return h.info, nil
}

// TokenOnDisk tells that the machine is connected and keeps its token in a file.
func (s *Server) TokenOnDisk(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.hosts[name]
	if h == nil || h.c == nil {
		return false
	}
	select {
	case <-h.heard:
		return h.info.TokenStore == ""
	default:
		return false
	}
}

// ErrOldAgent is the error of a verb that the host agent of a Mac does not know.
type ErrOldAgent struct{ Host string }

func (e *ErrOldAgent) Error() string {
	return "the host agent of Mac " + e.Host + " is too old for this; install the host agent again on that Mac"
}

// ErrNotConnected is the error of an operation on a host with no agent.
type ErrNotConnected struct{ Host string }

func (e *ErrNotConnected) Error() string { return "Mac " + e.Host + " is not connected" }

// abandon closes a stream that arrives after the broker gave up. Without
// this, the host would run the operation on a stream with no reader.
func (s *Server) abandon(ch chan *ws.Conn, closeConn func(*ws.Conn)) {
	go func() {
		if c := <-ch; c != nil {
			closeConn(c)
		}
	}()
}

// open asks the host to open a stream for o and returns it. The caller calls
// release when the stream is done.
func (s *Server) open(ctx context.Context, host string, o Open) (c *ws.Conn, release func(), err error) {
	s.mu.Lock()
	h := s.hosts[host]
	if h == nil || h.c == nil {
		s.mu.Unlock()
		return nil, nil, &ErrNotConnected{host}
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		s.mu.Unlock()
		return nil, nil, err
	}
	o.Op, o.ID = "open", hex.EncodeToString(b)
	ch := make(chan *ws.Conn, 1)
	if s.pending == nil {
		s.pending = map[string]pendingStream{}
	}
	s.pending[o.ID] = pendingStream{host, ch}
	s.mu.Unlock()
	// forget ends the wait. If the host took the entry in this moment, its
	// stream still arrives: close it then.
	forget := func() {
		s.mu.Lock()
		_, waits := s.pending[o.ID]
		delete(s.pending, o.ID)
		s.mu.Unlock()
		if !waits {
			s.abandon(ch, func(c *ws.Conn) { c.Close() })
		}
	}
	if err := h.send(o); err != nil {
		forget()
		return nil, nil, fmt.Errorf("Mac %s: %w", host, err)
	}
	t := time.NewTimer(s.openTimeout())
	defer t.Stop()
	select {
	case c := <-ch:
		if c == nil {
			return nil, nil, fmt.Errorf("Mac %s: the stream did not open", host)
		}
		s.mu.Lock()
		if s.hosts[host] != h {
			s.mu.Unlock()
			c.Close()
			return nil, nil, &ErrNotConnected{host}
		}
		if h.streams == nil {
			h.streams = map[*ws.Conn]struct{}{}
		}
		h.streams[c] = struct{}{}
		s.mu.Unlock()
		return c, func() {
			s.mu.Lock()
			delete(h.streams, c)
			s.mu.Unlock()
		}, nil
	case <-t.C:
		forget()
		return nil, nil, fmt.Errorf("Mac %s: no answer in %s", host, s.openTimeout())
	case <-ctx.Done():
		forget()
		return nil, nil, ctx.Err()
	}
}

// Gate runs one VM command on the host and returns its output.
func (s *Server) Gate(ctx context.Context, host, verb, name string, cpu, memMB int) (string, error) {
	return s.gate(ctx, host, Open{Kind: "gate", Verb: verb, Name: name, CPU: cpu, MemoryMB: memMB})
}

// Create makes a VM on the host from the base image. diskGB is the disk size
// of the VM (0: the size of the base image).
func (s *Server) Create(ctx context.Context, host, name string, cpu, memMB, diskGB int) error {
	_, err := s.gate(ctx, host, Open{Kind: "gate", Verb: "create", Name: name, CPU: cpu, MemoryMB: memMB, DiskGB: diskGB})
	return err
}

func (s *Server) gate(ctx context.Context, host string, o Open) (string, error) {
	verb, name := o.Verb, o.Name
	if !gateVerbs[verb] {
		return "", fmt.Errorf("unknown gate command %q", verb)
	}
	if verb != "list" && !VMNameRe.MatchString(name) {
		return "", fmt.Errorf("invalid VM name %q", name)
	}
	return s.ask(ctx, host, o)
}

// ImageStatus asks the Mac for the state of its VM image. The error is
// *ErrNotConnected or *ErrOldAgent when the Mac cannot be asked.
func (s *Server) ImageStatus(ctx context.Context, host string) (ImageStatus, error) {
	return s.image(ctx, host, verbImageStatus)
}

// ImageBuild asks the Mac to build its VM image, and gives the state after the
// start; it does not wait for the end. When a build runs or the image is
// there, the Mac starts nothing.
func (s *Server) ImageBuild(ctx context.Context, host string) (ImageStatus, error) {
	return s.image(ctx, host, verbImageBuild)
}

func (s *Server) image(ctx context.Context, host, verb string) (ImageStatus, error) {
	info, err := s.AgentInfo(ctx, host)
	if err != nil {
		return ImageStatus{}, err
	}
	if !info.Can(verb) {
		return ImageStatus{}, &ErrOldAgent{host}
	}
	out, err := s.ask(ctx, host, Open{Kind: "gate", Verb: verb})
	if err != nil {
		return ImageStatus{}, err
	}
	var st ImageStatus
	if json.Unmarshal([]byte(out), &st) != nil ||
		!slices.Contains([]string{ImageNone, ImageBuilding, ImageReady, ImageFailed}, st.State) {
		return ImageStatus{}, fmt.Errorf("Mac %s: %s: bad answer", host, verb)
	}
	// The texts go to a page: the broker does not trust that the Mac cut them.
	st.Phase, st.Error = cleanText(st.Phase, maxPhase), cleanText(st.Error, 2*maxTail)
	return st, nil
}

// ask sends one gate command and gives the output of its result.
func (s *Server) ask(ctx context.Context, host string, o Open) (string, error) {
	verb := o.Verb
	c, release, err := s.open(ctx, host, o)
	if err != nil {
		return "", err
	}
	defer release()
	defer c.Close()
	type res struct {
		b   []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		_, b, err := c.ReadMessage()
		ch <- res{b, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return "", fmt.Errorf("Mac %s: %s: the connection broke: %w", host, verb, r.err)
		}
		var g GateResult
		if err := json.Unmarshal(r.b, &g); err != nil {
			return "", fmt.Errorf("Mac %s: %s: bad answer", host, verb)
		}
		if !g.OK {
			return g.Out, fmt.Errorf("Mac %s: %s: %s", host, verb, g.Error)
		}
		return g.Out, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// Exec starts one bash command in a VM on the host.
func (s *Server) Exec(ctx context.Context, host, vm, cmd string) (*ExecStream, error) {
	if !VMNameRe.MatchString(vm) {
		return nil, fmt.Errorf("invalid VM name %q", vm)
	}
	c, release, err := s.open(ctx, host, Open{Kind: "exec", Name: vm, Cmd: cmd})
	if err != nil {
		return nil, err
	}
	e := &ExecStream{c: c, release: release, done: make(chan struct{})}
	e.outR, e.outW = io.Pipe()
	e.errR, e.errW = io.Pipe()
	go e.read()
	return e, nil
}

// ExecStream is a command that runs in a VM.
type ExecStream struct {
	c          *ws.Conn
	release    func()
	outR, errR *io.PipeReader
	outW, errW *io.PipeWriter
	done       chan struct{}
	code       int
	err        error
	inMu       sync.Mutex
	inClosed   bool
}

func (e *ExecStream) read() {
	defer close(e.done)
	defer e.release()
	e.code = -1
	for {
		mt, b, err := e.c.ReadMessage()
		if err != nil {
			e.err = fmt.Errorf("the connection to the Mac broke: %w", err)
			break
		}
		if mt == ws.TextMessage {
			var ctl Ctl
			if json.Unmarshal(b, &ctl) == nil && ctl.Type == "exit" {
				e.code = ctl.Code
				if ctl.Error != "" {
					e.err = errors.New(ctl.Error)
				}
				break
			}
			continue
		}
		if len(b) < 1 {
			continue
		}
		// A Write to a pipe waits for the reader: this is the flow control.
		// A reader that was closed gives an error, which is not a problem.
		switch b[0] {
		case FrameStdout:
			_, _ = e.outW.Write(b[1:])
		case FrameStderr:
			_, _ = e.errW.Write(b[1:])
		}
	}
	if e.err != nil {
		e.outW.CloseWithError(e.err)
		e.errW.CloseWithError(e.err)
	} else {
		e.outW.Close()
		e.errW.Close()
	}
	e.c.Close()
}

type execStdin struct{ e *ExecStream }

func (w execStdin) Write(p []byte) (int, error) {
	e := w.e
	e.inMu.Lock()
	defer e.inMu.Unlock()
	if e.inClosed {
		return 0, io.ErrClosedPipe
	}
	n := 0
	buf := make([]byte, 0, 1+chunk)
	for len(p) > 0 {
		k := min(len(p), chunk)
		buf = append(buf[:0], FrameStdin)
		buf = append(buf, p[:k]...)
		if err := e.c.WriteMessage(ws.BinaryMessage, buf); err != nil {
			return n, err
		}
		n += k
		p = p[k:]
	}
	return n, nil
}

func (w execStdin) Close() error {
	e := w.e
	e.inMu.Lock()
	defer e.inMu.Unlock()
	if e.inClosed {
		return nil
	}
	e.inClosed = true
	b, _ := json.Marshal(Ctl{Type: "stdin_close"})
	return e.c.WriteMessage(ws.TextMessage, b)
}

// Stdin is the input of the command. Close it to give the command an end of input.
func (e *ExecStream) Stdin() io.WriteCloser { return execStdin{e} }
func (e *ExecStream) Stdout() io.Reader     { return e.outR }
func (e *ExecStream) Stderr() io.Reader     { return e.errR }

// Wait returns the exit code after the command ended (-1 with an error if
// the connection broke first). Read Stdout and Stderr to the end first, or
// close the stream.
func (e *ExecStream) Wait() (int, error) {
	<-e.done
	return e.code, e.err
}

// Close ends the stream. If the command still runs, the host agent stops it.
func (e *ExecStream) Close() error {
	e.outR.Close()
	e.errR.Close()
	return e.c.Close()
}

// Close disconnects all host agents (the broker stops). They connect again
// to the next broker.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.hosts {
		if h.c != nil {
			h.c.Close()
		}
	}
}

// ReadTokens reads the token file of the broker: one line "name sha256-hex"
// for each Mac. The broker keeps no token, only its SHA-256.
func ReadTokens(path string) (map[string][sha256.Size]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string][sha256.Size]byte{}
	for i, ln := range strings.Split(string(b), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		f := strings.Fields(ln)
		if len(f) != 2 || !HostNameRe.MatchString(f[0]) {
			return nil, fmt.Errorf("%s line %d: want \"name sha256\"", path, i+1)
		}
		h, ok := parseHash(f[1])
		if !ok {
			return nil, fmt.Errorf("%s line %d: the second word is not a SHA-256 in hex", path, i+1)
		}
		if _, dup := out[f[0]]; dup {
			return nil, fmt.Errorf("%s line %d: the name %s is there twice", path, i+1, f[0])
		}
		out[f[0]] = h
	}
	return out, nil
}
