package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/seal"
)

func TestSealBoxOfAnAdapter(t *testing.T) {
	SealAskPause, SealLookPause = 5*time.Millisecond, 5*time.Millisecond
	var status atomic.Int32
	var order atomic.Bool
	key := strings.Repeat("ab", 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/adapters/acme/key" || r.Header.Get("X-GC-Token") != "tok" {
			t.Errorf("request %s", r.URL.Path)
		}
		if s := int(status.Load()); s != 200 {
			http.Error(w, "no", s)
			return
		}
		_ = json.NewEncoder(w).Encode(SealKey{Key: key, Seal: order.Load()})
	}))
	t.Cleanup(srv.Close)
	c := &Client{URL: srv.URL, Platform: "acme", Token: func() (string, error) { return "tok", nil }}
	mark := filepath.Join(t.TempDir(), ".sealed")

	// An older broker, and a store that is locked before the move: the adapter works on
	// with plain files.
	for _, s := range []int32{404, 423, 500} {
		status.Store(s)
		b := &seal.Box{Mark: mark}
		if err := c.OpenBox(context.Background(), b); err != nil || b.On() {
			t.Fatalf("status %d: %v", s, err)
		}
	}

	// The move ends while the adapter runs. The first try to encrypt fails.
	status.Store(200)
	b := &seal.Box{Mark: mark}
	if err := c.OpenBox(context.Background(), b); err != nil || b.On() {
		t.Fatalf("before the order: %v", err)
	}
	tries := make(chan bool, 9)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.KeepBox(context.Background(), b, func() error {
			tries <- b.On()
			if len(tries) == 1 {
				return errors.New("the disk is full")
			}
			return nil
		})
	}()
	time.Sleep(30 * time.Millisecond)
	if len(tries) != 0 {
		t.Fatal("it encrypts with no order")
	}
	order.Store(true)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("KeepBox does not end")
	}
	if len(tries) != 2 || !<-tries {
		t.Fatalf("%d tries", len(tries))
	}

	// A start of the computer: the adapter waits until the store is open.
	status.Store(423)
	b = &seal.Box{Mark: mark}
	got := make(chan error, 1)
	go func() { got <- c.OpenBox(context.Background(), b) }()
	select {
	case err := <-got:
		t.Fatalf("it does not wait: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	status.Store(200)
	select {
	case err := <-got:
		if err != nil || !b.Ready() {
			t.Fatalf("after the unlock: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it waits for ever")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	status.Store(423)
	if err := c.OpenBox(ctx, &seal.Box{Mark: mark}); err == nil {
		t.Fatal("no error at the end of the program")
	}
}
