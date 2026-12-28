package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

const testGrokAuth = `{"grok":"tok"}`

func newCLIReq(prog string) wire.RunRequest {
	r := req("/work/ws/a/b/workdir")
	delete(r.Env, "CLAUDE_CONFIG_DIR")
	r.Program = prog
	return r
}

func TestLoginMissing(t *testing.T) {
	for _, tc := range []struct{ prog, secret string }{
		{wire.ProgramGrok, "grok_auth.json"},
		{wire.ProgramAgy, "agy_auth.json"},
	} {
		for _, content := range []string{"", " \n"} {
			fs := &fakeSandboxes{}
			m, _ := newTestManager(t, fs)
			if content != "" {
				if err := os.WriteFile(filepath.Join(m.cfg.SecretsDir, tc.secret), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := m.StartRun(context.Background(), newCLIReq(tc.prog))
			var noSignIn *NoSignInError
			if !errors.As(err, &noSignIn) || noSignIn.Program != tc.prog {
				t.Fatalf("%s %q: err=%v", tc.prog, content, err)
			}
			if len(fs.creates) != 0 {
				t.Fatalf("%s: sandbox created without a login", tc.prog)
			}
		}
	}
}

func TestLoginUploaded(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	os.WriteFile(filepath.Join(m.cfg.SecretsDir, "grok_auth.json"), []byte(testGrokAuth), 0o600)
	// A grok run needs no Claude token.
	os.Remove(filepath.Join(m.cfg.SecretsDir, "claude_oauth_token"))
	run, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramGrok))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	auth := uploadsTo(fs, "/home/sandbox/.grok/auth.json")
	if len(auth) != 1 || auth[0].data != testGrokAuth || auth[0].mode != 0o600 {
		t.Fatalf("auth uploads %+v", auth)
	}
	sum := sha256.Sum256([]byte(testGrokAuth))
	mk := uploadsTo(fs, "/home/sandbox/.grok/.gc-auth.sha256")
	if len(mk) != 1 || mk[0].data != hex.EncodeToString(sum[:])+"\n" {
		t.Fatalf("marker uploads %+v", mk)
	}
	if strings.Contains(envUpload(t, fs), "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatal("grok env file has the Claude token")
	}
}

func TestLoginKeptWhenMarkerMatches(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	os.WriteFile(filepath.Join(m.cfg.SecretsDir, "grok_auth.json"), []byte(testGrokAuth), 0o600)
	sum := sha256.Sum256([]byte(testGrokAuth))
	dir := filepath.Join(home, testKey.ID(), ".grok")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// grok refreshed the token in the sandbox: auth.json differs, marker is the secret's.
	os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"refreshed":true}`), 0o600)
	os.WriteFile(filepath.Join(dir, ".gc-auth.sha256"), []byte(hex.EncodeToString(sum[:])+"\n"), 0o600)
	run, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramGrok))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	if n := len(uploadsTo(fs, "/home/sandbox/.grok/auth.json")); n != 0 {
		t.Fatalf("auth uploaded %d times, want 0", n)
	}
}

func TestLoginAgyUploadedWhenHomeIsSymlink(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	os.WriteFile(filepath.Join(m.cfg.SecretsDir, "agy_auth.json"), []byte(testGrokAuth), 0o600)
	sum := sha256.Sum256([]byte(testGrokAuth))
	// A good marker, but reached through a symlinked .gemini dir.
	real := filepath.Join(t.TempDir(), "gemini")
	os.MkdirAll(filepath.Join(real, "antigravity-cli"), 0o700)
	os.WriteFile(filepath.Join(real, "antigravity-cli", "antigravity-oauth-token"), []byte(testGrokAuth), 0o600)
	os.WriteFile(filepath.Join(real, "antigravity-cli", ".gc-auth.sha256"), []byte(hex.EncodeToString(sum[:])+"\n"), 0o600)
	os.MkdirAll(filepath.Join(home, testKey.ID()), 0o700)
	if err := os.Symlink(real, filepath.Join(home, testKey.ID(), ".gemini")); err != nil {
		t.Fatal(err)
	}
	run, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramAgy))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	if n := len(uploadsTo(fs, "/home/sandbox/.gemini/antigravity-cli/antigravity-oauth-token")); n != 1 {
		t.Fatalf("auth uploaded %d times, want 1", n)
	}
	if n := len(uploadsTo(fs, "/home/sandbox/.gemini/antigravity-cli/.gc-auth.sha256")); n != 1 {
		t.Fatalf("marker uploaded %d times, want 1", n)
	}
}

func TestLoginSpecs(t *testing.T) {
	for prog, want := range map[string]loginSpec{
		wire.ProgramCodex: {wire.ProgramCodex, "codex_auth.json", ".codex/auth.json", "Codex"},
		wire.ProgramGrok:  {wire.ProgramGrok, "grok_auth.json", ".grok/auth.json", "Antigravity and Grok"},
		wire.ProgramAgy:   {wire.ProgramAgy, "agy_auth.json", ".gemini/antigravity-cli/antigravity-oauth-token", "Antigravity and Grok"},
	} {
		got, ok := loginFor(prog)
		if !ok || got != want {
			t.Errorf("loginFor(%q) = %+v, %v", prog, got, ok)
		}
	}
	if _, ok := loginFor(wire.ProgramClaude); ok {
		t.Error("claude has a login spec")
	}
}

func TestProgramCommandNew(t *testing.T) {
	f := "/home/sandbox/.gc/r.env"
	if c := programCommand(f, "/work/ws/a", []string{"-p", "x"}, wire.ProgramAgy, ""); !strings.HasSuffix(c, "&& exec agy '-p' 'x'") {
		t.Fatalf("agy command %q", c)
	}
	if c := programCommand(f, "/work/ws/a", nil, wire.ProgramGrok, ""); !strings.HasSuffix(c, "&& exec grok") {
		t.Fatalf("grok command %q", c)
	}
}

func TestNetworkPolicyNew(t *testing.T) {
	for prog, want := range map[string][]string{
		wire.ProgramGrok: {"api.x.ai", "cli-chat-proxy.grok.com"},
		wire.ProgramAgy:  {"cloudcode-pa.googleapis.com", "daily-cloudcode-pa.googleapis.com", "oauth2.googleapis.com", "www.googleapis.com", "generativelanguage.googleapis.com"},
	} {
		hosts := map[string]bool{}
		for _, r := range NetworkPolicyFor("http://10.0.0.1:8080", prog).Egress {
			hosts[r.Target] = true
		}
		for _, h := range want {
			if !hosts[h] {
				t.Errorf("%s: egress has no %s", prog, h)
			}
		}
		if hosts["api.anthropic.com"] {
			t.Errorf("%s sandbox may reach api.anthropic.com", prog)
		}
	}
}

// The grok and codex sandboxes must not reach the hosts that refresh the
// login. The agy list stays as it is (agy refreshes in the sandbox).
func TestRefreshHostsBlocked(t *testing.T) {
	list := func(prog string) []string {
		var out []string
		for _, r := range NetworkPolicyFor("http://10.0.0.1:8080", prog).Egress {
			out = append(out, r.Target)
		}
		return out
	}
	for _, h := range list(wire.ProgramGrok) {
		if h == "auth.x.ai" || h == "accounts.x.ai" {
			t.Errorf("grok egress has %s", h)
		}
	}
	has := func(prog, host string) bool {
		for _, h := range list(prog) {
			if h == host {
				return true
			}
		}
		return false
	}
	if has(wire.ProgramCodex, "auth.openai.com") {
		t.Error("codex egress has auth.openai.com")
	}
	for _, h := range []string{"api.openai.com", "chatgpt.com"} {
		if !has(wire.ProgramCodex, h) {
			t.Errorf("codex egress lost %s", h)
		}
	}
	if !has(wire.ProgramAgy, "oauth2.googleapis.com") {
		t.Error("agy egress lost oauth2.googleapis.com")
	}
}

const agySettingsPath = "/home/sandbox/.gemini/antigravity-cli/settings.json"

func TestAgySettingsWrittenWhenMissing(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	os.WriteFile(filepath.Join(m.cfg.SecretsDir, "agy_auth.json"), []byte(testGrokAuth), 0o600)
	run, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramAgy))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	got := uploadsTo(fs, agySettingsPath)
	if len(got) != 1 || got[0].data != "{\"telemetryEnabled\": false}\n" || got[0].mode != 0o600 {
		t.Fatalf("settings uploads %+v", got)
	}
}

func TestAgySettingsNotOverwritten(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	os.WriteFile(filepath.Join(m.cfg.SecretsDir, "agy_auth.json"), []byte(testGrokAuth), 0o600)
	dir := filepath.Join(home, testKey.ID(), ".gemini", "antigravity-cli")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"user":1}`), 0o600)
	run, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramAgy))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	if n := len(uploadsTo(fs, agySettingsPath)); n != 0 {
		t.Fatalf("settings uploaded %d times, want 0", n)
	}
}

func TestAgySettingsOnlyForAgy(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	os.WriteFile(filepath.Join(m.cfg.SecretsDir, "grok_auth.json"), []byte(testGrokAuth), 0o600)
	run, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramGrok))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, u := range fs.uploads {
		if strings.HasSuffix(u.path, "settings.json") {
			t.Fatalf("settings upload for grok: %s", u.path)
		}
	}
}
