package broker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// failFix is a broker with Macs for one job each. The clock of the early wake-ups is
// the one of the test: the clock of Run is never 2 minutes after the end of a job.
type failFix struct {
	t  *testing.T
	s  *JobService
	be *blockExec
	fw *fakeWaker
	wd string
}

func newFailFix(t *testing.T, macs int) *failFix {
	t.Helper()
	s, be, wd, _ := jobFixture(t)
	fw := newFakeWaker()
	s.mu.Lock()
	s.Pool.Hosts = s.Pool.Hosts[:macs]
	s.Platforms, s.WakeBackoff = NewPlatforms(fw), 5*time.Millisecond
	s.mu.Unlock()
	return &failFix{t, s, be, fw, wd}
}

func (f *failFix) grant(issue string) string {
	return f.s.Grant(JobGrant{Key: failKey(issue), Workdir: f.wd, GHToken: "g", UID: os.Getuid(), GID: os.Getgid(), Linux: true})
}

func failKey(issue string) key.Key {
	return key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: issue}
}

func (f *failFix) submit(tok, cmd string) Job {
	f.t.Helper()
	j, err := f.s.Submit(tok, specCmd(cmd), nil)
	must(f.t, err)
	return j
}

// end ends a job that runs, with its exit code.
func (f *failFix) end(tok string, j Job, code int) {
	f.t.Helper()
	f.be.ch(j.ID) <- code
	got, err := f.s.Wait(f.t.Context(), tok, j.ID, 3*time.Second)
	must(f.t, err)
	if !got.done() {
		f.t.Fatalf("the job did not end: %+v", got)
	}
}

// at does what the broker does d after now.
func (f *failFix) at(d time.Duration) { f.s.wakeFailed(f.t.Context(), time.Now().Add(d)) }

// waiting wants the results that the agent of the issue does not have yet.
func (f *failFix) waiting(issue string, jobs ...Job) {
	f.t.Helper()
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	var got, want []string
	for _, p := range f.s.pending[failKey(issue).ID()] {
		got = append(got, p.job.ID)
	}
	for _, j := range jobs {
		want = append(want, j.ID)
	}
	if !slices.Equal(got, want) {
		f.t.Fatalf("results with no wake-up: %v, want %v", got, want)
	}
}

// wake waits for a wake-up with exactly the results of jobs.
func (f *failFix) wake(all []Job, jobs ...Job) string {
	f.t.Helper()
	text := f.fw.waitWake(f.t).instruction
	for _, j := range all {
		want := slices.ContainsFunc(jobs, func(x Job) bool { return x.ID == j.ID })
		if got := strings.Contains(text, "Results: "+j.Dir); got != want {
			f.t.Fatalf("the wake-up has the result of %q: %t, want %t\n%s", j.Cmd, got, want, text)
		}
	}
	return text
}

func (f *failFix) wakes(n int) {
	f.t.Helper()
	time.Sleep(30 * time.Millisecond)
	if got := f.fw.count(); got != n {
		f.t.Fatalf("%d wake-ups, want %d", got, n)
	}
}

// Scenarios 1 and 2: a job fails and the other job of the issue waits in the queue
// behind a job of a different issue. The agent cancels it and gets no wake-up for it.
func TestAFailedJobWakesTheAgentBeforeTheOthersEnd(t *testing.T) {
	f := newFailFix(t, 1)
	tok, other := f.grant("i1"), f.grant("i2")
	first := f.submit(tok, "go test ./...")
	waitStarted(t, f.be)
	blocker := f.submit(other, "a long job")
	second := f.submit(tok, "sh install_test.sh")
	f.end(tok, first, 1)
	waitStarted(t, f.be) // the job of the other issue

	f.at(failWakeWait - time.Minute)
	f.waiting("i1", first) // the other job can still end in this time
	f.at(failWakeWait)
	text := f.wake([]Job{first, second}, first)
	t.Logf("the text of the wake-up:\n%s", text)
	for _, want := range []string{
		"macOS jobs finished (1 job(s)). 1 other job(s) of this task did not end yet.",
		"Job " + first.ID + ": failed (exit 1",
		"- Job " + second.ID + ": queued (sh install_test.sh). To cancel it: macos-run cancel " + second.ID,
		"The broker does not cancel them.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	if v, err := f.s.Wait(t.Context(), tok, second.ID, 0); err != nil || v.State != JobQueued {
		t.Fatalf("the other job: %+v %v", v, err)
	}

	_, err := f.s.Cancel(tok, second.ID)
	must(t, err)
	f.at(time.Hour)
	f.be.ch(blocker.ID) <- 0
	if w := f.fw.waitWake(t); w.issue != "i2" {
		t.Fatalf("a wake-up for the cancelled job: %+v", w)
	}
	f.wakes(2)
}

// Scenario 3: the agent does not cancel the other job.
func TestTheOtherJobIsReportedAlone(t *testing.T) {
	for _, code := range []int{0, 1} {
		t.Run(fmt.Sprintf("exit %d", code), func(t *testing.T) {
			f := newFailFix(t, 2)
			tok := f.grant("i1")
			first, second := f.submit(tok, "job 1"), f.submit(tok, "job 2")
			waitStarted(t, f.be)
			waitStarted(t, f.be)
			all := []Job{first, second}
			f.end(tok, first, 1)
			f.at(failWakeWait)
			f.wake(all, first)
			f.at(time.Hour)
			f.waiting("i1")
			f.end(tok, second, code)
			if text := f.wake(all, second); strings.Contains(text, "did not end yet") {
				t.Fatalf("each job ended:\n%s", text)
			}
			f.wakes(2)
		})
	}
}

// Scenario 4: a job that passed wakes nobody while another one runs.
func TestJobsThatPassGiveOneWakeUp(t *testing.T) {
	f := newFailFix(t, 2)
	tok := f.grant("i1")
	first, second := f.submit(tok, "job 1"), f.submit(tok, "job 2")
	waitStarted(t, f.be)
	waitStarted(t, f.be)
	f.end(tok, first, 0)
	f.at(time.Hour)
	f.waiting("i1", first)
	f.end(tok, second, 0)
	f.wake([]Job{first, second}, first, second)
	f.wakes(1)
}

// Scenario 5: jobs that fail one after the other. Those of the first 2 minutes come
// together, and then the next early wake-up comes 10 minutes later at the earliest.
func TestJobsThatFailTogetherGiveOneWakeUp(t *testing.T) {
	t.Run("all jobs fail in 2 minutes", func(t *testing.T) {
		f := newFailFix(t, 2)
		tok := f.grant("i1")
		var all []Job
		for i := range 3 {
			all = append(all, f.submit(tok, fmt.Sprintf("job %d", i)))
		}
		for _, j := range all {
			waitStarted(t, f.be)
			f.end(tok, j, 1)
			f.at(time.Minute)
		}
		f.wake(all, all...)
		f.wakes(1)
	})
	t.Run("a job fails soon after the wake-up", func(t *testing.T) {
		f := newFailFix(t, 2)
		tok := f.grant("i1")
		first, second, third := f.submit(tok, "job 1"), f.submit(tok, "job 2"), f.submit(tok, "job 3")
		all := []Job{first, second, third}
		waitStarted(t, f.be)
		waitStarted(t, f.be)
		f.end(tok, first, 1)
		f.at(failWakeWait)
		f.wake(all, first)
		waitStarted(t, f.be)
		f.end(tok, second, 1)
		f.at(failWakeWait + failWakeGap - time.Minute)
		f.waiting("i1", second)
		f.at(failWakeWait + failWakeGap + time.Second)
		f.wake(all, second)
		f.end(tok, third, 1)
		f.wake(all, third)
		f.wakes(3)
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		if len(f.s.failWoke) != 0 {
			t.Errorf("the times of a task with no job stay: %v", f.s.failWoke)
		}
	})
}

// Scenario 6: the broker starts again before the early wake-up, and again after it.
func TestTheEarlyWakeUpComesOneTimeAfterABrokerStart(t *testing.T) {
	state, wd, fw := t.TempDir(), t.TempDir(), newFakeWaker()
	broker := func() (*failFix, func()) {
		p, _, _ := newTwoHostPool(t)
		ke := newBlockExec()
		s := &JobService{Pool: p, Tick: 5 * time.Millisecond, Platforms: NewPlatforms(fw), StateDir: state,
			Exec: func(ctx context.Context, m *TartManager, jr *jobRun, logw *os.File) (int, error) {
				code, err := ke.exec(ctx, m, jr, logw)
				if errors.Is(err, context.Canceled) && !jr.cancelled.Load() {
					err = errJobLeft
				}
				return code, err
			}}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		s.Restore(ctx)
		go func() { s.Run(ctx); close(done) }()
		return &failFix{t, s, ke, fw, wd}, func() { cancel(); <-done; s.Stop(5 * time.Second) }
	}
	f, stop := broker()
	tok := f.grant("i1")
	first, second, third := f.submit(tok, "job 1"), f.submit(tok, "job 2"), f.submit(tok, "job 3")
	all := []Job{first, second, third}
	waitStarted(t, f.be)
	waitStarted(t, f.be)
	f.end(tok, first, 1)
	waitStarted(t, f.be)
	stop()
	if n := fw.count(); n != 0 {
		t.Fatalf("%d wake-ups before the 2 minutes", n)
	}

	f, stop = broker()
	waitStarted(t, f.be)
	waitStarted(t, f.be)
	f.waiting("i1", first)
	f.at(failWakeWait)
	if text := f.wake(all, first); !strings.Contains(text, "cancel "+second.ID) || !strings.Contains(text, "cancel "+third.ID) {
		t.Fatalf("the jobs that run are not in the text:\n%s", text)
	}
	f.wakes(1)
	stop()

	f, stop = broker()
	defer stop()
	waitStarted(t, f.be)
	waitStarted(t, f.be)
	f.at(time.Hour)
	f.wakes(1)
	tok = f.grant("i1")
	f.end(tok, second, 1)
	f.at(failWakeWait + failWakeGap - time.Minute) // the last one was at 2 minutes
	f.waiting("i1", second)
	f.end(tok, third, 0)
	f.wake(all, second, third)
	f.wakes(2)
}

// Scenario 7: a fault of the Mac is not a failure before the second run.
func TestASecondRunIsNoFailure(t *testing.T) {
	again, free := make(chan struct{}), make(chan struct{})
	s, _, fw, _, tok := faultFixture(t, func(_ int, jr *jobRun, _ *os.File) (int, error) {
		switch {
		case jr.spec.Cmd == "other":
			<-free
			return 0, nil
		case jr.attempt == 1:
			return -1, errNoRoom
		}
		close(again)
		<-free
		return 0, nil
	})
	_, err := s.Submit(tok, specCmd("faulty"), nil)
	must(t, err)
	_, err = s.Submit(tok, specCmd("other"), nil)
	must(t, err)
	select {
	case <-again:
	case <-time.After(3 * time.Second):
		t.Fatal("no second run")
	}
	s.wakeFailed(t.Context(), time.Now().Add(time.Hour))
	time.Sleep(30 * time.Millisecond)
	if n := fw.count(); n != 0 {
		t.Fatalf("%d wake-ups for a job that runs again", n)
	}
	close(free)
	if w := fw.waitWake(t); !strings.Contains(w.instruction, "(2 job(s))") {
		t.Fatalf("wake-up: %s", w.instruction)
	}
}

// The jobs that did not end are never cut from the text, and the text stays in its limit.
func TestTheWakeUpNamesTheJobsThatDidNotEnd(t *testing.T) {
	var batch []pendingJob
	var rest []Job
	for i := range 6 {
		dir := t.TempDir()
		must(t, os.WriteFile(filepath.Join(dir, "log.txt"), []byte(strings.Repeat("a line of the log\n", 900)), 0o644))
		id := fmt.Sprintf("%032x", i+1)
		batch = append(batch, pendingJob{dir: dir, job: Job{ID: id, State: JobFailed, Dir: dir, OS: osLinux, Error: strings.Repeat("e", 400), Next: strings.Repeat("n", 2000)}})
		rest = append(rest, Job{ID: fmt.Sprintf("%032x", i+100), State: JobRunning, OS: osLinux, Cmd: "first line\n\x1b[31m" + strings.Repeat("é", 200)})
	}
	text := formatWakeInstruction(key.Key{}, "", batch, rest)
	if len(text) > maxWakeInstructionBytes {
		t.Fatalf("%d bytes", len(text))
	}
	for _, j := range rest {
		if !strings.Contains(text, "- Job "+j.ID+": running (first line é") || !strings.Contains(text, "linux-run cancel "+j.ID+"\n") {
			t.Errorf("no job %s in:\n%s", j.ID, text)
		}
	}
	for _, p := range batch {
		if !strings.Contains(text, "Job "+p.job.ID+": failed") || !strings.Contains(text, p.job.Dir) {
			t.Errorf("no result of %s in:\n%s", p.job.ID, text)
		}
	}
}

// A job that waited for hours and then failed is the first of the last jobs in the
// portal. The jobs that wait and run keep their order.
func TestTheLastJobsAreInTheOrderOfTheirEnd(t *testing.T) {
	s, be, _, grant := jobFixture(t)
	f := newPageFix(t)
	f.a.Jobs, f.a.Pool = s, s.Pool
	tok := s.Grant(grant("run"))
	for i := range 4 { // two run, two wait
		_, err := s.Submit(tok, specCmd(fmt.Sprintf("job %d", i)), nil)
		must(t, err)
	}
	waitStarted(t, be)
	waitStarted(t, be)
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	clock := func(h, m int) time.Time { return day.Add(time.Duration(h*60+m) * time.Minute) }
	add := func(id, state string, queued, ended time.Time) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.jobs[id] = &jobRun{job: Job{ID: id, State: state, Queued: queued, Ended: ended}, grant: grant("done")}
	}
	add("failed", JobFailed, clock(15, 50), clock(19, 24))
	for i := range 5 {
		add(fmt.Sprintf("later-%d", i), JobPassed, clock(17, i), clock(18, i))
	}
	st := f.a.State()
	var ids []string
	for _, j := range st.LastJobs {
		ids = append(ids, j.ID)
	}
	if want := []string{"failed", "later-4", "later-3", "later-2", "later-1", "later-0"}; !slices.Equal(ids, want) {
		t.Fatalf("the last jobs: %v, want %v", ids, want)
	}
	if len(st.Queue) != 2 || st.Queue[0].Cmd != "job 2" || st.Queue[1].Cmd != "job 3" || st.Macs[0].Jobs[0].Cmd != "job 0" || st.Macs[1].Jobs[0].Cmd != "job 1" {
		t.Fatalf("macs %+v queue %+v", st.Macs, st.Queue)
	}
	for i := range 30 {
		add(fmt.Sprintf("new-%d", i), JobCancelled, clock(20, i), clock(20, i))
	}
	if st = f.a.State(); len(st.LastJobs) != maxLastJobs || st.LastJobs[0].ID != "new-29" {
		t.Fatalf("%d last jobs, the first is %s", len(st.LastJobs), st.LastJobs[0].ID)
	}
}
