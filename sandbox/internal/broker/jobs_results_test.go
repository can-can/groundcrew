package broker

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// The results of a job go to its work folder, and the computer keeps no copy. These
// tests run the real commands in a folder that stands for the home of the computer.

const resultsID = "0123456789abcdef"

func outDir(home, id string) string { return filepath.Join(home, "gc-jobs", "out", id) }

func isThere(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// gone checks that the computer has no results and no run folder of the job.
func gone(t *testing.T, home, id string) {
	t.Helper()
	for _, d := range []string{"out", "run"} {
		if p := filepath.Join(home, "gc-jobs", d, id); isThere(p) {
			t.Errorf("%s stays on the computer", p)
		}
	}
}

// result gives the text of a file that the job wrote to $GC_ARTIFACTS, from the work folder.
func result(t *testing.T, jr *jobRun, name string) string {
	t.Helper()
	return fileText(t, filepath.Join(jr.dir, "artifacts", "extra", name))
}

// mkResultsJob makes a job with no repository. Its tests need no shared "GitHub", so they
// can run at the same time.
type mkResultsJob func(id, issue, cmd string) *jobRun

func resultsFixture(t *testing.T, system string) (home string, conn VMConn, mk mkResultsJob) {
	t.Helper()
	home, workdir := t.TempDir(), t.TempDir()
	_, conn = dockerFixture(t, home)
	return home, conn, func(id, issue, cmd string) *jobRun {
		jr := &jobRun{spec: JobSpec{OS: system, TimeoutS: 60, Cmd: cmd}, slot: 1, dir: filepath.Join(workdir, ".macos-jobs", id),
			grant: JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: "a", Kind: key.KindIssue, TaskID: issue}, UID: os.Getuid(), GID: os.Getgid()}}
		jr.job.ID = id
		mkJobDir(t, workdir, id)
		return jr
	}
}

// fastReattach sets a short time between two tries of a connection, until the end of the
// test and its parts.
func fastReattach(t *testing.T) {
	t.Helper()
	step := jobReattachStep
	jobReattachStep = 50 * time.Millisecond
	t.Cleanup(func() { jobReattachStep = step })
}

// bothSystems runs the test for a macOS job and a Linux job and for each name, all at the
// same time.
func bothSystems(t *testing.T, names []string, test func(t *testing.T, name, system, home string, conn VMConn, mk mkResultsJob)) {
	t.Helper()
	fastReattach(t)
	for _, system := range []string{"", osLinux} {
		for _, name := range names {
			t.Run(strings.TrimSuffix(says(system, "a macOS job")+", "+name, ", "), func(t *testing.T) {
				t.Parallel()
				home, conn, mk := resultsFixture(t, system)
				test(t, name, system, home, conn, mk)
			})
		}
	}
}

func TestTheResultsAreDeletedAfterTheCopy(t *testing.T) {
	bothSystems(t, []string{"passed", "failed"}, func(t *testing.T, name, _, home string, conn VMConn, mk mkResultsJob) {
		want := map[string]int{"passed": 0, "failed": 3}[name]
		jr := mk(resultsID, "i1", `echo `+name+` > "$GC_ARTIFACTS/e.txt"; exit `+strconv.Itoa(want))
		var log strings.Builder
		code, err := runJobOnConn(context.Background(), conn, jr, &log)
		if err != nil || code != want {
			t.Fatalf("exit %d, error %v, log:\n%s", code, err, log.String())
		}
		if got := result(t, jr, "e.txt"); got != name+"\n" {
			t.Errorf("the result is %q", got)
		}
		gone(t, home, jr.job.ID)
	})
}

// timeUp is a context whose end is the time limit of the job.
type timeUp struct{ context.Context }

func (c timeUp) Err() error {
	if c.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

func TestTheResultsOfAStoppedJobAreCopiedAndDeleted(t *testing.T) {
	bothSystems(t, []string{"cancelled", "time limit"}, func(t *testing.T, name, _, home string, conn VMConn, mk mkResultsJob) {
		jr := mk(resultsID, "i1", `echo half > "$GC_ARTIFACTS/e.txt"; touch "$HOME/wrote"; sleep 600`)
		jr.keep = true
		inner, stop := context.WithCancel(context.Background())
		defer stop()
		ctx := inner
		if name == "time limit" {
			ctx = timeUp{inner}
		}
		go func() {
			for inner.Err() == nil {
				if isThere(filepath.Join(home, "wrote")) {
					jr.cancelled.Store(name == "cancelled")
					stop()
				}
				time.Sleep(20 * time.Millisecond)
			}
		}()
		var log strings.Builder
		code, err := runJobOnConn(ctx, conn, jr, &log)
		if err != nil || code != 143 {
			t.Fatalf("exit %d, error %v, log:\n%s", code, err, log.String())
		}
		if got := result(t, jr, "e.txt"); got != "half\n" {
			t.Errorf("the result is %q", got)
		}
		gone(t, home, jr.job.ID)
	})
}

// cutConn is a connection that breaks during the copies of the results: copy n gives
// the first cuts[n] bytes, and no end. before runs at the start of each copy.
type cutConn struct {
	VMConn
	cuts   []int64
	before func(n int)

	mu     sync.Mutex
	copies int
}

func (c *cutConn) Start(s string) (VMProc, error) {
	if !strings.Contains(s, "GC-OUT") {
		return c.VMConn.Start(s)
	}
	c.mu.Lock()
	n := c.copies
	c.copies++
	c.mu.Unlock()
	if c.before != nil {
		c.before(n)
	}
	p, err := c.VMConn.Start(s)
	if err != nil || n >= len(c.cuts) {
		return p, err
	}
	return &cutProc{VMProc: p, out: io.LimitReader(p.Stdout(), c.cuts[n])}, nil
}

type cutProc struct {
	VMProc
	out io.Reader
}

func (p *cutProc) Stdout() io.Reader { return p.out }
func (p *cutProc) Stderr() io.Reader { return strings.NewReader("") }
func (p *cutProc) Wait() (int, error) {
	_ = p.Close()
	_, _ = p.VMProc.Wait()
	return -1, errors.New("the connection to the Mac broke: EOF")
}

// bigResult is a command with a result that is longer than one part of a connection.
const bigResult = `echo ran >> "$HOME/ran"; seq 100000 > "$GC_ARTIFACTS/big.txt"; echo small > "$GC_ARTIFACTS/e.txt"`

func checkBigResult(t *testing.T, jr *jobRun) {
	t.Helper()
	got := strings.Fields(result(t, jr, "big.txt"))
	if len(got) != 100000 || got[99999] != "100000" || result(t, jr, "e.txt") != "small\n" {
		t.Errorf("the results are not complete: %d lines, %q", len(got), result(t, jr, "e.txt"))
	}
}

func TestTheResultsStayUntilTheCopyIsComplete(t *testing.T) {
	bothSystems(t, []string{""}, func(t *testing.T, _, _, home string, conn VMConn, mk mkResultsJob) {
		jr := mk(resultsID, "i1", bigResult)
		// Nothing came; it broke between two files (the tar has a correct start, and no
		// error); it broke in a file; all came, but not the end.
		cut := &cutConn{VMConn: conn, cuts: []int64{0, 512, 200_000, 1 << 40}}
		cut.before = func(n int) {
			if !isThere(filepath.Join(outDir(home, jr.job.ID), "extra", "big.txt")) {
				t.Errorf("before copy %d the results are not on the computer", n+1)
			}
		}
		var log strings.Builder
		code, err := runJobOnConn(context.Background(), cut, jr, &log)
		if err != nil || code != 0 || cut.copies != 5 {
			t.Fatalf("exit %d, error %v, %d copies, log:\n%s", code, err, cut.copies, log.String())
		}
		for _, w := range []string{"the broker copies them again", "connected to the Mac again and copied all the results"} {
			if w = says(jr.spec.OS, w); strings.Count(log.String(), w) != 1 {
				t.Errorf("%q is %d times in the log:\n%s", w, strings.Count(log.String(), w), log.String())
			}
		}
		checkBigResult(t, jr)
		gone(t, home, jr.job.ID)
	})
}

// The connection does not come back, or the broker stops: the results stay, a different
// job does not delete them, and the next start of the job copies them. The command does
// not run again.
func TestTheNextStartCopiesTheResults(t *testing.T) {
	fastReattach(t)
	wait := jobReattachWait
	jobReattachWait = 200 * time.Millisecond // the copies that work do not wait
	t.Cleanup(func() { jobReattachWait = wait })
	for name, want := range map[string]error{"the connection does not come back": errMacGone, "the broker stops": errJobLeft} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home, _, mk := resultsFixture(t, "")
			jr := mk(resultsID, "i1", bigResult)
			jr.keep = true
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cut := &cutConn{VMConn: localConn{home}}
			if want == errMacGone {
				cut.cuts = make([]int64, 10_000)
			} else {
				cut.before = func(int) { cancel() } // the copy itself is complete
			}
			var log strings.Builder
			_, err := runJobOnConn(ctx, cut, jr, &log)
			if !errors.Is(err, want) {
				t.Fatalf("error %v, log:\n%s", err, log.String())
			}
			other := mk("1123456789abcdef", "i2", "true")
			if code, err := runJobOnConn(context.Background(), localConn{home}, other, io.Discard); err != nil || code != 0 {
				t.Fatalf("the other job: exit %d, error %v", code, err)
			}
			if !isThere(filepath.Join(outDir(home, jr.job.ID), "extra", "big.txt")) {
				t.Fatal("the results are not on the computer any more")
			}
			jr2 := mk(jr.job.ID, "i1", jr.spec.Cmd)
			jr2.keep, jr2.resumed = true, true
			code, err := runJobOnConn(context.Background(), localConn{home}, jr2, &log)
			if err != nil || code != 0 {
				t.Fatalf("exit %d, error %v, log:\n%s", code, err, log.String())
			}
			checkBigResult(t, jr2)
			if got := fileText(t, filepath.Join(home, "ran")); got != "ran\n" {
				t.Errorf("the command ran more than one time: %q", got)
			}
			gone(t, home, jr.job.ID)
		})
	}
}

// A version before this one left the results of each job. The next job removes them,
// and it does not touch those of a job that runs or whose results are still needed.
func TestTheNextJobRemovesOldResults(t *testing.T) {
	bothSystems(t, []string{""}, func(t *testing.T, _, system, home string, conn VMConn, mk mkResultsJob) {
		for _, id := range []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb", "cccccccccccccccc"} {
			must(t, os.MkdirAll(filepath.Join(outDir(home, id), "extra"), 0o755))
			must(t, os.WriteFile(filepath.Join(outDir(home, id), "extra", "old.txt"), []byte("old\n"), 0o644))
		}
		// The results of c did not come to the broker yet.
		must(t, os.MkdirAll(filepath.Join(home, "gc-jobs", "run", "cccccccccccccccc"), 0o755))

		running := mk(resultsID, "i1", `echo mine > "$GC_ARTIFACTS/e.txt"; touch "$HOME/wrote"; while [ ! -e "$HOME/go-on" ]; do sleep 0.1; done`)
		var runLog strings.Builder
		end := make(chan error, 1)
		go func() {
			code, err := runJobOnConn(context.Background(), conn, running, &runLog)
			if code != 0 && err == nil {
				err = errors.New("exit " + strconv.Itoa(code))
			}
			end <- err
		}()
		for stop := time.Now().Add(time.Minute); !isThere(filepath.Join(home, "wrote")); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(stop) {
				t.Fatal("the first job did not start")
			}
		}
		// The first job removed a and b. They come again for the second one, which is not alone.
		for _, id := range []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"} {
			if isThere(outDir(home, id)) {
				t.Errorf("the old results %s stay", id)
			}
			must(t, os.MkdirAll(outDir(home, id), 0o755))
		}
		next := mk("1123456789abcdef", "i2", "true")
		var log strings.Builder
		code, err := runJobOnConn(context.Background(), conn, next, &log)
		if err != nil || code != 0 || !strings.Contains(log.String(), logWords(system, "== macos job: removed the old results of 2 job(s)\n")) {
			t.Errorf("exit %d, error %v, log:\n%s", code, err, log.String())
		}
		entries, err := os.ReadDir(filepath.Join(home, "gc-jobs", "out"))
		must(t, err)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if got := strings.Join(names, " "); got != resultsID+" cccccccccccccccc" {
			t.Errorf("the computer has the results of: %s", got)
		}
		must(t, os.WriteFile(filepath.Join(home, "go-on"), nil, 0o644))
		if err := <-end; err != nil {
			t.Fatalf("the job that ran: %v, log:\n%s", err, runLog.String())
		}
		if got := result(t, running, "e.txt"); got != "mine\n" {
			t.Errorf("the result of the job that ran is %q", got)
		}
		gone(t, home, running.job.ID)
	})
}

// With a full disk, vmDiskGuard of one job must not delete the results of a job that
// ended and whose results are on the way to the broker.
func TestTheDiskGuardKeepsResultsThatAreNeeded(t *testing.T) {
	home := t.TempDir()
	j := filepath.Join(home, "gc-jobs")
	for _, d := range []string{"out/old", "out/needed", "run/needed", "out/this"} {
		must(t, os.MkdirAll(filepath.Join(j, d), 0o755))
	}
	x := exec.Command("bash", "-c", vmDiskGuard)
	x.Env = append(os.Environ(), "HOME="+home, "J="+j, "ID=this", "U=none", "OUT="+filepath.Join(j, "out", "this"), "GC_VM_MIN_FREE_KB=999999999999", "GC_VM_ERASE_WAIT_S=0")
	if out, err := x.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if isThere(outDir(home, "old")) || !isThere(outDir(home, "needed")) || !isThere(outDir(home, "this")) {
		t.Fatalf("old %v, needed %v, this %v", isThere(outDir(home, "old")), isThere(outDir(home, "needed")), isThere(outDir(home, "this")))
	}
}

// userConn runs the commands as a user that is not root, as on a Linux machine.
type userConn struct {
	localConn
	id   uint32
	path string // in front of PATH
}

func (c userConn) cmd(s string) *exec.Cmd {
	x := c.localConn.cmd("PATH='" + c.path + "':\"$PATH\"\n" + s)
	x.SysProcAttr.Credential = &syscall.Credential{Uid: c.id, Gid: c.id}
	return x
}

func (c userConn) Run(_ context.Context, s string, stdin io.Reader) ([]byte, error) {
	x := c.cmd(s)
	x.Stdin = stdin
	return x.Output()
}
func (c userConn) Start(s string) (VMProc, error) { return startLocal(c.cmd(s)) }

func chownAll(path string, id int) error {
	return filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, id, id)
	})
}

// userFixture gives the home of a user that is not root. This user cannot become root,
// but Docker can: the fake docker program asks the test, which is root, to do the chown.
func userFixture(t *testing.T) (home string, conn userConn, mk func(id, cmd string) *jobRun) {
	t.Helper()
	if os.Getuid() != 0 {
		t.Skip("only root can start a command as a different user")
	}
	const user = 65534
	dir, err := os.MkdirTemp("", "user") // the folders of t.TempDir are closed for other users
	must(t, err)
	must(t, os.Chmod(dir, 0o755))
	home, ask, bin := filepath.Join(dir, "home"), filepath.Join(dir, "ask"), filepath.Join(dir, "bin")
	for _, d := range []string{home, ask, bin} {
		must(t, os.Mkdir(d, 0o755))
	}
	must(t, os.Lchown(home, user, user))
	must(t, os.Lchown(ask, user, user))
	// docker run --rm -v <folder>:/w busybox:1 chown -Rh <user>:<group> /w
	must(t, os.WriteFile(filepath.Join(bin, "docker"), []byte(`#!/bin/sh
[ "$1 $2 $3 $5 $6 $7 $8 $9" = "run --rm -v busybox:1 chown -Rh 65534:65534 /w" ] || exit 1
printf '%s' "${4%:/w}" > "`+ask+`/new" && mv "`+ask+`/new" "`+ask+`/folder"
while [ -e "`+ask+`/folder" ]; do sleep 0.05; done
`), 0o755))
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if b, err := os.ReadFile(filepath.Join(ask, "folder")); err == nil {
				if err := chownAll(string(b), user); err != nil {
					t.Errorf("chown: %v", err)
				}
				_ = os.Remove(filepath.Join(ask, "folder"))
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-stopped; _ = os.RemoveAll(dir) })
	workdir := t.TempDir()
	return home, userConn{localConn{home}, user, bin}, func(id, cmd string) *jobRun {
		jr := &jobRun{spec: JobSpec{OS: osLinux, TimeoutS: 60, Cmd: cmd}, slot: 1, dir: filepath.Join(workdir, ".macos-jobs", id),
			grant: JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: "a", Kind: key.KindIssue, TaskID: "i1"}}}
		jr.job.ID = id
		mkJobDir(t, workdir, id)
		return jr
	}
}

// A container writes files as root, and the user of the jobs cannot delete them.
func TestResultsOfRootAreDeleted(t *testing.T) {
	home, conn, mk := userFixture(t)
	old := outDir(home, "aaaaaaaaaaaaaaaa")
	rootFiles := func(out string) {
		t.Helper()
		must(t, os.MkdirAll(filepath.Join(out, "extra", "db"), 0o755))
		must(t, os.WriteFile(filepath.Join(out, "extra", "db", "f"), []byte("x"), 0o600))
	}
	rootFiles(old)
	must(t, chownAll(filepath.Join(home, "gc-jobs"), int(conn.id)))
	must(t, chownAll(filepath.Join(old, "extra", "db"), 0))
	if _, err := conn.Run(context.Background(), "rm -rf "+old, nil); err == nil || !isThere(old) {
		t.Fatalf("the user can delete the files of root, so this test shows nothing: %v", err)
	}
	// Old results: the next job deletes them.
	jr := mk(resultsID, `mkdir -p "$GC_ARTIFACTS/mod"; echo x > "$GC_ARTIFACTS/mod/f"; chmod -R a-w "$GC_ARTIFACTS/mod"`)
	var log strings.Builder
	code, err := runJobOnConn(context.Background(), conn, jr, &log)
	if err != nil || code != 0 || isThere(old) {
		t.Fatalf("exit %d, error %v, the old results are there: %v, log:\n%s", code, err, isThere(old), log.String())
	}
	// The folder "mod" of this job is read-only.
	if got := result(t, jr, "mod/f"); got != "x\n" {
		t.Errorf("the result is %q", got)
	}
	gone(t, home, jr.job.ID)
	// A container can also write after the end of the command.
	late := outDir(home, resultsID)
	rootFiles(late)
	must(t, os.Lchown(late, int(conn.id), int(conn.id)))
	removeJob(conn, osLinux, resultsID)
	gone(t, home, resultsID)
}

// A result that tar cannot read: the job keeps its exit code, its log tells it, and the
// computer keeps the results until the next job.
func TestAResultThatCannotBeRead(t *testing.T) {
	home, conn, mk := userFixture(t)
	jr := mk(resultsID, `echo good > "$GC_ARTIFACTS/e.txt"; echo x > "$GC_ARTIFACTS/closed"; chmod 0 "$GC_ARTIFACTS/closed"`)
	var log strings.Builder
	code, err := runJobOnConn(context.Background(), conn, jr, &log)
	if err != nil || code != 0 || !strings.Contains(log.String(), "== linux job: some results did not come") || !strings.Contains(log.String(), "closed") {
		t.Fatalf("exit %d, error %v, log:\n%s", code, err, log.String())
	}
	if got := result(t, jr, "e.txt"); got != "good\n" || !isThere(outDir(home, jr.job.ID)) {
		t.Errorf("the result is %q, and the computer has the results: %v", got, isThere(outDir(home, jr.job.ID)))
	}
	out, err := conn.Run(context.Background(), "/bin/bash -c "+shellQuote(vmOldResults(osLinux, "1123456789abcdef")), nil)
	if err != nil || !strings.Contains(string(out), "old results of 1 job(s)") {
		t.Fatalf("the next job: %v %s", err, out)
	}
	gone(t, home, jr.job.ID)
}
