package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// localConn runs commands in a local shell with HOME as the cwd (a stand-in VM).
type localConn struct{ home string }

func (c localConn) cmd(s string) *exec.Cmd {
	x := exec.Command("/bin/sh", "-c", s)
	x.Dir = c.home
	// Its own process group, so Close can stop the command with its children.
	x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	x.Env = []string{"HOME=" + c.home, "PATH=/usr/local/bin:/usr/bin:/bin", "CLAUDE_CODE_OAUTH_TOKEN=leak",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
	return x
}

func (c localConn) Run(_ context.Context, s string, stdin io.Reader) ([]byte, error) {
	x := c.cmd(s)
	x.Stdin = stdin
	return x.Output()
}

type localProc struct {
	x          *exec.Cmd
	in         io.WriteCloser
	out, errer io.Reader
}

func (c localConn) Start(s string) (VMProc, error) { return startLocal(c.cmd(s)) }

func startLocal(x *exec.Cmd) (VMProc, error) {
	in, _ := x.StdinPipe()
	out, _ := x.StdoutPipe()
	er, _ := x.StderrPipe()
	if err := x.Start(); err != nil {
		return nil, err
	}
	return &localProc{x: x, in: in, out: out, errer: er}, nil
}
func (c localConn) Close() error { return nil }

func (p *localProc) Stdin() io.WriteCloser { return p.in }
func (p *localProc) Stdout() io.Reader     { return p.out }
func (p *localProc) Stderr() io.Reader     { return p.errer }
func (p *localProc) Close() error {
	_ = syscall.Kill(-p.x.Process.Pid, syscall.SIGKILL)
	return nil
}
func (p *localProc) Wait() (int, error) {
	err := p.x.Wait()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	x := exec.Command("git", args...)
	x.Dir = dir
	x.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := x.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRunJobOnConnEndToEnd(t *testing.T) {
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
	defer func() { jobRemoteBase = old }()

	// "GitHub": own/rep with one commit.
	git(t, src, "init", "-q", "-b", "main")
	must(t, os.WriteFile(filepath.Join(src, "a.txt"), []byte("one\n"), 0o644))
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "c1")
	base := git(t, src, "rev-parse", "HEAD")
	must(t, os.MkdirAll(filepath.Join(remotes, "own"), 0o755))
	git(t, src, "clone", "-q", "--bare", src, filepath.Join(remotes, "own", "rep.git"))
	// Local change and a new file, as one patch against base.
	must(t, os.WriteFile(filepath.Join(src, "a.txt"), []byte("two\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(src, "new.txt"), []byte("new\n"), 0o644))
	git(t, src, "add", "-A")
	patch := git(t, src, "diff", "--cached", "--binary", base) + "\n"

	jr := &jobRun{
		spec: JobSpec{Repo: "own/rep", Base: base, TimeoutS: 60, Artifacts: []string{"out.txt"},
			Cmd: `cat a.txt new.txt > out.txt; echo extra > "$GC_ARTIFACTS/e.txt"; echo "gh=$GH_TOKEN model=${CLAUDE_CODE_OAUTH_TOKEN:-none}"; echo "slot=$GC_JOB_SLOT mark=$(ls "$HOME/gc-jobs/active")"; exit 3`},
		slot:  2,
		patch: []byte(patch),
		grant: JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: "a", Kind: key.KindIssue, TaskID: "i1"}, GHToken: "ghtok", UID: os.Getuid(), GID: os.Getgid()},
		dir:   filepath.Join(workdir, ".macos-jobs", "0123456789abcdef"),
	}
	jr.job.ID = "0123456789abcdef"
	mkJobDir(t, workdir, jr.job.ID)
	var log strings.Builder
	code, err := runJobOnConn(context.Background(), localConn{home}, jr, &log)
	must(t, err)
	if code != 3 {
		t.Fatalf("exit %d, log:\n%s", code, log.String())
	}
	if !strings.Contains(log.String(), "gh=ghtok model=none") {
		t.Fatalf("token handling wrong, log:\n%s", log.String())
	}
	// The job has its number, and its mark is there only while it runs.
	if !strings.Contains(log.String(), "slot=2 mark=0123456789abcdef\n") {
		t.Fatalf("no job number or no mark, log:\n%s", log.String())
	}
	noMarks := func() {
		t.Helper()
		if l, err := os.ReadDir(filepath.Join(home, "gc-jobs", "active")); err != nil || len(l) != 0 {
			t.Fatalf("marks after the job: %v %v", l, err)
		}
	}
	noMarks()
	b, err := os.ReadFile(filepath.Join(jr.dir, "artifacts", "files", "out.txt"))
	must(t, err)
	if string(b) != "two\nnew\n" {
		t.Fatalf("patch not applied: out.txt=%q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(jr.dir, "artifacts", "extra", "e.txt")); string(b) != "extra\n" {
		t.Fatalf("GC_ARTIFACTS not copied: %q", b)
	}

	// The same issue folder is reused; new files from the last patch are gone
	// before the next patch, so a patch that does not apply fails with 91.
	jr.job.ID = "1123456789abcdef"
	jr.dir = filepath.Join(workdir, ".macos-jobs", jr.job.ID)
	mkJobDir(t, workdir, jr.job.ID)
	jr.patch = []byte("diff --git a/zz b/zz\n--- a/zz\n+++ b/zz\n@@ -1 +1 @@\n-no\n+yes\n")
	jr.spec.Cmd = "true"
	log.Reset()
	code, err = runJobOnConn(context.Background(), localConn{home}, jr, &log)
	must(t, err)
	if code != 91 || !strings.Contains(log.String(), "the patch does not apply") {
		t.Fatalf("exit %d, log:\n%s", code, log.String())
	}
	noMarks()
}

// blockExec is a JobExec that waits until the test frees the job.
type blockExec struct {
	mu      sync.Mutex
	release map[string]chan int
	started chan string
}

func newBlockExec() *blockExec {
	return &blockExec{release: map[string]chan int{}, started: make(chan string, 16)}
}

func (b *blockExec) ch(id string) chan int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.release[id] == nil {
		b.release[id] = make(chan int, 1)
	}
	return b.release[id]
}

func (b *blockExec) exec(ctx context.Context, _ *TartManager, jr *jobRun, logw *os.File) (int, error) {
	b.started <- jr.job.ID
	select {
	case c := <-b.ch(jr.job.ID):
		_, _ = logw.WriteString("ran\n")
		return c, nil
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

func waitStarted(t *testing.T, b *blockExec) string {
	t.Helper()
	select {
	case id := <-b.started:
		return id
	case <-time.After(3 * time.Second):
		t.Fatal("no job started")
		return ""
	}
}

func jobFixture(t *testing.T) (*JobService, *blockExec, string, func(issue string) JobGrant) {
	t.Helper()
	p, _, _ := newTwoHostPool(t)
	be := newBlockExec()
	s := &JobService{Pool: p, Exec: be.exec, Tick: 5 * time.Millisecond}
	// The workdir first: cleanups run last-in first-out, so the service
	// stops (and its jobs end) before the folder is deleted.
	wd := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; s.Drain() })
	grant := func(issue string) JobGrant {
		return JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: issue},
			Workdir: wd, GHToken: "g", UID: os.Getuid(), GID: os.Getgid()}
	}
	return s, be, wd, grant
}

var testSpec = JobSpec{Repo: "own/rep", Base: strings.Repeat("a", 40), Cmd: "xcodebuild test"}

func readResult(t *testing.T, wd, id string) Job {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(wd, ".macos-jobs", id, "result.json"))
	must(t, err)
	var j Job
	must(t, json.Unmarshal(b, &j))
	return j
}

func TestJobQueueOrderLimitsAndTokens(t *testing.T) {
	s, be, wd, grant := jobFixture(t)
	s.PerKey = 3
	tok := s.Grant(grant("i1"))
	j1, err := s.Submit(tok, specCmd("job 1"), nil)
	must(t, err)
	j2, err := s.Submit(tok, specCmd("job 2"), nil)
	must(t, err)
	j3, err := s.Submit(tok, specCmd("job 3"), nil)
	must(t, err)
	_, err = s.Submit(tok, specCmd("job 4"), nil)
	var je *JobError
	if !errors.As(err, &je) || je.Status != 429 {
		t.Fatalf("4th job: want 429, got %v", err)
	}
	// Two hosts: j1 and j2 run, j3 waits as number 1.
	got := map[string]bool{waitStarted(t, be): true, waitStarted(t, be): true}
	if !got[j1.ID] || !got[j2.ID] {
		t.Fatalf("started %v, want j1 and j2", got)
	}
	v, err := s.Wait(context.Background(), tok, j3.ID, 0)
	must(t, err)
	if v.State != JobQueued || v.Position != 1 {
		t.Fatalf("j3: %+v", v)
	}
	// Wait with max returns the current state.
	v, err = s.Wait(context.Background(), tok, j1.ID, 20*time.Millisecond)
	must(t, err)
	if v.State != JobRunning || v.Host == "" {
		t.Fatalf("j1 while running: %+v", v)
	}
	be.ch(j1.ID) <- 0
	if id := waitStarted(t, be); id != j3.ID {
		t.Fatalf("next started %s, want j3", id)
	}
	v, err = s.Wait(context.Background(), tok, j1.ID, time.Second)
	must(t, err)
	if v.State != JobPassed || v.ExitCode == nil || *v.ExitCode != 0 {
		t.Fatalf("j1 end: %+v", v)
	}
	if r := readResult(t, wd, j1.ID); r.State != JobPassed {
		t.Fatalf("result.json: %+v", r)
	}
	if b, _ := os.ReadFile(filepath.Join(wd, ".macos-jobs", j1.ID, "log.txt")); string(b) != "ran\n" {
		t.Fatalf("log.txt %q", b)
	}

	// The session ends: the token stops working, the running jobs still end.
	s.Revoke(tok)
	if _, err := s.Submit(tok, specCmd("job 5"), nil); !errors.As(err, &je) || je.Status != 401 {
		t.Fatalf("submit after revoke: %v", err)
	}
	if _, err := s.Wait(context.Background(), tok, j2.ID, 0); !errors.As(err, &je) || je.Status != 401 {
		t.Fatalf("wait after revoke: %v", err)
	}
	be.ch(j2.ID) <- 2
	deadline := time.Now().Add(3 * time.Second)
	for readResult(t, wd, j2.ID).State != JobFailed {
		if time.Now().After(deadline) {
			t.Fatalf("j2 result not written: %+v", readResult(t, wd, j2.ID))
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The next session of the same issue sees the earlier jobs.
	tok2 := s.Grant(grant("i1"))
	v, err = s.Wait(context.Background(), tok2, j2.ID, 0)
	must(t, err)
	if v.ExitCode == nil || *v.ExitCode != 2 {
		t.Fatalf("j2 from the next session: %+v", v)
	}
	// Another issue cannot see them.
	tokOther := s.Grant(grant("i9"))
	if _, err := s.Wait(context.Background(), tokOther, j2.ID, 0); !errors.As(err, &je) || je.Status != 404 {
		t.Fatalf("other issue: %v", err)
	}
	be.ch(j3.ID) <- 0
}

// oneMacFixture is jobFixture with one Mac that permits n jobs in a build VM.
func oneMacFixture(t *testing.T, n int) (*JobService, *blockExec, func(agent, issue string) string) {
	t.Helper()
	s, be, wd, _ := jobFixture(t)
	s.mu.Lock()
	s.Pool.Hosts = s.Pool.Hosts[:1]
	s.Pool.Hosts[0].Jobs = n
	s.mu.Unlock()
	return s, be, func(agent, issue string) string {
		return s.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: agent, Kind: key.KindIssue, TaskID: issue},
			Workdir: wd, GHToken: "g", UID: os.Getuid(), GID: os.Getgid()})
	}
}

func jobSlot(s *JobService, id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.jobs[id].slot
}

// queuedAt fails the test if the job does not wait at position pos.
func queuedAt(t *testing.T, s *JobService, tok, id string, pos int) {
	t.Helper()
	time.Sleep(60 * time.Millisecond) // more than 10 steps of the dispatcher
	v, err := s.Wait(context.Background(), tok, id, 0)
	must(t, err)
	if v.State != JobQueued || v.Position != pos {
		t.Fatalf("want the job queued at %d, got %+v", pos, v)
	}
}

// The jobs of different issues run at the same time in the build VM, up to
// the limit of the Mac. Two jobs of the same issue do not: they use the same
// work folder.
func TestJobsOfDifferentIssuesRunTogether(t *testing.T) {
	s, be, grant := oneMacFixture(t, 2)
	i1, i2, i3 := grant("a1", "i1"), grant("a1", "i2"), grant("a1", "i3")
	a, err := s.Submit(i1, testSpec, nil)
	must(t, err)
	if id := waitStarted(t, be); id != a.ID {
		t.Fatal("job A did not start")
	}
	b, err := s.Submit(i2, testSpec, nil)
	must(t, err)
	if id := waitStarted(t, be); id != b.ID {
		t.Fatal("job B of a different issue did not start in the same VM")
	}
	if x, y := jobSlot(s, a.ID), jobSlot(s, b.ID); x != 1 || y != 2 {
		t.Fatalf("job numbers %d and %d, want 1 and 2", x, y)
	}
	c, err := s.Submit(i1, testSpec, nil) // the issue of A
	must(t, err)
	d, err := s.Submit(i3, testSpec, nil) // a third job: over the limit
	must(t, err)
	// The issue i3 had no job yet, so its turn is before the turn of i1.
	queuedAt(t, s, i3, d.ID, 1)
	queuedAt(t, s, i1, c.ID, 2)
	// A ends: D gets the place and the number of A. C waits for B (the limit).
	be.ch(a.ID) <- 0
	if id := waitStarted(t, be); id != d.ID {
		t.Fatal("job D did not start after job A")
	}
	if n := jobSlot(s, d.ID); n != 1 {
		t.Fatalf("job D has the number %d, want 1", n)
	}
	queuedAt(t, s, i1, c.ID, 1)
	be.ch(b.ID) <- 0
	if id := waitStarted(t, be); id != c.ID {
		t.Fatal("job C did not start after job B")
	}
	if n := jobSlot(s, c.ID); n != 2 {
		t.Fatalf("job C has the number %d, want 2", n)
	}
	be.ch(c.ID) <- 0
	be.ch(d.ID) <- 0
}

func specCmd(cmd string) JobSpec {
	sp := testSpec
	sp.Cmd = cmd
	return sp
}

// A new job of an issue with the same repository and command takes the place
// of its job that still waits: the result of the older job has no more use.
func TestANewJobReplacesTheSameJobThatWaits(t *testing.T) {
	s, be, grant := oneMacFixture(t, 1)
	s.PerKey = 3
	i1, i2 := grant("a1", "i1"), grant("a1", "i2")
	a, err := s.Submit(i1, testSpec, nil)
	must(t, err)
	waitStarted(t, be)
	other, err := s.Submit(i2, testSpec, nil) // a different issue, in front of b
	must(t, err)
	b, err := s.Submit(i1, testSpec, nil)
	must(t, err)
	d, err := s.Submit(i1, specCmd("a different command"), nil)
	must(t, err)
	// The issue i1 has 3 jobs, its limit. The same job again is not one more job.
	c, err := s.Submit(i1, testSpec, nil)
	must(t, err)
	v, err := s.Wait(context.Background(), i1, b.ID, 0)
	must(t, err)
	if v.State != JobCancelled || !strings.Contains(v.Error, "replaced by job "+c.ID) {
		t.Fatalf("the older job: %+v", v)
	}
	// The new job has the place of the older job in the queue.
	for id, want := range map[string]int{other.ID: 1, c.ID: 2, d.ID: 3} {
		tok := i1
		if id == other.ID {
			tok = i2
		}
		v, err := s.Wait(context.Background(), tok, id, 0)
		must(t, err)
		if v.State != JobQueued || v.Position != want {
			t.Fatalf("job %s: want the position %d, got %+v", id, want, v)
		}
	}
	// A job that runs is not replaced, and the limit of the issue stays.
	if v, _ := s.Wait(context.Background(), i1, a.ID, 0); v.State != JobRunning {
		t.Fatalf("the job that runs: %+v", v)
	}
	var je *JobError
	if _, err := s.Submit(i1, specCmd("one more command"), nil); !errors.As(err, &je) || je.Status != 429 {
		t.Fatalf("a 4th job of the issue: want 429, got %v", err)
	}
	be.ch(a.ID) <- 0
}

// The issues get the Mac in turn: an issue with many jobs in the queue does
// not keep the Mac while a different issue waits.
func TestIssuesGetTheMacInTurn(t *testing.T) {
	s, be, grant := oneMacFixture(t, 1)
	i1, i2 := grant("a1", "i1"), grant("a1", "i2")
	a, err := s.Submit(i1, specCmd("1"), nil)
	must(t, err)
	waitStarted(t, be)
	b, err := s.Submit(i1, specCmd("2"), nil)
	must(t, err)
	c, err := s.Submit(i1, specCmd("3"), nil)
	must(t, err)
	d, err := s.Submit(i2, specCmd("1"), nil)
	must(t, err)
	e, err := s.Submit(i2, specCmd("2"), nil)
	must(t, err)
	// i2 had no job yet, so it is first. Then i1 and i2 in turn.
	want := []Job{d, b, e, c}
	for n, j := range want {
		tok := i1
		if j.ID == d.ID || j.ID == e.ID {
			tok = i2
		}
		queuedAt(t, s, tok, j.ID, n+1)
	}
	prev := a
	for n, j := range want {
		be.ch(prev.ID) <- 0
		if id := waitStarted(t, be); id != j.ID {
			t.Fatalf("start number %d was not the job of the turn", n+2)
		}
		prev = j
	}
	be.ch(prev.ID) <- 0
}

// A Mac has one build VM for all agents and workspaces: a job of a different
// agent joins it as a job of the same agent does.
func TestJobsOfDifferentAgentsShareTheVM(t *testing.T) {
	s, be, grant := oneMacFixture(t, 2)
	a, err := s.Submit(grant("a1", "i1"), testSpec, nil)
	must(t, err)
	waitStarted(t, be)
	b, err := s.Submit(grant("a2", "i5"), testSpec, nil)
	must(t, err)
	if id := waitStarted(t, be); id != b.ID {
		t.Fatal("the job of the other agent did not start in the same VM")
	}
	if x, y := jobSlot(s, a.ID), jobSlot(s, b.ID); x != 1 || y != 2 {
		t.Fatalf("job numbers %d and %d, want 1 and 2", x, y)
	}
	be.ch(a.ID) <- 0
	be.ch(b.ID) <- 0
}

func TestJobCancel(t *testing.T) {
	s, be, _, grant := jobFixture(t)
	tok := s.Grant(grant("i1"))
	tokB := s.Grant(grant("i2"))
	j1, _ := s.Submit(tok, specCmd("job 1"), nil)
	j2, _ := s.Submit(tokB, specCmd("job 2"), nil)
	waitStarted(t, be)
	waitStarted(t, be)
	j3, err := s.Submit(tok, specCmd("job 3"), nil)
	must(t, err)
	v, err := s.Cancel(tok, j3.ID)
	must(t, err)
	if v.State != JobCancelled {
		t.Fatalf("queued cancel: %+v", v)
	}
	_, err = s.Cancel(tok, j1.ID)
	must(t, err)
	v, err = s.Wait(context.Background(), tok, j1.ID, 2*time.Second)
	must(t, err)
	if v.State != JobCancelled {
		t.Fatalf("running cancel: %+v", v)
	}
	be.ch(j2.ID) <- 0
}

func TestCheckSpec(t *testing.T) {
	for _, a := range []string{"../x", "/etc/passwd", "a/../../b", "..", ""} {
		sp := testSpec
		sp.Artifacts = []string{a}
		if checkSpec(&sp) == nil {
			t.Errorf("artifact %q: want error", a)
		}
	}
	for _, r := range []string{"own", "own/rep/x", "../rep", "own/re p"} {
		sp := testSpec
		sp.Repo = r
		if checkSpec(&sp) == nil {
			t.Errorf("repo %q: want error", r)
		}
	}
	sp := testSpec
	sp.TimeoutS = int((5 * time.Hour) / time.Second)
	if checkSpec(&sp) == nil {
		t.Error("5 h timeout: want error")
	}
	sp = testSpec
	must(t, checkSpec(&sp))
	if sp.TimeoutS != 3600 {
		t.Errorf("default timeout %d", sp.TimeoutS)
	}
}

func TestMakeJobDirRefusesSymlink(t *testing.T) {
	wd, other := t.TempDir(), t.TempDir()
	must(t, os.Symlink(other, filepath.Join(wd, ".macos-jobs")))
	if err := makeJobDir(rootOf(t, wd), "0123456789abcdef", os.Getuid(), os.Getgid()); err == nil {
		t.Fatal("symlinked .macos-jobs must be refused")
	}
}

func TestJobScriptHasNoModelToken(t *testing.T) {
	s := jobScript(testSpec, "0123456789abcdef", "i1", 1)
	if !strings.Contains(s, "unset CLAUDE_CODE_OAUTH_TOKEN") || !strings.Contains(s, "git apply --binary") ||
		!strings.Contains(s, `{ wait "$pid"; rc=$?; } 2>/dev/null`) || !strings.Contains(s, "</dev/null 2>&1 8<&- 9<&- &") {
		t.Fatalf("script:\n%s", s)
	}
}

// A job that puts the Simulator devices on a RAM disk (as the CI recipe does)
// leaves a dangling link when the build VM stops. The next job must find a
// usable devices folder.
// A job starts with no Simulator of an earlier job, when no other job runs in
// the VM. A Simulator that stays on uses processes of the VM.
func TestVMSimClean(t *testing.T) {
	run := func(t *testing.T, otherJob bool) (out, calls string) {
		t.Helper()
		home, bin := t.TempDir(), t.TempDir()
		jdir := filepath.Join(home, "gc-jobs")
		must(t, os.MkdirAll(filepath.Join(jdir, "active"), 0o755))
		must(t, os.WriteFile(filepath.Join(jdir, "active", "thisjob"), []byte("1\n\n/w\n"), 0o644))
		if otherJob {
			must(t, os.WriteFile(filepath.Join(jdir, "active", "otherjob"), []byte(fmt.Sprintf("%d\n\n/w2\n", os.Getpid())), 0o644))
		}
		log := filepath.Join(bin, "calls")
		fake := "#!/bin/sh\necho \"$*\" >> " + log + "\nif [ \"$*\" = \"simctl list devices\" ]; then echo '    phone (A-1) (Booted)'; echo '    pad (A-2) (Shutdown)'; echo '    tv (A-3) (Booted)'; fi\n"
		must(t, os.WriteFile(filepath.Join(bin, "xcrun"), []byte(fake), 0o755))
		cmd := exec.Command("bash", "-c", vmSimClean)
		cmd.Env = []string{"HOME=" + home, "J=" + jdir, "ID=thisjob", "BOOT=", "PATH=" + bin + ":" + os.Getenv("PATH")}
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("vmSimClean: %v\n%s", err, b)
		}
		c, _ := os.ReadFile(log)
		return string(b), string(c)
	}
	out, calls := run(t, false)
	if !strings.Contains(calls, "simctl shutdown all\n") || !strings.Contains(out, "stopped 2 Simulator(s) of earlier jobs") {
		t.Fatalf("no clean-up.\nout: %s\ncalls: %s", out, calls)
	}
	if !strings.Contains(out, "processes in use") {
		t.Fatalf("no process count: %s", out)
	}
	out, calls = run(t, true)
	if strings.Contains(calls, "shutdown") {
		t.Fatalf("the Simulators of a job that runs were stopped.\nout: %s\ncalls: %s", out, calls)
	}
}

func TestSimDevicesRepair(t *testing.T) {
	run := func(t *testing.T, home string) string {
		t.Helper()
		cmd := exec.Command("bash", "-c", simDevicesRepair)
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("repair: %v\n%s", err, out)
		}
		return string(out)
	}
	devs := func(home string) string {
		return filepath.Join(home, "Library", "Developer", "CoreSimulator", "Devices")
	}

	t.Run("dangling link with a saved folder", func(t *testing.T) {
		home := t.TempDir()
		d := devs(home)
		must(t, os.MkdirAll(d+".image", 0o755))
		must(t, os.WriteFile(filepath.Join(d+".image", "device_set.plist"), []byte("x"), 0o644))
		must(t, os.Symlink("/Volumes/SimRAM-not-there", d))
		out := run(t, home)
		st, err := os.Lstat(d)
		if err != nil || !st.IsDir() {
			t.Fatalf("Devices is not a folder: %v %v", st, err)
		}
		if _, err := os.Stat(filepath.Join(d, "device_set.plist")); err != nil {
			t.Fatalf("saved devices not restored: %v", err)
		}
		if !strings.Contains(out, "dangling Simulator devices link") {
			t.Fatalf("no log line: %q", out)
		}
	})
	t.Run("dangling link with no saved folder", func(t *testing.T) {
		home := t.TempDir()
		d := devs(home)
		must(t, os.MkdirAll(filepath.Dir(d), 0o755))
		must(t, os.Symlink("/Volumes/SimRAM-not-there", d))
		run(t, home)
		if _, err := os.Lstat(d); !os.IsNotExist(err) {
			t.Fatalf("the dangling link stays: %v", err)
		}
	})
	t.Run("a real folder is not changed", func(t *testing.T) {
		home := t.TempDir()
		d := devs(home)
		must(t, os.MkdirAll(d, 0o755))
		must(t, os.WriteFile(filepath.Join(d, "keep"), []byte("x"), 0o644))
		if out := run(t, home); out != "" {
			t.Fatalf("output %q", out)
		}
		if _, err := os.Stat(filepath.Join(d, "keep")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a link to a folder that is there is not changed", func(t *testing.T) {
		home, ram := t.TempDir(), t.TempDir()
		d := devs(home)
		must(t, os.MkdirAll(filepath.Dir(d), 0o755))
		must(t, os.Symlink(ram, d))
		run(t, home)
		if st, err := os.Lstat(d); err != nil || st.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("live link changed: %v %v", st, err)
		}
	})
	if !strings.Contains(jobScript(testSpec, "0123456789abcdef", "i1", 1), simDevicesRepair) {
		t.Fatal("the job script does not have the repair step")
	}
	if !strings.Contains(jobScript(testSpec, "0123456789abcdef", "i1", 1), vmSimClean) {
		t.Fatal("the job script does not stop the Simulators of earlier jobs")
	}
	if !strings.Contains(jobScript(testSpec, "0123456789abcdef", "i1", 1), vmDiskGuard) {
		t.Fatal("the job script does not have the disk watermark guard")
	}
}

// The data of the Simulators is the biggest part of a build VM disk. With low
// disk space the guard erases it before it deletes a work folder, but not
// when a different job runs in the VM. The rescue does the same before the
// patch goes to the VM, and it does not read the patch.
func TestLowDiskErasesTheSimulators(t *testing.T) {
	setup := func(t *testing.T, otherJob bool) (env []string, calls func() string) {
		t.Helper()
		home, bin := t.TempDir(), t.TempDir()
		jdir := filepath.Join(home, "gc-jobs")
		must(t, os.MkdirAll(filepath.Join(jdir, "active"), 0o755))
		must(t, os.MkdirAll(filepath.Join(jdir, "work", "org__repo", "issue-old"), 0o755))
		if otherJob {
			must(t, os.WriteFile(filepath.Join(jdir, "active", "otherjob"), []byte(fmt.Sprintf("%d\n\n/w2\n", os.Getpid())), 0o644))
		}
		log := filepath.Join(bin, "calls")
		must(t, os.WriteFile(filepath.Join(bin, "xcrun"), []byte("#!/bin/sh\ncat >/dev/null\necho \"$*\" >> "+log+"\n"), 0o755))
		env = append(os.Environ(), "HOME="+home, "J="+jdir, "ID=thisjob", "BOOT=", "U="+filepath.Join(jdir, "work", "org__repo", "issue-cur"),
			"OUT="+filepath.Join(jdir, "out", "thisjob"), "PATH="+bin+":"+os.Getenv("PATH"), "GC_VM_ERASE_WAIT_S=0")
		return env, func() string { b, _ := os.ReadFile(log); return string(b) }
	}
	run := func(t *testing.T, script, stdin string, env []string) string {
		t.Helper()
		cmd := exec.Command("bash", "-c", script)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(stdin)
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
		return string(b)
	}
	const erase = "simctl shutdown all\nsimctl erase all\n"

	t.Run("the guard erases the Simulators", func(t *testing.T) {
		env, calls := setup(t, false)
		out := run(t, vmDiskGuard, "", append(env, "GC_VM_MIN_FREE_KB=999999999999"))
		if !strings.Contains(calls(), erase) || !strings.Contains(out, "erased the content of all Simulators") {
			t.Fatalf("no erase.\nout: %s\ncalls: %s", out, calls())
		}
	})
	// macOS gives the space back some time after the erase. The guard waits
	// for it, and then it does not delete a work folder.
	t.Run("the guard waits for the space and keeps the work folders", func(t *testing.T) {
		env, calls := setup(t, false)
		bin := t.TempDir()
		count := filepath.Join(bin, "count")
		// df shows low space two times, then enough space.
		df := "#!/bin/sh\nn=0\n[ -f " + count + " ] && n=$(cat " + count + ")\nn=$((n+1))\necho $n > " + count + "\necho 'Filesystem 1024-blocks Used Available Capacity Mounted on'\nif [ $n -le 2 ]; then echo '/dev/disk1 100 90 1000 90% /'; else echo '/dev/disk1 100 10 99999999 10% /'; fi\n"
		must(t, os.WriteFile(filepath.Join(bin, "df"), []byte(df), 0o755))
		var home, path string
		for _, e := range env {
			if strings.HasPrefix(e, "HOME=") {
				home = strings.TrimPrefix(e, "HOME=")
			}
			if strings.HasPrefix(e, "PATH=") {
				path = strings.TrimPrefix(e, "PATH=")
			}
		}
		out := run(t, vmDiskGuard, "", append(env, "GC_VM_MIN_FREE_KB=15728640", "GC_VM_ERASE_WAIT_S=20", "PATH="+bin+":"+path))
		if !strings.Contains(calls(), erase) {
			t.Fatalf("no erase.\nout: %s", out)
		}
		if _, err := os.Stat(filepath.Join(home, "gc-jobs", "work", "org__repo", "issue-old")); err != nil {
			t.Fatalf("the work folder of a different issue must stay: %v\nout: %s", err, out)
		}
	})
	t.Run("the guard does not erase with enough disk space", func(t *testing.T) {
		env, calls := setup(t, false)
		if out := run(t, vmDiskGuard, "", append(env, "GC_VM_MIN_FREE_KB=1")); out != "" || calls() != "" {
			t.Fatalf("out: %s\ncalls: %s", out, calls())
		}
	})
	t.Run("the guard does not erase when a different job runs", func(t *testing.T) {
		env, calls := setup(t, true)
		out := run(t, vmDiskGuard, "", append(env, "GC_VM_MIN_FREE_KB=999999999999"))
		if strings.Contains(calls(), "erase") || strings.Contains(calls(), "shutdown") {
			t.Fatalf("erase with a different job in the VM.\nout: %s\ncalls: %s", out, calls())
		}
	})
	t.Run("the rescue erases and keeps the patch", func(t *testing.T) {
		env, calls := setup(t, false)
		out := run(t, vmDiskRescue("thisjob")+"\ncat", "PATCH", append(env, "GC_VM_RESCUE_KB=999999999999"))
		if !strings.Contains(calls(), erase) || !strings.HasSuffix(out, "PATCH") {
			t.Fatalf("out: %s\ncalls: %s", out, calls())
		}
	})
	t.Run("the rescue does nothing with enough disk space", func(t *testing.T) {
		env, calls := setup(t, false)
		if out := run(t, vmDiskRescue("thisjob")+"\ncat", "PATCH", append(env, "GC_VM_RESCUE_KB=1")); out != "PATCH" || calls() != "" {
			t.Fatalf("out: %s\ncalls: %s", out, calls())
		}
	})
}

func TestVMDiskGuard(t *testing.T) {
	setup := func(t *testing.T) (home, jdir, wOld, wMid, wCur, outOld, outCur string) {
		t.Helper()
		home = t.TempDir()
		jdir = filepath.Join(home, "gc-jobs")
		wOld = filepath.Join(jdir, "work", "org__repo", "issue-old")
		wMid = filepath.Join(jdir, "work", "org__repo", "issue-mid")
		wCur = filepath.Join(jdir, "work", "org__repo", "issue-cur")
		outOld = filepath.Join(jdir, "out", "oldjob")
		outCur = filepath.Join(jdir, "out", "curjob")
		for _, p := range []string{wOld, wMid, wCur, outOld, outCur} {
			must(t, os.MkdirAll(p, 0o755))
		}
		now := time.Now()
		must(t, os.Chtimes(wOld, now.Add(-3*time.Hour), now.Add(-3*time.Hour)))
		must(t, os.Chtimes(wMid, now.Add(-2*time.Hour), now.Add(-2*time.Hour)))
		must(t, os.Chtimes(wCur, now, now))
		return
	}
	runGuard := func(t *testing.T, home, jdir, wCur, outCur string, extraEnv ...string) string {
		t.Helper()
		cmd := exec.Command("bash", "-c", vmDiskGuard)
		cmd.Env = append(os.Environ(), "HOME="+home, "J="+jdir, "U="+wCur, "OUT="+outCur)
		cmd.Env = append(cmd.Env, extraEnv...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("vmDiskGuard: %v\n%s", err, out)
		}
		return string(out)
	}

	t.Run("above watermark leaves everything warm", func(t *testing.T) {
		home, jdir, wOld, wMid, wCur, outOld, outCur := setup(t)
		out := runGuard(t, home, jdir, wCur, outCur, "GC_VM_MIN_FREE_KB=1")
		if out != "" {
			t.Fatalf("unexpected output: %q", out)
		}
		for _, p := range []string{wOld, wMid, wCur, outOld, outCur} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("expected %s to stay: %v", p, err)
			}
		}
	})

	t.Run("below watermark prunes old workdirs oldest-first and keeps active", func(t *testing.T) {
		home, jdir, wOld, wMid, wCur, outOld, outCur := setup(t)
		out := runGuard(t, home, jdir, wCur, outCur, "GC_VM_MIN_FREE_KB=999999999999")
		if _, err := os.Stat(wOld); !os.IsNotExist(err) {
			t.Fatalf("wOld should be pruned")
		}
		if _, err := os.Stat(wMid); !os.IsNotExist(err) {
			t.Fatalf("wMid should be pruned")
		}
		if _, err := os.Stat(outOld); !os.IsNotExist(err) {
			t.Fatalf("outOld should be pruned")
		}
		if _, err := os.Stat(wCur); err != nil {
			t.Fatalf("wCur must not be pruned: %v", err)
		}
		if _, err := os.Stat(outCur); err != nil {
			t.Fatalf("outCur must not be pruned: %v", err)
		}
		iOld, iMid := strings.Index(out, "issue-old"), strings.Index(out, "issue-mid")
		if iOld < 0 || iMid < 0 || iOld > iMid {
			t.Fatalf("expected issue-old pruned before issue-mid; output:\n%s", out)
		}
	})

	// Two jobs of one agent can run in the VM at the same time. The guard of
	// one job must not delete the folders of the other job.
	t.Run("below watermark keeps the folders of a job that runs now", func(t *testing.T) {
		home, jdir, wOld, wMid, wCur, outOld, outCur := setup(t)
		active := filepath.Join(jdir, "active")
		must(t, os.MkdirAll(active, 0o755))
		// "oldjob" runs now in issue-old (this test process stands in for its script).
		must(t, os.WriteFile(filepath.Join(active, "oldjob"), []byte(fmt.Sprintf("%d\n\n%s\n", os.Getpid(), wOld)), 0o644))
		// "deadjob" has a mark, but its script does not run: issue-mid is not kept.
		dead := exec.Command("true")
		must(t, dead.Run())
		must(t, os.WriteFile(filepath.Join(active, "deadjob"), []byte(fmt.Sprintf("%d\n\n%s\n", dead.Process.Pid, wMid)), 0o644))
		out := runGuard(t, home, jdir, wCur, outCur, "GC_VM_MIN_FREE_KB=999999999999")
		for _, p := range []string{wOld, outOld, wCur, outCur, filepath.Join(active, "oldjob")} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("%s must stay: %v\n%s", p, err, out)
			}
		}
		for _, p := range []string{wMid, filepath.Join(active, "deadjob")} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Fatalf("%s must go\n%s", p, out)
			}
		}
	})

	t.Run("stops pruning once free space recovers", func(t *testing.T) {
		home, jdir, wOld, wMid, wCur, _, outCur := setup(t)
		fakeBin := t.TempDir()
		countFile := filepath.Join(fakeBin, "count")
		dfScript := "#!/bin/sh\nn=0\n[ -f " + countFile + " ] && n=$(cat " + countFile + ")\nn=$((n+1))\necho $n > " + countFile + "\necho 'Filesystem 1024-blocks Used Available Capacity Mounted on'\nif [ $n -le 2 ]; then echo '/dev/disk1 100 90 1000 90% /'; else echo '/dev/disk1 100 10 99999999 10% /'; fi\n"
		must(t, os.WriteFile(filepath.Join(fakeBin, "df"), []byte(dfScript), 0o755))
		out := runGuard(t, home, jdir, wCur, outCur, "GC_VM_MIN_FREE_KB=15728640", "PATH="+fakeBin+":"+os.Getenv("PATH"))
		if _, err := os.Stat(wOld); !os.IsNotExist(err) {
			t.Fatalf("wOld should be pruned; out:\n%s", out)
		}
		if _, err := os.Stat(wMid); err != nil {
			t.Fatalf("wMid should stay once disk recovered: %v; out:\n%s", err, out)
		}
		if _, err := os.Stat(wCur); err != nil {
			t.Fatalf("wCur must stay: %v", err)
		}
	})
}

func TestJobDefaultPerKeyLimitIsSix(t *testing.T) {
	s, be, _, grant := jobFixture(t)
	if DefaultJobPerKey != 6 {
		t.Fatalf("DefaultJobPerKey=%d, want 6", DefaultJobPerKey)
	}
	tok := s.Grant(grant("i1"))
	ids := make([]string, 0, 6)
	for i := range 6 {
		j, err := s.Submit(tok, specCmd(fmt.Sprint("job ", i)), nil)
		if err != nil {
			t.Fatalf("job %d: %v", i+1, err)
		}
		ids = append(ids, j.ID)
	}
	_, err := s.Submit(tok, testSpec, nil)
	var je *JobError
	if !errors.As(err, &je) || je.Status != 429 {
		t.Fatalf("7th job: want 429, got %v", err)
	}
	// Cancel queued jobs and release the running ones so cleanup finishes cleanly.
	for _, id := range ids {
		_, _ = s.Cancel(tok, id)
	}
	for _, id := range ids {
		select {
		case be.ch(id) <- 0:
		default:
		}
	}
}

func TestJobOfARunWithNoWakeUp(t *testing.T) {
	s, _, wd, _ := jobFixture(t)
	s.Platforms = NewPlatforms(newFakeWaker())
	for _, c := range []struct {
		kind key.Kind
		wake bool
	}{{key.KindTask, false}, {key.KindChat, false}, {key.KindIssue, true}} {
		tok := s.Grant(JobGrant{
			Key:     key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: c.kind, TaskID: "p-" + string(c.kind)},
			Workdir: wd, GHToken: "g", UID: os.Getuid(), GID: os.Getgid(),
		})
		j, err := s.Submit(tok, specCmd("job 1"), nil)
		if err != nil {
			t.Fatalf("kind %q: %v", c.kind, err)
		}
		if j.Wake != c.wake {
			t.Fatalf("kind %q: wake %t, want %t", c.kind, j.Wake, c.wake)
		}
		// A run with no wake-up can read the state as often as it wants.
		var last error
		for range 50 {
			_, last = s.Status(tok, j.ID)
		}
		if (last == nil) == c.wake {
			t.Fatalf("kind %q: the last state read gave %v", c.kind, last)
		}
	}
}

type wakeCall struct {
	ws, issue, agent, instruction string
}

type fakeWaker struct {
	noPlatform
	mu      sync.Mutex
	calls   []wakeCall
	failN   int
	gotCall chan wakeCall
	replied func(ctx context.Context, ws, issue string, since time.Time) (bool, error)
}

func newFakeWaker() *fakeWaker {
	return &fakeWaker{gotCall: make(chan wakeCall, 16)}
}

func (*fakeWaker) Name() string { return key.PlatformMultica }

func (f *fakeWaker) Has(kind key.Kind, c adapter.Capability) bool {
	if kind != key.KindIssue {
		return false
	}
	if c == adapter.CapWake {
		return true
	}
	if c == adapter.CapHumanReply {
		f.mu.Lock()
		ok := f.replied != nil
		f.mu.Unlock()
		return ok
	}
	return false
}

func (*fakeWaker) On() bool { return true }

func (f *fakeWaker) PersonReplied(ctx context.Context, k key.Key, since time.Time) (bool, error) {
	f.mu.Lock()
	fn := f.replied
	f.mu.Unlock()
	if fn == nil {
		return false, errNoPlatform
	}
	return fn(ctx, k.Scope, k.TaskID, since)
}

func (f *fakeWaker) Wake(_ context.Context, k key.Key, e WakeEvent) error {
	f.mu.Lock()
	if f.failN > 0 {
		f.failN--
		f.mu.Unlock()
		return errors.New("temporary backend outage")
	}
	c := wakeCall{k.Scope, k.TaskID, k.Agent, e.Text}
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if e.Done != nil {
		e.Done()
	}
	f.gotCall <- c
	return nil
}

func (f *fakeWaker) waitWake(t *testing.T) wakeCall {
	t.Helper()
	select {
	case c := <-f.gotCall:
		return c
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WakeIssue")
		return wakeCall{}
	}
}

func (f *fakeWaker) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func TestJobConsolidatedWakeup(t *testing.T) {
	s, be, _, grant := jobFixture(t)
	fw := newFakeWaker()
	s.Platforms = NewPlatforms(fw)
	s.WakeBackoff = 5 * time.Millisecond
	tok := s.Grant(grant("is-42"))

	// Submit two jobs for the same issue; both run on the 2-host pool.
	j1, err := s.Submit(tok, specCmd("job 1"), nil)
	must(t, err)
	j2, err := s.Submit(tok, specCmd("job 2"), nil)
	must(t, err)
	waitStarted(t, be)
	waitStarted(t, be)

	// Finish j1 while j2 is still running: must NOT wake yet.
	be.ch(j1.ID) <- 0
	_, err = s.Wait(context.Background(), tok, j1.ID, 2*time.Second)
	must(t, err)
	time.Sleep(30 * time.Millisecond)
	if n := fw.count(); n != 0 {
		t.Fatalf("woke while j2 still active: %d call(s)", n)
	}

	// Finish j2 (failed exit 2): active hits 0 -> ONE consolidated wake for both jobs.
	be.ch(j2.ID) <- 2
	c := fw.waitWake(t)
	if c.ws != "w1" || c.issue != "is-42" || c.agent != "a1" {
		t.Fatalf("wake target %+v", c)
	}
	for _, want := range []string{j1.ID, j2.ID, JobPassed, JobFailed, "exit 0", "exit 2", "ran", j1.Dir, j2.Dir} {
		if !strings.Contains(c.instruction, want) {
			t.Fatalf("instruction missing %q:\n%s", want, c.instruction)
		}
	}
	time.Sleep(30 * time.Millisecond)
	if n := fw.count(); n != 1 {
		t.Fatalf("want 1 consolidated wake, got %d", n)
	}
}

func TestJobWakeupCancelEdgeCases(t *testing.T) {
	t.Run("only cancelled job does not wake", func(t *testing.T) {
		s, be, _, grant := jobFixture(t)
		fw := newFakeWaker()
		s.Platforms = NewPlatforms(fw)
		s.WakeBackoff = 5 * time.Millisecond
		tok := s.Grant(grant("is-cancel-only"))

		j1, err := s.Submit(tok, specCmd("job 1"), nil)
		must(t, err)
		waitStarted(t, be)
		_, err = s.Cancel(tok, j1.ID)
		must(t, err)
		_, err = s.Wait(context.Background(), tok, j1.ID, 2*time.Second)
		must(t, err)
		time.Sleep(30 * time.Millisecond)
		if n := fw.count(); n != 0 {
			t.Fatalf("cancelled-only job must not wake, got %d", n)
		}
	})

	t.Run("cancelling last active job flushes earlier finished job", func(t *testing.T) {
		s, be, _, grant := jobFixture(t)
		fw := newFakeWaker()
		s.Platforms = NewPlatforms(fw)
		s.WakeBackoff = 5 * time.Millisecond
		tok := s.Grant(grant("is-cancel-flush"))

		j1, err := s.Submit(tok, specCmd("job 2"), nil)
		must(t, err)
		j2, err := s.Submit(tok, specCmd("job 3"), nil)
		must(t, err)
		j3, err := s.Submit(tok, specCmd("job 4"), nil)
		must(t, err)
		waitStarted(t, be)
		waitStarted(t, be)

		// Finish j1 (passed) while j2 is running and j3 is queued.
		be.ch(j1.ID) <- 0
		_, err = s.Wait(context.Background(), tok, j1.ID, 2*time.Second)
		must(t, err)
		// j3 starts on the freed host; now cancel both j2 and j3.
		waitStarted(t, be)
		_, err = s.Cancel(tok, j2.ID)
		must(t, err)
		_, err = s.Cancel(tok, j3.ID)
		must(t, err)

		// Once both cancelled jobs end, active hits 0 -> wakes for j1 ONLY.
		c := fw.waitWake(t)
		if !strings.Contains(c.instruction, j1.ID) {
			t.Fatalf("instruction missing j1 %s:\n%s", j1.ID, c.instruction)
		}
		if strings.Contains(c.instruction, j2.ID) || strings.Contains(c.instruction, j3.ID) {
			t.Fatalf("instruction must not include cancelled jobs:\n%s", c.instruction)
		}
	})

	t.Run("cancelling last queued job flushes earlier finished job", func(t *testing.T) {
		s, be, _, grant := jobFixture(t)
		fw := newFakeWaker()
		s.Platforms = NewPlatforms(fw)
		s.WakeBackoff = 5 * time.Millisecond
		tok := s.Grant(grant("is-queued-flush"))
		tokOther := s.Grant(grant("is-blocker"))

		// Occupy both hosts: jb (other issue) and j1 (target issue).
		// The other issue starts first, then the target issue: the next turn
		// is that of the other issue (jb2 below).
		jb, err := s.Submit(tokOther, specCmd("job 5"), nil)
		must(t, err)
		waitStarted(t, be)
		j1, err := s.Submit(tok, specCmd("job 6"), nil)
		must(t, err)
		waitStarted(t, be)

		// Submit j2 for target issue; it stays queued while both hosts are busy.
		j2, err := s.Submit(tok, specCmd("job 7"), nil)
		must(t, err)
		// Occupy slot with another blocker? Instead, cancel j2 AFTER j1 finishes:
		// Wait — as soon as j1 finishes, j2 would start. To keep j2 queued, put a blocker ahead of j2!
		_ = j2
		// Cleanly test: cancel j2 while queued, then finish j1, OR put jb2 before j2.
		jb2, err := s.Submit(tokOther, specCmd("job 8"), nil)
		must(t, err)
		// Cancel j2 now so jb2 is first in queue, then submit j3 behind jb2.
		_, err = s.Cancel(tok, j2.ID)
		must(t, err)
		j3, err := s.Submit(tok, specCmd("job 9"), nil)
		must(t, err)

		// Finish j1 -> jb2 takes the freed host, j3 remains queued!
		be.ch(j1.ID) <- 0
		_, err = s.Wait(context.Background(), tok, j1.ID, 2*time.Second)
		must(t, err)
		waitStarted(t, be) // jb2 started

		// Still 1 active (queued j3) for target issue -> no wake yet.
		time.Sleep(30 * time.Millisecond)
		if n := fw.count(); n != 0 {
			t.Fatalf("woke while j3 still queued: %d", n)
		}
		// Cancel queued j3 synchronously -> drains active to 0 -> flushes j1!
		v, err := s.Cancel(tok, j3.ID)
		must(t, err)
		if v.State != JobCancelled {
			t.Fatalf("j3 state %s", v.State)
		}
		c := fw.waitWake(t)
		if c.issue != "is-queued-flush" || !strings.Contains(c.instruction, j1.ID) || strings.Contains(c.instruction, j3.ID) {
			t.Fatalf("unexpected wake %+v", c)
		}
		be.ch(jb.ID) <- 0
		be.ch(jb2.ID) <- 0
	})
}

func TestJobWakeupRetries(t *testing.T) {
	s, be, _, grant := jobFixture(t)
	fw := newFakeWaker()
	fw.failN = 2 // fail first 2 attempts, succeed on 3rd
	s.Platforms = NewPlatforms(fw)
	s.WakeBackoff = 5 * time.Millisecond
	tok := s.Grant(grant("is-retry"))

	j1, err := s.Submit(tok, specCmd("job 1"), nil)
	must(t, err)
	waitStarted(t, be)
	be.ch(j1.ID) <- 0
	c := fw.waitWake(t)
	if c.issue != "is-retry" || !strings.Contains(c.instruction, j1.ID) {
		t.Fatalf("wake after retries: %+v", c)
	}
}

func TestFormatWakeInstructionBoundsAndTail(t *testing.T) {
	wd := t.TempDir()
	var batch []pendingJob
	for i := range 6 {
		id := fmt.Sprintf("%016x", i+1)
		dir := filepath.Join(wd, jobsDirName, id)
		must(t, os.MkdirAll(dir, 0o755))
		var logBuf strings.Builder
		for line := 1; line <= 80; line++ {
			fmt.Fprintf(&logBuf, "job%d-line-%03d %s\n", i+1, line, strings.Repeat("é", 120))
		}
		must(t, os.WriteFile(filepath.Join(dir, "log.txt"), []byte(logBuf.String()), 0o644))
		ec := i % 2
		state := JobPassed
		if ec != 0 {
			state = JobFailed
		}
		now := time.Now().UTC()
		batch = append(batch, pendingJob{
			dir: dir,
			job: Job{
				ID: id, State: state, ExitCode: &ec, Host: "mini", Dir: dir,
				Started: now.Add(-45 * time.Second), Ended: now,
			},
		})
	}
	inst := formatWakeInstruction(key.Key{}, "", batch, nil)
	if len(inst) > maxWakeInstructionBytes {
		t.Fatalf("instruction %d bytes > limit %d", len(inst), maxWakeInstructionBytes)
	}
	if !utf8.ValidString(inst) {
		t.Fatal("instruction is not valid UTF-8")
	}
	for i, pj := range batch {
		if !strings.Contains(inst, pj.job.ID) || !strings.Contains(inst, pj.job.Dir) {
			t.Fatalf("missing summary for job %d", i+1)
		}
		if !strings.Contains(inst, fmt.Sprintf("job%d-line-080", i+1)) {
			t.Fatalf("missing final line of job %d:\n%s", i+1, inst)
		}
		if strings.Contains(inst, fmt.Sprintf("job%d-line-001", i+1)) {
			t.Fatalf("early line 001 of job %d should not appear", i+1)
		}
	}
}

// The Multica server refuses an instruction of more than 12000 bytes after
// strings.TrimSpace (HTTP 400). Job f4b7d5ad of 2026-12-10 had one log line of
// 9205 bytes with terminal colours, and its instruction was 12288 bytes.
func TestFormatWakeInstructionServerAccepts(t *testing.T) {
	const serverMax = 12000
	cases := []struct {
		name, log string
		want      []string // text that must stay
	}{
		{"long line with colours", "start\n" + strings.Repeat("\x1b[31merror:\x1b[0m missing glyph é ", 400) + "\nlast-line ok\n", []string{"error: missing glyph é", "last-line ok"}},
		{"many long lines", strings.Repeat(strings.Repeat("x", 500)+"\n", 60) + "last-line ok\n", []string{"last-line ok"}},
		{"NUL and control characters", "one\x00two\rthree\x07\x08\x7f\u0085\n\x1b]0;title\x07tab\there\x1b(B\nlast-line ok\x1b[K\n", []string{"onetwothree\ntab\there\nlast-line ok"}},
		{"bytes that are not UTF-8", "bad \xff\xfe bytes\nlast-line ok\n", []string{"bad  bytes", "last-line ok"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			must(t, os.WriteFile(filepath.Join(dir, "log.txt"), []byte(c.log), 0o644))
			ec := 1
			now := time.Now().UTC()
			inst := formatWakeInstruction(key.Key{}, "", []pendingJob{{dir: dir, job: Job{
				ID: "f4b7d5ad5642b11b00e471a076d19d9b", State: JobFailed, ExitCode: &ec, Host: "mini", Dir: dir,
				Error: "exit\x00 status \x1b[1m1", Started: now.Add(-108 * time.Second), Ended: now,
			}}}, nil)
			if n := len(strings.TrimSpace(inst)); n == 0 || n > serverMax {
				t.Fatalf("instruction is %d bytes, the server accepts 1 to %d", n, serverMax)
			}
			if !utf8.ValidString(inst) {
				t.Fatal("instruction is not valid UTF-8")
			}
			for _, r := range inst {
				if r != '\n' && r != '\t' && unicode.IsControl(r) {
					t.Fatalf("instruction has the control character %U", r)
				}
			}
			for _, w := range append(c.want, "exit status 1", dir) {
				if !strings.Contains(inst, w) {
					t.Fatalf("instruction does not have %q:\n%s", w, inst)
				}
			}
		})
	}
}

// A broker stop ends each job with a result: no result.json stays "queued"
// or "running".
func TestJobsEndWhenTheBrokerStops(t *testing.T) {
	p, _, _ := newTwoHostPool(t)
	be := newBlockExec()
	s := &JobService{Pool: p, Exec: be.exec, Tick: 5 * time.Millisecond}
	wd := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	tok := s.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindTask, TaskID: "t1"},
		Workdir: wd, GHToken: "g", UID: os.Getuid(), GID: os.Getgid()})
	run, err := s.Submit(tok, specCmd("job 1"), nil)
	must(t, err)
	waitStarted(t, be)
	_, err = s.Submit(tok, specCmd("job 2"), nil)
	must(t, err)
	waitStarted(t, be)
	// The two Macs are busy, so the third job waits in the queue.
	queued, err := s.Submit(tok, specCmd("job 3"), nil)
	must(t, err)
	cancel()
	<-done
	s.Stop(5 * time.Second)
	if j := readResult(t, wd, run.ID); j.State != JobFailed || j.Error != jobStopRunning {
		t.Fatalf("the job that ran: %+v", j)
	}
	if j := readResult(t, wd, queued.ID); j.State != JobFailed || j.Error != jobStopQueued {
		t.Fatalf("the job in the queue: %+v", j)
	}
}
