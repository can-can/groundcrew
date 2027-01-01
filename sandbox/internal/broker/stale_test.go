package broker

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

const staleDir = "/work/ws/a/b/workdir"

// restart gives the sandboxes that old made to a new manager, as a broker
// restart does. A non-empty image is the new configured image.
func restart(t *testing.T, fs *fakeSandboxes, image, state string, edit func(map[string]string)) *Manager {
	t.Helper()
	m, _ := newTestManager(t, fs)
	if image != "" {
		m.cfg.Image = image
	}
	meta := fs.creates[0].Metadata
	if edit != nil {
		edit(meta)
	}
	fs.list = []SandboxInfo{{ID: "sb-1", State: state, Metadata: meta}}
	if err := m.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	return m
}

func firstRun(t *testing.T, fs *fakeSandboxes) {
	t.Helper()
	m, _ := newTestManager(t, fs)
	r, err := m.StartRun(context.Background(), req(staleDir))
	if err != nil {
		t.Fatal(err)
	}
	m.EndRun(r.ID)
}

// A sandbox from before an image change was resumed and had no audio-mcp.
func TestStaleSandboxIsReplaced(t *testing.T) {
	for name, c := range map[string]struct {
		image, state string
		edit         func(map[string]string)
	}{
		"new image, paused":  {"img:2", "Paused", nil},
		"new image, running": {"img:2", "Running", nil},
		"no spec in the metadata": {"", "Paused", func(m map[string]string) {
			delete(m, MetaSpec)
		}},
		"other network policy": {"", "Paused", func(m map[string]string) {
			m[MetaSpec] = "0123456789abcdef"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			fs := &fakeSandboxes{}
			firstRun(t, fs)
			m := restart(t, fs, c.image, c.state, c.edit)
			r, err := m.StartRun(context.Background(), req(staleDir))
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"create sb-1", "delete sb-1", "create sb-2"}; !reflect.DeepEqual(fs.order, want) {
				t.Fatalf("order = %v, want %v", fs.order, want)
			}
			if r.SandboxID != "sb-2" || len(fs.resumes) != 0 {
				t.Fatalf("run in %s, resumes %v", r.SandboxID, fs.resumes)
			}
			if a, b := volumeMounts(fs.creates[0]), volumeMounts(fs.creates[1]); !reflect.DeepEqual(a, b) {
				t.Fatalf("mounts changed: %v, want %v", b, a)
			}
			if got := fs.creates[1].Image; got != m.cfg.Image {
				t.Fatalf("image = %s, want %s", got, m.cfg.Image)
			}
		})
	}
}

// The folders of earlier runs of the key stay when a run needs fewer folders.
func TestStaleSandboxKeepsAllMounts(t *testing.T) {
	fs := &fakeSandboxes{}
	m0, _ := newTestManager(t, fs)
	r, err := m0.StartRun(context.Background(), req(staleDir, "/work/ws/a/c/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	m0.EndRun(r.ID)
	m := restart(t, fs, "img:2", "Paused", nil)
	if _, err := m.StartRun(context.Background(), req(staleDir)); err != nil {
		t.Fatal(err)
	}
	a, b := volumeMounts(fs.creates[0]), volumeMounts(fs.creates[1])
	slices.Sort(a)
	slices.Sort(b)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("mounts = %v, want %v", b, a)
	}
}

func TestCurrentSandboxIsResumedAfterRestart(t *testing.T) {
	fs := &fakeSandboxes{}
	firstRun(t, fs)
	m := restart(t, fs, "", "Paused", nil)
	if _, err := m.StartRun(context.Background(), req(staleDir)); err != nil {
		t.Fatal(err)
	}
	if len(fs.creates) != 1 || len(fs.deletes) != 0 || !reflect.DeepEqual(fs.resumes, []string{"sb-1"}) {
		t.Fatalf("creates %d deletes %v resumes %v", len(fs.creates), fs.deletes, fs.resumes)
	}
}

// A run in a stale sandbox is never stopped: the new run joins it, as before.
func TestStaleSandboxWithActiveRunIsKept(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	first, err := m.StartRun(context.Background(), req(staleDir))
	if err != nil {
		t.Fatal(err)
	}
	m.cfg.Image = "img:2"
	r, err := m.StartRun(context.Background(), req(staleDir))
	if err != nil {
		t.Fatal(err)
	}
	if r.SandboxID != "sb-1" || len(fs.deletes) != 0 {
		t.Fatalf("run in %s, deletes %v", r.SandboxID, fs.deletes)
	}
	// After the last run, the next one gets a sandbox with the new image.
	m.EndRun(first.ID)
	m.EndRun(r.ID)
	if r, err = m.StartRun(context.Background(), req(staleDir)); err != nil {
		t.Fatal(err)
	}
	if r.SandboxID != "sb-2" || fs.creates[1].Image != "img:2" {
		t.Fatalf("the next run in %s with the image %s", r.SandboxID, fs.creates[len(fs.creates)-1].Image)
	}
}

func TestStaleSandboxDeleteErrorStopsTheRun(t *testing.T) {
	fs := &fakeSandboxes{}
	firstRun(t, fs)
	m := restart(t, fs, "img:2", "Paused", nil)
	fs.deleteErr = errors.New("boom")
	if _, err := m.StartRun(context.Background(), req(staleDir)); err == nil {
		t.Fatal("no error")
	}
	if len(fs.creates) != 1 {
		t.Fatalf("creates = %d: two sandboxes would share one home", len(fs.creates))
	}
}

func TestSandboxesReachNpm(t *testing.T) {
	for _, prog := range []string{wire.ProgramClaude, wire.ProgramCodex, wire.ProgramGrok, wire.ProgramAgy} {
		b, _ := json.Marshal(NetworkPolicyFor("http://192.168.215.1:18080", prog))
		p := NetworkPolicyFor("http://192.168.215.1:18080", prog)
		if p.DefaultAction != "deny" || !slices.ContainsFunc(p.Egress, func(r NetworkRule) bool {
			return r.Action == "allow" && r.Target == "registry.npmjs.org"
		}) {
			t.Errorf("%s: %s", prog, b)
		}
	}
}
