package runclient

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

const (
	// ackBytes and ackEvery: the client confirms its output after one of them.
	ackBytes = 256 << 10
	ackEvery = time.Second
	// pingEvery and quietTime find a connection that broke with no message.
	pingEvery = 15 * time.Second
	quietTime = time.Minute
	// stdinKeep is how much input waits for its confirmation.
	stdinKeep  = 8 << 20
	stdinChunk = 32 << 10
	// signalWait is how long a run that got a signal waits for the broker.
	signalWait = 30 * time.Second
	// exitClose is how long the client waits for the broker to close the
	// connection after the exit.
	exitClose = 5 * time.Second
)

// errUnknownRun: the broker does not know the run, and no connection to it was
// good.
var errUnknownRun = errors.New("broker stream: the broker does not know the run")

// follow connects to the stream of a run, again and again until the program
// ends. started says that the program can run already.
func (c Client) follow(broker, id string, pos Position, started bool, in *input, stdout, stderr io.Writer, sigs <-chan os.Signal) (Result, error) {
	u, err := url.Parse(broker)
	if err != nil {
		return Result{}, err
	}
	u.Scheme = map[bool]string{true: "wss", false: "ws"}[u.Scheme == "https"]
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/runs/" + url.PathEscape(id) + "/stream"

	f := &follower{c: c, id: id, pos: pos, stdout: stdout, stderr: stderr, in: in, done: make(chan struct{}), signaled: make(chan struct{})}
	defer close(f.done)
	go f.signals(sigs)

	dialer := &net.Dialer{Timeout: DialTimeout}
	last := time.Now() // the end of the last good connection
	for {
		if f.left() {
			return Result{}, ErrLeft
		}
		u.RawQuery = url.Values{"stdout": {strconv.FormatInt(f.pos.Stdout, 10)}, "stderr": {strconv.FormatInt(f.pos.Stderr, 10)}}.Encode()
		d := ws.Dialer{Subprotocols: []string{wire.Subprotocol2, wire.Subprotocol}, NetDialContext: dialer.DialContext, HandshakeTimeout: HandshakeTimeout}
		conn, resp, err := d.Dial(u.String(), http.Header{"X-GC-Token": {c.Token}})
		if err == nil && conn.Subprotocol() != wire.Subprotocol2 {
			// The run of this broker or sandbox ends with its connection.
			defer conn.Close()
			return f.relay1(conn)
		}
		if err == nil {
			var res *Result
			res, err = f.relay2(conn)
			conn.Close()
			var final *finalError
			if errors.As(err, &final) {
				return Result{}, final.error
			}
			if res != nil {
				return *res, nil
			}
			if f.connected {
				started, last = true, time.Now()
				f.connected = false
			}
		} else if resp != nil {
			err = fmt.Errorf("%w (HTTP %d)", err, resp.StatusCode)
			switch resp.StatusCode {
			case http.StatusNotFound:
				if !started {
					return Result{}, errUnknownRun
				}
				return f.lost(errors.New("the broker does not know the run any more"))
			case http.StatusGone:
				return f.lost(errors.New("the broker ended the run while there was no connection"))
			case http.StatusUnauthorized, http.StatusForbidden:
				return Result{}, fmt.Errorf("broker stream: %w", err)
			}
		}
		pause, wait := time.After(BrokerRetryPause), ResumeWait
		select {
		case <-f.signaled:
			f.goAway() // the broker can be gone before it passed the signal
			wait = min(wait, signalWait)
		default:
		}
		if time.Since(last) >= wait {
			return f.lost(fmt.Errorf("no connection to the broker for %s: %w", wait, err))
		}
		select {
		case <-pause:
		case <-c.Leave:
		}
	}
}

func (f *follower) left() bool {
	select {
	case <-f.c.Leave:
		return true
	default:
		return false
	}
}

// finalError ends the run: a new connection does not help.
type finalError struct{ error }

// follower is one run in all its connections.
type follower struct {
	c              Client
	id             string
	away           sync.Once
	stdout, stderr io.Writer
	in             *input
	done           chan struct{}
	signaled       chan struct{} // closed at the first signal
	connected      bool          // the last connection was good
	limit          *Limit

	mu      sync.Mutex
	pos     Position
	sigName string // the last signal
	sigCode int
	conn    *ws.Conn
}

// signals sends each signal to the program. In a break, the last one waits for
// the next connection.
func (f *follower) signals(sigs <-chan os.Signal) {
	for {
		select {
		case <-f.done:
			return
		case s := <-sigs:
			f.mu.Lock()
			if f.sigCode == 0 {
				close(f.signaled)
			}
			f.sigName, f.sigCode = "SIGTERM", 143
			if s == syscall.SIGINT {
				f.sigName, f.sigCode = "SIGINT", 130
			}
			conn, name := f.conn, f.sigName
			f.mu.Unlock()
			if conn == nil {
				f.goAway()
				continue
			}
			_ = writeText(conn, wire.TextFrame{Type: "signal", Signal: name})
		}
	}
}

// goAway tells the caller that the signal did not reach the broker.
func (f *follower) goAway() {
	if f.c.Away != nil {
		f.away.Do(func() { f.c.Away(f.id) })
	}
}

func writeText(conn *ws.Conn, v any) error {
	b, _ := json.Marshal(v)
	return conn.WriteMessage(ws.TextMessage, b)
}

// use makes conn the connection for the signals, or none.
func (f *follower) use(conn *ws.Conn) (signal string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conn = conn
	return f.sigName
}

func (f *follower) signal() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sigCode
}

// lost is the result of a run whose exit code nobody knows.
func (f *follower) lost(err error) (Result, error) {
	if c := f.signal(); c != 0 {
		return Result{ExitCode: c, Limit: f.limit, Signaled: true}, nil
	}
	return Result{}, fmt.Errorf("connection closed without exit frame: %w", err)
}

// text handles a frame that is the same in the two versions. exit is not nil at
// the end of the program.
func (f *follower) text(tf wire.TextFrame) (exit *Result, err error) {
	switch tf.Type {
	case "exit":
		if tf.ExitCode == nil {
			return nil, &finalError{errors.New("exit frame without exit_code")}
		}
		return &Result{ExitCode: *tf.ExitCode, Limit: f.limit, Signaled: f.signal() != 0}, nil
	case "limit":
		// The run stopped at a usage limit. The exit frame comes after it. Data
		// is the end time and Error is the reason.
		f.limit = &Limit{Until: parseTime(tf.Data), Reason: tf.Error, Guess: tf.Guess}
	case "error":
		// A write to the input can fail after the program ended. The exit frame
		// (or the close) still decides the result.
		if !strings.HasPrefix(tf.Code, "STDIN_") {
			return nil, &finalError{fmt.Errorf("run error %s: %s", tf.Code, tf.Error)}
		}
	}
	return nil, nil
}

// relay2 follows the run on one connection. With no result and no finalError,
// the connection broke.
func (f *follower) relay2(conn *ws.Conn) (*Result, error) {
	read := func() (int, []byte, error) {
		_ = conn.SetReadDeadline(time.Now().Add(quietTime))
		return conn.ReadMessage()
	}
	mt, b, err := read()
	if err != nil {
		return nil, err
	}
	var hello wire.StreamFrame
	if mt != ws.TextMessage || json.Unmarshal(b, &hello) != nil || hello.Type != "connected" {
		return nil, errors.New("the first frame of the stream is not \"connected\"")
	}
	f.connected = true
	f.mu.Lock()
	if hello.Stdout > f.pos.Stdout || hello.Stderr > f.pos.Stderr {
		// Another client had this output. It cannot come again.
		f.pos.Stdout, f.pos.Stderr = max(hello.Stdout, f.pos.Stdout), max(hello.Stderr, f.pos.Stderr)
	}
	f.mu.Unlock()
	acked := Position{-1, -1} // the last ack of the connection before can be lost

	if name := f.use(conn); name != "" {
		_ = writeText(conn, wire.TextFrame{Type: "signal", Signal: name})
	}
	defer f.use(nil)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	defer func() {
		close(stop)
		conn.Close()
		f.in.wake()
		wg.Wait()
	}()
	wg.Go(func() {
		select {
		case <-f.c.Leave:
			conn.Close()
		case <-stop:
		}
	})
	wg.Go(func() { f.in.send(conn, hello.Stdin, hello.StdinClosed, stop) })

	var ackMu sync.Mutex
	ack := func() {
		ackMu.Lock()
		defer ackMu.Unlock()
		f.mu.Lock()
		pos := f.pos
		f.mu.Unlock()
		if f.c.Keep != nil {
			pos = f.c.Keep(pos)
		}
		if pos == acked {
			return
		}
		if writeText(conn, wire.StreamFrame{Type: "ack", Stdout: pos.Stdout, Stderr: pos.Stderr}) == nil {
			acked = pos
		}
	}
	wg.Go(func() {
		t := time.NewTicker(ackEvery)
		defer t.Stop()
		for ping := time.Now(); ; {
			ack() // also at the start: a program can wait for it
			select {
			case <-stop:
				return
			case <-t.C:
			}
			if time.Since(ping) >= pingEvery {
				ping = time.Now()
				_ = writeText(conn, wire.TextFrame{Type: "ping"})
			}
		}
	})

	for since := 0; ; {
		mt, b, err := read()
		if err != nil {
			return nil, err
		}
		if mt == ws.BinaryMessage {
			if len(b) < 2 {
				continue
			}
			w, n := f.stdout, &f.pos.Stdout
			if b[0] == wire.Stderr {
				w, n = f.stderr, &f.pos.Stderr
			}
			_, _ = w.Write(b[1:])
			f.mu.Lock()
			*n += int64(len(b) - 1)
			f.mu.Unlock()
			if since += len(b); since >= ackBytes {
				since = 0
				ack()
			}
			continue
		}
		var tf wire.TextFrame
		if json.Unmarshal(b, &tf) != nil {
			continue
		}
		if tf.Type == "stdin_ack" {
			var sf wire.StreamFrame
			_ = json.Unmarshal(b, &sf)
			f.in.confirm(sf.Stdin)
			continue
		}
		res, err := f.text(tf)
		if err != nil {
			return nil, err
		}
		if res != nil {
			ack()
			if writeText(conn, wire.TextFrame{Type: "exit_ack"}) == nil {
				_ = conn.SetReadDeadline(time.Now().Add(exitClose))
				for err == nil {
					_, _, err = conn.ReadMessage()
				}
			}
			return res, nil
		}
	}
}

// relay1 follows the run on its only connection (gc-run.v1).
func (f *follower) relay1(conn *ws.Conn) (Result, error) {
	if name := f.use(conn); name != "" {
		_ = writeText(conn, wire.TextFrame{Type: "signal", Signal: name})
	}
	go f.in.send1(conn)
	for {
		mt, b, err := conn.ReadMessage()
		if err != nil {
			return f.lost(err)
		}
		switch mt {
		case ws.BinaryMessage:
			if len(b) == 0 {
				continue
			}
			switch b[0] {
			case wire.Stdout:
				_, _ = f.stdout.Write(b[1:])
			case wire.Stderr:
				_, _ = f.stderr.Write(b[1:])
			}
		case ws.TextMessage:
			var tf wire.TextFrame
			if json.Unmarshal(b, &tf) != nil {
				continue
			}
			res, err := f.text(tf)
			var final *finalError
			if errors.As(err, &final) {
				return Result{}, final.error
			}
			if res != nil {
				return *res, nil
			}
		}
	}
}

// input keeps the input of the program until execd has it.
type input struct {
	mu     sync.Mutex
	cond   *sync.Cond
	data   []byte // the input from base on
	base   int64
	eof    bool // the input is complete
	closed bool // the run ended
}

func newInput(r io.Reader) *input {
	in := &input{}
	in.cond = sync.NewCond(&in.mu)
	go func() {
		buf := make([]byte, stdinChunk)
		for {
			n, err := r.Read(buf)
			in.mu.Lock()
			in.data = append(in.data, buf[:n]...)
			// Only the end of the input closes the input of the program.
			in.eof = err == io.EOF
			in.cond.Broadcast()
			for len(in.data) >= stdinKeep && !in.closed {
				in.cond.Wait()
			}
			closed := in.closed
			in.mu.Unlock()
			if err != nil || closed {
				return
			}
		}
	}()
	return in
}

func (in *input) wake() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.cond.Broadcast()
}

func (in *input) close() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.closed = true
	in.cond.Broadcast()
}

// confirm drops the input that execd has: all bytes before total.
func (in *input) confirm(total int64) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if n := min(total-in.base, int64(len(in.data))); n > 0 {
		in.data = append([]byte(nil), in.data[n:]...)
		in.base += n
		in.cond.Broadcast()
	}
}

// next waits for input after pos. It gives at most a chunk. end says that the
// input ends at pos. ok is false when the connection or the run ended.
func (in *input) next(pos int64, stop <-chan struct{}) (b []byte, end, ok bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	for {
		select {
		case <-stop:
			return nil, false, false
		default:
		}
		if in.closed {
			return nil, false, false
		}
		if rest := in.data[max(pos-in.base, 0):]; len(rest) > 0 {
			return append([]byte(nil), rest[:min(len(rest), stdinChunk)]...), false, true
		}
		if in.eof {
			return nil, true, true
		}
		in.cond.Wait()
	}
}

// send writes the input from pos to a v2 connection.
func (in *input) send(conn *ws.Conn, pos int64, closed bool, stop <-chan struct{}) {
	if closed {
		return
	}
	in.confirm(pos)
	in.mu.Lock()
	in.base = max(in.base, pos) // Resume: an older process sent the input before pos
	in.mu.Unlock()
	for {
		b, end, ok := in.next(pos, stop)
		switch {
		case !ok:
			return
		case end:
			_ = writeText(conn, wire.StreamFrame{Type: "stdin_close", Stdin: pos})
			return
		}
		frame := make([]byte, wire.StdinOffset, wire.StdinOffset+len(b))
		frame[0] = wire.Stdin
		binary.BigEndian.PutUint64(frame[1:], uint64(pos))
		if conn.WriteMessage(ws.BinaryMessage, append(frame, b...)) != nil {
			return
		}
		pos += int64(len(b))
	}
}

// send1 writes the input to a v1 connection.
func (in *input) send1(conn *ws.Conn) {
	for pos := int64(0); ; {
		b, end, ok := in.next(pos, nil)
		if !ok {
			return
		}
		if end {
			_ = writeText(conn, wire.TextFrame{Type: "stdin_close"})
			return
		}
		if conn.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdin}, b...)) != nil {
			return
		}
		pos += int64(len(b))
		in.confirm(pos)
	}
}
