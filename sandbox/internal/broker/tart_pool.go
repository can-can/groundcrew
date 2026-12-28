package broker

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// TartHost is one Mac with Tart, or a Linux machine (OS is osLinux), which has
// no VM: the machine itself is the place of its jobs.
type TartHost struct {
	Name string
	OS   string
	M    *TartManager
	// Online reports if the host agent of the Mac is connected (nil in tests: yes).
	Online func() bool
	// Jobs is the number of jobs that can run at the same time in one build
	// VM of this Mac (0: one job). It is for the jobs of "macos-run submit".
	Jobs int
	// Plans is the number of test plans that can run at the same time in one
	// build VM of this Mac (0: one plan). The runner of a plan uses only its
	// own Simulators, so plans can run together. A plan and a job of
	// "macos-run submit" do not: a command can stop all Simulators.
	Plans int
	// Lanes is the number of devices of one plan that run at the same time
	// (0: one device).
	Lanes int
}

// places is the number of jobs of this kind that one build VM can have.
func (h TartHost) places(plan bool) int {
	if plan {
		return max(h.Plans, 1)
	}
	return max(h.Jobs, 1)
}

// MaxHostJobs is the highest value of TartHost.Jobs: the jobs in one VM use
// the same memory, disk and Simulator service.
const MaxHostJobs = 4

// MaxHostPlans is the highest value of TartHost.Plans.
const MaxHostPlans = 4

// MaxHostLanes is the highest value of TartHost.Lanes: a plan has an iPad and
// an iPhone at most.
const MaxHostLanes = 2

// poolJob is a job that has a place on a Mac.
type poolJob struct {
	keyID  string // the key of the build VM
	folder string // the work folder of the job in the VM
	slot   int    // 1, 2, ...: its number among the jobs in the VM
	plan   bool   // a test plan
}

// TartPool has the Macs that do macOS jobs. Each Mac has its own TartManager
// (one build VM place). A job takes the first free Mac that has the build VM;
// a Mac with no build VM comes after it (the VM disk has the repo checkouts
// and builds). A Mac that is not connected is not free: its jobs wait.
//
// When no Mac is free, a job can join the build VM on a Mac that permits more than one job of its kind (TartHost.Jobs, TartHost.Plans). Two jobs with the same work
// folder do not run together in one VM: each job makes the folder clean.
type TartPool struct {
	// Hosts are the Macs, in the order in which a job looks for a free one.
	// Set it only before the first use of the pool. Then the Macs change with
	// AddHost, RemoveHost and SetLimits, and Macs reads them.
	Hosts []TartHost

	mu    sync.Mutex                 // also for Hosts
	jobs  map[*TartManager][]poolJob // from claim to unclaim
	notes map[*TartManager]*HostNote
}

// HostNote is what the jobs found out about a Mac.
type HostNote struct {
	Health    VMHealth  `json:"health,omitzero"`     // the last answer of a build VM
	Fault     string    `json:"fault,omitempty"`     // the last fault of the Mac in a job
	FaultAt   time.Time `json:"fault_at,omitzero"`   //
	CoolUntil time.Time `json:"cool_until,omitzero"` // no new job before this time
	NoImage   bool      `json:"no_image,omitempty"`  // the Mac has no VM image yet: no new job
}

func (h TartHost) online() bool { return h.Online == nil || h.Online() }

// Macs gives a copy of the list of the Macs.
func (p *TartPool) Macs() []TartHost {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.Hosts)
}

// index gives the place of the Mac name in p.Hosts, or -1. Holds p.mu.
func (p *TartPool) index(name string) int {
	return slices.IndexFunc(p.Hosts, func(h TartHost) bool { return h.Name == name })
}

// byName gives the Mac name (an empty TartHost: it is not in the pool).
func (p *TartPool) byName(name string) TartHost {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.index(name); i >= 0 {
		return p.Hosts[i]
	}
	return TartHost{}
}

// byManager gives the Mac of m (an empty TartHost: it is not in the pool).
func (p *TartPool) byManager(m *TartManager) TartHost {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, h := range p.Hosts {
		if h.M == m {
			return h
		}
	}
	return TartHost{}
}

// AddHost puts a Mac at the end of the list. Its name must be new in the pool.
func (p *TartPool) AddHost(h TartHost) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Hosts = append(p.Hosts, h)
}

func errMacBusy(name string) error {
	return errBusy("a job runs on " + name + ": cancel it or wait until it ends")
}

// hasJob reports if a job has a place on h. Holds p.mu.
func (p *TartPool) hasJob(h TartHost) bool { return len(p.jobs[h.M]) > 0 || h.M.hasRun() }

// busy reports if a job has a place on the Mac name.
func (p *TartPool) busy(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.index(name)
	return i >= 0 && p.hasJob(p.Hosts[i])
}

// RemoveHost takes the Mac name out of the pool. The error is errBusy when a
// job runs on it, and errNone when it is not there.
func (p *TartPool) RemoveHost(name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	i := p.index(name)
	if i < 0 {
		return errNone
	}
	h := p.Hosts[i]
	if p.hasJob(h) {
		return errMacBusy(name)
	}
	p.Hosts = slices.Delete(p.Hosts, i, i+1)
	delete(p.jobs, h.M)
	delete(p.notes, h.M)
	return nil
}

// SetLimits changes the limits of the Mac name (see TartHost) for the next
// jobs. The jobs that run stay.
func (p *TartPool) SetLimits(name string, jobs, plans, lanes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.index(name); i >= 0 {
		h := &p.Hosts[i]
		h.Jobs, h.Plans, h.Lanes = jobs, plans, lanes
	}
}

func (p *TartPool) free(h TartHost) bool {
	return !p.hasJob(h) && p.takesJobs(h)
}

// takesJobs reports if h can get a new job when it has a place. Holds p.mu.
func (p *TartPool) takesJobs(h TartHost) bool {
	if n := p.notes[h.M]; n != nil && (n.NoImage || time.Now().Before(n.CoolUntil)) {
		return false
	}
	return h.online()
}

// note returns the note of m. Holds p.mu.
func (p *TartPool) note(m *TartManager) *HostNote {
	if p.notes == nil {
		p.notes = map[*TartManager]*HostNote{}
	}
	if p.notes[m] == nil {
		p.notes[m] = &HostNote{}
	}
	return p.notes[m]
}

func (p *TartPool) noteHealth(m *TartManager, h VMHealth) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.note(m).Health = h
}

func (p *TartPool) noteFault(m *TartManager, fault string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := p.note(m)
	n.Fault, n.FaultAt = fault, time.Now().UTC()
}

// cool keeps new jobs away from m for d.
func (p *TartPool) cool(m *TartManager, d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.note(m).CoolUntil = time.Now().Add(d).UTC()
}

// noteImage tells if the Mac name can run no job, because it has no VM image.
// Without this, a job of an agent would go to a new Mac while its image builds,
// and fail there.
func (p *TartPool) noteImage(name string, missing bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := p.index(name); i >= 0 {
		p.note(p.Hosts[i].M).NoImage = missing
	}
}

// Note returns what the jobs found out about the Mac of m.
func (p *TartPool) Note(m *TartManager) HostNote {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n := p.notes[m]; n != nil {
		return *n
	}
	return HostNote{}
}

// count is the number of jobs that have a place on m.
func (p *TartPool) count(m *TartManager) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.jobs[m])
}

// name is the name of the Mac of m.
func (p *TartPool) name(m *TartManager) string { return p.byManager(m).Name }

// reclaim gives a job that ran before the broker started its place on the
// Mac with the name host again. It gives nil when the Mac is not in the pool.
func (p *TartPool) reclaim(host, keyID, folder string, plan bool, slot int) *TartManager {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.jobs == nil {
		p.jobs = map[*TartManager][]poolJob{}
	}
	i := p.index(host)
	if i < 0 {
		return nil
	}
	m := p.Hosts[i].M
	p.jobs[m] = append(p.jobs[m], poolJob{keyID: keyID, folder: folder, slot: slot, plan: plan})
	return m
}

// waitOnline waits until the Mac of m is connected, for max at most.
func (p *TartPool) waitOnline(ctx context.Context, m *TartManager, max time.Duration) {
	end := time.Now().Add(max)
	for time.Now().Before(end) {
		if h := p.byManager(m); h.M != nil && h.online() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// lanes is the number of devices of one plan at the same time on m.
func (p *TartPool) lanes(m *TartManager) int { return max(p.byManager(m).Lanes, 1) }

// canJoin reports if a job of keyID with the work folder can run with the
// jobs that the Mac has now.
func (p *TartPool) canJoin(h TartHost, keyID, folder string, plan bool) bool {
	jobs := p.jobs[h.M]
	if len(jobs) == 0 || len(jobs) >= h.places(plan) || !p.takesJobs(h) {
		return false
	}
	for _, j := range jobs {
		if j.keyID != keyID || j.folder == folder || j.plan != plan {
			return false
		}
	}
	return true
}

// hold gives the name of the Mac that a job waits for when no Mac is free: no
// job of the other kind joins the VM there. A Mac that is held (now) stays held
// while it takes jobs. A new one is the Mac with the fewest empty places, so few
// places stay empty, and then the one with the fewest jobs. It gives "" when no
// Mac takes jobs. Only the computers with the system system count.
func (p *TartPool) hold(system, now string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	best, empty, busy := "", 0, 0
	for _, h := range p.Hosts {
		if h.OS != system || !p.takesJobs(h) {
			continue
		}
		if h.Name == now {
			return now
		}
		jobs := p.jobs[h.M]
		n := 0
		if len(jobs) > 0 {
			n = max(h.places(jobs[0].plan)-len(jobs), 0)
		}
		if best == "" || n < empty || (n == empty && len(jobs) < busy) {
			best, empty, busy = h.Name, n, len(jobs)
		}
	}
	return best
}

// claim gives a Mac for a macOS job of keyID that works in folder, and the
// number of the job among the jobs in its VM. It gives nil when the job must
// wait. The job can also go into a VM that has jobs:
// a test plan does this first (that VM is on, and a Mac with places for more
// plans is the bigger one), and a command does it only when no Mac is free.
// Only the computers with the system of the job count, and with only, no other
// one than that with this name. The job does not join a VM on a Mac of held.
// Call unclaim when the job ends.
func (p *TartPool) claim(system, keyID, folder string, plan bool, only string, held map[string]bool) (*TartManager, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.jobs == nil {
		p.jobs = map[*TartManager][]poolJob{}
	}
	var hosts []TartHost
	for _, h := range p.Hosts {
		if h.OS == system && (only == "" || h.Name == only) {
			hosts = append(hosts, h)
		}
	}
	var m *TartManager
	joined := func() *TartManager {
		for _, h := range hosts {
			if !held[h.Name] && p.canJoin(h, keyID, folder, plan) {
				return h.M
			}
		}
		return nil
	}
	if plan {
		m = joined()
	}
	if m == nil {
		for _, h := range hosts {
			if p.free(h) && (m == nil || h.M.hasKey(keyID)) {
				m = h.M
				if h.M.hasKey(keyID) {
					break
				}
			}
		}
	}
	if m == nil {
		m = joined()
	}
	if m == nil {
		return nil, 0
	}
	slot := 1
	for used := true; used; {
		used = false
		for _, j := range p.jobs[m] {
			if j.slot == slot {
				slot++
				used = true
			}
		}
	}
	p.jobs[m] = append(p.jobs[m], poolJob{keyID: keyID, folder: folder, slot: slot, plan: plan})
	return m, slot
}

func (p *TartPool) unclaim(m *TartManager, slot int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.jobs[m] = slices.DeleteFunc(p.jobs[m], func(j poolJob) bool { return j.slot == slot })
}

// withVM takes the VM place for key k (waiting up to wait; 0: until ctx
// ends), makes the VM run, calls fn with a connection, then frees the place.
func (t *TartManager) withVM(ctx context.Context, k key.Key, wait time.Duration, fn func(VMConn) error) error {
	name := vmName(k.ID())
	stopFirst, err := t.acquireWait(ctx, name, wait)
	if err != nil {
		return err
	}
	defer func() {
		_ = os.Chtimes(t.statePath(k.ID()), time.Now(), time.Now())
		t.release()
	}()
	conn, err := t.prepare(ctx, name, stopFirst, k)
	if err != nil {
		return err
	}
	return fn(conn)
}

// hasKey reports if this host has the VM key file of keyID.
func (t *TartManager) hasKey(keyID string) bool {
	_, err := os.Stat(t.statePath(keyID))
	return err == nil
}

// hasRun reports if a run uses the issue VM place of this host.
func (t *TartManager) hasRun() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.active > 0
}

var hostNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// ParseTartHosts reads --tart-hosts: the names of the Macs with a host agent,
// "mac1,mac2". The form "mini=agent:" of the change-over is also read. A
// host name ("mini=mac.local") is refused: the SSH transport is gone.
func ParseTartHosts(hosts string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, item := range strings.Split(hosts, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, host, has := strings.Cut(item, "=")
		if has && host != "agent:" {
			return nil, fmt.Errorf("bad Mac %q: the broker has no SSH to a Mac now. Write the name only, and install the host agent (docs/macos.md)", item)
		}
		if !hostNameRe.MatchString(name) {
			return nil, fmt.Errorf("bad Mac name %q (want a name of [a-z0-9-])", item)
		}
		if seen[name] {
			return nil, fmt.Errorf("the Mac name %q is used twice", name)
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, nil
}

// ParseHostInts reads "name=N,name=N" with N > 0.
func ParseHostInts(s string) (map[string]int, error) {
	out := map[string]int{}
	for _, item := range strings.Split(s, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, v, ok := strings.Cut(item, "=")
		n, err := strconv.Atoi(v)
		if !ok || !hostNameRe.MatchString(name) || err != nil || n <= 0 {
			return nil, fmt.Errorf("bad item %q (want name=N, N > 0)", item)
		}
		out[name] = n
	}
	return out, nil
}
