package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

const (
	checkSample = "the files of the sample"
)

// fakeMacs are the host agents of the Macs, as the check sees them.
type fakeMacs struct {
	mu     sync.Mutex
	online map[string]bool
	image  map[string]hostlink.ImageStatus
	old    map[string]bool // the host agent does not know the verbs
	// verb runs at each request (status or build) to a Mac that is online. Its
	// error is the answer. nil: off.
	verb   func(verb string) error
	builds []string
}

func (f *fakeMacs) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeMacs) isOnline(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.online[name]
}

func (f *fakeMacs) ImageStatus(_ context.Context, host string) (hostlink.ImageStatus, error) {
	return f.ask("status", host)
}

func (f *fakeMacs) ask(name, host string) (hostlink.ImageStatus, error) {
	f.mu.Lock()
	verb := f.verb
	f.mu.Unlock()
	if verb != nil && f.isOnline(host) {
		if err := verb(name); err != nil {
			return hostlink.ImageStatus{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case !f.online[host]:
		return hostlink.ImageStatus{}, &hostlink.ErrNotConnected{Host: host}
	case f.old[host]:
		return hostlink.ImageStatus{}, &hostlink.ErrOldAgent{Host: host}
	}
	st := f.image[host]
	if st.State == "" {
		st.State = hostlink.ImageNone
	}
	return st, nil
}

func (f *fakeMacs) ImageBuild(_ context.Context, host string) (hostlink.ImageStatus, error) {
	if st, err := f.ask("build", host); err != nil || st.State == hostlink.ImageBuilding || st.State == hostlink.ImageReady {
		return st, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.builds = append(f.builds, host)
	f.image[host] = hostlink.ImageStatus{State: hostlink.ImageBuilding, Started: time.Now().Add(-38 * time.Minute), Phase: "== Homebrew formulae: git gh"}
	return f.image[host], nil
}

func (f *fakeMacs) built() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.builds)
}

// checkFix is a broker with the check of the Macs. start makes a broker from
// the same files, so stop and start are a new start of the broker.
type checkFix struct {
	*onboardingFix
	macs   *fakeMacs
	env    []MacSettings
	files  string // the folder with the files of the broker
	sample string

	svc  *MacService
	jobs *JobService
	exec *keepExec
	c    *MacCheck
	stop func()
}

func newCheckFix(t *testing.T, env ...MacSettings) *checkFix {
	t.Helper()
	f := &checkFix{onboardingFix: newOnboardingFix(t, checkGood), env: env, files: t.TempDir(), sample: checkSample,
		macs: &fakeMacs{online: map[string]bool{}, image: map[string]hostlink.ImageStatus{}, old: map[string]bool{}}}
	f.start()
	t.Cleanup(func() { f.stop() })
	return f
}

func (f *checkFix) start() {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f.s = &OnboardingService{File: filepath.Join(f.files, "onboarding.json"), A: f.a, Store: f.m.Store, GitHub: f.s.GitHub, Runs: f.a.PageRuns}
	f.svc = &MacService{Env: f.env, EnvAgents: []string{"Env Agent"}, Default: MacSettings{CPU: 4, MemoryMB: 8192},
		Store: &MacStore{File: filepath.Join(f.files, "macs.json")}, Pool: &TartPool{}, Link: &hostlink.Server{}, StateDir: filepath.Join(f.files, "tart"),
		Platforms: NewPlatforms(fakeIssues{}), IdleStop: time.Hour, CleanEvery: time.Hour}
	f.svc.Start(ctx)
	f.exec = &keepExec{started: make(chan *jobRun, 16), release: make(chan int, 16)}
	f.jobs = &JobService{Pool: f.svc.Pool, Exec: f.exec.exec, Tick: 5 * time.Millisecond, StateDir: filepath.Join(f.files, "jobs"),
		Runner: NewTestRunner([]byte("x")), GHToken: func(key.Key, string, string) string { return "own-token-123" }}
	f.c = &MacCheck{O: f.s, Macs: f.svc, Link: f.macs, Jobs: f.jobs, Sample: []byte(f.sample), Dir: filepath.Join(f.files, "mac-checks"), Look: 5 * time.Millisecond}
	f.s.HasMac = func() bool { return len(f.env) > 0 }
	f.s.MacSteps, f.s.MacPart, f.s.MacOnPage = f.c.Steps, f.c.Part, f.c.Listed
	f.jobs.Passed = f.c.JobPassed
	f.svc.Changed = f.c.Sync
	f.a.Onboarding, f.a.MacCheck, f.a.Pool, f.a.Jobs = f.s, f.c, f.svc.Pool, f.jobs
	f.fakeOnline()
	f.jobs.Restore(ctx)
	f.c.Start(ctx)
	done := make(chan struct{})
	go func() { f.jobs.Run(ctx); close(done) }()
	f.stop = sync.OnceFunc(func() {
		f.c.Stop() // before the end of ctx: a broker with a fault does not end it
		cancel()
		<-done
		f.jobs.Stop(5 * time.Second)
	})
	srv := httptest.NewServer(AdminHandler(f.a, pageKey))
	f.t.Cleanup(srv.Close)
	f.url = srv.URL
}

// fakeOnline gives each Mac of the pool the fake connection.
func (f *checkFix) fakeOnline() {
	p := f.svc.Pool
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.Hosts {
		name := p.Hosts[i].Name
		p.Hosts[i].Online = func() bool { return f.macs.isOnline(name) }
	}
}

func (f *checkFix) restart() { f.t.Helper(); f.stop(); f.start() }

// add puts a Mac that joined into the list. It is not online.
func (f *checkFix) add(name string) {
	f.t.Helper()
	must(f.t, f.svc.Add(MacSettings{Name: name, Agents: []string{"Leo"}}))
	f.fakeOnline()
	_, err := f.svc.Join(name)
	must(f.t, err)
}

func (f *checkFix) online(name string, on bool) { f.macs.set(func() { f.macs.online[name] = on }) }

func (f *checkFix) setImage(name string, st hostlink.ImageStatus) {
	f.macs.set(func() { f.macs.image[name] = st })
}

func (f *checkFix) ready(name string) {
	f.setImage(name, hostlink.ImageStatus{State: hostlink.ImageReady})
}

// step gives a step of the Mac name.
func (f *checkFix) step(name, id string) StepView {
	f.t.Helper()
	for _, s := range f.c.stepsOf(name) {
		if s.ID == id {
			return s
		}
	}
	f.t.Fatalf("the Mac %s has no step %s", name, id)
	return StepView{}
}

// wait waits until the step has the state and a detail with the text.
func (f *checkFix) wait(name, id, state, detail string) StepView {
	f.t.Helper()
	var s StepView
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if s = f.step(name, id); s.State == state && strings.Contains(s.Detail, detail) {
			return s
		}
	}
	f.t.Fatalf("the step %s of %s is %q %q; want %q %q", id, name, s.State, s.Detail, state, detail)
	return s
}

// job waits for the start of the next job.
func (f *checkFix) job() *jobRun {
	f.t.Helper()
	select {
	case jr := <-f.exec.started:
		return jr
	case <-time.After(10 * time.Second):
		f.t.Fatal("no job started")
		return nil
	}
}

// each gives each job its own end: the result ends the job with a code.
func (f *checkFix) each() func(jr *jobRun, code int) {
	var mu sync.Mutex
	ends := map[*jobRun]chan int{}
	end := func(jr *jobRun) chan int {
		mu.Lock()
		defer mu.Unlock()
		if ends[jr] == nil {
			ends[jr] = make(chan int, 1)
		}
		return ends[jr]
	}
	f.jobs.Exec = func(ctx context.Context, _ *TartManager, jr *jobRun, _ *os.File) (int, error) {
		f.exec.started <- jr
		select {
		case c := <-end(jr):
			return c, nil
		case <-ctx.Done():
			return -1, errJobLeft
		}
	}
	return func(jr *jobRun, code int) { end(jr) <- code }
}

// submit sends a job of an agent for an issue.
func (f *checkFix) submit(issue string, sp JobSpec) {
	f.t.Helper()
	tok := f.jobs.Grant(JobGrant{Key: issueKey(issue), Workdir: f.t.TempDir(), UID: os.Getuid(), GID: os.Getgid()})
	_, err := f.jobs.Submit(tok, sp, nil)
	must(f.t, err)
}

const filmText = "0123456789 the film"

// endTest ends the test job with the results of the sample plan.
func (f *checkFix) endTest(jr *jobRun, film bool) {
	f.t.Helper()
	dir := filepath.Join(jr.dir, "artifacts", "test")
	must(f.t, os.MkdirAll(filepath.Join(dir, "videos"), 0o755))
	r := testplan.Results{Items: []testplan.ItemResult{{Kind: "xctest", State: testplan.Passed}, {Kind: "maestro", State: testplan.Passed}}}
	if film {
		r.Items[1].Video = "videos/check.mp4"
		must(f.t, os.WriteFile(filepath.Join(dir, "videos", "check.mp4"), []byte(filmText), 0o644))
	}
	b, _ := json.Marshal(r)
	must(f.t, os.WriteFile(filepath.Join(dir, "results.json"), b, 0o644))
	f.exec.release <- 0
}

func (f *checkFix) states(name string) string {
	var out []string
	for _, s := range f.c.stepsOf(name) {
		out = append(out, s.State)
	}
	return strings.Join(out, " ")
}

func (f *checkFix) check(name, step string) (int, string) {
	f.t.Helper()
	r, b := f.do("POST", "/api/macs/"+name+"/check", pageKey, `{"step":"`+step+`"}`, true)
	return r.StatusCode, b
}

// The full procedure of a new Mac, with each state on the way.
func TestTheCheckOfANewMac(t *testing.T) {
	f := newCheckFix(t)
	f.coreDone()
	must(t, f.s.SetPart(partMacos, choiceYes))
	v := f.view()
	wantNext(t, v, stepMacAdded)
	if s := stepOf(t, v, stepMacAdded); s.State != stepTodo || s.Who != "person" || s.Part != partMacos || s.Say == "" {
		t.Fatalf("%+v", s)
	}
	must(t, f.svc.Add(MacSettings{Name: "mini-1", Agents: []string{"Leo", "Mia"}}))
	f.fakeOnline()
	v = f.view()
	if s := stepOf(t, v, stepMacAdded); s.State != stepDone || s.Detail != "mini-1. Agents that can send macOS jobs: Env Agent, Leo, Mia." {
		t.Fatalf("%+v", s)
	}
	wantNext(t, v, stepMacAgent)
	want := StepView{ID: stepMacAgent, Part: partMacos, Who: "terminal", State: stepTodo, Where: "mac:mini-1", Do: "sh scripts/onboard.sh mac-join mini-1"}
	if s := stepOf(t, v, stepMacAgent); s.Say == "" || s.State != want.State || s.Who != want.Who || s.Where != want.Where || s.Do != want.Do {
		t.Fatalf("%+v", s)
	}
	if got := f.states("mini-1"); got != "done todo todo todo todo todo" {
		t.Fatal(got)
	}
	_, err := f.svc.Join("mini-1")
	must(t, err)
	f.wait("mini-1", stepMacAgent, stepRunning, "waits for the host agent")

	f.online("mini-1", true)
	s := f.wait("mini-1", stepMacImage, stepRunning, "38 min. Now: the tools are installed in the image.")
	if s.Who != "groundcrew" || s.Say == "" || f.states("mini-1") != "done done done running todo todo" {
		t.Fatalf("%+v %s", s, f.states("mini-1"))
	}
	wantNext(t, f.view(), stepMacImage)
	f.ready("mini-1")

	jr := f.job()
	// The first job proves only that a build VM works: it gets no code.
	if len(jr.patch) > 0 || jr.spec.Cmd != "xcodebuild -version" || jr.spec.Repo != "" || jr.spec.Base != "" || jr.job.Host != "mini-1" ||
		jr.grant.GHToken != "" || jr.grant.Key != key.MacCheck("mini-1") {
		t.Fatalf("%+v", jr)
	}
	f.wait("mini-1", stepMacFirstJob, stepRunning, "xcodebuild -version")
	wantStep(t, f.view(), stepMacImage, stepDone, "The VM image is there.")
	f.exec.release <- 0

	jr = f.job()
	if jr.spec.Test == nil || jr.spec.Test.Plan != "macos/sample/plan.yml" || string(jr.patch) != checkSample || jr.spec.Repo != "" || jr.spec.Base != "" ||
		jr.spec.Cmd != "" || jr.grant.GHToken != "" {
		t.Fatalf("%+v", jr.spec)
	}
	f.wait("mini-1", stepMacFirstTest, stepRunning, "")
	if p := f.view().Mac; p == nil || *p != (MacPartView{Name: "mini-1"}) {
		t.Fatalf("%+v", p)
	}
	f.endTest(jr, true)
	f.wait("mini-1", stepMacFirstTest, stepDone, "The sample test plan passed: 1 UI test and 1 flow, 0 s.")
	v = f.view()
	wantNext(t, v, "")
	if *v.Mac != (MacPartView{Name: "mini-1", Film: true}) {
		t.Fatalf("%+v", v.Mac)
	}
	// The files of the jobs go. The film stays.
	waitUntil(t, "the job folders go", func() bool {
		l, _ := os.ReadDir(filepath.Join(f.c.Dir, "mini-1"))
		return len(l) == 1 && l[0].Name() == "film.mp4"
	})
	// The Mac page has the same steps.
	if m := f.a.State().Macs[0]; !m.Film || len(m.Steps) != 3 || m.Steps[2].ID != stepMacFirstTest || m.Steps[2].State != stepDone {
		t.Fatalf("%+v", m)
	}
	// Nothing runs a second time, also after a new start.
	f.restart()
	time.Sleep(50 * time.Millisecond)
	if len(f.exec.started) != 0 || f.macs.built() != 1 || f.states("mini-1") != "done done done done done done" {
		t.Fatalf("%d jobs, %d builds, %s", len(f.exec.started), f.macs.built(), f.states("mini-1"))
	}
}

// The broker starts again in each step of the check.
func TestTheCheckContinuesAfterABrokerStart(t *testing.T) {
	f := newCheckFix(t)
	f.add("mini")
	f.restart() // before the Mac was online
	f.online("mini", true)
	f.wait("mini", stepMacImage, stepRunning, "Now:")

	// The image builds. The Mac connects some time after the broker.
	f.stop()
	f.online("mini", false)
	f.start()
	f.wait("mini", stepMacImage, stepRunning, "The build continues on the Mac")
	f.wait("mini", stepMacOnline, stepRunning, "not connected")
	f.online("mini", true)
	f.wait("mini", stepMacImage, stepRunning, "38 min. Now: the tools are installed in the image.")
	if f.macs.built() != 1 {
		t.Fatalf("%d builds", f.macs.built())
	}
	// The build ends while the broker is off.
	f.stop()
	f.ready("mini")
	f.start()

	first := f.job()
	f.wait("mini", stepMacFirstJob, stepRunning, "") // the state file has the job
	f.restart()
	again := f.job()
	if again.job.ID != first.job.ID || !again.resumed {
		t.Fatalf("job %s, then %s", first.job.ID, again.job.ID)
	}
	f.exec.release <- 0
	test := f.job()
	f.wait("mini", stepMacFirstTest, stepRunning, "")
	f.restart()
	again = f.job()
	if again.job.ID != test.job.ID {
		t.Fatalf("job %s, then %s", test.job.ID, again.job.ID)
	}
	f.endTest(again, true)
	f.wait("mini", stepMacFirstTest, stepDone, "passed")
	if len(f.exec.started) != 0 {
		t.Fatal("a job ran two times")
	}
}

// A job that ended before the check saw its end: the result is only in the
// folder of the job. And a job that the state file of the jobs lost runs again.
func TestTheCheckFindsTheEndOfAJobAfterABrokerStart(t *testing.T) {
	f := newCheckFix(t)
	f.add("mini")
	f.ready("mini")
	f.online("mini", true)
	jr := f.job()
	f.wait("mini", stepMacFirstJob, stepRunning, "")
	f.c.Stop() // from here, the check does not see the end
	f.exec.release <- 0
	waitUntil(t, "the job ends", func() bool { j, _ := f.jobs.peek(jr.job.ID); return j.done() })
	f.restart()
	test := f.job()
	if test.spec.Test == nil {
		t.Fatalf("the first job ran again: %+v", test.spec)
	}
	f.wait("mini", stepMacFirstTest, stepRunning, "")
	f.stop()
	must(t, os.Remove(filepath.Join(f.files, "jobs", "state.json")))
	f.start()
	if again := f.job(); again.job.ID == test.job.ID || again.spec.Test == nil {
		t.Fatalf("%+v", again.job)
	}
}

// The Mac goes away during a check job. The step shows it, and only this job
// starts again when the Mac is there.
func TestTheMacGoesAwayDuringACheckJob(t *testing.T) {
	f := newCheckFix(t)
	fail := make(chan error, 1)
	f.jobs.Exec = func(ctx context.Context, _ *TartManager, jr *jobRun, _ *os.File) (int, error) {
		f.exec.started <- jr
		select {
		case c := <-f.exec.release:
			return c, nil
		case err := <-fail:
			return -1, err
		case <-ctx.Done():
			return -1, errJobLeft
		}
	}
	cool := hostCoolDown
	hostCoolDown = 0
	t.Cleanup(func() { hostCoolDown = cool })
	f.add("mini")
	f.ready("mini")
	f.online("mini", true)
	f.job()
	f.exec.release <- 0
	test := f.job()
	f.online("mini", false)
	if s := f.wait("mini", stepMacFirstTest, stepRunning, "The Mac is not connected."); s.Say == "" {
		t.Fatalf("%+v", s)
	}
	f.wait("mini", stepMacOnline, stepRunning, "not connected")
	// The job service gives the job a second run, on this Mac only.
	fail <- fmt.Errorf("%w in 10m", errMacGone)
	waitUntil(t, "the job waits for its Mac", func() bool { j, _ := f.jobs.peek(test.job.ID); return j.State == JobQueued })
	f.online("mini", true)
	if again := f.job(); again.job.ID != test.job.ID {
		t.Fatalf("%+v", again.job)
	}
	// The Mac goes away one more time. The job failed, but not the step.
	f.online("mini", false)
	fail <- fmt.Errorf("%w in 10m", errMacGone)
	waitUntil(t, "the job ends", func() bool { j, _ := f.jobs.peek(test.job.ID); return j.done() })
	f.wait("mini", stepMacFirstTest, stepRunning, "The Mac is not connected.")
	f.online("mini", true)
	again := f.job()
	if again.job.ID == test.job.ID || again.spec.Test == nil {
		t.Fatalf("%+v", again.job)
	}
	f.endTest(again, true)
	f.wait("mini", stepMacFirstTest, stepDone, "passed")

	// A fault while the Mac is online is a failure of the step.
	if c, b := f.check("mini", "test"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	for range 2 {
		f.job()
		fail <- errJobLost
	}
	f.wait("mini", stepMacFirstTest, stepFailed, "the build VM stopped during the job")
}

// The check of a Mac goes only to this Mac, and it does not stop the other jobs.
func TestACheckJobGoesOnlyToItsMac(t *testing.T) {
	f := newCheckFix(t, MacSettings{Name: "studio", Jobs: 2})
	f.online("studio", true)
	f.add("mini")
	f.ready("mini")
	f.online("mini", true)
	if jr := f.job(); jr.job.Host != "mini" {
		t.Fatalf("on %s", jr.job.Host)
	}
	// Its Mac has a job now: a second check job waits, and the Mac that is free
	// does not get it.
	j, err := f.jobs.SubmitCheck(JobGrant{Key: key.MacCheck("mini"), Workdir: t.TempDir(), UID: os.Getuid(), GID: os.Getgid()}, specCmd("second"), nil, "mini")
	must(t, err)
	time.Sleep(50 * time.Millisecond)
	if now, ok := f.jobs.peek(j.ID); !ok || now.State != JobQueued || f.svc.Pool.busy("studio") {
		t.Fatalf("%+v", now)
	}
	// The Mac goes away. The check waits for it, and the jobs of the agents
	// continue, also those that go into a VM with a job. A check has no place in
	// the limit of the queue.
	f.jobs.MaxQueue = 1
	f.online("mini", false)
	f.exec.release <- 0
	waitUntil(t, "the Mac has no job", func() bool { return !f.svc.Pool.busy("mini") })
	for _, issue := range []string{"i1", "i2"} {
		tok := f.jobs.Grant(JobGrant{Key: issueKey(issue), Workdir: t.TempDir(), UID: os.Getuid(), GID: os.Getgid()})
		_, err = f.jobs.Submit(tok, specCmd("mine"), nil)
		must(t, err)
		if jr := f.job(); jr.job.Host != "studio" || jr.spec.Cmd != "mine" {
			t.Fatalf("%+v", jr.job)
		}
	}
	if now, _ := f.jobs.peek(j.ID); now.State != JobQueued {
		t.Fatalf("%+v", now)
	}
	// Also a new broker knows that the job is for this Mac only.
	f.restart()
	for range 2 {
		f.job()
		f.exec.release <- 0
	}
	waitUntil(t, "the other Mac is free", func() bool { return !f.svc.Pool.busy("studio") })
	time.Sleep(50 * time.Millisecond)
	if now, ok := f.jobs.peek(j.ID); !ok || now.State != JobQueued {
		t.Fatalf("%+v", now)
	}
}

// A check that waits for its Mac, which has a job, holds only this Mac.
func TestACheckThatWaitsHoldsNoOtherMac(t *testing.T) {
	f := newCheckFix(t, MacSettings{Name: "studio", Jobs: 2, Plans: 2})
	end := f.each()
	f.online("studio", true)
	f.add("mini")
	f.ready("mini")
	f.online("mini", true)
	if jr := f.job(); jr.job.Host != "mini" {
		t.Fatalf("%+v", jr.job)
	}
	for _, c := range []struct{ check, agent JobSpec }{{specCmd("second"), planSpec()}, {planSpec(), specCmd("mine")}} {
		j, err := f.jobs.SubmitCheck(JobGrant{Key: key.MacCheck("mini"), Workdir: t.TempDir(), UID: os.Getuid(), GID: os.Getgid()}, c.check, nil, "mini")
		must(t, err)
		// The second job of the agents goes into the VM of the first one.
		var runs []*jobRun
		for _, issue := range []string{"i1", "i2"} {
			f.submit(issue, c.agent)
			jr := f.job()
			if jr.job.Host != "studio" {
				t.Fatalf("%+v", jr.job)
			}
			runs = append(runs, jr)
		}
		if now, _ := f.jobs.peek(j.ID); now.State != JobQueued {
			t.Fatalf("%+v", now)
		}
		must(t, f.jobs.CancelAny(j.ID))
		for _, jr := range runs {
			end(jr, 0)
		}
		waitUntil(t, "the other Mac is free", func() bool { return !f.svc.Pool.busy("studio") })
	}
}

// Agents that keep the Mac in use do not keep the check out: no job joins the
// VM while the check waits, and issues that come later have a later turn.
func TestACheckThatWaitsGetsItsTurn(t *testing.T) {
	f := newCheckFix(t)
	end := f.each()
	f.add("mini")
	m, _ := f.svc.Store.get("mini")
	m.Jobs = 2
	must(t, f.svc.Put(m))
	f.ready("mini")
	f.online("mini", true)
	first := f.job()
	f.submit("i1", specCmd("mine"))
	agent := f.job() // with the check in the VM
	end(first, 0)
	f.wait("mini", stepMacFirstTest, stepRunning, "The job waits for a free place on the Mac.")
	f.submit("i2", specCmd("mine"))
	f.submit("i3", specCmd("mine"))
	end(agent, 0)
	if jr := f.job(); jr.spec.Test == nil || jr.grant.Key != key.MacCheck("mini") {
		t.Fatalf("%+v", jr.job)
	}
}

// An agent cannot choose the Mac of a job.
func TestAnAgentCannotChooseTheMac(t *testing.T) {
	var sp JobSpec
	must(t, json.Unmarshal([]byte(`{"repo":"own/rep","cmd":"true","host":"mini","only":"mini","only_host":"mini"}`), &sp))
	if want := (JobSpec{Repo: "own/rep", Cmd: "true"}); fmt.Sprintf("%+v", sp) != fmt.Sprintf("%+v", want) {
		t.Fatalf("%+v", sp)
	}
	k := key.MacCheck("mini")
	if k.Validate() == nil || k.ValidateStored() == nil {
		t.Fatal("a run can use the key of the check")
	}
}

// A new Mac gets no job of an agent before its image is there.
func TestAMacWithNoImageGetsNoJob(t *testing.T) {
	f := newCheckFix(t)
	f.add("mini")
	f.online("mini", true)
	f.wait("mini", stepMacImage, stepRunning, "Now:")
	tok := f.jobs.Grant(JobGrant{Key: issueKey("i1"), Workdir: t.TempDir(), UID: os.Getuid(), GID: os.Getgid()})
	_, err := f.jobs.Submit(tok, specCmd("mine"), nil)
	must(t, err)
	f.restart()
	time.Sleep(50 * time.Millisecond)
	if len(f.exec.started) != 0 {
		t.Fatal("a job started on a Mac with no VM image")
	}
	f.ready("mini")
	if jr := f.job(); jr.job.Host != "mini" {
		t.Fatalf("%+v", jr.job)
	}
}

// A Mac that worked before has its build VM, and needs no image for a job. The
// check, or a build that fails, does not take it away from the agents.
func TestACheckDoesNotBlockAMacThatWorks(t *testing.T) {
	f := newCheckFix(t, MacSettings{Name: "studio"})
	f.online("studio", true)
	use := func(mac string) {
		t.Helper()
		f.submit("i1", specCmd("mine"))
		if jr := f.job(); jr.job.Host != mac {
			t.Fatalf("%+v", jr.job)
		}
		f.exec.release <- 1 // no proof
		waitUntil(t, "the Mac has no job", func() bool { return !f.svc.Pool.busy(mac) })
	}
	fail := func(mac string) {
		t.Helper()
		if c, b := f.check(mac, "image"); c != 202 {
			t.Fatalf("%d %s", c, b)
		}
		f.wait(mac, stepMacImage, stepRunning, "Now:")
		use(mac)
		f.macs.set(func() {
			st := f.macs.image[mac]
			st.State, st.Error = hostlink.ImageFailed, "19 GB of free disk space"
			f.macs.image[mac] = st
		})
		f.wait(mac, stepMacImage, stepFailed, "19 GB")
		use(mac)
		f.restart()
		use(mac)
	}
	fail("studio")

	// The same for a Mac of the page on which a job passed.
	f.online("studio", false)
	f.add("mini")
	f.ready("mini")
	f.online("mini", true)
	f.job()
	f.exec.release <- 0
	f.endTest(f.job(), true)
	f.wait("mini", stepMacFirstTest, stepDone, "")
	f.setImage("mini", hostlink.ImageStatus{})
	fail("mini")
}

func TestTheImageBuildOfACheck(t *testing.T) {
	f := newCheckFix(t)
	f.add("mini")
	// The first request finds the end of a build of an earlier time.
	f.setImage("mini", hostlink.ImageStatus{State: hostlink.ImageFailed, Error: "old cause", Started: time.Now().Add(-9 * time.Hour), Ended: time.Now().Add(-8 * time.Hour)})
	f.online("mini", true)
	f.wait("mini", stepMacImage, stepRunning, "Now:")
	if f.macs.built() != 1 {
		t.Fatalf("%d builds", f.macs.built())
	}
	started := time.Now().Add(-100 * time.Minute)
	for _, c := range []struct {
		st     hostlink.ImageStatus
		detail string
	}{
		// An output of an earlier build is not the output of this one.
		{hostlink.ImageStatus{Started: started, Phase: "== clone registry.example/xcode:1 -> gc-base-build", LastOutput: started.Add(-time.Hour)},
			"1 h 40 min. Now: the base image is downloaded and copied."},
		{hostlink.ImageStatus{Started: started, Phase: "== Maestro 2.1", LastOutput: started.Add(80 * time.Minute)},
			"1 h 40 min. Now: Maestro is installed in the image. The build gave no output for 20 min."},
		{hostlink.ImageStatus{Started: started, Phase: "== a new phase at 192.0.2.7"}, "1 h 40 min. Now: a new phase at [address]."},
		{hostlink.ImageStatus{Started: started}, "1 h 40 min."},
	} {
		c.st.State = hostlink.ImageBuilding
		f.setImage("mini", c.st)
		waitUntil(t, c.detail, func() bool { return f.step("mini", stepMacImage).Detail == c.detail })
	}
	f.setImage("mini", hostlink.ImageStatus{State: hostlink.ImageFailed, Started: started, Error: "curl: (22) error 404 at https://registry.example/x, token=abcdefgh1234"})
	s := f.wait("mini", stepMacImage, stepFailed, "The build of the VM image failed: curl: (22) error 404 at [address], token=[REDACTED]")
	if !strings.Contains(s.Say, "Try again") {
		t.Fatalf("%+v", s)
	}
	f.restart()
	time.Sleep(30 * time.Millisecond)
	if s := f.step("mini", stepMacImage); s.State != stepFailed || f.macs.built() != 1 {
		t.Fatalf("%+v, %d builds", s, f.macs.built())
	}
	// Only the person starts it again.
	if code, b := f.check("mini", "image"); code != 202 {
		t.Fatalf("%d %s", code, b)
	}
	f.wait("mini", stepMacImage, stepRunning, "Now:")
	if code, b := f.check("mini", "image"); code != 409 || f.macs.built() != 2 {
		t.Fatalf("%d %s, %d builds", code, b, f.macs.built())
	}
}

// The Mac refuses the start of a build: the step tells it, and it continues
// when the Mac can do it.
// faults makes each request of one kind fail. The function gives the state of the
// step of the image at each request, so before its answer. at runs in request n.
func (f *checkFix) faults(kind, cause string, at func(n int)) func() []string {
	var mu sync.Mutex
	var seen []string
	f.macs.set(func() {
		f.macs.verb = func(verb string) error {
			if verb != kind {
				return nil
			}
			mu.Lock()
			seen = append(seen, f.step("mini", stepMacImage).State)
			n := len(seen)
			mu.Unlock()
			if at != nil {
				at(n)
			}
			return errors.New(cause)
		}
	})
	return func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(seen) }
}

// A build that cannot start fails after some tries. One fault does not do this.
func TestTheMacCannotStartTheBuild(t *testing.T) {
	const cause = "Mac mini: image-build: start the build of the VM image: fork/exec /usr/bin/caffeinate: no such file or directory"
	f := newCheckFix(t)
	f.add("mini")
	f.coreDone()
	seen := f.faults("build", cause, nil)
	f.online("mini", true)
	s := f.wait("mini", stepMacImage, stepFailed, "fork/exec /usr/bin/caffeinate: no such file or directory")
	if !strings.Contains(s.Say, "Try again") || s.Do != "" || s.Where != "" {
		t.Fatalf("%+v", s)
	}
	wantNext(t, f.view(), stepMacImage)
	if got := seen(); len(got) < macFaultLimit || slices.Contains(got[:macFaultLimit], stepFailed) {
		t.Fatalf("%q", got)
	}
	// No job of an agent goes to the Mac: it has no image.
	if !f.svc.Pool.Note(f.svc.Pool.byName("mini").M).NoImage {
		t.Fatal("the Mac gets jobs")
	}
	// "Try again" gives it the same number of tries.
	n := len(seen())
	if c, b := f.check("mini", "image"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	waitUntil(t, "a new try", func() bool { return slices.Contains(seen()[n:], stepRunning) })
	f.wait("mini", stepMacImage, stepFailed, "caffeinate")
	// The fault goes away: the check continues with no click.
	f.macs.set(func() { f.macs.verb = nil })
	f.wait("mini", stepMacImage, stepRunning, "Now:")
}

// The tries before the Mac went away do not count.
func TestTheFaultsOfAMacThatGoesAway(t *testing.T) {
	f := newCheckFix(t)
	f.add("mini")
	seen := f.faults("build", "a fault", func(n int) {
		if n == macFaultLimit-1 {
			f.online("mini", false)
		}
	})
	f.online("mini", true)
	waitUntil(t, "the Mac goes away", func() bool { return len(seen()) == macFaultLimit-1 && !f.macs.isOnline("mini") })
	waitUntil(t, "the broker sees it", func() bool { _, l := f.c.liveOf("mini"); return l.faults == 0 && l.fault == "" })
	f.online("mini", true)
	f.wait("mini", stepMacImage, stepFailed, "a fault")
	if got := seen(); slices.Index(got, stepFailed) >= 0 && slices.Index(got, stepFailed) < 2*macFaultLimit-1 {
		t.Fatalf("%q", got)
	}
}

// The state of a build that runs cannot be read for a time. The build is not lost.
func TestTheMacCannotTellTheStateOfTheImage(t *testing.T) {
	f := newCheckFix(t)
	f.add("mini")
	f.online("mini", true)
	f.wait("mini", stepMacImage, stepRunning, "Now:")
	f.faults("status", "Mac mini: image-status: tart list: exit status 1", nil)
	f.wait("mini", stepMacImage, stepFailed, "tart list: exit status 1")
	f.macs.set(func() { f.macs.verb = nil })
	f.wait("mini", stepMacImage, stepRunning, "Now:")
	if n := f.macs.built(); n != 1 {
		t.Fatalf("%d builds", n)
	}
}

// The Mac is online, but its jobs lose their connection each time: the step fails.
// A job that is lost because the Mac went away does not count.
func TestACheckJobIsLostAgainAndAgain(t *testing.T) {
	cool := hostCoolDown
	hostCoolDown = 0
	t.Cleanup(func() { hostCoolDown = cool })
	f := newCheckFix(t)
	away := true
	f.jobs.Exec = func(_ context.Context, _ *TartManager, jr *jobRun, _ *os.File) (int, error) {
		f.exec.started <- jr
		if <-f.exec.release; away {
			f.online("mini", false)
		}
		return -1, fmt.Errorf("%w in 10m", errMacGone)
	}
	f.add("mini")
	f.ready("mini")
	f.online("mini", true)
	for range macLostLimit + 1 {
		var id string
		for range 2 { // the job service runs it two times
			id = f.job().job.ID
			f.exec.release <- 0
			waitUntil(t, "the Mac goes away", func() bool { return !f.macs.isOnline("mini") })
			waitUntil(t, "the run ends", func() bool { j, _ := f.jobs.peek(id); return j.State != JobRunning })
			if j, _ := f.jobs.peek(id); j.done() {
				waitUntil(t, "the broker sees it", func() bool { return f.c.kept("mini").Job.Job != id })
			}
			f.online("mini", true)
		}
	}
	ids := map[string]bool{}
	for i := range 2 * macLostLimit {
		jr := f.job()
		if i == 0 {
			away = false
		}
		ids[jr.job.ID] = true
		f.exec.release <- 0
	}
	f.wait("mini", stepMacFirstJob, stepFailed, "the connection to the Mac broke")
	if len(ids) != macLostLimit {
		t.Fatalf("%d jobs", len(ids))
	}
}

// A job that the broker cannot send fails at once.
func TestACheckJobCannotStart(t *testing.T) {
	f := newCheckFix(t)
	f.jobs.Runner = nil
	f.add("mini")
	f.ready("mini")
	f.online("mini", true)
	f.job()
	f.exec.release <- 0
	f.wait("mini", stepMacFirstTest, stepFailed, "no test runner")
}

// A person builds the image by hand.
func TestABuildByHand(t *testing.T) {
	f := newCheckFix(t)
	hand := hostlink.ImageStatus{State: hostlink.ImageBuilding, Phase: "== a build by hand runs on this Mac (process 77)", Started: time.Now().Add(-5 * time.Minute)}
	f.setImage("mini", hand)
	f.add("mini")
	f.online("mini", true)
	f.wait("mini", stepMacImage, stepRunning, "5 min. Now: a person builds the image on the Mac.")
	// It fails, and the host agent tells the end of its own older build. That
	// is not the result of this build: the broker starts one.
	f.setImage("mini", hostlink.ImageStatus{State: hostlink.ImageFailed, Error: "old cause", Started: time.Now().Add(-9 * time.Hour)})
	f.wait("mini", stepMacImage, stepRunning, "38 min.")
	if f.macs.built() != 1 {
		t.Fatalf("%d builds", f.macs.built())
	}
	f.ready("mini")
	f.job()
	f.exec.release <- 0
	f.endTest(f.job(), true)
	f.wait("mini", stepMacFirstTest, stepDone, "")
	// A later build does not take back a step that is done.
	f.setImage("mini", hand)
	f.restart()
	time.Sleep(50 * time.Millisecond)
	if got := f.states("mini"); got != "done done done done done done" {
		t.Fatal(got)
	}
}

func TestACheckJobFails(t *testing.T) {
	f := newCheckFix(t)
	const secret = "github_pat_0123456789abcdefghijkl"
	var mu sync.Mutex
	code, log := 0, ""
	f.jobs.Exec = func(_ context.Context, _ *TartManager, _ *jobRun, logw *os.File) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = logw.WriteString(log)
		return code, nil
	}
	set := func(c int, l string) { mu.Lock(); code, log = c, l; mu.Unlock() }
	set(5, strings.Repeat("an old line\n", 200)+"== macos job 0123456789abcdef: run in /x\nToken: ghp_abcdefghijklmnopqrstuvwxyz0123\nthe value "+secret+" of the broker\n"+
		"connect to 192.0.2.7 failed\nCheckUITests.swift:12: error: no\n== macos job 0123456789abcdef: exit 5\n")
	f.ready("mini")
	f.add("mini")
	f.online("mini", true)
	s := f.wait("mini", stepMacFirstJob, stepFailed, "The job xcodebuild -version failed (exit code 5).")
	for _, bad := range []string{"ghp_", secret, "192.0.2.7", "== macos job", "0123456789abcdef"} {
		if strings.Contains(s.Output, bad) {
			t.Errorf("%q in %q", bad, s.Output)
		}
	}
	if !strings.HasSuffix(s.Output, "\nToken: [REDACTED]\nthe value [REDACTED] of the broker\nconnect to [address] failed\nCheckUITests.swift:12: error: no") {
		t.Errorf("%q", s.Output)
	}
	if n := len(strings.Split(s.Output, "\n")); n != macOutputLines || !strings.Contains(s.Say, "Try again") {
		t.Errorf("%d lines, %q", n, s.Say)
	}
	if got := f.states("mini"); got != "done done done done failed todo" {
		t.Error(got)
	}
	b, err := os.ReadFile(f.s.File)
	must(t, err)
	if strings.Contains(string(b), secret) || strings.Contains(string(b), "ghp_") {
		t.Error("a token is in the state file")
	}

	// A token at the cut of a long line does not lose its start.
	set(5, strings.Repeat("x", 3*wakeLogReadMax/2)+" ghp_abcdefghijklmnopqrstuvwxyz0123\n")
	if c, b := f.check("mini", "job"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	waitUntil(t, "the second end", func() bool { s = f.step("mini", stepMacFirstJob); return s.State == stepFailed })
	if strings.Contains(s.Output, "abcdefghij") || len(s.Output) > macOutputMax+10 {
		t.Errorf("%d bytes: %q", len(s.Output), s.Output)
	}

	// A test that fails, then a test with no film.
	set(0, "ok\n")
	if c, b := f.check("mini", "job"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	f.wait("mini", stepMacFirstTest, stepFailed, "The sample test plan passed, but it gave no results.")
	f.wait("mini", stepMacFirstJob, stepDone, "")
	set(1, "1 passed, 1 failed\n")
	if c, b := f.check("mini", "test"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	if s := f.wait("mini", stepMacFirstTest, stepFailed, "The sample test plan failed (exit code 1)."); s.Output != "1 passed, 1 failed" {
		t.Fatalf("%+v", s)
	}
}

// The second run after a fault of the Mac has its own cause.
func TestTheCauseAfterAFaultOfTheMac(t *testing.T) {
	f := newCheckFix(t)
	var mu sync.Mutex
	var codes []int // of the next runs
	set := func(c ...int) { mu.Lock(); codes = c; mu.Unlock() }
	f.jobs.Exec = func(_ context.Context, _ *TartManager, _ *jobRun, logw *os.File) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		c := codes[0]
		codes = codes[1:]
		if c == 1 {
			_, _ = logw.WriteString("No space left on device\n")
		}
		return c, nil
	}
	set(1, 5)
	f.ready("mini")
	f.add("mini")
	f.online("mini", true)
	f.wait("mini", stepMacFirstJob, stepFailed, "The job xcodebuild -version failed (exit code 5).")
	// Two faults of the Mac.
	set(1, 1)
	if c, b := f.check("mini", "job"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	f.wait("mini", stepMacFirstJob, stepFailed, "the disk of the build VM was full")
	// The sample does not apply.
	set(0, testplan.ExitNoSimulator, 91)
	if c, b := f.check("mini", "job"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	f.wait("mini", stepMacFirstTest, stepFailed, "The sample test plan failed (exit code 91).")
}

func TestATestWithNoFilm(t *testing.T) {
	f := newCheckFix(t)
	f.ready("mini")
	f.add("mini")
	f.online("mini", true)
	f.job()
	f.exec.release <- 0
	f.endTest(f.job(), false)
	f.wait("mini", stepMacFirstTest, stepFailed, "The sample test plan passed, but the report has no film.")

	// The VM gives the name of the film: it cannot write lines into the log.
	var out strings.Builder
	log.SetOutput(&out)
	f.c.testPassed("mini", badFilm(t), Job{}, &macCheckState{})
	log.SetOutput(os.Stderr)
	if s := out.String(); !strings.Contains(s, "copy the film") || strings.Contains(s, "\n2026/12/23 a false line") || strings.Contains(s, "\x1b") {
		t.Fatalf("%q", s)
	}
	// A person cancels the next one on the page.
	if c, b := f.check("mini", "test"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	jr := f.job()
	must(t, f.jobs.CancelAny(jr.job.ID))
	f.wait("mini", stepMacFirstTest, stepFailed, "The job was cancelled.")
}

// badFilm gives the folder of a job whose film has a bad name and is not there.
func badFilm(t *testing.T) string {
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "artifacts", "test"), 0o755))
	b, _ := json.Marshal(testplan.Results{Items: []testplan.ItemResult{{Kind: "maestro", State: testplan.Passed, Video: "videos/a\n2026/12/23 a false line \x1b[31m.mp4"}}})
	must(t, os.WriteFile(filepath.Join(dir, "artifacts", "test", "results.json"), b, 0o644))
	return dir
}

// An old installation can have a Mac in .env and no agents: no step opens.
func TestAMacOfTheEnvironmentWithNoAgents(t *testing.T) {
	f := newCheckFix(t, MacSettings{Name: "studio"})
	f.svc.EnvAgents = []string{""}
	if s := f.step("studio", stepMacAdded); s.State != stepDone || !strings.Contains(s.Detail, "No agent can send macOS jobs") {
		t.Fatalf("%+v", s)
	}
}

// The image of the broker has no sample app.
func TestThereIsNoSample(t *testing.T) {
	f := newCheckFix(t)
	f.stop()
	f.sample = ""
	f.start()
	f.ready("mini")
	f.add("mini")
	f.online("mini", true)
	jr := f.job()
	if jr.spec.Repo != "" || jr.spec.Base != "" || jr.spec.Cmd != "xcodebuild -version" {
		t.Fatalf("%+v", jr.spec)
	}
	f.exec.release <- 0
	f.wait("mini", stepMacFirstTest, stepFailed, "This Groundcrew does not have the files of the sample test.")
	f.wait("mini", stepMacFirstJob, stepDone, "")
	// An update continues the check.
	f.stop()
	f.sample = checkSample
	f.start()
	f.endTest(f.job(), true)
	f.wait("mini", stepMacFirstTest, stepDone, "")
}

// A host agent from before the image verbs.
func TestTheCheckWithAnOldHostAgent(t *testing.T) {
	f := newCheckFix(t)
	f.macs.old["mini"] = true
	f.add("mini")
	f.online("mini", true)
	s := f.wait("mini", stepMacImage, stepFailed, "The host agent on this Mac is too old")
	if s.Do != "sh scripts/onboard.sh mac-join mini" || s.Where != "mac:mini" {
		t.Fatalf("%+v", s)
	}
	// Jobs work as before, and a job that passed proves the image.
	tok := f.jobs.Grant(JobGrant{Key: issueKey("i1"), Workdir: t.TempDir(), UID: os.Getuid(), GID: os.Getgid()})
	_, err := f.jobs.Submit(tok, specCmd("mine"), nil)
	must(t, err)
	f.job()
	f.exec.release <- 0
	f.wait("mini", stepMacImage, stepDone, "")
	f.job() // the check continues
	f.online("mini", false)
	f.exec.release <- 0

	// A person can also start the first job.
	f.macs.set(func() { f.macs.old["air"] = true })
	f.add("air")
	f.online("air", true)
	f.wait("air", stepMacImage, stepFailed, "too old")
	if c, b := f.check("air", "job"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	if jr := f.job(); jr.job.Host != "air" {
		t.Fatalf("%+v", jr.job)
	}
	f.wait("air", stepMacImage, stepRunning, "The first job shows it.")
	f.exec.release <- 0
	f.wait("air", stepMacImage, stepDone, "")
	f.job() // the sample test
	f.online("air", false)
	f.exec.release <- 1

	// The update of the host agent continues the check with no click.
	f.macs.set(func() { f.macs.old["new"] = true })
	f.add("new")
	f.online("new", true)
	f.wait("new", stepMacImage, stepFailed, "too old")
	f.macs.set(func() { f.macs.old["new"] = false })
	f.wait("new", stepMacImage, stepRunning, "Now:")

	// The first job fails with the old host agent. After the update the image is a
	// step of its own, and the job fails still until a person starts it again.
	f.macs.set(func() { f.macs.old["pro"] = true })
	f.add("pro")
	f.online("pro", true)
	f.wait("pro", stepMacImage, stepFailed, "too old")
	if c, b := f.check("pro", "job"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	f.job()
	f.exec.release <- 1
	f.wait("pro", stepMacFirstJob, stepFailed, "exit code 1")
	f.wait("pro", stepMacImage, stepFailed, "too old")
	f.ready("pro")
	f.macs.set(func() { f.macs.old["pro"] = false })
	f.wait("pro", stepMacImage, stepDone, "")
	f.wait("pro", stepMacFirstJob, stepFailed, "exit code 1")
	if c, b := f.check("pro", "job"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	f.job()
	f.exec.release <- 0
	f.wait("pro", stepMacFirstJob, stepDone, "")
}

// A Mac of .env has no join command.
func TestAnOldHostAgentOnAMacOfTheEnvironment(t *testing.T) {
	f := newCheckFix(t, MacSettings{Name: "studio"})
	f.macs.old["studio"] = true
	f.online("studio", true)
	if c, b := f.check("studio", "image"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	if s := f.wait("studio", stepMacImage, stepFailed, "Install the host agent again on this Mac"); s.Do != "" || s.Where != "" {
		t.Fatalf("%+v", s)
	}
}

// The Macs of .env of an old installation: no check starts by itself.
func TestTheMacsOfTheEnvironmentHaveNoCheck(t *testing.T) {
	f := newCheckFix(t, MacSettings{Name: "studio"})
	f.coreDone()
	f.online("studio", true)
	time.Sleep(30 * time.Millisecond)
	if f.macs.built() != 0 || len(f.exec.started) != 0 {
		t.Fatal("a check started")
	}
	v := f.view()
	if s := stepOf(t, v, partMacos); s.State != stepDone || s.Source != "file" {
		t.Fatalf("%+v", s)
	}
	for _, id := range []string{stepMacImage, stepMacFirstJob, stepMacFirstTest} {
		if s := stepOf(t, v, id); s.State != stepDone || !strings.Contains(s.Detail, "did not check this Mac") {
			t.Fatalf("%+v", s)
		}
	}
	wantNext(t, v, "")
	// A job of an agent is the proof, also after a new start.
	tok := f.jobs.Grant(JobGrant{Key: issueKey("i1"), Workdir: t.TempDir(), UID: os.Getuid(), GID: os.Getgid()})
	_, err := f.jobs.Submit(tok, specCmd("mine"), nil)
	must(t, err)
	f.job()
	f.exec.release <- 0
	f.wait("studio", stepMacFirstJob, stepDone, "A job passed on this Mac.")
	f.restart()
	f.wait("studio", stepMacImage, stepDone, "A job passed on this Mac.")
	f.wait("studio", stepMacFirstTest, stepDone, "did not check this Mac")

	if s := f.step("studio", stepMacFirstTest); !strings.Contains(s.Detail, `select "Start the check" on the page Machines`) {
		t.Fatalf("%+v", s)
	}

	// The person starts the check. It continues after a new start.
	f.ready("studio")
	if c, b := f.check("studio", "test"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	first := f.job()
	f.wait("studio", stepMacFirstJob, stepRunning, "")
	f.restart()
	if jr := f.job(); jr.job.ID != first.job.ID {
		t.Fatalf("%+v", jr.job)
	}
	f.exec.release <- 0
	f.endTest(f.job(), true)
	f.wait("studio", stepMacFirstTest, stepDone, "The sample test plan passed")
}

// One Mac at a time is in the procedure, and each Mac has its own check.
func TestTheChecksOfTwoMacs(t *testing.T) {
	f := newCheckFix(t)
	f.add("mini")
	f.add("studio")
	if p := f.c.Part(); p.Name != "mini" {
		t.Fatalf("%+v", p)
	}
	f.ready("mini")
	f.online("studio", true)
	f.wait("studio", stepMacImage, stepRunning, "Now:")
	f.online("mini", true)
	f.job()
	f.exec.release <- 0
	f.endTest(f.job(), true)
	waitUntil(t, "the second Mac is in the procedure", func() bool { return f.c.Part().Name == "studio" })
	f.ready("studio")
	f.job()
	f.exec.release <- 0
	f.endTest(f.job(), true)
	waitUntil(t, "both are complete", func() bool { return allClosed(f.c.stepsOf("studio")) && allClosed(f.c.Steps()) })
	// A Mac that sleeps does not open a complete setup again.
	f.online("mini", false)
	s := f.step("mini", stepMacOnline)
	if s.State != stepDone || !strings.Contains(s.Detail, "not connected now") {
		t.Fatalf("%+v", s)
	}
}

func TestARemovedMacHasNoResults(t *testing.T) {
	f := newCheckFix(t)
	f.ready("mini")
	f.add("mini")
	f.online("mini", true)
	f.job()
	f.exec.release <- 0
	f.endTest(f.job(), true)
	f.wait("mini", stepMacFirstTest, stepDone, "")
	film := filepath.Join(f.c.Dir, "mini", "film.mp4")
	if _, err := os.Stat(film); err != nil {
		t.Fatal(err)
	}
	must(t, f.svc.Remove("mini"))
	if _, err := os.Stat(filepath.Dir(film)); !os.IsNotExist(err) {
		t.Fatalf("the film stays: %v", err)
	}
	if b, _ := os.ReadFile(f.s.File); strings.Contains(string(b), "mini") {
		t.Fatalf("the results stay: %s", b)
	}
	if resp, _ := f.do("GET", "/api/macs/mini/film", pageKey, "", false); resp.StatusCode != 404 {
		t.Fatal(resp.StatusCode)
	}
	// A different Mac with this name gets its own check.
	f.add("mini")
	f.job()
	// The Mac goes away and the owner removes it while its job waits.
	f.online("mini", false)
	f.exec.release <- 0
	f.wait("mini", stepMacFirstJob, stepDone, "")
	j, err := f.jobs.SubmitCheck(JobGrant{Key: key.MacCheck("mini"), Workdir: t.TempDir(), UID: os.Getuid(), GID: os.Getgid()}, specCmd("wait"), nil, "mini")
	must(t, err)
	waitUntil(t, "the job has no place", func() bool { return !f.svc.Pool.busy("mini") })
	must(t, f.svc.Remove("mini"))
	if now, _ := f.jobs.peek(j.ID); now.State != JobCancelled {
		t.Fatalf("%+v", now)
	}
	// The end of a job of an agent that ran on it is no proof for the next one.
	f.c.JobPassed("mini")
	if st := f.c.kept("mini"); st.Passed {
		t.Fatalf("%+v", st)
	}
}

func TestTheFilmRoute(t *testing.T) {
	f := newCheckFix(t)
	f.ready("mini")
	f.add("mini")
	f.add("air")
	f.online("mini", true)
	f.job()
	f.exec.release <- 0
	f.endTest(f.job(), true)
	f.wait("mini", stepMacFirstTest, stepDone, "")
	must(t, os.WriteFile(filepath.Join(f.c.Dir, "film.mp4"), []byte("not a film of a Mac"), 0o600))
	must(t, os.WriteFile(filepath.Join(f.c.Dir, "mini", "other.txt"), []byte("other"), 0o600))

	resp, b := f.do("GET", "/api/macs/mini/film", pageKey, "", false)
	if resp.StatusCode != 200 || b != filmText || resp.Header.Get("Content-Type") != "video/mp4" || resp.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("%d %q %v", resp.StatusCode, b, resp.Header)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "; media-src 'self';") || !strings.HasPrefix(csp, "default-src 'none';") || strings.Count(csp, "'self'") != 5 { // scripts, styles, films, fonts and requests
		t.Fatal(csp)
	}
	rq, _ := http.NewRequest("GET", f.url+"/api/macs/mini/film", nil)
	rq.Header.Set("Authorization", "Bearer "+pageKey)
	rq.Header.Set("Range", "bytes=2-4")
	part, err := http.DefaultClient.Do(rq)
	must(t, err)
	defer part.Body.Close()
	var got bytes.Buffer
	_, _ = got.ReadFrom(part.Body)
	if part.StatusCode != 206 || got.String() != "234" || part.Header.Get("Content-Range") != fmt.Sprintf("bytes 2-4/%d", len(filmText)) {
		t.Fatalf("%d %q", part.StatusCode, got.String())
	}
	if resp, _ := f.do("GET", "/api/macs/mini/film", "", "", false); resp.StatusCode != 401 {
		t.Fatalf("with no session: %d", resp.StatusCode)
	}
	for _, path := range []string{"/api/macs/air/film", "/api/macs/nobody/film", "/api/macs/%2e%2e/film", "/api/macs/../film", "/api/macs/%2e/film", "/api/macs/..%2fmini/film",
		"/api/macs/mini%2f..%2fmini/film", "/api/macs/mini/film/other.txt", "/api/macs/mini/other.txt", "/api/macs/mini/film%2f..%2fother.txt"} {
		resp, b := f.do("GET", path, pageKey, "", false)
		if resp.StatusCode != 404 || strings.Contains(b, "film of a Mac") {
			t.Errorf("%s: %d %q", path, resp.StatusCode, b)
		}
	}
	// The files are only for the broker.
	for _, p := range []string{f.c.Dir, filepath.Join(f.c.Dir, "mini"), filepath.Join(f.c.Dir, "mini", "film.mp4")} {
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v %v", p, fi.Mode(), err)
		}
	}
}

func TestTheCheckRoute(t *testing.T) {
	f := newCheckFix(t)
	f.ready("mini")
	f.add("mini")
	for _, c := range []struct {
		mac, body, key string
		page           bool
		status         int
	}{
		{"mini", `{"step":"image"}`, "", true, 401},
		{"mini", `{"step":"image"}`, pageKey, false, 403},
		{"mini", `{"step":"agent"}`, pageKey, true, 400},
		{"mini", `no JSON`, pageKey, true, 400},
		{"nobody", `{"step":"image"}`, pageKey, true, 404},
		{"%2e%2e", `{"step":"image"}`, pageKey, true, 404},
		{"mini", `{"step":"image"}`, pageKey, true, 409}, // the check waits for the Mac
	} {
		if resp, b := f.do("POST", "/api/macs/"+c.mac+"/check", c.key, c.body, c.page); resp.StatusCode != c.status {
			t.Errorf("%+v: %d %s", c, resp.StatusCode, b)
		}
	}
	f.online("mini", true)
	f.job()
	f.exec.release <- 0
	f.endTest(f.job(), true)
	f.wait("mini", stepMacFirstTest, stepDone, "")
	// A new check replaces the film. The old one stays until then.
	if c, b := f.check("mini", "test"); c != 202 {
		t.Fatalf("%d %s", c, b)
	}
	jr := f.job()
	if jr.spec.Test == nil || f.states("mini") != "done done done done done running" {
		t.Fatalf("%+v %s", jr.spec, f.states("mini"))
	}
	if resp, _ := f.do("GET", "/api/macs/mini/film", pageKey, "", false); resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	f.endTest(jr, true)
	f.wait("mini", stepMacFirstTest, stepDone, "")
}

// After Stop, nothing writes a file.
func TestTheCheckStopsWithTheBroker(t *testing.T) {
	f := newCheckFix(t)
	f.add("mini")
	f.online("mini", true)
	f.wait("mini", stepMacImage, stepRunning, "Now:")
	f.stop()
	before, err := os.ReadFile(f.s.File)
	must(t, err)
	f.ready("mini")
	f.c.Sync()
	time.Sleep(30 * time.Millisecond)
	if after, _ := os.ReadFile(f.s.File); !bytes.Equal(before, after) {
		t.Fatalf("%s\n%s", before, after)
	}
}

// The agents of the Macs of the list are in the list of the skill macos-run, and
// a change of the Macs tells it.
func TestTheAgentsOfTheMacsAreLive(t *testing.T) {
	f := newMacFix(t, nil, filepath.Join(t.TempDir(), "macs.json"))
	changed := 0
	f.s.Changed = func() { changed++ }
	skills := &SkillService{JobAgents: f.s.JobAgents, CanSendJobs: f.s.CanSendJobs, Macs: f.s.Capacity}
	agents := func() []string {
		v := skills.view()
		return v[slices.IndexFunc(v, func(s SkillView) bool { return s.Name == "macos-run" })].Agents
	}
	if got := agents(); len(got) != 0 {
		t.Fatalf("%v with no Mac", got)
	}
	must(t, f.s.Add(MacSettings{Name: "mini", Agents: []string{"Leo", "env agent"}}))
	if got := agents(); len(got) != 0 || changed != 1 {
		t.Fatalf("%v, %d changes before the Mac joined", got, changed)
	}
	_, err := f.s.Join("mini")
	must(t, err)
	if got := agents(); !slices.Equal(got, []string{"Env Agent", "Leo"}) || changed != 2 {
		t.Fatalf("%v, %d changes", got, changed)
	}
	must(t, f.s.Put(MacSettings{Name: "mini", Agents: []string{"Mia"}}))
	if got := agents(); !slices.Equal(got, []string{"Env Agent", "Mia"}) || changed != 3 {
		t.Fatalf("%v, %d changes", got, changed)
	}
	must(t, f.s.Remove("mini"))
	if got := agents(); len(got) != 0 || changed != 4 {
		t.Fatalf("%v, %d changes", got, changed)
	}
}

// The full way with the parts of the product: the host agent builds the image
// with its scripts, and the two jobs get the code from a git remote. Only tart
// is a stand-in: its VM is a folder on this computer.
func TestTheCheckOfAMacWithItsHostAgent(t *testing.T) {
	remote, step := jobRemoteBase, jobReattachStep
	jobRemoteBase, jobReattachStep = "file:///no-github/", 50*time.Millisecond
	t.Cleanup(func() { jobRemoteBase, jobReattachStep = remote, step })
	sample, err := LoadMacSample("../../../macos/sample")
	must(t, err)

	f := newMacFix(t, nil, filepath.Join(t.TempDir(), "macs.json"))
	must(t, f.s.Put(MacSettings{Name: "mini", Agents: []string{"Leo"}, TokenSHA256: hashOf("page")}))
	mac, _ := filepath.Abs("../hostlink/testdata/mac")
	t.Setenv("PATH", mac+":"+os.Getenv("PATH"))
	stop, d := startHostAgent(t, f.s.Link, f.ts, "mini", "page")
	home := filepath.Join(d, "home")
	t.Setenv("HOME", home)
	write := func(path, text string, mode os.FileMode) {
		t.Helper()
		must(t, os.MkdirAll(filepath.Dir(path), 0o755))
		must(t, os.WriteFile(path, []byte(text), mode))
	}
	must(t, os.Remove(filepath.Join(d, "vms", "gc-base")))
	write(filepath.Join(d, "vms", "source"), "stopped\n", 0o644)
	write(filepath.Join(home, ".config", "gc-host", "vm-image.env"), "SOURCE_IMAGE=source\nBREW_FORMULAE='git gh openjdk@17'\n", 0o644)
	write(filepath.Join(d, "guest"), "echo \"== Homebrew formulae: $2\"\nwhile [ ! -e \"$FAKE_TART_DIR/go-on\" ]; do sleep 0.05; done\n", 0o644)
	// The programs of the VM. A login shell reads .bash_profile.
	write(filepath.Join(home, ".bash_profile"), "export PATH=\"$HOME/bin:$PATH\"\n", 0o644)
	write(filepath.Join(home, "bin", "xcodebuild"), "#!/bin/bash\n[ ! -e macos ] || exit 7\necho 'Xcode 26.2'\n", 0o755)
	runner := `#!/bin/bash
grep -q "^app: com.example.groundcrewcheck" macos/sample/plan.yml && [ ! -e old-file ] || exit 2
touch old-file
while [ $# -gt 0 ]; do case "$1" in --out) O="$2";; esac; shift; done
mkdir -p "$O/videos"; echo "a film" > "$O/videos/check.mp4"
echo '{"items":[{"kind":"xctest","state":"passed"},{"kind":"maestro","state":"passed","video":"videos/check.mp4"}]}' > "$O/results.json"
`
	of := newOnboardingFix(t, checkGood)
	jobs := &JobService{Pool: f.s.Pool, Tick: 5 * time.Millisecond, StateDir: t.TempDir(), Runner: NewTestRunner([]byte(runner))}
	dir := t.TempDir()
	c := &MacCheck{O: of.s, Macs: f.s, Link: f.s.Link, Jobs: jobs, Sample: sample, Dir: dir, Look: 20 * time.Millisecond}
	jobs.Passed = c.JobPassed
	ctx, cancel := context.WithCancel(context.Background())
	jobs.Restore(ctx)
	c.Start(ctx)
	done := make(chan struct{})
	go func() { jobs.Run(ctx); close(done) }()
	defer func() { c.Stop(); cancel(); <-done; jobs.Stop(10 * time.Second) }()

	cf := &checkFix{onboardingFix: of, c: c}
	see := func(id, state, detail string) {
		t.Helper()
		for end := time.Now().Add(90 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if s := cf.step("mini", id); s.State == state && strings.Contains(s.Detail, detail) {
				return
			}
		}
		b, _ := os.ReadFile(filepath.Join(d, "logs", "image-build.log"))
		t.Fatalf("%s: %+v; want %s %q\n%s", id, c.stepsOf("mini"), state, detail, b)
	}
	see(stepMacImage, stepRunning, "Now: the tools are installed in the image.")
	stop() // the Mac goes away during the build, and comes back
	see(stepMacImage, stepRunning, "The build continues on the Mac")
	write(filepath.Join(d, "go-on"), "", 0o644)
	cert := sha256.Sum256(f.ts.Certificate().Raw)
	bin, _ := filepath.Abs("../hostlink/testdata/fake-tart")
	a := &hostlink.Agent{Name: "mini", BrokerAddr: f.ts.Listener.Addr().String(), Token: "page", CertSHA256: hex.EncodeToString(cert[:]), Logf: t.Logf,
		Runner: &hostlink.Tart{Bin: bin, LogDir: filepath.Join(d, "logs"), RunPrefix: []string{}, Poll: 20 * time.Millisecond, Logf: t.Logf}}
	actx, acancel := context.WithCancel(context.Background())
	adone := make(chan struct{})
	go func() { _ = a.Run(actx); close(adone) }()
	defer func() { acancel(); <-adone }()

	see(stepMacFirstJob, stepDone, "")
	see(stepMacFirstTest, stepDone, "The sample test plan passed: 1 UI test and 1 flow")
	if b, _ := os.ReadFile(filepath.Join(dir, "mini", "film.mp4")); string(b) != "a film\n" {
		t.Fatalf("%q", b)
	}
	// The next test starts in a clean folder.
	must(t, c.Check("mini", macTest))
	if s := cf.step("mini", stepMacFirstTest); s.State == stepDone {
		t.Fatalf("%+v", s)
	}
	see(stepMacFirstTest, stepDone, "The sample test plan passed: 1 UI test and 1 flow")
	calls, _ := os.ReadFile(filepath.Join(d, "calls"))
	if n := strings.Count(string(calls), "clone source "); n != 1 {
		t.Fatalf("%d builds", n)
	}
}
