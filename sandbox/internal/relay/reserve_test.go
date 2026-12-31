package relay

import (
	"net"
	"os"
	"strconv"
	"syscall"
	"testing"
)

// reserved is a port of this computer that nobody else can get. It refuses each
// connection until open.
type reserved struct {
	Addr string
	file *os.File
}

// reserve binds a free port and does not listen on it. A port that a test closes and
// opens again later can go to a different program in the time between.
func reserve(t *testing.T) *reserved {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	r := &reserved{file: os.NewFile(uintptr(fd), "reserved")}
	t.Cleanup(func() { r.file.Close() })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	r.Addr = net.JoinHostPort("127.0.0.1", strconv.Itoa(sa.(*syscall.SockaddrInet4).Port))
	return r
}

// open starts to listen on the port.
func (r *reserved) open(t *testing.T) net.Listener {
	t.Helper()
	if err := syscall.Listen(int(r.file.Fd()), 16); err != nil {
		t.Fatal(err)
	}
	ln, err := net.FileListener(r.file)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}
