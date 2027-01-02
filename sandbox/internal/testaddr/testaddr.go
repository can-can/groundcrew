// Package testaddr gives a test an address of this computer that no other program can get
// while the test runs.
package testaddr

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"syscall"
	"testing"
)

// New gives an address that refuses each connection until the test, or the program that
// it tests, listens there. After that listener closes, the address refuses again.
//
// A port that a test opens and closes is free, and a server that starts later can get it.
// So New keeps a socket on the port that never listens. The system gives the port to
// nobody who asks for a free one, but a listener that names the port can have it: Go sets
// SO_REUSEADDR for each listener, and this socket has it too.
func New(t testing.TB) string {
	t.Helper()
	syscall.ForkLock.RLock() // no program that starts now gets the socket
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(sa.(*syscall.SockaddrInet4).Port))
}

// Server is httptest.NewUnstartedServer at an address of New: after its Close, no other
// server answers there.
func Server(t testing.TB, h http.Handler) *httptest.Server {
	t.Helper()
	ln, err := net.Listen("tcp", New(t))
	if err != nil {
		t.Fatal(err)
	}
	return &httptest.Server{Listener: ln, Config: &http.Server{Handler: h}}
}
