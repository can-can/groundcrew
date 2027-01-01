package broker

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// moveKeys does the move of the master key, up to the deletion of the files.
func (f *lockFix) moveKeys(newHex string) FinalizeResult {
	f.t.Helper()
	f.local("POST", "/api/unlock/rotate/begin", `{"key":"`+newHex+`","source":"mac_keychain"}`, 200)
	f.local("POST", "/api/unlock/rotate/commit", `{"source":"mac_keychain"}`, 200)
	var fin FinalizeResult
	must(f.t, json.Unmarshal([]byte(f.local("POST", "/api/unlock/finalize", `{}`, 200)), &fin))
	return fin
}

// The tokens and keys of an older version stay on the disk until the move is done. Then
// nothing with a secret is left in secrets/.
func TestMoveTakesAllFiles(t *testing.T) {
	f, newHex := upgradeFix(t)
	cert, certKey, err := newHostsCert()
	must(t, err)
	inner := []string{"adapter_multica_token", "broker_token", "connector.env", "connector_admin_token", "connector_runtime_token", "opensandbox.env"}
	for _, n := range inner {
		must(t, os.WriteFile(filepath.Join(f.secretsDir, n), []byte("fake"), 0o600))
	}
	must(t, os.WriteFile(filepath.Join(f.secretsDir, "hosts_cert.pem"), cert, 0o600))
	must(t, os.WriteFile(filepath.Join(f.secretsDir, "hosts_key.pem"), certKey, 0o600))
	must(t, os.WriteFile(filepath.Join(f.secretsDir, "hosts_tokens"), []byte("mac1 0123\n"), 0o600)) // only SHA-256 values

	if f.lock.Moved() {
		t.Fatal("moved before the move")
	}
	if k, seal, err := f.lock.AdapterKey("multica"); err != nil || len(k) != 64 || seal {
		t.Fatalf("the key of an adapter before the move: %q %t %v", k, seal, err)
	}
	if k, err := f.lock.ControlKey(); err != nil || k != "" {
		t.Fatalf("the control key before the move: %q %v", k, err)
	}

	before, err := tlsLeaf(loadHostsCert(filepath.Join(f.secretsDir, "hosts_cert.pem"), filepath.Join(f.secretsDir, "hosts_key.pem"), "", f.secrets))
	must(t, err)
	fin := f.moveKeys(newHex)
	want := append(slices.Clone(inner), "hosts_cert.pem", "hosts_key.pem")
	slices.Sort(want)
	if !slices.Equal(fin.HandFiles, want) {
		t.Fatalf("files %v, want %v", fin.HandFiles, want)
	}
	if f.lock.Moved() {
		t.Fatal("moved, but the old keys are on the disk still")
	}
	for _, n := range append(fin.HandFiles, "store_key", "connector_encryption_key") {
		must(t, os.Remove(filepath.Join(f.secretsDir, n)))
	}
	if !f.lock.Moved() {
		t.Fatal("not moved")
	}
	// The machines that joined know the certificate of the files.
	after, err := tlsLeaf(loadHostsCert(filepath.Join(f.secretsDir, "hosts_cert.pem"), filepath.Join(f.secretsDir, "hosts_key.pem"), "", f.secrets))
	must(t, err)
	if !bytes.Equal(before, after) {
		t.Fatal("the machines get a different certificate")
	}
	k1, seal, err := f.lock.AdapterKey("multica")
	if err != nil || !seal {
		t.Fatalf("the key of an adapter after the move: %t %v", seal, err)
	}
	k2, _, err := f.lock.AdapterKey("github-issues")
	must(t, err)
	control, err := f.lock.ControlKey()
	must(t, err)
	if k1 == k2 || control == "" || control == k1 {
		t.Fatal("two parts have the same key")
	}

	// A restart of the computer: no key until the store is open, and the same ones then.
	f.powerLoss()
	if _, _, err := f.lock.AdapterKey("multica"); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("the key of an adapter while locked: %v", err)
	}
	if _, err := f.lock.ControlKey(); !errors.Is(err, ErrStoreLocked) || f.lock.Moved() {
		t.Fatalf("the control key while locked: %v", err)
	}
	f.local("POST", "/api/unlock", `{"key":"`+newHex+`","source":"mac_keychain"}`, 200)
	if k, _, err := f.lock.AdapterKey("multica"); err != nil || k != k1 {
		t.Fatalf("the key of an adapter changed: %v", err)
	}
	if k, err := f.lock.ControlKey(); err != nil || k != control {
		t.Fatalf("the control key changed: %v", err)
	}
}

// Files that are not a certificate stay: nothing is lost.
func TestMoveKeepsABadCertificate(t *testing.T) {
	f, newHex := upgradeFix(t)
	must(t, os.WriteFile(filepath.Join(f.secretsDir, "hosts_cert.pem"), []byte("x"), 0o600))
	must(t, os.WriteFile(filepath.Join(f.secretsDir, "hosts_key.pem"), []byte("y"), 0o600))
	if fin := f.moveKeys(newHex); len(fin.HandFiles) != 0 {
		t.Fatalf("files %v", fin.HandFiles)
	}
}

// The label of a sandbox, which Docker keeps on the disk, has no token.
func TestControlTokenIsNotInTheLabel(t *testing.T) {
	var body struct {
		Metadata map[string]string `json:"metadata"`
		Env      map[string]string `json:"env"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST":
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			_, _ = w.Write([]byte(`{"id":"sb-1"}`))
		case strings.HasSuffix(r.URL.Path, "/endpoints/44772"):
			_, _ = w.Write([]byte(`{"endpoint":"127.0.0.1:9/x"}`))
		default:
			m, _ := json.Marshal(body.Metadata)
			_, _ = w.Write([]byte(`{"items":[{"id":"sb-1","status":{"state":"Running"},"metadata":` + string(m) + `}],"pagination":{"totalItems":1}}`))
		}
	}))
	t.Cleanup(srv.Close)
	key, locked := strings.Repeat("ab", 32), false
	control := func() (string, error) {
		if locked {
			return "", ErrStoreLocked
		}
		return key, nil
	}
	c := NewClient(srv.URL+"/v1", "k")
	c.ControlKey = control
	if _, err := c.Create(context.Background(), exampleSpec()); err != nil {
		t.Fatal(err)
	}
	ep, err := c.ExecdEndpoint(context.Background(), "sb-1")
	must(t, err)
	tok := ep.Header.Get(execdTokenHeader)
	if tok == "" || body.Env[execdTokenEnv] != execdVerifier(tok) {
		t.Fatalf("the sandbox checks a different token")
	}
	all, _ := json.Marshal(body)
	if strings.Contains(string(all), tok) || body.Metadata[MetaExecdToken] != "" || strings.Contains(string(all), key) {
		t.Fatalf("a secret is in the settings of the sandbox")
	}
	nonce := body.Metadata[MetaExecdNonce]
	if !strings.HasSuffix(nonce, "-"+controlID(key)) || len(nonce) > metaChunk {
		t.Fatalf("label %q", nonce)
	}

	// The next broker finds the token again, but only with the open store.
	c = NewClient(srv.URL+"/v1", "k")
	c.ControlKey = control
	if _, err := c.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	locked = true
	if _, err := c.ExecdEndpoint(context.Background(), "sb-1"); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("with a locked store: %v", err)
	}
	if _, err := c.Create(context.Background(), exampleSpec()); !errors.Is(err, ErrStoreLocked) {
		t.Fatalf("a new sandbox with a locked store: %v", err)
	}
	locked = false
	if ep, err := c.ExecdEndpoint(context.Background(), "sb-1"); err != nil || ep.Header.Get(execdTokenHeader) != tok {
		t.Fatalf("the next broker: %v", err)
	}
}

// After the move, the idle sandboxes that have their token in the label go away. A
// sandbox with a run stays, and nothing happens while the store is locked.
func TestOldControlTokensGoAway(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	run, err := m.StartRun(context.Background(), newReq())
	must(t, err)
	gc := NewGC(m, NewPlatforms(), time.Hour)
	key, keyErr := "", error(nil)
	m.ControlKey = func() (string, error) { return key, keyErr }
	tick := func() int {
		must(t, gc.Tick(context.Background(), time.Now()))
		fs.mu.Lock()
		defer fs.mu.Unlock()
		return len(fs.deletes)
	}
	if n := tick(); n != 0 {
		t.Fatalf("%d deletes before the move", n)
	}
	key = "the control key"
	if n := tick(); n != 0 {
		t.Fatalf("%d deletes of a sandbox with a run", n)
	}
	m.EndRun(run.ID)
	keyErr = ErrStoreLocked
	if n := tick(); n != 0 {
		t.Fatalf("%d deletes with a locked store", n)
	}
	keyErr = nil
	if n := tick(); n != 1 {
		t.Fatalf("%d deletes after the move, want 1", n)
	}
	if n := tick(); n != 1 {
		t.Fatalf("%d deletes at the next look, want 1", n)
	}
	// The next run has a new sandbox with the same folders, and that one stays.
	run2, err := m.StartRun(context.Background(), newReq())
	must(t, err)
	m.EndRun(run2.ID)
	if n := tick(); n != 1 || run2.SandboxID == run.SandboxID {
		t.Fatalf("%d deletes, sandboxes %s and %s", n, run.SandboxID, run2.SandboxID)
	}
	if a, b := fs.creates[0], fs.creates[len(fs.creates)-1]; len(a.Volumes) != len(b.Volumes) {
		t.Fatalf("volumes %v and %v", a.Volumes, b.Volumes)
	}
	// The key is lost with an empty store: no broker can use the old sandbox.
	key = "a new control key"
	if n := tick(); n != 2 {
		t.Fatalf("%d deletes after a lost key, want 2", n)
	}
}

// The adapter makes its token in memory. The container of the older version that has a
// task uses the token of the file until the file is gone.
func TestTwoAdapterTokens(t *testing.T) {
	f := newGate(t)
	f.a.TokenDir = t.TempDir()
	inMemory := strings.Repeat("m", 64)
	ack := func(token string) int {
		code, _ := f.do("POST", "/v1/adapters/acme/ack", token, `{"ids":[]}`)
		return code
	}
	if ack(inMemory) != 401 || ack(acmeToken) != 204 {
		t.Fatal("before the new adapter starts")
	}
	must(t, adapter.MakeToken(filepath.Join(f.a.TokenDir, "acme", "token")))
	b, err := os.ReadFile(filepath.Join(f.a.TokenDir, "acme", "token"))
	must(t, err)
	made := strings.TrimSpace(string(b))
	must(t, adapter.MakeToken(filepath.Join(f.a.TokenDir, "acme", "token"))) // a new start keeps it
	if len(made) != 64 || ack(made) != 204 || ack(acmeToken) != 204 {
		t.Fatal("one of the two tokens is not good")
	}
	if code, _ := f.do("POST", "/v1/adapters/other/ack", made, `{"ids":[]}`); code != 401 {
		t.Fatalf("the token is good for a different platform: %d", code)
	}
	must(t, os.Remove(filepath.Join(f.secrets, "adapter_acme_token")))
	if ack(made) != 204 || ack(acmeToken) != 401 {
		t.Fatal("after the end of the old token")
	}
	// The computer starts: the folder is there, but the adapter did not make its token yet.
	must(t, os.Remove(filepath.Join(f.a.TokenDir, "acme", "token")))
	if ack("") != 401 || ack(made) != 401 || !f.a.added("acme") {
		t.Fatal("with no token yet")
	}
}

func TestAdapterKeyRoute(t *testing.T) {
	f := newGate(t)
	get := func(token string) (int, string) { return f.do("GET", "/v1/adapters/acme/key", token, "") }
	if code, _ := get(acmeToken); code != 404 {
		t.Fatalf("a broker with no keys: %d", code)
	}
	f.a.Key = func(p string) (string, bool, error) { return "key of " + p, true, nil }
	if code, body := get(acmeToken); code != 200 || strings.TrimSpace(body) != `{"key":"key of acme","seal":true}` {
		t.Fatalf("%d %s", code, body)
	}
	for _, tok := range []string{"", otherToken, masterToken} {
		if code, body := get(tok); code != 401 || strings.Contains(body, "key of") {
			t.Fatalf("a wrong token: %d %s", code, body)
		}
	}
	f.a.Key = func(string) (string, bool, error) { return "", false, ErrStoreLocked }
	if code, _ := get(acmeToken); code != http.StatusLocked {
		t.Fatalf("locked: %d", code)
	}
	f.a.Key = func(string) (string, bool, error) { return "", false, errors.New("disk-fault-text") }
	if code, body := get(acmeToken); code != 500 || strings.Contains(body, "disk-fault-text") {
		t.Fatalf("a fault: %d %s", code, body)
	}
}

func TestWaitToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = os.WriteFile(file+".new", []byte("TOK\n"), 0o600)
		_ = os.Rename(file+".new", file)
	}()
	if tok, err := WaitToken(context.Background(), file, 20*time.Second); err != nil || tok != "TOK" {
		t.Fatalf("%q %v", tok, err)
	}
	if _, err := WaitToken(context.Background(), file+"x", 0); err == nil {
		t.Fatal("no error for a token that does not come")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := WaitToken(ctx, file+"x", time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("after the end of the broker: %v", err)
	}
}

// A command that runs over the update has the token of the older version.
func TestOldBrokerToken(t *testing.T) {
	s := NewServer(&Manager{}, masterToken)
	s.OldToken = "old"
	for tok, want := range map[string]bool{masterToken: true, "old": true, "": false, "x": false} {
		rq := httptest.NewRequest("GET", "/", nil)
		rq.Header.Set("X-GC-Token", tok)
		if got := s.master(rq); got != want {
			t.Errorf("token %q: %t", tok, got)
		}
	}
	s.OldToken = ""
	if rq := httptest.NewRequest("GET", "/", nil); s.master(rq) {
		t.Error("no token is good")
	}
}

func newReq() wire.RunRequest { return newCLIReq(wire.ProgramClaude) }

func tlsLeaf(c tls.Certificate, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	return c.Certificate[0], nil
}
