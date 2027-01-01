package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

const (
	// DefaultIdleStop pauses a key sandbox with no run for this long.
	DefaultIdleStop = 30 * time.Minute
	// idleDelete removes a non-issue key with no run for this long.
	idleDelete = 24 * time.Hour
	// buildIdleDelete keeps a macOS build VM disk (warm DerivedData and
	// Simulators) across weekends while still stopping the VM after IdleStop.
	buildIdleDelete = 72 * time.Hour
)

// Rebuild fills the key table from List() metadata. Call it once at startup,
// before serving. Sandboxes without valid gc metadata are ignored (the
// broker never deletes them), and so are sandboxes of another broker
// instance (gc.instance). Of two primaries of one key the newest stays
// primary; the other becomes an extra.
func (m *Manager) Rebuild(ctx context.Context) error {
	list, err := m.sb.List(ctx)
	if err != nil {
		return fmt.Errorf("list sandboxes: %w", err)
	}
	type found struct {
		sb      *sandbox
		created time.Time
	}
	byKey := map[string][]found{}
	keys := map[string]key.Key{}
	anyInstance := map[string]bool{} // key IDs with a sandbox of any instance, any state
	for _, si := range list {
		if id := si.Metadata[MetaKey]; id != "" {
			anyInstance[id] = true
		}
	}
	for _, si := range list {
		if si.Metadata[MetaInstance] != m.cfg.Instance {
			continue // another broker instance owns it
		}
		k, sb, ok := parseSandbox(si)
		if !ok {
			continue
		}
		id := k.ID()
		keys[id] = k
		byKey[id] = append(byKey[id], found{sb, si.CreatedAt})
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, fs := range byKey {
		sort.SliceStable(fs, func(i, j int) bool {
			if !fs[i].created.Equal(fs[j].created) {
				return fs[i].created.After(fs[j].created)
			}
			return fs[i].sb.id > fs[j].sb.id
		})
		ks := m.keys[id]
		if ks == nil {
			ks = &keyState{}
			m.keys[id] = ks
		}
		ks.mu.Lock()
		ks.key, ks.last = keys[id], now
		for _, f := range fs {
			switch {
			case f.sb.extra:
				ks.extras = append(ks.extras, f.sb)
			case ks.primary == nil:
				ks.primary = f.sb
			default:
				f.sb.extra = true
				ks.extras = append(ks.extras, f.sb)
			}
		}
		ks.mu.Unlock()
	}
	// Homes whose sandboxes are all gone: GC deleted the sandboxes, then the
	// home removal failed and the broker restarted. GC removes them (with
	// removeTree). A home is pending only if it has the pending marker and NO
	// sandbox of ANY instance has its key ID: another broker (smoke) may own it.
	ents, err := os.ReadDir(m.cfg.HomeRoot)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("rebuild: read %s: %v (pending homes not restored)", m.cfg.HomeRoot, err)
	}
	for _, e := range ents {
		id := e.Name()
		if !e.IsDir() || !keyIDRe.MatchString(id) || anyInstance[id] || m.keys[id] != nil {
			continue
		}
		// Without the marker, GC did not start to delete this home. It may be
		// a home that was copied here. Keep it.
		if st, err := os.Lstat(filepath.Join(m.cfg.HomeRoot, id, homePendingMarker)); err != nil || !st.Mode().IsRegular() {
			continue
		}
		m.keys[id] = &keyState{homePending: true, last: now}
		log.Printf("rebuild: home of key %s has no sandbox; GC removes it", id)
	}
	return nil
}

func parseSandbox(si SandboxInfo) (key.Key, *sandbox, bool) {
	var k key.Key
	kj, ok := GetMeta(si.Metadata, MetaKeyJSON)
	if !ok || json.Unmarshal(kj, &k) != nil || k.ValidateStored() != nil || si.Metadata[MetaKey] != k.ID() {
		return k, nil, false
	}
	mj, ok := GetMeta(si.Metadata, MetaMounts)
	var mounts []Mount
	if !ok || json.Unmarshal(mj, &mounts) != nil {
		return k, nil, false
	}
	switch si.State {
	case "Terminating", "Terminated", "Failed":
		return k, nil, false
	}
	_, control, _ := strings.Cut(si.Metadata[MetaExecdNonce], "-")
	return k, &sandbox{id: si.ID, control: control, mounts: mounts, extra: si.Metadata[MetaExtra] == "true", paused: si.State == "Paused", dirty: si.State != "Paused", spec: si.Metadata[MetaSpec]}, true
}

var keyIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

// removeHome deletes <HomeRoot>/<keyID>. It refuses a keyID that is not 16
// lowercase hex and anything that is not a real directory (never follows a symlink).
func (m *Manager) removeHome(keyID string) error {
	if !keyIDRe.MatchString(keyID) {
		return fmt.Errorf("refusing to remove home of invalid key ID %q", keyID)
	}
	home := filepath.Join(m.cfg.HomeRoot, keyID)
	st, err := os.Lstat(home)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("refusing to remove %s: not a real directory", home)
	}
	return removeTree(home)
}

// homePendingMarker is a file in a key home. GC writes it before it deletes
// the sandboxes of the key. Rebuild removes a home with no sandbox only if
// the file exists.
const homePendingMarker = ".gc-home-pending"

// setHomePending writes (on) or removes (off) the pending marker of a home.
// A missing home or a missing marker is not an error.
func (m *Manager) setHomePending(keyID string, on bool) error {
	if !keyIDRe.MatchString(keyID) {
		return fmt.Errorf("invalid key ID %q", keyID)
	}
	home := filepath.Join(m.cfg.HomeRoot, keyID)
	st, err := os.Lstat(home)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a real directory", home)
	}
	marker := filepath.Join(home, homePendingMarker)
	if !on {
		if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	// The sandbox can write the home, so the marker may be a planted symlink.
	// Remove anything that is not a regular file, and never follow a link.
	if st, err := os.Lstat(marker); err == nil && !st.Mode().IsRegular() {
		if err := os.Remove(marker); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

// removeTree removes dir like os.RemoveAll, also when the tree has
// read-only directories (`go mod download` makes 0555 dirs, and the broker
// is not root). It first adds u+rwx to every real directory in the tree.
// WalkDir calls fn for a dir before it reads the dir, so a dir without r or
// x is fixed before it is read. WalkDir does not follow symlinks, so a link
// to a dir outside the tree is not changed.
func removeTree(dir string) error {
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.IsDir() { // false for a symlink (Lstat type)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if perm := info.Mode().Perm(); perm&0o700 != 0o700 {
			return os.Chmod(p, perm|0o700)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// GC pauses idle sandboxes and deletes the sandboxes and home of finished keys.
type GC struct {
	M *Manager
	// Platforms tells whether the task of a key is open or closed. When a
	// platform is off, its sandboxes are deleted by idle time, but the time
	// before it went off does not count (Platform.OffSince).
	Platforms *Platforms
	IdleStop  time.Duration
}

func NewGC(m *Manager, platforms *Platforms, idleStop time.Duration) *GC {
	if idleStop <= 0 {
		idleStop = DefaultIdleStop
	}
	return &GC{M: m, Platforms: platforms, IdleStop: idleStop}
}

// Run ticks every interval until ctx ends.
func (g *GC) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if err := g.Tick(ctx, now); err != nil {
				log.Printf("gc: %v", err)
			}
		}
	}
}

type keySnapshot struct {
	homePending bool
	key         key.Key
	last        time.Time
	active      int
	hasSbs      bool
	mounts      []Mount
}

// Tick runs one clean-up pass. A failure on one key does not stop the others.
func (g *GC) Tick(ctx context.Context, now time.Time) error {
	g.M.mu.Lock()
	ids := make([]string, 0, len(g.M.keys))
	for id := range g.M.keys {
		ids = append(ids, id)
	}
	g.M.mu.Unlock()
	sort.Strings(ids)
	errs := []error{g.M.sweepWork(now)}
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := g.tickKey(ctx, id, now); err != nil {
			log.Printf("gc: key %s: %v", id, err)
			errs = append(errs, fmt.Errorf("key %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

func (g *GC) snapshot(ks *keyState) keySnapshot {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	s := keySnapshot{key: ks.key, last: ks.last, active: ks.active, homePending: ks.homePending}
	if ks.primary != nil {
		s.hasSbs = true
		s.mounts = append(s.mounts, ks.primary.mounts...)
	}
	for _, e := range ks.extras {
		s.hasSbs = true
		s.mounts = append(s.mounts, e.mounts...)
	}
	return s
}

func (g *GC) tickKey(ctx context.Context, id string, now time.Time) error {
	m := g.M
	m.mu.Lock()
	ks := m.keys[id]
	m.mu.Unlock()
	if ks == nil {
		return nil
	}
	if err := g.deleteIdleExtras(ctx, ks); err != nil {
		return err
	}
	m.cleanDirty(ks)
	if err := m.dropOldControl(ctx, ks); err != nil {
		return err
	}
	s := g.snapshot(ks)
	if s.active > 0 {
		return nil
	}
	if !s.hasSbs {
		if s.homePending {
			return g.retryHome(ks, id)
		}
		return nil
	}
	idle := now.Sub(s.last)
	gone, err := g.envRootGone(s.mounts)
	if err != nil {
		log.Printf("gc: key %s: env root check failed; skipping", id)
		return nil
	}
	del := gone
	if !del {
		p := g.Platforms.Of(s.key)
		switch {
		case !p.Has(s.key.Kind, adapter.CapTaskState):
			del = idle >= idleDelete
		case p.On():
			// With no known status, nobody knows if the task is open. Then
			// nothing is deleted, but an idle sandbox is paused below.
			st, err := p.TaskState(ctx, s.key)
			if err != nil {
				log.Printf("gc: key %s: task state failed; no delete", id)
				break
			}
			switch st {
			case adapter.TaskClosed:
				del = true
			case adapter.TaskOpen:
			default:
				log.Printf("gc: key %s: unknown task state; no delete", id)
			}
		default:
			off, ok := p.OffSince()
			del = ok && idle >= idleDelete && now.Sub(off) >= idleDelete
		}
	}
	switch {
	case del:
		return g.deleteKey(ctx, ks, id)
	case idle >= g.IdleStop:
		return g.pauseKey(ctx, ks)
	}
	return nil
}

// envRootGone reports whether ALL recorded env roots under <WorkRoot>/ws are
// gone (Lstat ENOENT each). An adapter can remove old task folders while the
// task is open, so one gone root is not enough. It returns an error (skip
// the key) when <WorkRoot>/ws or the parent <WorkRoot>/ws/<a> of a root is not
// a real directory (volume not mounted), or on any Lstat error other than ENOENT.
func (g *GC) envRootGone(mounts []Mount) (bool, error) {
	wsDir := filepath.Join(g.M.cfg.WorkRoot, "ws")
	prefix := wsDir + string(filepath.Separator)
	n := 0
	allGone := true
	checkedWs := false
	for _, mt := range mounts {
		p := filepath.Clean(mt.MountPath)
		if !strings.HasPrefix(p, prefix) {
			continue
		}
		n++
		if !checkedWs {
			if err := realDir(wsDir); err != nil {
				return false, err
			}
			checkedWs = true
		}
		if err := realDir(filepath.Dir(p)); err != nil {
			return false, err
		}
		_, err := os.Lstat(p)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return false, err
		default:
			allGone = false
		}
	}
	return n > 0 && allGone, nil
}

// realDir requires p to be a real directory (not a symlink).
func realDir(p string) error {
	st, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a real directory", p)
	}
	return nil
}

// deleteIdleExtras deletes extra sandboxes with no run (under ks.mu).
func (g *GC) deleteIdleExtras(ctx context.Context, ks *keyState) error {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	var errs []error
	kept := ks.extras[:0:0]
	for _, e := range ks.extras {
		if e.active > 0 {
			kept = append(kept, e)
			continue
		}
		if err := g.M.deleteSandbox(ctx, e.id); err != nil {
			errs = append(errs, fmt.Errorf("delete extra sandbox %s: %w", e.id, err))
			kept = append(kept, e)
		}
	}
	ks.extras = kept
	return errors.Join(errs...)
}

// deleteKey deletes all sandboxes of the key, then its home dir. It re-checks
// that no run is active under ks.mu, so it cannot race a starting run.
func (g *GC) deleteKey(ctx context.Context, ks *keyState, id string) error {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	if ks.active > 0 {
		return nil
	}
	// Write the marker before the first delete. After a restart, Rebuild
	// deletes a home with no sandbox only if it has the marker.
	// A failed write does not stop the delete: with no marker, a restart
	// keeps the home, which is the safe direction.
	if err := g.M.setHomePending(id, true); err != nil {
		log.Printf("gc: key %s: write pending marker: %v", id, err)
	}
	if ks.primary != nil {
		if err := g.M.deleteSandbox(ctx, ks.primary.id); err != nil {
			return fmt.Errorf("delete sandbox %s: %w", ks.primary.id, err)
		}
		ks.primary = nil
	}
	kept := ks.extras[:0:0]
	var errs []error
	for _, e := range ks.extras {
		if err := g.M.deleteSandbox(ctx, e.id); err != nil {
			errs = append(errs, fmt.Errorf("delete sandbox %s: %w", e.id, err))
			kept = append(kept, e)
		}
	}
	ks.extras = kept
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	ks.homePending = true
	if err := g.M.removeHome(id); err != nil {
		return fmt.Errorf("remove home (will retry): %w", err)
	}
	ks.homePending = false
	log.Printf("gc: deleted sandboxes and home of key %s", id)
	return nil
}

// retryHome removes the home of a key whose sandboxes GC already deleted.
func (g *GC) retryHome(ks *keyState, id string) error {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	if ks.active > 0 || ks.primary != nil || len(ks.extras) > 0 || !ks.homePending {
		return nil
	}
	if err := g.M.removeHome(id); err != nil {
		return fmt.Errorf("remove home (will retry): %w", err)
	}
	ks.homePending = false
	return nil
}

func (g *GC) pauseKey(ctx context.Context, ks *keyState) error {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	if ks.active > 0 || ks.primary == nil || ks.primary.paused || ks.primary.gone {
		return nil
	}
	if ks.primary.dirty {
		// A paused sandbox keeps its memory. This one can have a login there, and the
		// broker cannot remove it. The next run makes a new sandbox.
		if err := g.M.deleteSandbox(ctx, ks.primary.id); err != nil {
			return fmt.Errorf("delete sandbox %s: %w", ks.primary.id, err)
		}
		log.Printf("gc: deleted the sandbox %s, because its memory was not cleaned", ks.primary.id)
		ks.primary.gone = true
		return nil
	}
	if err := g.M.sb.Pause(ctx, ks.primary.id); err != nil {
		return fmt.Errorf("pause sandbox %s: %w", ks.primary.id, err)
	}
	ks.primary.paused = true
	return nil
}
