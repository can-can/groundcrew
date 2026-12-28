// gc-host with a built-in Tailscale node: the host agent of a Mac with Tart
// (see internal/hostcmd). With a "mesh" block in the configuration it reaches
// the broker through the mesh, so macOS does not ask for the Local Network
// permission. With no block it uses the LAN, as the LAN-only build.
//
// This is its own Go module: the Tailscale library needs a newer Go than the
// other programs, and they must not get its dependencies.
package main

import "github.com/can-can/groundcrew/sandbox/internal/hostcmd"

var version = "dev"

func main() { hostcmd.Main(version, startMesh) }
