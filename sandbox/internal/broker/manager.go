package broker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/envpolicy"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// Config holds the Manager settings. Zero values get the defaults in NewManager.
type Config struct {
	Image string
	// ImageRev is the ID of the image content (optional). With it, a new build
	// of the same image name makes the old sandboxes stale.
	ImageRev string
	// Relay gives the address that the sandbox of a key can use, and the variable
	// that has it (Platforms.Relay). nil: no address.
	Relay func(key.Key) (url, env string)
	// ToolsVolume gives the PVC claimName of the read-only tools volume for
	// sandboxes of a key (Platforms.ToolsVolume). nil or "": no tools.
	ToolsVolume func(key.Key) string
	SecretsDir  string // gh_pat_<agent-slug>, and the files that a person made by hand (the secret store takes them)
	LoginStore  string // the folder of the broker for the managed logins
	HomeRoot    string // broker path of the key home volume
	WorkRoot    string // request paths must be under WorkRoot/ws or WorkRoot/claude
	Volume      string // PVC claimName of the work volume
	HomeVolume  string // PVC claimName of the key home volume (default groundcrew-key-homes)
	Instance    string // gc.instance value of this broker (default "main")
	CPU, Memory string
	TakeTimeout time.Duration // a run not streamed within this time is ended
	// SandboxUID/GID own the key home dir (the uid execd runs as in the
	// sandbox image). 0 means the default 1000.
	SandboxUID, SandboxGID int
	EvalSymlinks           func(string) (string, error)
	// JobsURL is GC_JOBS_URL in the sandbox (the job relay); the network
	// policy also allows it. Empty: no macOS jobs.
	JobsURL string
	// RunsFile keeps the runs that a client can connect to again after a broker
	// start ("": no run can). See runlist.go.
	RunsFile string
}

// BadRequestError marks a request error (HTTP 400).
// NoSignInError says that the owner did not sign in to the program.
type NoSignInError struct{ Program string }

func (e *NoSignInError) Error() string {
	return e.Program + ": no sign-in. Open the portal, page \"Sign-ins and usage\", and connect " + e.Program + "."
}

type BadRequestError struct{ Err error }

func (e *BadRequestError) Error() string { return e.Err.Error() }
func (e *BadRequestError) Unwrap() error { return e.Err }

// Run is a started run, ready to stream.
type Run struct {
	currentProgram bool
	ID             string
	KeyID          string
	Key            key.Key
	SandboxID      string
	Program        string
	Command        string
	Endpoint       Endpoint
	NoWait         bool // see wire.RunRequest
	ExternalRunID  string
	TaskTool       bool
	Skills         []string // the skills of the tools that the broker put into the sandbox
	// Session is the execd session of a run that a client can connect to again
	// ("": none, see runlist.go).
	Session string
	Started time.Time
	State   string // for the next broker, see runlist.go
}

type sandbox struct {
	id     string
	mounts []Mount
	extra  bool
	active int
	paused bool   // paused by GC (or listed as Paused); StartRun resumes it
	gone   bool   // deleted by the owner; the record keeps the mounts for the next run
	spec   string // specID at create ("" for a sandbox from an older broker)
	// control is the controlID of its control token ("": the token is in its metadata).
	control string

	// progs has the active runs of each program (under keyState.mu). logins has the
	// SHA-256 of each login that the broker put into the memory of the sandbox (under
	// keyState.loginMu). dirty says that this memory can have the login or the token
	// of a run that ended (memlogin.go).
	progs  map[string]int
	logins map[string]string
	dirty  bool
}

type keyState struct {
	mu sync.Mutex
	// loginMu makes one login write one unit. The
	// run start and the sync loop hold it. It is not mu: pickSandbox holds mu
	// during a sandbox create, and the sync loop must not wait for that. The
	// sync loop only tries loginMu (TryLock) and never waits.
	loginMu     sync.Mutex
	primary     *sandbox
	extras      []*sandbox // extra sandboxes (kept until deleted, so GC can retry)
	active      int        // runs in all sandboxes of the key (they share the home)
	homePending bool       // sandboxes deleted by GC, home removal still to do
	key         key.Key    // set by StartRun and Rebuild
	last        time.Time  // last run start or end; the idle clock of GC
}

type runState struct {
	jobHash string   // tokenHash of the job token of the run ("" if none)
	grant   JobGrant // of the job token
	ghHash  string   // tokenHash of the GitHub proxy token of the run ("" if none)
	agent   string   // the agent name, for the GitHub token
	run     Run
	keyID   string
	sb      *sandbox
	taken   bool
	timer   *time.Timer
	closed  bool
}

// Manager owns the per-key sandboxes and the runs in them (in memory).
type Manager struct {
	sb  Sandboxes
	cfg Config

	// Jobs and JobAgents turn on macOS jobs: a run for which JobAgents is
	// true gets GC_JOBS_URL and a job token in its env.
	Jobs      *JobService
	JobAgents func(wire.RunRequest) bool
	// LinuxJobAgents is the same for Linux jobs.
	LinuxJobAgents func(wire.RunRequest) bool

	// ExtraHosts gives the hosts that the owner added in the portal. A new
	// sandbox can reach them. nil: none.
	ExtraHosts func() []string

	// Ready tells if a sandbox can start and has the program ("": each sandbox).
	// Missing gives the programs that the sandbox image does not have. See
	// OnboardingService. nil: all is there.
	Ready   func(program string) error
	Missing func() []string

	// GitHub and GitHubAgents keep the GitHub token out of the sandbox: a
	// run for which GitHubAgents is true gets a placeholder as GH_TOKEN, and
	// its gh and git go through the GitHub proxy on the job API address
	// (cfg.JobsURL). Other runs get the token as before.
	GitHub       *GitHubProxy
	GitHubAgents func(wire.RunRequest) bool

	// GitHubUser knows the GitHub user of a token: the author of the commits
	// in a repository that a run clones. nil: the default author.
	GitHubUser *GitHubCheck

	// ControlKey is LockService.ControlKey. nil: the control tokens are in the metadata
	// of the sandboxes. An idle sandbox with a different kind of token is replaced.
	ControlKey func() (string, error)

	// Code has the code accounts of the owner. NewManager makes it.
	Code *CodeAccounts

	// Logins keeps the logins of the managed programs. nil: every program
	// uses readLogin (tests, smoke).
	Logins *LoginService

	// Store is the secret store: the sign-ins and the GitHub token of the
	// owner. NewManager gives a store in memory that takes the files by hand of
	// the secrets folder; the program sets the store of the installation.
	Store *Secrets

	// Artifacts gives each sandbox the folder of its artifacts, and follows the
	// runs. nil: no artifacts.
	Artifacts *ArtifactService

	// Skills gives a local run the skills of its tools. nil: no skills.
	Skills *SkillService

	// TaskTool handles gc-task calls and file storage for runs with TaskTool.
	// nil: no task tool cleanup on EndRun/RestoreRuns.
	TaskTool *TaskToolService

	mu   sync.Mutex
	keys map[string]*keyState
	runs map[string]*runState

	renewNow    func() time.Time // test clock for renewal and sign-in sweep
	renewMissMu sync.Mutex
	renewMiss   map[string]time.Time // renewal sandbox ID -> first failed file read
	renewSeen   map[string]time.Time // renewal sandbox ID -> first observation when CreatedAt is zero

	list runList
}

func (m *Manager) now() time.Time {
	if m.renewNow != nil {
		return m.renewNow()
	}
	return time.Now()
}

const (
	sandboxHome  = "/home/sandbox"
	sandboxTools = "/opt/gc-tools"
	envDir       = sandboxHome + "/.gc"
)

func NewManager(sb Sandboxes, cfg Config) *Manager {
	def := func(s *string, v string) {
		if *s == "" {
			*s = v
		}
	}
	if cfg.Relay == nil {
		cfg.Relay = func(key.Key) (string, string) { return "", "" }
	}
	if cfg.ToolsVolume == nil {
		cfg.ToolsVolume = func(key.Key) string { return "" }
	}
	def(&cfg.SecretsDir, "/run/secrets")
	def(&cfg.HomeRoot, "/work/home")
	def(&cfg.WorkRoot, "/work")
	def(&cfg.Volume, "groundcrew-work")
	def(&cfg.HomeVolume, "groundcrew-key-homes")
	def(&cfg.Instance, "main")
	def(&cfg.CPU, "2")
	def(&cfg.Memory, "4Gi")
	if cfg.TakeTimeout == 0 {
		cfg.TakeTimeout = 2 * time.Minute
	}
	if cfg.SandboxUID == 0 {
		cfg.SandboxUID = 1000
	}
	if cfg.SandboxGID == 0 {
		cfg.SandboxGID = 1000
	}
	if cfg.EvalSymlinks == nil {
		cfg.EvalSymlinks = filepath.EvalSymlinks
	}
	m := &Manager{sb: sb, cfg: cfg, keys: map[string]*keyState{}, runs: map[string]*runState{},
		Store: NewSecrets(&secretstore.Memory{}, cfg.SecretsDir, "", nil)}
	m.Code = &CodeAccounts{m: m}
	return m
}

func (m *Manager) keyState(id string) *keyState {
	m.mu.Lock()
	defer m.mu.Unlock()
	ks := m.keys[id]
	if ks == nil {
		ks = &keyState{}
		m.keys[id] = ks
	}
	return ks
}

// StartRun picks (or creates) the sandbox for req.Key, uploads the run env
// file and returns the run. The caller streams it (TakeRun) and ends it (EndRun).
func (m *Manager) StartRun(ctx context.Context, req wire.RunRequest) (Run, error) {
	if err := req.Key.Validate(); err != nil {
		return Run{}, &BadRequestError{err}
	}
	if req.Prompt != "" || req.Model != "" {
		var err error
		if req, err = m.promptRun(req); err != nil {
			return Run{}, err
		}
	}
	paths := append([]string{req.Cwd}, req.Paths...)
	need, err := MountsFor(req.Key, paths, m.cfg.WorkRoot, m.cfg.EvalSymlinks)
	if err != nil {
		return Run{}, &BadRequestError{err}
	}
	if m.Artifacts.OnFor(req.Key) {
		mt, err := m.Artifacts.Mount(req.Key)
		if err != nil {
			return Run{}, err
		}
		need = union(need, []Mount{mt})
	}
	if len(req.Argv) == 0 {
		req.Argv = []string{}
	}
	prog, ok := wire.ProgramOf(req.Program)
	if !ok {
		return Run{}, &BadRequestError{fmt.Errorf("unknown program %q", req.Program)}
	}
	req.Program = prog
	envFile, err := m.envFileFor(ctx, req, prog)
	if err != nil {
		return Run{}, err
	}
	return m.startRun(ctx, req, need, envFile, true)
}

// startRun is the part of StartRun after the request checks: req has a
// valid key and a known program, need are its mounts and envFile its env
// file. It gives the sandbox the program login. Only when jobs
// is true can the run get a jobs token, and it gets the skills of its tools.
func (m *Manager) startRun(ctx context.Context, req wire.RunRequest, need []Mount, envFile []byte, jobs bool) (Run, error) {
	prog := req.Program
	login, hasLogin := loginFor(prog)
	var loginData []byte
	if hasLogin {
		var err error
		if loginData, err = m.loginData(ctx, login); err != nil {
			return Run{}, err
		}
	}
	runID := randomID()
	keyID := req.Key.ID()
	ks := m.keyState(keyID)

	ks.mu.Lock()
	if ks.active == 0 {
		if err := m.tidyHome(keyID); err != nil {
			log.Printf("start run: old login files of key %s: %v", keyID, err)
		}
	}
	sb, err := m.pickSandbox(ctx, ks, req, keyID, need)
	if err != nil {
		ks.mu.Unlock()
		return Run{}, err
	}
	alone := sb.start(prog)
	ks.active++
	ks.key = req.Key
	ks.last = time.Now()
	ks.homePending = false // the home is in use again
	if err := m.setHomePending(keyID, false); err != nil {
		log.Printf("start run: remove pending marker of key %s: %v", keyID, err)
	}
	ks.mu.Unlock()

	run := Run{
		currentProgram: jobs && sb.spec == specID(m.imageSpec(), m.networkPolicy(req), m.toolsVolume(req)),
		ID:             runID,
		KeyID:          keyID,
		Key:            req.Key,
		SandboxID:      sb.id,
		Program:        prog,
		NoWait:         req.NoWait,
		ExternalRunID:  req.ExternalRunID,
		TaskTool:       req.TaskTool,
		Started:        time.Now().UTC(),
	}
	var prep string
	if req.Repo != nil {
		prep = repoPrep(req.Repo, m.gitIdentityFor(ctx, req))
	}
	run.Command = programCommand(runEnvFile(runID), req.Cwd, req.Argv, prog, prep)
	rs := &runState{run: run, keyID: keyID, sb: sb, agent: req.AgentName}
	// Each run gets a token for the sandbox API (web fetch, connector, ...).
	// Only the runs for which JobAgents is true can send a macOS job with it.
	if jobs && m.Jobs != nil && m.cfg.JobsURL != "" {
		macOS := m.JobAgents != nil && m.JobAgents(req)
		rs.grant = JobGrant{
			RunID: runID, ExternalRunID: req.ExternalRunID, TaskTool: req.TaskTool,
			Key: req.Key, Workdir: req.Cwd, AgentName: req.AgentName,
			UID: m.cfg.SandboxUID, GID: m.cfg.SandboxGID, NoMacOS: !macOS,
			Linux: m.LinuxJobAgents != nil && m.LinuxJobAgents(req),
		}
		tok := m.Jobs.Grant(rs.grant)
		rs.jobHash = tokenHash(tok)
		envFile = append(envFile, []byte("GC_JOBS_TOKEN="+shellQuote(tok)+"\nGC_JOBS_URL="+shellQuote(m.cfg.JobsURL)+"\n")...)
	}
	var ghCA []byte
	if jobs && m.githubProxyFor(req) {
		if has, _ := m.Code.Has(req.Key, req.AgentName); has {
			repo := ""
			if req.Repo != nil {
				repo = req.Repo.Name
			}
			tok := m.GitHub.Grant(req.Key, m.Code.For(req.Key, req.AgentName), repo)
			rs.ghHash = tokenHash(tok)
			envFile = append(envFile, githubProxyEnv(m.cfg.JobsURL, tok)...)
			ghCA = m.GitHub.CAPEM()
		}
	}
	var gitFiles []gitConfigFile
	if jobs {
		gitFiles = gitConfigFiles(m.gitRules(ctx, req))
		envFile = append(envFile, []byte("GIT_CONFIG_SYSTEM="+shellQuote(gitConfigPath)+"\n")...)
	}
	m.mu.Lock()
	m.runs[runID] = rs
	m.mu.Unlock()

	for _, f := range gitFiles {
		if err := m.upload(ctx, sb.id, f.path, []byte(f.text)); err != nil {
			m.EndRun(runID)
			return Run{}, fmt.Errorf("upload the git config: %w", err)
		}
	}
	if ghCA != nil {
		if err := m.upload(ctx, sb.id, githubCAPath, ghCA); err != nil {
			m.EndRun(runID)
			return Run{}, fmt.Errorf("upload the CA of the GitHub proxy: %w", err)
		}
	}
	if err := m.upload(ctx, sb.id, runEnvFile(runID), envFile); err != nil {
		m.EndRun(runID)
		return Run{}, fmt.Errorf("upload env file: %w", err)
	}
	if hasLogin {
		ks.loginMu.Lock()
		err := m.putLogin(ctx, sb, login, m.freshLogin(login, loginData), alone)
		ks.loginMu.Unlock()
		if err != nil {
			m.EndRun(runID)
			return Run{}, fmt.Errorf("%s login: %w", prog, err)
		}
	}
	if jobs && m.Skills != nil {
		run.Skills = m.Skills.Install(req)
	}
	ep, err := m.sb.ExecdEndpoint(ctx, sb.id)
	if err != nil {
		m.EndRun(runID)
		return Run{}, fmt.Errorf("execd endpoint: %w", err)
	}
	m.mu.Lock()
	rs.run.Endpoint, rs.run.Skills = ep, run.Skills
	rs.timer = time.AfterFunc(m.cfg.TakeTimeout, func() {
		m.mu.Lock()
		taken := rs.taken
		m.mu.Unlock()
		if !taken {
			log.Printf("run %s not streamed within %s; ending it", runID, m.cfg.TakeTimeout)
			m.EndRun(runID)
		}
	})
	run = rs.run
	m.mu.Unlock()
	m.Artifacts.RunStarted(req.Key)
	return run, nil
}

// upload retries for a short time: execd in a new sandbox may still be starting.
func (m *Manager) upload(ctx context.Context, id, path string, data []byte) error {
	var err error
	for i := range 10 {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		if err = m.sb.UploadFile(ctx, id, path, 0o600, data); err == nil {
			return nil
		}
	}
	return err
}

// pickSandbox runs with ks.mu held.
func (m *Manager) pickSandbox(ctx context.Context, ks *keyState, req wire.RunRequest, keyID string, need []Mount) (*sandbox, error) {
	p := ks.primary
	// An idle sandbox with an old image, old network rules or old tools volume
	// goes to the default case: it is replaced, and the new one has the same mounts.
	control, known := m.control()
	stale := p != nil && p.active == 0 && (known && p.control != control || p.spec != specID(m.imageSpec(), m.networkPolicy(req), m.toolsVolume(req)))
	switch {
	case p == nil:
	case p.gone:
		need = union(p.mounts, need)
	case covers(p.mounts, need) && !stale:
		if !p.paused {
			return p, nil
		}
		err := m.sb.Resume(ctx, p.id)
		if err == nil {
			p.paused = false
			return p, nil
		}
		if !isNotFound(err) {
			return nil, fmt.Errorf("resume sandbox %s: %w", p.id, err)
		}
		// The paused sandbox is gone: drop it and create a new one.
		ks.primary = nil
		need = union(p.mounts, need)
	case p.active > 0:
		sb, err := m.create(ctx, req, keyID, need, true)
		if err != nil {
			return nil, err
		}
		ks.extras = append(ks.extras, sb)
		return sb, nil
	default:
		if stale {
			log.Printf("sandbox %s of key %s has an old image, old network rules or an old control token; replacing it", p.id, keyID)
		}
		if err := m.deleteSandbox(ctx, p.id); err != nil {
			return nil, fmt.Errorf("delete sandbox %s: %w", p.id, err)
		}
		ks.primary = nil
		need = union(p.mounts, need)
	}
	sb, err := m.create(ctx, req, keyID, need, false)
	if err != nil {
		return nil, err
	}
	ks.primary = sb
	return sb, nil
}

func (m *Manager) toolsVolume(req wire.RunRequest) string {
	if req.TaskTool {
		return ""
	}
	return m.cfg.ToolsVolume(req.Key)
}

func (m *Manager) networkPolicy(req wire.RunRequest) *NetworkPolicy {
	var relay string
	if !req.TaskTool {
		relay, _ = m.cfg.Relay(req.Key)
	}
	p := NetworkPolicyFor(relay, req.Program, m.cfg.JobsURL)
	if m.ExtraHosts != nil {
		for _, h := range m.ExtraHosts() {
			p.Egress = append(p.Egress, NetworkRule{Action: "allow", Target: h})
		}
	}
	return p
}

// imageSpec is the image part of specID: the name, and the content ID when
// the broker has it.
func (m *Manager) imageSpec() string {
	if m.cfg.ImageRev == "" {
		return m.cfg.Image
	}
	return m.cfg.Image + "@" + m.cfg.ImageRev
}

// controlRev changes with a change of the control program (execd) in a sandbox
// that the broker needs. A sandbox keeps the one from its create.
// "resumable": a run continues after a broker start.
const controlRev = "resumable"

// specID is a fingerprint of what a sandbox keeps from its create: the image
// name, the network policy and (when non-empty) the tools volume claimName.
// With no tools volume the hash stays byte for byte the same as before.
func specID(image string, p *NetworkPolicy, tools string) string {
	b, _ := json.Marshal(p)
	raw := append([]byte(image+"\n"+controlRev+"\n"), b...)
	if tools != "" {
		raw = append(raw, "\ntools:"+tools...)
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:8])
}

func (m *Manager) create(ctx context.Context, req wire.RunRequest, keyID string, mounts []Mount, extra bool) (*sandbox, error) {
	if err := m.prepareHome(keyID, m.keyState(keyID).active == 0); err != nil {
		return nil, fmt.Errorf("key home: %w", err)
	}
	kj, _ := json.Marshal(req.Key)
	mj, _ := json.Marshal(mounts)
	policy := m.networkPolicy(req)
	tools := m.toolsVolume(req)
	spec := specID(m.imageSpec(), policy, tools)
	meta := map[string]string{MetaKey: keyID, MetaInstance: m.cfg.Instance, MetaSpec: spec}
	PutMeta(meta, MetaKeyJSON, kj)
	PutMeta(meta, MetaMounts, mj)
	if extra {
		meta[MetaExtra] = "true"
	}
	vols := []Volume{{Name: "home", ClaimName: m.cfg.HomeVolume, SubPath: keyID, MountPath: sandboxHome}}
	for i, mt := range mounts {
		vols = append(vols, Volume{Name: fmt.Sprintf("w%d", i), ClaimName: m.cfg.Volume, SubPath: mt.SubPath, MountPath: mt.MountPath})
	}
	if tools != "" {
		// Kept out of mounts/MetaMounts: an older broker after a return reads
		// MetaMounts and would mount the whole work volume at /opt/gc-tools.
		vols = append(vols, Volume{Name: "tools", ClaimName: tools, MountPath: sandboxTools, ReadOnly: true})
	}
	control, _ := m.control() // with an error, the create below has it too
	id, err := createSandbox(ctx, m.sb, CreateSpec{
		Image:         m.cfg.Image,
		Env:           map[string]string{},
		Metadata:      meta,
		Volumes:       vols,
		NetworkPolicy: policy,
		CPU:           m.cfg.CPU,
		Memory:        m.cfg.Memory,
	})
	if err != nil {
		return nil, fmt.Errorf("create sandbox: %w", err)
	}
	return &sandbox{id: id, mounts: mounts, extra: extra, spec: spec, control: control}, nil
}

// createTries is the number of tries to make a sandbox, and createWait the
// time between two tries.
var createTries, createWait = 3, 2 * time.Second

// createSandbox makes a sandbox. OpenSandbox gives SANDBOX_START_FAILED when
// a container of the sandbox did not start, for example "Egress sidecar
// container failed to start" when the host port that it chose was in use.
// The next try gets different ports, so the broker tries again.
func createSandbox(ctx context.Context, sb Sandboxes, spec CreateSpec) (string, error) {
	for try := 1; ; try++ {
		id, err := sb.Create(ctx, spec)
		var ae *apiError
		if err == nil || try >= createTries || !errors.As(err, &ae) || !strings.Contains(ae.Body, "SANDBOX_START_FAILED") {
			return id, err
		}
		log.Printf("create sandbox: try %d of %d failed (%v); the broker tries again", try, createTries, err)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(createWait):
		}
	}
}

// TakeRun hands a run to its stream once.
func (m *Manager) TakeRun(id string) (Run, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rs := m.runs[id]
	if rs == nil || rs.taken || rs.closed {
		return Run{}, false
	}
	rs.taken = true
	return rs.run, true
}

// RunKey gives the key of a run that did not end.
func (m *Manager) RunKey(id string) (key.Key, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if rs := m.runs[id]; rs != nil {
		return rs.run.Key, true
	}
	return key.Key{}, false
}

// EndRun marks the run done; an extra sandbox is deleted when its run ends.
func (m *Manager) EndRun(id string) {
	m.mu.Lock()
	rs := m.runs[id]
	if rs == nil || rs.closed {
		m.mu.Unlock()
		return
	}
	rs.closed = true
	delete(m.runs, id)
	if rs.timer != nil {
		rs.timer.Stop()
	}
	ks := m.keys[rs.keyID]
	m.mu.Unlock()
	defer m.Artifacts.RunEnded(rs.run.Key)
	if rs.run.Session != "" {
		m.saveRuns()
	}
	if rs.jobHash != "" && m.Jobs != nil {
		m.Jobs.revokeHash(rs.jobHash)
	}
	m.TaskTool.EndRun(id)
	if rs.ghHash != "" && m.GitHub != nil {
		m.GitHub.revokeHash(rs.ghHash)
	}

	ks.mu.Lock()
	defer ks.mu.Unlock()
	rs.sb.end(rs.run.Program)
	ks.active--
	ks.last = time.Now()
	deleted := false
	if rs.sb.extra && rs.sb.active == 0 {
		if err := m.deleteSandbox(context.Background(), rs.sb.id); err != nil {
			log.Printf("delete extra sandbox %s: %v", rs.sb.id, err)
		} else {
			deleted = true
			ks.extras = slices.DeleteFunc(ks.extras, func(x *sandbox) bool { return x == rs.sb })
		}
	}
	if !deleted {
		// The command removes the env file when it runs; it can also not have run
		// (take timeout, stream or execd failure).
		m.cleanMemory(ks, rs.sb, id, rs.run.Program)
	}
	if ks.active == 0 {
		if err := m.tidyHome(rs.keyID); err != nil {
			log.Printf("end run: login files of key %s: %v", rs.keyID, err)
		}
	}
}

// start counts a new run of prog. It says if no other run in the sandbox has the
// program. The caller holds keyState.mu.
func (s *sandbox) start(prog string) (alone bool) {
	if s.progs == nil {
		s.progs = map[string]int{}
	}
	s.active++
	s.progs[prog]++
	return s.progs[prog] == 1
}

// end counts the end of a run of prog. The caller holds keyState.mu.
func (s *sandbox) end(prog string) {
	s.active--
	s.progs[prog]--
}

// HasRun tells if the key has a run.
func (m *Manager) HasRun(k key.Key) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rs := range m.runs {
		if rs.run.Key == k {
			return true
		}
	}
	return false
}

func covers(have, need []Mount) bool {
	set := map[Mount]bool{}
	for _, h := range have {
		set[h] = true
	}
	for _, n := range need {
		if !set[n] {
			return false
		}
	}
	return true
}

func union(a, b []Mount) []Mount {
	set := map[Mount]bool{}
	var out []Mount
	for _, m := range append(append([]Mount{}, a...), b...) {
		if !set[m] {
			set[m] = true
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SubPath < out[j].SubPath })
	return out
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// claudeToken gives the Claude token of the secret store, or "".
func (m *Manager) claudeToken() string {
	v, _ := m.Store.Get(signInSecret(wire.ProgramClaude))
	return v
}

// ghToken gives the token of the first code account of an agent, or "" (no account).
// It asks no question about a repository; see CodeAccounts.Pick.
func (m *Manager) ghToken(k key.Key, agentName string) (string, error) {
	c, err := m.Code.Pick(context.Background(), k, agentName, "")
	return c.Token, err
}

// GHTokenFor gives the token for a machine that runs a job of an agent for repo
// ("": none).
func (m *Manager) GHTokenFor(k key.Key, agentName, repo string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 4*reachTimeout)
	defer cancel()
	c, err := m.Code.PickFor(ctx, k, agentName, repo)
	if err != nil {
		log.Printf("the account for a job of %s: %v", k.ID(), err)
	}
	return c.Token
}

// githubCAPath is the CA certificate of the GitHub proxy in the sandbox.
const githubCAPath = envDir + "/github-ca.pem"

// githubProxyFor tells if the GitHub requests of the run go through the
// GitHub proxy.
func (m *Manager) githubProxyFor(req wire.RunRequest) bool {
	return m.GitHub != nil && m.GitHubAgents != nil && m.cfg.JobsURL != "" && m.GitHubAgents(req)
}

// githubProxyEnv gives the env file lines that send gh and git through the
// GitHub proxy at jobsURL with the proxy token tok. Only gh (through its
// wrapper in the sandbox image, which reads GC_GH_PROXY and GC_GH_CA) and
// git requests to https://github.com/ use the proxy and its CA. All other
// programs in the sandbox do not.
func githubProxyEnv(jobsURL, tok string) []byte {
	proxy := jobsURL
	if u, err := url.Parse(jobsURL); err == nil && u.Host != "" {
		proxy = (&url.URL{Scheme: "http", User: url.UserPassword("x", tok), Host: u.Host}).String()
	}
	var b strings.Builder
	for _, kv := range [][2]string{
		{"GC_GH_PROXY", proxy},
		{"GC_GH_CA", githubCAPath},
		{"GIT_CONFIG_COUNT", "2"},
		{"GIT_CONFIG_KEY_0", "http.https://github.com/.proxy"},
		{"GIT_CONFIG_VALUE_0", proxy},
		{"GIT_CONFIG_KEY_1", "http.https://github.com/.sslCAInfo"},
		{"GIT_CONFIG_VALUE_1", githubCAPath},
	} {
		b.WriteString(kv[0] + "=" + shellQuote(kv[1]) + "\n")
	}
	return []byte(b.String())
}

// envFileFor builds the run env file of prog: request env (minus the
// envpolicy denylist), the telemetry-off values and the broker tokens, every
// value shell-quoted. The denylist is the same as in claude-shim; the broker
// applies it again so a shim cannot set a denied key. Only a claude run gets
// the Claude token (the other programs get their login file, see
// putLogin).
func (m *Manager) envFileFor(ctx context.Context, req wire.RunRequest, prog string) ([]byte, error) {
	var cc string
	if prog == wire.ProgramClaude {
		cc = m.claudeToken()
		if cc == "" {
			return nil, &NoSignInError{Program: prog}
		}
	}
	var forbiddenPrefixes []string
	if req.TaskTool {
		if _, relayEnv := m.cfg.Relay(req.Key); relayEnv != "" {
			if p, _, ok := strings.Cut(relayEnv, "_"); ok && p != "" {
				forbiddenPrefixes = append(forbiddenPrefixes, p+"_")
			}
		}
		if p := wire.LegacyEnvPrefix(req.Key); p != "" && !slices.Contains(forbiddenPrefixes, p) {
			forbiddenPrefixes = append(forbiddenPrefixes, p)
		}
	}
	env := map[string]string{}
	for k, v := range req.Env {
		if !envpolicy.ValidName(k) {
			return nil, &BadRequestError{fmt.Errorf("invalid env name %q", k)}
		}
		for _, p := range forbiddenPrefixes {
			if strings.HasPrefix(k, p) {
				return nil, &BadRequestError{fmt.Errorf("env %q is not permitted with task_tool", k)}
			}
		}
		if envpolicy.Denied(k) {
			continue
		}
		env[k] = v
	}
	maps.Copy(env, envpolicy.TelemetryOff)
	if cc != "" {
		env["CLAUDE_CODE_OAUTH_TOKEN"] = cc
	}
	if prog == wire.ProgramCodex {
		env[codexRefreshURLEnv] = codexRefreshURLOff
	}
	if !req.TaskTool {
		if u, name := m.cfg.Relay(req.Key); u != "" {
			env[name] = u
		}
	}
	has, err := m.Code.Has(req.Key, req.AgentName)
	switch {
	case err != nil:
		return nil, err
	case has && m.githubProxyFor(req):
		// The real token stays in the broker (see githubProxyEnv).
		env["GH_TOKEN"] = GitHubTokenPlaceholder
	case has:
		// With no proxy, the run has one account: the one for its repository.
		repo := ""
		if req.Repo != nil {
			repo = req.Repo.Name
		}
		c, err := m.Code.PickToKeep(ctx, req.Key, req.AgentName, repo)
		if err != nil {
			return nil, err
		}
		env["GH_TOKEN"] = c.Token
	}
	names := make([]string, 0, len(env))
	for k := range env {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, k := range names {
		b.WriteString(k + "=" + shellQuote(env[k]) + "\n")
	}
	return []byte(b.String()), nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func quoteArgs(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shellQuote(a)
	}
	return strings.Join(q, " ")
}

// codexAuthLink links the task auth.json to the link in the key home, so
// no token is in the work volume. It runs only when both are there.
const codexAuthLink = `{ [ -z "${CODEX_HOME:-}" ] || [ ! -f "$HOME/.codex/auth.json" ] || ln -sfn "$HOME/.codex/auth.json" "$CODEX_HOME/auth.json"; } && `

// programCommand sources and removes the env file, then runs prog (a
// program from wire.ProgramOf) with argv in cwd. prep is shell text that runs
// in cwd before the program: "" or commands that end with " && ".
func programCommand(file, cwd string, argv []string, prog, prep string) string {
	f := shellQuote(file)
	cmd := "set -a; . " + f + "; rm -f " + f + "; set +a; " + loginLink(prog) + "cd " + shellQuote(cwd) + " && " + prep
	switch prog {
	case wire.ProgramCodex:
		cmd += codexAuthLink + "exec codex"
	case wire.ProgramAgy, wire.ProgramGrok:
		cmd += "exec " + prog
	default:
		cmd += "exec claude"
	}
	if len(argv) > 0 {
		cmd += " " + quoteArgs(argv)
	}
	return cmd
}

func randomID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// prepareHome makes <HomeRoot>/<keyID> a real dir (not a symlink), mode 0700,
// owned by the sandbox uid/gid. With cleanStale (no run of the key is active)
// it also removes the env files that an older version left there.
func (m *Manager) prepareHome(keyID string, cleanStale bool) error {
	if err := os.MkdirAll(m.cfg.HomeRoot, 0o755); err != nil {
		return err
	}
	home := filepath.Join(m.cfg.HomeRoot, keyID)
	st, err := os.Lstat(home)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(home, 0o700); err != nil {
			return err
		}
		st, err = os.Lstat(home)
	}
	if err != nil {
		return err
	}
	if !st.IsDir() { // Lstat: a symlink is not a dir
		return fmt.Errorf("%s is not a directory (symlink or file)", home)
	}
	if err := os.Chmod(home, 0o700); err != nil {
		return err
	}
	if uid, gid, ok := fileOwner(st); !ok || uid != m.cfg.SandboxUID || gid != m.cfg.SandboxGID {
		if err := os.Lchown(home, m.cfg.SandboxUID, m.cfg.SandboxGID); err != nil {
			return fmt.Errorf("%s must be owned by %d:%d: %w", home, m.cfg.SandboxUID, m.cfg.SandboxGID, err)
		}
	}
	if cleanStale {
		return removeEnvFiles(filepath.Join(home, ".gc", "*.env"))
	}
	return nil
}

// CleanStaleEnv removes every run env file under HomeRoot. An older version put
// them there; now they are in the memory of the sandbox. Call it at startup,
// before any run exists. The files of the runs in the list stay: such a program
// can be at its start.
func (m *Manager) CleanStaleEnv() error {
	var keep []string
	for _, r := range m.loadRuns() {
		keep = append(keep, r.ID+".env")
	}
	return removeEnvFiles(filepath.Join(m.cfg.HomeRoot, "*", ".gc", "*.env"), keep...)
}

func removeEnvFiles(pattern string, keep ...string) error {
	files, err := filepath.Glob(pattern)
	if err != nil {
		return err
	}
	for _, f := range files {
		if slices.Contains(keep, filepath.Base(f)) {
			continue
		}
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// isNotFound reports an OpenSandbox HTTP 404.
func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == 404
}

// deleteSandbox deletes a sandbox; one that is already gone (404) is a success.
func (m *Manager) deleteSandbox(ctx context.Context, id string) error {
	if err := m.sb.Delete(ctx, id); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

// ready is Ready, also for a manager with no such hook.
func (m *Manager) ready(program string) error {
	if m.Ready == nil {
		return nil
	}
	return m.Ready(program)
}
