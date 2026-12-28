package relay

import (
	"bufio"
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

func listen(t *testing.T, addr string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// echo answers one line of each connection and counts the connections that had
// a line.
func echo(ln net.Listener) *atomic.Int32 {
	n := new(atomic.Int32)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				if line != "" {
					n.Add(1)
				}
				_, _ = io.WriteString(c, "echo:"+line)
			}()
		}
	}()
	return n
}

func serve(t *testing.T, r Relay) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ln := listen(t, "127.0.0.1:0")
	go func() { _ = r.Serve(ctx, ln) }()
	return ln.Addr().String()
}

func ping(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_, _ = io.WriteString(c, "ping\n")
	return c
}

func answer(t *testing.T, c net.Conn) string {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	b, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRelay(t *testing.T) {
	target := listen(t, "127.0.0.1:0")
	echo(target)
	addr := serve(t, Relay{Target: target.Addr().String()})
	for range 2 {
		if got := answer(t, ping(t, addr)); got != "echo:ping\n" {
			t.Fatalf("%q", got)
		}
	}
}

// A request that comes while the broker has no container waits for the new one.
func TestRelayWaitsForTheTarget(t *testing.T) {
	t.Parallel()
	free := listen(t, "127.0.0.1:0")
	target := free.Addr().String()
	free.Close()
	addr := serve(t, Relay{Target: target})
	stays, leaves := ping(t, addr), ping(t, addr)
	time.Sleep(700 * time.Millisecond)
	leaves.Close()
	time.Sleep(2 * retryEvery)
	n := echo(listen(t, target))
	if got := answer(t, stays); got != "echo:ping\n" {
		t.Fatalf("%q", got)
	}
	time.Sleep(2 * retryEvery)
	if n.Load() != 1 {
		t.Fatalf("%d requests: the client that left sends its request again", n.Load())
	}
}

func TestRelayStopsToWait(t *testing.T) {
	t.Parallel()
	free := listen(t, "127.0.0.1:0")
	free.Close()
	addr := serve(t, Relay{Target: free.Addr().String(), Wait: 500 * time.Millisecond})
	start := time.Now()
	c := ping(t, addr)
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	b, _ := io.ReadAll(c) // the end can be a reset: the request was not read
	if d := time.Since(start); len(b) != 0 || d < 400*time.Millisecond || d > 5*time.Second {
		t.Fatalf("%q after %v", b, d)
	}
}
