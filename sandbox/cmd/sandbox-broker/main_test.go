package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// I-3: the broker refreshes and syncs the logins at its start, not only
// after the first interval.
func TestLoginLoopPassAtStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var order []string
	done := make(chan struct{})
	go func() {
		loginLoop(ctx, time.Hour,
			func(context.Context) { order = append(order, "tick") },
			func() { order = append(order, "sync"); cancel() })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("no pass at start")
	}
	if strings.Join(order, ",") != "tick,sync" {
		t.Fatalf("order %v", order)
	}
}

// The broker manages the Grok and the Codex login by default.
func TestManagedLoginsDefault(t *testing.T) {
	got, err := parseManagedLogins(defaultManagedLogins)
	if err != nil || strings.Join(got, ",") != "grok,codex" {
		t.Fatalf("got %v, %v", got, err)
	}
}
