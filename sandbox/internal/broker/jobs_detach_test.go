package broker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// vmJobFixture makes a stand-in VM home and a "GitHub" repository own/rep
// with one commit. mk makes a job with a command.
func vmJobFixture(t *testing.T) (home string, mk func(id, issue, cmd string) *jobRun) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	remotes, home, src, workdir := filepath.Join(dir, "remotes"), filepath.Join(dir, "home"), filepath.Join(dir, "src"), filepath.Join(dir, "workdir")
	for _, d := range []string{remotes, home, src, workdir} {
		must(t, os.MkdirAll(d, 0o755))
	}
	old := jobRemoteBase
	jobRemoteBase = "file://" + remotes + "/"
	step := jobReattachStep
	jobReattachStep = 50 * time.Millisecond
	t.Cleanup(func() { jobRemoteBase, jobReattachStep = old, step })
	git(t, src, "init", "-q", "-b", "main")
	must(t, os.WriteFile(filepath.Join(src, "a.txt"), []byte("one\n"), 0o644))
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "c1")
	base := git(t, src, "rev-parse", "HEAD")
	must(t, os.MkdirAll(filepath.Join(remotes, "own"), 0o755))
	git(t, src, "clone", "-q", "--bare", src, filepath.Join(remotes, "own", "rep.git"))
	return home, func(id, issue, cmd string) *jobRun {
		jr := &jobRun{
			spec:  JobSpec{Repo: "own/rep", Base: base, TimeoutS: 60, Cmd: cmd},
			slot:  1,
			grant: JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: "a", Kind: key.KindIssue, TaskID: issue}, GHToken: "ghtok", UID: os.Getuid(), GID: os.Getgid()},
			dir:   filepath.Join(workdir, ".macos-jobs", id),
		}
		jr.job.ID = id
		mkJobDir(t, workdir, id)
		return jr
	}
}

// flakyConn is a connection that breaks: the first follow command stops
// after breakAfter, and the next fails starts give an error.
type flakyConn struct {
	localConn
	breakAfter time.Duration
	fails      int

	mu     sync.Mutex
	starts int
}

func (c *flakyConn) Start(s string) (VMProc, error) {
	c.mu.Lock()
	c.starts++
	n := c.starts
	c.mu.Unlock()
	switch {
	case n == 1:
		p, err := c.localConn.Start(s)
		if err == nil {
			go func() { time.Sleep(c.breakAfter); _ = p.Close() }()
		}
		return p, err
	case n <= 1+c.fails:
		return nil, errors.New("Mac mini is not connected")
	}
	return c.localConn.Start(s)
}

func alive(home, id string) bool {
	b, err := os.ReadFile(filepath.Join(home, "gc-jobs", "run", id, "pid"))
	if err != nil {
		return false
	}
	pid := strings.Fields(string(b))[0]
	return exec.Command("kill", "-0", pid).Run() == nil
}

// onStart calls f when the command of the job runs: it wrote "start", and the script wrote its
// process ID. On a slow computer some seconds can go by before that. wait waits for the
// end of f.
func onStart(home, id string, f func()) (wait func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			log, _ := os.ReadFile(filepath.Join(home, "gc-jobs", "run", id, "log"))
			pid, _ := os.ReadFile(filepath.Join(home, "gc-jobs", "tmp", id+".pid"))
			if strings.Contains(string(log), "\nstart\n") && strings.HasSuffix(string(pid), "\n") {
				break
			}
		}
		f()
	}()
	return func() { <-done }
}

// sleepers gives the processes of the command "sleep 6173", which three tests use, or "".
// The age and the parent of a process tell which test left it.
func sleepers() string {
	pids, _ := exec.Command("pgrep", "-d", ",", "-f", "sleep 6173").Output()
	if len(pids) == 0 {
		return ""
	}
	list, _ := exec.Command("ps", "-o", "pid,ppid,pgid,stat,etimes,args", "-p", strings.TrimSpace(string(pids))).CombinedOutput()
	return string(pids) + string(list)
}

func TestAJobContinuesWhenTheConnectionBreaks(t *testing.T) {
	home, mk := vmJobFixture(t)
	jr := mk("0123456789abcdef", "i1", `echo one; sleep 3; echo two; exit 7`)
	conn := &flakyConn{localConn: localConn{home}, breakAfter: 1200 * time.Millisecond, fails: 3}
	var log strings.Builder
	code, err := runJobOnConn(context.Background(), conn, jr, &log)
	must(t, err)
	if code != 7 {
		t.Fatalf("exit %d, log:\n%s", code, log.String())
	}
	// The log has each line one time: the second follow starts where the first stopped.
	for _, w := range []string{"\none\n", "\ntwo\n", "the connection to the Mac broke", "exit 7", "connected to the Mac again"} {
		if strings.Count(log.String(), w) != 1 {
			t.Fatalf("%q is %d times in the log:\n%s", w, strings.Count(log.String(), w), log.String())
		}
	}
	if conn.starts < 5 {
		t.Fatalf("the broker did not connect again: %d starts", conn.starts)
	}
	if _, err := os.Stat(filepath.Join(home, "gc-jobs", "run", jr.job.ID)); !os.IsNotExist(err) {
		t.Fatalf("the folder of the job stays in the VM: %v", err)
	}
}

func TestTheConnectionDoesNotComeBack(t *testing.T) {
	home, mk := vmJobFixture(t)
	wait := jobReattachWait
	jobReattachWait = 300 * time.Millisecond
	defer func() { jobReattachWait = wait }()
	jr := mk("0123456789abcdef", "i1", `sleep 4`)
	conn := &flakyConn{localConn: localConn{home}, breakAfter: 500 * time.Millisecond, fails: 1 << 30}
	var log strings.Builder
	_, err := runJobOnConn(context.Background(), conn, jr, &log)
	if err == nil || !strings.Contains(err.Error(), "did not come back") {
		t.Fatalf("error %v, log:\n%s", err, log.String())
	}
}

func TestAJobStaysWhenTheBrokerStopsAndIsFollowedAgain(t *testing.T) {
	home, mk := vmJobFixture(t)
	jr := mk("0123456789abcdef", "i1", `echo one; sleep 3; echo two; echo "gh=$GH_TOKEN"; exit 7`)
	jr.keep = true
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(1200*time.Millisecond, cancel) // the broker stops
	var log strings.Builder
	_, err := runJobOnConn(ctx, localConn{home}, jr, &log)
	if !errors.Is(err, errJobLeft) {
		t.Fatalf("error %v, log:\n%s", err, log.String())
	}
	if !alive(home, jr.job.ID) {
		t.Fatalf("the job does not run after the broker stop, log:\n%s", log.String())
	}
	// The tokens are not on the disk of the VM.
	out, _ := exec.Command("grep", "-rl", "ghtok", filepath.Join(home, "gc-jobs", "run")).Output()
	if len(out) > 0 {
		t.Fatalf("the GitHub token is in a file: %s", out)
	}
	// The next broker has no token for the job (it runs) and a new log file.
	jr2 := mk(jr.job.ID, "i1", jr.spec.Cmd)
	jr2.grant.GHToken, jr2.keep, jr2.resumed = "", true, true
	var log2 strings.Builder
	code, err := runJobOnConn(context.Background(), localConn{home}, jr2, &log2)
	must(t, err)
	if code != 7 {
		t.Fatalf("exit %d, log:\n%s", code, log2.String())
	}
	for _, w := range []string{"the broker follows the job again", "\none\n", "\ntwo\n", "gh=ghtok\n", "exit 7"} {
		if strings.Count(log2.String(), w) != 1 {
			t.Fatalf("%q is %d times in the log:\n%s", w, strings.Count(log2.String(), w), log2.String())
		}
	}
}

func TestCancelStopsTheCommandInTheVM(t *testing.T) {
	home, mk := vmJobFixture(t)
	for _, name := range []string{"cancel", "time limit"} {
		jr := mk("0123456789abcdef", "i1", `echo start; sleep 6173; echo not-here`)
		jr.keep = true
		ctx, cancel := context.WithCancel(context.Background())
		if name == "time limit" {
			ctx = timeUp{ctx}
		}
		var log strings.Builder
		var stopped time.Time
		wait := onStart(home, jr.job.ID, func() {
			stopped = time.Now()
			jr.cancelled.Store(name == "cancel")
			cancel()
		})
		code, err := runJobOnConn(ctx, localConn{home}, jr, &log)
		wait()
		if err != nil || code != 143 || strings.Contains(log.String(), "not-here") || !strings.Contains(log.String(), "exit 143") {
			t.Fatalf("%s: exit %d, error %v, log:\n%s", name, code, err, log.String())
		}
		if d := time.Since(stopped); d > 20*time.Second {
			t.Fatalf("%s: the stop took %s", name, d)
		}
		if left := sleepers(); left != "" {
			t.Fatalf("%s: the command runs after the stop: %s", name, left)
		}
	}
}

func TestAJobThatDiedIsLost(t *testing.T) {
	home, mk := vmJobFixture(t)
	jr := mk("0123456789abcdef", "i1", `echo start; sleep 6173`)
	wait := onStart(home, jr.job.ID, func() {
		// "The VM stopped": the script and its command go away with no exit code.
		b, _ := os.ReadFile(filepath.Join(home, "gc-jobs", "run", jr.job.ID, "pid"))
		pid, _, _ := strings.Cut(string(b), " ")
		_ = exec.Command("kill", "-KILL", "--", "-"+pid).Run()
		_ = exec.Command("pkill", "-KILL", "-f", "sleep 6173").Run()
	})
	var log strings.Builder
	_, err := runJobOnConn(context.Background(), localConn{home}, jr, &log)
	wait()
	if !errors.Is(err, errJobLost) {
		t.Fatalf("error %v, log:\n%s", err, log.String())
	}
	if errFault(err) != faultVMStopped {
		t.Fatal("a lost job is not a fault of the Mac")
	}
}

// offConn is a connection to a Mac whose VM went off after the first follow
// command: tart gives an error for each command.
type offConn struct {
	localConn
	text   string
	starts atomic.Int32
}

func (c *offConn) Start(s string) (VMProc, error) {
	if c.starts.Add(1) == 1 {
		p, err := c.localConn.Start(s)
		if err == nil {
			time.AfterFunc(1200*time.Millisecond, func() { _ = p.Close() })
		}
		return p, err
	}
	return c.localConn.Start("echo " + shellQuote(c.text) + " >&2; exit 2")
}

func TestAJobWhoseVMIsOffIsLost(t *testing.T) {
	home, mk := vmJobFixture(t)
	jr := mk("0123456789abcdef", "i1", `echo start; sleep 6`)
	conn := &offConn{localConn: localConn{home}, text: `VM "gc-0123456789abcdef" is not running`}
	var log strings.Builder
	if _, err := runJobOnConn(context.Background(), conn, jr, &log); !errors.Is(err, errJobLost) || conn.starts.Load() != 2 {
		t.Fatalf("error %v after %d tries, log:\n%s", err, conn.starts.Load(), log.String())
	}
	// A different error of the Mac is not an answer of the VM: the job does
	// not wait for longer than jobReattachWait.
	old := jobReattachWait
	jobReattachWait = 300 * time.Millisecond
	defer func() { jobReattachWait = old }()
	jr = mk("1123456789abcdef", "i2", `echo start; sleep 6`)
	conn = &offConn{localConn: localConn{home}, text: "the guest agent does not answer"}
	if _, err := runJobOnConn(context.Background(), conn, jr, &log); !errors.Is(err, errMacGone) {
		t.Fatalf("error %v, log:\n%s", err, log.String())
	}
}

func TestAJobWithNoBrokerIsRemoved(t *testing.T) {
	home, mk := vmJobFixture(t)
	old := mk("0123456789abcdef", "i1", `echo start; sleep 6173`)
	old.keep = true
	ctx, cancel := context.WithCancel(context.Background())
	wait := onStart(home, old.job.ID, cancel)
	var log strings.Builder
	_, err := runJobOnConn(ctx, localConn{home}, old, &log)
	wait()
	if !errors.Is(err, errJobLeft) {
		t.Fatalf("error %v, log:\n%s", err, log.String())
	}
	// A job that is not alone in the VM leaves the other job.
	jr := mk("1123456789abcdef", "i2", `echo two`)
	log.Reset()
	code, err := runJobOnConn(context.Background(), localConn{home}, jr, &log)
	if err != nil || code != 0 || !alive(home, old.job.ID) {
		t.Fatalf("exit %d, error %v, the old job runs: %v, log:\n%s", code, err, alive(home, old.job.ID), log.String())
	}
	// A job that is alone removes it.
	jr = mk("2123456789abcdef", "i2", `echo three`)
	jr.alone = true
	log.Reset()
	code, err = runJobOnConn(context.Background(), localConn{home}, jr, &log)
	if err != nil || code != 0 || !strings.Contains(log.String(), "removed the job 0123456789abcdef, which no broker followed") {
		t.Fatalf("exit %d, error %v, log:\n%s", code, err, log.String())
	}
	if _, err := os.Stat(filepath.Join(home, "gc-jobs", "run", old.job.ID)); !os.IsNotExist(err) {
		t.Fatalf("the folder of the old job stays: %v", err)
	}
	if left := sleepers(); left != "" {
		t.Fatalf("the command of the old job runs: %s", left)
	}
}

// stepExec is a JobExec whose result comes from a function of the run number.
type stepExec struct {
	mu    sync.Mutex
	runs  int
	hosts []string
	fn    func(run int, jr *jobRun, logw *os.File) (int, error)
}

func (e *stepExec) exec(_ context.Context, _ *TartManager, jr *jobRun, logw *os.File) (int, error) {
	e.mu.Lock()
	e.runs++
	n := e.runs
	e.hosts = append(e.hosts, jr.job.Host)
	e.mu.Unlock()
	return e.fn(n, jr, logw)
}

func faultFixture(t *testing.T, fn func(run int, jr *jobRun, logw *os.File) (int, error)) (*JobService, *stepExec, *fakeWaker, string, string) {
	t.Helper()
	p, _, _ := newTwoHostPool(t)
	e := &stepExec{fn: fn}
	fw := newFakeWaker()
	s := &JobService{Pool: p, Exec: e.exec, Tick: 5 * time.Millisecond, Platforms: NewPlatforms(fw)}
	wd := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; s.Drain() })
	tok := s.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"},
		Workdir: wd, GHToken: "g", UID: os.Getuid(), GID: os.Getgid()})
	return s, e, fw, wd, tok
}

func TestAFaultOfTheMacGivesASecondRun(t *testing.T) {
	// The disk was full in the first run; the second run passes.
	s, e, fw, wd, tok := faultFixture(t, func(run int, jr *jobRun, logw *os.File) (int, error) {
		if run == 1 {
			jr.use = fullByOthers()
			_, _ = logw.WriteString("error: unable to write file: No space left on device\n")
			return 65, nil
		}
		_, _ = logw.WriteString("TEST SUCCEEDED\n")
		return 0, nil
	})
	j, err := s.Submit(tok, testSpec, nil)
	must(t, err)
	w := fw.waitWake(t)
	got := readResult(t, wd, j.ID)
	if got.State != JobPassed || got.Attempt != 2 || got.Fault != faultDiskFull {
		t.Fatalf("result %+v", got)
	}
	if e.runs != 2 || !strings.Contains(w.instruction, "passed") {
		t.Fatalf("%d runs, wake-up: %s", e.runs, w.instruction)
	}
	if b, _ := os.ReadFile(filepath.Join(wd, ".macos-jobs", j.ID, "log-run1.txt")); !strings.Contains(string(b), "No space left") {
		t.Fatalf("the log of the first run: %q", b)
	}
	if fw.count() != 1 {
		t.Fatalf("%d wake-ups for one job", fw.count())
	}
}

func TestAFaultOfTheMacInTheSecondRunIsTold(t *testing.T) {
	s, e, fw, wd, tok := faultFixture(t, func(_ int, jr *jobRun, logw *os.File) (int, error) {
		jr.use = &jobUse{ran: true, others: true}
		jr.use.procs.start, jr.use.procs.most, jr.use.procs.limit = 210, 1330, 1333
		_, _ = logw.WriteString("posix_spawn failed: Resource temporarily unavailable\n")
		return 1, nil
	})
	j, err := s.Submit(tok, testSpec, nil)
	must(t, err)
	w := fw.waitWake(t)
	got := readResult(t, wd, j.ID)
	if got.State != JobFailed || got.ExitCode == nil || *got.ExitCode != 1 || got.Fault != faultProcLimit ||
		!strings.Contains(got.Error, "fault of the Mac") || !strings.Contains(got.Error, "1330 at the most") || strings.Contains(got.Error, "not a fault of the code") {
		t.Fatalf("result %+v", got)
	}
	if e.runs != 2 || !strings.Contains(w.instruction, "fault of the Mac") {
		t.Fatalf("%d runs, wake-up: %s", e.runs, w.instruction)
	}
}

func TestAFailureOfTheCommandGetsNoSecondRun(t *testing.T) {
	s, e, fw, wd, tok := faultFixture(t, func(_ int, _ *jobRun, logw *os.File) (int, error) {
		_, _ = logw.WriteString("XCTAssertEqual failed\n")
		return 65, nil
	})
	j, err := s.Submit(tok, testSpec, nil)
	must(t, err)
	fw.waitWake(t)
	if got := readResult(t, wd, j.ID); got.State != JobFailed || got.Attempt != 0 || got.Fault != "" || got.Error != "" || e.runs != 1 {
		t.Fatalf("result %+v after %d runs", got, e.runs)
	}
}

func TestAMacThatDoesNotAnswerGivesTheJobToTheOtherMac(t *testing.T) {
	s, e, fw, wd, tok := faultFixture(t, func(run int, _ *jobRun, _ *os.File) (int, error) {
		if run == 1 {
			return -1, notStarted("start VM: Mac: no answer in 30s")
		}
		return 0, nil
	})
	j, err := s.Submit(tok, testSpec, nil)
	must(t, err)
	fw.waitWake(t)
	got := readResult(t, wd, j.ID)
	if got.State != JobPassed || got.Attempt != 2 || got.Fault != faultNoAnswer {
		t.Fatalf("result %+v", got)
	}
	if len(e.hosts) != 2 || e.hosts[0] == e.hosts[1] {
		t.Fatalf("the second run was on the same Mac: %v", e.hosts)
	}
	n := s.Pool.Note(s.Pool.Hosts[0].M)
	if n.Fault != faultNoAnswer || !time.Now().Before(n.CoolUntil) {
		t.Fatalf("the note of the Mac: %+v", n)
	}
}

// keepExec is a JobExec of a job that stays in the VM when the broker stops.
type keepExec struct {
	started chan *jobRun
	release chan int
}

func (k *keepExec) exec(ctx context.Context, _ *TartManager, jr *jobRun, logw *os.File) (int, error) {
	k.started <- jr
	select {
	case c := <-k.release:
		_, _ = logw.WriteString("ran\n")
		return c, nil
	case <-ctx.Done():
		if jr.keep && !jr.cancelled.Load() {
			return -1, errJobLeft
		}
		return -1, ctx.Err()
	}
}

func TestTheJobsContinueAfterABrokerStart(t *testing.T) {
	state, wd := t.TempDir(), t.TempDir()
	issue := func(i string) key.Key {
		return key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: i}
	}
	newService := func(fw *fakeWaker) (*JobService, *keepExec, func()) {
		p, _, _ := newTwoHostPool(t)
		p.Hosts[1].Jobs = 0
		// One Mac: the second job waits in the queue.
		p.Hosts = p.Hosts[:1]
		ke := &keepExec{started: make(chan *jobRun, 8), release: make(chan int, 8)}
		s := &JobService{Pool: p, Exec: ke.exec, Tick: 5 * time.Millisecond, Platforms: NewPlatforms(fw), StateDir: state,
			GHToken: func(_ key.Key, name, _ string) string { return "gh-of-" + name }}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		s.Restore(ctx)
		go func() { s.Run(ctx); close(done) }()
		return s, ke, func() { cancel(); <-done; s.Stop(5 * time.Second) }
	}
	next := func(ke *keepExec) *jobRun {
		t.Helper()
		select {
		case jr := <-ke.started:
			return jr
		case <-time.After(3 * time.Second):
			t.Fatal("no job started")
			return nil
		}
	}
	fw := newFakeWaker()
	s, ke, stop := newService(fw)
	grant := func(i string) string {
		return s.Grant(JobGrant{Key: issue(i), Workdir: wd, GHToken: "g", AgentName: "mia", UID: os.Getuid(), GID: os.Getgid()})
	}
	first, err := s.Submit(grant("i1"), specCmd("job 1"), []byte("patch 1"))
	must(t, err)
	next(ke)
	second, err := s.Submit(grant("i2"), specCmd("job 2"), []byte("patch 2"))
	must(t, err)
	stop() // the broker stops: no job fails
	if j := readResult(t, wd, first.ID); j.State != JobRunning {
		t.Fatalf("the job that ran: %+v", j)
	}
	if j := readResult(t, wd, second.ID); j.State != JobQueued {
		t.Fatalf("the job in the queue: %+v", j)
	}
	if b, _ := os.ReadFile(filepath.Join(state, "state.json")); strings.Contains(string(b), "gh-of") || strings.Contains(string(b), `"g"`) {
		t.Fatalf("a token is in the state file:\n%s", b)
	}

	// The next broker follows the first job again and keeps the queue.
	s2, ke2, stop2 := newService(fw)
	jr := next(ke2)
	if jr.job.ID != first.ID || !jr.resumed || jr.job.Host != "mini" || jr.grant.GHToken != "gh-of-mia" || !jr.job.Started.Equal(readResult(t, wd, first.ID).Started) {
		t.Fatalf("the job that is followed again: %+v resumed=%v", jr.job, jr.resumed)
	}
	ke2.release <- 0
	if w := fw.waitWake(t); w.issue != "i1" || !strings.Contains(w.instruction, first.ID) {
		t.Fatalf("wake-up %+v", w)
	}
	jr = next(ke2)
	if jr.job.ID != second.ID || jr.resumed || string(jr.patch) != "patch 2" {
		t.Fatalf("the job from the queue: %+v patch %q", jr.job, jr.patch)
	}
	ke2.release <- 3
	if w := fw.waitWake(t); w.issue != "i2" {
		t.Fatalf("wake-up %+v", w)
	}
	if j := readResult(t, wd, second.ID); j.State != JobFailed || *j.ExitCode != 3 {
		t.Fatalf("the second job: %+v", j)
	}
	s2.Drain()
	stop2()
	if l, _ := filepath.Glob(filepath.Join(state, "*.patch")); len(l) != 0 {
		t.Fatalf("patches of jobs that are done: %v", l)
	}
	// Nothing is left: a third broker starts no job and sends no wake-up.
	_, ke3, stop3 := newService(fw)
	select {
	case jr := <-ke3.started:
		t.Fatalf("a job started again: %+v", jr.job)
	case <-time.After(200 * time.Millisecond):
	}
	stop3()
	if fw.count() != 2 {
		t.Fatalf("%d wake-ups for two jobs", fw.count())
	}
}

func TestAWakeUpThatWasNotSentIsSentAfterABrokerStart(t *testing.T) {
	state, wd := t.TempDir(), t.TempDir()
	k := key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"}
	p, _, _ := newTwoHostPool(t)
	s := &JobService{Pool: p, StateDir: state, Platforms: NewPlatforms(newFakeWaker())}
	s.init()
	mkJobDir(t, wd, "0123456789abcdef")
	j := Job{ID: "0123456789abcdef", State: JobPassed, Dir: filepath.Join(wd, ".macos-jobs", "0123456789abcdef")}
	s.unsent[k.ID()] = [][]pendingJob{{{job: j, dir: j.Dir}}}
	s.wakeKeys[k.ID()] = k
	s.save()

	fw := newFakeWaker()
	s2 := &JobService{Pool: p, StateDir: state, Platforms: NewPlatforms(fw), Tick: 5 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s2.Restore(ctx)
	go func() { s2.Run(ctx); close(done) }()
	defer func() { cancel(); <-done; s2.Stop(time.Second) }()
	if w := fw.waitWake(t); w.issue != "i1" || !strings.Contains(w.instruction, j.ID) {
		t.Fatalf("wake-up %+v", w)
	}
}

// A job that waits for its build VM when the broker stops is not lost: the
// next broker starts it.
func TestAJobThatWaitsForItsVMStaysWhenTheBrokerStops(t *testing.T) {
	state, wd := t.TempDir(), t.TempDir()
	p, _, _ := newTwoHostPool(t)
	entered := make(chan struct{}, 1)
	s := &JobService{Pool: p, Tick: 5 * time.Millisecond, StateDir: state,
		Exec: func(ctx context.Context, _ *TartManager, _ *jobRun, _ *os.File) (int, error) {
			entered <- struct{}{}
			<-ctx.Done() // like the wait for the VM place
			return -1, ctx.Err()
		}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.Restore(ctx)
	go func() { s.Run(ctx); close(done) }()
	tok := s.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"}, Workdir: wd, UID: os.Getuid(), GID: os.Getgid()})
	j, err := s.Submit(tok, testSpec, nil)
	must(t, err)
	<-entered
	cancel()
	<-done
	s.Stop(5 * time.Second)
	if got := readResult(t, wd, j.ID); got.State != JobRunning {
		t.Fatalf("the job after the broker stop: %+v", got)
	}
	ke := &keepExec{started: make(chan *jobRun, 1), release: make(chan int, 1)}
	s2 := &JobService{Pool: p, Tick: 5 * time.Millisecond, StateDir: state, Exec: ke.exec}
	ctx2, cancel2 := context.WithCancel(context.Background())
	s2.Restore(ctx2)
	select {
	case jr := <-ke.started:
		if jr.job.ID != j.ID || !jr.resumed {
			t.Fatalf("the job of the next broker: %+v", jr.job)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the next broker did not start the job")
	}
	ke.release <- 0
	s2.Drain()
	cancel2()
	if got := readResult(t, wd, j.ID); got.State != JobPassed {
		t.Fatalf("the job at the end: %+v", got)
	}
}

// The full path with the host link and a host agent: the control connection
// of the Mac breaks during a job (the broker then closes each stream of that
// Mac, and the host agent stops the commands of those streams). The job
// continues, and the broker follows it again when the host agent is back.
func TestAJobContinuesWhenTheMacLinkBreaks(t *testing.T) {
	_, mk := vmJobFixture(t)
	g, d := newAgentGate(t)
	home := filepath.Join(d, "home")
	t.Setenv("HOME", home) // the fake tart runs the commands in this folder
	m := NewTartManager(g, TartConfig{StateDir: t.TempDir()})
	jr := mk("0123456789abcdef", "i1", `echo one; sleep 4; echo two; exit 7`)
	jr.buildKey = key.Key{Platform: key.PlatformCore, Scope: "w", Agent: "a", Kind: key.KindBuild, TaskID: "macos"}
	go func() {
		for i := 0; i < 200 && !alive(home, jr.job.ID); i++ {
			time.Sleep(50 * time.Millisecond)
		}
		time.Sleep(1500 * time.Millisecond)
		g.Link.Close()
	}()
	logf, err := os.Create(filepath.Join(t.TempDir(), "log.txt"))
	must(t, err)
	defer logf.Close()
	code, err := vmExec(context.Background(), m, jr, logf)
	b, _ := os.ReadFile(logf.Name())
	if err != nil || code != 7 {
		t.Fatalf("exit %d, error %v, log:\n%s", code, err, b)
	}
	for _, w := range []string{"\none\n", "\ntwo\n", "the job continues in the VM", "connected to the Mac again", "exit 7"} {
		if strings.Count(string(b), w) != 1 {
			t.Fatalf("%q is %d times in the log:\n%s", w, strings.Count(string(b), w), b)
		}
	}
}
