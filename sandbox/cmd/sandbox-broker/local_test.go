package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// BDD: no key file and no --admin-open -> TCP returns 401 (also with Bearer);
// local Unix socket (dir 0700, sock 0600) works for status, api, portal-link
// and interactive/direct 6-char approve, and shares state with TCP.
func TestLocalChannelAndNoKeyAuth(t *testing.T) {
	box := httptest.NewServer(emptyBox)
	t.Cleanup(box.Close)
	b := newTestBroker(t, box.URL)
	b.args = append(b.args, "--portal-bind", "0.0.0.0", "--portal-port", "3200")
	b.start(t)

	// Wait for local socket to be ready.
	code, _ := b.askLocal(t, http.MethodGet, "/api/state", "")
	if code != http.StatusOK {
		t.Fatalf("local GET /api/state: %d", code)
	}

	// Check socket directory and file permissions.
	if fi, err := os.Stat(filepath.Dir(b.sock)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("socket dir mode: %v %v", fi, err)
	}
	if fi, err := os.Stat(b.sock); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode: %v %v", fi, err)
	}

	// TCP without session or with old Bearer token must return 401 (never open).
	page := "http://" + b.page
	if code, _ := b.ask(t, http.MethodGet, page+"/api/state", "X-A", "1", ""); code != http.StatusUnauthorized {
		t.Fatalf("TCP GET /api/state without session: %d, want 401", code)
	}
	if code, _ := b.ask(t, http.MethodGet, page+"/api/state", "Authorization", "Bearer 0123456789abcdef0123456789abcdef", ""); code != http.StatusUnauthorized {
		t.Fatalf("TCP GET /api/state with Bearer: %d, want 401", code)
	}

	// sandbox-broker status and api over local socket work with no key file.
	var out bytes.Buffer
	if err := status(t.Context(), []string{"--socket", b.sock}, &out); err != nil || !strings.Contains(out.String(), `"sandboxes"`) {
		t.Fatalf("status: %v %s", err, out.String())
	}
	out.Reset()
	if err := apiCmd(t.Context(), []string{"--socket", b.sock, "GET", "/api/state"}, nil, &out); err != nil || !strings.Contains(out.String(), `"sandboxes"`) {
		t.Fatalf("api GET /api/state: %v %s", err, out.String())
	}

	// End-to-end 6-char device pairing: TCP device requests code, local socket
	// approves it, TCP device polls and receives a valid session cookie.
	code, body := b.ask(t, http.MethodPost, page+"/api/sign-in/request", "User-Agent", "Mozilla/5.0 (Windows NT 10.0) Edg/131.0", "")
	if code != http.StatusOK {
		t.Fatalf("POST /api/sign-in/request: %d %s", code, body)
	}
	var req struct {
		Code   string `json:"code"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal([]byte(body), &req); err != nil || req.Code == "" || req.Secret == "" {
		t.Fatalf("bad request answer: %s", body)
	}

	out.Reset()
	if err := approveCmd(t.Context(), []string{"--socket", b.sock, req.Code}, nil, &out); err != nil || !strings.Contains(out.String(), "Edge on Windows is signed in.") {
		t.Fatalf("approve: %v %q", err, out.String())
	}

	// Poll over TCP -> gets session cookie.
	rq, _ := http.NewRequest(http.MethodPost, page+"/api/sign-in/poll", strings.NewReader(`{"secret":"`+req.Secret+`"}`))
	rq.Header.Set("X-Broker-Page", "1")
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(resp.Cookies()) == 0 {
		t.Fatalf("poll: %d cookies=%v", resp.StatusCode, resp.Cookies())
	}
	// Session cookie accesses TCP /api/state.
	rq2, _ := http.NewRequest(http.MethodGet, page+"/api/state", nil)
	rq2.AddCookie(resp.Cookies()[0])
	resp2, err := http.DefaultClient.Do(rq2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/state with paired cookie: %d", resp2.StatusCode)
	}

	// Clean shutdown removes the Unix socket.
	b.cancel()
	err = <-b.done
	b.done <- err
	if err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if _, err := os.Stat(b.sock); !os.IsNotExist(err) {
		t.Fatalf("socket still exists after shutdown: %v", err)
	}
}
