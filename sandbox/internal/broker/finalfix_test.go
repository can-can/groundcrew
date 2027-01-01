package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/envpolicy"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// I4: the broker drops the denylist from the request env even if a shim
// sends it, and the telemetry-off values always win.
func TestEnvFileDropsDenylistAndForcesTelemetryOff(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	r := req("/work/ws/a/b/workdir")
	for k, v := range map[string]string{
		"PATH": "/evil", "HOME": "/evil", "LD_PRELOAD": "/evil.so", "BASH_ENV": "/evil", "ENV": "/evil",
		"EXECD_ACCESS_TOKEN": "evil", "BROKER_URL": "evil", "GC_TOKEN_FILE": "evil", "MULTICA_CLAUDE_PATH": "evil",
		"MULTICA_WORKSPACES_ROOT": "evil", "MULTICA_DAEMON_PORT": "evil", "GH_TOKEN": "evil",
		"DISABLE_TELEMETRY": "0", "DO_NOT_TRACK": "0", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "0",
		"MY_API_BASE": "https://x",
	} {
		r.Env[k] = v
	}
	if _, err := m.StartRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	data := envUpload(t, fs)
	if strings.Contains(data, "evil") || strings.Contains(data, "PATH=") || strings.Contains(data, "HOME=") || strings.Contains(data, "LD_PRELOAD=") {
		t.Fatalf("denied key in env file:\n%s", data)
	}
	if !strings.Contains(data, "\nMY_API_BASE='https://x'\n") {
		t.Fatalf("custom env missing:\n%s", data)
	}
	for k, v := range envpolicy.TelemetryOff {
		if !strings.Contains("\n"+data, "\n"+k+"='"+v+"'\n") {
			t.Errorf("env file lacks %s=%s", k, v)
		}
	}
}

// I5: `go mod download` leaves 0555 dirs; the home must still go away.
func TestRemoveHomeReadOnlyTree(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores dir permissions; run as uid 1000 (see final-fix-report)")
	}
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	id := "0123456789abcdef"
	h := filepath.Join(home, id)
	ro := filepath.Join(h, "go", "pkg", "mod", "x@v1")
	if err := os.MkdirAll(filepath.Join(ro, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ro, "sub", "f.go"), []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	// A symlink to a dir outside must not be followed (its target keeps its mode).
	outside := t.TempDir()
	if err := os.Chmod(outside, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(outside, 0o755)
	if err := os.Symlink(outside, filepath.Join(ro, "link")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(ro, "sub"), ro, filepath.Dir(ro)} {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.removeHome(id); err != nil {
		t.Fatalf("removeHome: %v", err)
	}
	if _, err := os.Lstat(h); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("home still there: %v", err)
	}
	if st, err := os.Stat(outside); err != nil || st.Mode().Perm() != 0o555 {
		t.Fatalf("symlink target changed: %v %v", st, err)
	}
}

// I6: a process that ignores SIGTERM gets SIGKILL before the relay closes execd.
func TestRelayShimDisconnectSendsSIGKILLAfterWait(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 16)}
	fr, c := relaySetupWith(t, func(ec *ws.Conn) {
		for {
			mt, b, err := ec.ReadMessage()
			if err != nil {
				return
			}
			if mt == ws.TextMessage {
				seen.add("text:" + string(b))
				if strings.Contains(string(b), "SIGKILL") {
					_ = ec.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":137}`))
					return
				}
			}
		}
	}, seen, func(s *Server) { s.KillWait = 100 * time.Millisecond })
	_, _, _ = c.ReadMessage()
	c.Close()
	waitFrame(t, seen, `text:{"type":"signal","signal":"SIGTERM"}`)
	waitFrame(t, seen, `text:{"type":"signal","signal":"SIGKILL"}`)
	select {
	case <-fr.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("EndRun not called")
	}
}

// M1: a replay frame (output between StartPipe and attach) reaches the shim as stdout.
func TestRelayForwardsReplayAsStdout(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 16)}
	_, c := relaySetup(t, func(ec *ws.Conn) {
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{0x03, 0, 0, 0, 0, 0, 0, 0, 5}, "early"...))
		_ = ec.WriteMessage(ws.BinaryMessage, []byte{0x03, 0, 0, 0}) // short: dropped
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{0x01}, "late"...))
		_ = ec.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":0}`))
		time.Sleep(100 * time.Millisecond)
	}, seen)
	var bins []string
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			break
		}
		if mt == ws.BinaryMessage {
			bins = append(bins, string(b))
		}
	}
	if strings.Join(bins, "|") != "\x01early|\x01late" {
		t.Fatalf("shim got %q", bins)
	}
}

func relaySetupWith(t *testing.T, script func(c *ws.Conn), seen *execdSeen, opt func(*Server)) (*fakeRuns, *ws.Conn) {
	t.Helper()
	ex := fakeExecd(t, seen, script)
	ep := Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772", Header: http.Header{"X-Execd-Access-Token": {"etok"}}}
	fr := &fakeRuns{run: Run{ID: "r1", SandboxID: "sb-1", Command: "exec claude", Endpoint: ep}, ended: make(chan string, 1)}
	s := NewServer(fr, testToken)
	opt(s)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	d := ws.Dialer{Subprotocols: []string{"gc-run.v1"}}
	c, resp, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/runs/r1/stream", http.Header{"X-GC-Token": {testToken}})
	if err != nil {
		t.Fatalf("dial: %v %v", err, resp)
	}
	t.Cleanup(func() { c.Close() })
	return fr, c
}

// L3: a relay URL the network policy cannot use stops the broker at startup.
func TestValidateRelayURL(t *testing.T) {
	for _, ok := range []string{"http://192.168.215.1:18080", "https://relay.example:443", "http://relay"} {
		if err := ValidateRelayURL(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "192.168.215.1:18080", "ftp://x:1", "http://", "http://:80", "http://h:0", "http://h:99999", "http://h:x", "http://h:80/path", "://bad", "http://u:p@h:1"} {
		if err := ValidateRelayURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// L4: OpenSandbox error bodies can echo the create request (metadata with
// gc.execd_token). Logs and shim errors must not carry the token.
func TestAPIErrorRedactsTokens(t *testing.T) {
	tok := "0123456789abcdef0123456789abcdef"
	body := `{"code":"BAD","message":"invalid metadata {\"gc.execd_token\": \"` + tok + `\", \"gc.key\": \"0123456789abcdef\"}","env":{"EXECD_ACCESS_TOKEN":"sha256:` + strings.Repeat("ab", 32) + `"},"api_key":"k-123","id":"6b1a3c2e-1111-2222-3333-444455556666"} ` + strings.Repeat("x", 2000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "key")
	_, err := c.Create(context.Background(), exampleSpec())
	if err == nil {
		t.Fatal("want error")
	}
	msg := err.Error()
	for _, leak := range []string{tok, strings.Repeat("ab", 32), "k-123"} {
		if strings.Contains(msg, leak) {
			t.Errorf("error leaks %q: %s", leak, msg)
		}
	}
	if !strings.Contains(msg, "0123456789abcdef") || !strings.Contains(msg, "6b1a3c2e-1111-2222-3333-444455556666") {
		t.Errorf("redaction removed IDs: %s", msg)
	}
	if len(msg) > 700 {
		t.Errorf("body not truncated: %d bytes", len(msg))
	}
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != 400 {
		t.Fatalf("status lost: %v", err)
	}
}

func TestExecdErrorBodyRedacted(t *testing.T) {
	tok := "fedcba9876543210fedcba9876543210"
	if got := safetext.Body([]byte(`token=` + tok + ` X-EXECD-ACCESS-TOKEN: ` + tok)); strings.Contains(got, tok) {
		t.Fatalf("leak: %s", got)
	}
}

// L5: a home whose sandboxes are gone (GC deleted them, then home removal
// failed and the broker restarted) is removed by GC after Rebuild. A home of
// a key that has a sandbox of ANY instance stays.
func TestRebuildRestoresPendingHomes(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	orphan := "1111111111111111"
	smokeKey := key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "smoke"}
	mainKey := testKey
	for _, id := range []string{orphan, smokeKey.ID(), mainKey.ID(), "not-a-key"} {
		if err := os.MkdirAll(filepath.Join(home, id, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Only the orphan has the marker that GC writes before it deletes a home.
	if err := os.WriteFile(filepath.Join(home, orphan, homePendingMarker), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	meta := func(k key.Key, inst string) map[string]string {
		kj, _ := json.Marshal(k)
		mj, _ := json.Marshal([]Mount{{"ws/a/b", "/work/ws/a/b"}})
		x := map[string]string{MetaKey: k.ID(), MetaInstance: inst}
		PutMeta(x, MetaKeyJSON, kj)
		PutMeta(x, MetaMounts, mj)
		return x
	}
	fs.list = []SandboxInfo{
		{ID: "smoke-1", State: "Running", Metadata: meta(smokeKey, "smoke")},
		{ID: "main-1", State: "Running", Metadata: meta(mainKey, "main")},
	}
	if err := m.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	useWorkRoot(t, m, "ws/a/b")
	g := newGC(m, &fakeStatus{status: "in_progress"})
	if err := g.Tick(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(home, orphan)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan home kept: %v", err)
	}
	for _, id := range []string{smokeKey.ID(), mainKey.ID(), "not-a-key"} {
		if _, err := os.Lstat(filepath.Join(home, id)); err != nil {
			t.Fatalf("home %s removed: %v", id, err)
		}
	}
	if len(fs.deletes) != 0 {
		t.Fatalf("deletes %v", fs.deletes)
	}
}

// M4: check-secrets opens each needed secret file and prints no value.
func TestCheckSecrets(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"broker_token", "claude_oauth_token", "gh_pat_b", "gh_pat_a", "adapter_long-enough-for-an-adapter_token"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("value-"+f+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	if err := CheckSecrets(dir, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), "value-") || !strings.Contains(out.String(), "gh_pat_a: ok") || !strings.Contains(out.String(), "claude_oauth_token: ok") {
		t.Fatalf("output %q", out.String())
	}
	short := filepath.Join(dir, "adapter_acme_token")
	must(t, os.WriteFile(short, []byte("value-short\n"), 0o600))
	out.Reset()
	if err := CheckSecrets(dir, &out); err == nil || !strings.Contains(out.String(), "adapter_acme_token: FAIL shorter than 32 characters") || strings.Contains(out.String(), "value-") {
		t.Fatalf("short token accepted: %v %q", err, out.String())
	}
	must(t, os.Remove(short))
	if err := os.WriteFile(filepath.Join(dir, "gh_pat_b"), []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := CheckSecrets(dir, &out); err == nil || !strings.Contains(out.String(), "gh_pat_b: FAIL") {
		t.Fatalf("empty file accepted: %v %q", err, out.String())
	}
	// No file is necessary: a new installation has none.
	_ = os.Remove(filepath.Join(dir, "claude_oauth_token"))
	_ = os.Remove(filepath.Join(dir, "gh_pat_b"))
	out.Reset()
	if err := CheckSecrets(dir, &out); err != nil || strings.Contains(out.String(), "FAIL") {
		t.Fatalf("optional files not there: %v %q", err, out.String())
	}
	_ = os.Remove(filepath.Join(dir, "broker_token"))
	out.Reset()
	if err := CheckSecrets(dir, &out); err != nil || strings.Contains(out.String(), "broker_token") {
		t.Fatalf("no broker_token: %v %q", err, out.String())
	}
}
