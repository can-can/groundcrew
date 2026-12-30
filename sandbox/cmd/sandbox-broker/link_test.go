package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// portal-link sends the page header and prints only the URL (or QR with --qr-only).
func TestPortalLink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/link" || r.Header.Get("X-Broker-Page") != "1" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"qr_only":true`) {
			_, _ = w.Write([]byte(`{"url":"http://192.0.2.10:3200/#link=xyz","address":"http://192.0.2.10:3200","qr_text":"[QR]\n"}` + "\n"))
			return
		}
		_, _ = w.Write([]byte(`{"url":"http://page.test/#link=abc"}` + "\n"))
	}))
	defer srv.Close()

	var out strings.Builder
	if err := portalLink(context.Background(), []string{"--url", srv.URL}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "http://page.test/#link=abc\n" {
		t.Errorf("output %q", out.String())
	}

	out.Reset()
	if err := portalLink(context.Background(), []string{"--url", srv.URL, "--qr-only"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "[QR]\n") || !strings.Contains(out.String(), "http://192.0.2.10:3200\n") {
		t.Errorf("qr output %q", out.String())
	}
}

func TestPortalLinkRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	var out strings.Builder
	err := portalLink(context.Background(), []string{"--url", srv.URL}, &out)
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") || out.Len() != 0 {
		t.Fatalf("error %v, output %q", err, out.String())
	}
}
