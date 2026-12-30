package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// mac-join asks for a new code and prints only the command.
func TestMacJoin(t *testing.T) {
	const command = "curl -q --noproxy '*' -fsSk --pinnedpubkey 'sha256//x=' https://192.0.2.20:8093/join.sh | bash -s -- 2222-3333"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("X-Broker-Page") != "1":
			w.WriteHeader(http.StatusForbidden)
		case r.Method == "POST" && r.URL.Path == "/api/macs/air/code":
			_, _ = w.Write([]byte(`{"name":"air","command":"` + command + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"There is no Mac here."}`))
		}
	}))
	defer srv.Close()
	for _, c := range []struct{ args, out, err string }{
		{"air", command + "\n", ""},
		{"mini", "", "HTTP 404: There is no Mac here."},
		{"", "", "usage"},
		{"air mini", "", "usage"},
	} {
		var out strings.Builder
		err := macJoin(context.Background(), append([]string{"--url", srv.URL}, strings.Fields(c.args)...), &out)
		if out.String() != c.out || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%q: output %q, error %v", c.args, out.String(), err)
		}
	}
}
