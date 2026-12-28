package broker

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/fakeexecd"
)

// The update script reads these numbers: with a run that is lost, it goes back
// to the old version.
func TestUpdateRunsCounts(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	started := func(n int) {
		t.Helper()
		eventually(t, fmt.Sprint(n, " programs"), func() bool { return b.server.UpdateRuns().Active == n })
		time.Sleep(200 * time.Millisecond) // their programs start
	}
	sigs := make(chan os.Signal, 1)
	done := b.run(strings.NewReader(""), sigs)
	started(1)
	id := b.post() // a second run, whose client goes away
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	started(2)
	if n := b.server.UpdateRuns(); n != (UpdateRuns{Active: 2}) {
		t.Fatalf("before the start: %+v", n)
	}
	b.kill()
	c.Close()
	b.set = func(s *Server) { s.RestoredLease = 3 * time.Second }
	b.start()
	eventually(t, "one run back", func() bool { return b.server.UpdateRuns() == UpdateRuns{Active: 2, Restored: 2, Back: 1} })
	eventually(t, "one run lost", func() bool { return b.server.UpdateRuns() == UpdateRuns{Active: 1, Restored: 2, Back: 1, Lost: 1} })
	b.cut() // a client that breaks and comes back does not count again
	time.Sleep(1500 * time.Millisecond)
	if n := b.server.UpdateRuns(); n.Back != 1 || n.Lost != 1 {
		t.Fatalf("%+v", n)
	}
	sigs <- syscall.SIGTERM
	wait(t, "end of the client", done)
}

// A run whose sandbox is gone is lost at the start.
func TestUpdateRunsSandboxGone(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	_, _, err := dialRaw(b, b.post(), "0")
	must(t, err)
	b.kill()
	b.fs.mu.Lock()
	b.fs.creates = nil
	b.fs.mu.Unlock()
	b.start()
	if n := b.server.UpdateRuns(); n != (UpdateRuns{Restored: 1, Lost: 1}) {
		t.Fatalf("%+v", n)
	}
}

// A run in a sandbox with an old execd ends with the broker, so the script
// waits for it.
func TestUpdateRunsOldSandbox(t *testing.T) {
	// The client sends the input when it is connected. A client that is cut
	// before that starts the run again, and this test is not about that.
	connected := make(chan struct{}, 1)
	b := newSite(t, func(p *fakeexecd.Proc) int {
		_, _ = p.Stdin.Read(make([]byte, 1))
		connected <- struct{}{}
		<-p.Killed
		return 0
	}, nil)
	b.ex.Old = true
	done := b.run(strings.NewReader("x"), nil)
	wait(t, "the client", connected)
	eventually(t, "the run", func() bool { return b.server.UpdateRuns() == UpdateRuns{Active: 1, Ending: 1} })
	b.cut()
	eventually(t, "the end", func() bool { return b.server.UpdateRuns() == UpdateRuns{} })
	wait(t, "end of the client", done)
}

func TestUpdateNote(t *testing.T) {
	u := &UpdateService{File: t.TempDir() + "/a/update.json", Runs: func() UpdateRuns { return UpdateRuns{} }}
	if v := u.View(); v.Note != nil {
		t.Fatalf("%+v", v.Note)
	}
	for _, bad := range []UpdateNote{{}, {Result: "x"}, {Agent: "x"}, {Result: "done", Runs: -1}} {
		if u.Set(bad) == nil {
			t.Fatalf("%+v is accepted", bad)
		}
	}
	must(t, u.Set(UpdateNote{Result: "done", Runs: 14, Version: "abc"}))
	must(t, u.Set(UpdateNote{Agent: "waiting"}))
	m, _ := newTestManager(t, &fakeSandboxes{})
	if n := (&Admin{M: m, Update: u}).State().Update; n == nil || n.Runs != 14 {
		t.Fatalf("the state of the page has the note %+v", n)
	}
	n := u.View().Note
	if n.Result != "done" || n.Runs != 14 || n.At.IsZero() || n.Agent != "waiting" || n.AgentAt.IsZero() {
		t.Fatalf("%+v", n)
	}
	must(t, u.Set(UpdateNote{Result: "returned", Runs: 14, Missing: 1, Reason: "token sk-ant-api03-" + strings.Repeat("a", 30)}))
	if n = u.View().Note; n.Result != "returned" || n.Missing != 1 || strings.Contains(n.Reason, "aaaa") || n.Agent != "waiting" {
		t.Fatalf("%+v", n)
	}
}
