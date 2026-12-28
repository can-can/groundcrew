package broker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/fakeexecd"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// drain reads all frames of a client.
func drain(c *ws.Conn) {
	for {
		if _, _, err := c.ReadMessage(); err != nil {
			return
		}
	}
}

func (b *brokerSite) setAddress(f func() error) {
	b.fs.mu.Lock()
	b.fs.address = f
	b.fs.mu.Unlock()
}

// A client connects again while its old connection is open. The end of the old
// connection must not start a lease for the new one.
func TestStream2LeaseIsNotForTheNextClient(t *testing.T) {
	b := newSite(t, untilSignal, func(s *Server) { s.Lease = 100 * time.Millisecond })
	id := b.post()
	for range 30 {
		c, _, err := dialRaw(b, id, "0")
		must(t, err)
		go drain(c)
	}
	b.server.mu.Lock()
	lr := b.server.live[id]
	b.server.mu.Unlock()
	lr.attach.Lock()
	b.server.startLease(lr, 50*time.Millisecond) // the end of an old connection
	lr.attach.Unlock()
	time.Sleep(300 * time.Millisecond)
	if n := b.server.UpdateRuns(); n.Active != 1 || len(b.ex.Session(t).Signals()) != 0 {
		t.Fatalf("a run with a client was stopped: %+v", n)
	}
}

// The owner stops a run while OpenSandbox starts again: the program stops.
func TestStream2StopWhileOpenSandboxIsAway(t *testing.T) {
	for _, restart := range []bool{false, true} {
		b := newSite(t, untilSignal, nil)
		id := b.post()
		c, _, err := dialRaw(b, id, "0")
		must(t, err)
		go drain(c)
		eventually(t, "start", b.ex.Started)
		if restart { // this broker never had an address of the sandbox
			b.kill()
			b.start()
		}
		var calls atomic.Int32
		b.setAddress(func() error {
			if calls.Add(1) < 3 {
				return errors.New("connection refused")
			}
			return nil
		})
		if !b.server.StopRun(id) {
			t.Fatal("StopRun: false")
		}
		wait(t, "end", b.exits)
		if s := fmt.Sprint(b.ex.Session(t).Signals()); s != "[SIGTERM]" {
			t.Fatalf("restart %v: signals %s", restart, s)
		}
	}
}

// The sandbox is deleted: the stop does not wait for it.
func TestStream2StopWithNoSandbox(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	id := b.post()
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	go drain(c)
	eventually(t, "start", b.ex.Started)
	b.setAddress(func() error { return &apiError{Status: 404} })
	start := time.Now()
	b.server.StopRun(id)
	wait(t, "end", b.exits)
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the stop took %s", d)
	}
}

// The owner stops a run while its client connects again.
func TestStream2StopDuringAConnect(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	id := b.post()
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	eventually(t, "start", b.ex.Started)
	c.Close()
	time.Sleep(100 * time.Millisecond)
	asked := make(chan bool, 1)
	b.setAddress(func() error {
		select {
		case asked <- true:
			time.Sleep(300 * time.Millisecond)
		default:
		}
		return nil
	})
	go func() {
		if c, _, err := dialRaw(b, id, "0"); err == nil {
			drain(c)
		}
	}()
	wait(t, "connect", asked)
	b.server.StopRun(id)
	wait(t, "end", b.exits)
	if s := fmt.Sprint(b.ex.Session(t).Signals()); s != "[SIGTERM]" {
		t.Fatalf("signals %s", s)
	}
}

// At the stop of the broker, a client that leaves does not end its run.
func TestStream2NoLeaseWhileTheBrokerStops(t *testing.T) {
	stop := make(chan struct{})
	b := newSite(t, untilSignal, func(s *Server) { s.Lease, s.Stopping = 200*time.Millisecond, stop })
	leaves := func(id string) {
		c, _, err := dialRaw(b, id, "0")
		must(t, err)
		eventually(t, "start", b.ex.Started)
		c.Close()
	}
	id := b.post()
	leaves(id)
	time.Sleep(50 * time.Millisecond)
	close(stop) // in the lease
	time.Sleep(400 * time.Millisecond)
	if n := b.server.UpdateRuns(); n.Active != 1 || len(b.exits) != 0 {
		t.Fatalf("%+v", n)
	}
	leaves(id) // no new lease
	time.Sleep(400 * time.Millisecond)
	if n := b.server.UpdateRuns(); n.Active != 1 || len(b.ex.Session(t).Signals()) != 0 {
		t.Fatalf("%+v", n)
	}
}

// These runs must not make a good update go back: the owner stopped the one, and
// the client of the other is dead.
func TestUpdateRunsThatNobodyExpects(t *testing.T) {
	b := newSite(t, func(p *fakeexecd.Proc) int { <-p.Killed; return 1 }, func(s *Server) { s.KillWait = time.Second })
	id := b.post()
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	eventually(t, "start", b.ex.Started)
	b.server.StopRun(id)
	c.Close()
	eventually(t, "the signal", func() bool { return len(b.ex.Session(t).Signals()) == 1 })
	b.kill()
	b.start()
	if n := b.server.UpdateRuns(); n.Restored != 0 || n.Lost != 0 {
		t.Fatalf("a run that stops: %+v", n)
	}
	wait(t, "end of the stop", b.exits) // the next broker completes it

	b = newSite(t, untilSignal, func(s *Server) { s.away = 50 * time.Millisecond })
	c, _, err = dialRaw(b, b.post(), "0")
	must(t, err)
	eventually(t, "start", b.ex.Started)
	c.Close()
	time.Sleep(300 * time.Millisecond)
	b.kill()
	b.set = func(s *Server) { s.RestoredLease = 300 * time.Millisecond }
	b.start()
	if n := b.server.UpdateRuns(); n.Restored != 0 || n.Active != 1 {
		t.Fatalf("a run with no client: %+v", n)
	}
	wait(t, "end of the lease", b.exits)
	if n := b.server.UpdateRuns(); n.Lost != 0 {
		t.Fatalf("%+v", n)
	}
}

// No client can reach a new version. After the return, the old version waits for
// the runs and counts them.
func TestUpdateRunsNoClientReachesTheNewVersion(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	id := b.post()
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	eventually(t, "start", b.ex.Started)
	b.kill()
	c.Close()
	b.set = func(s *Server) { s.away = 50 * time.Millisecond }
	b.start()
	time.Sleep(300 * time.Millisecond)
	b.kill()
	b.start()
	if n := b.server.UpdateRuns(); n != (UpdateRuns{Active: 1, Restored: 1}) {
		t.Fatalf("old version: %+v", n)
	}
	c, _, err = dialRaw(b, id, "0")
	must(t, err)
	go drain(c)
	eventually(t, "back", func() bool { return b.server.UpdateRuns() == UpdateRuns{Active: 1, Restored: 1, Back: 1} })
}

// A new version does not find the sandbox of a run. The old version starts again
// and has the run, and its client comes back.
func TestUpdateRunsOldVersionFindsTheRunAgain(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	id := b.post()
	c, _, err := dialRaw(b, id, "0")
	must(t, err)
	eventually(t, "start", b.ex.Started)
	b.kill()
	c.Close()
	b.fs.mu.Lock()
	all := b.fs.creates
	b.fs.creates = nil
	b.fs.mu.Unlock()
	b.start()
	if n := b.server.UpdateRuns(); n != (UpdateRuns{Restored: 1, Lost: 1}) {
		t.Fatalf("new version: %+v", n)
	}
	if !b.m.Continues(id) {
		t.Fatal("a task of the page does not wait for the run")
	}
	if _, r, err := dialRaw(b, id, "0"); err == nil || r.StatusCode != 502 {
		t.Fatalf("the client of the run must try again: %v %v", r, err)
	}
	b.kill()
	b.fs.mu.Lock()
	b.fs.creates = all
	b.fs.mu.Unlock()
	b.start()
	if n := b.server.UpdateRuns(); n != (UpdateRuns{Active: 1, Restored: 1}) {
		t.Fatalf("old version: %+v", n)
	}
	c, _, err = dialRaw(b, id, "0")
	must(t, err)
	go drain(c)
	eventually(t, "back", func() bool { return b.server.UpdateRuns().Back == 1 })

	// A sandbox that is really gone counts one time only.
	b.kill()
	b.fs.mu.Lock()
	b.fs.creates = nil
	b.fs.mu.Unlock()
	b.set = func(s *Server) { s.RestoredLease = 100 * time.Millisecond }
	b.start()
	time.Sleep(200 * time.Millisecond)
	if _, r, err := dialRaw(b, id, "0"); err == nil || r.StatusCode != 404 {
		t.Fatalf("after the wait: %v %v", r, err)
	}
	b.kill()
	b.start()
	if n := b.server.UpdateRuns(); n != (UpdateRuns{}) {
		t.Fatalf("the next start: %+v", n)
	}
}

// The list cannot be written (a full disk): the update must not start.
func TestUpdateRunsListNotWritten(t *testing.T) {
	b := newSite(t, untilSignal, nil)
	dir := filepath.Dir(b.file)
	must(t, os.RemoveAll(dir))
	must(t, os.WriteFile(dir, nil, 0o600)) // no write is good
	c, _, err := dialRaw(b, b.post(), "0")
	must(t, err)
	go drain(c)
	eventually(t, "start", b.ex.Started)
	if n := b.server.UpdateRuns(); n != (UpdateRuns{Active: 1, Ending: 1}) {
		t.Fatalf("%+v", n)
	}
	must(t, os.Remove(dir))
	if n := b.server.UpdateRuns(); n != (UpdateRuns{Active: 1}) {
		t.Fatalf("with room on the disk: %+v", n)
	}
	b.kill()
	b.start()
	if n := b.server.UpdateRuns(); n.Restored != 1 {
		t.Fatalf("%+v", n)
	}
}
