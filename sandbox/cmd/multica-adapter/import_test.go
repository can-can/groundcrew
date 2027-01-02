package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/multica"
	"github.com/can-can/groundcrew/sandbox/internal/testaddr"
)

// tree gives the texts of all files below dir.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	must(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		name, _ := filepath.Rel(dir, path)
		out[name] = string(b)
		return err
	}))
	return out
}

func TestImport(t *testing.T) {
	// The broker wrote these files with the same code: multica.Settings and filestore.
	settings := files(t, map[string]string{
		"onboarding.json": `{"checked":"2026-12-01T00:00:00Z","multica":{"workspace":"ws1"},"other":1}`,
		"skills.json":     `{"later":"v1"}`,
		"tasks.json":      `{}`,
	})
	secrets := t.TempDir()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") == "":
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/api/me":
			_, _ = io.WriteString(w, `{"id":"u1"}`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	defer backend.Close()
	old := &multica.Settings{
		Store: &filestore.Secrets{Dir: secrets}, File: filepath.Join(settings, "multica.json"),
		HTTP: &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "tcp", backend.Listener.Addr().String())
		}}},
	}
	const address = "http://multica.example"
	_, err := old.Save(t.Context(), multica.Input{Address: address, AppURL: "https://m.example", DaemonToken: "mul_daemon", BrokerToken: "mul_broker"}, 0)
	must(t, err)
	must(t, (&filestore.Secrets{Dir: secrets}).Set("github_token", "not of Multica"))
	before := [2]map[string]string{tree(t, settings), tree(t, secrets)}

	data := t.TempDir()
	imp := func(want string) map[string]string {
		t.Helper()
		var out strings.Builder
		if err := command(data, []string{"import", "--settings", settings, "--secrets", secrets}, &out); err != nil || out.String() != want {
			t.Fatalf("%q %v", &out, err)
		}
		return tree(t, data)
	}
	got := imp("The adapter has the Multica settings of the page.\n")
	want := map[string]string{
		"multica.json": before[0]["multica.json"], "skills.json": `{"later":"v1"}`, "multica-setup.json": `{"workspace":"ws1"}`,
	}
	for _, n := range []string{multica.DaemonSecret, multica.BrokerSecret} {
		want["secrets/"+n] = before[1][n]
	}
	if len(got) != len(want) {
		t.Errorf("files %v", got)
	}
	for n, text := range want {
		if got[n] != text || text == "" {
			t.Errorf("%s: %q, want %q", n, got[n], text)
		}
	}
	set := &multica.Settings{Store: &filestore.Secrets{Dir: filepath.Join(data, "secrets")}, File: filepath.Join(data, "multica.json")}
	if c, ok := set.Get(); !ok || c.BaseURL != address || c.BrokerToken != "mul_broker" {
		t.Errorf("settings of the adapter: %v %v", c.BaseURL, ok)
	}
	// The broker can come back: its files are as before.
	for i, dir := range []string{settings, secrets} {
		for n, text := range tree(t, dir) {
			if before[i][n] != text {
				t.Errorf("%s changed", n)
			}
		}
	}

	// A second import, after the person took the connection away in the old version.
	must(t, old.Remove(t.Context(), false, 0))
	if got := imp("The page has no Multica settings.\n"); len(got) != 2 || got["skills.json"] == "" || got["multica-setup.json"] == "" {
		t.Errorf("after the removal: %v", got)
	}
	// An installation with nothing on the page.
	settings, secrets = t.TempDir(), t.TempDir()
	if got := imp("The page has no Multica settings.\n"); len(got) != 0 {
		t.Errorf("nothing to import: %v", got)
	}
}

func TestImportFaults(t *testing.T) {
	try := func(settings, secrets string) error {
		return command(t.TempDir(), []string{"import", "--settings", settings, "--secrets", secrets}, io.Discard)
	}
	if err := try(files(t, map[string]string{"onboarding.json": "{"}), t.TempDir()); err == nil {
		t.Error("a bad onboarding.json")
	}
	if err := try(files(t, map[string]string{"multica.json": "{"}), t.TempDir()); err == nil || !strings.Contains(err.Error(), "cannot be used") {
		t.Errorf("bad settings: %v", err)
	}
	if err := command(t.TempDir(), []string{"unknown"}, io.Discard); err == nil {
		t.Error("an unknown command")
	}
}

func TestCheckFaults(t *testing.T) {
	srv := testaddr.Server(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Multica does not answer.", http.StatusBadGateway)
	}))
	srv.Start()
	if err := check(srv.URL, io.Discard); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Errorf("%v", err)
	}
	srv.Close()
	if err := check(srv.URL, io.Discard); err == nil {
		t.Error("no adapter")
	}
}
