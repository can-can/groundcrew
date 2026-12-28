package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"

	"github.com/can-can/groundcrew/sandbox/internal/hostcmd"
)

// startMesh starts the mesh node of this program. The node has no key file:
// at its first start it logs a sign-in link, and the owner approves the node
// in a browser. Its identity is then in m.StateDir. The caller closes the
// node with the second result, after the agent has ended.
func startMesh(ctx context.Context, m hostcmd.Mesh, logf func(string, ...any)) (func(context.Context, string) (net.Conn, error), func(), error) {
	if err := os.MkdirAll(m.StateDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("mesh state folder: %w", err)
	}
	// The debug log of the node is not written: it is long. The lines of
	// stateLine say what the owner must know.
	quiet := func(string, ...any) {}
	srv := &tsnet.Server{Hostname: m.Hostname, Dir: m.StateDir, AdvertiseTags: m.Tags, Logf: quiet, UserLogf: quiet}
	if err := srv.Start(); err != nil {
		return nil, nil, fmt.Errorf("mesh node: %w", err)
	}
	lc, err := srv.LocalClient()
	if err != nil {
		srv.Close()
		return nil, nil, fmt.Errorf("mesh node: %w", err)
	}
	go func() {
		last, asked := "", false
		for ctx.Err() == nil {
			st, err := lc.StatusWithoutPeers(ctx)
			if err == nil {
				var ask bool
				if ask, asked = askForLink(st.BackendState, st.AuthURL, asked); ask && lc.StartLoginInteractive(ctx) != nil {
					asked = false
				}
				if line := stateLine(m.Hostname, st); line != last {
					logf("%s", line)
					last = line
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		}
	}()
	dial := func(ctx context.Context, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		st, err := lc.Status(ctx)
		if err != nil {
			return nil, fmt.Errorf("mesh node: %w", err)
		}
		if st.BackendState != "Running" {
			return nil, fmt.Errorf("the mesh node %s is not in the mesh (state %s)", m.Hostname, st.BackendState)
		}
		// Without this check, a name that is not in the mesh goes to the DNS
		// of the Mac and to the LAN.
		if !meshPeer(st, host) {
			return nil, fmt.Errorf("%s is not a node of the mesh that %s can see (is the stack node signed in, with this name? is there an access rule?)", host, m.Hostname)
		}
		return srv.Dial(ctx, "tcp", addr)
	}
	return dial, func() { srv.Close() }, nil
}

// askForLink says if the node must ask the mesh for a sign-in link now, and
// gives the new value of asked. A node that left the sign-in state forgets
// the call, so a later need gets a new link.
func askForLink(state, authURL string, asked bool) (ask, askedNext bool) {
	if state != "NeedsLogin" {
		return false, false
	}
	if authURL == "" && !asked {
		return true, true
	}
	return false, asked
}

// meshPeer reports if host is the name of a node in the mesh: the first
// label of its mesh DNS name, or the full name.
func meshPeer(st *ipnstate.Status, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	is := func(p *ipnstate.PeerStatus) bool {
		if p == nil || p.DNSName == "" {
			return false
		}
		full := strings.ToLower(strings.TrimSuffix(p.DNSName, "."))
		label, _, _ := strings.Cut(full, ".")
		return host == full || host == label
	}
	if is(st.Self) {
		return true
	}
	for _, p := range st.Peer {
		if is(p) {
			return true
		}
	}
	return false
}

// stateLine is the log line for a state of the mesh node. A new line is
// written only when it changes. While the node is not in the mesh, the line
// has the problems that the node reports (for example a tag that the access
// rules do not permit).
func stateLine(name string, st *ipnstate.Status) string {
	cause := ""
	if len(st.Health) > 0 {
		cause = ". The node reports: " + strings.Join(st.Health, "; ")
	}
	switch st.BackendState {
	case "Running":
		ip := ""
		if len(st.TailscaleIPs) > 0 {
			ip = " (" + st.TailscaleIPs[0].String() + ")"
		}
		return "mesh: the node " + name + " is in the mesh" + ip
	case "NeedsLogin":
		if st.AuthURL == "" {
			return "mesh: the node " + name + " is not signed in; the sign-in link comes" + cause
		}
		return "mesh: sign in the node " + name + " (open this link in a browser): " + st.AuthURL + cause
	case "NeedsMachineAuth":
		return "mesh: the node " + name + " waits for your approval in the Tailscale admin console (Machines)" + cause
	default:
		return "mesh: the node " + name + " starts (" + st.BackendState + ")" + cause
	}
}
