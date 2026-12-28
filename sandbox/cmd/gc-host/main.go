// gc-host is the host agent on a Mac with Tart, in the LAN-only build (see
// internal/hostcmd). The build with a mesh node is the module meshhost.
package main

import "github.com/can-can/groundcrew/sandbox/internal/hostcmd"

var version = "dev"

func main() { hostcmd.Main(version, nil) }
