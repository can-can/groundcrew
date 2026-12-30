package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/broker"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

var (
	usedAddrMu sync.Mutex
	usedAddr   = map[string]bool{}
)

func freeAddr(t *testing.T) string {
	t.Helper()
	usedAddrMu.Lock()
	defer usedAddrMu.Unlock()
	var hold []net.Listener
	defer func() {
		for _, ln := range hold {
			_ = ln.Close()
		}
	}()
	for range 64 {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		hold = append(hold, ln)
		addr := ln.Addr().String()
		if !usedAddr[addr] {
			usedAddr[addr] = true
			return addr
		}
	}
	t.Fatal("no unused loopback port")
	return ""
}

func TestFreeAddrDistinct(t *testing.T) {
	seen := map[string]bool{}
	for range 32 {
		addr := freeAddr(t)
		if seen[addr] {
			t.Fatalf("duplicate address %s", addr)
		}
		seen[addr] = true
	}
}

// testBroker is a broker (serve) in this process, with all its files in one
// folder.
type testBroker struct {
	dir, run, page, sock string
	args                 []string
	done                 chan error
	cancel               context.CancelFunc
}

// newTestBroker makes the files and the flags. Start runs it.
func newTestBroker(t *testing.T, boxURL string) *testBroker {
	t.Helper()
	dir := t.TempDir()
	secrets := filepath.Join(dir, "secrets")
	for _, d := range []string{secrets, filepath.Join(dir, "home")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(secrets, "broker_token"), []byte("TOK"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENSANDBOX_SERVER_API_KEY", "key")
	b := &testBroker{
		dir:  dir,
		run:  freeAddr(t),
		page: freeAddr(t),
		sock: filepath.Join(dir, "admin", "admin.sock"),
		done: make(chan error, 1),
	}
	jobs := freeAddr(t)
	b.args = []string{"--listen", b.run, "--admin-listen", b.page, "--admin-socket", b.sock, "--adapters-dir", filepath.Join(dir, "adapters"),
		"--opensandbox-url", boxURL, "--secrets-dir", secrets, "--token-file", filepath.Join(secrets, "broker_token"),
		"--login-store", filepath.Join(dir, "logins"), "--managed-logins", "",
		"--work-root", filepath.Join(dir, "work"), "--home-root", filepath.Join(dir, "home"),
		"--settings-file", filepath.Join(dir, "settings.json"), "--check-file", filepath.Join(dir, "check.json"),
		"--onboarding-file", filepath.Join(dir, "onboarding.json"), "--tasks-file", filepath.Join(dir, "tasks.json"),
		"--sessions-file", filepath.Join(dir, "sessions.json"), "--passkeys-file", filepath.Join(dir, "passkeys.json"),
		"--limits-file", filepath.Join(dir, "limits.json"),
		"--jobs-listen", jobs, "--jobs-url", "http://" + jobs, "--jobs-state-dir", filepath.Join(dir, "jobs"), "--audio-state-file", filepath.Join(dir, "audio.json")}
	return b
}

// start runs the broker. It stops at the end of the test.
func (b *testBroker) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	go func() { b.done <- serve(ctx, b.args) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-b.done:
			if err != nil {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("the broker does not stop")
		}
		log.SetOutput(os.Stderr)
	})
}

// ask sends a request, and tries again until the broker listens.
func (b *testBroker) ask(t *testing.T, method, url, header, value, body string) (int, string) {
	t.Helper()
	for i := 0; ; i++ {
		rq, _ := http.NewRequest(method, url, strings.NewReader(body))
		rq.Header.Set(header, value)
		rq.Header.Set("X-Broker-Page", "1")
		resp, err := http.DefaultClient.Do(rq)
		if err == nil {
			defer resp.Body.Close()
			text, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(text)
		}
		select {
		case err := <-b.done:
			b.done <- nil
			t.Fatalf("the broker ended: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		if i > 200 {
			t.Fatal(err)
		}
	}
}

// askLocal sends a request over the broker's local Unix socket, retrying until
// the socket listens.
func (b *testBroker) askLocal(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	for i := 0; ; i++ {
		var r io.Reader
		if body != "" {
			r = strings.NewReader(body)
		}
		resp, err := localDo(t.Context(), b.sock, "", method, path, r, 10*time.Second)
		if err == nil {
			defer resp.Body.Close()
			text, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(text)
		}
		select {
		case err := <-b.done:
			b.done <- nil
			t.Fatalf("the broker ended: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		if i > 200 {
			t.Fatal(err)
		}
	}
}

// emptyBox is an OpenSandbox with no sandbox.
var emptyBox = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	_, _ = io.WriteString(w, `{"items":[],"pagination":{"totalPages":1}}`)
})

// After a cold "docker compose up", the broker can start before OpenSandbox
// listens. It waits for OpenSandbox, and it is not healthy until its start is
// complete.
func TestServeWaitsForOpenSandbox(t *testing.T) {
	box := freeAddr(t)
	b := newTestBroker(t, "http://"+box)
	b.start(t)
	time.Sleep(1500 * time.Millisecond)
	select {
	case err := <-b.done:
		b.done <- nil
		t.Fatalf("the broker ended: %v", err)
	default:
	}
	if err := health(context.Background(), []string{"--url", "http://" + b.run}); err == nil {
		t.Fatal("the broker is healthy before the end of its start")
	}
	ln, err := net.Listen("tcp", box)
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: emptyBox}}
	srv.Start()
	defer srv.Close()
	if code, body := b.ask(t, "GET", "http://"+b.run+"/healthz", "X-A", "1", ""); code != 200 {
		t.Fatalf("health: %d %s", code, body)
	}
}

// A wrong key is not a wait: the broker says it at once.
func TestServeEndsAtAWrongKey(t *testing.T) {
	box := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer box.Close()
	b := newTestBroker(t, box.URL)
	defer log.SetOutput(os.Stderr)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := serve(ctx, b.args); err == nil || !strings.Contains(err.Error(), "401") || time.Since(start) > 5*time.Second {
		t.Fatalf("after %s: %v", time.Since(start), err)
	}
}

// A task ran when the broker was killed. The next broker deletes the sandbox of
// that task before the task can continue. It does not wait for OpenSandbox, and
// the sandboxes of the other tasks and of Multica stay.
func TestServeDeletesTheSandboxOfALostTask(t *testing.T) {
	sandbox := func(id string, k key.Key) map[string]any {
		meta := map[string]string{broker.MetaKey: k.ID(), broker.MetaInstance: "main"}
		kj, _ := json.Marshal(k)
		broker.PutMeta(meta, broker.MetaKeyJSON, kj)
		broker.PutMeta(meta, broker.MetaMounts, []byte("[]"))
		return map[string]any{"id": id, "status": map[string]string{"state": "Running"}, "metadata": meta}
	}
	task := func(id string) key.Key {
		return key.Local("claude", id)
	}
	list, err := json.Marshal(map[string]any{"pagination": map[string]int{"totalItems": 3}, "items": []any{
		sandbox("sb-lost", task("lost")), sandbox("sb-ended", task("ended")),
		sandbox("sb-issue", key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "is1"})}})
	if err != nil {
		t.Fatal(err)
	}
	answer, deleted := make(chan struct{}), make(chan string, 9)
	box := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete:
			select {
			case <-answer: // OpenSandbox answers late
			case <-r.Context().Done():
				return
			}
			deleted <- r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/sandboxes":
			_, _ = w.Write(list)
		default:
			http.Error(w, "no", http.StatusInternalServerError)
		}
	}))
	// Not with defer: the broker must stop first. A new run waits for an
	// OpenSandbox that is away, and the stop of the broker waits for the run.
	t.Cleanup(box.Close)
	b := newTestBroker(t, box.URL)
	for file, text := range map[string]string{
		"secrets/claude_oauth_token": "cc",
		"tasks.json":                 `{"tasks":[{"task":"ended","program":"claude","agent":"claude","state":"done"},{"task":"lost","program":"claude","agent":"claude","state":"running"}]}`,
	} {
		if err := os.WriteFile(filepath.Join(b.dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(b.dir, "work", "ws", "local", "ended", ".claude-home"), 0o700); err != nil {
		t.Fatal(err)
	}
	b.start(t)
	next := func() (int, string) {
		return b.askLocal(t, "POST", "/api/tasks", `{"task":"lost","continue":true,"prompt":"more"}`)
	}
	if code, body := next(); code != 409 || !strings.Contains(body, "The broker must first delete the old sandbox of this task.") {
		t.Fatalf("a continue before the sandbox is gone: %d %s", code, body)
	}
	close(answer)
	if got := <-deleted; got != "/sandboxes/sb-lost" {
		t.Fatalf("deleted %s", got)
	}
	for i := 0; ; i++ {
		code, body := next()
		if code == 201 {
			break
		}
		if code != 409 || i > 200 {
			t.Fatalf("%d %s", code, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case got := <-deleted:
		t.Fatalf("deleted %s also", got)
	default:
	}
}

// Given accounts and lists that the owner made. When the broker starts again, for example
// for an update. Then all of them are there, and a change keeps them.
func TestTheCodeAccountsStayOverAStart(t *testing.T) {
	box := httptest.NewServer(emptyBox)
	defer box.Close()
	b := newTestBroker(t, box.URL)
	file := filepath.Join(b.dir, "code-accounts.json")
	for name, text := range map[string]string{
		filepath.Join(b.dir, "secrets", "gh_pat"): "shared",
		file: `{"accounts":[{"id":"github","platform":"github","way":"token","access":{"all":false,"scopes":[],"agents":[]}},
			{"id":"abc","platform":"github","way":"app","owner":"ada","app":{"id":77,"slug":"x","name":"X"},"access":{"all":false,"scopes":[],"agents":[]}}]}`,
	} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.start(t)
	_, body := b.askLocal(t, "GET", "/api/code-accounts", "")
	if !strings.Contains(body, `"id":"abc"`) || strings.Contains(body, `"all":true`) {
		t.Fatalf("the accounts after the start: %s", body)
	}
	b.askLocal(t, "POST", "/api/code-accounts/github/repo", `{"repo":"acme/shop","on":true}`)
	if saved, err := os.ReadFile(file); err != nil || !strings.Contains(string(saved), `"abc"`) || !strings.Contains(string(saved), "acme/shop") {
		t.Fatalf("the file after a change: %s %v", saved, err)
	}
}
