package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// portal-link sends the owner key and the page header, and prints only the URL.
func TestPortalLink(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/link" || r.Header.Get("X-Broker-Page") != "1" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if a := r.Header.Get("Authorization"); a != "Bearer "+key && a != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"url":"http://page.test/#link=abc"}` + "\n"))
	}))
	defer srv.Close()
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A server with --admin-open has no key file.
	for _, f := range []string{keyFile, filepath.Join(dir, "none")} {
		var out strings.Builder
		if err := portalLink(context.Background(), []string{"--url", srv.URL, "--key-file", f}, &out); err != nil {
			t.Fatal(err)
		}
		if out.String() != "http://page.test/#link=abc\n" {
			t.Errorf("output %q", out.String())
		}
	}
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, []byte(strings.Repeat("x", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err := portalLink(context.Background(), []string{"--url", srv.URL, "--key-file", other}, &out)
	if err == nil || !strings.Contains(err.Error(), "401") || out.Len() != 0 || strings.Contains(err.Error(), "xxx") {
		t.Fatalf("refused key: %v, output %q", err, out.String())
	}
}

// A 401 with no key file tells which file is missing. A 401 with a key does
// not say that.
func TestPortalLinkNoKeyFileRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	none := filepath.Join(t.TempDir(), "none")
	var out strings.Builder
	err := portalLink(context.Background(), []string{"--url", srv.URL, "--key-file", none}, &out)
	want := "portal-link: HTTP 401; the key file " + none + " is not there or is not readable"
	if err == nil || err.Error() != want || out.Len() != 0 {
		t.Fatalf("error %v, output %q, want %q", err, out.String(), want)
	}
}
