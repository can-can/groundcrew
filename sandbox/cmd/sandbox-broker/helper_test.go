package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The setup helper gets its work and tells about it with this program over the
// local Unix socket.
func TestHelperCommands(t *testing.T) {
	box := httptest.NewServer(emptyBox)
	t.Cleanup(box.Close)
	b := newTestBroker(t, box.URL)
	manifest := filepath.Join(b.dir, "adapters", "acme", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte(`{"protocol":"gc-adapter.v1","platform":"acme","title":"Acme","kinds":{"task":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	b.args = append(b.args, "--helper-file", filepath.Join(b.dir, "helper.json"))
	b.start(t)
	b.askLocal(t, http.MethodGet, "/api/platforms", "")
	args := []string{"--socket", b.sock}

	// The wait gives the click of the owner at once.
	type answer struct {
		text string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		var out bytes.Buffer
		err := helperWait(t.Context(), args, &out)
		got <- answer{out.String(), err}
	}()
	add := func() int {
		code, _ := b.askLocal(t, http.MethodPost, "/api/platforms/acme/adapter", "")
		return code
	}
	for i := 0; add() != http.StatusAccepted; i++ {
		if i > 250 {
			t.Fatal("the helper is not there")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if a := <-got; a.err != nil || a.text != "add acme\n" {
		t.Fatalf("the work: %q %v", a.text, a.err)
	}
	note := func(text string) error {
		return helperNote(t.Context(), args, strings.NewReader(text))
	}
	if err := note(`{"action":"add","platform":"acme","state":"failed","text":"No space."}`); err != nil {
		t.Fatal(err)
	}
	if err := note(`{"action":"add","platform":"acme","state":"done"}`); err == nil || !strings.Contains(err.Error(), "HTTP 409") {
		t.Errorf("a note about no job: %v", err)
	}
	if text, err := os.ReadFile(filepath.Join(b.dir, "helper.json")); err != nil || !strings.Contains(string(text), "No space.") {
		t.Errorf("the state file: %s %v", text, err)
	}

	// No broker socket, and TCP port without session is 401.
	var out bytes.Buffer
	if err := helperWait(t.Context(), []string{"--socket", filepath.Join(b.dir, "none.sock")}, &out); err == nil || out.Len() > 0 {
		t.Errorf("no broker: %q %v", out.String(), err)
	}
	if err := helperWait(t.Context(), []string{"--url", "http://" + b.page}, &out); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Errorf("TCP without session: %v", err)
	}

	// The broker stops while the helper waits: it does not wait for the end of the question.
	go func() { _ = helperWait(t.Context(), args, &out) }()
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	b.cancel()
	err := <-b.done
	b.done <- err
	if took := time.Since(start); err != nil || took > 10*time.Second {
		t.Errorf("the stop took %s: %v", took, err)
	}
}

// No work: the command prints nothing.
func TestHelperWaitWithNoWork(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/helper" || r.Method != http.MethodGet {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	var out bytes.Buffer
	if err := helperWait(t.Context(), []string{"--url", srv.URL}, &out); err != nil || out.Len() > 0 {
		t.Errorf("%q %v", out.String(), err)
	}
}
