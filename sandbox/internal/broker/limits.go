package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// Wait and run again: when a program stops at a usage limit of the
// subscription, the broker does not start a new run of that program until the
// limit resets. The tasks that stopped wait, and run again after the reset. A
// task of the page (PageRuns) does not wait: it fails, and the person continues
// it.
// The broker does not move a task to a different program.

const (
	// limitDefaultBlock is the block when no reset time is known.
	limitDefaultBlock = 15 * time.Minute
	// limitProbeEvery is the shortest time between two usage reads of one
	// blocked program.
	limitProbeEvery = 15 * time.Minute
	// limitWakeDailyMax is the most wake-ups of one task in 24 hours.
	limitWakeDailyMax = 6
	limitTickEvery    = 30 * time.Second
)

// LimitBlock is one program that is at its limit.
type LimitBlock struct {
	Program string    `json:"program"`
	Reason  string    `json:"reason,omitempty"`
	Since   time.Time `json:"since"`
	Until   time.Time `json:"until"`
	// Guess says that the reset time is not known: Until is only the time when
	// the broker permits runs again.
	Guess bool `json:"guess,omitempty"`
}

// LimitWait is one task that waits for the reset of its program.
type LimitWait struct {
	KeyID   string    `json:"key_id"`
	Key     key.Key   `json:"key"`
	Program string    `json:"program"`
	Since   time.Time `json:"since"`
}

// LimitView is the state for the portal.
type LimitView struct {
	Blocks []LimitBlock `json:"blocks"`
	Waits  []LimitWait  `json:"waits"`
}

type limitState struct {
	Blocks map[string]LimitBlock  `json:"blocks"`
	Waits  map[string]LimitWait   `json:"waits"` // by key ID
	Wakes  map[string][]time.Time `json:"wakes"` // by key ID
}

// LimitUsage reads the usage of a program.
type LimitUsage interface {
	Last(prog string) *UsageView
	Refresh(ctx context.Context, prog string) *UsageView
}

// LimitService keeps the programs that are at their limit and the tasks that
// wait for them.
type LimitService struct {
	// File keeps the state through a broker restart ("" keeps no file).
	File string
	// Usage is optional. With it, a block ends early when the service says
	// that the limit is gone.
	Usage LimitUsage
	// Platforms is optional. When the platform of a waiting task can wake it,
	// the task gets a wake-up after the reset. Other callers ask again themselves.
	Platforms *Platforms
	Now       func() time.Time

	mu     sync.Mutex
	loaded bool
	st     limitState
	probed map[string]time.Time
	sent   map[string]string // key ID → the wake-up that has no ack yet
}

func (l *LimitService) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// load reads the state file once. Call it with l.mu held.
func (l *LimitService) load() {
	if l.loaded {
		return
	}
	l.loaded = true
	l.st = limitState{}
	if l.File != "" {
		if b, err := os.ReadFile(l.File); err == nil {
			if json.Unmarshal(b, &l.st) != nil {
				log.Printf("limits: the state file %s is not good JSON; the broker starts with no block", l.File)
				l.st = limitState{}
			}
		}
	}
	if l.st.Blocks == nil {
		l.st.Blocks = map[string]LimitBlock{}
	}
	if l.st.Waits == nil {
		l.st.Waits = map[string]LimitWait{}
	}
	if l.st.Wakes == nil {
		l.st.Wakes = map[string][]time.Time{}
	}
	l.probed, l.sent = map[string]time.Time{}, map[string]string{}
}

// save writes the state file. Call it with l.mu held.
func (l *LimitService) save() {
	if l.File == "" {
		return
	}
	b, err := json.MarshalIndent(l.st, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(l.File), 0o700); err != nil {
		log.Printf("limits: %v", err)
		return
	}
	tmp := l.File + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("limits: %v", err)
		return
	}
	if err := os.Rename(tmp, l.File); err != nil {
		log.Printf("limits: %v", err)
	}
}

// Blocked tells if prog is at its limit now.
func (l *LimitService) Blocked(prog string) (LimitBlock, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.load()
	b, ok := l.st.Blocks[prog]
	if !ok || !b.Until.After(l.now()) {
		return LimitBlock{}, false
	}
	return b, true
}

// usageReset gives the latest reset time of the windows of v that are full.
// If the service refuses work and no window is full, it gives the latest
// reset time of all windows.
func usageReset(v *UsageView) time.Time {
	var full, all time.Time
	if v == nil {
		return full
	}
	for _, w := range v.Windows {
		if w.Resets.After(all) {
			all = w.Resets
		}
		if w.UsedPercent >= 100 && w.Resets.After(full) {
			full = w.Resets
		}
	}
	if full.IsZero() && v.Limited {
		return all
	}
	return full
}

// usageNearlyFull is the used percent from which a block stays until its time: a service
// refuses work before the last part of a limit is used (Antigravity did it at 99.8).
const usageNearlyFull = 99

// usageFree tells if v says that the program can work again after a limit.
func usageFree(v *UsageView) bool {
	if v == nil || v.Error != "" || v.Limited {
		return false
	}
	for _, w := range v.Windows {
		if w.UsedPercent >= usageNearlyFull {
			return false
		}
	}
	return len(v.Windows) > 0
}

// Hit records that a run of k stopped at the limit of prog. resets is the
// reset time that the program gave (zero: not known). It returns the block. The
// task k waits for the reset.
func (l *LimitService) Hit(k key.Key, prog, reason string, resets time.Time) LimitBlock {
	return l.hit(k, prog, reason, resets, true)
}

// HitNoWait is Hit for a task that does not run again by itself: it does not
// wait.
func (l *LimitService) HitNoWait(k key.Key, prog, reason string, resets time.Time) LimitBlock {
	return l.hit(k, prog, reason, resets, false)
}

func (l *LimitService) hit(k key.Key, prog, reason string, resets time.Time, waits bool) LimitBlock {
	now := l.now()
	until := resets
	if !until.After(now) && l.Usage != nil {
		until = usageReset(l.Usage.Last(prog))
	}
	guess := !until.After(now)
	if guess {
		until = now.Add(limitDefaultBlock)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.load()
	b, ok := l.st.Blocks[prog]
	if !ok || !b.Until.After(now) {
		b = LimitBlock{Program: prog, Since: now}
	}
	if until.After(b.Until) {
		b.Until, b.Guess = until, guess
	}
	if reason != "" {
		b.Reason = reason
	}
	l.st.Blocks[prog] = b
	does := "does not wait"
	if waits {
		l.addWait(k, prog, now)
		does = "waits"
	}
	l.save()
	log.Printf("limits: %s is at its limit until %s (%s); key %s %s", prog, b.Until.UTC().Format(time.RFC3339), b.Reason, k.ID(), does)
	return b
}

// Wait records that the task k waits for prog (a run start was refused). It
// gives true when k waits already and gets a wake-up after the reset: then this
// run is not necessary.
func (l *LimitService) Wait(k key.Key, prog string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.load()
	if l.waits(k.ID()) {
		return l.wakes(k) && len(l.recentWakes(k.ID(), l.now())) < limitWakeDailyMax
	}
	l.addWait(k, prog, l.now())
	l.save()
	return false
}

// wakes tells if a wait of k can end with a wake-up.
func (l *LimitService) wakes(k key.Key) bool {
	return l.Platforms.Can(k, adapter.CapWake)
}

// recentWakes gives the wake-ups of the key id in the last 24 hours. Call it
// with l.mu held.
func (l *LimitService) recentWakes(id string, now time.Time) []time.Time {
	var kept []time.Time
	for _, t := range l.st.Wakes[id] {
		if t.After(now.Add(-24 * time.Hour)) {
			kept = append(kept, t)
		}
	}
	return kept
}

func (l *LimitService) addWait(k key.Key, prog string, now time.Time) {
	if k.Validate() == nil && !l.waits(k.ID()) {
		l.st.Waits[k.ID()] = LimitWait{KeyID: k.ID(), Key: k, Program: prog, Since: now}
	}
}

// waits tells if the key id waits for a reset that did not come yet. Call it with
// l.mu held.
func (l *LimitService) waits(id string) bool {
	w, ok := l.st.Waits[id]
	return ok && l.sent[id] != w.event()
}

// event is the ID of the wake-up of w.
func (w LimitWait) event() string {
	return wakeEventID(adapter.LimitReset, w.Key.ID(), w.Program, w.Since.UTC().Format(time.RFC3339Nano))
}

// Release ends the block of prog now and lets its tasks run again. The owner
// uses it from the portal ("Run now").
func (l *LimitService) Release(ctx context.Context, prog string) error {
	l.mu.Lock()
	l.load()
	if _, ok := l.st.Blocks[prog]; !ok {
		l.mu.Unlock()
		return fmt.Errorf("%s has no block", prog)
	}
	l.mu.Unlock()
	l.release(ctx, prog, "the owner ended the block")
	return nil
}

// release ends the block of prog and wakes the tasks that wait for it. A wait and the
// ended block stay in the file until the platform has the wake-up: so the next
// broker, also one of the old version after an update that went back, sends it again.
// Tick calls release again until then.
func (l *LimitService) release(ctx context.Context, prog, why string) {
	now := l.now()
	l.mu.Lock()
	l.load()
	b, ok := l.st.Blocks[prog]
	if !ok {
		l.mu.Unlock()
		return
	}
	if b.Until.After(now) {
		b.Until = now
		l.st.Blocks[prog] = b
	}
	delete(l.probed, prog)
	var wake []LimitWait
	for id, w := range l.st.Waits {
		if w.Program != prog {
			continue
		}
		if !l.wakes(w.Key) {
			delete(l.st.Waits, id)
			continue
		}
		if !l.waits(id) {
			continue // the wake-up has no ack yet
		}
		if kept := l.recentWakes(id, now); len(kept) >= limitWakeDailyMax {
			delete(l.st.Waits, id)
			l.st.Wakes[id] = kept
			log.Printf("limits: key %s had %d wake-ups in 24 hours; no more wake-up", id, len(kept))
			continue
		}
		l.sent[id] = w.event()
		wake = append(wake, w)
	}
	l.endBlock(prog)
	l.save()
	_, open := l.st.Blocks[prog]
	l.mu.Unlock()
	if len(wake) > 0 || !open {
		log.Printf("limits: %s can work again (%s); %d task(s) get a wake-up", prog, why, len(wake))
	}
	sort.Slice(wake, func(i, j int) bool { return wake[i].Since.Before(wake[j].Since) })
	for _, w := range wake {
		wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		ev := WakeEvent{
			ID:   w.event(),
			Type: adapter.LimitReset,
			Done: func() { l.awake(w) },
			Text: adapter.LimitWakeIntro + prog + " ended. The last run stopped at that limit. Look at the files in the work folder and at the git status, then continue this issue.",
		}
		err := l.Platforms.Of(w.Key).Wake(wctx, w.Key, ev)
		cancel()
		if err != nil {
			log.Printf("limits: the wake-up of key %s is tried again: %v", w.KeyID, err)
			l.mu.Lock()
			delete(l.sent, w.KeyID)
			l.mu.Unlock()
		}
	}
}

// awake takes w away: the platform has its wake-up. A wait that came after w stays.
func (l *LimitService) awake(w LimitWait) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.st.Wakes[w.KeyID] = append(l.recentWakes(w.KeyID, now), now)
	if l.st.Waits[w.KeyID].event() == w.event() {
		delete(l.st.Waits, w.KeyID)
		delete(l.sent, w.KeyID)
	}
	l.endBlock(w.Program)
	l.save()
}

// endBlock takes an ended block away when no task waits for it. Call it with l.mu held.
func (l *LimitService) endBlock(prog string) {
	if l.st.Blocks[prog].Until.After(l.now()) {
		return
	}
	for _, w := range l.st.Waits {
		if w.Program == prog {
			return
		}
	}
	delete(l.st.Blocks, prog)
}

// Tick ends the blocks whose time is over, and the blocks of the programs
// whose usage says that they can work again.
func (l *LimitService) Tick(ctx context.Context) {
	now := l.now()
	l.mu.Lock()
	l.load()
	var over, probe []string
	for prog, b := range l.st.Blocks {
		switch {
		case !b.Until.After(now):
			over = append(over, prog)
		case l.Usage != nil && b.Until.Sub(now) > limitDefaultBlock && now.Sub(l.probed[prog]) >= limitProbeEvery:
			l.probed[prog] = now
			probe = append(probe, prog)
		}
	}
	l.mu.Unlock()
	sort.Strings(over)
	sort.Strings(probe)
	for _, prog := range over {
		l.release(ctx, prog, "the reset time came")
	}
	for _, prog := range probe {
		if usageFree(l.Usage.Refresh(ctx, prog)) {
			l.release(ctx, prog, "the usage shows no limit")
		}
	}
}

// Run calls Tick until ctx ends.
func (l *LimitService) Run(ctx context.Context) {
	t := time.NewTicker(limitTickEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.Tick(ctx)
		}
	}
}

// View gives the state for the portal.
func (l *LimitService) View() *LimitView {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.load()
	v := &LimitView{Blocks: []LimitBlock{}, Waits: []LimitWait{}}
	now := l.now()
	for _, b := range l.st.Blocks {
		if b.Until.After(now) {
			v.Blocks = append(v.Blocks, b)
		}
	}
	for _, w := range l.st.Waits {
		v.Waits = append(v.Waits, w)
	}
	sort.Slice(v.Blocks, func(i, j int) bool { return v.Blocks[i].Program < v.Blocks[j].Program })
	sort.Slice(v.Waits, func(i, j int) bool { return v.Waits[i].Since.Before(v.Waits[j].Since) })
	return v
}
