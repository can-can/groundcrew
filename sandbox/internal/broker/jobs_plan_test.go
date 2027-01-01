package broker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

func planSpec() JobSpec {
	sp := testSpec
	sp.Cmd, sp.Test = "", &TestSpec{Plan: "tests/plan.yml"}
	return sp
}

func TestCheckATestPlanJob(t *testing.T) {
	sp := planSpec()
	must(t, checkSpec(&sp))
	for name, change := range map[string]func(*JobSpec){
		"a command and a plan":    func(s *JobSpec) { s.Cmd = "ls" },
		"a path out of the repo":  func(s *JobSpec) { s.Test.Plan = "../plan.yml" },
		"no path":                 func(s *JobSpec) { s.Test.Plan = "" },
		"a commit that is no SHA": func(s *JobSpec) { s.Test.Commit = "$(id)" },
		"a selection that is too long": func(s *JobSpec) {
			s.Test.Select = []testplan.Sel{{Entry: strings.Repeat("x", 70<<10)}}
		},
	} {
		sp := planSpec()
		change(&sp)
		if checkSpec(&sp) == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	// A broker with no runner refuses a plan with a clear text.
	s, _, grant := oneMacFixture(t, 1)
	if _, err := s.Submit(grant("a1", "i1"), planSpec(), nil); err == nil || !strings.Contains(err.Error(), "no test runner") {
		t.Fatalf("got %v", err)
	}
}

func TestABuildOnlyJob(t *testing.T) {
	sp := planSpec()
	sp.Test.BuildOnly = true
	must(t, checkSpec(&sp))
	if sp.sameWork(planSpec()) || planSpec().sameWork(sp) {
		t.Error("a build does not replace a test run")
	}
	if got := sp.title(); got != "macos-run test tests/plan.yml --build-only" {
		t.Errorf("the title: %s", got)
	}
	jr := &jobRun{spec: sp}
	if c := NewTestRunner([]byte("x")).command(jr); !strings.Contains(c, " --build-only") {
		t.Errorf("the command: %s", c)
	}
	jr.spec = planSpec()
	if c := NewTestRunner([]byte("x")).command(jr); strings.Contains(c, "build-only") {
		t.Errorf("the command: %s", c)
	}
	sp.Test.Select = []testplan.Sel{{Entry: "x"}}
	if checkSpec(&sp) == nil {
		t.Error("a build with a selection: want an error")
	}
}

// planFixture is one Mac that permits n plans in a build VM.
func planFixture(t *testing.T, n int) (*JobService, *blockExec, func(agent, issue string) string) {
	t.Helper()
	s, be, grant := oneMacFixture(t, 1)
	s.mu.Lock()
	s.Runner = NewTestRunner([]byte("x"))
	s.Pool.Hosts[0].Plans = n
	s.mu.Unlock()
	return s, be, grant
}

// Plans run at the same time in one build VM, each with its own place. A command job does not run together with a plan: it can stop all
// the Simulators.
func TestPlansRunTogetherAndACommandWaits(t *testing.T) {
	s, be, grant := planFixture(t, 2)
	i1, i2, i3, i4 := grant("a1", "i1"), grant("a1", "i2"), grant("a1", "i3"), grant("a1", "i4")
	a, err := s.Submit(i1, planSpec(), nil)
	must(t, err)
	if a.Cmd != "macos-run test tests/plan.yml" {
		t.Fatalf("the title of the job: %q", a.Cmd)
	}
	waitStarted(t, be)
	b, err := s.Submit(i2, planSpec(), nil)
	must(t, err)
	if id := waitStarted(t, be); id != b.ID {
		t.Fatal("the second plan did not start in the same VM")
	}
	if x, y := jobSlot(s, a.ID), jobSlot(s, b.ID); x != 1 || y != 2 {
		t.Fatalf("places %d and %d, want 1 and 2", x, y)
	}
	c, err := s.Submit(i3, testSpec, nil) // a command
	must(t, err)
	be.ch(a.ID) <- 0
	queuedAt(t, s, i3, c.ID, 1) // B still runs
	// A plan behind the command does not go in front of it.
	d, err := s.Submit(i4, planSpec(), nil)
	must(t, err)
	queuedAt(t, s, i4, d.ID, 2)
	be.ch(b.ID) <- 0
	if id := waitStarted(t, be); id != c.ID {
		t.Fatal("the command did not get the VM after the plans")
	}
	queuedAt(t, s, i4, d.ID, 1) // and a plan does not join a command
	be.ch(c.ID) <- 0
	if id := waitStarted(t, be); id != d.ID {
		t.Fatal("the plan did not start after the command")
	}
	be.ch(d.ID) <- 0
}

// twoMacPlans has the Macs mini (3 plans) and studio (2 plans). It starts one
// plan on mini and then two on studio, and gives their jobs.
func twoMacPlans(t *testing.T) (s *JobService, be *blockExec, grant func(agent, issue string) string, mini string, studio []string) {
	t.Helper()
	s, be, grant = planFixture(t, 3)
	s.mu.Lock()
	s.Pool.Hosts[0].Name = "mini"
	s.mu.Unlock()
	s.Pool.AddHost(TartHost{Name: "studio", Plans: 2,
		M: NewTartManager(newFakeGate(), TartConfig{StateDir: filepath.Join(t.TempDir(), "studio")})})
	for i := range 3 {
		if i == 1 { // mini takes no more jobs for now
			s.Pool.cool(s.Pool.byName("mini").M, time.Minute)
		}
		j, err := s.Submit(grant("a1", fmt.Sprintf("first%d", i)), planSpec(), nil)
		must(t, err)
		waitStarted(t, be)
		want := "studio"
		if i == 0 {
			want = "mini"
		}
		if v, _ := s.peek(j.ID); v.Host != want {
			t.Fatalf("plan %d is on %s, want %s", i, v.Host, want)
		}
		if i == 0 {
			mini = j.ID
		} else {
			studio = append(studio, j.ID)
		}
	}
	s.Pool.mu.Lock()
	s.Pool.note(s.Pool.Hosts[0].M).CoolUntil = time.Time{}
	s.Pool.mu.Unlock()
	return s, be, grant, mini, studio
}

// A command that waits for a free Mac holds one Mac: the one with the fewest
// empty places. The plans behind it fill the other Mac, and they do not go to
// the Mac of the command when a plan ends there.
func TestACommandThatWaitsHoldsOneMac(t *testing.T) {
	s, be, grant, mini, studio := twoMacPlans(t)
	c1, err := s.Submit(grant("a1", "c1"), testSpec, nil)
	must(t, err)
	c2Tok := grant("a1", "c2")
	c2, err := s.Submit(c2Tok, testSpec, nil) // a second command holds no second Mac
	must(t, err)
	plan := func(issue string) (string, string) {
		t.Helper()
		tok := grant("a1", issue)
		j, err := s.Submit(tok, planSpec(), nil)
		must(t, err)
		return tok, j.ID
	}
	onMini := []string{mini}
	for _, issue := range []string{"p1", "p2"} {
		_, id := plan(issue)
		if got := waitStarted(t, be); got != id {
			t.Fatalf("%s started, want the plan of %s", got, issue)
		}
		if v, _ := s.peek(id); v.Host != "mini" {
			t.Fatalf("the plan is on %s", v.Host)
		}
		onMini = append(onMini, id)
	}
	tok, p3 := plan("p3")
	queuedAt(t, s, tok, p3, 3) // mini is full
	// One plan ends on studio. Now mini has fewer empty places, but the
	// command keeps its Mac.
	be.ch(studio[0]) <- 0
	queuedAt(t, s, tok, p3, 3)
	be.ch(onMini[0]) <- 0
	if id := waitStarted(t, be); id != p3 {
		t.Fatalf("%s started, want the plan that waits", id)
	}
	be.ch(studio[1]) <- 0
	if id := waitStarted(t, be); id != c1.ID {
		t.Fatalf("%s started, want the first command", id)
	}
	if v, _ := s.peek(c1.ID); v.Host != "studio" {
		t.Fatalf("the command is on %s", v.Host)
	}
	queuedAt(t, s, c2Tok, c2.ID, 1)
	be.ch(c1.ID) <- 0
	if id := waitStarted(t, be); id != c2.ID {
		t.Fatalf("%s started, want the second command", id)
	}
	be.ch(c2.ID) <- 0
	be.ch(p3) <- 0
	be.ch(onMini[1]) <- 0
	be.ch(onMini[2]) <- 0
}

// When the Mac that a command holds takes no jobs (a fault, no connection), the
// command holds a different Mac, so it does not wait for a Mac that is off.
func TestACommandHoldsAMacThatTakesJobs(t *testing.T) {
	s, be, grant, mini, studio := twoMacPlans(t)
	c, err := s.Submit(grant("a1", "c1"), testSpec, nil)
	must(t, err)
	s.Pool.cool(s.Pool.byName("studio").M, time.Minute)
	tok := grant("a1", "p1")
	p, err := s.Submit(tok, planSpec(), nil)
	must(t, err)
	queuedAt(t, s, tok, p.ID, 2)
	be.ch(mini) <- 0
	if id := waitStarted(t, be); id != c.ID {
		t.Fatalf("%s started, want the command", id)
	}
	be.ch(c.ID) <- 0
	if id := waitStarted(t, be); id != p.ID {
		t.Fatalf("%s started, want the plan", id)
	}
	for _, id := range append(studio, p.ID) {
		be.ch(id) <- 0
	}
}

// Plans of different workspaces and agents run at the same time in the one
// build VM of the Mac.
func TestPlansOfDifferentWorkspacesRunTogether(t *testing.T) {
	s, be, _ := planFixture(t, 3)
	wd := t.TempDir()
	var ids []string
	for i, k := range []key.Key{
		{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"},
		{Platform: key.PlatformMultica, Scope: "w1", Agent: "a2", Kind: key.KindIssue, TaskID: "i2"},
		{Platform: key.PlatformMultica, Scope: "w2", Agent: "a3", Kind: key.KindIssue, TaskID: "i3"},
	} {
		tok := s.Grant(JobGrant{Key: k, Workdir: wd, GHToken: "g", UID: os.Getuid(), GID: os.Getgid()})
		j, err := s.Submit(tok, planSpec(), nil)
		must(t, err)
		if id := waitStarted(t, be); id != j.ID {
			t.Fatalf("plan %d did not start in the VM", i+1)
		}
		if n := jobSlot(s, j.ID); n != i+1 {
			t.Fatalf("plan %d has the place %d", i+1, n)
		}
		ids = append(ids, j.ID)
	}
	for _, id := range ids {
		be.ch(id) <- 0
	}
}

func TestOnePlanAtATimeIsTheDefault(t *testing.T) {
	s, be, grant := planFixture(t, 0)
	i1, i2 := grant("a1", "i1"), grant("a1", "i2")
	a, err := s.Submit(i1, planSpec(), nil)
	must(t, err)
	waitStarted(t, be)
	b, err := s.Submit(i2, planSpec(), nil)
	must(t, err)
	queuedAt(t, s, i2, b.ID, 1)
	be.ch(a.ID) <- 0
	waitStarted(t, be)
	be.ch(b.ID) <- 0
}

// Only a plan with no Simulator, or a build with a mark of a fault of the
// Mac, runs a second time as a whole.
func TestWhichPlanResultsGiveASecondRun(t *testing.T) {
	for code, again := range map[int]bool{testplan.ExitFailed: false, testplan.ExitPlan: false, testplan.ExitBuild: false,
		testplan.ExitNotRun: false, testplan.ExitNoSimulator: true} {
		s, be, grant := planFixture(t, 1)
		tok := grant("a1", "i1")
		j, err := s.Submit(tok, planSpec(), nil)
		must(t, err)
		waitStarted(t, be)
		be.ch(j.ID) <- code
		if again {
			waitStarted(t, be)
			be.ch(j.ID) <- 0
		}
		s.mu.Lock()
		done := s.jobs[j.ID].doneCh
		s.mu.Unlock()
		<-done
		v, err := s.Wait(context.Background(), tok, j.ID, 0)
		must(t, err)
		if want := map[bool]string{true: JobPassed, false: JobFailed}[again]; v.State != want {
			t.Errorf("exit %d: %s, want %s", code, v.State, want)
		}
	}
}

// Two plans of two issues run in one VM at the same time: each one has its
// own clone (with its own folder for sibling repositories), place and
// results. The stub runner waits until it sees the other one.
func TestTwoPlansInOneVM(t *testing.T) {
	remotes, home, wd := t.TempDir(), t.TempDir(), t.TempDir()
	old := jobRemoteBase
	jobRemoteBase = "file://" + remotes + "/"
	defer func() { jobRemoteBase = old }()
	src := t.TempDir()
	git(t, src, "init", "-q", "-b", "main")
	must(t, os.WriteFile(filepath.Join(src, "plan.yml"), []byte("x"), 0o644))
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "c1")
	base := git(t, src, "rev-parse", "HEAD")
	must(t, os.MkdirAll(filepath.Join(remotes, "own"), 0o755))
	git(t, src, "clone", "-q", "--bare", src, filepath.Join(remotes, "own", "rep.git"))

	runner := NewTestRunner([]byte(`#!/bin/bash
echo "ARGS $*"; echo "IN $PWD"
while [ $# -gt 0 ]; do case "$1" in --out) O="$2";; --place) N="$2";; esac; shift; done
mkdir -p "$O"; echo "place $N: 3 passed, 0 failed" > "$O/summary.txt"
echo mine > ../sibling-$N
touch "$HOME/here-$N"; for i in $(seq 100); do [ -e "$HOME/here-1" ] && [ -e "$HOME/here-2" ] && break; sleep 0.1; done
[ -e "$HOME/here-1" ] && [ -e "$HOME/here-2" ] || { echo "ALONE"; exit 9; }
[ "$(ls .. | grep -c sibling)" = 1 ] || { echo "SHARED SIBLINGS"; exit 8; }
`))
	var wg sync.WaitGroup
	logs := make([]strings.Builder, 2)
	jrs := make([]*jobRun, 2)
	for i := range 2 {
		sp := planSpec()
		sp.Base, sp.TimeoutS = base, 60
		sp.Test.Plan, sp.Test.Commit, sp.Test.Dirty = "plan.yml", base, true
		sp.Test.Select = []testplan.Sel{{Entry: "it's one"}}
		id := fmt.Sprintf("%d123456789abcdef", i)
		jr := &jobRun{spec: sp, slot: i + 1, lanes: 2, alone: true, runner: runner, dir: filepath.Join(wd, ".macos-jobs", id),
			grant: JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: "a", Kind: key.KindIssue, TaskID: fmt.Sprintf("i%d", i)}, UID: os.Getuid(), GID: os.Getgid()}}
		jr.job.ID, jr.job.Host = id, "studio"
		// Both jobs were alone at their start. The broker follows both, so
		// none of them removes the other one.
		jr.others = func() []string { return []string{"0123456789abcdef", "1123456789abcdef"} }
		mkJobDir(t, wd, id)
		jrs[i] = jr
	}
	for i := range 2 {
		wg.Go(func() {
			code, err := runJobOnConn(context.Background(), localConn{home}, jrs[i], &logs[i])
			if err != nil || code != 0 {
				t.Errorf("plan %d: exit %d %v\n%s", i+1, code, err, logs[i].String())
			}
		})
	}
	wg.Wait()
	for i := range 2 {
		want := fmt.Sprintf(`--place %d --lanes 2 --host studio --commit %s --dirty --select [{"entry":"it's one"}]`, i+1, base)
		if !strings.Contains(logs[i].String(), want) {
			t.Errorf("no %q in\n%s", want, logs[i].String())
		}
		if got := readTestSummary(rootOf(t, jrs[i].dir)); got != fmt.Sprintf("place %d: 3 passed, 0 failed", i+1) {
			t.Errorf("summary %q", got)
		}
		text := formatWakeInstruction(jrs[i].grant.Key, "", []pendingJob{{job: jrs[i].job, dir: jrs[i].dir}}, nil)
		if !strings.Contains(text, "3 passed, 0 failed") || !strings.Contains(text, "artifacts/test/report.html") {
			t.Errorf("the wake-up has no summary:\n%s", text)
		}
	}
	if l, _ := filepath.Glob(filepath.Join(home, runnerDir, "*")); len(l) != 1 {
		t.Errorf("runner files in the VM: %v", l)
	}
	if _, err := os.Stat(filepath.Join(home, "gc-jobs", "setup.lock")); err == nil {
		t.Error("the setup lock stays")
	}
}

// The lock of a job that does not run any more does not stop the next job.
func TestAnOldSetupLockDoesNotCount(t *testing.T) {
	home := t.TempDir()
	lock := filepath.Join(home, "gc-jobs", "setup.lock")
	must(t, os.MkdirAll(lock, 0o755))
	must(t, os.WriteFile(filepath.Join(lock, "pid"), []byte("999999 \n"), 0o644))
	out, err := localConn{home}.Run(context.Background(), `/bin/bash -c `+shellQuote(`J="$HOME/gc-jobs"; `+vmSetupLock+"\n"+vmSetupUnlock+"\n"+`read -r p b < "$K/pid"; [ "$p" = $$ ] && echo mine; _vm_unlock; [ -e "$K" ] || echo free`), nil)
	must(t, err)
	if string(out) != "mine\nfree\n" {
		t.Fatalf("got %q", out)
	}
}
