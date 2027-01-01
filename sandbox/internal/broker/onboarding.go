package broker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The onboarding: the steps from a new installation to the first run that
// passed (the core part), and then the optional parts. The broker computes the
// state of each step from real checks each time. It keeps only what it cannot
// find again: the checks of the Docker host (scripts/onboard.sh sends them), the
// skip of the GitHub step, the choice for each optional part, the result of the
// first run, and the last report of the command groundcrew.

// The IDs of the steps, in the order of the page.
const (
	stepEngine       = "engine"
	stepSettings     = "settings"
	stepImages       = "images"
	stepServices     = "services"
	stepSandboxCheck = "sandbox_check"
	stepSignIn       = "sign_in"
	stepGitHub       = "github"
	stepFirstRun     = "first_run"
)

// The fixed parts. Task platforms add their own optional parts from the
// registry (Platforms), using each platform's name as part ID.
const (
	partCore  = "core"
	partMacos = "macos"
)

// The choices for an optional part.
const (
	choiceYes = "yes"
	choiceNo  = "no"
)

// partByFiles is the text for a part that is set up by files.
const partByFiles = "The files of this installation set up this part."

// partHasMac is the text when a Mac on the page holds the part macos open.
const partHasMac = "There is a Mac in the list. To stop, remove it on the page Machines first."

// The states of a step. "ask" is a question that can wait: the person did not
// choose an optional part, or refuse it.
const (
	stepAsk     = "ask"
	stepDone    = "done"
	stepTodo    = "todo"
	stepRunning = "running"
	stepFailed  = "failed"
	stepSkipped = "skipped"
	stepOld     = "old"
)

var (
	// hostSteps are the steps that the script on the Docker host checks.
	hostSteps = []string{stepEngine, stepSettings, stepImages, stepServices}
	// hostStates are the states that the script can give.
	hostStates = []string{stepDone, stepTodo, stepFailed, stepOld, stepRunning}
	// firstRunPrograms are the programs that can do the first run.
	firstRunPrograms = []string{wire.ProgramClaude, wire.ProgramCodex}
)

// FirstRunPrompt is the task of the first run.
const FirstRunPrompt = "Write the file hello.txt in the current folder. It must have only one short sentence: say which program you are and that you work in a sandbox."

const (
	firstRunFile = "hello.txt"
	// firstRunShown is how many of the last output lines the page Setup shows.
	firstRunShown = 200
	// firstRunLines is how many of the last output lines the state file keeps.
	firstRunLines = 50
	// firstRunLook is the time between two looks for the end of a first run.
	firstRunLook = time.Second
	// hostTextMax bounds each text of the host checks.
	hostTextMax = 300
	// hostAddressMax is how many addresses of the Docker host are kept.
	hostAddressMax = 8
)

// StepView is one step of the onboarding.
type StepView struct {
	ID     string `json:"id"`
	Part   string `json:"part"`
	Who    string `json:"who"` // terminal, groundcrew, person
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	Say    string `json:"say,omitempty"`   // what an agent tells the person
	Do     string `json:"do,omitempty"`    // the command that does the step
	Where  string `json:"where,omitempty"` // where the command runs
	// Output has the last lines of a check job that failed, with no secret and no
	// address.
	Output string `json:"output,omitempty"`
	// Act is the action of the page that does the step (add_adapter). Empty: none.
	Act string `json:"act,omitempty"`
	// Progress is the download of a step that runs. nil: none.
	Progress *StepProgress `json:"progress,omitempty"`
	// Source is where the GitHub token, or the yes for an optional part, comes
	// from: "page" or "file".
	Source string `json:"source,omitempty"`
}

// StepProgress has the bytes of a download.
type StepProgress struct {
	Done  int64 `json:"done"`
	Total int64 `json:"total"`
}

// actAddAdapter is the action POST /api/platforms/{platform}/adapter.
const actAddAdapter = "add_adapter"

// EngineView is the container engine of the Docker host.
type EngineView struct {
	Name   string `json:"name"`
	Tested bool   `json:"tested"`
}

// HostChecks are the checks that scripts/onboard.sh does on the Docker host.
type HostChecks struct {
	Engine EngineView `json:"engine"`
	Repo   string     `json:"repo"` // the commit of the repository folder
	Steps  []StepView `json:"steps"`
	// Addresses are the LAN addresses (IPv4), the best one first.
	Addresses []string `json:"addresses,omitempty"`
	// Download is there while the install gets the sandbox image.
	Download *DownloadReport `json:"download,omitempty"`
	// Missing are the programs that the install could not get.
	Missing []string `json:"missing,omitempty"`
}

// FileView is a file that a run made.
type FileView struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	// Text is the first line of the file, cut and with no secret. An agent wrote
	// it: the page shows it only as text.
	Text string `json:"text,omitempty"`
}

// OnboardingView is the data of the page Setup.
type OnboardingView struct {
	Version string      `json:"version"`
	Engine  *EngineView `json:"engine"` // nil: no host checks
	Next    *string     `json:"next"`   // see nextStep
	Steps   []StepView  `json:"steps"`
	// ActiveRuns is the number of runs in all sandboxes.
	ActiveRuns int `json:"active_runs"`
	// AgentSeen is the time of the last host checks.
	AgentSeen    *time.Time   `json:"agent_seen"`
	FirstRun     *PageRunView `json:"first_run"`
	FirstRunFile *FileView    `json:"first_run_file"`
	// FirstRunPrompt is the task that the first run gives to the program.
	FirstRunPrompt string `json:"first_run_prompt"`
	// Flow tells if the portal opens on the onboarding.
	Flow   bool        `json:"flow"`
	Client *ClientView `json:"client"` // nil: no report yet
	// Addresses are the LAN addresses of the Docker host, for the join of a Mac.
	Addresses []string     `json:"addresses"`
	Mac       *MacPartView `json:"mac"` // nil: there is no Mac
	// GitHub is what GitHub told about the shared GitHub token. nil: there is
	// no token, or no good answer of GitHub about it.
	GitHub *GitHubView `json:"github"`
	// Commands are the commands of the Docker host that the page shows.
	Commands CommandsView `json:"commands"`
	// Download is the download of the sandbox image. nil: there is none.
	Download *DownloadView `json:"download"`
}

// GitHubView is what GitHub told about the shared GitHub token: its end time
// and the repositories that it reaches. It has no token.
type GitHubView struct {
	Way   string `json:"way,omitempty"`   // app, or "" for a token
	Login string `json:"login,omitempty"` // the GitHub user of the token
	// Ends is the end time of the token. nil: no end, or GitHub did not tell it.
	Ends *time.Time `json:"ends"`
	// EndsSoon: the token ends in the next 14 days.
	EndsSoon bool `json:"ends_soon"`
	// ReposKnown: GitHub gave the list of the repositories.
	ReposKnown bool     `json:"repos_known"`
	Repos      []string `json:"repos"`      // the first names, 20 at most
	RepoCount  int      `json:"repo_count"` // the repositories on the first page of GitHub (100 at most)
	MoreRepos  bool     `json:"more_repos"` // GitHub has more than RepoCount
}

// gitHubView gives the GitHubView of the shared token. It makes no request.
func (s *OnboardingService) gitHubView() *GitHubView {
	token, err := s.Store.Get(secretGitHubToken)
	if err != nil {
		if a, ok := s.codeAccount(); ok && a.ReposKnown {
			v := &GitHubView{Way: strings.TrimPrefix(a.Way, wayToken), Login: a.Owner, Ends: a.Ends, EndsSoon: a.EndsSoon, ReposKnown: true, Repos: []string{}, RepoCount: a.RepoCount, MoreRepos: a.MoreRepos && a.App == nil}
			for _, r := range a.Repos {
				v.Repos = append(v.Repos, r.Name)
			}
			return v
		}
		return nil
	}
	info, known := s.GitHub.Info(token)
	if !known {
		return nil
	}
	v := &GitHubView{Ends: info.Ends, ReposKnown: info.ReposKnown, Repos: info.Repos, RepoCount: info.RepoCount, MoreRepos: info.MoreRepos}
	if v.Repos == nil {
		v.Repos = []string{}
	}
	if id, ok := s.GitHub.Identity(token); ok {
		v.Login = id.Name
	}
	v.EndsSoon = info.Ends != nil && s.now().Add(ghTokenSoon).After(*info.Ends)
	return v
}

// ClientReport is what the command groundcrew tells about itself.
type ClientReport struct {
	CLI          string `json:"cli"`           // the version of the command
	Skill        string `json:"skill"`         // the version of the installed skill; empty: none
	SkillCurrent string `json:"skill_current"` // the version of the skill of the command
}

// ClientView is the last client report.
type ClientView struct {
	ClientReport
	Seen time.Time `json:"seen"`
}

// OnboardingService computes the steps and keeps the state file.
type OnboardingService struct {
	File   string // the state file ("" keeps no file)
	A      *Admin
	Store  *Secrets // the secret store
	GitHub *GitHubCheck
	Runs   *PageRuns
	Now    func() time.Time // nil: time.Now
	// HasMac tells if the files of the installation (.env and secrets/) set up
	// the macos part. nil: no.
	HasMac func() bool
	// MacOnPage tells if the person added a Mac on the page. nil: no.
	MacOnPage func() bool
	// MacPart gives the Mac of the steps. nil: no Mac.
	MacPart func() *MacPartView
	// MacSteps gives the steps of the part macos after its question, in the order
	// of the page. The service sets their Part. nil: no steps. It must not wait:
	// each view calls it.
	MacSteps func() []StepView
	// Log writes a fault of the service. nil: log.Printf.
	Log func(format string, args ...any)

	mu      sync.Mutex
	loaded  bool
	checked bool // this service started a program check
	st      onboardingState
	// lastHost is st.Host for a reader that must not wait for mu (nil: not loaded).
	lastHost atomic.Pointer[HostChecks]
	since    map[string]time.Time // last Page.Since per platform
}

// firstTaskState is the persisted first-task outcome for one task platform.
type firstTaskState struct {
	State string    `json:"state,omitempty"` // "", passed, failed, not_started
	Exit  int       `json:"exit,omitempty"`
	At    time.Time `json:"at,omitzero"`
}

// onboardingState is the state file.
type onboardingState struct {
	Host *HostChecks `json:"host,omitempty"`
	// AgentSeen is the time when a caller sent the host checks.
	AgentSeen     *time.Time `json:"agent_seen,omitempty"`
	GitHubSkipped bool       `json:"github_skipped"`
	// FlowOpen tells if the portal opens on the onboarding. nil: the person did not
	// leave it and did not start a first run since this value is there (see flowOpen).
	FlowOpen *bool `json:"flow_open,omitempty"`
	// Parts is the choice (yes or no) for each optional part. A change makes a
	// new map, so a copy of the state can be read with no lock.
	Parts    map[string]string `json:"parts,omitempty"`
	FirstRun *firstRunState    `json:"first_run,omitempty"`
	Client   *ClientView       `json:"client,omitempty"`
	// FirstTasks keeps the result of the first task of each platform with
	// CapTaskState. A change makes a new map.
	FirstTasks map[string]firstTaskState `json:"first_tasks,omitempty"`
	// Multica is the state of a broker that had Multica inside. load moves the
	// result of the first issue to FirstTasks, and the command "import" of the
	// adapter reads the rest.
	Multica json.RawMessage `json:"multica,omitempty"`
	// Macs has the results of the check of each Mac. A change makes a new map.
	Macs map[string]macState `json:"macs,omitempty"`
}

// firstRunState is the last first run. The result stays when the work folder
// of the run is deleted.
type firstRunState struct {
	Run       PageRunView `json:"run"`
	FileBytes int64       `json:"file_bytes"` // 0: the file is not there, or it is empty
	FileText  string      `json:"file_text,omitempty"`
}

// done tells if the run passed and made its file.
func (f *firstRunState) done() bool { return f != nil && f.Run.State == "done" && f.FileBytes > 0 }

// flowOpen tells if the portal opens on the onboarding: from a new installation until
// the person leaves it or finishes it. An installation of an earlier version has no
// value, and it does not show the onboarding when its first run passed.
func (st onboardingState) flowOpen() bool {
	if st.FlowOpen != nil {
		return *st.FlowOpen
	}
	return !st.FirstRun.done()
}

// errBadInput says that the person gave a value that is not good.
type errBadInput string

func (e errBadInput) Error() string { return string(e) }

// errNoSignIn says that the program has no good sign-in.
type errNoSignIn string

func (e errNoSignIn) Error() string { return string(e) }

// errPartDone says that a part cannot be refused now.
type errPartDone string

func (e errPartDone) Error() string { return string(e) }

func (s *OnboardingService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// logf writes a line to the log of the service.
func (s *OnboardingService) logf(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
		return
	}
	log.Printf(format, args...)
}

// load reads the state file once. s.mu is held.
func (s *OnboardingService) load() {
	if s.loaded {
		return
	}
	s.loaded = true
	defer func() { s.lastHost.Store(cmp.Or(s.st.Host, &HostChecks{})) }()
	if s.File == "" {
		return
	}
	b, err := os.ReadFile(s.File)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			setAside(s.File, err, s.logf)
		}
		return
	}
	var st onboardingState
	if err := json.Unmarshal(b, &st); err != nil {
		setAside(s.File, err, s.logf)
		return
	}
	if _, moved := st.FirstTasks[key.PlatformMultica]; !moved && st.Multica != nil {
		var old struct {
			Issue string `json:"issue"`
			Exit  int    `json:"exit"`
		}
		_ = json.Unmarshal(st.Multica, &old)
		ft := firstTaskState{State: old.Issue, Exit: old.Exit}
		if ft.State == "found" { // it found the sandbox of an issue
			ft.State = "passed"
		}
		if st.FirstTasks == nil {
			st.FirstTasks = map[string]firstTaskState{}
		}
		st.FirstTasks[key.PlatformMultica] = ft
	}
	s.st = st
}

// save writes the state file. s.mu is held.
func (s *OnboardingService) save() error {
	if s.File == "" {
		return nil
	}
	b, err := json.MarshalIndent(s.st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.File), 0o700); err != nil {
		return err
	}
	tmp := s.File + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.File)
}

// saveLog is save for a caller that continues without the file. s.mu is held.
func (s *OnboardingService) saveLog() {
	if err := s.save(); err != nil {
		s.logf("onboarding: %v", err)
	}
}

// SetHost keeps the host checks. It drops each step that is not a step of the
// Docker host, and each state that the script cannot give. When no step stays,
// it refuses the checks and the earlier checks stay.
func (s *OnboardingService) SetHost(h HostChecks) error {
	h.Engine.Name, h.Repo = safetext.Cut(h.Engine.Name, hostTextMax), safetext.Cut(strings.TrimSpace(h.Repo), hostTextMax)
	var steps []StepView
	for _, st := range h.Steps {
		if slices.Contains(hostSteps, st.ID) && slices.Contains(hostStates, st.State) {
			steps = append(steps, StepView{ID: st.ID, State: st.State, Detail: safetext.Cut(st.Detail, hostTextMax)})
		}
	}
	if len(steps) == 0 {
		return errBadInput("The host checks have no step.")
	}
	h.Steps = steps
	h.Addresses = lanAddresses(h.Addresses)
	h.Missing = slices.DeleteFunc(slices.Clone(h.Missing), func(p string) bool { return !slices.Contains(checkPrograms, p) })
	now := s.now().UTC()
	s.mu.Lock()
	s.load()
	before := s.lastHost.Load().Download
	h.Download = h.nextDownload(before, now)
	s.st.Host, s.st.AgentSeen = &h, &now
	s.lastHost.Store(&h)
	s.saveLog()
	s.mu.Unlock()
	if before != nil && h.Download == nil && s.A.Settings != nil && s.A.Settings.Check != nil {
		// A result of before the download says nothing about this sandbox.
		s.A.Settings.Check.Start(context.Background())
	}
	return nil
}

// lanAddresses gives the IPv4 addresses of list that another computer can use.
func lanAddresses(list []string) []string {
	var out []string
	for _, a := range list {
		ip, err := netip.ParseAddr(a)
		if err == nil && ip.Is4() && ip.IsGlobalUnicast() && !slices.Contains(out, a) && len(out) < hostAddressMax {
			out = append(out, a)
		}
	}
	return out
}

// HostAddresses gives the LAN addresses of the Docker host from the last host
// checks.
func (s *OnboardingService) HostAddresses() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if s.st.Host == nil {
		return []string{}
	}
	return append([]string{}, s.st.Host.Addresses...)
}

// SetClient keeps the report of the command groundcrew and the time of it.
func (s *OnboardingService) SetClient(c ClientReport) error {
	for _, v := range []string{c.CLI, c.Skill, c.SkillCurrent} {
		if !clientTextRe.MatchString(v) {
			return errBadInput("Each value of the client report must be at most 40 characters of A-Z, a-z, 0-9, ., _ and -.")
		}
	}
	seen := s.now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	s.st.Client = &ClientView{c, seen}
	s.saveLog()
	return nil
}

// SetGitHub saves the GitHub token when GitHub accepts it.
func (s *OnboardingService) SetGitHub(ctx context.Context, token string) error {
	token, err := safetext.Token(token)
	if err != nil {
		return errBadInput(err.Error())
	}
	if err := s.GitHub.Check(ctx, token); err != nil {
		return errBadInput(err.Error())
	}
	if err := s.A.M.Code.SetFirst(token); err != nil {
		return err
	}
	s.logf("onboarding: the owner gave a GitHub token")
	// The token is saved and works, so a fault of the state file is not a
	// fault of the person's step.
	if err := s.SkipGitHub(false); err != nil {
		s.logf("onboarding: the skip of the GitHub step was not removed: %v", err)
	}
	return nil
}

// RemoveGitHub deletes the GitHub token of the secret store. It is not an
// error when there is none. A token file that a person put in the secrets
// folder stays, and the store takes it again.
func (s *OnboardingService) RemoveGitHub() error {
	if err := s.Store.Delete(secretGitHubToken); err != nil {
		return err
	}
	s.logf("onboarding: the owner removed the GitHub token")
	return s.A.M.Code.tokenGone()
}

// gitHubSource gives where the shared GitHub token of the secret store comes
// from: "file" when it is the content of the file gh_pat that a person put in
// the secrets folder, "page" for each other token, or "" (there is none). A
// token that cannot be read is there also.
func (s *OnboardingService) gitHubSource() string {
	v, err := s.Store.Get(secretGitHubToken)
	switch {
	case v == "" && (err == nil || errors.Is(err, os.ErrNotExist)):
		return ""
	case s.Store.FromHand(secretGitHubToken):
		return "file"
	}
	return "page"
}

// codeAccount gives the code account that the GitHub step shows when there is no shared
// token: one that works, else the first one.
func (s *OnboardingService) codeAccount() (CodeAccountView, bool) {
	var out []CodeAccountView
	for _, a := range s.A.M.Code.Accounts() {
		if a.ID != firstCodeAccount {
			out = append(out, s.A.M.Code.view(a))
		}
	}
	if len(out) == 0 {
		return CodeAccountView{}, false
	}
	return out[max(0, slices.IndexFunc(out, func(a CodeAccountView) bool { return a.State == codeOK }))], true
}

// SkipGitHub records if the person skips the GitHub step. It does not delete a
// token.
func (s *OnboardingService) SkipGitHub(skip bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	old := s.st.GitHubSkipped
	s.st.GitHubSkipped = skip
	if err := s.save(); err != nil {
		s.st.GitHubSkipped = old
		return err
	}
	return nil
}

// SetFlow records if the portal opens on the onboarding.
func (s *OnboardingService) SetFlow(open bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	old := s.st.FlowOpen
	s.st.FlowOpen = &open
	if err := s.save(); err != nil {
		s.st.FlowOpen = old
		return err
	}
	return nil
}

// setFirstTask replaces the map entry for platform with copy-on-write so
// readers of a copied state see no mutation. s.mu is held.
func (s *OnboardingService) setFirstTask(platform string, ft firstTaskState) {
	next := make(map[string]firstTaskState, len(s.st.FirstTasks)+1)
	for k, v := range s.st.FirstTasks {
		next[k] = v
	}
	next[platform] = ft
	s.st.FirstTasks = next
}

// platformSince gives the latest known Page.Since for platform.
func (s *OnboardingService) platformSince(platform string) time.Time {
	var since time.Time
	if s.A != nil {
		since = s.A.platformPages().Since(platform)
	}
	s.mu.Lock()
	if t := s.since[platform]; t.After(since) {
		since = t
	}
	s.mu.Unlock()
	return since
}

// PlatformSince records a platform's Page.Since and clears any first-task
// result recorded before it so old connections do not count for new ones.
func (s *OnboardingService) PlatformSince(platform string, since time.Time) {
	if since.IsZero() {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if s.since == nil {
		s.since = map[string]time.Time{}
	}
	if since.After(s.since[platform]) {
		s.since[platform] = since
	}
	if rec, ok := s.st.FirstTasks[platform]; ok && rec.State != "" && rec.At.Before(since) {
		s.setFirstTask(platform, firstTaskState{})
		s.saveLog()
	}
}

// FirstTask reports the core-tracked first-task state for platform.
func (s *OnboardingService) FirstTask(platform string) adapter.FirstTask {
	if s.A == nil || s.A.Platforms == nil {
		return adapter.FirstTask{}
	}
	pl, ok := s.A.Platforms.get(platform)
	if !ok {
		return adapter.FirstTask{}
	}
	since := s.platformSince(platform)
	s.mu.Lock()
	s.load()
	rec, hasRec := s.st.FirstTasks[platform]
	if hasRec && rec.State != "" && !since.IsZero() && rec.At.Before(since) {
		rec = firstTaskState{}
		s.setFirstTask(platform, rec)
		s.saveLog()
	}
	if !hasRec && pl.On() {
		if since.IsZero() && s.A.M != nil && s.A.M.hasTaskSandbox(platform, pl) {
			rec = firstTaskState{State: "passed"}
		} else {
			rec = firstTaskState{}
		}
		s.setFirstTask(platform, rec)
		s.saveLog()
	}
	s.mu.Unlock()
	if rec.State == "passed" {
		return adapter.FirstTask{State: "passed"}
	}
	for _, started := range s.A.taskRuns(platform, pl, key.Key{}) {
		if !started.Before(since) {
			return adapter.FirstTask{State: "running"}
		}
	}
	return adapter.FirstTask{State: rec.State, Exit: rec.Exit}
}

// RunEnded records the outcome of a finished run for platforms with CapTaskState.
func (s *OnboardingService) RunEnded(k key.Key, _ string, exit int) {
	if s.A == nil || s.A.Platforms == nil {
		return
	}
	pl := s.A.Platforms.Of(k)
	if !pl.Has(k.Kind, adapter.CapTaskState) || !pl.On() {
		return
	}
	since := s.platformSince(k.Platform)
	for _, started := range s.A.taskRuns(k.Platform, pl, k) {
		if started.Before(since) {
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	rec := s.st.FirstTasks[k.Platform]
	if rec.State == "passed" && (since.IsZero() || !rec.At.Before(since)) {
		return
	}
	next := firstTaskState{At: s.now().UTC()}
	if exit == 0 {
		next.State = "passed"
	} else {
		next.State, next.Exit = "failed", exit
	}
	s.setFirstTask(k.Platform, next)
	s.saveLog()
}

// StartFailed records that a run of a CapTaskState kind failed to start.
func (s *OnboardingService) StartFailed(k key.Key) {
	if s.A == nil || s.A.Platforms == nil {
		return
	}
	pl := s.A.Platforms.Of(k)
	if !pl.Has(k.Kind, adapter.CapTaskState) || !pl.On() {
		return
	}
	since := s.platformSince(k.Platform)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	rec := s.st.FirstTasks[k.Platform]
	if rec.State == "passed" && (since.IsZero() || !rec.At.Before(since)) {
		return
	}
	s.setFirstTask(k.Platform, firstTaskState{State: "not_started", At: s.now().UTC()})
	s.saveLog()
}

// taskRuns gives the start time of each active run of platform whose kind has
// CapTaskState. When k is non-zero, only runs of k are returned.
func (a *Admin) taskRuns(platform string, pl Platform, k key.Key) []time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []time.Time
	for _, wr := range a.runs {
		if wr.key.Platform == platform && pl.Has(wr.key.Kind, adapter.CapTaskState) && (k == key.Key{} || wr.key == k) {
			out = append(out, wr.since)
		}
	}
	return out
}

// hasTaskSandbox reports whether any sandbox exists for platform with a kind
// that has CapTaskState.
func (m *Manager) hasTaskSandbox(platform string, pl Platform) bool {
	for _, s := range m.sandboxStates(nil) {
		if s.key.Platform == platform && pl.Has(s.key.Kind, adapter.CapTaskState) {
			return true
		}
	}
	return false
}

// optionalPart is a part that the person chooses or refuses.
type optionalPart struct {
	id, name string
	byFiles  func() bool             // nil: no
	files    string                  // what set up the part; empty: partByFiles
	onPage   func() bool             // the page connected the part; nil: no
	keeps    string                  // why a part that the page connected cannot get a no
	away     func() (StepView, bool) // platform does not answer; nil: never
	steps    func() []StepView       // the steps after the question; nil: none
	about    string                  // what the part is for, for the question
	act      func() string           // the action that says yes and does the first step; nil: none
}

func (p optionalPart) setByFiles() bool { return p.byFiles != nil && p.byFiles() }

func (p optionalPart) filesText() string { return cmp.Or(p.files, partByFiles) }

func (p optionalPart) connected() bool { return p.onPage != nil && p.onPage() }

func (p optionalPart) isAway() (StepView, bool) {
	if p.away == nil {
		return StepView{}, false
	}
	return p.away()
}

func (p optionalPart) moreSteps() []StepView {
	if p.steps == nil {
		return nil
	}
	return p.steps()
}

func (p optionalPart) firstAct() string {
	if p.act == nil {
		return ""
	}
	return p.act()
}

// cardDetail extracts the one-line step detail of c without leaking addresses.
func cardDetail(c adapter.Card) string {
	for _, ln := range c.Lines {
		if ln.Kind == "error" && ln.URL == "" && ln.Text != "" {
			return safetext.Addresses(ln.Text)
		}
	}
	if len(c.Fields) == 0 {
		for _, ln := range c.Lines {
			if ln.Kind == "" && ln.URL == "" && ln.Text != "" {
				return safetext.Addresses(ln.Text)
			}
		}
	}
	return ""
}

func cardToStep(platform string, c adapter.Card) StepView {
	return StepView{
		ID:     platform + "_" + c.ID,
		Who:    c.Who,
		State:  c.State,
		Detail: cardDetail(c),
		Say:    c.Say,
	}
}

// adapterAbout tells what an adapter is for, before the owner adds it. It is not in the
// manifest: a broker of an older version that comes back refuses a manifest with a new field.
var adapterAbout = map[string]string{
	"multica":       "Connects the Multica that you already run. This does not install Multica.",
	"github-issues": "Agents start from an issue in your repository. You need a GitHub token.",
}

func aboutAdapter(name, title string) string {
	return cmp.Or(adapterAbout[name], "Connect "+title+" so its tasks run in Groundcrew sandboxes.")
}

// addPart is a platform whose adapter is not installed. After its one step, it is an
// installedPart.
func (s *OnboardingService) addPart(pl Platform) optionalPart {
	return optionalPart{
		id: pl.Name(), name: pl.Title(), about: aboutAdapter(pl.Name(), pl.Title()),
		steps: func() []StepView { return []StepView{s.addStep(pl)} },
		act: func() string {
			if s.A.Helper.Here() {
				return actAddAdapter
			}
			return ""
		},
	}
}

// addStep is the step that starts the adapter of a platform: a click when the setup
// helper is there, or a command. While the helper works, it shows the progress.
func (s *OnboardingService) addStep(pl Platform) StepView {
	v := StepView{
		ID: pl.Name() + "_add", Who: "terminal", State: stepTodo,
		Do: s.A.Commands.PlatformAdd(pl.Name()), Where: "the Docker host",
		Detail: "This starts the adapter of " + pl.Title() + ". Then the next steps come here.",
	}
	w := s.A.Helper.Work(pl.Name())
	if w != nil && w.Action == helperAdd && w.State == stepRunning {
		return s.workStep(v.ID, w)
	}
	if s.A.Helper.Here() {
		v.Who, v.Act = "person", actAddAdapter
	}
	if w != nil && w.Action == helperAdd {
		v.State, v.Detail, v.Output = stepFailed, w.Text, w.Output
	}
	return v
}

// workStep is a step that the setup helper does now.
func (s *OnboardingService) workStep(id string, w *AdapterWork) StepView {
	v := StepView{ID: id, Who: "groundcrew", State: stepRunning, Detail: w.Text}
	if w.Total > 0 {
		v.Progress = &StepProgress{Done: w.Done, Total: w.Total}
	}
	return v
}

// installedPart is a platform whose adapter is installed. Its cards are the steps.
func (s *OnboardingService) installedPart(pl Platform) optionalPart {
	name, title := pl.Name(), pl.Title()
	return optionalPart{
		id: name, name: title, files: "The adapter of " + title + " is installed.",
		byFiles: func() bool { return true },
		away: func() (StepView, bool) {
			v := s.A.platformPages().viewFor(pl)
			if w := v.Adapter; w != nil && w.Action == helperRemove && w.State == stepRunning {
				st := s.workStep(name, w)
				st.Part = name
				return st, true
			}
			// The setup helper adds it now, or that failed: this is the step.
			if v.Connected || v.Adapter != nil && v.Adapter.Action == helperAdd {
				return StepView{}, false
			}
			detail := "The adapter of " + title + " does not answer"
			if v.AwaySince != nil {
				detail += " since " + v.AwaySince.UTC().Format("15:04")
			}
			detail += ". The tasks continue."
			return StepView{
				ID:     name,
				Part:   name,
				Who:    "groundcrew",
				State:  stepFailed,
				Detail: detail,
				Say:    "The adapter of " + title + " does not answer. To see the cause, read the log on the Docker host: " + s.A.Commands.Logs(name+"-adapter") + ".",
			}, true
		},
		steps: func() []StepView {
			v := s.A.platformPages().viewFor(pl)
			if v.Adapter != nil && v.Adapter.Action == helperAdd {
				return []StepView{s.addStep(pl)}
			}
			if !v.Connected || v.Page == nil {
				return nil
			}
			out := make([]StepView, 0, len(v.Page.Cards))
			for _, c := range v.Page.Cards {
				out = append(out, cardToStep(name, c))
			}
			return out
		},
	}
}

// optionalParts gives the parts that have a question, in the order of the page.
func (s *OnboardingService) optionalParts() []optionalPart {
	var out []optionalPart
	if s.A != nil && s.A.Platforms != nil {
		for _, pl := range s.A.Platforms.All() {
			if _, ok := pl.(Pager); ok {
				out = append(out, s.installedPart(pl))
			}
		}
		for _, pl := range s.A.Platforms.Addable() {
			out = append(out, s.addPart(pl))
		}
	}
	out = append(out, optionalPart{id: partMacos, name: "A Mac for iOS tests", byFiles: s.HasMac, onPage: s.MacOnPage, keeps: partHasMac, steps: s.MacSteps})
	return out
}

func partNamesError(parts []optionalPart) string {
	names := make([]string, len(parts))
	for i, p := range parts {
		names[i] = p.id
	}
	switch len(names) {
	case 0:
		return "There is no optional part."
	case 1:
		return "The part must be " + names[0] + "."
	default:
		return "The part must be " + strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1] + "."
	}
}

// SetPart records the choice of the person for an optional part. "no" is not
// permanent. It is refused for a part that is complete or set up by files.
func (s *OnboardingService) SetPart(part, choice string) error {
	parts := s.optionalParts()
	i := slices.IndexFunc(parts, func(p optionalPart) bool { return p.id == part })
	if i < 0 {
		return errBadInput(partNamesError(parts))
	}
	if choice != choiceYes && choice != choiceNo {
		return errBadInput("The choice must be yes or no.")
	}
	// The steps of a part can use the state, so this is before the lock.
	files, connected, steps := parts[i].setByFiles(), parts[i].connected(), parts[i].moreSteps()
	if w := s.A.Helper.Work(part); choice == choiceNo && w != nil {
		if w.State == stepRunning {
			return errBusy("The setup helper works on this adapter now.")
		}
		if !files {
			s.A.Helper.Forget(part)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	old := s.st.Parts
	if choice == choiceNo {
		if files {
			return errPartDone(parts[i].filesText())
		}
		if connected {
			return errPartDone(parts[i].keeps)
		}
		if old[part] == choiceYes && len(steps) > 0 && allClosed(steps) {
			return errPartDone("This part is complete.")
		}
	}
	s.st.Parts = map[string]string{part: choice}
	for k, v := range old {
		if k != part {
			s.st.Parts[k] = v
		}
	}
	if err := s.save(); err != nil {
		s.st.Parts = old
		return err
	}
	return nil
}

// ForgetPart takes the choice for an optional part away, so its question comes again.
func (s *OnboardingService) ForgetPart(part string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if s.st.Parts[part] == "" {
		return
	}
	s.st.Parts = maps.Clone(s.st.Parts)
	delete(s.st.Parts, part)
	if err := s.save(); err != nil {
		log.Printf("onboarding: the choice for %s cannot be deleted: %v", part, err)
	}
}

// StartFirstRun starts the first run with program. It returns before the run
// ends.
func (s *OnboardingService) StartFirstRun(program string) error {
	if !slices.Contains(firstRunPrograms, program) {
		return errBadInput("The program must be claude or codex.")
	}
	if err := s.Ready(program); err != nil {
		return err
	}
	if !goodSignIn(s.signIns()[program]) {
		return errNoSignIn(program + " has no good sign-in. Connect it first.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if f := s.firstRun(); f != nil && f.Run.State == "running" {
		return errBusy("a first run is active")
	}
	run, err := s.Runs.Start(PageRunSpec{Program: program, Agent: program, Prompt: FirstRunPrompt})
	if err != nil {
		return err
	}
	if s.st.FlowOpen == nil {
		// The end of this run must not close the onboarding: the person closes it.
		open := s.st.flowOpen()
		s.st.FlowOpen = &open
	}
	s.st.FirstRun = &firstRunState{Run: run}
	s.saveLog()
	go s.keepFirstRun(run.Task)
	return nil
}

// keepFirstRun waits for the end of the run of the task, so that the state
// file gets the result also when no page is open.
func (s *OnboardingService) keepFirstRun(task string) {
	for active := true; active; {
		time.Sleep(firstRunLook)
		s.mu.Lock()
		f := s.firstRun()
		active = f.Run.Task == task && f.Run.State == "running"
		s.mu.Unlock()
	}
}

// firstRun gives the last first run as it is now (nil: there is none). At the
// first look after the end of the run, it saves the result. s.mu is held.
func (s *OnboardingService) firstRun() *firstRunState {
	kept := s.st.FirstRun
	if kept == nil {
		return nil
	}
	now := *kept
	run, inMemory := s.Runs.Get(kept.Run.Task)
	// A later run that continues the task is not the first run.
	same := inMemory && run.Started.Equal(kept.Run.Started)
	if same {
		now.Run = lastLines(run, firstRunShown)
	}
	if kept.Run.State != "running" || same && run.State == "running" {
		return &now
	}
	switch {
	case same:
	case inMemory:
		// The task continued before this look at the end of the first run.
		if first, ok := s.Runs.firstEnd(kept.Run.Task); ok && first.Started.Equal(kept.Run.Started) {
			now.Run = lastLines(first, firstRunShown)
		} else {
			now.Run.State, now.Run.Error = "failed", "The result of the first run is not known."
		}
	default:
		now.Run.State, now.Run.Error = "failed", "The broker stopped."
	}
	now.FileBytes, _ = s.Runs.WorkFile(now.Run.Task, firstRunFile)
	now.FileText = s.Runs.WorkLine(now.Run.Task, firstRunFile)
	end := now
	end.Run = lastLines(end.Run, firstRunLines)
	s.st.FirstRun = &end
	s.saveLog()
	return &now
}

// lastLines gives v with only its last n output lines.
func lastLines(v PageRunView, n int) PageRunView {
	if more := len(v.Output) - n; more > 0 {
		v.Output, v.FirstLine = v.Output[more:], v.FirstLine+more
	}
	return v
}

// signIns gives the state of the sign-in of each first-run program.
func (s *OnboardingService) signIns() map[string]string {
	out := map[string]string{}
	for _, p := range firstRunPrograms {
		out[p] = "missing"
	}
	for _, l := range s.A.loginViews(s.now()) {
		if _, ok := out[l.Program]; ok {
			out[l.Program] = l.State
		}
	}
	return out
}

// goodSignIn tells if a program can work with a sign-in in this state. A
// sign-in that ends soon is good.
func goodSignIn(state string) bool { return state == statusOK || state == "ending" }

// View computes the steps. It does not wait for GitHub or for a check.
func (s *OnboardingService) View(_ context.Context) OnboardingView {
	s.mu.Lock()
	s.load()
	first := s.firstRun()
	st := s.st
	st.FirstRun = first // the run as it is now
	s.mu.Unlock()

	v := OnboardingView{Version: s.A.Version, AgentSeen: st.AgentSeen, ActiveRuns: len(s.A.runViews()), Client: st.Client, Addresses: s.HostAddresses(), FirstRunPrompt: FirstRunPrompt, Flow: st.flowOpen(), Commands: s.A.Commands.View()}
	if st.Host != nil {
		v.Engine, v.Download = &st.Host.Engine, st.Host.Download.view(s.now())
	}
	if first != nil {
		v.FirstRun = &first.Run
		if first.FileBytes > 0 {
			v.FirstRunFile = &FileView{Name: firstRunFile, Bytes: first.FileBytes, Text: first.FileText}
		}
	}
	v.Steps = s.coreSteps(st)
	v.Steps = append(v.Steps, s.optionalSteps(st, allClosed(v.Steps))...)
	v.Next = nextStep(v.Steps)
	if s.MacPart != nil {
		v.Mac = s.MacPart()
	}
	v.GitHub = s.gitHubView()
	return v
}

// isClosed tells if a step is done or skipped. A question is not closed.
func isClosed(st StepView) bool { return st.State == stepDone || st.State == stepSkipped }

func allClosed(steps []StepView) bool {
	return !slices.ContainsFunc(steps, func(st StepView) bool { return !isClosed(st) })
}

// nextStep gives the ID of the first open step. A question can wait, so it is
// the next step only when no other step is open. nil: all steps are closed.
func nextStep(steps []StepView) *string {
	var ask *string
	for i := range steps {
		switch st := &steps[i]; {
		case isClosed(*st):
		case st.State != stepAsk:
			return &st.ID
		case ask == nil:
			ask = &st.ID
		}
	}
	return ask
}

// inPart sets the part of each step.
func inPart(part string, steps []StepView) []StepView {
	for i := range steps {
		steps[i].Part = part
	}
	return steps
}

// coreSteps gives the steps of the core part. st is the state of now.
func (s *OnboardingService) coreSteps(st onboardingState) []StepView {
	var steps []StepView
	for _, id := range hostSteps {
		steps = append(steps, hostStep(id, st.Host, s.A.Version, s.A.Commands, s.now()))
	}
	return inPart(partCore, append(steps, s.sandboxCheckStep(), s.signInStep(), s.gitHubStep(st.GitHubSkipped), firstRunStep(st.FirstRun)))
}

// optionalSteps gives the steps of the optional parts. The question of a part
// is there only when the core part is complete (coreDone).
func (s *OnboardingService) optionalSteps(st onboardingState, coreDone bool) []StepView {
	var steps []StepView
	for _, p := range s.optionalParts() {
		q := StepView{ID: p.id, Who: "person"}
		var more []StepView
		switch files, choice := p.setByFiles(), st.Parts[p.id]; {
		case files:
			if aw, isAway := p.isAway(); isAway {
				steps = append(steps, aw)
				continue
			}
			q.State, q.Source, q.Detail, more = stepDone, "file", p.filesText(), p.moreSteps()
		case choice == choiceYes, p.connected():
			q.State, q.Source, q.Detail, more = stepDone, "page", p.about, p.moreSteps()
		case choice == choiceNo:
			q.State, q.Detail, q.Act = stepSkipped, p.about, p.firstAct()
		case coreDone:
			q.State, q.Detail, q.Act = stepAsk, p.about, p.firstAct()
			// An agent reads this text, so it does not say "you".
			q.Say = "The core part is complete, and Groundcrew works now. " + p.name + " is an optional part. Choose it, or \"Not now\", on the page Setup of the portal. This part can wait."
		default:
			continue
		}
		steps = append(steps, inPart(p.id, append([]StepView{q}, more...))...)
	}
	return steps
}

// hostStep gives a step of the Docker host. version is the commit of the
// broker.
func hostStep(id string, host *HostChecks, version string, commands Commands, now time.Time) StepView {
	// The broker answers, and it cannot do that without its engine, its
	// settings and its service. An old check of the script does not change that.
	v := StepView{ID: id, Who: "terminal", State: stepDone, Detail: "The broker runs."}
	if host == nil {
		return v
	}
	var check StepView // empty: the script gave no check of this step
	if i := slices.IndexFunc(host.Steps, func(st StepView) bool { return st.ID == id }); i >= 0 {
		check = host.Steps[i]
	}
	d := host.Download.view(now)
	switch {
	case id != stepImages:
		if check.State == stepDone && check.Detail != "" {
			v.Detail = check.Detail
		}
	case d != nil && d.State == "running":
		v.State, v.Who, v.Detail = stepRunning, "groundcrew", d.text()
		return v
	case d != nil:
		v.State, v.Detail = stepFailed, d.text()
	case otherVersion(host.Repo, version):
		v.State = stepOld
		v.Detail = fmt.Sprintf("The images are from the commit %s. The repository folder is at the commit %s.", version, host.Repo)
		if isRelease(host.Repo) {
			v.Detail = fmt.Sprintf("The version %s runs. The installed files are of the version %s.", version, host.Repo)
		}
	case check.State == "":
		v.State, v.Detail = stepTodo, "The script gave no check of this step."
	default:
		v.State, v.Detail = check.State, check.Detail
	}
	if v.State != stepDone {
		v.Do, v.Where = commands.Install(), "the Docker host"
	}
	return v
}

// sandboxCheckStep reads the daily check of the programs. When there is no
// result for the sandbox image of the broker, it starts one check. While a check
// runs, a good earlier result of this image stays: the daily check does not open
// the step again.
func (s *OnboardingService) sandboxCheckStep() StepView {
	v := StepView{ID: stepSandboxCheck, Who: "groundcrew", State: stepRunning}
	if s.A.Settings == nil || s.A.Settings.Check == nil {
		v.State, v.Detail = stepTodo, "The daily check is off."
		return v
	}
	if s.host().Download != nil {
		v.State, v.Detail = stepTodo, "This check starts after the download of the sandbox."
		return v
	}
	if l := s.A.Lock; l.Locked() {
		v.State, v.Who, v.Detail = stepTodo, "person", "This check starts when the secret store is open."
		v.Say = "Open the portal. It shows how to unlock Groundcrew."
		if l.NeedsSetup() {
			v.Say = "Open the portal. It shows your step: choose a passphrase that protects your sign-ins and keys."
		}
		return v
	}
	check := s.A.Settings.Check
	c := check.View()
	if c.At.IsZero() || check.stale(c) {
		s.mu.Lock()
		start := !c.Running && !s.checked
		s.checked = s.checked || start
		s.mu.Unlock()
		if start {
			check.Start(context.Background())
		}
		return v
	}
	switch faults := c.faults(); {
	case len(faults) == 0:
		v.State = stepDone
	case !c.Running:
		v.State, v.Detail = stepFailed, strings.Join(faults, "; ")
		v.Say = "The sandbox check failed, and Groundcrew tries it again. To see the cause, read the log on the Docker host: " + s.A.Commands.Logs("broker") + "."
	}
	return v
}

func (s *OnboardingService) signInStep() StepView {
	v := StepView{ID: stepSignIn, Who: "person", State: stepDone}
	states := s.signIns()
	var texts []string
	for _, p := range firstRunPrograms {
		if goodSignIn(states[p]) {
			return v
		}
		texts = append(texts, p+": "+states[p])
	}
	v.State, v.Detail = stepTodo, strings.Join(texts, "; ")
	v.Say = "Open the portal. It shows your step: connect Claude or Codex."
	return v
}

func (s *OnboardingService) gitHubStep(skipped bool) StepView {
	v := StepView{ID: stepGitHub, Who: "person", State: stepDone, Source: s.gitHubSource()}
	refused := false // GitHub refused the token
	token, err := s.Store.Get(secretGitHubToken)
	switch {
	case errors.Is(err, os.ErrNotExist):
		err = nil
	case err != nil:
		err = fmt.Errorf("gh token: %w", err)
	}
	switch {
	case err != nil:
		v.State, v.Detail = stepFailed, err.Error()
	case token != "":
		s.GitHub.Refresh(token)
		switch r, known := s.GitHub.Peek(token); {
		case !known:
			v.State, v.Detail = stepRunning, "Groundcrew checks the token with GitHub."
		case !r.OK:
			v.State, v.Detail, refused = stepFailed, r.Detail, r.Refused
		default:
			v.Detail = r.Detail
			// The token is good. The step tells what a person must know
			// about it: it reaches no repository, or it ends soon.
			if info, ok := s.GitHub.Info(token); ok && v.Detail == "" {
				switch {
				case info.ReposKnown && info.RepoCount == 0:
					v.Detail = "GitHub accepts the token, but lists no repository for it."
				case info.Ends != nil && s.now().Add(ghTokenSoon).After(*info.Ends):
					v.Detail = "The GitHub token ends on " + info.Ends.Format("2 January 2006") + ". After that, the agents cannot push."
				}
			}
		}
	default:
		v.State = stepTodo
		a, ok := s.codeAccount()
		if !ok {
			break
		}
		v.Source, v.Detail = "page", a.Detail
		switch a.State {
		case codeOK:
			v.State = stepDone
		case codePending:
			v.Detail = "GitHub made the app. Now select the repositories on GitHub."
		case codeChecking:
			v.State = stepRunning
		default:
			v.State = stepFailed
		}
	}
	// A skip wins over each token that is not known to be good.
	if skipped && v.State != stepDone {
		v.State, v.Detail = stepSkipped, ""
	}
	switch v.State {
	case stepRunning:
		v.Say = "Read the status again after some seconds."
	case stepTodo:
		v.Say = "Open the portal. It shows your step: connect GitHub, or skip this step."
	case stepFailed:
		v.Say = "Open the portal. It shows your step: the check of GitHub failed. The page shows the cause."
		if refused {
			v.Say = "Open the portal. It shows your step: GitHub refused the token. Give a new token."
		}
	}
	return v
}

func firstRunStep(f *firstRunState) StepView {
	v := StepView{ID: stepFirstRun, Who: "person", State: stepFailed}
	switch {
	case f == nil:
		v.State = stepTodo
	case f.Run.State == "running":
		v.State = stepRunning
	case f.done():
		v.State = stepDone
	case f.Run.State == "done":
		v.Detail = "The run ended, but the file " + firstRunFile + " is not there."
	case f.Run.Error != "":
		v.Detail = f.Run.Error
	case f.Run.ExitCode != nil:
		v.Detail = fmt.Sprintf("exit code %d", *f.Run.ExitCode)
	default:
		v.Detail = "The run ended with no exit code."
	}
	if v.State == stepTodo || v.State == stepFailed {
		v.Say = "Open the portal. It shows your step: start the first run."
	}
	return v
}
