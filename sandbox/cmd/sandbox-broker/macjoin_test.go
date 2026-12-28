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

// mac-join asks for a new code with the owner key and prints only the command.
func TestMacJoin(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	const command = "curl -q --noproxy '*' -fsSk --pinnedpubkey 'sha256//x=' https://192.0.2.20:8093/join.sh | bash -s -- 2222-3333"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("X-Broker-Page") != "1":
			w.WriteHeader(http.StatusUnauthorized)
		case r.Method == "POST" && r.URL.Path == "/api/macs/air/code":
			_, _ = w.Write([]byte(`{"name":"air","command":"` + command + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"There is no Mac here."}`))
		}
	}))
	defer srv.Close()
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ args, out, err string }{
		{"air", command + "\n", ""},
		{"mini", "", "HTTP 404: There is no Mac here."},
		{"", "", "usage"},
		{"air mini", "", "usage"},
	} {
		var out strings.Builder
		err := macJoin(context.Background(), append([]string{"--url", srv.URL, "--key-file", keyFile}, strings.Fields(c.args)...), &out)
		if out.String() != c.out || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%q: output %q, error %v", c.args, out.String(), err)
		}
	}
	// A 401 with no key file tells which file is missing.
	none := filepath.Join(t.TempDir(), "none")
	var out strings.Builder
	if err := macJoin(context.Background(), []string{"--url", srv.URL, "--key-file", none, "air"}, &out); err == nil || !strings.Contains(err.Error(), none) {
		t.Fatalf("%v", err)
	}
}
