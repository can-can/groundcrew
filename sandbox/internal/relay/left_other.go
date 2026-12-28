//go:build !linux

package relay

import "net"

// clientLeft is not known here: the relay runs only in Linux containers.
func clientLeft(net.Conn) bool { return false }
