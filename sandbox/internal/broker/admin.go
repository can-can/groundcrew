package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// Admin is the data and the actions of the broker page (admin_api.go). It
// never waits for a sandbox or VM operation to show the state, and it never
// shows a token.
type Admin struct {
	M      *Manager
	Pool   *TartPool      // nil: no Tart hosts
	Jobs   *JobService    // nil: no macOS jobs
	Audio  *AudioService  // nil: no audio
	Mobbin *MobbinService // nil: no Mobbin
	Logins *LoginService  // nil: no managed logins
	SignIn *SignInService // nil: no sign-in from the page
	// Connectors is the page Tools; nil or not On: no such page.
	Connectors *ConnectorAdmin
	// Artifacts is the page Artifacts; nil or not On: an empty page.
	Artifacts *ArtifactService
	// Own is the API of the own agents, at /v1/ of the portal; nil: no such API.
	Own *OwnAPI
	// Remote is the entry for the agents that come from the internet; nil: no such entry.
	Remote *RemoteEntry
	// PageRuns are the runs that the broker starts for the page.
	PageRuns *PageRuns
	// Settings is the Settings page; nil: no such page.
	Settings *SettingsService
	// Skills gives the tool skills in Settings and their download; nil: none.
	Skills *SkillService
	// MacJoin adds and removes the Macs of the list; nil: no such routes.
	MacJoin *MacJoin
	// MacCheck checks the Macs; nil: no such routes.
	MacCheck *MacCheck
	// Onboarding is the page Setup; nil: no such page.
	Onboarding *OnboardingService
	// Update has the numbers and the note of the last update; nil: no such
	// routes.
	Update *UpdateService
	// Helper has the jobs of the setup helper; nil: no such routes.
	Helper    *Helper
	Usage     *UsageService // nil: no account usage on the page
	Limits    *LimitService // nil: no wait at a usage limit
	Lock      *LockService  // nil: no secret store lock state
	Platforms *Platforms
	// Sessions are the browsers that are signed in to the portal. nil: the
	// broker keeps them only in memory.
	Sessions     *PageSessions
	sessionsOnce sync.Once
	// Passkeys are the WebAuthn public keys for signing in to the portal. nil:
	// kept only in memory.
	Passkeys     *PasskeyStore
	passkeysOnce sync.Once
	// PageURL is the address of the page in a browser, without the "/" at the
	// end. The one-time link starts with it.
	PageURL string
	// PortalBind is the bind address of the portal port on the Docker host
	// (GC_BIND_ADDR). Empty or loopback means local only.
	PortalBind string
	// PortalPort is the port of the portal on the Docker host (GC_PAGE_PORT).
	PortalPort int
	// OneContainer is true when Groundcrew runs in the single-container release,
	// where the portal port is published by outer "docker run" and cannot be
	// changed from inside.
	OneContainer bool
	Version      string // the git commit of the build or the version of a release, for the page
	// Commands are the commands of the Docker host for the texts of the page.
	Commands Commands
	Log      *LogRing
	Stop     func(runID string) bool
	CleanUp  func(ctx context.Context) error // one clean-up pass
	// Portal has the files of the portal. nil: those in this program.
	Portal fs.FS
	// BackupStatusFile is the status file of the backup container; empty: no backup lines.
	BackupStatusFile string

	started time.Time
	mu      sync.Mutex
	seq     int
	runs    map[string]*watchedRun // by run ID, or "start-N" while it starts
	faults  []Fault
	seen    map[string]key.Key // key ID to key, for the names in the log
	rows    map[string]sandboxState
	clean   bool // a clean-up from the page runs
	pages   *PlatformPages
}

type watchedRun struct {
	key      key.Key
	program  string
	since    time.Time
	ready    time.Time // StartRun returned (zero: it starts)
	streamed bool
	stopping bool
	step     string // what the agent does now ("": not known)
	stepAt   time.Time
}

// Fault is a run that did not start.
type Fault struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Label Label     `json:"label"`
	Text  string    `json:"text"`
	key   key.Key
}

// RunView is a run on the page.
type RunView struct {
	ID      string    `json:"id"`
	Program string    `json:"program"`
	State   string    `json:"state"` // starting, running, stopping
	Since   time.Time `json:"since"`
	Label   Label     `json:"label"`
	CanStop bool      `json:"can_stop"`
	// Step is one line about what the agent does now. The broker reads it from the
	// output, and keeps it in memory only.
	Step   string    `json:"step,omitempty"`
	StepAt time.Time `json:"step_at,omitzero"`
	keyID  string
}

// SandboxView is the sandbox of one key on the page.
type SandboxView struct {
	KeyID     string     `json:"key_id"`
	Label     Label      `json:"label"`
	State     string     `json:"state"` // running, starting, busy, idle, paused
	Last      *time.Time `json:"last,omitempty"`
	Old       bool       `json:"old"` // old image or network rules
	Extra     int        `json:"extra,omitempty"`
	Runs      []RunView  `json:"runs"`
	CanDelete bool       `json:"can_delete"`
}

// MacView is a Mac with Tart on the page.
type MacView struct {
	Name string `json:"name"`
	OS   string `json:"os,omitempty"` // "linux": a Linux machine
	// Online: the host agent of the Mac is connected now.
	Online bool `json:"online"`
	Busy   bool `json:"busy"`
	VMOn   bool `json:"vm_on"`
	// Places is the number of jobs that can run at the same time in one
	// build VM of the Mac.
	Places int `json:"places"`
	// Plans is the same for test plans.
	Plans int `json:"plans"`
	// Jobs are the jobs that run on the Mac now.
	Jobs []JobView `json:"jobs"`
	// Note is what the jobs found out about the Mac: the last answer of a
	// build VM (free disk, processes) and the last fault of the Mac.
	Note HostNote `json:"note"`
	// FaultText says the fault of Note in words ("": no fault).
	FaultText string `json:"fault_text,omitempty"`
	// Cool: the Mac gets no new job for a short time after a fault.
	Cool bool `json:"cool,omitempty"`
	// Steps are the steps of the check of this Mac: the VM image, the first job
	// and the first test. Film: the film of the check is there.
	Steps []StepView `json:"steps,omitempty"`
	Film  bool       `json:"film,omitempty"`
	// Asks are the questions of the machine for a new token (macask.go).
	Asks []MacAsk `json:"asks,omitempty"`
}

// JobView is a macOS job on the page.
type JobView struct {
	Job
	Label Label `json:"label"`
}

// LoginView is a managed login on the page (no login data).
type LoginView struct {
	Program     string     `json:"program"`
	Kind        string     `json:"kind"`  // broker: the broker lets the program renew it in time; token: nobody refreshes it; agent: the program refreshes its copy in each sandbox
	State       string     `json:"state"` // ok, missing, ended; ending for a token
	LastRefresh string     `json:"last_refresh,omitempty"`
	Error       string     `json:"error,omitempty"`
	Since       *time.Time `json:"since,omitempty"`   // time of the owner file (token, agent)
	Ends        *time.Time `json:"ends,omitempty"`    // about when a token ends
	Help        string     `json:"help"`              // where the sign-in steps are
	CanSignIn   bool       `json:"can_sign_in"`       // the page has Connect for it
	Missing     bool       `json:"missing,omitempty"` // the sandbox does not have the program: the install could not get it
	SigningIn   bool       `json:"signing_in"`        // a sign-in is open
	SignInError string     `json:"sign_in_error,omitempty"`
	SignInCode  string     `json:"sign_in_code,omitempty"`  // device sign-in (Codex, Grok): the code that the owner types at the service
	SignInLink  string     `json:"sign_in_link,omitempty"`  // where the owner signs in (from the sign-in program)
	SignInPaste bool       `json:"sign_in_paste,omitempty"` // the sign-in program waits for a code from the service (Claude); the page has an input for it
	Device      bool       `json:"device,omitempty"`        // the sign-in needs no return to the page
	Usage       *UsageView `json:"usage,omitempty"`         // how much of the account limits is used; nil: no data
}

// claudeTokenLife is how long a token from `claude setup-token` is valid.
const claudeTokenLife = 365 * 24 * time.Hour

// claudeTokenSoon is the time before the end of the token when the page warns.
const claudeTokenSoon = 30 * 24 * time.Hour

// ownerLogins returns the logins that the broker does not refresh: the Claude
// token (nobody refreshes it) and the agy login (agy refreshes its copy in
// each sandbox). It reads them from the secret store, with the time when the
// store got each one. The values never leave this function.
func ownerLogins(store *Secrets, now time.Time) []LoginView {
	c := LoginView{Program: wire.ProgramClaude, Kind: "token", State: "missing", Help: "2.2"}
	if at, ok := store.Time(signInSecret(wire.ProgramClaude)); ok {
		since, ends := at.UTC(), at.UTC().Add(claudeTokenLife)
		c.Since, c.Ends, c.State = &since, &ends, "ok"
		switch {
		case !now.Before(ends):
			c.State = statusEnded
		case now.Add(claudeTokenSoon).After(ends):
			c.State = "ending"
		}
	}
	a := LoginView{Program: wire.ProgramAgy, Kind: "agent", State: "missing", Help: "9.1"}
	if b, err := store.Read(signInSecret(wire.ProgramAgy)); err == nil && len(bytes.TrimSpace(b)) > 0 {
		at, _ := store.Time(signInSecret(wire.ProgramAgy))
		var f struct {
			Token struct {
				Refresh string `json:"refresh_token"`
			} `json:"token"`
		}
		switch {
		case json.Unmarshal(b, &f) != nil:
			a.Error = "The login file is not JSON"
		case f.Token.Refresh == "":
			a.Error = "The login file has no refresh token"
		default:
			since := at.UTC()
			a.Since, a.State = &since, "ok"
		}
	}
	return []LoginView{a, c}
}

// AudioView is the audio use of one issue.
type AudioView struct {
	Label Label      `json:"label"`
	Used  AudioUsage `json:"used"`
}

// AdminState is all data of the page.
type AdminState struct {
	Now     time.Time  `json:"now"`
	Started time.Time  `json:"started"`
	Version string     `json:"version"` // the git commit of the broker build
	Image   string     `json:"image"`
	Backup  BackupView `json:"backup"`
	Doctor  DoctorView `json:"doctor"`
	Faults  []Fault    `json:"faults"`
	// CodeNeeds are the repositories to which no code account can push.
	CodeNeeds []CodeNeed    `json:"code_needs"`
	Sandboxes []SandboxView `json:"sandboxes"`
	// Platforms has the title of each task platform by its name.
	Platforms map[string]string `json:"platforms"`
	Macs      []MacView         `json:"macs"`
	Queue     []JobView         `json:"queue"`
	LastJobs  []JobView         `json:"last_jobs"`
	Logins    []LoginView       `json:"logins"`
	PageURL   string            `json:"page_url"` // the page on this computer; sign-ins that return to it start only there
	AudioOn   bool              `json:"audio_on"`
	// ConnectorsOn: the portal has the page Tools (the broker has the
	// admin token of the connector).
	ConnectorsOn bool         `json:"connectors_on"`
	AudioLimit   AudioUsage   `json:"audio_limit"`
	Audio        []AudioView  `json:"audio"`
	TestAccounts []string     `json:"test_accounts"`
	Mobbin       MobbinView   `json:"mobbin"`
	Limits       *LimitView   `json:"limits,omitempty"`
	Lock         *LockView    `json:"lock,omitempty"`
	CleanUp      bool         `json:"clean_up"`
	Upgrades     *upgradeView `json:"upgrades,omitempty"`
	Update       *UpdateNote  `json:"update,omitempty"` // the last update of Groundcrew
	Log          []LogLine    `json:"log"`
}

const (
	maxFaults = 20
	// A task can have 6 jobs (DefaultJobPerKey): the last jobs of 3 busy tasks fit.
	maxLastJobs = 20
	maxLogView  = 60
)

// init makes the maps. Holds a.mu.
func (a *Admin) init() {
	if a.runs == nil {
		a.started = time.Now().UTC()
		a.runs, a.seen, a.rows = map[string]*watchedRun{}, map[string]key.Key{}, map[string]sandboxState{}
	}
}

// watch is a RunService that tells Admin about each run.
type watch struct {
	a    *Admin
	next RunService
}

// Watch returns next with a record of each run for the page.
func (a *Admin) Watch(next RunService) RunService {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	return &watch{a, next}
}

func (w *watch) begin(k key.Key, program string) string {
	w.a.mu.Lock()
	defer w.a.mu.Unlock()
	w.a.seq++
	id := fmt.Sprintf("start-%d", w.a.seq)
	w.a.seen[k.ID()] = k
	w.a.runs[id] = &watchedRun{key: k, program: program, since: time.Now().UTC()}
	return id
}

// began moves the start record to the run, or makes a fault from err.
func (w *watch) began(ctx context.Context, id string, run Run, err error) {
	a := w.a
	a.mu.Lock()
	wr := a.runs[id]
	delete(a.runs, id)
	if err == nil {
		wr.ready = time.Now().UTC()
		a.runs[run.ID] = wr
		a.faults = slices.DeleteFunc(a.faults, func(f Fault) bool { return f.key == wr.key })
	} else if ctx.Err() == nil && wr.key.Kind != key.KindProbe {
		a.seq++
		a.faults = append(a.faults, Fault{ID: fmt.Sprintf("fault-%d", a.seq), At: time.Now().UTC(), Text: safetext.Cut(err.Error(), logLineMax), key: wr.key})
		if n := len(a.faults) - maxFaults; n > 0 {
			a.faults = slices.Clone(a.faults[n:])
		}
	}
	a.mu.Unlock()
	if err == nil {
		log.Printf("run %s of key %s started (%s)", run.ID, wr.key.ID(), wr.program)
	}
}

func (w *watch) StartRun(ctx context.Context, req wire.RunRequest) (Run, error) {
	prog, ok := wire.ProgramOf(req.Program)
	if !ok || req.Key.Validate() != nil {
		return w.next.StartRun(ctx, req) // it refuses the request
	}
	id := w.begin(req.Key, prog)
	run, err := w.next.StartRun(ctx, req)
	w.began(ctx, id, run, err)
	return run, err
}

func (w *watch) StartProbe(ctx context.Context, req wire.ProbeRequest) (Run, error) {
	id := w.begin(key.ProbeKey(req.Program), req.Program)
	run, err := w.next.StartProbe(ctx, req)
	w.began(ctx, id, run, err)
	return run, err
}

func (w *watch) TakeRun(id string) (Run, bool) {
	run, ok := w.next.TakeRun(id)
	if ok {
		w.a.mu.Lock()
		if wr := w.a.runs[id]; wr != nil {
			wr.streamed = true
		}
		w.a.mu.Unlock()
	}
	return run, ok
}

func (w *watch) SetSession(id, session string) bool { return w.next.SetSession(id, session) }

func (w *watch) RunKey(id string) (key.Key, bool) { return w.next.RunKey(id) }

func (w *watch) SetState(id, state string) { w.next.SetState(id, state) }

func (w *watch) Continues(id string) bool { return w.next.Continues(id) }

func (w *watch) AttachRun(ctx context.Context, id string) (Run, bool, error) {
	return w.next.AttachRun(ctx, id)
}

// Restored takes the runs that were active before the start of the broker.
func (a *Admin) Restored(runs []Run) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.init()
	for _, r := range runs {
		a.seen[r.Key.ID()] = r.Key
		a.runs[r.ID] = &watchedRun{key: r.Key, program: r.Program, since: r.Started, ready: r.Started, streamed: true}
	}
}

func (w *watch) EndRun(id string) {
	w.next.EndRun(id)
	w.a.mu.Lock()
	wr := w.a.runs[id]
	delete(w.a.runs, id)
	w.a.mu.Unlock()
	if wr != nil {
		log.Printf("run %s of key %s ended after %s", id, wr.key.ID(), time.Since(wr.since).Round(time.Second))
	}
}

// PlatformRuns gives the number of runs of a platform that start or run now.
func (a *Admin) PlatformRuns(platform string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, wr := range a.runs {
		if wr.key.Platform == platform {
			n++
		}
	}
	return n
}

// sandboxState is what the page needs from a keyState.
type sandboxState struct {
	key    key.Key
	last   time.Time
	active int
	paused bool
	old    bool
	extra  int
	locked bool // another operation holds the key (create, resume, delete)
}

// sandboxStates reads the keys that have a sandbox. A key that another
// operation holds keeps its last known state (known), with locked set.
func (m *Manager) sandboxStates(known map[string]sandboxState) map[string]sandboxState {
	m.mu.Lock()
	keys := maps.Clone(m.keys)
	m.mu.Unlock()
	img := m.imageSpec()
	specsOf := map[string]map[string]bool{}
	current := func(k key.Key, spec string) bool {
		set := specsOf[k.Platform]
		if set == nil {
			set = map[string]bool{}
			tools := m.cfg.ToolsVolume(k)
			for _, p := range []string{wire.ProgramClaude, wire.ProgramCodex, wire.ProgramAgy, wire.ProgramGrok} {
				set[specID(img, m.networkPolicy(wire.RunRequest{Key: k, Program: p}), tools)] = true
			}
			specsOf[k.Platform] = set
		}
		return set[spec]
	}
	out := map[string]sandboxState{}
	for id, ks := range keys {
		if !ks.mu.TryLock() {
			if s, ok := known[id]; ok {
				s.locked = true
				out[id] = s
			}
			continue
		}
		p := ks.primary
		if p != nil && p.gone {
			p = nil
		}
		if p != nil || len(ks.extras) > 0 {
			s := sandboxState{key: ks.key, last: ks.last, active: ks.active, extra: len(ks.extras)}
			if p != nil {
				s.paused, s.old = p.paused, !current(ks.key, p.spec)
			}
			out[id] = s
		}
		ks.mu.Unlock()
	}
	return out
}

// errBusy says that the thing is in use.
type errBusy string

func (e errBusy) Error() string { return string(e) }

// errNone says that the thing does not exist.
var errNone = errors.New("it is not there anymore")

// DeleteIdleSandbox deletes the sandboxes of a key that has no run. The home
// and the work folders stay, and the next run makes a sandbox with the same folders.
func (m *Manager) DeleteIdleSandbox(ctx context.Context, keyID string) error {
	m.mu.Lock()
	ks := m.keys[keyID]
	m.mu.Unlock()
	if ks == nil {
		return errNone
	}
	if !ks.mu.TryLock() {
		return errBusy("the sandbox starts or stops now")
	}
	defer ks.mu.Unlock()
	if ks.active > 0 {
		return errBusy("an agent works in this sandbox")
	}
	if (ks.primary == nil || ks.primary.gone) && len(ks.extras) == 0 {
		return errNone
	}
	if err := m.deleteAll(ctx, ks); err != nil {
		return err
	}
	log.Printf("the owner deleted the sandbox of key %s", keyID)
	return nil
}

// deleteAll deletes the sandboxes of ks. The home stays. ks.mu is held.
func (m *Manager) deleteAll(ctx context.Context, ks *keyState) error {
	for len(ks.extras) > 0 {
		if err := m.deleteSandbox(ctx, ks.extras[0].id); err != nil {
			return err
		}
		ks.extras = ks.extras[1:]
	}
	if ks.primary != nil && !ks.primary.gone {
		if err := m.deleteSandbox(ctx, ks.primary.id); err != nil {
			return err
		}
		ks.primary.gone = true
	}
	return nil
}

// DropSandboxes deletes the sandboxes of the key k of this broker, with each
// program that runs in them. The home and the work folder stay. The next
// sandbox gets only the folders of the next run. It is not an error when there
// is no sandbox. The key table must be complete (see Rebuild).
func (m *Manager) DropSandboxes(ctx context.Context, k key.Key) error {
	m.mu.Lock()
	ks := m.keys[k.ID()]
	m.mu.Unlock()
	if ks == nil {
		return nil
	}
	ks.mu.Lock()
	defer ks.mu.Unlock()
	if ks.active > 0 {
		return errBusy("a run of this broker works in the sandbox")
	}
	if err := m.deleteAll(ctx, ks); err != nil {
		return err
	}
	if ks.primary != nil {
		ks.primary.mounts = nil
	}
	return nil
}

// ownedJob is a job and the key of the run that sent it.
type ownedJob struct {
	job Job
	key key.Key
}

// all returns each job, newest first.
func (s *JobService) all() []ownedJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []ownedJob{}
	for _, jr := range s.jobs {
		out = append(out, ownedJob{s.view(jr), jr.grant.Key})
	}
	slices.SortFunc(out, func(x, y ownedJob) int {
		switch xd, yd := x.job.done(), y.job.done(); {
		case xd && yd:
			return y.job.Ended.Compare(x.job.Ended)
		case xd:
			return 1
		case yd:
			return -1
		}
		return y.job.Queued.Compare(x.job.Queued)
	})
	return out
}

// CancelAny cancels a job for the owner.
func (s *JobService) CancelAny(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	jr := s.jobs[id]
	if jr == nil || jr.job.done() {
		return errNone
	}
	log.Printf("the owner cancelled macOS job %s of key %s", id, jr.owner)
	s.cancelJob(jr)
	return nil
}

// used returns the audio use by "workspace|kind|parent".
func (a *AudioService) used() map[string]AudioUsage {
	a.mu.Lock()
	defer a.mu.Unlock()
	all := map[string]AudioUsage{}
	if b, err := os.ReadFile(a.StateFile); err == nil {
		_ = json.Unmarshal(b, &all)
	}
	return all
}

// views returns the state of each managed login.
func (s *LoginService) views() []LoginView {
	out := []LoginView{}
	for _, p := range slices.Sorted(maps.Keys(s.Managed)) {
		if !s.Managed[p] {
			continue
		}
		st := s.readState(p)
		v := LoginView{Program: p, Kind: "broker", State: st.Status, LastRefresh: st.LastRefresh, Error: st.LastError, Help: "11"}
		if _, ok := s.Current(p); !ok && st.Status != statusEnded {
			v.State = "missing"
		}
		out = append(out, v)
	}
	return out
}

// Step records what the agent of a run does now.
func (a *Admin) Step(runID, step string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if wr := a.runs[runID]; wr != nil {
		wr.step, wr.stepAt = step, time.Now().UTC()
	}
}

// runViews returns the runs, oldest first. It drops a run that no shim
// streamed: the manager ended it (TakeTimeout) without a call to EndRun here.
func (a *Admin) runViews() []RunView {
	var runs []RunView
	a.mu.Lock()
	defer a.mu.Unlock()
	for id, wr := range a.runs {
		if !wr.ready.IsZero() && !wr.streamed && time.Since(wr.ready) > a.M.cfg.TakeTimeout+10*time.Second {
			delete(a.runs, id)
			continue
		}
		v := RunView{ID: id, Program: wr.program, State: "running", Since: wr.since, Label: a.Platforms.Label(wr.key), Step: wr.step, StepAt: wr.stepAt, keyID: wr.key.ID()}
		switch {
		case wr.stopping:
			v.State = "stopping"
		case !wr.streamed:
			v.State = "starting"
		default:
			v.CanStop = true
		}
		runs = append(runs, v)
	}
	slices.SortFunc(runs, func(x, y RunView) int { return x.Since.Compare(y.Since) })
	return runs
}

func (a *Admin) sandboxViews(runs []RunView) []SandboxView {
	a.mu.Lock()
	states := a.M.sandboxStates(a.rows)
	a.rows = states
	for id, s := range states {
		a.seen[id] = s.key
	}
	started := a.started
	a.mu.Unlock()

	byKey := map[string]*SandboxView{}
	for id, s := range states {
		v := &SandboxView{KeyID: id, Label: a.Platforms.Label(s.key), Old: s.old, Extra: s.extra, Runs: []RunView{}}
		switch {
		case s.locked:
			v.State = "busy"
		case s.active > 0:
			v.State = "running"
		case s.paused:
			v.State = "paused"
		default:
			v.State = "idle"
		}
		v.CanDelete = !s.locked && s.active == 0
		// After a broker restart the idle clock starts again, so an older
		// time is not a run.
		if s.last.After(started) {
			t := s.last.UTC()
			v.Last = &t
		}
		byKey[id] = v
	}
	for _, r := range runs {
		v := byKey[r.keyID]
		if v == nil {
			v = &SandboxView{KeyID: r.keyID, Label: r.Label, Runs: []RunView{}}
			byKey[r.keyID] = v
		}
		v.Runs = append(v.Runs, r)
		v.CanDelete = false
		if r.State == "starting" && len(v.Runs) == 1 {
			v.State = "starting"
		} else {
			v.State = "running"
		}
	}
	out := []SandboxView{}
	for _, v := range byKey {
		out = append(out, *v)
	}
	slices.SortFunc(out, func(x, y SandboxView) int {
		if xr, yr := len(x.Runs) > 0, len(y.Runs) > 0; xr != yr {
			if xr {
				return -1
			}
			return 1
		}
		if x.Label.Issue != y.Label.Issue {
			return strings.Compare(x.Label.Issue, y.Label.Issue)
		}
		return strings.Compare(x.KeyID, y.KeyID)
	})
	return out
}

func (a *Admin) macViews(st *AdminState) {
	st.Macs, st.Queue, st.LastJobs = []MacView{}, []JobView{}, []JobView{}
	running := map[string][]JobView{}
	if a.Jobs != nil {
		for _, oj := range a.Jobs.all() {
			a.mu.Lock()
			a.seen[oj.key.ID()] = oj.key
			a.mu.Unlock()
			v := JobView{oj.job, a.Platforms.Label(oj.key)}
			v.Cmd = safetext.Cut(v.Cmd, 300)
			switch {
			case v.State == JobRunning:
				running[v.Host] = append(running[v.Host], v)
			case v.State == JobQueued:
				st.Queue = append(st.Queue, v)
			case len(st.LastJobs) < maxLastJobs:
				st.LastJobs = append(st.LastJobs, v)
			}
		}
		slices.SortFunc(st.Queue, func(x, y JobView) int { return x.Position - y.Position })
	}
	if a.Pool == nil {
		return
	}
	for _, h := range a.Pool.Macs() {
		h.M.mu.Lock()
		v := MacView{Name: h.Name, OS: h.OS, Busy: h.M.active > 0, VMOn: h.M.running != "", Online: h.online(), Places: max(h.Jobs, 1), Plans: max(h.Plans, 1), Jobs: []JobView{}}
		h.M.mu.Unlock()
		v.Jobs = append(v.Jobs, running[h.Name]...)
		slices.SortFunc(v.Jobs, func(x, y JobView) int { return x.Started.Compare(y.Started) })
		v.Busy = v.Busy || len(v.Jobs) > 0
		v.Note = a.Pool.Note(h.M)
		v.FaultText, v.Cool = faultSays(h.OS, v.Note.Fault), time.Now().Before(v.Note.CoolUntil)
		if a.MacCheck != nil {
			v.Steps, v.Film = a.MacCheck.of(h.Name)
		}
		if a.MacJoin != nil && !v.Online {
			v.Asks = a.MacJoin.asks.of(h.Name)
		}
		st.Macs = append(st.Macs, v)
	}
}

var (
	logKeyRe   = regexp.MustCompile(`\b(?:key |gc-)([0-9a-f]{16})\b`)
	logIssueRe = regexp.MustCompile(`\bissue ([0-9a-f]{8}-[0-9a-f-]{27})\b`)
)

// logView returns the last log lines with the names of the keys and issues.
func (a *Admin) logView() []LogLine {
	if a.Log == nil {
		return []LogLine{}
	}
	a.mu.Lock()
	seen := maps.Clone(a.seen)
	a.mu.Unlock()
	issues := map[string]key.Key{}
	for _, k := range slices.Collect(maps.Values(seen)) {
		if k.Kind == key.KindIssue {
			issues[k.TaskID] = k
		}
	}
	if seen == nil {
		seen = map[string]key.Key{}
	}
	seen[key.BuildVM().ID()] = key.BuildVM()
	name := func(k key.Key) string {
		if k.Kind == key.KindBuild {
			return "the build VM"
		}
		l := a.Platforms.Label(k)
		switch {
		case l.Issue != "" && l.Agent != "":
			return l.Issue + " (" + l.Agent + ")"
		case l.Agent != "":
			return l.Agent + " (" + l.Kind + ")"
		}
		return ""
	}
	lines := a.Log.Last(maxLogView)
	for i, ln := range lines {
		ln.Text = logKeyRe.ReplaceAllStringFunc(ln.Text, func(s string) string {
			if k, ok := seen[s[len(s)-16:]]; ok {
				if n := name(k); n != "" {
					return n
				}
			}
			return s
		})
		ln.Text = logIssueRe.ReplaceAllStringFunc(ln.Text, func(s string) string {
			if k, ok := issues[strings.TrimPrefix(s, "issue ")]; ok {
				if l := a.Platforms.Label(k); l.Issue != "" {
					return l.Issue
				}
			}
			return s
		})
		lines[i] = ln
	}
	return lines
}

// loginViews returns the state of each login, by program name. It has no data
// of a sign-in that is open.
func (a *Admin) loginViews(now time.Time) []LoginView {
	out := []LoginView{}
	if a.Logins != nil {
		out = a.Logins.views()
	}
	for _, l := range ownerLogins(a.M.Store, now) {
		if a.Logins == nil || !a.Logins.Manages(l.Program) {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(x, y LoginView) int { return strings.Compare(x.Program, y.Program) })
	return out
}

// lockView returns the lock view for request r (r may be nil for local/tests).
func (a *Admin) lockView(r *http.Request) *LockView {
	if a == nil || a.Lock == nil {
		return nil
	}
	var labelOf func(key.Key) Label
	if a.Platforms != nil {
		labelOf = a.Platforms.Label
	}
	return a.Lock.View(isSecureUnlockRequest(r), labelOf)
}

// State returns all data of the page (local / request-independent).
func (a *Admin) State() AdminState { return a.StateFor(nil) }

// StateFor returns all data of the page for HTTP request r.
func (a *Admin) StateFor(r *http.Request) AdminState {
	a.mu.Lock()
	a.init()
	st := AdminState{Now: time.Now().UTC(), Started: a.started, Version: a.Version, Image: a.M.cfg.Image, CleanUp: a.clean,
		Faults: []Fault{}, CodeNeeds: append([]CodeNeed{}, a.M.Code.PeekNeeds()...), Audio: []AudioView{}, TestAccounts: []string{}, AudioLimit: AudioLimit, Mobbin: a.Mobbin.view()}
	for i := len(a.faults) - 1; i >= 0; i-- {
		f := a.faults[i]
		f.Label = a.Platforms.Label(f.key)
		st.Faults = append(st.Faults, f)
	}
	a.mu.Unlock()
	st.Backup = ReadBackupStatus(a.BackupStatusFile, st.Now)
	st.Doctor = ReadDoctorStatus(a.BackupStatusFile, st.Now)
	if a.Update != nil {
		st.Update = a.Update.View().Note
	}
	if a.Helper != nil {
		st.Upgrades = a.Helper.viewUpdates()
	}

	sbRuns := a.runViews()
	st.Sandboxes = a.sandboxViews(sbRuns)
	st.Platforms = a.Platforms.titles()
	a.macViews(&st)
	st.Logins = a.loginViews(st.Now)
	for i := range st.Logins {
		l := &st.Logins[i]
		l.Missing = a.Onboarding != nil && slices.Contains(a.Onboarding.Missing(), l.Program)
		l.CanSignIn = !l.Missing && a.SignIn.Can(l.Program)
		l.SigningIn, l.SignInError = a.SignIn.Status(l.Program)
		l.SignInCode, l.SignInLink = a.SignIn.DeviceCode(l.Program)
		l.SignInPaste = a.SignIn.WantsCode(l.Program)
		l.Device = a.SignIn.UsesDevice(l.Program)
		l.Usage = a.Usage.View(l.Program)
	}
	if a.SignIn != nil {
		st.PageURL = a.SignIn.PageURL
	}
	st.ConnectorsOn = a.Connectors.On()
	if a.Audio.On() {
		st.AudioOn = true
		used := a.Audio.used()
		a.mu.Lock()
		keys := maps.Clone(a.seen)
		a.mu.Unlock()
		for _, id := range slices.Sorted(maps.Keys(keys)) {
			k := keys[id]
			name := taskRef(k)
			if u := used[name]; u != (AudioUsage{}) {
				st.Audio = append(st.Audio, AudioView{a.Platforms.Label(k), u})
				delete(used, name) // all agents on an issue share one amount
			}
		}
	}
	if a.Jobs != nil && a.Jobs.TestAccounts != nil {
		st.TestAccounts = append(st.TestAccounts, slices.Sorted(maps.Keys(a.Jobs.TestAccounts.Tokens))...)
	}
	if a.Limits != nil {
		st.Limits = a.Limits.View()
	}
	if a.Lock != nil {
		st.Lock = a.lockView(r)
	}
	st.Log = a.logView()
	return st
}

// StopRun stops a run for the owner.
func (a *Admin) StopRun(id string) error {
	a.mu.Lock()
	wr := a.runs[id]
	a.mu.Unlock()
	if wr == nil {
		return errNone
	}
	if a.Stop == nil || !a.Stop(id) {
		return errBusy("the run starts or ends now")
	}
	a.mu.Lock()
	wr.stopping = true
	a.mu.Unlock()
	log.Printf("the owner stopped run %s of key %s", id, wr.key.ID())
	return nil
}

// HideFault removes a fault from the page.
func (a *Admin) HideFault(id string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	n := len(a.faults)
	a.faults = slices.DeleteFunc(a.faults, func(f Fault) bool { return f.ID == id })
	if len(a.faults) == n {
		return errNone
	}
	return nil
}

// StartCleanUp starts one clean-up pass in the background.
func (a *Admin) StartCleanUp() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.CleanUp == nil {
		return errNone
	}
	if a.clean {
		return errBusy("a clean-up is in progress")
	}
	a.clean = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		log.Printf("clean-up started by the owner")
		if err := a.CleanUp(ctx); err != nil {
			log.Printf("clean-up: %v", err)
		} else {
			log.Printf("clean-up completed")
		}
		a.mu.Lock()
		a.clean = false
		a.mu.Unlock()
	}()
	return nil
}
