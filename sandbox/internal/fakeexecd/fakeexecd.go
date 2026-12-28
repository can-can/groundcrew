// Package fakeexecd is an execd for tests: sessions with pipes, as the real one
// with the patches of opensandbox/patches gives them. A program is a Go
// function.
package fakeexecd

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// Proc is what a program gets.
type Proc struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Signals        chan string // SIGTERM and SIGINT
	Killed         chan struct{}
}

// Execd is the server. Set Program before the first session.
type Execd struct {
	*httptest.Server
	Program func(p *Proc) int
	// Old: an execd without sessions that can have more than one connection.
	Old bool
	// Buffer is the output that waits for a confirmation, before a write
	// waits. The real one has 8 MB. 0: Limit.
	Buffer int

	mu       sync.Mutex
	sessions map[string]*Session
	conns    map[*ws.Conn]bool
	posts    int
}

// New starts an execd.
func New(t *testing.T, program func(p *Proc) int) *Execd {
	e := &Execd{Program: program, sessions: map[string]*Session{}, conns: map[*ws.Conn]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /pty", e.post)
	mux.HandleFunc("GET /pty/{id}/stream", e.stream)
	mux.HandleFunc("GET /pty/{id}/ws", e.old)
	e.Server = httptest.NewServer(mux)
	t.Cleanup(func() { e.Drop(); e.Close() })
	return e
}

// Addr is the host and port.
func (e *Execd) Addr() string { return strings.TrimPrefix(e.URL, "http://") }

// Drop breaks all connections.
func (e *Execd) Drop() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for c := range e.conns {
		c.Close()
	}
}

// Forget removes all sessions, as a new start of execd does.
func (e *Execd) Forget() {
	e.mu.Lock()
	clear(e.sessions)
	e.mu.Unlock()
	e.Drop()
}

// Started reports if a program started.
func (e *Execd) Started() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, s := range e.sessions {
		if s.Starts() > 0 {
			return true
		}
	}
	return false
}

// Session gives the only session whose program started. A broker that is killed
// before that leaves a session with no program.
func (e *Execd) Session(t *testing.T) *Session {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	var found *Session
	n := 0
	for _, s := range e.sessions {
		if s.Starts() > 0 {
			found = s
			n++
		}
	}
	if n > 1 {
		t.Fatalf("%d programs started, want 1", n)
	}
	if found == nil {
		for _, s := range e.sessions {
			return s
		}
		t.Fatal("no session")
	}
	return found
}

func (e *Execd) post(w http.ResponseWriter, r *http.Request) {
	var rq struct {
		Resumable bool `json:"resumable"`
	}
	_ = json.NewDecoder(r.Body).Decode(&rq)
	e.mu.Lock()
	e.posts++
	id := fmt.Sprintf("s%d", e.posts)
	s := &Session{e: e, wait: make(chan struct{}), exited: make(chan struct{})}
	pr, pw := io.Pipe()
	s.stdinR, s.stdinW = pr, pw
	s.proc = &Proc{Stdin: pr, Stdout: &out{s, 0}, Stderr: &out{s, 1}, Signals: make(chan string, 8), Killed: make(chan struct{})}
	e.sessions[id] = s
	e.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"session_id": id, "resumable": rq.Resumable && !e.Old})
}

// Session is one program.
type Session struct {
	e      *Execd
	proc   *Proc
	stdinR *io.PipeReader
	stdinW *io.PipeWriter
	exited chan struct{}
	code   int
	kill   sync.Once

	mu      sync.Mutex
	starts  int
	data    [2][]byte
	base    [2]int64
	stdin   int64
	closed  bool
	acked   bool
	signals []string
	conn    *ws.Conn
	wait    chan struct{} // closed and replaced at each change
}

// Limit is a small Buffer, so that the tests get to it.
const Limit = 1 << 20

func (s *Session) changed() { close(s.wait); s.wait = make(chan struct{}) }

func (s *Session) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("starts %d, stdin %d (closed %v), stdout %d+%d, stderr %d+%d, exit confirmed %v", s.starts, s.stdin, s.closed, s.base[0], len(s.data[0]), s.base[1], len(s.data[1]), s.acked)
}

// Starts is how often the program started.
func (s *Session) Starts() int { s.mu.Lock(); defer s.mu.Unlock(); return s.starts }

// Acked reports if a client confirmed the exit.
func (s *Session) Acked() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.acked }

// Signals gives all signals.
func (s *Session) Signals() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.signals...)
}

type out struct {
	s *Session
	i int
}

func (o *out) Write(b []byte) (int, error) {
	o.s.mu.Lock()
	defer o.s.mu.Unlock()
	limit := o.s.e.Buffer
	if limit == 0 {
		limit = Limit
	}
	for len(o.s.data[o.i]) >= limit {
		wait := o.s.wait
		o.s.mu.Unlock()
		select {
		case <-wait:
		case <-o.s.proc.Killed:
			o.s.mu.Lock()
			return 0, io.ErrClosedPipe
		}
		o.s.mu.Lock()
	}
	o.s.data[o.i] = append(o.s.data[o.i], b...)
	o.s.changed()
	return len(b), nil
}

func (s *Session) start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts > 0 {
		return
	}
	s.starts++
	go func() {
		code := make(chan int, 1)
		go func() { code <- s.e.Program(s.proc) }()
		select {
		case s.code = <-code:
		case <-s.proc.Killed:
			s.code = 137
		}
		s.stdinR.Close()
		close(s.exited)
	}()
}

func (s *Session) signal(name string) {
	s.mu.Lock()
	s.signals = append(s.signals, name)
	s.mu.Unlock()
	if name == "SIGKILL" {
		s.kill.Do(func() { close(s.proc.Killed) })
		return
	}
	select {
	case s.proc.Signals <- name:
	default:
	}
}

func (e *Execd) upgrade(w http.ResponseWriter, r *http.Request) (*Session, *ws.Conn) {
	e.mu.Lock()
	s := e.sessions[r.PathValue("id")]
	e.mu.Unlock()
	if s == nil {
		http.Error(w, "no session", http.StatusNotFound)
		return nil, nil
	}
	up := ws.Upgrader{Subprotocols: []string{"opensandbox-pty"}}
	c, err := up.Upgrade(w, r)
	if err != nil {
		return nil, nil
	}
	e.mu.Lock()
	e.conns[c] = true
	e.mu.Unlock()
	return s, c
}

func text(c *ws.Conn, v any) error {
	b, _ := json.Marshal(v)
	return c.WriteMessage(ws.TextMessage, b)
}

func (e *Execd) stream(w http.ResponseWriter, r *http.Request) {
	s, c := e.upgrade(w, r)
	if c == nil {
		return
	}
	defer c.Close()
	s.start()
	s.mu.Lock()
	if s.conn != nil {
		s.conn.Close()
	}
	s.conn = c
	var pos [2]int64
	for i, name := range []string{"stdout", "stderr"} {
		n, _ := strconv.ParseInt(r.URL.Query().Get(name), 10, 64)
		if n < 0 {
			n = s.base[i] + int64(len(s.data[i]))
		}
		pos[i] = max(n, s.base[i])
	}
	hello := wire.StreamFrame{Type: "connected", Stdin: s.stdin, StdinClosed: s.closed, Stdout: pos[0], Stderr: pos[1]}
	s.mu.Unlock()
	_ = text(c, hello)
	done := make(chan struct{})
	go func() {
		defer c.Close()
		for ended := false; ; {
			s.mu.Lock()
			if s.conn != c { // a new stream has the output: its client can drop what this one did not send
				s.mu.Unlock()
				return
			}
			sent, wait := false, s.wait
			for i := range pos {
				if b := s.data[i][pos[i]-s.base[i]:]; len(b) > 0 {
					b = append([]byte{byte(i + 1)}, b[:min(len(b), 16<<10)]...)
					s.mu.Unlock()
					if c.WriteMessage(ws.BinaryMessage, b) != nil {
						return
					}
					s.mu.Lock()
					pos[i] += int64(len(b) - 1)
					sent = true
				}
			}
			s.mu.Unlock()
			if sent {
				continue
			}
			if ended {
				_ = text(c, map[string]any{"type": "exit", "exit_code": s.code})
				select {
				case <-done:
				case <-time.After(3 * time.Second):
				}
				return
			}
			select {
			case <-wait:
			case <-done:
				return
			case <-s.exited:
				ended = true
			}
		}
	}()
	defer close(done)
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			return
		}
		if mt == ws.BinaryMessage {
			off, b := int64(binary.BigEndian.Uint64(b[1:9])), b[9:]
			s.mu.Lock()
			if off > s.stdin {
				s.mu.Unlock()
				_ = text(c, wire.TextFrame{Type: "error", Code: "STDIN_WRITE_FAILED", Error: "gap"})
				continue
			}
			b = b[min(s.stdin-off, int64(len(b))):]
			s.stdin += int64(len(b))
			total := s.stdin
			s.mu.Unlock()
			_, _ = s.stdinW.Write(b)
			_ = text(c, wire.StreamFrame{Type: "stdin_ack", Stdin: total})
			continue
		}
		var f wire.StreamFrame
		var tf wire.TextFrame
		_, _ = json.Unmarshal(b, &f), json.Unmarshal(b, &tf)
		switch f.Type {
		case "ack":
			s.mu.Lock()
			for i, to := range []int64{f.Stdout, f.Stderr} {
				if n := min(to-s.base[i], int64(len(s.data[i]))); n > 0 {
					s.data[i] = bytes.Clone(s.data[i][n:])
					s.base[i] += n
				}
			}
			s.changed()
			s.mu.Unlock()
		case "stdin_close":
			s.mu.Lock()
			s.closed = true
			s.mu.Unlock()
			s.stdinW.Close()
		case "signal":
			s.signal(tf.Signal)
		case "exit_ack":
			s.mu.Lock()
			s.acked = true
			s.mu.Unlock()
			return
		case "ping":
			_ = text(c, wire.TextFrame{Type: "pong"})
		}
	}
}

// old is the connection of a normal session, for one client.
func (e *Execd) old(w http.ResponseWriter, r *http.Request) {
	s, c := e.upgrade(w, r)
	if c == nil {
		return
	}
	defer c.Close()
	s.start()
	go func() {
		for {
			mt, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			var tf wire.TextFrame
			switch {
			case mt == ws.BinaryMessage:
				_, _ = s.stdinW.Write(b[1:])
			case json.Unmarshal(b, &tf) != nil:
			case tf.Type == "stdin_close":
				s.stdinW.Close()
			case tf.Type == "signal":
				s.signal(tf.Signal)
			}
		}
	}()
	for ended := false; ; {
		s.mu.Lock()
		wait := s.wait
		data := s.data
		s.data = [2][]byte{}
		s.changed()
		s.mu.Unlock()
		for i, b := range data {
			if len(b) > 0 && c.WriteMessage(ws.BinaryMessage, append([]byte{byte(i + 1)}, b...)) != nil {
				return
			}
		}
		if ended {
			_ = text(c, map[string]any{"type": "exit", "exit_code": s.code})
			time.Sleep(100 * time.Millisecond)
			return
		}
		_ = wait
		select {
		case <-time.After(5 * time.Millisecond):
		case <-s.exited:
			ended = true
		}
	}
}
