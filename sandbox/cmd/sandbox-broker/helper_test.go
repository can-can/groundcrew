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

// The setup helper gets its work and tells about it with this program.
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
	page := "http://" + b.page
	owner := []string{"Authorization", "Bearer " + testPageKey}
	b.ask(t, http.MethodGet, page+"/api/platforms", owner[0], owner[1], "")
	args := []string{"--url", page, "--key-file", filepath.Join(b.dir, "secrets", "admin_key")}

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
		rq, _ := http.NewRequest(http.MethodPost, page+"/api/platforms/acme/adapter", nil)
		rq.Header.Set(owner[0], owner[1])
		rq.Header.Set("X-Broker-Page", "1")
		resp, err := http.DefaultClient.Do(rq)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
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

	// No broker, and no key.
	var out bytes.Buffer
	if err := helperWait(t.Context(), []string{"--url", "http://127.0.0.1:1"}, &out); err == nil || out.Len() > 0 {
		t.Errorf("no broker: %q %v", out.String(), err)
	}
	if err := helperWait(t.Context(), []string{"--url", page, "--key-file", filepath.Join(b.dir, "none")}, &out); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Errorf("no key: %v", err)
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
