package broker

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// MacService has the Macs of the broker while it runs: first the Macs of .env,
// in their order, then the Macs of the store. It keeps the pool, the tokens of
// the host link and the clean-up of the build VMs equal to the store, so a
// change needs no broker start.
//
// A Mac can be in .env and in the store. Then a saved value wins, a value that
// is not saved comes from .env, and the token of .env stays good.
type MacService struct {
	// Env are the Macs of .env. Their tokens are in Link.Tokens.
	Env []MacSettings
	// EnvAgents are the agents of .env that can send jobs, by name or ID.
	EnvAgents []string
	// Default has the CPU, memory and disk of a build VM with no other value.
	Default MacSettings
	Store   *MacStore
	Pool    *TartPool
	Link    *hostlink.Server
	// StateDir has the state folder of each Mac, <StateDir>/<name>. The first
	// Mac of .env uses StateDir itself.
	StateDir string
	// Platforms, IdleStop and CleanEvery are for the clean-up of the build VMs.
	Platforms  *Platforms
	IdleStop   time.Duration
	CleanEvery time.Duration
	// Changed runs after each change of the list of the Macs or of the values of
	// a Mac (nil: off). It must not wait for a long time.
	Changed func()

	ctx context.Context // of Start

	mu    sync.Mutex          // one change at a time
	clean map[string]macClean // for each Mac of the pool
}

type macClean struct {
	gc   *TartGC
	stop context.CancelFunc
}

// Start puts all Macs in the pool. Call it one time, before the host agents
// connect and before JobService.Restore. The clean-up ends with ctx.
func (s *MacService) Start(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx, s.clean = ctx, map[string]macClean{}
	s.Link.OnConnect, s.Link.OnNewToken = s.connected, s.newTokenUsed
	for i, m := range s.Env {
		state := filepath.Join(s.StateDir, m.Name)
		if i == 0 {
			state = s.StateDir
		}
		s.add(m.Name, state)
	}
	for _, m := range s.Store.List() {
		s.apply(m)
	}
}

// env gives the values of a Mac of .env (false: it is not there).
func (s *MacService) env(name string) (MacSettings, bool) {
	i := slices.IndexFunc(s.Env, func(m MacSettings) bool { return m.Name == name })
	if i < 0 {
		return MacSettings{}, false
	}
	return s.Env[i], true
}

// settings gives the size of a build VM and the limits of a Mac as they are now.
func (s *MacService) settings(name string) MacSettings {
	saved, _ := s.Store.get(name)
	base := s.base(name)
	return MacSettings{
		Name:     name,
		OS:       saved.OS,
		CPU:      cmp.Or(saved.CPU, base.CPU),
		MemoryMB: cmp.Or(saved.MemoryMB, base.MemoryMB),
		DiskGB:   cmp.Or(saved.DiskGB, base.DiskGB),
		Jobs:     cmp.Or(saved.Jobs, base.Jobs),
		Plans:    cmp.Or(saved.Plans, base.Plans),
		Lanes:    cmp.Or(saved.Lanes, base.Lanes),
	}
}

// base gives the same with no saved value: the values of .env, or the defaults.
func (s *MacService) base(name string) MacSettings {
	env, _ := s.env(name)
	return MacSettings{
		Name:     name,
		CPU:      cmp.Or(env.CPU, s.Default.CPU),
		MemoryMB: cmp.Or(env.MemoryMB, s.Default.MemoryMB),
		DiskGB:   cmp.Or(env.DiskGB, s.Default.DiskGB),
		Jobs:     env.Jobs,
		Plans:    env.Plans,
		Lanes:    env.Lanes,
	}
}

// add puts a new Mac in the pool. s.mu is held.
func (s *MacService) add(name, state string) {
	gate := &AgentGate{Link: s.Link, Host: name, Size: func() (cpu, memoryMB, diskGB int) {
		v := s.settings(name)
		return v.CPU, v.MemoryMB, v.DiskGB
	}}
	tm := NewTartManager(gate, TartConfig{StateDir: state})
	ctx, stop := context.WithCancel(s.ctx)
	gc := &TartGC{T: tm, Platforms: s.Platforms, IdleStop: s.IdleStop}
	go gc.Run(ctx, s.CleanEvery)
	s.clean[name] = macClean{gc, stop}
	v := s.settings(name)
	s.Pool.AddHost(TartHost{Name: name, OS: v.OS, M: tm, Online: gate.Online, Jobs: v.Jobs, Plans: v.Plans, Lanes: v.Lanes})
	if v.OS == osLinux {
		log.Printf("Linux machine %s: %d job(s) at the same time; state %s", name, max(v.Jobs, 1), state)
		return
	}
	log.Printf("Mac %s: VM memory %d MB, disk of a new VM %d GB (0: as the base image), at the same time in a VM: %d jobs, or %d test plans with %d device(s) each; state %s", name, v.MemoryMB, v.DiskGB, max(v.Jobs, 1), max(v.Plans, 1), max(v.Lanes, 1), state)
}

// apply makes the values of a Mac of the store good. s.mu is held.
func (s *MacService) apply(m MacSettings) {
	if _, there := s.clean[m.Name]; there {
		s.applyLimits(m.Name)
	} else {
		s.add(m.Name, filepath.Join(s.StateDir, m.Name))
	}
	// After the pool: a host agent that connects at once finds its Mac there.
	s.applyTokens(m)
}

func (s *MacService) applyTokens(m MacSettings) {
	if m.TokenSHA256 != "" {
		s.Link.SetToken(m.Name, m.TokenSHA256)
	}
	if m.NextTokenSHA256 != "" {
		s.Link.SetNextToken(m.Name, m.NextTokenSHA256, m.NextTokenEnd)
	}
}

func (s *MacService) applyLimits(name string) {
	v := s.settings(name)
	s.Pool.SetLimits(name, v.Jobs, v.Plans, v.Lanes)
}

func (s *MacService) changed() {
	if s.Changed != nil {
		s.Changed()
	}
}

// Put saves a Mac (MacStore.Put) and makes the change good at once. No job
// stops: a new limit is for the next jobs, and a new size is for the next new
// build VM.
func (s *MacService) Put(m MacSettings) error {
	defer s.changed() // after the unlock
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.put(m)
}

// put is Put with s.mu held.
func (s *MacService) put(m MacSettings) error {
	if err := s.Store.Put(m); err != nil {
		return err
	}
	s.apply(m)
	return nil
}

// Add is Put for a name that is not in the store. The error is errBusy when it is
// there.
func (s *MacService) Add(m MacSettings) error {
	defer s.changed()
	s.mu.Lock()
	defer s.mu.Unlock()
	_, there := s.Store.get(m.Name)
	if _, env := s.env(m.Name); env && m.OS != "" {
		there = true // the name of a Mac
	}
	if there {
		return errBusy(m.Name + " is in the list already. Make a new code for it, or use a different name.")
	}
	return s.put(m)
}

// Change is Put for a Mac of the store or of .env. The error is errNoMac for a
// different name, so a late change does not bring a removed Mac back.
func (s *MacService) Change(m MacSettings) error {
	defer s.changed()
	s.mu.Lock()
	defer s.mu.Unlock()
	was, saved := s.Store.get(m.Name)
	_, env := s.env(m.Name)
	switch {
	case !saved && !env:
		return errNoMac(m.Name)
	case !env && len(m.Agents) == 0:
		return errNoAgent(was.OS)
	}
	return s.put(m)
}

// SetAddress saves the address of the broker as this Mac sees it.
func (s *MacService) SetAddress(name, address string) error {
	_, err := s.Store.update(name, func(m *MacSettings) { m.Address = address })
	return err
}

// nextTokenLife is how long a Mac that joins again can use its new token for
// the first time. The Mac has only that token, and it can sleep or wait for the
// answer to the Local Network question.
const nextTokenLife = 24 * time.Hour

// Join makes the token of a Mac of the store, and keeps only its SHA-256. The
// first token of a Mac is good at once. For a Mac that has one, the old token
// stays good until a host agent connects with the new one (newTokenUsed): an
// install that fails does not cut a Mac that works.
func (s *MacService) Join(name string) (token string, err error) {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // it never gives an error
	token = hex.EncodeToString(b)
	sum := hostlink.TokenHash(token)
	hash := hex.EncodeToString(sum[:])
	first := false
	defer func() {
		if first && err == nil {
			s.changed() // after the unlock: the Mac counts now (Capacity)
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.Store.update(name, func(m *MacSettings) {
		if m.TokenSHA256 == "" {
			m.TokenSHA256, first = hash, true
		} else {
			m.NextTokenSHA256, m.NextTokenEnd = hash, time.Now().Add(nextTokenLife).UTC()
		}
	})
	if err != nil {
		return "", err
	}
	s.applyTokens(m)
	return token, nil
}

// newTokenUsed makes the new token of a Mac its only token of the store: a host
// agent connects with it for the first time.
func (s *MacService) newTokenUsed(name, hash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.Store.get(name); !ok || m.NextTokenSHA256 != hash {
		return // the Mac was removed, or a later join made a different token
	}
	_, err := s.Store.update(name, func(m *MacSettings) {
		m.TokenSHA256, m.NextTokenSHA256, m.NextTokenEnd = hash, "", time.Time{}
	})
	if err != nil {
		log.Printf("Mac %s: its new token is good only until the broker starts again: %v", name, err)
	}
	s.Link.SetToken(name, hash)
	log.Printf("Mac %s: the host agent uses its new token; the old one ended", name)
}

// CanConnect reports if a Mac has a token: one of .env, or one that joined.
func (s *MacService) CanConnect() bool {
	return len(s.Env) > 0 || slices.ContainsFunc(s.Store.List(), func(m MacSettings) bool { return m.TokenSHA256 != "" })
}

// Remove takes a Mac out of the store and ends the connection of its host
// agent. The error is errBusy when a job runs on it, and errNone when there is
// no such Mac. A Mac that is also in .env stays, with the values of .env.
func (s *MacService) Remove(name string) error {
	defer s.changed()
	s.mu.Lock()
	defer s.mu.Unlock()
	saved, ok := s.Store.get(name)
	if _, env := s.env(name); env {
		if !ok {
			return errBadInput("the Mac " + name + " comes from GC_MACOS_HOSTS in .env: remove it there (docs/macos.md)")
		}
		// Its host agent can use the token that ends here.
		if saved.TokenSHA256 != "" && s.Pool.busy(name) {
			return errMacBusy(name)
		}
		if err := s.Store.Remove(name); err != nil {
			return err
		}
		s.applyLimits(name)
		s.Link.RemoveToken(name)
		return nil
	}
	if !ok {
		return errNone
	}
	host := s.Pool.byName(name)
	// The pool first: from then on, no job can start on the Mac.
	if err := s.Pool.RemoveHost(name); err != nil {
		return err
	}
	if err := s.Store.Remove(name); err != nil {
		s.Pool.AddHost(host)
		return err
	}
	s.clean[name].stop()
	delete(s.clean, name)
	s.Link.RemoveToken(name)
	log.Printf("Mac %s: removed", name)
	return nil
}

// connected reads the build VMs of a Mac when its host agent connects: after a
// start of the broker, and after each break.
func (s *MacService) connected(name string) {
	h := s.Pool.byName(name)
	if h.M == nil {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Minute)
	defer cancel()
	if err := h.M.Rebuild(ctx); err != nil {
		log.Printf("Mac %s: %v", name, err)
	}
}

// CleanUp does the clean-up of the build VMs of all Macs now.
func (s *MacService) CleanUp(ctx context.Context, now time.Time) error {
	s.mu.Lock()
	var gcs []*TartGC
	for _, h := range s.Pool.Macs() {
		gcs = append(gcs, s.clean[h.Name].gc)
	}
	s.mu.Unlock()
	var errs []error
	for _, gc := range gcs {
		errs = append(errs, gc.Tick(ctx, now))
	}
	return errors.Join(errs...)
}

// CanSendJobs reports if the agent of a run can send macOS jobs: it is one of
// the agents of .env, or a Mac of the store has it. A run asks at its start,
// so a change is good for the next run.
func (s *MacService) CanSendJobs(req wire.RunRequest) bool {
	return AgentSet(s.JobAgents())(req)
}

// JobAgents gives the agents that can send macOS jobs: first those of .env, then
// those of the Macs of the store.
func (s *MacService) JobAgents() []string {
	return eachAgent(append([][]string{s.EnvAgents}, s.agentsOf("")...)...)
}

// CanSendLinuxJobs and LinuxJobAgents are the same for Linux jobs. The agents of
// .env are only for the Macs.
func (s *MacService) CanSendLinuxJobs(req wire.RunRequest) bool {
	return AgentSet(s.LinuxJobAgents())(req)
}

func (s *MacService) LinuxJobAgents() []string { return eachAgent(s.agentsOf(osLinux)...) }

// agentsOf gives the agents of each computer of the store with this system.
func (s *MacService) agentsOf(system string) [][]string {
	var lists [][]string
	for _, m := range s.Store.List() {
		if m.OS == system {
			lists = append(lists, m.Agents)
		}
	}
	return lists
}

// LinuxCapacity gives the number of Linux machines that joined, and the number of
// jobs that can run on them at the same time.
func (s *MacService) LinuxCapacity() (machines, jobs int) {
	for _, m := range s.Store.List() {
		if m.OS == osLinux && m.TokenSHA256 != "" {
			machines++
			jobs += max(m.Jobs, 1)
		}
	}
	return machines, jobs
}

// eachAgent gives the agents of all lists, each one one time.
func eachAgent(lists ...[]string) []string {
	var out []string
	seen := map[string]bool{"": true}
	for _, a := range slices.Concat(lists...) {
		if n := nameRef(splitAgent(a)); !seen[n] {
			seen[n] = true
			out = append(out, strings.TrimSpace(a))
		}
	}
	return out
}

// Capacity gives the number of Macs, the number of test plans that can run at
// the same time, and the memory of a build VM in GB, for the skill of the
// agents. A Mac that is not in .env counts after its first join: before that, no
// job can run on it. A job can go to each Mac, so the memory is the smallest one
// that a person saved, with the default for a Mac that has no saved value.
func (s *MacService) Capacity() (macs, plans, memoryGB int) {
	least := 0
	for _, h := range s.Pool.Macs() {
		if h.OS != "" {
			continue
		}
		saved, _ := s.Store.get(h.Name)
		if _, env := s.env(h.Name); !env && saved.TokenSHA256 == "" {
			continue
		}
		macs++
		plans += max(h.Plans, 1)
		if mb := cmp.Or(saved.MemoryMB, s.Default.MemoryMB); least == 0 || mb < least {
			least = mb
		}
	}
	return macs, plans, (cmp.Or(least, s.Default.MemoryMB) + 512) / 1024
}
