package main

import (
	"net/netip"
	"strings"
	"testing"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
)

func TestStateLine(t *testing.T) {
	for _, c := range []struct {
		st   ipnstate.Status
		want string
	}{
		{ipnstate.Status{BackendState: "NeedsLogin"}, "not signed in"},
		{ipnstate.Status{BackendState: "NeedsLogin", AuthURL: "https://login.example/a/1"}, "open this link in a browser): https://login.example/a/1"},
		{ipnstate.Status{BackendState: "NeedsMachineAuth"}, "waits for your approval"},
		{ipnstate.Status{BackendState: "Running", TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.7")}}, "is in the mesh (100.64.0.7)"},
		{ipnstate.Status{BackendState: "Starting"}, "starts (Starting)"},
	} {
		if got := stateLine("gc-mini", &c.st); !strings.Contains(got, c.want) || !strings.Contains(got, "gc-mini") {
			t.Errorf("%s: %q", c.st.BackendState, got)
		}
	}
}

// The cause of a failed sign-in (for example a tag that is not permitted) is
// in the health lines of the node: the log must show it.
func TestStateLineShowsTheCause(t *testing.T) {
	st := ipnstate.Status{BackendState: "NeedsLogin", Health: []string{"requested tags [tag:gc-host] are invalid or not permitted"}}
	if got := stateLine("gc-mini", &st); !strings.Contains(got, "not permitted") {
		t.Errorf("%q", got)
	}
	st = ipnstate.Status{BackendState: "Running", Health: []string{"some warning"}}
	if got := stateLine("gc-mini", &st); strings.Contains(got, "some warning") {
		t.Errorf("a node that runs must not log health lines: %q", got)
	}
}

// The node asks for a sign-in link one time for each need: a second need in
// the same process (an expired node, a removed node) must get a link too.
func TestAskForTheLink(t *testing.T) {
	ask, asked := askForLink("NeedsLogin", "", false)
	if !ask || !asked {
		t.Fatalf("first need: %v %v", ask, asked)
	}
	if ask, asked = askForLink("NeedsLogin", "", asked); ask || !asked {
		t.Fatalf("no second call while the link comes: %v %v", ask, asked)
	}
	if ask, asked = askForLink("NeedsLogin", "https://x/a/1", asked); ask {
		t.Fatal("a link is there: no call")
	}
	if _, asked = askForLink("Running", "", asked); asked {
		t.Fatal("a node that runs must forget the call")
	}
	if ask, _ = askForLink("NeedsLogin", "", asked); !ask {
		t.Fatal("second need: no call")
	}
}

// A name that is not a node of the mesh must not go to the DNS of the Mac
// and the LAN.
func TestMeshPeer(t *testing.T) {
	st := ipnstate.Status{Self: &ipnstate.PeerStatus{DNSName: "gc-mini.tail1.ts.net."},
		Peer: map[key.NodePublic]*ipnstate.PeerStatus{key.NewNode().Public(): {DNSName: "multica-stack.tail1.ts.net.", HostName: "other"}}}
	for host, want := range map[string]bool{"multica-stack": true, "multica-stack.tail1.ts.net": true, "Multica-Stack": true,
		"host-a.local": false, "multica-stack-1": false, "172.16.0.1": false, "other": false} {
		if got := meshPeer(&st, host); got != want {
			t.Errorf("%s: %v", host, got)
		}
	}
}
