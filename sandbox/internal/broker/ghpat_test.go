package broker

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeSharedGHPat writes the shared fallback token secrets/gh_pat.
func writeSharedGHPat(t *testing.T, m *Manager, v string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(m.cfg.SecretsDir, "gh_pat"), []byte(v+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runEnv(t *testing.T, m *Manager, fs *fakeSandboxes, agentName string) string {
	t.Helper()
	r := req("/work/ws/a/b/workdir")
	r.AgentName = agentName
	if _, err := m.StartRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return fs.uploads[len(fs.uploads)-1].data
}

func TestSharedGHPatIsFallback(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	writeSharedGHPat(t, m, "shared-tok")
	if env := runEnv(t, m, fs, "Other"); !strings.Contains(env, "GH_TOKEN='shared-tok'") {
		t.Fatalf("want shared GH_TOKEN:\n%s", env)
	}
}

func TestAgentGHPatWinsOverShared(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	writeSharedGHPat(t, m, "shared-tok")
	env := runEnv(t, m, fs, "My Agent")
	if !strings.Contains(env, "GH_TOKEN='gh-tok'") || strings.Contains(env, "shared-tok") {
		t.Fatalf("want agent GH_TOKEN only:\n%s", env)
	}
}

func TestSharedGHPatWithoutAgentName(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	writeSharedGHPat(t, m, "shared-tok")
	if env := runEnv(t, m, fs, ""); !strings.Contains(env, "GH_TOKEN='shared-tok'") {
		t.Fatalf("want shared GH_TOKEN:\n%s", env)
	}
}

func TestEmptyAgentGHPatFallsBackToShared(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	if err := os.WriteFile(filepath.Join(m.cfg.SecretsDir, "gh_pat_my-agent"), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSharedGHPat(t, m, "shared-tok")
	if env := runEnv(t, m, fs, "My Agent"); !strings.Contains(env, "GH_TOKEN='shared-tok'") {
		t.Fatalf("want shared GH_TOKEN:\n%s", env)
	}
}

func TestCheckSecretsIncludesSharedGHPat(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"broker_token", "claude_oauth_token", "gh_pat"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("value-"+f+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := CheckSecrets(dir, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "gh_pat: ok") || strings.Contains(out.String(), "value-") {
		t.Fatalf("bad output:\n%s", out.String())
	}
}

// A caller that sends no agent name (the groundcrew command) gets the token
// file of its agent ID.
func TestGHPatByAgentID(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	writeSharedGHPat(t, m, "shared-tok")
	if err := os.WriteFile(filepath.Join(m.cfg.SecretsDir, "gh_pat_ag1"), []byte("id-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if env := runEnv(t, m, fs, ""); !strings.Contains(env, "GH_TOKEN='id-tok'") {
		t.Fatalf("want the GH_TOKEN of the agent ID:\n%s", env)
	}
}

// With no relay URL, the sandbox gets no MULTICA_SERVER_URL.
func TestNoRelayURLNoServerURL(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	if env := runEnv(t, m, fs, ""); !strings.Contains(env, "MULTICA_SERVER_URL=") {
		t.Fatalf("with a relay URL, want MULTICA_SERVER_URL:\n%s", env)
	}
	m.cfg.Relay = NewPlatforms().Relay
	if env := runEnv(t, m, fs, ""); strings.Contains(env, "MULTICA_SERVER_URL") {
		t.Fatalf("with no relay URL, want no MULTICA_SERVER_URL:\n%s", env)
	}
}

// A new image content ID gives a new spec, so the old sandboxes are stale.
func TestImageRevChangesSpec(t *testing.T) {
	m, _ := newTestManager(t, &fakeSandboxes{})
	p := m.networkPolicy(req("/work/ws/a/b/workdir"))
	a := specID(m.imageSpec(), p, "")
	m.cfg.ImageRev = "abc123"
	b := specID(m.imageSpec(), p, "")
	m.cfg.ImageRev = "def456"
	if c := specID(m.imageSpec(), p, ""); a == b || b == c {
		t.Fatalf("specs %s %s %s must be different", a, b, c)
	}
}
