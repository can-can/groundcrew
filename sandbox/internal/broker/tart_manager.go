package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// TartConfig holds the TartManager settings.
type TartConfig struct {
	StateDir string // one <keyID>.json for each VM: the key (for clean-up)
}

// TartManager has the build VM of one Mac, cloned from a base image. All jobs
// use the same VM (key.BuildVM). A VM of a different key can be there from an
// older broker: it is stopped, and deleted after buildIdleDelete. macOS allows
// 2 macOS VMs on a Mac and the CI runner uses one, so only one build VM runs
// at a time (the "place"). The VMs do macOS jobs
// only (jobs_vm.go).
type TartManager struct {
	gate VMGate
	cfg  TartConfig

	life sync.Mutex // one VM life-cycle operation at a time

	mu      sync.Mutex
	running string // VM that has the place ("" if none)
	active  int    // jobs in it
	last    time.Time
}

func NewTartManager(gate VMGate, cfg TartConfig) *TartManager {
	if cfg.StateDir == "" {
		cfg.StateDir = "/work/tart"
	}
	return &TartManager{gate: gate, cfg: cfg}
}

func vmName(keyID string) string { return "gc-" + keyID }

// Rebuild reads the VM list after a broker start: a running issue VM keeps
// the slot; if more than one runs, the others are stopped.
func (t *TartManager) Rebuild(ctx context.Context) error {
	vms, err := t.gate.List(ctx)
	if err != nil {
		return fmt.Errorf("list issue VMs: %w", err)
	}
	// It also runs when a host agent connects again: the VM in use stays on,
	// and the gate calls are outside the lock (the page reads under it).
	var stop []string
	t.mu.Lock()
	t.last = time.Now()
	for _, vm := range vms {
		switch {
		case !vm.Running || vm.Name == t.running:
		case t.running == "":
			t.running = vm.Name
		default:
			stop = append(stop, vm.Name)
		}
	}
	t.mu.Unlock()
	for _, name := range stop {
		if err := t.gate.Stop(ctx, name); err != nil {
			log.Printf("tart rebuild: stop %s: %v", name, err)
		}
	}
	return nil
}

// acquireWait takes the place for VM name. It returns the VM to stop first
// ("" if none). It waits while another VM has a job (wait 0: until ctx ends).
func (t *TartManager) acquireWait(ctx context.Context, name string, wait time.Duration) (string, error) {
	deadline := time.Now().Add(wait)
	for {
		t.mu.Lock()
		switch {
		case t.running == name || t.running == "":
			t.running = name
			t.active++
			t.mu.Unlock()
			return "", nil
		case t.active == 0:
			old := t.running
			t.running = name
			t.active++
			t.mu.Unlock()
			return old, nil
		}
		busy := t.running
		t.mu.Unlock()
		if wait > 0 && time.Now().After(deadline) {
			return "", fmt.Errorf("the issue VM place is in use by %s (only one issue VM can run)", busy)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (t *TartManager) release() {
	t.mu.Lock()
	t.active--
	t.last = time.Now()
	t.mu.Unlock()
}

// prepare makes VM name run and returns a connection into it.
func (t *TartManager) prepare(ctx context.Context, name, stopFirst string, k key.Key) (VMConn, error) {
	t.life.Lock()
	defer t.life.Unlock()
	if stopFirst != "" {
		if err := t.gate.Stop(ctx, stopFirst); err != nil {
			return nil, fmt.Errorf("stop idle VM %s: %w", stopFirst, err)
		}
	}
	vms, err := t.gate.List(ctx)
	if err != nil {
		return nil, err
	}
	exists := false
	for _, vm := range vms {
		if vm.Name == name {
			exists = true
		}
		// A VM that runs with no slot (for example after a failed switch)
		// would use the only place.
		if vm.Running && vm.Name != name {
			if err := t.gate.Stop(ctx, vm.Name); err != nil {
				return nil, fmt.Errorf("stop VM %s: %w", vm.Name, err)
			}
		}
	}
	if !exists {
		if err := t.gate.Create(ctx, name); err != nil {
			return nil, fmt.Errorf("create VM: %w", err)
		}
	}
	if err := t.saveKey(k); err != nil {
		return nil, fmt.Errorf("save VM key: %w", err)
	}
	if err := t.gate.Start(ctx, name); err != nil {
		return nil, fmt.Errorf("start VM: %w", err)
	}
	return t.connect(ctx, name)
}

// connect returns a connection into the VM that runs.
func (t *TartManager) connect(ctx context.Context, name string) (VMConn, error) {
	c, err := t.gate.Dial(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("connect to VM: %w", err)
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := c.Run(cctx, "true", nil); err != nil {
		c.Close()
		return nil, fmt.Errorf("the VM does not answer: %w", err)
	}
	return c, nil
}

func (t *TartManager) statePath(keyID string) string {
	return filepath.Join(t.cfg.StateDir, keyID+".json")
}

// saveKey writes the key of a VM (GC needs the issue ID) and sets the file
// time, which is the idle clock of the VM.
func (t *TartManager) saveKey(k key.Key) error {
	if err := os.MkdirAll(t.cfg.StateDir, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(k)
	return os.WriteFile(t.statePath(k.ID()), b, 0o600)
}

// TartGC stops the idle issue VM and deletes the VMs of closed tasks.
type TartGC struct {
	T         *TartManager
	Platforms *Platforms
	IdleStop  time.Duration
}

func (g *TartGC) Run(ctx context.Context, interval time.Duration) {
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tk.C:
			if err := g.Tick(ctx, now); err != nil {
				log.Printf("tart gc: %v", err)
			}
		}
	}
}

func (g *TartGC) Tick(ctx context.Context, now time.Time) error {
	t := g.T
	t.life.Lock()
	defer t.life.Unlock()

	// Stop the VM that has the slot when it is idle. The slot is set to a
	// reserved name during the stop, so no run can start in the VM.
	t.mu.Lock()
	idle := ""
	if t.running != "" && t.active == 0 && now.Sub(t.last) >= g.IdleStop {
		idle = t.running
	}
	t.mu.Unlock()
	if idle != "" {
		if err := t.gate.Stop(ctx, idle); err != nil {
			return fmt.Errorf("stop idle VM %s: %w", idle, err)
		}
		log.Printf("tart gc: stopped idle VM %s", idle)
		t.mu.Lock()
		if t.running == idle && t.active == 0 {
			t.running = ""
		}
		t.mu.Unlock()
	}

	vms, err := t.gate.List(ctx)
	var off *hostlink.ErrNotConnected
	if errors.As(err, &off) {
		return nil // the page shows the Mac as not connected; the next tick tries again
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, vm := range vms {
		keyID := vm.Name[len("gc-"):]
		t.mu.Lock()
		busy := t.running == vm.Name && t.active > 0
		t.mu.Unlock()
		if busy {
			continue
		}
		b, err := os.ReadFile(t.statePath(keyID))
		if err != nil {
			log.Printf("tart gc: VM %s has no key file; not deleted", vm.Name)
			continue
		}
		var k key.Key
		if json.Unmarshal(b, &k) != nil || k.ID() != keyID {
			log.Printf("tart gc: VM %s has a bad key file; not deleted", vm.Name)
			continue
		}
		del := false
		if p := g.Platforms.Of(k); p.Has(k.Kind, adapter.CapTaskState) {
			st, err := p.TaskState(ctx, k)
			if err != nil {
				errs = append(errs, fmt.Errorf("status of %s: %w", vm.Name, err))
				continue
			}
			del = st == adapter.TaskClosed
		} else if fi, err := os.Stat(t.statePath(keyID)); err == nil {
			limit := idleDelete
			if k.Kind == key.KindBuild {
				limit = buildIdleDelete
			}
			del = now.Sub(fi.ModTime()) >= limit
		}
		if !del {
			continue
		}
		t.mu.Lock()
		if t.running == vm.Name {
			if t.active > 0 {
				t.mu.Unlock()
				continue
			}
			t.running = ""
		}
		t.mu.Unlock()
		if err := t.gate.Delete(ctx, vm.Name); err != nil {
			errs = append(errs, fmt.Errorf("delete %s: %w", vm.Name, err))
			continue
		}
		_ = os.Remove(t.statePath(keyID))
		log.Printf("tart gc: deleted VM %s", vm.Name)
	}
	return errors.Join(errs...)
}
