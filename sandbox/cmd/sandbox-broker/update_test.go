package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
)

func TestUpdateState(t *testing.T) {
	b := newTestBroker(t, "")
	box := httptest.NewServer(emptyBox)
	defer box.Close()
	for i, a := range b.args {
		if a == "--opensandbox-url" {
			b.args[i+1] = box.URL
		}
	}
	b.args = append(b.args, "--update-file", filepath.Join(b.dir, "update.json"), "--runs-file", filepath.Join(b.dir, "runs.json"))
	b.start(t)
	page := "http://" + b.page
	b.ask(t, http.MethodGet, page+"/api/update", "Authorization", "Bearer "+testPageKey, "")
	args := []string{"--url", page, "--key-file", filepath.Join(b.dir, "secrets", "admin_key")}
	var out bytes.Buffer
	if err := updateState(context.Background(), args, nil, &out); err != nil || out.String() != "0 0 0 0 0\n" {
		t.Fatalf("%v %q", err, out.String())
	}
	if err := updateState(context.Background(), append(args, "--json", "-"), strings.NewReader(`{"result":"done","runs":3,"version":"abc"}`), &out); err != nil {
		t.Fatal(err)
	}
	if err := updateState(context.Background(), append(args, "--json", "-"), strings.NewReader(`{"result":"other"}`), &out); err == nil {
		t.Fatal("a bad note is accepted")
	}
	code, body := b.ask(t, http.MethodGet, page+"/api/update", "Authorization", "Bearer "+testPageKey, "")
	if code != 200 || !strings.Contains(body, `"result":"done"`) || !strings.Contains(body, `"runs":3`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := b.ask(t, http.MethodGet, page+"/api/update", "X-A", "1", ""); code != 401 {
		t.Fatalf("no key: %d", code)
	}
}

func TestPlatformState(t *testing.T) {
	box := httptest.NewServer(emptyBox)
	t.Cleanup(box.Close)
	b := newTestBroker(t, box.URL)
	for file, text := range map[string]string{
		"adapters/acme/manifest.json": `{"protocol":"gc-adapter.v1","platform":"acme","title":"Acme","kinds":{"task":[]}}`,
		"secrets/adapter_acme_token":  strings.Repeat("a", 64),
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(b.dir, file)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(b.dir, file), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b.start(t)
	page := "http://" + b.page
	b.ask(t, http.MethodGet, page+"/api/platforms", "Authorization", "Bearer "+testPageKey, "")
	state := func(name string) (string, error) {
		var out bytes.Buffer
		err := platformState(t.Context(), []string{"--url", page, "--key-file", filepath.Join(b.dir, "secrets", "admin_key"), name}, &out)
		return out.String(), err
	}
	if got, err := state("acme"); err != nil || got != "away\n" {
		t.Errorf("before the adapter: %q %v", got, err)
	}
	if got, err := state("none"); err == nil || got != "" {
		t.Errorf("no such platform: %q %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	c := &adapter.Client{URL: "http://" + b.run, Platform: "acme", Token: func() (string, error) { return strings.Repeat("a", 64), nil }}
	done := make(chan struct{})
	go func() { defer close(done); _ = c.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	for i := 0; ; i++ {
		got, err := state("acme")
		if err == nil && got == "connected\n" {
			return
		}
		if i > 250 {
			t.Fatalf("with the adapter: %q %v", got, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestCheckState(t *testing.T) {
	home := t.TempDir()
	var out bytes.Buffer
	if err := checkState([]string{"--home", home}, &out); err != nil {
		t.Fatalf("a new installation: %v", err)
	}
	put := func(name, text string) {
		p := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(".runs/state.json", `{"runs":[{"id":"a","a_new_field":1}]}`)
	put(".settings/settings.json", `{}`)
	if err := checkState([]string{"--home", home}, &out); err != nil {
		t.Fatal(err)
	}
	put(".runs/state.json", `{"runs":7}`)
	put(".settings/tasks.json", `not JSON`)
	err := checkState([]string{"--home", home}, &out)
	if err == nil || !strings.Contains(err.Error(), "runs/state.json") || !strings.Contains(err.Error(), "tasks.json") || strings.Contains(err.Error(), "settings.json") {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(home, ".settings/tasks.json")); string(b) != "not JSON" {
		t.Fatal("the check changed a file")
	}
}
