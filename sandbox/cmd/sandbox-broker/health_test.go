package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/broker"
	"github.com/can-can/groundcrew/sandbox/internal/testaddr"
)

// The health command passes on the run API with no token, and fails when the
// broker gives no answer or a fault.
func TestHealth(t *testing.T) {
	srv := testaddr.Server(t, broker.NewServer(nil, "token").Handler())
	srv.Start()
	if err := health(context.Background(), []string{"--url", srv.URL}); err != nil {
		t.Fatalf("a broker that answers: %v", err)
	}
	// The other paths still need the token.
	resp, err := http.Post(srv.URL+"/v1/runs", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /v1/runs with no token: %d", resp.StatusCode)
	}
	srv.Close()
	if err := health(context.Background(), []string{"--url", srv.URL}); err == nil {
		t.Fatal("a broker that is stopped must fail")
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer bad.Close()
	if err := health(context.Background(), []string{"--url", bad.URL}); err == nil {
		t.Fatal("HTTP 500 must fail")
	}
}
