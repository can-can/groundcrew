package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

const testCodexAuth = `{"OPENAI_API_KEY":"sk-test"}`

func codexReq(paths ...string) wire.RunRequest {
	r := req(paths...)
	delete(r.Env, "CLAUDE_CONFIG_DIR")
	r.Env["CODEX_HOME"] = "/work/ws/a/b/codex-home"
	r.Argv = []string{"app-server", "--listen", "stdio://"}
	r.Program = wire.ProgramCodex
	return r
}

func writeCodexSecret(t *testing.T, m *Manager) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(m.cfg.SecretsDir, codexAuthSecret), []byte(testCodexAuth), 0o600); err != nil {
		t.Fatal(err)
	}
}

func uploadsTo(fs *fakeSandboxes, path string) []upload {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	var out []upload
	for _, u := range fs.uploads {
		if u.path == path {
			out = append(out, u)
		}
	}
	return out
}

func envUpload(t *testing.T, fs *fakeSandboxes) string {
	t.Helper()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, u := range fs.uploads {
		if strings.HasSuffix(u.path, ".env") {
			return u.data
		}
	}
	t.Fatal("no env file upload")
	return ""
}

func TestStartRunRefusesUnknownProgram(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	r := req("/work/ws/a/b/workdir")
	r.Program = "sh"
	_, err := m.StartRun(context.Background(), r)
	var bre *BadRequestError
	if !errors.As(err, &bre) {
		t.Fatalf("err=%v, want BadRequestError", err)
	}
	if len(fs.creates) != 0 {
		t.Fatal("sandbox created")
	}
}

func TestCodexRunNeedsLoginSecret(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	_, err := m.StartRun(context.Background(), codexReq("/work/ws/a/b/workdir", "/work/ws/a/b/codex-home"))
	var noSignIn *NoSignInError
	if !errors.As(err, &noSignIn) || noSignIn.Program != wire.ProgramCodex {
		t.Fatalf("err=%v", err)
	}
	if len(fs.creates) != 0 {
		t.Fatal("sandbox created without a codex login")
	}
}

func TestCodexRun(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	writeCodexSecret(t, m)
	// A codex run needs no Claude token.
	os.Remove(filepath.Join(m.cfg.SecretsDir, "claude_oauth_token"))
	run, err := m.StartRun(context.Background(), codexReq("/work/ws/a/b/workdir", "/work/ws/a/b/codex-home"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(run.Command, "&& exec codex 'app-server' '--listen' 'stdio://'") {
		t.Fatalf("command %q", run.Command)
	}
	if !strings.Contains(run.Command, codexAuthLink) {
		t.Fatalf("command has no auth link: %q", run.Command)
	}
	env := envUpload(t, fs)
	if strings.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN") {
		t.Fatal("codex env file has the Claude token")
	}
	if !strings.Contains(env, "CODEX_HOME='/work/ws/a/b/codex-home'") || !strings.Contains(env, "GH_TOKEN='gh-tok'") {
		t.Fatalf("env file:\n%s", env)
	}
	auth := uploadsTo(fs, codexAuthPath)
	if len(auth) != 1 || auth[0].data != testCodexAuth || auth[0].mode != 0o600 {
		t.Fatalf("auth uploads %+v", auth)
	}
	sum := sha256.Sum256([]byte(testCodexAuth))
	mk := uploadsTo(fs, codexMarkerPath)
	if len(mk) != 1 || mk[0].data != hex.EncodeToString(sum[:])+"\n" {
		t.Fatalf("marker uploads %+v", mk)
	}
	hosts := map[string]bool{}
	for _, r := range fs.creates[0].NetworkPolicy.Egress {
		hosts[r.Target] = true
	}
	for _, h := range []string{"api.openai.com", "chatgpt.com", "github.com"} {
		if !hosts[h] {
			t.Errorf("egress has no %s", h)
		}
	}
	if hosts["api.anthropic.com"] {
		t.Error("codex sandbox may reach api.anthropic.com")
	}
	if hosts["auth.openai.com"] {
		t.Error("codex sandbox may reach auth.openai.com")
	}
	m.EndRun(run.ID)
}

// Codex must not refresh in the sandbox: its refresh URL goes to a closed
// local port. A value from the request cannot change it.
func TestCodexRefreshURLOff(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	writeCodexSecret(t, m)
	os.Remove(filepath.Join(m.cfg.SecretsDir, "claude_oauth_token"))
	r := codexReq("/work/ws/a/b/workdir", "/work/ws/a/b/codex-home")
	r.Env["CODEX_REFRESH_TOKEN_URL_OVERRIDE"] = "https://example.invalid/"
	run, err := m.StartRun(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	env := envUpload(t, fs)
	if !strings.Contains(env, "CODEX_REFRESH_TOKEN_URL_OVERRIDE='http://127.0.0.1:9/'\n") || strings.Contains(env, "example.invalid") {
		t.Fatalf("env file:\n%s", env)
	}
	// Other programs do not get it.
	other, err := m.envFileFor(context.Background(), wire.RunRequest{}, wire.ProgramGrok)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(other), "CODEX_REFRESH_TOKEN_URL_OVERRIDE") {
		t.Fatal("grok env file has the Codex refresh URL")
	}
}

// writeHomeAuth writes what the sandbox would have after an upload.
func writeHomeAuth(t *testing.T, home, auth, marker string) string {
	t.Helper()
	dir := filepath.Join(home, testKey.ID(), ".codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "auth.json"), []byte(auth), 0o600)
	os.WriteFile(filepath.Join(dir, ".gc-auth.sha256"), []byte(marker+"\n"), 0o600)
	return dir
}

func TestCodexAuthKeptWhenSecretSame(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	writeCodexSecret(t, m)
	sum := sha256.Sum256([]byte(testCodexAuth))
	// Codex refreshed the token in the sandbox: auth.json differs, marker is the secret's.
	writeHomeAuth(t, home, `{"refreshed":true}`, hex.EncodeToString(sum[:]))
	run, err := m.StartRun(context.Background(), codexReq("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	if n := len(uploadsTo(fs, codexAuthPath)); n != 0 {
		t.Fatalf("auth uploaded %d times, want 0", n)
	}
}

func TestCodexAuthUploadedWhenSecretChanged(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	writeCodexSecret(t, m)
	writeHomeAuth(t, home, `{"old":true}`, "0000")
	run, err := m.StartRun(context.Background(), codexReq("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	if n := len(uploadsTo(fs, codexAuthPath)); n != 1 {
		t.Fatalf("auth uploaded %d times, want 1", n)
	}
}

func TestCodexAuthUploadedWhenMarkerIsSymlink(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	writeCodexSecret(t, m)
	sum := sha256.Sum256([]byte(testCodexAuth))
	dir := writeHomeAuth(t, home, testCodexAuth, "x")
	good := filepath.Join(t.TempDir(), "marker")
	os.WriteFile(good, []byte(hex.EncodeToString(sum[:])+"\n"), 0o600)
	os.Remove(filepath.Join(dir, ".gc-auth.sha256"))
	if err := os.Symlink(good, filepath.Join(dir, ".gc-auth.sha256")); err != nil {
		t.Fatal(err)
	}
	run, err := m.StartRun(context.Background(), codexReq("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	if n := len(uploadsTo(fs, codexAuthPath)); n != 1 {
		t.Fatalf("auth uploaded %d times, want 1", n)
	}
}

func TestClaudeRunUnchanged(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	run, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	if !strings.HasSuffix(run.Command, "&& exec claude '-p' 'hi'") || strings.Contains(run.Command, "codex") {
		t.Fatalf("command %q", run.Command)
	}
	if len(uploadsTo(fs, codexAuthPath)) != 0 {
		t.Fatal("claude run uploaded a codex login")
	}
	if !strings.Contains(envUpload(t, fs), "CLAUDE_CODE_OAUTH_TOKEN='cc-tok'") {
		t.Fatal("claude env file has no Claude token")
	}
}

// TestCodexCommandShell runs the codex command in a real shell: the task
// auth.json becomes a link to the key home login, then codex runs in cwd.
func TestCodexCommandShell(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	codexHome := filepath.Join(dir, "codex-home")
	cwd := filepath.Join(dir, "work dir")
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{filepath.Join(home, ".codex"), codexHome, cwd, bin} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(testCodexAuth), 0o600)
	// The daemon may leave a real file there; the link replaces it.
	os.WriteFile(filepath.Join(codexHome, "auth.json"), []byte("stale"), 0o600)
	os.WriteFile(filepath.Join(bin, "codex"), []byte("#!/bin/sh\necho \"pwd=$(pwd) args=$*\"\n"), 0o755)
	envFile := filepath.Join(dir, "run.env")
	os.WriteFile(envFile, []byte("HOME='"+home+"'\nCODEX_HOME='"+codexHome+"'\nPATH='"+bin+":/usr/bin:/bin'\n"), 0o600)
	cmd := exec.Command(sh, "-c", programCommand(envFile, cwd, []string{"app-server"}, wire.ProgramCodex, ""))
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "pwd="+cwd+" args=app-server" {
		t.Fatalf("output %q", got)
	}
	target, err := os.Readlink(filepath.Join(codexHome, "auth.json"))
	if err != nil || target != filepath.Join(home, ".codex", "auth.json") {
		t.Fatalf("auth.json link %q err=%v", target, err)
	}
	if _, err := os.Stat(envFile); !os.IsNotExist(err) {
		t.Fatal("env file not removed")
	}
}
