package broker

import (
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// A sandbox with a different spec is made new at its next run. The sandboxes of Multica
// must continue through the update to a broker with adapters. A new host in the network
// policy of each sandbox also changes these values: then write the new ones here.
func TestTheSpecOfAMulticaSandboxStays(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	m.cfg.JobsURL = "http://192.168.215.1:18081"
	m.ExtraHosts = func() []string { return []string{"api.example.com"} }
	writeCodexSecret(t, m)
	want := map[string]string{"claude": "6583eb47d1600971", "codex": "64978eca152ca066"}
	for prog, spec := range want {
		r := req("/work/ws/a/b/workdir")
		r.Key = key.Key{Platform: key.PlatformMultica, Scope: "ws-1", Agent: prog, Kind: key.KindIssue, TaskID: "issue-1"}
		r.Program = prog
		_, err := m.StartRun(t.Context(), r)
		must(t, err)
		c := fs.creates[len(fs.creates)-1]
		if got := c.Metadata[MetaSpec]; got != spec {
			var hosts []string
			for _, e := range c.NetworkPolicy.Egress {
				hosts = append(hosts, e.Target)
			}
			t.Errorf("%s: spec %s, was %s; hosts %s", prog, got, spec, strings.Join(hosts, " "))
		}
	}

	// For a key with a tools volume (such as Multica after task 3.5, when the
	// sandbox image no longer carries the multica CLI), specID must differ from
	// the no-tools constant so existing sandboxes are replaced at their next run.
	m.cfg.ToolsVolume = func(k key.Key) string {
		if k.Platform == key.PlatformMultica {
			return "groundcrew-tools-multica"
		}
		return ""
	}
	for prog, oldSpec := range want {
		r := req("/work/ws/a/b/workdir")
		r.Key = key.Key{Platform: key.PlatformMultica, Scope: "ws-1", Agent: prog, Kind: key.KindIssue, TaskID: "issue-2"}
		r.Program = prog
		_, err := m.StartRun(t.Context(), r)
		must(t, err)
		if got := fs.creates[len(fs.creates)-1].Metadata[MetaSpec]; got == oldSpec {
			t.Errorf("%s: spec with tools volume stayed %s; old sandboxes would not be replaced", prog, got)
		}
	}
}
