package multica

import (
	"context"
	"os"
	"path/filepath"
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

// The adapter stops while the clean-up is at work, for example because a port is not free.
// Run ends after the last write of the clean-up, not before it.
func TestPlatformRunEndsAfterTheCleanUp(t *testing.T) {
	file := filepath.Join(t.TempDir(), "skills.json")
	p := New(&Settings{}, "", file)
	works, goOn := make(chan struct{}), make(chan struct{})
	p.clean.Now = func() time.Time { // the clean-up asks for the time directly before it writes
		close(works)
		<-goOn
		return time.Now()
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	wait(t, "clean-up", works)
	cancel()
	select {
	case <-done:
		t.Error("Run ended, and the clean-up still works")
	case <-time.After(100 * time.Millisecond):
	}
	close(goOn)
	wait(t, "end of Run", done)
	if _, err := os.Stat(file); err != nil {
		t.Errorf("the clean-up did not write its file before the end of Run: %v", err)
	}
}
