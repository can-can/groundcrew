package main

import (
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func echoServer(t *testing.T, prefix string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.WriteString(c, prefix); _, _ = io.Copy(c, c) }()
		}
	}()
	return ln.Addr().String()
}

var (
	usedAddrMu sync.Mutex
	usedAddr   = map[string]bool{}
)

func freeAddr(t *testing.T) string {
	t.Helper()
	usedAddrMu.Lock()
	defer usedAddrMu.Unlock()
	var hold []net.Listener
	defer func() {
		for _, ln := range hold {
			_ = ln.Close()
		}
	}()
	for range 64 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		hold = append(hold, ln)
		addr := ln.Addr().String()
		if !usedAddr[addr] {
			usedAddr[addr] = true
			return addr
		}
	}
	t.Fatal("no unused loopback port")
	return ""
}

func ask(t *testing.T, addr string) string {
	t.Helper()
	var c net.Conn
	var err error
	for range 100 {
		if c, err = net.Dial("tcp", addr); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = io.WriteString(c, "hi")
	_ = c.(*net.TCPConn).CloseWrite()
	b, _ := io.ReadAll(c)
	return string(b)
}

// One relay process does the two routes of the sandboxes.
func TestRelayTwoRoutes(t *testing.T) {
	a, b := echoServer(t, "A:"), echoServer(t, "B:")
	la, lb := freeAddr(t), freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, []string{"--route", la + "=" + a, "--route", lb + "=" + b}) }()
	if got := ask(t, la); got != "A:hi" {
		t.Fatalf("route 1: %q", got)
	}
	if got := ask(t, lb); got != "B:hi" {
		t.Fatalf("route 2: %q", got)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relay did not stop")
	}
}

func TestBadRoutes(t *testing.T) {
	a := echoServer(t, "A:")
	la := freeAddr(t)
	ln, err := net.Listen("tcp", la)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for _, bad := range [][]string{nil, {"x"}, {"--route", "x"}, {"--route", "=b:1"}, {"--route", ":1="}, {"--route", la + "=" + a}} {
		err := run(context.Background(), bad)
		if err == nil {
			t.Errorf("%v: no error", bad)
		} else if len(bad) == 2 && bad[1] == "x" && !strings.Contains(err.Error(), "listen=target") {
			t.Errorf("%v: %v", bad, err)
		}
	}
}
