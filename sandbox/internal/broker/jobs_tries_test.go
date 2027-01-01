package broker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// person is the owner who answers on an issue.
type person struct {
	mu   sync.Mutex
	at   time.Time
	err  error
	asks int
}

func (p *person) replied(_ context.Context, ws, issue string, since time.Time) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.asks++
	return ws == "w1" && issue == "i1" && p.at.After(since), p.err
}

type triesFixture struct {
	t     *testing.T
	s     *JobService
	w     *fakeWaker
	who   *person
	grant JobGrant
	tok   string
	// next is what the next run gives.
	next  testplan.Results
	code  int
	noOut bool
}

func newTries(t *testing.T) *triesFixture {
	t.Helper()
	f := &triesFixture{t: t, who: &person{}}
	s, _, w, _, _ := faultFixture(t, nil)
	s.mu.Lock()
	s.Runner = NewTestRunner([]byte("x"))
	w.mu.Lock()
	w.replied = f.who.replied
	w.mu.Unlock()
	s.Exec = func(_ context.Context, _ *TartManager, jr *jobRun, _ *os.File) (int, error) {
		if !f.noOut {
			dir := filepath.Join(jr.dir, "artifacts", "test")
			must(t, os.MkdirAll(dir, 0o755))
			b, _ := json.Marshal(f.next)
			must(t, os.WriteFile(filepath.Join(dir, "results.json"), b, 0o644))
		}
		return f.code, nil
	}
	s.mu.Unlock()
	f.s, f.w = s, w
	f.grant = JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"},
		Workdir: t.TempDir(), GHToken: "g", UID: os.Getuid(), GID: os.Getgid()}
	f.tok = s.Grant(f.grant)
	return f
}

// item is a result of the entry on the iPad. Each m is "name state".
func item(entry, state string, ms ...string) testplan.ItemResult {
	it := testplan.ItemResult{Entry: entry, Device: "ipad", State: state}
	for _, m := range ms {
		n, st, _ := strings.Cut(m, " ")
		it.Methods = append(it.Methods, testplan.MethodResult{ID: entry + "/" + n, State: st})
	}
	return it
}

func only(entry string, methods ...string) func(*TestSpec) {
	return func(ts *TestSpec) {
		ts.Select = append(ts.Select, testplan.Sel{Entry: entry, Device: "ipad", Methods: methods})
	}
}

func (f *triesFixture) submit(ch ...func(*TestSpec)) (Job, error) {
	sp := planSpec()
	for _, c := range ch {
		c(sp.Test)
	}
	return f.s.Submit(f.tok, sp, nil)
}

// run runs the plan (or a part) with these results, and gives the job at its end.
func (f *triesFixture) run(items []testplan.ItemResult, ch ...func(*TestSpec)) Job {
	f.t.Helper()
	f.next, f.code = testplan.Results{Items: items}, 0
	sp := planSpec()
	for _, c := range ch {
		c(sp.Test)
	}
	f.next.Partial = len(sp.Test.Select) > 0
	f.code = f.next.ExitCode()
	j, err := f.submit(ch...)
	if err != nil {
		f.t.Fatal(err)
	}
	j, err = f.s.Wait(context.Background(), f.tok, j.ID, 10*time.Second)
	must(f.t, err)
	if !j.done() {
		f.t.Fatalf("the job is %s", j.State)
	}
	return j
}

func (f *triesFixture) refused(want string, ch ...func(*TestSpec)) {
	f.t.Helper()
	_, err := f.submit(ch...)
	var je *JobError
	if !errors.As(err, &je) || je.Status != 409 || !strings.Contains(err.Error(), want) {
		f.t.Fatalf("got %v, want 409 with %q", err, want)
	}
}

// After a failure, the full plan waits until the failed tests pass.
func TestTheFullPlanWaitsForTheFailedTests(t *testing.T) {
	f := newTries(t)
	j := f.run([]testplan.ItemResult{
		item("T/A", testplan.Failed, "one failed", "two passed"),
		item("b.yaml", testplan.Failed),
		item("T/C", testplan.Passed, "x passed"),
	})
	if !strings.Contains(j.Next, "--failed-of "+j.ID) {
		t.Errorf("the next step: %q", j.Next)
	}
	if call := f.w.waitWake(t); !strings.Contains(call.instruction, j.Next) {
		t.Errorf("the wake-up has no next step: %s", call.instruction)
	}
	f.refused("T/A/one on ipad")
	f.refused("b.yaml on ipad")
	f.refused("--failed-of " + j.ID)
	// A build is free, and a different plan too.
	f.run(nil, func(ts *TestSpec) { ts.BuildOnly = true })
	f.run([]testplan.ItemResult{item("T/Z", testplan.Passed)}, func(ts *TestSpec) { ts.Plan = "other.yml" })
	// One of the two passes: the other one still counts.
	f.run([]testplan.ItemResult{item("T/A", testplan.Passed, "one passed"), item("b.yaml", testplan.Failed)},
		only("T/A", "T/A/one"), only("b.yaml"))
	f.refused("b.yaml on ipad")
	if _, err := f.submit(); strings.Contains(err.Error(), "T/A") {
		t.Errorf("T/A passed: %v", err)
	}
	// Not run is not passed.
	f.run([]testplan.ItemResult{item("b.yaml", testplan.NotRun)}, only("b.yaml"))
	f.refused("b.yaml on ipad")
	j = f.run([]testplan.ItemResult{item("b.yaml", testplan.Passed)}, only("b.yaml"))
	if !strings.Contains(j.Next, "full plan one time") {
		t.Errorf("the next step: %q", j.Next)
	}
	j = f.run([]testplan.ItemResult{item("T/A", testplan.Passed), item("b.yaml", testplan.Passed)})
	if j.Next != "" {
		t.Errorf("all passed, the next step: %q", j.Next)
	}
}

// With a reason, the full plan runs. The reason is in the title of the job.
func TestAFullPlanWithAReason(t *testing.T) {
	f := newTries(t)
	f.run([]testplan.ItemResult{item("T/Old", testplan.Failed, "one failed")})
	why := func(ts *TestSpec) { ts.FullBecause = "T/Old is not in the plan now" }
	j := f.run([]testplan.ItemResult{item("T/New", testplan.Passed, "one passed")}, why)
	if !strings.Contains(j.Cmd, "T/Old is not in the plan now") {
		t.Errorf("the title: %q", j.Cmd)
	}
	// A full run without the test forgets it.
	f.run([]testplan.ItemResult{item("T/New", testplan.Passed, "one passed")})

	sp := planSpec()
	sp.Test.FullBecause = strings.Repeat("x", 600)
	if checkSpec(&sp) == nil {
		t.Error("a reason that is too long: want an error")
	}
	sp.Test.FullBecause = "a\nb"
	if checkSpec(&sp) == nil {
		t.Error("a reason with two lines: want an error")
	}
}

// After three failures in a row, no run of the test starts until a person
// answers on the issue. Then there are three more.
func TestATestStopsAfterThreeFailures(t *testing.T) {
	f := newTries(t)
	fail := []testplan.ItemResult{item("T/A", testplan.Failed, "one failed")}
	f.run(append(fail, item("T/B", testplan.Failed, "x failed")))
	j := f.run(fail, only("T/A", "T/A/one"))
	if strings.Contains(j.Next, "Do not try again") || !strings.Contains(j.Next, "2 times") {
		t.Errorf("after the second failure: %q", j.Next)
	}
	j = f.run(fail, only("T/A", "T/A/one"))
	if !strings.Contains(j.Next, "failed 3 times in a row") || !strings.Contains(j.Next, "comment on the issue") {
		t.Errorf("after the third failure: %q", j.Next)
	}
	f.refused("failed 3 times in a row", only("T/A", "T/A/one"))
	f.refused("failed 3 times in a row", only("T/A")) // all of the class has the test too
	f.refused("failed 3 times in a row")
	f.refused("failed 3 times in a row", func(ts *TestSpec) { ts.FullBecause = "I want it" })
	// The other tests continue.
	f.run([]testplan.ItemResult{item("T/B", testplan.Passed, "x passed")}, only("T/B"))
	f.run([]testplan.ItemResult{item("T/A", testplan.Passed, "two passed")}, only("T/A", "T/A/two"))
	// The broker cannot read the comments: no run, and the text says it.
	f.who.mu.Lock()
	f.who.err = errors.New("no answer")
	f.who.mu.Unlock()
	f.refused("could not read the comments", only("T/A", "T/A/one"))
	// The owner answers.
	f.who.mu.Lock()
	f.who.err, f.who.at = nil, time.Now().Add(time.Second)
	f.who.mu.Unlock()
	f.refused("T/A/one on ipad") // the full plan still waits for the test
	f.who.mu.Lock()
	f.who.at = time.Time{}
	f.who.mu.Unlock()
	j = f.run(fail, only("T/A", "T/A/one"))
	if strings.Contains(j.Next, "in a row: ") {
		t.Errorf("the count starts again after the answer: %q", j.Next)
	}
	f.run([]testplan.ItemResult{item("T/A", testplan.Passed, "one passed")}, only("T/A", "T/A/one"))
	f.run([]testplan.ItemResult{item("T/A", testplan.Passed, "one passed")})
}

// A pass between the failures starts the count again.
func TestAPassStartsTheCountAgain(t *testing.T) {
	f := newTries(t)
	fail, pass := []testplan.ItemResult{item("a.yaml", testplan.Failed)}, []testplan.ItemResult{item("a.yaml", testplan.Passed)}
	for range 2 {
		f.run(fail, only("a.yaml"))
		f.run(fail, only("a.yaml"))
		f.run(pass, only("a.yaml"))
	}
	f.run(pass)
}

// A run with no person on an issue has no one who can answer: nothing stops it.
func TestNoStopWithNoIssue(t *testing.T) {
	f := newTries(t)
	f.grant.Key.Kind = key.KindChat
	f.tok = f.s.Grant(f.grant)
	for range 4 {
		f.run([]testplan.ItemResult{item("a.yaml", testplan.Failed)}, only("a.yaml"))
	}
	f.refused("a.yaml on ipad")
}

// Another issue has its own count, and the counts stay after a broker start.
func TestTheCountsStayAfterABrokerStart(t *testing.T) {
	f := newTries(t)
	f.s.mu.Lock()
	f.s.StateDir = t.TempDir()
	f.s.mu.Unlock()
	for range 3 {
		f.run([]testplan.ItemResult{item("a.yaml", testplan.Failed)}, only("a.yaml"))
	}
	g := f.grant
	g.Key.TaskID = "i2"
	other := f.s.Grant(g)
	j, err := f.s.Submit(other, planSpec(), nil)
	if err != nil {
		t.Fatalf("another issue: %v", err)
	}
	_, err = f.s.Wait(context.Background(), other, j.ID, 10*time.Second)
	must(t, err)
	// The next broker reads a copy: the first one still runs in this test.
	f.s.mu.Lock()
	b, err := os.ReadFile(f.s.statePath())
	f.s.mu.Unlock()
	must(t, err)
	next := t.TempDir()
	must(t, os.WriteFile(filepath.Join(next, "state.json"), b, 0o600))
	n := &JobService{StateDir: next, Runner: f.s.Runner, Platforms: NewPlatforms(f.w), Pool: f.s.Pool}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n.Restore(ctx)
	t.Cleanup(n.Drain)
	f.tok = n.Grant(f.grant)
	f.s = n
	f.refused("failed 3 times in a row", only("a.yaml"))
}

// Six jobs with long results and next steps fit in one wake-up.
func TestTheNextStepsFitInAWakeUp(t *testing.T) {
	var batch []pendingJob
	for range DefaultJobPerKey {
		dir := t.TempDir()
		must(t, os.MkdirAll(filepath.Join(dir, "artifacts", "test"), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, "artifacts", "test", "summary.txt"), []byte(strings.Repeat("s", 4000)), 0o644))
		batch = append(batch, pendingJob{dir: dir, job: Job{ID: randomID(), State: JobFailed, Dir: "/work/ws/w/i/workdir/.macos-jobs/" + randomID(), Next: "N1 " + strings.Repeat("n", 2000)}})
	}
	s := formatWakeInstruction(key.Key{}, "", batch, nil)
	if n := strings.Count(s, "Next: N1"); n != len(batch) || len(s) > maxWakeInstructionBytes {
		t.Errorf("%d next steps in %d bytes", n, len(s))
	}
}

// The sandbox can write in the results folder: a link or a pipe there does
// not stop the broker.
func TestResultsThatAreNoFile(t *testing.T) {
	dir := t.TempDir()
	at := filepath.Join(dir, "artifacts", "test")
	must(t, os.MkdirAll(at, 0o755))
	p := filepath.Join(at, "results.json")
	must(t, syscall.Mkfifo(p, 0o644))
	if readTestResults(rootOf(t, dir)) != nil {
		t.Error("a pipe: want no results")
	}
	must(t, os.Remove(p))
	real := filepath.Join(dir, "real.json")
	must(t, os.WriteFile(real, []byte(`{"items":[{"entry":"a"}]}`), 0o644))
	must(t, os.Symlink(real, p))
	if readTestResults(rootOf(t, dir)) != nil {
		t.Error("a link: want no results")
	}
	must(t, os.Remove(p))
	must(t, os.Rename(real, p))
	if r := readTestResults(rootOf(t, dir)); r == nil || len(r.Items) != 1 {
		t.Errorf("a file: got %v", r)
	}
}
