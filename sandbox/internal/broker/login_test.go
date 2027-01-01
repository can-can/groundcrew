package broker

import (
	"context"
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
	auth := uploadsTo(fs, "/dev/shm/gc-grok.json")
	if len(auth) != 1 || auth[0].data != testGrokAuth || auth[0].mode != 0o600 {
		t.Fatalf("auth uploads %+v", auth)
	}
	if strings.Contains(envUpload(t, fs), "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatal("grok env file has the Claude token")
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
