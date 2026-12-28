package ws

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// serve starts a server whose handler gets each accepted connection.
func serve(t *testing.T, up Upgrader, h func(c *Conn)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Token") != "t" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		c, err := up.Upgrade(w, r)
		if err != nil {
			return
		}
		defer c.Close()
		h(c)
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func dial(t *testing.T, d Dialer, url string) *Conn {
	t.Helper()
	c, _, err := d.Dial(url, http.Header{"X-Token": {"t"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// A message of 4 MiB passes both ways (the library default limit is 32 KiB),
// with its type, and the subprotocol is agreed.
func TestLargeMessagesAndSubprotocol(t *testing.T) {
	url := serve(t, Upgrader{Subprotocols: []string{"p1"}}, func(c *Conn) {
		for {
			mt, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			if c.WriteMessage(mt, b) != nil {
				return
			}
		}
	})
	c := dial(t, Dialer{Subprotocols: []string{"p1"}}, url)
	if c.Subprotocol() != "p1" {
		t.Fatalf("subprotocol %q", c.Subprotocol())
	}
	big := bytes.Repeat([]byte{0x01, 0xfe}, 2<<20)
	for _, mt := range []int{BinaryMessage, TextMessage} {
		msg := big
		if mt == TextMessage {
			msg = bytes.Repeat([]byte("a"), 4<<20)
		}
		if err := c.WriteMessage(mt, msg); err != nil {
			t.Fatal(err)
		}
		got, b, err := c.ReadMessage()
		if err != nil || got != mt || !bytes.Equal(b, msg) {
			t.Fatalf("type %d: got type %d, %d bytes, %v", mt, got, len(b), err)
		}
	}
}

// Many goroutines write at the same time; each message arrives whole.
func TestConcurrentWrites(t *testing.T) {
	const writers, each = 16, 50
	var got atomic.Int64
	done := make(chan struct{})
	url := serve(t, Upgrader{}, func(c *Conn) {
		defer close(done)
		for got.Load() < writers*each {
			_, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			if len(b) != 1000 || bytes.Count(b, b[:1]) != 1000 {
				t.Errorf("a mixed message: %q...", b[:20])
				return
			}
			got.Add(1)
		}
	})
	c := dial(t, Dialer{}, url)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg := bytes.Repeat([]byte{byte('a' + i)}, 1000)
			for range each {
				if err := c.WriteMessage(BinaryMessage, msg); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the server got %d of %d messages", got.Load(), writers*each)
	}
}

// CloseNormal ends the read of the peer, and Close after it is safe. A
// Close with no handshake also ends the read of the peer.
func TestClose(t *testing.T) {
	for _, normal := range []bool{true, false} {
		ended := make(chan error, 1)
		url := serve(t, Upgrader{}, func(c *Conn) {
			_, _, err := c.ReadMessage()
			ended <- err
		})
		c := dial(t, Dialer{}, url)
		start := time.Now()
		if normal {
			if err := c.CloseNormal(); err != nil {
				t.Fatalf("CloseNormal: %v", err)
			}
		}
		_ = c.Close()
		_ = c.Close()
		select {
		case err := <-ended:
			if err == nil {
				t.Fatal("the read of the peer must end with an error")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the peer did not see the close")
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("the close took %v", d)
		}
		if _, _, err := c.ReadMessage(); err == nil {
			t.Fatal("a read after the close must fail")
		}
		if err := c.WriteMessage(TextMessage, []byte("x")); err == nil {
			t.Fatal("a write after the close must fail")
		}
	}
}

// A read ends at the read time limit, when the peer sends nothing.
func TestReadDeadline(t *testing.T) {
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	url := serve(t, Upgrader{}, func(*Conn) { <-hold })
	c := dial(t, Dialer{}, url)
	_ = c.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	start := time.Now()
	if _, _, err := c.ReadMessage(); err == nil {
		t.Fatal("want an error at the time limit")
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > 3*time.Second {
		t.Fatalf("the read ended after %v", d)
	}
}

// The dialer uses the given dial function, gives the response of a refused
// handshake, and obeys the handshake time limit.
func TestDialer(t *testing.T) {
	url := serve(t, Upgrader{}, func(c *Conn) { _, _, _ = c.ReadMessage() })
	var used atomic.Bool
	d := Dialer{NetDialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		used.Store(true)
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	dial(t, d, url)
	if !used.Load() {
		t.Fatal("the dial function was not used")
	}
	_, resp, err := d.Dial(url, nil) // no token
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("refused handshake: %v, %v", resp, err)
	}

	// A server that accepts the TCP connection and never answers.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	slow := Dialer{HandshakeTimeout: 200 * time.Millisecond}
	start := time.Now()
	if _, _, err := slow.Dial("ws://"+ln.Addr().String(), nil); err == nil {
		t.Fatal("want a handshake timeout")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the handshake timeout took %v", d)
	}
}
