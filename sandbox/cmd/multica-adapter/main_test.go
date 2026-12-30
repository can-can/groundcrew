package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/multica"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// files writes the files and gives their folder.
func files(t *testing.T, texts map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range texts {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
	}
	return dir
}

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
		must(t, err)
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

func TestFileSettings(t *testing.T) {
	for name, c := range map[string]struct {
		backend string
		files   map[string]string
		want    multica.Env
	}{
		"nothing":         {"", nil, multica.Env{}},
		"empty tokens":    {"", map[string]string{"bot_multica_pat": "\n", "multica_token": ""}, multica.Env{}},
		"two tokens":      {"b:1", map[string]string{"bot_multica_pat": "PAT\n", "multica_token": "DAEMON\n"}, multica.Env{BaseURL: "http://b:1", BrokerToken: "PAT", DaemonToken: "DAEMON"}},
		"no broker token": {"https://b", map[string]string{"multica_token": "DAEMON"}, multica.Env{BaseURL: "https://b", DaemonToken: "DAEMON"}},
		"no address":      {"", map[string]string{"bot_multica_pat": "PAT"}, multica.Env{BrokerToken: "PAT"}}, // Multica is off
	} {
		c.want.AppURL = "https://m.example"
		if got, err := fileSettings(config{secrets: files(t, c.files), backend: c.backend, app: "https://m.example"}); err != nil || got != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	// A token file that cannot be read stops the start.
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, "bot_multica_pat"), 0o700))
	if _, err := fileSettings(config{secrets: dir}); err == nil {
		t.Error("no error for a file that cannot be read")
	}
}

// adapterOf runs the adapter to the end of the test, and gives a request function.
func adapterOf(t *testing.T, c config) (ask func(url, token string) (int, string)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, c) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("run: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("the adapter does not stop")
		}
	})
	return func(url, token string) (int, string) {
		t.Helper()
		for i := 0; ; i++ {
			rq, _ := http.NewRequest("GET", url, nil)
			rq.Header.Set("X-GC-Token", token)
			resp, err := http.DefaultClient.Do(rq)
			if err == nil {
				defer resp.Body.Close()
				text, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, string(text)
			}
			if i > 500 {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// All parts of the program work together: the stream to the broker, the proxy for the
// sandboxes, and the API of the daemon container.
func TestRun(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/me" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, "backend "+r.URL.Path)
	}))
	t.Cleanup(backend.Close)
	answers := make(chan adapter.Answer, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/adapters/multica/stream", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-GC-Token") != "TOK" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprintf(w, "event: call\ndata: {\"id\":\"c1\",\"method\":%q,\"params\":{}}\n\n", adapter.PageViewMethod)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	mux.HandleFunc("POST /v1/adapters/multica/calls/c1", func(w http.ResponseWriter, r *http.Request) {
		var a adapter.Answer
		_ = json.NewDecoder(r.Body).Decode(&a)
		select {
		case answers <- a:
		default:
		}
	})
	broker := httptest.NewServer(mux)
	t.Cleanup(broker.Close) // after the end of the adapter

	secrets := files(t, map[string]string{"adapter_token": "TOK\n", "bot_multica_pat": "", "multica_token": "DAEMON"})
	c := config{
		data: t.TempDir(), secrets: secrets, brokerURL: broker.URL + "/", tokenFile: filepath.Join(secrets, "adapter_token"),
		proxyAddr: freeAddr(t), daemonAddr: freeAddr(t), shimFile: filepath.Join(files(t, map[string]string{"shim": "program"}), "shim"),
		backend: backend.URL, app: "https://m.example",
	}
	ask := adapterOf(t, c)
	proxy, daemon := "http://"+c.proxyAddr, "http://"+c.daemonAddr
	if code, body := ask(proxy+"/x", ""); code != 200 || body != "backend /x" {
		t.Errorf("proxy: %d %s", code, body)
	}
	if code, body := ask(daemon+"/v1/multica/daemon?generation=-1", "TOK"); code != 200 || !strings.Contains(body, `"source":"file","on":true,"url":"`+backend.URL+`"`) {
		t.Errorf("daemon: %d %s", code, body)
	}
	if code, body := ask(daemon+"/v1/shim", "TOK"); code != 200 || body != "program" {
		t.Errorf("shim: %d %s", code, body)
	}
	for _, path := range []string{"/v1/shim", "/v1/multica/daemon?generation=-1"} {
		for _, token := range []string{"", "other"} {
			if code, _ := ask(daemon+path, token); code != 401 {
				t.Errorf("%s with the token %q: %d", path, token, code)
			}
		}
	}
	if code, _ := ask(daemon+"/healthz", ""); code != 200 {
		t.Errorf("health: %d", code)
	}
	var out strings.Builder
	if err := check(proxy, &out); err != nil || out.String() != "Multica answers.\n" {
		t.Errorf("check: %q %v", &out, err)
	}
	select {
	case a := <-answers:
		var p adapter.Page
		if err := json.Unmarshal(a.Result, &p); err != nil || a.Error != "" || len(p.Cards) == 0 || p.Check() != nil {
			t.Errorf("the page: %+v %v", a, err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the broker gets no answer")
	}
}

// With no settings, the adapter works, and the person can give them on the page.
func TestRunWithNoMultica(t *testing.T) {
	c := config{
		data: t.TempDir(), secrets: files(t, map[string]string{"bot_multica_pat": "", "multica_token": ""}), brokerURL: "http://127.0.0.1:1",
		tokenFile: "/no-token", proxyAddr: freeAddr(t), daemonAddr: freeAddr(t),
	}
	ask := adapterOf(t, c)
	if code, body := ask("http://"+c.proxyAddr+"/api/me", ""); code != 503 || !strings.Contains(body, multica.NoSettings) {
		t.Errorf("proxy: %d %s", code, body)
	}
	if code, _ := ask("http://"+c.daemonAddr+"/v1/shim", ""); code != 401 {
		t.Errorf("no token file: %d", code)
	}
	var out strings.Builder
	if err := check("http://"+c.proxyAddr, &out); err != nil || out.String() != multica.NoSettings+"\n" {
		t.Errorf("check: %q %v", &out, err)
	}
}

// The manifest promises only what the program does, and compose.yml gives the broker the
// address of the relay.
func TestTheManifest(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "adapters", "multica")
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	must(t, err)
	m, err := adapter.ReadManifest(b)
	must(t, err)
	calls := multica.New(&multica.Settings{}, "", "").Calls()
	methods := map[adapter.Capability][]string{
		adapter.CapTaskState: {adapter.TaskStateMethod}, adapter.CapHumanReply: {adapter.TaskRepliedMethod}, adapter.CapCancel: {adapter.RunCancelMethod},
		adapter.CapTranscript: {adapter.TaskRunsMethod, adapter.TaskStepsMethod}, adapter.CapWake: nil, // an event, not a call
	}
	for kind, caps := range m.Kinds {
		for _, c := range caps {
			names, ok := methods[c]
			for _, name := range names {
				ok = ok && calls[name] != nil
			}
			if !ok {
				t.Errorf("%s: the program cannot do %s", kind, c)
			}
		}
	}
	for _, kind := range []key.Kind{key.KindIssue, key.KindChat, key.KindAutopilot, key.KindTask} { // the kinds of claude-shim
		if _, ok := m.Kinds[kind]; !ok {
			t.Errorf("no kind %s", kind)
		}
	}
	compose, err := os.ReadFile(filepath.Join(dir, "compose.yml"))
	must(t, err)
	_, broker, ok := strings.Cut(string(compose), "\n  broker:\n")
	if m.Platform != key.PlatformMultica || m.Relay == nil || !ok || !strings.Contains(broker, m.Relay.From+": http://") {
		t.Errorf("the relay %+v", m.Relay)
	}
	if !m.Tools || !strings.Contains(string(compose), "multica_tools:/tools") || !strings.Contains(string(compose), "name: groundcrew-tools-multica") {
		t.Errorf("tools manifest=%t, compose missing multica_tools volume", m.Tools)
	}
}

func TestAPortThatIsNotFree(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer ln.Close()
	err = run(context.Background(), config{data: t.TempDir(), secrets: t.TempDir(), brokerURL: "http://127.0.0.1:1", tokenFile: "/no-token", proxyAddr: ln.Addr().String(), daemonAddr: freeAddr(t)})
	if err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("%v", err)
	}
}

func TestRunCopiesToolsBeforeStarting(t *testing.T) {
	src := t.TempDir()
	must(t, os.WriteFile(filepath.Join(src, "multica"), []byte("bin"), 0o755))
	blocked := filepath.Join(t.TempDir(), "file")
	must(t, os.WriteFile(blocked, []byte("x"), 0o600))
	err := run(context.Background(), config{
		data: t.TempDir(), secrets: t.TempDir(), brokerURL: "http://127.0.0.1:1",
		tokenFile: "/no-token", proxyAddr: freeAddr(t), daemonAddr: freeAddr(t),
		toolsFrom: src, toolsTo: filepath.Join(blocked, "bin"),
	})
	if err == nil {
		t.Fatal("run should fail before starting when tools copy fails")
	}
}
