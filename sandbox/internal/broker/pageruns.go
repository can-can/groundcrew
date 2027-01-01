package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/localrun"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The task service of the page, the command groundcrew and the skill. A task is
// one conversation with a program. Each run of the task continues it. In the
// code, the names are PageRun...

const (
	// pageRunsKept is how many tasks stay, in memory and in the history file.
	pageRunsKept = 50
	// pageLinesKept is how many of the last output lines of a task stay in
	// memory, and pageBytesKept is the most bytes of them.
	pageLinesKept = 2000
	pageBytesKept = 1 << 20
	// pageLineMax is the most characters of a line. A longer line is cut.
	pageLineMax = 4000
	// pageStopLook is the time between two looks for the end of a stopped
	// program.
	pageStopLook = 100 * time.Millisecond

	// pageExitWait bounds the wait for the end of the programs when the broker
	// stops. Docker kills the broker after 10 seconds.
	pageExitWait = 5 * time.Second
	// pageSaveEvery is the time between two writes of the history file for
	// the new output of an active task.
	pageSaveEvery = 30 * time.Second
)

// pageStopWait bounds the wait for the end of a stopped program after the run
// API client left. It is more than the relay needs to kill a program. It is a
// variable for the tests.
var pageStopWait = time.Minute

// The places that start a task.
const (
	fromPage     = "page"
	fromCommand  = "command"
	fromArtifact = "artifact" // the owner asked on the page of an artifact
)

// pageNameRe is the form of a task ID and of an agent name of a page run:
// they become folder names.
var pageNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// errNoTask says that the service does not know the task.
var errNoTask = errors.New("there is no task with this ID")

// PageRunSpec is the request for a run of the page.
type PageRunSpec struct {
	Program string // claude or codex
	Agent   string // empty: the program name
	Task    string // empty: a new ID
	Prompt  string
	Repo    string // owner/name; empty: no repository
	Ref     string // a branch, tag or commit of Repo; empty: the default branch
	// Continue starts one more run of the task Task. Program, Agent, Repo and
	// Ref then come from the first run of the task.
	Continue bool
	// Resume is for a task that is not in the list any more: a new entry of the
	// list goes on with the folders and the session of Task.
	Resume bool
	From   string // page, command or artifact; empty: page
}

// PageRunView is a task as the page shows it. The values are of its last run.
type PageRunView struct {
	Task     string    `json:"task"`
	Program  string    `json:"program"`
	Agent    string    `json:"agent"`
	Prompt   string    `json:"prompt"` // with no secret values
	Repo     string    `json:"repo"`
	Ref      string    `json:"ref"`
	From     string    `json:"from"`
	State    string    `json:"state"` // running, done, failed
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended,omitzero"`
	Seconds  int       `json:"seconds"`
	ExitCode *int      `json:"exit_code"` // nil: no exit code of the program
	Error    string    `json:"error"`
	Runs     int       `json:"runs"` // the number of runs of the task
	// Stopping says that the owner stopped the active run, and that its
	// program did not end yet.
	Stopping bool `json:"stopping"`
	// Output has output lines of all runs of the task. The line with no end of
	// an active run can be the last one.
	Output []string `json:"output"`
	// FirstLine is the number of the first line in Output, counted from 1 over
	// all runs of the task.
	FirstLine int `json:"first_line"`
	// Lines is the number of the last line that is complete.
	Lines int `json:"lines"`
}

// PageRuns starts runs for the page through the run API of the broker and
// keeps the last tasks. A run does not wait at a usage limit.
type PageRuns struct {
	BrokerURL string
	Token     string // the broker token
	// WorkRoot is where the work volume is, in the broker and in each
	// sandbox.
	WorkRoot string
	File     string           // the history file ("" keeps no file)
	Now      func() time.Time // nil: time.Now
	// SaveEvery is the time between two writes of the history file for the
	// new output of an active task. 0: 30 seconds.
	SaveEvery time.Duration
	// RunFunc does one run: body is a wire.RunRequest and out gets the output
	// of the program. limit is the text of a usage limit that stopped the
	// run. A negative exit says that there is no exit code. nil: the run API
	// of the broker.
	RunFunc func(ctx context.Context, body []byte, out io.Writer) (exit int, limit string, err error)
	// Ready tells if a sandbox can start and has the program. nil: yes.
	Ready func(program string) error
	// EndStream ends the runs of the key in the way of the button Stop run of
	// the page (see Admin.StopRunsOf), and reports if the broker still has a
	// run of the key. nil: a stop only sends SIGTERM.
	EndStream func(key.Key) (active bool)
	// Continues reports if the run with this ID continues after a stop of the
	// broker. The next broker follows it again (see pageruns_resume.go). nil: no
	// run continues.
	Continues func(runID string) bool
	// DropSandboxes deletes the sandboxes of the key (see CleanUp).
	DropSandboxes func(ctx context.Context, k key.Key) error
	// StopWait bounds the wait for the end of the programs when Ctx ends. 0: 5
	// seconds.
	StopWait time.Duration
	// Ctx ends when the broker stops. nil: context.Background().
	Ctx context.Context
	// Log writes a fault of the service. nil: log.Printf.
	Log func(format string, args ...any)

	mu     sync.Mutex
	loaded bool
	runs   []*pageRun // the oldest start first

	saveMu sync.Mutex // one write of the history file at a time
	// busy counts the goroutines of the runs, which can write the history
	// file. Close and the tests wait for it.
	busy sync.WaitGroup
}

// pageRun is one task. The mutex of PageRuns guards view, cancel, stopped,
// noExit, lost and first; out has its own.
type pageRun struct {
	view    PageRunView // without Seconds, Stopping, Output, FirstLine and Lines
	cancel  context.CancelFunc
	stopped bool // the owner stopped the active run
	// noExit says that the program of the active run did not report its end.
	noExit bool
	// lost says that the program of the last run can still run in the sandbox of
	// the task. It is also for a sandbox with the Claude folder of all tasks (see
	// pageruns_lost.go). No run of the task can start until the broker deleted
	// that sandbox.
	lost bool
	// first is the task at the end of its first run, with its last lines. It
	// is not in the history file.
	first *PageRunView
	out   lineTail
	// runID is the active run in the broker, "" before its start.
	runID string
	// saved is the output of the active run that is in the history file.
	saved runclient.Position
}

// active reports if a run of the task is active.
func (r *pageRun) active() bool { return r.view.Ended.IsZero() }

// Start makes the folders of the run and starts it. It returns before the run
// ends.
func (p *PageRuns) Start(spec PageRunSpec) (PageRunView, error) {
	spec.Prompt = strings.TrimSpace(spec.Prompt)
	if spec.Prompt == "" {
		return PageRunView{}, errBadInput("the prompt is empty")
	}
	switch spec.From {
	case "":
		spec.From = fromPage
	case fromPage, fromCommand, fromArtifact:
	default:
		return PageRunView{}, errBadInput(fmt.Sprintf("unknown from %q: use page or command", spec.From))
	}
	if !spec.Continue {
		if err := newTask(&spec); err != nil {
			return PageRunView{}, err
		}
	}
	if p.Ready != nil {
		if err := p.Ready(spec.Program); err != nil {
			return PageRunView{}, err
		}
	}
	v, err := p.start(spec)
	if err != nil {
		return PageRunView{}, err
	}
	p.save()
	return v, nil
}

// newTask checks the values of a new task and sets the empty ones.
func newTask(spec *PageRunSpec) error {
	if spec.Program != wire.ProgramClaude && spec.Program != wire.ProgramCodex {
		return errBadInput("The program must be claude or codex.")
	}
	if spec.Agent == "" {
		spec.Agent = spec.Program
	}
	if spec.Task == "" {
		spec.Task = localrun.NewTaskID()
	}
	if !pageNameRe.MatchString(spec.Agent) || !pageNameRe.MatchString(spec.Task) {
		return errBadInput("the agent and the task must be 1 to 64 characters of A-Z, a-z, 0-9, _ and -")
	}
	if spec.Repo == "" && spec.Ref != "" {
		return errBadInput("A branch, tag or commit needs a repository.")
	}
	// The values go into a shell command (see repoPrep).
	if err := wire.RepoOK(repoOf(spec.Repo, spec.Ref)); err != nil {
		return errBadInput(err.Error())
	}
	return nil
}

func repoOf(name, ref string) *wire.Repo {
	if name == "" {
		return nil
	}
	return &wire.Repo{Name: name, Ref: ref}
}

// start takes the place of the task and starts the run. The lock is held from
// the look for an active run to the new active run, so that of two starts of a
// task only one wins.
func (p *PageRuns) start(spec PageRunSpec) (PageRunView, error) {
	parent := p.Ctx
	if parent == nil {
		parent = context.Background()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// Close waits for the runs after this time.
	if parent.Err() != nil {
		return PageRunView{}, errBusy("The broker stops now. Try again after some seconds.")
	}
	p.load()
	old := p.find(spec.Task)
	if spec.Continue && old < 0 {
		return PageRunView{}, errNoTask
	}
	if old >= 0 && p.runs[old].active() {
		return PageRunView{}, taskRunsNow
	}
	if old >= 0 && p.runs[old].lost {
		return PageRunView{}, errOldSandbox
	}
	v := PageRunView{
		Task: spec.Task, Program: spec.Program, Agent: spec.Agent,
		Repo: spec.Repo, Ref: spec.Ref, Runs: 1,
	}
	if spec.Continue {
		v = p.runs[old].view
		v.Runs++
		v.Ended, v.ExitCode, v.Error = time.Time{}, nil, ""
	}
	v.From, v.State, v.Started = spec.From, "running", p.now()
	// The program gets the prompt as it is. The broker keeps and shows it with
	// no secret values.
	v.Prompt = safetext.Secrets(spec.Prompt)
	if spec.From == fromArtifact {
		// The person sees the words that they wrote, not the advice for the agent.
		v.Prompt = adapter.ArtifactWords(v.Prompt)
	}

	k, body, session, err := p.request(v, spec.Prompt, spec.Continue || spec.Resume)
	if err != nil {
		return PageRunView{}, err
	}

	var r *pageRun
	if spec.Continue {
		r = p.runs[old]
		r.out.add(promptLine(v.Prompt))
		if !session {
			r.out.add(noSessionLine)
		}
	} else {
		r = &pageRun{}
	}
	if old >= 0 {
		p.runs = slices.Delete(p.runs, old, old+1)
	}
	ctx, cancel := context.WithCancel(parent)
	r.view, r.cancel, r.stopped, r.noExit, r.runID, r.saved = v, cancel, false, false, "", runclient.Position{}
	p.runs = append(p.runs, r)
	p.drop()
	p.busy.Add(1)
	run := p.RunFunc
	if run == nil {
		run = func(ctx context.Context, body []byte, out io.Writer) (int, string, error) {
			return p.brokerRun(parent, ctx, r, body, out)
		}
	}
	go p.do(parent, ctx, r, k, body, r.out.begin(), run)
	return p.viewOf(r, 0), nil
}

// taskKey is the key of the sandbox of a task.
func taskKey(v PageRunView) key.Key {
	return key.Local(v.Agent, v.Task)
}

// request makes the folders of a run of the task v and gives its key and the
// body for the run API. With cont, session tells if the program continues its
// last session.
func (p *PageRuns) request(v PageRunView, prompt string, cont bool) (k key.Key, body []byte, session bool, err error) {
	k = taskKey(v)
	work, _ := localrun.TaskFolders(p.WorkRoot, v.Program, v.Task)
	req, session, err := promptRequest(work, v.Program, "", prompt, repoOf(v.Repo, v.Ref), cont)
	if err != nil {
		return k, nil, false, err
	}
	req.Key, req.NoWait = k, true
	body, err = json.Marshal(req)
	return k, body, session, err
}

// promptRequest makes the folders of a task that has only a prompt, and the request
// of its run. With cont, the run continues the last session of the task when there is one.
func promptRequest(work, program, model, prompt string, repo *wire.Repo, cont bool) (req wire.RunRequest, session bool, err error) {
	config, cwd := localrun.ConfigIn(work, program), work
	if repo != nil {
		cwd = localrun.RepoDir(work, repo.Name)
	}
	if err := localrun.MakeFolders(program, work, config, cwd); err != nil {
		return req, false, fmt.Errorf("make the folders of the task: %w", err)
	}
	session = cont && localrun.HasSession(program, config)
	return wire.RunRequest{
		Argv:    localrun.Argv(program, model, prompt, session),
		Env:     localrun.Env(program, config),
		Cwd:     cwd,
		Paths:   []string{work, config},
		Program: program,
		Repo:    repo,
	}, session, nil
}

// noSessionLine is the line in the output of a run that continues a task with no
// session of its program: the first run did not start, or the task is from an
// older broker.
const noSessionLine = "There is no earlier conversation of this task. This run starts a new one with the files of the task."

// promptLine is the line in the output before the run that continues a task.
func promptLine(prompt string) string {
	const head, tail = "--- ", " ---"
	return head + cutLine(strings.Join(strings.Fields(prompt), " "), pageLineMax-len(head)-len(tail), false) + tail
}

// Get returns the task with all output lines that stay.
func (p *PageRuns) Get(task string) (PageRunView, bool) {
	return p.GetAfter(task, 0)
}

// GetAfter returns the task with the output lines whose number is more than
// after.
func (p *PageRuns) GetAfter(task string, after int) (PageRunView, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	i := p.find(task)
	if i < 0 {
		return PageRunView{}, false
	}
	return p.viewOf(p.runs[i], after), true
}

// List returns all tasks, the newest start first, each one with no output.
func (p *PageRuns) List() []PageRunView {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	out := []PageRunView{}
	for _, r := range slices.Backward(p.runs) {
		v := p.stateOf(r)
		v.Output, v.Lines = []string{}, r.out.count()
		out = append(out, v)
	}
	return out
}

// firstEnd gives the task as it was at the end of its first run.
func (p *PageRuns) firstEnd(task string) (PageRunView, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	i := p.find(task)
	if i < 0 || p.runs[i].first == nil {
		return PageRunView{}, false
	}
	return *p.runs[i].first, true
}

// Stop ends the active run of the task. It returns before the program ended:
// the task stays active until then. It is not an error when no run of the task
// is active.
func (p *PageRuns) Stop(task string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	i := p.find(task)
	if i < 0 {
		return errNoTask
	}
	if r := p.runs[i]; r.active() {
		r.stopped = true
		r.cancel()
	}
	return nil
}

// StopRunsOf stops each run of the key as the button Stop run of the page does,
// and reports if there is a run of the key. A run that starts now cannot stop
// yet: the caller tries again. It is for PageRuns.EndStream.
func (a *Admin) StopRunsOf(k key.Key) bool {
	a.mu.Lock()
	var ids []string
	active := false
	for id, r := range a.runs {
		if r.key != k {
			continue
		}
		active = true
		if !r.stopping {
			ids = append(ids, id)
		}
	}
	a.mu.Unlock()
	for _, id := range ids {
		_ = a.StopRun(id)
	}
	return active
}

// WorkFile gives the size of the file name, which is directly in the work
// folder of the task. A program in the sandbox writes that folder, so a link
// is not a file here.
func (p *PageRuns) WorkFile(task, name string) (size int64, ok bool) {
	if !pageNameRe.MatchString(task) || strings.Contains(name, "/") {
		return 0, false
	}
	// The program has no part in the work folder path.
	work, _ := localrun.Folders(p.WorkRoot, "", "", task)
	st, err := os.Lstat(filepath.Join(work, name))
	if err != nil || !st.Mode().IsRegular() {
		return 0, false
	}
	return st.Size(), true
}

// workLineMax is the most characters that WorkLine gives.
const workLineMax = 200

// WorkLine gives the first line with a text of the file name, which is directly in the
// work folder of the task, with no secret and no control character. "" when there is
// none. A program in the sandbox writes the folder and can change it at any time, so the
// open follows no link out of the folder and does not wait for a pipe.
func (p *PageRuns) WorkLine(task, name string) string {
	if _, ok := p.WorkFile(task, name); !ok {
		return ""
	}
	work, _ := localrun.Folders(p.WorkRoot, "", "", task)
	root, err := os.OpenRoot(work)
	if err != nil {
		return ""
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, 4<<10))
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimSpace(strings.ToValidUTF8(string(b), "")), "\n")
	return safetext.Line(safetext.Secrets(first), workLineMax)
}

type runFunc = func(ctx context.Context, body []byte, out io.Writer) (exit int, limit string, err error)

// do runs r and records its end. parent ends when the broker stops, ctx also
// when the owner stops the run.
func (p *PageRuns) do(parent, ctx context.Context, r *pageRun, k key.Key, body []byte, out io.Writer, run runFunc) {
	defer p.busy.Done()
	if p.File != "" {
		ended := make(chan struct{})
		defer close(ended)
		p.busy.Add(1)
		go p.saveOutput(&r.out, r.out.changes(), ended)
	}
	done := make(chan runResult, 1)
	go func() {
		exit, limit, err := run(ctx, body, out)
		done <- runResult{exit, limit, err}
	}()
	if p.leaves(parent, ctx, r, done) {
		return // the next broker follows the run
	}
	var res runResult
	programEnded := true
	select {
	case res = <-done:
		if !res.programEnded() { // the broker can still be ending the program
			done <- res
			res, programEnded = p.awaitStop(parent, k, done)
		}
	case <-ctx.Done():
		res, programEnded = p.awaitStop(parent, k, done)
	}
	lost := p.end(parent, r, res, programEnded)
	p.save()
	// When the broker stops, the next one deletes the sandbox.
	if lost && parent.Err() == nil && p.DropSandboxes != nil {
		p.cleanUpTask(parent, k)
	}
}

// saveOutput writes the history file from time to time while the output of a
// run changes, so that a hard end of the broker loses only the last part.
func (p *PageRuns) saveOutput(out *lineTail, seen uint64, ended <-chan struct{}) {
	defer p.busy.Done()
	every := p.SaveEvery
	if every <= 0 {
		every = pageSaveEvery
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ended:
			return
		case <-tick.C:
			if n := out.changes(); n != seen {
				seen = n
				p.save()
			}
		}
	}
}

// runResult is what a RunFunc gives.
type runResult struct {
	exit  int
	limit string
	err   error
}

// programEnded reports if the result shows that the program of the run ended, or
// did not start. After another error, for example a connection that broke, it can
// still run.
func (r runResult) programEnded() bool {
	var refused *runclient.StatusError
	return r.err == nil || errors.Is(r.err, runclient.ErrUnwanted) || errors.As(r.err, &refused)
}

// awaitStop waits until a run that was stopped or that broke ended: the RunFunc
// returned and the broker has no run of the key. So a new run of the task
// cannot start while the old program runs. When the broker stops, it waits only
// for the RunFunc, for StopWait at most. programEnded is false when the program
// can still run; NoExit can say this also.
func (p *PageRuns) awaitStop(parent context.Context, k key.Key, done <-chan runResult) (res runResult, programEnded bool) {
	returned := false
	tick := time.NewTicker(pageStopLook)
	defer tick.Stop()
	var late <-chan time.Time
	exits := parent.Done()
	for {
		active := parent.Err() == nil && p.EndStream != nil && p.EndStream(k)
		if returned && !active {
			// The broker ends a run only after the end of its program, or it
			// calls NoExit.
			confirmed := parent.Err() == nil && p.EndStream != nil
			return res, confirmed || res.programEnded()
		}
		select {
		case res = <-done:
			returned, done = true, nil
			if parent.Err() == nil {
				late = time.After(pageStopWait)
			}
		case <-tick.C:
		case <-late:
			p.logf("tasks: the program of the task %s did not end after a stop", k.TaskID)
			return res, false
		case <-exits:
			exits, late = nil, time.After(p.stopWait())
		}
	}
}

func (p *PageRuns) stopWait() time.Duration {
	if p.StopWait > 0 {
		return p.StopWait
	}
	return pageExitWait
}

// end records the end of the active run of r. programEnded says that its program
// does not run anymore. It reports if the task is lost.
func (p *PageRuns) end(parent context.Context, r *pageRun, res runResult, programEnded bool) (lost bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer r.cancel()
	r.lost = !programEnded || r.noExit
	lost = r.lost
	// A run that did not get to its end can stop in the middle of a token.
	r.out.end(parent.Err() != nil || r.stopped || res.err != nil)
	r.view.Ended = p.now()
	r.view.State = "failed"
	defer func() {
		if r.view.Runs == 1 {
			v := lastOutput(p.viewOf(r, 0))
			r.first = &v
		}
	}()
	switch {
	case parent.Err() != nil:
		r.view.Error = "The broker stopped."
		return lost
	case r.stopped:
		r.view.Error = "Stopped by the owner."
		return lost
	case res.err != nil:
		r.view.Error = safetext.Body([]byte(res.err.Error()))
		return lost
	case res.limit != "":
		r.view.Error = safetext.Body([]byte(res.limit))
	case res.exit == 0:
		r.view.State = "done"
	}
	if res.exit >= 0 {
		r.view.ExitCode = &res.exit
	}
	return lost
}

// brokerRun is the run function of the run API of the broker. When ctx ends, the
// program gets SIGTERM, but not at a broker stop when the run continues. For a
// run that does not, Close waits a short time for the end of the program. A stop
// of the owner also uses EndStream. When ctx ends before the program started, it
// does not start.
func (p *PageRuns) brokerRun(parent, ctx context.Context, r *pageRun, body []byte, out io.Writer) (int, string, error) {
	client, sigs, stop := p.client(parent, ctx, r)
	defer stop()
	stdout, stderr := streamsOf(out)
	// The program gets no input: the prompt is in argv.
	return pageResult(client.Run(strings.NewReader(""), stdout, stderr, "/v1/runs", body, sigs))
}

// pageResult gives the result of a run as the page needs it.
func pageResult(res runclient.Result, err error) (int, string, error) {
	var se *runclient.StatusError
	switch {
	case errors.As(err, &se) && se.Locked():
		return -1, "Groundcrew is locked. Unlock it first, then try again.", nil
	case errors.As(err, &se) && se.Limit() != nil:
		// The run did not start.
		return -1, pageLimitText(se.Limit()), nil
	case err != nil:
		return -1, "", err
	case res.Limit != nil && !res.Signaled:
		return res.ExitCode, pageLimitText(res.Limit), nil
	}
	return res.ExitCode, "", nil
}

// pageLimitText tells the person about a usage limit.
func pageLimitText(l *runclient.Limit) string {
	s, until := "The program is at its usage limit", l.Until.UTC().Format("2006-01-02 15:04 UTC")
	if !l.Until.IsZero() && !l.Guess {
		s += " until " + until
	}
	if r := strings.TrimRight(strings.TrimSpace(l.Reason), "."); r != "" {
		s += ": " + r
	}
	s += "."
	if !l.Until.IsZero() && l.Guess {
		s += " Groundcrew permits runs again at " + until + "."
	}
	return s
}

func (p *PageRuns) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// find gives the index of the task, or -1. p.mu is held.
func (p *PageRuns) find(task string) int {
	return slices.IndexFunc(p.runs, func(r *pageRun) bool { return r.view.Task == task })
}

// drop removes the tasks with the oldest start, down to pageRunsKept. A task that
// is active or lost stays. p.mu is held.
func (p *PageRuns) drop() {
	for i := 0; i < len(p.runs) && len(p.runs) > pageRunsKept; {
		if p.runs[i].active() || p.runs[i].lost {
			i++
			continue
		}
		p.runs = slices.Delete(p.runs, i, i+1)
	}
}

// viewOf gives the view of r at this time, with the output lines after the line
// after. p.mu is held.
func (p *PageRuns) viewOf(r *pageRun, after int) PageRunView {
	v := p.stateOf(r)
	v.Output, v.FirstLine, v.Lines = r.out.after(after)
	return v
}

// stateOf gives the view of r at this time with no output and no line numbers.
// p.mu is held.
func (p *PageRuns) stateOf(r *pageRun) PageRunView {
	v := r.view
	end := v.Ended
	if end.IsZero() {
		end = p.now()
	}
	v.Seconds = int(end.Sub(v.Started).Seconds())
	v.Stopping = r.stopped && r.active()
	return v
}

// lineTail keeps the last output lines of a task, each one with no secret
// values and cut at pageLineMax characters. It is safe for more than one
// goroutine.
type lineTail struct {
	mu      sync.Mutex
	lines   []string
	size    int    // the bytes of lines
	dropped int    // the number of lines before lines[0]
	run     int    // the number of the writer that can write
	part    []byte // the start of the line with no end yet, not redacted
	over    bool   // the line is longer than part can keep
	writes  uint64 // the number of writes that changed the lines
	// got is the number of stdout and stderr bytes of the run, and whole the
	// same at the end of the last complete line.
	got, whole [2]int64
}

// changes gives a number that grows with each new output.
func (t *lineTail) changes() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.writes
}

// count gives the number of the last line that is complete.
func (t *lineTail) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dropped + len(t.lines)
}

// pagePartMax is the most bytes of a line that are kept before the redaction.
// It is much more than pageLineMax characters, so that a token at the cut is
// whole.
const pagePartMax = 32 << 10

// runOutput is the writer of one run.
type runOutput struct {
	t      *lineTail
	run    int
	stream int // 0: stdout, or the two; 1: stderr
}

// Write adds b to the lines. After the end of its run, it drops b.
func (o runOutput) Write(b []byte) (int, error) {
	t := o.t
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(b)
	if o.run == t.run && n > 0 {
		t.writes++
	}
	for o.run == t.run && len(b) > 0 {
		line, rest, end := bytes.Cut(b, []byte("\n"))
		room := min(len(line), pagePartMax-len(t.part))
		t.part = append(t.part, line[:room]...)
		t.over = t.over || room < len(line)
		b = rest
		t.got[o.stream] += int64(len(line))
		if t.over {
			t.whole = t.got // the rest of a very long line is not in the lines
		}
		if end {
			t.got[o.stream]++
			t.whole = t.got
			t.push(t.line(false))
			t.part, t.over = t.part[:0], false
		}
	}
	return n, nil
}

// begin gives the writer for the next run.
func (t *lineTail) begin() io.Writer {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.got, t.whole = [2]int64{}, [2]int64{}
	return runOutput{t, t.run, 0}
}

// end makes the line with no end a line, and ends the writer of the run. With
// open, the run can be in the middle of the line.
func (t *lineTail) end(open bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.part) > 0 {
		t.push(t.line(open))
		t.part, t.over = t.part[:0], false
	}
	t.run++
}

// add adds a line of the broker.
func (t *lineTail) add(line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.push(line)
}

// push adds a line that is redacted and cut. t.mu is held.
func (t *lineTail) push(line string) {
	t.lines = append(t.lines, line)
	t.size += len(line)
	for len(t.lines) > pageLinesKept || t.size > pageBytesKept {
		t.size -= len(t.lines[0])
		t.lines = t.lines[1:]
		t.dropped++
	}
}

// line gives the text of t.part for the view. With open, more of the line can
// come. t.mu is held.
func (t *lineTail) line(open bool) string {
	s := string(t.part)
	// The last word of a line that is not whole can be a part of a token,
	// which the patterns do not know.
	if open || t.over {
		s = strings.TrimRightFunc(s, isTokenRune)
	}
	return cutLine(safetext.Secrets(s), pageLineMax, t.over)
}

// isTokenRune reports if r can be a character of a token.
func isTokenRune(r rune) bool {
	return r == '_' || r == '-' || r == '.' || r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

// after gives a copy of the lines whose number is more than n, with the line
// that has no end yet. first is the number of the first one, and last is the
// number of the last line that is complete.
func (t *lineTail) after(n int) (out []string, first, last int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	last = t.dropped + len(t.lines)
	start := min(max(n-t.dropped, 0), len(t.lines))
	out = append([]string{}, t.lines[start:]...)
	if len(t.part) > 0 && n <= last {
		out = append(out, t.line(true))
	}
	cut := max(0, len(out)-pageLinesKept)
	return out[cut:], t.dropped + start + cut + 1, last
}

// urlEnd finds a URL at the end of a text.
var urlEnd = regexp.MustCompile(`https?://[^\s"'<>\\]*$`)

// cutLine gives s when it has n characters at most, and if not, its start with
// the sign … (n characters at most). more says that s is already the start of a
// longer line. A URL is cut only after a slash: the start of the number of a
// pull request is the number of a different one.
func cutLine(s string, n int, more bool) string {
	s = strings.TrimSuffix(s, "\r")
	if !more && utf8.RuneCountInString(s) <= n {
		return s
	}
	chars, next := 0, ' '
	if more {
		next = 'x' // not known: it can continue a URL
	}
	for i, r := range s {
		if chars == n-1 {
			s, next = s[:i], r
			break
		}
		chars++
	}
	if u := urlEnd.FindStringIndex(s); u != nil && urlEnd.MatchString(s+string(next)) {
		s = s[:strings.LastIndexByte(s, '/')+1]
	}
	return s + "…"
}
