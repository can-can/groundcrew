package multica

import (
	"context"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
)

// The daemon container waits for a change of the settings nearly always. The
// stop of the broker must not wait for that request.
func TestDaemonWaitEndsAtTheStop(t *testing.T) {
	stop := make(chan struct{})
	s := &Settings{Store: &filestore.Secrets{Dir: t.TempDir()}, File: t.TempDir() + "/multica.json", Stopping: stop}
	v, err := s.daemonWait(context.Background(), -1)
	must(t, err)
	done := make(chan daemonSettings, 1)
	go func() { w, _ := s.daemonWait(context.Background(), v.Generation); done <- w }()
	select {
	case <-done:
		t.Fatal("no wait")
	case <-time.After(50 * time.Millisecond):
	}
	close(stop)
	if w := wait(t, "answer", done); w.Generation != v.Generation {
		t.Fatalf("%+v, want %+v", w, v)
	}
}
