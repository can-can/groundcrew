package relay

import (
	"net"
	"syscall"
)

// tcpEstablished is the state of a connection that the two sides have open.
const tcpEstablished = 1

// clientLeft reports if the other side of c closed the connection. It does not
// read from c: a request can wait there. A client that closed only its
// direction looks the same; HTTP clients do not do this.
func clientLeft(c net.Conn) bool {
	tc, ok := c.(*net.TCPConn)
	if !ok {
		return false
	}
	raw, err := tc.SyscallConn()
	if err != nil {
		return true
	}
	left := false
	err = raw.Control(func(fd uintptr) {
		// The first byte of tcp_info is the state. The computers that run
		// Groundcrew have the low byte first.
		v, err := syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, syscall.TCP_INFO)
		left = err == nil && v&0xff != tcpEstablished
	})
	return err != nil || left
}
