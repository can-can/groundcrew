package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/testplan"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// Job limits.
const (
	MaxJobPatch           = 64 << 20
	MaxJobArtifacts       = 512 << 20
	DefaultJobTime        = 60 * time.Minute
	MaxJobTime            = 4 * time.Hour
	DefaultJobQueue       = 50
	DefaultJobPerKey      = 6
	DefaultMaxActivePolls = 5
	jobsDirName           = ".macos-jobs"

	asyncOnlyMsg = "macos-run and linux-run are async-only: end your turn now (do not call wait, sleep, or poll status/list); the broker will wake you automatically when all queued jobs for this issue finish, or soon after one fails"

	// Keep wake-up instructions bounded so platforms with small limits accept them.
	maxWakeInstructionBytes = 12000
	wakeLogLines            = 40
	wakeLogReadMax          = 64 << 10
	wakeAttempts            = 3
	wakePause               = 30 // backoffs, after that many tries
	defaultWakeBackoff      = 2 * time.Second

	// A job that failed wakes the agent before the other jobs of the task end
	// (wakeFailed). failWakeWait is the time for the others to end too: the jobs of one
	// change often fail together, and then the agent starts one time for all of them.
	// failWakeGap is the shortest time between two such wake-ups of a task: with the
	// first failure, the agent has work to do and can cancel the other jobs.
	failWakeWait = 2 * time.Minute
	failWakeGap  = 10 * time.Minute
)

// Job states.
const (
	JobQueued    = "queued"
	JobRunning   = "running"
	JobPassed    = "passed"
	JobFailed    = "failed"
	JobCancelled = "cancelled"
)

// JobError is an error with an HTTP status for the job API.
type JobError struct {
	Status int
	Msg    string
}

func (e *JobError) Error() string { return e.Msg }

func jobErr(status int, format string, a ...any) error {
	return &JobError{Status: status, Msg: fmt.Sprintf(format, a...)}
}

// JobGrant is what a job token allows: jobs for the run key, results in Workdir.
type JobGrant struct {
	RunID         string  // broker run ID
	ExternalRunID string  // platform run ID (from RunRequest.ExternalRunID)
	TaskTool      bool    // true: sandbox can call /v1/task/...
	Key           key.Key // the run key (issue, chat, ...)
	Workdir       string  // the run cwd; results go to Workdir/.macos-jobs/<id>
	GHToken       string  // "": from JobService.GHToken
	// AgentName is the name of the agent of the run, for JobService.GHToken.
	AgentName string
	UID, GID  int
	// NoMacOS: the token is good for the sandbox API (web fetch, connector,
	// audio, Mobbin), but the run cannot send a macOS job.
	NoMacOS bool
	// Linux: the run can send a job to a Linux machine.
	Linux bool
}

// JobSpec is what an agent asks for.
type JobSpec struct {
	// OS is the system that the job needs: osLinux, or "" for macOS.
	OS        string   `json:"os,omitempty"`
	Repo      string   `json:"repo"` // owner/name on github.com
	Base      string   `json:"base"` // commit on GitHub; the patch applies to it
	Cmd       string   `json:"cmd"`  // run with bash -lc in the repo clone
	Artifacts []string `json:"artifacts,omitempty"`
	TimeoutS  int      `json:"timeout_s,omitempty"`
	// TestAccount is the service whose test token the job gets ("": none).
	TestAccount string `json:"test_account,omitempty"`
	// Test is set for a job of "macos-run test": the runner gc-test runs the
	// plan, and Cmd is empty.
	Test *TestSpec `json:"test,omitempty"`
}

// TestSpec is the test plan of a job.
type TestSpec struct {
	Plan   string         `json:"plan"`             // path in the repository
	Select []testplan.Sel `json:"select,omitempty"` // a part of the plan (default: all)
	// BuildOnly: prepare, the checks and the build, with no Simulator and no test.
	BuildOnly bool   `json:"build_only,omitempty"`
	Commit    string `json:"commit,omitempty"` // the commit of the agent
	Dirty     bool   `json:"dirty,omitempty"`  // there are changes without a commit
	// FullBecause is the reason of the agent for the full plan while a test of
	// it is known to fail (checkFull).
	FullBecause string `json:"full_because,omitempty"`
	// FailedOf is a job of the same task: run only what failed or did not run in it.
	// Submit changes it into Select.
	FailedOf string `json:"failed_of,omitempty"`
}

// title is the text of the job for a person.
func (sp JobSpec) title() string {
	if sp.Test == nil {
		return sp.Cmd
	}
	s := "macos-run test " + sp.Test.Plan
	if sp.Test.BuildOnly {
		s += " --build-only"
	}
	if n := len(sp.Test.Select); n > 0 {
		s += fmt.Sprintf(" (%d of its tests)", n)
	}
	if sp.Test.FullBecause != "" {
		s += " (full, because: " + safetext.Cut(cleanWakeText(sp.Test.FullBecause), 200) + ")"
	}
	return s
}

// Job is the state of a job (result.json and API answers).
type Job struct {
	ID        string    `json:"id"`
	OS        string    `json:"os,omitempty"` // as in JobSpec
	State     string    `json:"state"`
	Position  int       `json:"position,omitempty"` // 1 = next, while queued
	ExitCode  *int      `json:"exit_code,omitempty"`
	Error     string    `json:"error,omitempty"`
	Host      string    `json:"host,omitempty"`
	Repo      string    `json:"repo"`
	Cmd       string    `json:"cmd"`
	Dir       string    `json:"dir"` // results folder (same path in the sandbox)
	Queued    time.Time `json:"queued"`
	Started   time.Time `json:"started,omitzero"`
	Ended     time.Time `json:"ended,omitzero"`
	TimeoutS  int       `json:"timeout_s"`
	Artifacts []string  `json:"artifacts,omitempty"`
	// Wake tells if the broker wakes the run for the results of its jobs (a run of a
	// platform with async_wake). A run with no wake-up waits with "macos-run wait".
	Wake bool `json:"wake"`
	// Attempt is 2 when the broker runs the job a second time after a fault
	// of the Mac. Fault names the last fault of the Mac in this job.
	Attempt int    `json:"attempt,omitempty"`
	Fault   string `json:"fault,omitempty"`
	// Next tells the agent the next step after a test plan (noteTests).
	Next string `json:"next,omitempty"`
}

func (j *Job) done() bool {
	return j.State == JobPassed || j.State == JobFailed || j.State == JobCancelled
}

type jobRun struct {
	job       Job
	spec      JobSpec
	patch     []byte
	grant     JobGrant
	owner     string // run key ID
	buildKey  key.Key
	dir       string // absolute results folder
	workRoot  string // JobService.WorkRoot
	cancel    context.CancelFunc
	cancelled atomic.Bool
	doneCh    chan struct{}
	testToken string // never in Job: that goes to result.json and the API
	slot      int    // its number among the jobs in the build VM (from dispatch)
	// keep: when the broker stops, the job stays in the VM (the service
	// saves its state). alone: no other job has a place in the build VM, so
	// a job there that no broker follows is stopped. resumed: the job ran
	// before this broker started.
	keep, alone, resumed bool
	// askToken: each start of the job asks for a new token (JobService.GHToken).
	askToken  bool
	attempt   int              // 1, or 2 for the second run after a fault of the Mac
	runner    *TestRunner      // for a test plan
	lanes     int              // devices of a test plan at the same time
	others    func() []string  // the other jobs that run on the Mac now
	prevStart time.Time        // the turn of its run key before this start
	health    func(h VMHealth) // what the build VM said about itself
	use       *jobUse          // what the script measured, for a job that failed
	// only is the name of the one Mac that can take the job ("": each Mac). It
	// is not in JobSpec: an agent cannot set it (SubmitCheck).
	only string
}

// folder names the work folder of the job in the build VM: one folder for
// each repository and issue (jobScript).
func (jr *jobRun) folder() string { return jr.spec.Repo + "\x00" + taskFolder(jr.grant.Key) }

// isPlan reports if the job is a test plan.
func (jr *jobRun) isPlan() bool { return jr.spec.Test != nil }

// JobExec runs one job on host m and returns the command exit code. It
// writes the job log to logw and the artifacts under dir/artifacts.
type JobExec func(ctx context.Context, m *TartManager, jr *jobRun, logw *os.File) (int, error)

type pendingJob struct {
	job Job
	dir string
}

// JobService queues macOS jobs and runs them on free Tart hosts.
type JobService struct {
	Pool     *TartPool
	Exec     JobExec // default: vmExec
	MaxQueue int
	PerKey   int
	// TestAccounts gives the tokens for JobSpec.TestAccount (nil: off).
	TestAccounts *TestAccounts
	Tick         time.Duration // dispatcher step (default 1 s)
	// Platforms wakes the agent of a task when all its jobs end, or soon after one
	// failed, and tells if a person answered on the task (nil: no wake-ups and no test try limit).
	Platforms *Platforms
	// MaxActivePolls limits status/list calls per run token while its owner
	// has >=1 active job (default DefaultMaxActivePolls).
	MaxActivePolls int
	// WakeBackoff is the base retry delay for Platform.Wake (default 2 s).
	WakeBackoff time.Duration
	// StateDir keeps the queue, the jobs that run and the wake-ups that are
	// not sent, so they continue after a broker start ("": the jobs end when
	// the broker stops).
	StateDir string
	// GHToken gives the token for the repository of a job when the job starts. It is
	// not in the grant: a token can end while the job is in the queue.
	GHToken func(k key.Key, agentName, repo string) string
	// Runner runs the test plans in the build VMs (nil: no test plans).
	Runner *TestRunner
	// WorkRoot has the work folders of all tasks below it ("": /work).
	WorkRoot string
	// Passed gets the Mac of each job that passed (nil: off). It must not use
	// the job service.
	Passed func(mac string)

	mu      sync.Mutex
	running sync.WaitGroup       // the jobs in execute
	wakes   sync.WaitGroup       // async WakeIssue callbacks
	grants  map[string]JobGrant  // by tokenHash
	gone    map[string]time.Time // by tokenHash: runs in state "gone" until deadline
	polls   map[string]int       // by tokenHash
	pending map[string][]pendingJob
	// unsent has the wake-ups on their way: the platform did not take them yet.
	unsent map[string][][]pendingJob
	// wakeKeys has the run key of each owner in pending and unsent.
	wakeKeys map[string]key.Key
	// failWoke has the time of the last wake-up of wakeFailed for each owner with jobs
	// that are not done.
	failWoke map[string]time.Time
	jobs     map[string]*jobRun
	queue    []*jobRun
	wake     chan struct{}
	// lastStart is the time of the last job start of each run key (issue):
	// the issues get a Mac in turn (order).
	lastStart map[string]time.Time
	// heldMac is the Mac that a waiting job holds ("": none), for each system. It
	// stays the same while a job waits, so the jobs on this Mac come to an end.
	heldMac map[string]string
	// tries has the tests that failed and did not pass since.
	tries map[planRef]planTries
}

func (s *JobService) init() {
	if s.grants == nil {
		s.grants = map[string]JobGrant{}
		s.gone = map[string]time.Time{}
		s.polls = map[string]int{}
		s.pending = map[string][]pendingJob{}
		s.unsent = map[string][][]pendingJob{}
		s.wakeKeys = map[string]key.Key{}
		s.failWoke = map[string]time.Time{}
		s.jobs = map[string]*jobRun{}
		s.lastStart = map[string]time.Time{}
		s.heldMac = map[string]string{}
		s.tries = map[planRef]planTries{}
		s.wake = make(chan struct{}, 1)
	}
}

func (s *JobService) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Grant makes a job token for a run.
func (s *JobService) Grant(g JobGrant) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	tok := randomID() + randomID()
	s.grants[tokenHash(tok)] = g
	return tok
}

// Regrant makes the job token of a run valid again after a broker start. hash
// is its tokenHash: the broker does not keep the token.
func (s *JobService) Regrant(hash string, g JobGrant) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	s.grants[hash] = g
}

// Revoke ends a job token. Its jobs continue.
func (s *JobService) Revoke(tok string) { s.revokeHash(tokenHash(tok)) }

func (s *JobService) revokeHash(hash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.grants, hash)
	delete(s.gone, hash)
	delete(s.polls, hash)
}

// MarkGone records a job token hash whose run is in state "gone" until until.
func (s *JobService) MarkGone(hash string, until time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	if hash != "" {
		s.gone[hash] = until
	}
}

// IsGone reports whether tok belongs to a run in state "gone" within goneTime.
func (s *JobService) IsGone(tok string) bool {
	if tok == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone == nil {
		return false
	}
	h := tokenHash(tok)
	until, ok := s.gone[h]
	if !ok {
		return false
	}
	if time.Now().After(until) {
		delete(s.gone, h)
		return false
	}
	return true
}

// GrantOf returns what a job token allows.
func (s *JobService) GrantOf(tok string) (JobGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grant(tok)
}

func (s *JobService) grant(tok string) (JobGrant, error) {
	s.init()
	g, ok := s.grants[tokenHash(tok)]
	if !ok || tok == "" {
		return JobGrant{}, jobErr(401, "job token not valid (the session ended or the broker restarted)")
	}
	return g, nil
}

var (
	repoRe  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	shaRe   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	jobIDRe = regexp.MustCompile(`^[0-9a-f]{16,64}$`)
)

func checkArtifact(a string) error {
	c := filepath.Clean(a)
	if a == "" || filepath.IsAbs(a) || c == "." || c == ".." || strings.HasPrefix(c, "../") || strings.ContainsAny(a, "\x00\n") {
		return fmt.Errorf("artifact path %q must be relative to the repo and stay in it", a)
	}
	return nil
}

func checkSpec(sp *JobSpec) error {
	switch sp.OS {
	case "", osLinux:
	default:
		return fmt.Errorf("os %q must be linux, or empty for macOS", sp.OS)
	}
	if sp.OS == osLinux && sp.Test != nil {
		return fmt.Errorf("a test plan needs macOS: send the test command of the project as a Linux job")
	}
	if !repoRe.MatchString(sp.Repo) || strings.Contains(sp.Repo, "..") {
		return fmt.Errorf("repo %q must be owner/name on github.com", sp.Repo)
	}
	if !shaRe.MatchString(sp.Base) {
		return fmt.Errorf("base must be a 40-char commit ID")
	}
	if sp.Test != nil {
		if err := checkTest(sp); err != nil {
			return err
		}
	} else if strings.TrimSpace(sp.Cmd) == "" || strings.ContainsRune(sp.Cmd, 0) {
		return fmt.Errorf("cmd is empty")
	}
	if sp.TestAccount != "" && !serviceRe.MatchString(sp.TestAccount) {
		return fmt.Errorf("test account %q must be a service name of a-z, 0-9 and -", sp.TestAccount)
	}
	if len(sp.Artifacts) > 32 {
		return fmt.Errorf("at most 32 artifact paths")
	}
	for _, a := range sp.Artifacts {
		if err := checkArtifact(a); err != nil {
			return err
		}
	}
	t := time.Duration(sp.TimeoutS) * time.Second
	switch {
	case sp.TimeoutS == 0:
		sp.TimeoutS = int(DefaultJobTime / time.Second)
	case sp.TimeoutS < 0 || t > MaxJobTime:
		return fmt.Errorf("timeout must be 1 s to %s", MaxJobTime)
	}
	return nil
}

// checkTest checks the test plan part of a job.
func checkTest(sp *JobSpec) error {
	if sp.Cmd != "" {
		return fmt.Errorf("a job has a command or a test plan, not both")
	}
	if err := checkArtifact(sp.Test.Plan); err != nil {
		return fmt.Errorf("test plan: %w", err)
	}
	if sp.Test.Commit != "" && !shaRe.MatchString(sp.Test.Commit) {
		return fmt.Errorf("test plan: commit must be a 40-char commit ID")
	}
	if b, _ := json.Marshal(sp.Test.Select); len(b) > 64<<10 {
		return fmt.Errorf("test plan: the selection is too long")
	}
	if sp.Test.BuildOnly && len(sp.Test.Select) > 0 {
		return fmt.Errorf("test plan: a build with no tests has no selection")
	}
	if why := sp.Test.FullBecause; len(why) > 500 || strings.ContainsAny(why, "\n\r\x00") {
		return fmt.Errorf("test plan: the reason for a full run must be one line of 500 bytes at most")
	}
	return nil
}

// Submit queues a job for the run of tok.
func (s *JobService) Submit(tok string, sp JobSpec, patch []byte) (Job, error) {
	if err := s.selectFailed(tok, &sp); err != nil {
		return Job{}, err
	}
	if err := checkSpec(&sp); err != nil {
		return Job{}, jobErr(400, "%v", err)
	}
	if len(patch) > MaxJobPatch {
		return Job{}, jobErr(400, "patch is %d bytes; the limit is %d (commit and push big files)", len(patch), MaxJobPatch)
	}
	if sp.Test != nil && s.Runner == nil {
		return Job{}, jobErr(400, "this Groundcrew has no test runner; use macos-run submit")
	}
	if err := s.askPerson(tok, sp); err != nil {
		return Job{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	g, err := s.grant(tok)
	if err != nil {
		return Job{}, err
	}
	if sp.OS == osLinux && !g.Linux {
		return Job{}, jobErr(403, "this agent cannot send Linux jobs (the owner must select it for a Linux machine on the page Machines of the portal)")
	}
	if sp.OS == "" && g.NoMacOS {
		return Job{}, jobErr(403, "this agent cannot send macOS jobs (the owner must add it to a Mac on the page Machines of the portal, or to GC_MACOS_JOB_AGENTS in .env)")
	}
	testToken := ""
	if sp.TestAccount != "" {
		if testToken, err = s.TestAccounts.token(g.Key, sp.TestAccount); err != nil {
			return Job{}, err
		}
	}
	maxQ, perKey := s.MaxQueue, s.PerKey
	if maxQ == 0 {
		maxQ = DefaultJobQueue
	}
	if perKey == 0 {
		perKey = DefaultJobPerKey
	}
	owner := g.Key.ID()
	if err := s.checkFull(g.Key, sp); err != nil {
		return Job{}, err
	}
	// A job of this run key with the same repository and command that still
	// waits: the new job takes its place, so it is not one more job.
	older := -1
	for i, q := range s.queue {
		if q.owner == owner && q.spec.sameWork(sp) {
			older = i
			break
		}
	}
	if older < 0 {
		n := 0
		for _, q := range s.queue {
			if q.only == "" { // not a check of the broker
				n++
			}
		}
		if n >= maxQ {
			return Job{}, jobErr(429, "the job queue is full (%d jobs); try again later", n)
		}
		if n := s.activeCount(owner); n >= perKey {
			next := "end your turn and wait for the broker wakeup"
			if !s.wakesUp(g.Key) {
				next = "wait for the end of one of them, or cancel one"
			}
			return Job{}, jobErr(429, "this issue has %d jobs queued or running (limit %d); %s", n, perKey, next)
		}
	}
	jr, err := s.newRun(g, sp, patch)
	if err != nil {
		return Job{}, err
	}
	jr.testToken = testToken
	id := jr.job.ID
	if sp.TestAccount != "" {
		log.Printf("%s %s of issue %s uses the test account %s", jobWord(sp.OS), id, g.Key.TaskID, sp.TestAccount)
	}
	if older >= 0 {
		was := s.queue[older]
		s.queue[older] = jr
		s.finish(was, JobCancelled, nil, "replaced by job "+id+": a newer job of this issue with the same command")
		log.Printf("%s %s takes the place of job %s in the queue (the same command)", jobWord(sp.OS), id, was.job.ID)
	} else {
		s.queue = append(s.queue, jr)
	}
	s.writeResult(jr)
	s.save()
	s.poke()
	return s.view(jr), nil
}

// newRun makes a new job and its results folder. The caller puts it into the
// queue. Holds s.mu.
func (s *JobService) newRun(g JobGrant, sp JobSpec, patch []byte) (*jobRun, error) {
	id := randomID()
	jr := &jobRun{
		spec: sp, patch: patch, grant: g, owner: g.Key.ID(), doneCh: make(chan struct{}), attempt: 1,
		buildKey: key.BuildVM(),
		dir:      filepath.Join(g.Workdir, jobsDirName, id),
		workRoot: s.WorkRoot,
		askToken: g.GHToken == "",
	}
	jr.job = Job{ID: id, OS: sp.OS, State: JobQueued, Repo: sp.Repo, Cmd: sp.title(), Queued: time.Now().UTC(),
		TimeoutS: sp.TimeoutS, Artifacts: sp.Artifacts, Dir: jr.dir}
	work, err := openTaskFolder(g.Key, g.Workdir, s.WorkRoot)
	if err == nil {
		err = makeJobDir(work, id, g.UID, g.GID)
		work.Close()
	}
	if err != nil {
		return nil, jobErr(500, "make results folder: %v", err)
	}
	if err := s.savePatch(id, patch); err != nil {
		return nil, jobErr(500, "save the patch: %v", err)
	}
	s.jobs[id] = jr
	return jr, nil
}

// SubmitCheck queues a job of the broker itself, which only the Mac mac can
// take. There is one such job for each Mac at most, so the limits of the queue
// do not count, and it replaces no other job. With an empty repository, the
// command or the test plan runs in a folder with only the files of patch.
func (s *JobService) SubmitCheck(g JobGrant, sp JobSpec, patch []byte, mac string) (Job, error) {
	check := func(*JobSpec) error { return nil }
	if sp.Repo != "" {
		check = checkSpec
	} else if sp.Test != nil {
		check = checkTest
	}
	if err := check(&sp); err != nil {
		return Job{}, jobErr(400, "%v", err)
	}
	if sp.Test != nil && s.Runner == nil {
		return Job{}, jobErr(400, "this Groundcrew has no test runner")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	jr, err := s.newRun(g, sp, patch)
	if err != nil {
		return Job{}, err
	}
	jr.only = mac
	// Its turn comes before the jobs that come later, also those of new issues:
	// agents that keep the Mac in use must not keep the check out.
	delete(s.lastStart, jr.owner)
	s.queue = append(s.queue, jr)
	s.writeResult(jr)
	s.save()
	s.poke()
	return s.view(jr), nil
}

// peek gives a job as it is now (false: this broker does not know it).
func (s *JobService) peek(id string) (Job, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	jr := s.jobs[id]
	if jr == nil {
		return Job{}, false
	}
	return s.view(jr), true
}

// activeOf gives the job of the key k that waits or runs (false: none).
func (s *JobService) activeOf(k key.Key) (Job, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, jr := range s.jobs {
		if jr.owner == k.ID() && !jr.job.done() {
			return s.view(jr), true
		}
	}
	return Job{}, false
}

// cancelOf cancels the jobs of the key k.
func (s *JobService) cancelOf(k key.Key) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, jr := range s.jobs {
		if jr.owner == k.ID() && !jr.job.done() {
			s.cancelJob(jr)
		}
	}
}

// sameWork reports if two jobs do the same work on a repository: a result of
// the older one has no use when the newer one is there.
func (sp JobSpec) sameWork(o JobSpec) bool {
	return sp.OS == o.OS && sp.Repo == o.Repo && sp.Cmd == o.Cmd && sp.TestAccount == o.TestAccount && slices.Equal(sp.Artifacts, o.Artifacts) &&
		(sp.Test == nil) == (o.Test == nil) &&
		(sp.Test == nil || sp.Test.Plan == o.Test.Plan && sp.Test.BuildOnly == o.Test.BuildOnly && reflect.DeepEqual(sp.Test.Select, o.Test.Select))
}

// order gives the jobs of the queue in the order of their turn. The run key
// (issue) whose last job started longest ago comes first, and a run key with
// no job yet comes before those. The jobs of one run key keep their order.
// So an issue with many jobs does not keep the Macs. Holds s.mu.
func (s *JobService) order() []*jobRun {
	last := map[string]time.Time{}
	rest := slices.Clone(s.queue)
	out := make([]*jobRun, 0, len(rest))
	turn := time.Now()
	for len(rest) > 0 {
		best := 0
		for i, jr := range rest {
			if _, ok := last[jr.owner]; !ok {
				last[jr.owner] = s.lastStart[jr.owner]
			}
			if last[jr.owner].Before(last[rest[best].owner]) {
				best = i
			}
		}
		jr := rest[best]
		out = append(out, jr)
		rest = slices.Delete(rest, best, best+1)
		// In this plan, the job starts now: its run key goes to the end.
		turn = turn.Add(time.Nanosecond)
		last[jr.owner] = turn
	}
	return out
}

// wakesUp tells if the broker wakes the agent of k now.
func (s *JobService) wakesUp(k key.Key) bool {
	return s.Platforms.Can(k, adapter.CapWake)
}

// view returns a copy of the job with its queue position. Holds s.mu.
func (s *JobService) view(jr *jobRun) Job {
	j := jr.job
	j.Wake = s.wakesUp(jr.grant.Key)
	if j.State == JobQueued {
		for i, q := range s.order() {
			if q == jr {
				j.Position = i + 1
			}
		}
	}
	return j
}

func (s *JobService) find(tok, id string) (*jobRun, error) {
	g, err := s.grant(tok)
	if err != nil {
		return nil, err
	}
	jr := s.jobs[id]
	if jr == nil || jr.owner != g.Key.ID() {
		return nil, jobErr(404, "no job %q for this issue (the broker keeps jobs only until it restarts)", id)
	}
	return jr, nil
}

func (s *JobService) activeCount(owner string) int {
	n := 0
	for _, jr := range s.jobs {
		if jr.owner == owner && !jr.job.done() {
			n++
		}
	}
	return n
}

// checkPoll enforces the per-run-token anti-polling guard while owner has at
// least one queued or running job. Holds s.mu.
func (s *JobService) checkPoll(tok string, k key.Key) error {
	owner := k.ID()
	// A run with no wake-up must read the state to know the end of its job.
	if !s.wakesUp(k) || s.activeCount(owner) == 0 {
		return nil
	}
	limit := s.MaxActivePolls
	if limit == 0 {
		limit = DefaultMaxActivePolls
	}
	hash := tokenHash(tok)
	s.polls[hash]++
	if s.polls[hash] > limit {
		return jobErr(429, "stop polling status/list while jobs are active; %s", asyncOnlyMsg)
	}
	return nil
}

// Status returns the current state of one job, enforcing the anti-polling guard
// while the owner has active jobs.
func (s *JobService) Status(tok, id string) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, err := s.grant(tok)
	if err != nil {
		return Job{}, err
	}
	if err := s.checkPoll(tok, g.Key); err != nil {
		return Job{}, err
	}
	jr := s.jobs[id]
	if jr == nil || jr.owner != g.Key.ID() {
		return Job{}, jobErr(404, "no job %q for this issue (the broker keeps jobs only until it restarts)", id)
	}
	return s.view(jr), nil
}

// Wait returns the job when it ends, or after max with its current state.
func (s *JobService) Wait(ctx context.Context, tok, id string, max time.Duration) (Job, error) {
	s.mu.Lock()
	jr, err := s.find(tok, id)
	if err != nil {
		s.mu.Unlock()
		return Job{}, err
	}
	ch := jr.doneCh
	s.mu.Unlock()
	if max > 0 {
		t := time.NewTimer(max)
		defer t.Stop()
		select {
		case <-ch:
		case <-t.C:
		case <-ctx.Done():
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.view(jr), nil
}

// List returns the jobs of the run's key, newest first.
func (s *JobService) List(tok string) ([]Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, err := s.grant(tok)
	if err != nil {
		return nil, err
	}
	if err := s.checkPoll(tok, g.Key); err != nil {
		return nil, err
	}
	var out []Job
	for _, jr := range s.jobs {
		if jr.owner == g.Key.ID() {
			out = append(out, s.view(jr))
		}
	}
	for i := 1; i < len(out); i++ {
		for k := i; k > 0 && out[k].Queued.After(out[k-1].Queued); k-- {
			out[k], out[k-1] = out[k-1], out[k]
		}
	}
	return out, nil
}

// Cancel stops a queued or running job.
func (s *JobService) Cancel(tok, id string) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	jr, err := s.find(tok, id)
	if err != nil {
		return Job{}, err
	}
	return s.cancelJob(jr), nil
}

// cancelJob stops jr. Holds s.mu.
func (s *JobService) cancelJob(jr *jobRun) Job {
	switch jr.job.State {
	case JobQueued:
		for i, q := range s.queue {
			if q == jr {
				s.queue = append(s.queue[:i], s.queue[i+1:]...)
				break
			}
		}
		s.finish(jr, JobCancelled, nil, "cancelled before it started")
	case JobRunning:
		jr.cancelled.Store(true)
		if jr.cancel != nil {
			jr.cancel()
		}
	}
	return s.view(jr)
}

// finish sets the end state. Holds s.mu.
func (s *JobService) finish(jr *jobRun, state string, exit *int, msg string) {
	if jr.job.done() {
		return
	}
	jr.job.State, jr.job.ExitCode, jr.job.Error = state, exit, msg
	jr.job.Ended = time.Now().UTC()
	jr.patch = nil
	s.dropPatch(jr.job.ID)
	s.writeResult(jr)
	close(jr.doneCh)
	defer s.save()
	if s.activeCount(jr.owner) == 0 {
		delete(s.failWoke, jr.owner)
	}
	if state == JobPassed && s.Passed != nil {
		s.Passed(jr.job.Host)
	}
	if !s.wakesUp(jr.grant.Key) {
		return
	}
	if state == JobPassed || state == JobFailed {
		s.pending[jr.owner] = append(s.pending[jr.owner], pendingJob{job: jr.job, dir: jr.dir})
		s.wakeKeys[jr.owner] = jr.grant.Key
	}
	s.wakeIfDone(jr.grant.Key)
}

// wakeIfDone wakes the agent of the run key k when no job of the key waits
// or runs and results are there. Holds s.mu.
func (s *JobService) wakeIfDone(k key.Key) {
	owner := k.ID()
	if !s.wakesUp(k) || s.activeCount(owner) > 0 || len(s.pending[owner]) == 0 {
		return
	}
	batch := s.pending[owner]
	delete(s.pending, owner)
	s.send(k, batch)
}

// wakeFailed wakes the agents that have a failed job while other jobs of their task
// wait or run (wakeIfDone does the rest). The wake-up has all results that the agent
// does not have yet, and the next one has only the later results. It uses only times
// that are in the saved state, so it goes on after a broker start.
func (s *JobService) wakeFailed(ctx context.Context, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return // the broker stops: the next one sends it
	}
	sent := false
	for owner, batch := range s.pending {
		// The results are in the order of their ends.
		i := slices.IndexFunc(batch, func(p pendingJob) bool { return p.job.State == JobFailed })
		if i < 0 || now.Sub(batch[i].job.Ended) < failWakeWait || now.Sub(s.failWoke[owner]) < failWakeGap {
			continue
		}
		if k := s.wakeKeys[owner]; s.wakesUp(k) && s.activeCount(owner) > 0 {
			delete(s.pending, owner)
			s.failWoke[owner] = now
			s.send(k, batch)
			sent = true
		}
	}
	if sent {
		s.save()
	}
}

// notDone gives the jobs of the run key k that wait or run, the oldest first.
func (s *JobService) notDone(k key.Key) []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Job
	for _, jr := range s.jobs {
		if jr.owner == k.ID() && !jr.job.done() {
			out = append(out, jr.job)
		}
	}
	slices.SortFunc(out, func(x, y Job) int { return x.Queued.Compare(y.Queued) })
	return out
}

// send starts a wake-up. Holds s.mu.
func (s *JobService) send(k key.Key, batch []pendingJob) {
	s.unsent[k.ID()] = append(s.unsent[k.ID()], batch)
	s.wakes.Add(1)
	go s.sendWake(k, batch)
}

// wakeSent removes a wake-up from the saved state: the platform has it.
func (s *JobService) wakeSent(k key.Key, batch []pendingJob) {
	s.mu.Lock()
	defer s.mu.Unlock()
	owner := k.ID()
	s.unsent[owner] = slices.DeleteFunc(s.unsent[owner], func(b []pendingJob) bool { return jobsWakeID(k, b) == jobsWakeID(k, batch) })
	if len(s.unsent[owner]) == 0 {
		delete(s.unsent, owner)
		if len(s.pending[owner]) == 0 {
			delete(s.wakeKeys, owner)
		}
	}
	s.save()
}

func jobsWakeID(k key.Key, batch []pendingJob) string {
	ids := make([]string, len(batch))
	for i, pj := range batch {
		ids[i] = pj.job.ID
	}
	slices.Sort(ids)
	return wakeEventID(adapter.JobsCompleted, k.ID(), ids...)
}

func (s *JobService) sendWake(k key.Key, batch []pendingJob) {
	defer s.wakes.Done()
	var once sync.Once
	done := func() { once.Do(func() { s.wakeSent(k, batch) }) }
	ev := WakeEvent{
		ID:   jobsWakeID(k, batch),
		Type: adapter.JobsCompleted,
		Text: formatWakeInstruction(k, s.WorkRoot, batch, s.notDone(k)),
		Done: done,
	}
	backoff := s.WakeBackoff
	if backoff == 0 {
		backoff = defaultWakeBackoff
	}
	var lastErr error
	for attempt := range wakeAttempts {
		if attempt > 0 {
			time.Sleep(backoff * time.Duration(attempt))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		err := s.Platforms.Of(k).Wake(ctx, k, ev)
		cancel()
		if err == nil {
			log.Printf("macOS jobs: sent the wake-up of the %s %s of %s for %d job(s)", k.Kind, k.TaskID, k.Platform, len(batch))
			return
		}
		lastErr = err
		log.Printf("macOS jobs: the wake-up of the %s %s of %s, try %d of %d: %v", k.Kind, k.TaskID, k.Platform, attempt+1, wakeAttempts, err)
	}
	// For example, the disk is full. The wake-up is in the saved state too.
	again := wakePause * backoff
	log.Printf("macOS jobs: the wake-up of the %s %s of %s waits %s for the next tries: %v", k.Kind, k.TaskID, k.Platform, again, lastErr)
	time.AfterFunc(again, func() {
		s.wakes.Add(1)
		s.sendWake(k, batch)
	})
}

// notDoneText tells the agent which jobs of its task did not end, and how to cancel
// them ("": all ended).
func notDoneText(jobs []Job) string {
	if len(jobs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\nJobs of this task that did not end yet:\n")
	for _, j := range jobs {
		prog := "macos-run"
		if j.OS == osLinux {
			prog = "linux-run"
		}
		cmd := strings.Join(strings.Fields(cleanWakeText(j.Cmd)), " ")
		fmt.Fprintf(&b, "- Job %s: %s (%s). To cancel it: %s cancel %s\n", j.ID, j.State, safetext.Cut(cmd, 80), prog, j.ID)
	}
	b.WriteString("The broker does not cancel them. Cancel each one whose result has no use now, for example because it tests a commit that you will change. " +
		"Do not wait or poll for the others: the broker wakes you again with their results.\n")
	return b.String()
}

// formatWakeInstruction makes the text of the wake-up of k for the jobs of batch. rest
// has the jobs of k that are not done. Parts of the text come from the
// results folders of the jobs. When a folder does not open, the text has no such parts.
func formatWakeInstruction(k key.Key, workRoot string, batch []pendingJob, rest []Job) string {
	dirs := make([]*os.Root, len(batch))
	for i, pj := range batch {
		if d, err := openTaskFolder(k, pj.dir, workRoot); err == nil {
			defer d.Close()
			dirs[i] = d
		}
	}
	var hdr strings.Builder
	intro := adapter.MacosWakeIntro
	if slices.ContainsFunc(batch, func(p pendingJob) bool { return p.job.OS == osLinux }) {
		intro = adapter.JobsWakeIntro
	}
	fmt.Fprintf(&hdr, intro+"%d job(s)). ", len(batch))
	if len(rest) > 0 {
		fmt.Fprintf(&hdr, "%d other job(s) of this task did not end yet. ", len(rest))
	}
	hdr.WriteString("Inspect the results and artifacts below and continue your work.\n")
	more := notDoneText(rest)
	hdr.WriteString(more)

	summaries := make([]string, len(batch))
	maxTestSummary := min(1500, max(5400-len(more)/2, 0)/max(len(batch), 1)) // six jobs must fit
	maxNext := min(1500, max(4200-len(more)/2, 0)/max(len(batch), 1))
	summaryBytes := hdr.Len()
	for i, pj := range batch {
		j := pj.job
		ec := "none"
		if j.ExitCode != nil {
			ec = fmt.Sprint(*j.ExitCode)
		}
		dur := time.Duration(0)
		if !j.Started.IsZero() && !j.Ended.IsZero() {
			dur = j.Ended.Sub(j.Started).Round(time.Second)
		}
		host := j.Host
		if host == "" {
			host = "none"
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "\nJob %s: %s (exit %s", j.ID, j.State, ec)
		if j.Error != "" {
			fmt.Fprintf(&sb, ", %s", safetext.Cut(cleanWakeText(j.Error), 300))
		}
		fmt.Fprintf(&sb, ") duration=%s host=%s\nResults: %s\n", dur, host, j.Dir)
		if t := readTestSummary(dirs[i]); t != "" {
			sb.WriteString(clampUTF8(t, maxTestSummary))
			sb.WriteString("\nReport for the owner: artifacts/test/report.html; all results: artifacts/test/results.json\n")
		}
		if j.Next != "" {
			fmt.Fprintf(&sb, "Next: %s\n", clampUTF8(j.Next, maxNext))
		}
		summaries[i] = sb.String()
		summaryBytes += len(summaries[i])
	}

	const logHeader = "--- log tail (last 40 lines) ---\n"
	const logBudgetFloor = 128
	remaining := maxWakeInstructionBytes - summaryBytes - len(batch)*(len(logHeader)+1)
	perJobLog := 0
	if len(batch) > 0 && remaining > 0 {
		perJobLog = remaining / len(batch)
	}

	var out strings.Builder
	out.WriteString(hdr.String())
	for i := range batch {
		out.WriteString(summaries[i])
		if perJobLog >= logBudgetFloor {
			if tail := tailLog(dirs[i], wakeLogLines, perJobLog); tail != "" {
				out.WriteString(logHeader)
				out.WriteString(tail)
				if !strings.HasSuffix(tail, "\n") {
					out.WriteByte('\n')
				}
			}
		}
	}
	return clampUTF8(cleanWakeText(out.String()), maxWakeInstructionBytes)
}

// ansiRe finds the terminal escape sequences (CSI, OSC and two-byte ones).
var ansiRe = regexp.MustCompile("\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(?:\x07|\x1b\\\\)?|[ -/]*[0-~])")

// cleanWakeText keeps the text that is useful to an agent: it removes bytes
// that are not UTF-8, terminal escape sequences and control characters (NUL
// also, which Postgres text refuses). Line feed and tab stay.
func cleanWakeText(s string) string {
	s = ansiRe.ReplaceAllString(strings.ToValidUTF8(s, ""), "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r < 0x20 || (r >= 0x7f && r < 0xa0):
			return -1
		}
		return r
	}, s)
}

// tailLog gives the last lines of the log in the results folder dir (nil: none).
func tailLog(dir *os.Root, maxLines, maxBytes int) string {
	if dir == nil || maxBytes <= 0 || maxLines <= 0 {
		return ""
	}
	f, err := openRegular(dir, jobLogFile)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return ""
	}
	readSize := st.Size()
	seeked := false
	if readSize > wakeLogReadMax {
		if _, err := f.Seek(st.Size()-wakeLogReadMax, io.SeekStart); err != nil {
			return ""
		}
		readSize = wakeLogReadMax
		seeked = true
	}
	b, err := io.ReadAll(io.LimitReader(f, readSize))
	if err != nil || len(b) == 0 {
		return ""
	}
	s := cleanWakeText(string(b))
	if seeked {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
	}
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	joined := strings.Join(lines, "\n")
	if len(joined) <= maxBytes {
		return joined
	}
	const prefix = "...(truncated)\n"
	if maxBytes <= len(prefix) {
		return tailUTF8(joined, maxBytes)
	}
	return prefix + tailUTF8(joined, maxBytes-len(prefix))
}

func tailUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	start := len(s) - n
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

func clampUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	end := n
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// Run starts queued jobs in order on free hosts until ctx ends.
func (s *JobService) Run(ctx context.Context) {
	s.mu.Lock()
	s.init()
	s.mu.Unlock()
	tick := s.Tick
	if tick == 0 {
		tick = time.Second
	}
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		s.dispatch(ctx)
		s.wakeFailed(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-t.C:
		}
	}
}

// Drain returns when no job or wakeup callback runs. Call it after the context of Run ended.
func (s *JobService) Drain() {
	s.running.Wait()
	s.wakes.Wait()
}

// Stop ends the work of the service when the broker stops. Call it after the
// context of Run ended. With StateDir, the jobs stay: the queue is saved and
// a job that runs continues in its VM. With no StateDir, a job in the queue
// fails now and a job that runs fails when its command in the VM stops; Stop
// waits for that, max at most. Each result.json then has the end state, so a
// run does not wait for a job that nobody runs.
func (s *JobService) Stop(max time.Duration) {
	s.mu.Lock()
	if s.StateDir != "" {
		// The queue and the jobs that run are in the state file. The jobs
		// continue in their VMs and the next broker follows them again.
		s.save()
	} else {
		queue := s.queue
		s.queue = nil
		for _, jr := range queue {
			s.finish(jr, JobFailed, nil, jobStopQueued)
		}
	}
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.Drain(); close(done) }()
	select {
	case <-done:
	case <-time.After(max):
		log.Printf("macOS jobs: a job did not stop in %s", max)
	}
}

const (
	jobStopQueued  = "the broker stopped before the job started; send the job again"
	jobStopRunning = "the broker stopped during the job; send the job again"
)

// dispatch starts each job in the queue that can get a place on a Mac.
//
// A job that waits for a free Mac keeps its turn: a job behind it, of the
// other kind (a test plan or a command), does not join the VM of one Mac, the
// one that the job in front holds (TartPool.hold). If it did, plans could keep
// each Mac in use and a command in front would not start. The other Macs do not
// wait. A job for one Mac (SubmitCheck) that waits holds its own Mac.
func (s *JobService) dispatch(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil {
		return // the broker stops: Stop ends the jobs in the queue
	}
	// One start for each pass: a start changes the turn of the run keys.
	for s.startNext(ctx) {
	}
}

// startNext starts the first job, in the order of the turns, that can get a
// place on a Mac. It reports if it started a job. Holds s.mu.
func (s *JobService) startNext(ctx context.Context) bool {
	type group struct {
		keyID string
		plan  bool
	}
	waits := map[string]map[group]bool{} // for each system: the kinds of the jobs that wait in front
	held := map[string]bool{}            // the Macs that no job behind can join
	kept := map[string]bool{}            // the systems on which a job of the other kind waits in front of a job
	for _, jr := range s.order() {
		keyID, system := jr.buildKey.ID(), jr.spec.OS
		mine := group{keyID, jr.isPlan()}
		no, before := held, waits[system]
		if len(before) > 1 || (len(before) == 1 && !before[mine]) {
			kept[system] = true
			s.heldMac[system] = s.Pool.hold(system, s.heldMac[system])
			no = maps.Clone(held)
			no[s.heldMac[system]] = true
		}
		m, slot := s.Pool.claim(system, keyID, jr.folder(), jr.isPlan(), jr.only, no)
		if m == nil {
			if jr.only != "" {
				held[jr.only] = true
			} else {
				if before == nil {
					waits[system] = map[group]bool{}
				}
				waits[system][mine] = true
			}
			continue
		}
		s.queue = slices.DeleteFunc(s.queue, func(q *jobRun) bool { return q == jr })
		jr.slot, jr.alone = slot, s.Pool.count(m) == 1
		jr.job.State, jr.job.Started = JobRunning, time.Now().UTC()
		jr.prevStart = s.lastStart[jr.owner]
		s.lastStart[jr.owner] = jr.job.Started
		jr.job.Host = s.Pool.name(m)
		s.writeResult(jr)
		s.start(ctx, m, jr)
		s.save()
		return true
	}
	for system := range s.heldMac {
		if !kept[system] {
			delete(s.heldMac, system)
		}
	}
	return false
}

// start runs jr on host m. The time limit counts from the first start of the
// job, also after a broker start. Holds s.mu.
func (s *JobService) start(ctx context.Context, m *TartManager, jr *jobRun) {
	jctx, cancel := context.WithDeadline(ctx, jr.job.Started.Add(time.Duration(jr.spec.TimeoutS)*time.Second))
	jr.cancel = cancel
	jr.keep = s.StateDir != ""
	jr.health = func(h VMHealth) { s.Pool.noteHealth(m, h) }
	jr.runner, jr.lanes = s.Runner, s.Pool.lanes(m)
	jr.others = func() []string {
		s.mu.Lock()
		defer s.mu.Unlock()
		var out []string
		for id, o := range s.jobs {
			if o != jr && o.job.State == JobRunning && o.job.Host == jr.job.Host {
				out = append(out, id)
			}
		}
		return out
	}
	s.running.Add(1)
	go s.execute(jctx, cancel, m, jr)
}

// maxJobAttempts is the number of runs of one job: the second run is only
// for a fault of the Mac.
const maxJobAttempts = 2

func (s *JobService) execute(ctx context.Context, cancel context.CancelFunc, m *TartManager, jr *jobRun) {
	defer s.running.Done()
	defer cancel()
	slot := jr.slot
	exec := s.Exec
	if exec == nil {
		exec = vmExec
	}
	if jr.askToken && s.GHToken != nil && jr.spec.Repo != "" {
		token := s.GHToken(jr.grant.Key, jr.grant.AgentName, jr.spec.Repo)
		s.mu.Lock()
		jr.grant.GHToken = token
		s.mu.Unlock()
	}
	code, err := -1, error(nil)
	jr.use = nil // from the first run
	logw, lerr := jr.createFile(jobLogFile)
	if lerr != nil {
		err = fmt.Errorf("open log: %w", lerr)
	} else {
		if jr.resumed {
			// The host agent of the Mac connects some seconds after the broker.
			s.Pool.waitOnline(ctx, m, jobReattachWait)
		}
		code, err = exec(ctx, m, jr, logw)
		logw.Close()
	}
	var results *testplan.Results
	var why cause
	if files, ferr := jr.files(); ferr == nil {
		if jr.isPlan() {
			results = readTestResults(files)
		}
		if err == nil && code != 0 && (!jr.isPlan() || planFault(code)) {
			why = jr.use.judge(logHas(files))
		}
		files.Close()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.poke()
	// The place becomes free under s.mu. startNext asks for a place for each job
	// in turn: a place that becomes free between two jobs goes to the later one.
	// It is also free before the job can go back to the queue (again).
	s.Pool.unclaim(m, slot)
	if jr.keep && !jr.cancelled.Load() && (errors.Is(err, errJobLeft) || errors.Is(ctx.Err(), context.Canceled)) {
		// The broker stops. The state file has the job as a job that runs:
		// the next broker follows it again, or starts it if it did not start.
		return
	}
	switch {
	case jr.cancelled.Load():
		s.finish(jr, JobCancelled, nil, "cancelled")
		return
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		s.noteTests(jr, results)
		s.finish(jr, JobFailed, nil, fmt.Sprintf("timeout after %ds", jr.spec.TimeoutS))
		return
	case errors.Is(ctx.Err(), context.Canceled):
		s.finish(jr, JobFailed, nil, jobStopRunning)
		return
	}
	fault := ""
	if !why.own {
		fault = why.fault
	}
	if err != nil {
		fault = errFault(err)
	}
	if jr.isPlan() && err == nil && code == testplan.ExitNoSimulator {
		fault = faultSimulator
	}
	if fault != "" {
		jr.job.Fault = fault
		s.Pool.noteFault(m, fault)
		log.Printf("%s %s: %s: %s (run %d of %d)", jobWord(jr.spec.OS), jr.job.ID, says(jr.spec.OS, "fault of the Mac "+jr.job.Host), faultSays(jr.spec.OS, fault), jr.attempt, maxJobAttempts)
		if jr.attempt < maxJobAttempts {
			s.again(m, jr, fault)
			return
		}
	}
	s.noteTests(jr, results)
	msg := ""
	switch {
	case fault == faultDiskFull || fault == faultProcLimit:
		// The command can have a failure of its own too: the broker does not know.
		msg = "fault of the Mac: " + faultText[fault]
		if why.detail != "" {
			msg += " (" + why.detail + ")"
		}
		msg += fmt.Sprintf(". The broker ran the job %d times. Send the job again later, or tell the owner. %s", jr.attempt, logToo)
	case fault != "":
		msg = fmt.Sprintf("fault of the Mac: %s. The broker ran the job %d times. This is not a fault of the code: send the job again later, or tell the owner", faultText[fault], jr.attempt)
		if err != nil {
			msg += " (" + err.Error() + ")"
		}
	case err != nil:
		msg = err.Error()
	case why.own:
		msg = why.ownText()
	}
	msg = says(jr.spec.OS, msg)
	switch {
	case err != nil:
		s.finish(jr, JobFailed, nil, msg)
	case code == 0:
		s.finish(jr, JobPassed, &code, "")
	default:
		s.finish(jr, JobFailed, &code, msg)
	}
}

// again puts a job back at the front of the queue for its second run, after
// a fault of the Mac. The log of the first run stays as log-run1.txt. A Mac
// that did not answer, or whose VM stopped, gets no job for a short time, so
// the job goes to a different Mac if one is free. Holds s.mu.
func (s *JobService) again(m *TartManager, jr *jobRun, fault string) {
	if files, err := jr.files(); err == nil {
		_ = files.Rename(jobLogFile, fmt.Sprintf("log-run%d.txt", jr.attempt))
		files.Close()
	}
	if fault == faultNoAnswer || fault == faultVMStopped {
		s.Pool.cool(m, hostCoolDown)
	}
	jr.attempt++
	jr.resumed = false
	jr.job.State, jr.job.Attempt, jr.job.Host = JobQueued, jr.attempt, ""
	jr.job.Started = time.Time{}
	s.lastStart[jr.owner] = jr.prevStart
	s.queue = append([]*jobRun{jr}, s.queue...)
	s.writeResult(jr)
	s.save()
}

// Faults of the Mac. A job that fails with one of them gets a second run.
const (
	faultDiskFull  = "disk-full"
	faultProcLimit = "process-limit"
	faultVMStopped = "vm-stopped"
	faultNoAnswer  = "mac-no-answer"
	faultSimulator = "simulator"
)

// planFault reports if a job of a test plan with this exit code gets a second
// run after a fault of the Mac. After the tests started, a second run of all
// the tests costs too much: the runner repeats a test that a tool stopped by
// itself, and the agent can send only the tests that did not run.
func planFault(code int) bool { return code == testplan.ExitBuild }

var faultText = map[string]string{
	faultDiskFull:  "the disk of the build VM was full",
	faultProcLimit: "the build VM could not start a process (its process limit)",
	faultVMStopped: "the build VM stopped during the job",
	faultNoAnswer:  "the Mac did not answer",
	faultSimulator: "a Simulator of the test plan did not start",
}

// faultSays gives the words for a fault of a computer with this system.
func faultSays(system, fault string) string { return says(system, faultText[fault]) }

// hostCoolDown is the time with no new job for a Mac that did not answer.
var hostCoolDown = 2 * time.Minute

// errFault names the fault of the Mac that gave a job the error err ("": none).
func errFault(err error) string {
	var ns *errNotStarted
	switch {
	case errors.As(err, &ns), errors.Is(err, errMacGone):
		return faultNoAnswer
	case errors.Is(err, errJobLost):
		return faultVMStopped
	case errors.Is(err, errNoRoom):
		return faultDiskFull
	}
	return ""
}

// logEnd gives the last 32 MiB of the job log in the results folder dir.
func logEnd(dir *os.Root) []byte {
	f, err := openRegular(dir, jobLogFile)
	if err != nil {
		return []byte{}
	}
	defer f.Close()
	const max = 32 << 20
	if st, serr := f.Stat(); serr == nil && st.Size() > max {
		_, _ = f.Seek(st.Size()-max, io.SeekStart)
	}
	b, _ := io.ReadAll(io.LimitReader(f, max))
	return b
}

// writeResult writes result.json. Holds s.mu. Errors are only logged: the
// API still has the state.
func (s *JobService) writeResult(jr *jobRun) {
	b, _ := json.MarshalIndent(s.view(jr), "", "  ")
	files, err := jr.files()
	if err == nil {
		defer files.Close()
		var f *os.File
		if f, err = createRegular(files, "result.json.tmp", jr.grant.UID, jr.grant.GID); err == nil {
			_, err = f.Write(append(b, '\n'))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
		}
	}
	if err == nil {
		err = files.Rename("result.json.tmp", "result.json")
	}
	if err != nil {
		log.Printf("job %s: write result: %v", jr.job.ID, err)
	}
}

// AgentSet returns a function that is true when names has "all", or the
// agent name of the run (as a slug), or its agent ID.
func AgentSet(names []string) func(wire.RunRequest) bool {
	set := map[string]bool{}
	for _, n := range names {
		if s := nameRef(splitAgent(n)); s != "" {
			set[s] = true
		}
	}
	return func(req wire.RunRequest) bool {
		return set["all"] || set[nameRef(req.Key.Platform, req.AgentName)] || set[nameRef(req.Key.Platform, req.Key.Agent)]
	}
}
