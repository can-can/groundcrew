// Package ws is the WebSocket connection of the broker and the shims. It is
// the only place that names the WebSocket library (github.com/coder/websocket),
// so a change of library is a change of this file. The interface is small on
// purpose: read a message, write a message, close, accept, dial.
package ws

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Message types (the RFC 6455 opcodes).
const (
	TextMessage   = int(websocket.MessageText)
	BinaryMessage = int(websocket.MessageBinary)
)

// writeTimeout is the limit for one WriteMessage. A peer that does not read
// must not block a relay for ever.
const writeTimeout = 30 * time.Second

// Conn is one WebSocket connection. All methods are safe for concurrent use.
type Conn struct {
	c *websocket.Conn

	mu       sync.Mutex
	deadline time.Time // for ReadMessage; zero: no limit
}

func wrap(c *websocket.Conn) *Conn {
	// The frames carry program output of any size; the size limit of the
	// library (32 KiB) is for public servers. A server can set its own limit
	// (Upgrader.ReadLimit).
	c.SetReadLimit(-1)
	return &Conn{c: c}
}

// ReadMessage reads the next text or binary message. Only one goroutine may
// read at a time. An error means that the connection is done.
func (c *Conn) ReadMessage() (int, []byte, error) {
	c.mu.Lock()
	d := c.deadline
	c.mu.Unlock()
	ctx := context.Background()
	if !d.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, d)
		defer cancel()
	}
	mt, b, err := c.c.Read(ctx)
	return int(mt), b, err
}

// SetReadDeadline sets the time limit of the next ReadMessage calls. A read
// that reaches the limit closes the connection. The zero time means no limit.
func (c *Conn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return nil
}

// WriteMessage writes one message of type mt (TextMessage or BinaryMessage).
func (c *Conn) WriteMessage(mt int, b []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	return c.c.Write(ctx, websocket.MessageType(mt), b)
}

// CloseNormal does the close handshake with the status "normal closure". It
// waits a short time for the answer of the peer, then closes the connection.
func (c *Conn) CloseNormal() error { return c.c.Close(websocket.StatusNormalClosure, "") }

// Close closes the connection at once, with no close handshake. It is safe
// to call after CloseNormal and more than one time.
func (c *Conn) Close() error { return c.c.CloseNow() }

// Subprotocol is the subprotocol that the two sides agreed on, or "".
func (c *Conn) Subprotocol() string { return c.c.Subprotocol() }

// Upgrader accepts connections on an HTTP server. The callers check a token
// before Upgrade, and no browser uses these endpoints, so there is no origin check.
type Upgrader struct {
	Subprotocols []string
	// ReadLimit is the largest message that a connection accepts, in bytes (0: no
	// limit). A larger one closes the connection.
	ReadLimit int64
}

// Upgrade turns the request into a WebSocket connection. On an error it has
// written the HTTP answer.
func (u *Upgrader) Upgrade(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: u.Subprotocols, InsecureSkipVerify: true})
	if err != nil {
		return nil, err
	}
	conn := wrap(c)
	if u.ReadLimit > 0 {
		c.SetReadLimit(u.ReadLimit)
	}
	return conn, nil
}

// Dialer opens connections to a server. It never uses a proxy.
type Dialer struct {
	Subprotocols     []string
	NetDialContext   func(ctx context.Context, network, addr string) (net.Conn, error) // nil: the default dialer
	HandshakeTimeout time.Duration                                                     // 0: only the context limits the handshake
}

// DialContext opens a connection to url (ws://, wss://, http:// or https://)
// with the headers h. ctx limits the handshake only. On a refused handshake,
// the response is returned with the error when there is one.
func (d *Dialer) DialContext(ctx context.Context, url string, h http.Header) (*Conn, *http.Response, error) {
	if d.HandshakeTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d.HandshakeTimeout)
		defer cancel()
	}
	tr := &http.Transport{DialContext: d.NetDialContext}
	c, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: tr}, HTTPHeader: h, Subprotocols: d.Subprotocols})
	if err != nil {
		tr.CloseIdleConnections()
		return nil, resp, err
	}
	return wrap(c), resp, nil
}

// Dial is DialContext with no context.
func (d *Dialer) Dial(url string, h http.Header) (*Conn, *http.Response, error) {
	return d.DialContext(context.Background(), url, h)
}
