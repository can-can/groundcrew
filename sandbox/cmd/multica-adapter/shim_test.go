package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestGetShim(t *testing.T) {
	file := filepath.Join(t.TempDir(), "shim")
	srv := httptest.NewServer(shim(file))
	defer srv.Close()
	get := func(tag string) (int, string, string) {
		rq, _ := http.NewRequest("GET", srv.URL, nil)
		rq.Header.Set("If-None-Match", tag)
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header.Get("ETag")
	}
	if code, _, _ := get(""); code != 404 {
		t.Fatalf("no file: %d", code)
	}
	must(t, os.WriteFile(file, []byte("program"), 0o755))
	code, body, tag := get("")
	if code != 200 || body != "program" || len(tag) != 66 {
		t.Fatalf("%d %q %s", code, body, tag)
	}
	if code, body, _ := get(tag); code != 304 || body != "" {
		t.Fatalf("the same file: %d %q", code, body)
	}
}
