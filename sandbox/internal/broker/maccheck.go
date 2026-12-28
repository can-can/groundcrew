package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// The check of a new Mac: when it is online, the broker builds its VM image, runs
// one job on it and then the sample test plan of this repository. Only the last
// one proves that a Simulator starts and that the film works. The steps of the
// optional part macos come from here. A Linux machine has no VM image and no
// Simulator, so its check is only one job.

// The IDs of the steps, in the order of the page.
const (
	stepMacAdded     = "mac_added"
	stepMacAgent     = "mac_agent"
	stepMacOnline    = "mac_online"
	stepMacImage     = "mac_image"
	stepMacFirstJob  = "mac_first_job"
	stepMacFirstTest = "mac_first_test"
)

// The three parts of the check, in their order.
const (
	macImage = "image"
	macJob   = "job"
	macTest  = "test"
)

var macChecks = []string{macImage, macJob, macTest}

const (
	macCheckLook = 5 * time.Second  // the time between two looks at a Mac
	macAskLimit  = 30 * time.Second // the time for one answer of a Mac
	// More than jobReattachWait: a Mac that goes away is not a timeout.
	macJobTime  = 30 * time.Minute
	macTestTime = 90 * time.Minute
	// macQuiet is the time with no output after which the step tells it.
	macQuiet = 15 * time.Minute

	// macFaultLimit is the number of looks, one after the other, in which a Mac
	// that is online gives a fault for its image, until the step fails: 2 minutes,
	// or more when the Mac answers late.
	macFaultLimit = 24
	// macLostLimit is the same for the jobs of one part that lose the connection
	// while the Mac is online. Each one ran two times, and waited 10 minutes for the
	// connection each time.
	macLostLimit = 3

	macCheckCmd  = "xcodebuild -version"
	macCheckPlan = "macos/sample/plan.yml"
	macFilm      = "film.mp4"

	macTextMax     = 300  // bytes of a cause
	macOutputLines = 12   // the last lines of a job that failed
	macOutputMax   = 1500 // bytes of them
)

const (
	noMacCheck   = "Groundcrew did not check this Mac, because it was here before. To start the check, select \"Start the check\" on the page Machines."
	macAway      = "The Mac is not connected. "
	macContinues = macAway + "The check continues when the Mac is online."
	macTooOld    = "The host agent on this Mac is too old to tell the state of the VM image. "
	noMacSample  = "This Groundcrew does not have the files of the sample test. On the Docker host, run \"%s\". Then the check continues."
	noMacJobs    = "This Groundcrew runs no macOS jobs (--jobs-url is empty)."
)

// macState is what the state file has about one Mac.
type macState struct {
	// Added is the time when the Mac came into the list. A Mac with the same
	// name and a different time is a different one.
	Added time.Time `json:"added,omitzero"`
	Seen  bool      `json:"seen,omitempty"` // its host agent was connected one time
	// Passed: a job passed on this Mac, a check or a job of an agent.
	Passed bool `json:"passed,omitempty"`
	// Asked is the part from which a person started the check. The check of a Mac
	// of .env runs only when a person started it.
	Asked string        `json:"asked,omitempty"`
	Image macCheckState `json:"image,omitzero"`
	Job   macCheckState `json:"job,omitzero"`
	Test  macCheckState `json:"test,omitzero"`
}

// macCheckState is the state of one part of the check.
type macCheckState struct {
	State string    `json:"state,omitempty"` // "", running, done, failed
	Ended time.Time `json:"ended,omitzero"`
	Error string    `json:"error,omitempty"`
	// Began is the start of the build that the broker follows, in the time of
	// the Mac (image).
	Began  time.Time `json:"began,omitzero"`
	Job    string    `json:"job,omitempty"`    // the ID of the job
	Output string    `json:"output,omitempty"` // its last lines, when it failed
	// The result of the sample plan (test).
	Tests   int  `json:"tests,omitempty"` // UI tests that passed
	Flows   int  `json:"flows,omitempty"` // Maestro flows that passed
	Seconds int  `json:"seconds,omitempty"`
	Film    bool `json:"film,omitempty"`
}

// part gives the state of one of macChecks.
func (st *macState) part(name string) *macCheckState {
	switch name {
	case macImage:
		return &st.Image
	case macJob:
		return &st.Job
	}
	return &st.Test
}

// open gives the first part that is not done ("": the check is complete).
func (st *macState) open() string {
	for _, p := range macChecks {
		if st.part(p).State != stepDone {
			return p
		}
	}
	return ""
}

// skipParts closes the parts that a computer with this system does not have.
func (st *macState) skipParts(system string) {
	if system == osLinux {
		st.Image.State, st.Test.State = stepDone, stepDone
	}
}

// skipsImage tells if a person started a job on a Mac whose host agent cannot
// tell the state of its image. A job that passes proves that it is there.
func (st *macState) skipsImage() bool { return st.Asked == macJob || st.Asked == macTest }

// MacPartView is the Mac whose steps the page Setup shows.
type MacPartView struct {
	Name string `json:"name"`
	Film bool   `json:"film"` // GET /api/macs/<name>/film has the film of the check
}

// MacImages asks a Mac about its VM image (*hostlink.Server).
type MacImages interface {
	ImageStatus(ctx context.Context, host string) (hostlink.ImageStatus, error)
	ImageBuild(ctx context.Context, host string) (hostlink.ImageStatus, error)
}

// MacCheck checks each Mac of the store with its own goroutine. It continues at
// the first part that is not good, also after a broker start.
type MacCheck struct {
	O    *OnboardingService // has the state file
	Macs *MacService
	Link MacImages
	Jobs *JobService // nil: no macOS jobs
	// Sample is the sample app as a patch (LoadMacSample). Empty: the last part
	// of the check fails.
	Sample []byte
	// Dir has one folder for each Mac, with the film and the files of the job
	// that runs.
	Dir  string
	Look time.Duration // 0: macCheckLook

	ctx  context.Context // of Start
	stop context.CancelFunc

	syncing sync.Mutex // one change of the list of the goroutines at a time
	mu      sync.Mutex
	live    map[string]*macLive
}

// macLive is what the broker knows about a Mac only while it runs. MacCheck.mu
// protects the last five.
type macLive struct {
	stop  context.CancelFunc
	ended chan struct{}
	look  chan struct{} // look at once

	image hostlink.ImageStatus // the last answer
	old   bool                 // the host agent does not know the verbs of the image
	fault string               // why there is no answer
	// faults is the number of looks with a fault, one after the other.
	faults int
	lost   int // the jobs of macLostLimit
}

// checkedMac is a Mac of the pool.
type checkedMac struct {
	name   string
	os     string // as MacSettings.OS
	env    bool   // it is in .env
	joined bool   // it has a token
	added  time.Time
	agents []string
}

// macs gives the Macs in the order of the pool.
func (c *MacCheck) macs() []checkedMac {
	var out []checkedMac
	for _, m := range c.Macs.Env {
		out = append(out, checkedMac{name: m.Name, env: true, joined: true})
	}
	for _, m := range c.Macs.Store.List() {
		i := slices.IndexFunc(out, func(o checkedMac) bool { return o.name == m.Name })
		if i < 0 {
			out = append(out, checkedMac{name: m.Name, os: m.OS, joined: m.TokenSHA256 != "", added: m.Added})
			i = len(out) - 1
		}
		out[i].agents = m.Agents
	}
	return out
}

func (c *MacCheck) find(name string) (checkedMac, bool) {
	macs := c.macs()
	i := slices.IndexFunc(macs, func(m checkedMac) bool { return m.name == name })
	if i < 0 {
		return checkedMac{}, false
	}
	return macs[i], true
}

// Listed tells if a person added a Mac on the page.
func (c *MacCheck) Listed() bool {
	return slices.ContainsFunc(c.Macs.Store.List(), func(m MacSettings) bool { return m.OS == "" })
}

// kept gives the saved state of a Mac.
func (c *MacCheck) kept(name string) macState {
	c.O.mu.Lock()
	defer c.O.mu.Unlock()
	c.O.load()
	return c.O.st.Macs[name]
}

// keep changes the saved state of a Mac.
func (c *MacCheck) keep(name string, change func(st *macState)) {
	c.O.mu.Lock()
	defer c.O.mu.Unlock()
	c.O.load()
	old := c.O.st.Macs[name]
	next := old
	if change(&next); next == old {
		return
	}
	macs := maps.Clone(c.O.st.Macs)
	if macs == nil {
		macs = map[string]macState{}
	}
	macs[name] = next
	c.O.st.Macs = macs
	c.O.saveLog()
}

// Start begins the checks. Call it one time, after JobService.Restore and before
// JobService.Run.
func (c *MacCheck) Start(ctx context.Context) {
	c.syncing.Lock()
	c.ctx, c.stop = context.WithCancel(ctx)
	c.live = map[string]*macLive{}
	c.syncing.Unlock()
	c.Sync()
}

// Stop ends the checks and waits for them. A build and a job continue on the Mac.
func (c *MacCheck) Stop() {
	c.stop()
	c.syncing.Lock()
	defer c.syncing.Unlock()
	for _, l := range c.live {
		<-l.ended
	}
}

// Sync makes the checks equal to the list of the Macs (MacService.Changed).
func (c *MacCheck) Sync() {
	c.syncing.Lock()
	defer c.syncing.Unlock()
	if c.ctx == nil || c.ctx.Err() != nil {
		return
	}
	macs := c.macs()
	c.O.mu.Lock()
	c.O.load()
	saved := c.O.st.Macs
	c.O.mu.Unlock()
	for name, st := range saved {
		i := slices.IndexFunc(macs, func(m checkedMac) bool { return m.name == name })
		if i < 0 || !macs[i].env && !st.Added.IsZero() && !st.Added.Equal(macs[i].added) {
			c.forget(name)
		}
	}
	for _, m := range macs {
		if !m.env {
			c.keep(m.name, func(st *macState) {
				st.Added = m.added
				st.skipParts(m.os)
			})
		} else if c.kept(m.name).Asked == "" {
			continue // an old installation: no check starts by itself
		}
		if c.live[m.name] == nil {
			c.begin(m.name)
		}
	}
}

// begin starts the goroutine of a Mac. c.syncing is held.
func (c *MacCheck) begin(name string) {
	ctx, stop := context.WithCancel(c.ctx)
	l := &macLive{stop: stop, ended: make(chan struct{}), look: make(chan struct{}, 1)}
	c.mu.Lock()
	c.live[name] = l
	c.mu.Unlock()
	// Until the Mac tells that its image is there.
	st := c.kept(name)
	c.noteImage(name, st.Image.State != stepDone)
	go func() {
		defer close(l.ended)
		for ctx.Err() == nil {
			if c.step(ctx, name, l) {
				continue
			}
			select {
			case <-ctx.Done():
			case <-l.look:
			case <-time.After(orTime(c.Look, macCheckLook)):
			}
		}
	}()
}

// forget removes all about a Mac that is not in the list now. c.syncing is held.
func (c *MacCheck) forget(name string) {
	if l := c.live[name]; l != nil {
		l.stop()
		<-l.ended
		c.mu.Lock()
		delete(c.live, name)
		c.mu.Unlock()
	}
	if c.Jobs != nil {
		c.Jobs.cancelOf(key.MacCheck(name))
	}
	if err := os.RemoveAll(filepath.Join(c.Dir, name)); err != nil {
		log.Printf("Mac %s: the files of its check stay: %v", name, err)
	}
	c.O.mu.Lock()
	defer c.O.mu.Unlock()
	macs := maps.Clone(c.O.st.Macs)
	delete(macs, name)
	c.O.st.Macs = macs
	c.O.saveLog()
}

// JobPassed is for JobService.Passed. A Mac that is not in the list now gets no
// entry: the next Mac with its name must not have this proof.
func (c *MacCheck) JobPassed(mac string) {
	if _, ok := c.find(mac); ok {
		c.keep(mac, func(st *macState) { st.Passed = true })
		c.noteImage(mac, false)
	}
}

// noteImage keeps the jobs of the agents away from a Mac with no VM image. A Mac
// on which a job passed has its build VM, so it works with no image; and a Mac of
// .env works as before its check.
func (c *MacCheck) noteImage(name string, missing bool) {
	m, _ := c.find(name)
	c.Macs.Pool.noteImage(name, missing && !m.env && !c.kept(name).Passed)
}

func (c *MacCheck) isOnline(name string) bool {
	h := c.Macs.Pool.byName(name)
	return h.M != nil && h.online()
}

// step does the next small part of the check of a Mac. It reports if there is
// more to do at once.
func (c *MacCheck) step(ctx context.Context, name string, l *macLive) bool {
	online := c.isOnline(name)
	if online {
		c.keep(name, func(st *macState) { st.Seen = true })
	}
	st := c.kept(name)
	open := st.open()
	c.mu.Lock()
	old := l.old
	if !online { // a Mac that is away gives no fault
		l.fault, l.faults = "", 0
	}
	c.mu.Unlock()
	if open == macImage && old && !st.Passed && st.skipsImage() && st.Job.State != stepFailed {
		open = macJob // open() after the image: the test comes after a job that passed
	}
	switch {
	case open == "":
		c.keep(name, func(st *macState) {
			if st.open() == "" { // a person can start the check now
				st.Asked = ""
			}
		})
		return false
	case st.part(open).State == stepFailed: // the person starts it again
		return false
	case open == macImage:
		return online && c.image(ctx, name, l, st)
	}
	return c.job(name, open, l, st, online)
}

// image looks at the VM image, and starts its build when there is none.
func (c *MacCheck) image(ctx context.Context, name string, l *macLive, st macState) bool {
	ask := func(f func(ctx context.Context, host string) (hostlink.ImageStatus, error)) (hostlink.ImageStatus, error) {
		actx, cancel := context.WithTimeout(ctx, macAskLimit)
		defer cancel()
		return f(actx, name)
	}
	// told keeps the last answer of this look for the steps. The status before a
	// build is not the last one: a good status and a build that cannot start is a
	// look with a fault.
	told := func(s hostlink.ImageStatus, err error) {
		if ctx.Err() != nil {
			return
		}
		var (
			old  *hostlink.ErrOldAgent
			gone *hostlink.ErrNotConnected
		)
		c.mu.Lock()
		defer c.mu.Unlock()
		l.old = errors.As(err, &old)
		switch {
		case err == nil:
			l.image, l.fault, l.faults = s, "", 0
		case l.old || errors.As(err, &gone):
			l.fault, l.faults = "", 0
		default:
			l.fault = safeText(err.Error())
			l.faults++
		}
	}
	done := func() bool {
		c.noteImage(name, false)
		c.keep(name, func(st *macState) { st.Image = macCheckState{State: stepDone, Ended: c.O.now().UTC()} })
		return true
	}
	s, err := ask(c.Link.ImageStatus)
	if err != nil {
		told(s, err)
		var old *hostlink.ErrOldAgent
		if ctx.Err() != nil || !errors.As(err, &old) {
			return false
		}
		// The jobs work as before, and one that passed is a proof.
		c.noteImage(name, false)
		if st.Passed {
			return done()
		}
		return st.skipsImage() && st.Job.State != stepFailed
	}
	c.noteImage(name, s.State != hostlink.ImageReady)
	// A state "failed" is from an earlier build when the broker follows no build,
	// or when the build that it follows started later (a person built by hand).
	switch follows := st.Image.State == stepRunning; {
	case s.State == hostlink.ImageReady:
		told(s, nil)
		return done()
	case s.State == hostlink.ImageFailed && follows && !s.Started.Before(st.Image.Began):
		told(s, nil)
		c.keep(name, func(st *macState) {
			st.Image.State, st.Image.Ended, st.Image.Error = stepFailed, c.O.now().UTC(), safeText(s.Error)
		})
		return false
	case s.State != hostlink.ImageBuilding:
		if s, err = ask(c.Link.ImageBuild); err != nil {
			told(s, err)
			return false
		}
		log.Printf("Mac %s: the broker started the build of the VM image", name)
	}
	told(s, nil)
	c.keep(name, func(st *macState) { st.Image = macCheckState{State: stepRunning, Began: s.Started} })
	return false
}

// job sends the job of a part, or looks for its end.
func (c *MacCheck) job(name, part string, l *macLive, st macState, online bool) bool {
	if c.Jobs == nil || part == macTest && len(c.Sample) == 0 {
		return false
	}
	set := func(change func(p *macCheckState)) { c.keep(name, func(st *macState) { change(st.part(part)) }) }
	if id := st.part(part).Job; id != "" {
		j, known := c.result(name, id)
		if known && !j.done() {
			return false
		}
		// Look again after the result: a job that ended because the Mac went
		// away since the first look does not count.
		online = online && c.isOnline(name)
		c.mu.Lock()
		if online && lostConnection(j) {
			l.lost++
		}
		ended := known && (!macLost(j, online) || l.lost >= macLostLimit)
		if ended {
			l.lost = 0
		}
		c.mu.Unlock()
		if ended {
			c.jobEnded(name, part, j)
			return true
		}
		// The Mac went away during the job, or the job is not known any more:
		// this job runs again, and not the parts before it.
		set(func(p *macCheckState) { p.Job = "" })
	}
	if !online {
		return false
	}
	k := key.MacCheck(name)
	// No job has a repository or a token: the sample app goes to the Mac with the
	// job of the test.
	sp, sample := JobSpec{Cmd: macCheckCmd, TimeoutS: int(macJobTime / time.Second)}, []byte(nil)
	if m, _ := c.find(name); m.os == osLinux {
		sp.OS, sp.Cmd = osLinux, linuxCheckCmd
	}
	if part == macTest {
		sp = JobSpec{Test: &TestSpec{Plan: macCheckPlan}, TimeoutS: int(macTestTime / time.Second)}
		sample = c.Sample
	}
	if j, ok := c.Jobs.activeOf(k); ok {
		// The last broker stopped after it sent the job and before it kept the ID.
		if j.Cmd == sp.title() {
			set(func(p *macCheckState) { p.State, p.Job = stepRunning, j.ID })
		}
		return false
	}
	fail := func(err error) bool {
		set(func(p *macCheckState) {
			*p = macCheckState{State: stepFailed, Ended: c.O.now().UTC(), Error: safeText(err.Error())}
		})
		return false
	}
	dir := filepath.Join(c.Dir, name)
	c.dropJobs(name) // only the last job keeps its files
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fail(err)
	}
	j, err := c.Jobs.SubmitCheck(JobGrant{Key: k, Workdir: dir, UID: os.Getuid(), GID: os.Getgid()}, sp, sample, name)
	if err != nil {
		return fail(err)
	}
	set(func(p *macCheckState) { *p = macCheckState{State: stepRunning, Job: j.ID} })
	return false
}

func (c *MacCheck) dropJobs(name string) {
	if err := os.RemoveAll(filepath.Join(c.Dir, name, jobsDirName)); err != nil {
		log.Printf("Mac %s: the files of its last check job stay: %v", name, err)
	}
}

// result gives a job as it is now. A job that ended before this broker started
// is only in its folder. false: nobody runs it now.
func (c *MacCheck) result(name, id string) (Job, bool) {
	if j, ok := c.Jobs.peek(id); ok {
		return j, true
	}
	var j Job
	b, err := os.ReadFile(filepath.Join(c.jobDir(name, id), "result.json"))
	if err != nil || json.Unmarshal(b, &j) != nil {
		return Job{}, false
	}
	return j, j.done()
}

func (c *MacCheck) jobDir(name, id string) string {
	return filepath.Join(c.Dir, name, jobsDirName, id)
}

func lostConnection(j Job) bool { return strings.Contains(j.Error, says(j.OS, errMacGone.Error())) }

// macLost tells if a job has no result because the Mac went away, or because the
// broker stopped.
func macLost(j Job, online bool) bool {
	return j.State == JobFailed && j.ExitCode == nil &&
		(!online || lostConnection(j) || j.Error == jobStopQueued || j.Error == jobStopRunning)
}

// jobEnded keeps the result of a check job.
func (c *MacCheck) jobEnded(name, part string, j Job) {
	dir := c.jobDir(name, j.ID)
	p := macCheckState{State: stepFailed, Ended: j.Ended, Job: j.ID}
	what := "The job " + j.Cmd
	if part == macTest {
		what = "The sample test plan"
	}
	switch {
	case j.State == JobPassed && part == macTest:
		c.testPassed(name, dir, j, &p)
	case j.State == JobPassed:
		p.State = stepDone
	case j.State == JobCancelled:
		p.Error = "The job was cancelled."
	case j.ExitCode == nil || j.Error != "": // Fault can be from the first run
		p.Error = what + " failed: " + safeText(j.Error)
	default:
		p.Error = fmt.Sprintf("%s failed (exit code %d).", what, *j.ExitCode)
	}
	if p.State == stepFailed && j.State == JobFailed {
		p.Output = jobOutput(dir)
	}
	c.keep(name, func(st *macState) { *st.part(part) = p })
	if p.State == stepDone {
		c.dropJobs(name)
	}
	log.Printf("Mac %s: the check %s: %s", name, part, p.State)
}

// testPassed reads the results of the sample plan and keeps its film.
func (c *MacCheck) testPassed(name, dir string, j Job, p *macCheckState) {
	const passed = "The sample test plan passed, but "
	dir = filepath.Join(dir, "artifacts", "test")
	r, err := testplan.ReadResults(filepath.Join(dir, "results.json"))
	if err != nil {
		p.Error = passed + "it gave no results."
		return
	}
	video := ""
	for _, it := range r.Items {
		switch {
		case it.State != testplan.Passed:
		case it.Kind == "maestro":
			p.Flows++
			video = it.Video
		default:
			p.Tests++
		}
	}
	if video == "" || !filepath.IsLocal(video) {
		p.Error = passed + "the report has no film."
		return
	}
	if err := copyFilm(filepath.Join(dir, video), filepath.Join(c.Dir, name, macFilm)); err != nil {
		log.Printf("Mac %s: copy the film: %s", name, safeText(err.Error())) // the VM gave the file name
		p.Error = passed + "the broker could not keep its film."
		return
	}
	p.State, p.Film, p.Seconds = stepDone, true, int(j.Ended.Sub(j.Started)/time.Second)
}

// copyFilm puts a copy of the file from at to. The old file stays when there is a
// fault.
func copyFilm(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(to), ".film-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(out.Name(), to)
}

// safeText makes one short line of text with no secret and no address.
func safeText(text string) string {
	return safetext.Line(safetext.Addresses(safetext.Secrets(text)), macTextMax)
}

// jobOutput gives the last lines of the log in the folder of a job for the page. It cuts the text
// after the secrets are away: a part of a token has no known form.
func jobOutput(dir string) string {
	const cutMark = "...(truncated)\n"
	files, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer files.Close()
	text := tailLog(files, 4*macOutputLines, wakeLogReadMax/2)
	if t, was := strings.CutPrefix(text, cutMark); was {
		_, text, _ = strings.Cut(t, "\n") // the first line has no start
	}
	var out []string
	size := 0
	lines := strings.Split(safetext.Addresses(safetext.Secrets(text)), "\n")
	for _, line := range slices.Backward(lines) {
		// The lines of the broker have only IDs and folders of the VM.
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "== macos job") || strings.HasPrefix(line, "== linux job") {
			continue
		}
		line = clampUTF8(line, macOutputMax/3)
		if size += len(line) + 1; len(out) == macOutputLines || size > macOutputMax {
			break
		}
		out = append(out, line)
	}
	slices.Reverse(out)
	return strings.Join(out, "\n")
}

// Check starts the check of a Mac again at one part. The parts after it run again
// too. The error is errBusy when the check runs.
func (c *MacCheck) Check(name, part string) error {
	if !slices.Contains(macChecks, part) {
		return errBadInput("The step must be image, job or test.")
	}
	m, ok := c.find(name)
	if !ok {
		return errNoMac(name)
	}
	if m.os == osLinux && part != macJob {
		return errBadInput("The check of a Linux machine has only the step job.")
	}
	_, l := c.liveOf(name)
	busy := false
	c.keep(name, func(st *macState) {
		open := st.open()
		waits := open == "" || st.part(open).State == stepFailed || m.env && st.Asked == "" || c.blocked(st, l, m.env) != ""
		if busy = !waits; busy {
			return
		}
		st.Asked = part
		from := slices.Index(macChecks, part)
		// A Mac of .env can have no result at all: then all parts run.
		if i := slices.Index(macChecks, open); i >= 0 {
			from = min(from, i)
		}
		for _, p := range macChecks[from:] {
			*st.part(p) = macCheckState{}
		}
		st.skipParts(m.os)
	})
	if busy {
		return errBusy("The check of the Mac " + name + " runs now.")
	}
	c.Sync()
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.live[name]; p != nil {
		p.fault, p.faults = "", 0
		select {
		case p.look <- struct{}{}:
		default:
		}
	}
	return nil
}

// liveOf gives a copy of what the broker knows now, and the channel for a look.
func (c *MacCheck) liveOf(name string) (look chan struct{}, l macLive) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.live[name]; p != nil {
		return p.look, *p
	}
	return nil, macLive{}
}

// blocked tells why the first open part cannot run now ("": it can). The check
// continues with no click when the cause goes away, so it is not saved.
func (c *MacCheck) blocked(st *macState, l macLive, env bool) string {
	switch open := st.open(); {
	case open == macImage:
		if l.faults >= macFaultLimit {
			return "The Mac gives a fault each time that Groundcrew asks for its VM image: " + l.fault + ". The check continues when the fault is away."
		}
		if l.old && !st.Passed && (!st.skipsImage() || st.Job.State == stepFailed) {
			if env {
				return macTooOld + "Install the host agent again on this Mac (docs/macos.md), or start the first job."
			}
			return macTooOld + "Update the host agent with a new join command for this Mac, or start the first job."
		}
	case open != "" && c.Jobs == nil:
		return noMacJobs
	case open == macTest && len(c.Sample) == 0:
		return fmt.Sprintf(noMacSample, c.O.A.Commands.Update())
	}
	return ""
}

// routes adds the check and its film to the page mux.
func (c *MacCheck) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	// The answer comes at once; the page reads the result from the steps.
	mux.HandleFunc("POST /api/macs/{name}/check", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Step string `json:"step"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in) != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return
		}
		if err := c.Check(r.PathValue("name"), in.Step); err != nil {
			macFail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	mux.HandleFunc("GET /api/macs/{name}/film", auth(func(w http.ResponseWriter, r *http.Request) {
		// The name is one of the list, so it is no path.
		m, ok := c.find(r.PathValue("name"))
		if !ok {
			adminFail(w, http.StatusNotFound, "There is no such Mac.")
			return
		}
		f, err := os.Open(filepath.Join(c.Dir, m.name, macFilm))
		if err != nil {
			adminFail(w, http.StatusNotFound, "There is no film of this Mac.")
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			adminFail(w, http.StatusNotFound, "There is no film of this Mac.")
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "", fi.ModTime(), f)
	}))
}
