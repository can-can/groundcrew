package testaddr

import (
	"errors"
	"net"
	"net/http"
	"syscall"
	"testing"
)

func refused(t *testing.T, when, addr string) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err == nil {
		c.Close()
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("%s: %v, want a refused connection", when, err)
	}
}

func TestTheAddressRefusesUntilAServerListens(t *testing.T) {
	addr := New(t)
	refused(t, "at the start", addr)
	for range 2 { // a program can also start again
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		if second, err := net.Listen("tcp", addr); err == nil {
			second.Close()
			t.Fatal("two listeners have the address")
		}
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		ln.Close()
		refused(t, "after the listener", addr)
	}
}

func TestAServerThatClosedIsReplacedByNobody(t *testing.T) {
	s := Server(t, http.NotFoundHandler())
	s.Start()
	resp, err := http.Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	s.Close()
	refused(t, "after Close", s.Listener.Addr().String())
}

// A listener with no port gets any free port. So many of them get each free port some
// times: also one of 200 ports that are only closed.
func TestNobodyGetsTheAddress(t *testing.T) {
	mine := map[string]bool{}
	for range 200 {
		mine[New(t)] = true
	}
	if len(mine) != 200 {
		t.Fatalf("%d different addresses, want 200", len(mine))
	}
	for range 100_000 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close()
		if mine[addr] {
			t.Fatalf("a different listener got %s", addr)
		}
	}
}
