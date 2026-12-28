package broker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func shortRebuildWait(t *testing.T, wait, try time.Duration) {
	w, p, r := rebuildWait, rebuildPause, rebuildTry
	t.Cleanup(func() { rebuildWait, rebuildPause, rebuildTry = w, p, r })
	rebuildWait, rebuildPause, rebuildTry = wait, 5*time.Millisecond, try
}

func TestRebuildAtStart(t *testing.T) {
	const good = `{"items":[],"pagination":{"totalItems":0}}`
	for name, c := range map[string]struct {
		answer  func(n int32, w http.ResponseWriter, r *http.Request)
		tries   int32 // 0: more than one
		errText string
	}{
		"a good answer at once": {func(_ int32, w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, good) }, 1, ""},
		"no answer, then a good one": {func(n int32, w http.ResponseWriter, r *http.Request) {
			switch n {
			case 1:
				panic(http.ErrAbortHandler) // the connection ends
			case 2:
				<-r.Context().Done() // OpenSandbox hangs
			default:
				_, _ = io.WriteString(w, good)
			}
		}, 3, ""},
		"a wrong key":     {func(_ int32, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }, 1, "401"},
		"a fault":         {func(_ int32, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }, 1, "500"},
		"never an answer": {func(int32, http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, 0, "list sandboxes"},
	} {
		t.Run(name, func(t *testing.T) {
			shortRebuildWait(t, 500*time.Millisecond, 50*time.Millisecond)
			var n atomic.Int32
			box := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { c.answer(n.Add(1), w, r) }))
			defer box.Close()
			m := NewManager(NewClient(box.URL, "key"), Config{HomeRoot: t.TempDir()})
			start := time.Now()
			err := m.RebuildAtStart(context.Background())
			if (err == nil) != (c.errText == "") || err != nil && !strings.Contains(err.Error(), c.errText) {
				t.Fatalf("err=%v", err)
			}
			if got := n.Load(); c.tries != 0 && got != c.tries || c.tries == 0 && got < 2 {
				t.Fatalf("%d tries", got)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Fatalf("it took %s", d)
			}
		})
	}
}

// A stop of the broker ends the wait.
func TestRebuildAtStartStops(t *testing.T) {
	shortRebuildWait(t, time.Minute, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	m := NewManager(NewClient("http://127.0.0.1:1", "key"), Config{HomeRoot: t.TempDir()})
	start := time.Now()
	if err := m.RebuildAtStart(ctx); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("after %s: %v", time.Since(start), err)
	}
}
