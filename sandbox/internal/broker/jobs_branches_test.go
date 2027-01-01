package broker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const oldBranches = "origin/* can be old"

// branchFixture is a computer that ran jobs of an older Groundcrew: it has the
// mirror of own/rep and the work folder of the issue i1, and the two have the
// branches of that time. Then the branch main of the remote went on. c1 is the
// commit of the old main. The branches gone, moved and name were there too.
type branchFixture struct {
	t                     *testing.T
	home, remote, src, c1 string
	mirror                string
	system                string
	conn                  VMConn
	mk                    func(id, issue, cmd string) *jobRun
	n                     int
}

// onBothSystems runs a test for a macOS job and for a Linux job.
func onBothSystems(t *testing.T, fn func(f *branchFixture)) {
	for _, system := range []string{"", osLinux} {
		t.Run("system="+system, func(t *testing.T) {
			home, mk := vmJobFixture(t)
			f := &branchFixture{t: t, home: home, system: system, conn: localConn{home}, mk: mk,
				remote: filepath.Join(strings.TrimPrefix(jobRemoteBase, "file://"), "own", "rep.git"),
				src:    filepath.Join(t.TempDir(), "src"), mirror: filepath.Join(home, "gc-jobs", "mirrors", "own__rep.git")}
			if system == osLinux {
				_, f.conn = dockerFixture(t, home)
			}
			git(t, home, "clone", "-q", f.remote, f.src)
			f.c1 = git(t, f.src, "rev-parse", "HEAD")
			for _, b := range []string{"gone", "moved", "name"} {
				git(t, f.src, "checkout", "-q", "-b", b, f.c1)
				f.commit(b)
				git(t, f.src, "push", "-q", "origin", b)
			}
			git(t, f.src, "checkout", "-q", "main")

			// The commands of the older version.
			work := filepath.Join(home, "gc-jobs", "work", "own__rep", "i1")
			must(t, os.MkdirAll(filepath.Dir(work), 0o755))
			must(t, os.MkdirAll(filepath.Dir(f.mirror), 0o755))
			git(t, home, "clone", "--bare", "--quiet", jobRemoteBase+"own/rep.git", f.mirror)
			git(t, home, "clone", "--quiet", "--shared", "--no-checkout", f.mirror, work)
			git(t, work, "checkout", "--quiet", "-f", "--detach", f.c1)
			fn(f)
		})
	}
}

// commit makes a commit on the branch that is checked out, and returns its ID.
func (f *branchFixture) commit(text string) string {
	f.t.Helper()
	must(f.t, os.WriteFile(filepath.Join(f.src, "a.txt"), []byte(text+"\n"), 0o644))
	git(f.t, f.src, "commit", "-q", "-a", "-m", text)
	return git(f.t, f.src, "rev-parse", "HEAD")
}

// advance puts a new commit on the branch main of the remote.
func (f *branchFixture) advance(text string) string {
	f.t.Helper()
	c := f.commit(text)
	git(f.t, f.src, "push", "-q", "origin", "main")
	return c
}

func (f *branchFixture) job(issue, base, cmd string) *jobRun {
	f.n++
	jr := f.mk(fmt.Sprintf("%016x", f.n), issue, cmd)
	jr.spec.OS, jr.spec.Base = f.system, base
	return jr
}

// run runs a job that must pass, and returns its log.
func (f *branchFixture) run(issue, base, cmd string) string {
	f.t.Helper()
	code, log := f.try(f.job(issue, base, cmd))
	if code != 0 {
		f.t.Fatalf("exit %d, log:\n%s", code, log)
	}
	return log
}

func (f *branchFixture) try(jr *jobRun) (int, string) {
	f.t.Helper()
	var log strings.Builder
	code, err := runJobOnConn(context.Background(), f.conn, jr, &log)
	if err != nil {
		f.t.Errorf("job %s: %v", jr.job.ID, err)
	}
	return code, log.String()
}

func (f *branchFixture) has(log string, want ...string) {
	f.t.Helper()
	for _, w := range want {
		if !strings.Contains(log, w) {
			f.t.Fatalf("no %q in the log:\n%s", w, log)
		}
	}
}

const showCommits = `echo "main=$(git rev-parse origin/main) head=$(git rev-parse HEAD) file=$(cat a.txt)"`

// A job of a new issue and a job of an issue that has its work folder already
// see the branch main of the remote as it is at their start. The test is of the
// commit that the job names, also when this is an old one.
func TestAJobSeesTheBranchesOfTheRemote(t *testing.T) {
	onBothSystems(t, func(f *branchFixture) {
		c2 := f.advance("two")
		for _, issue := range []string{"i1", "new"} {
			log := f.run(issue, c2, showCommits)
			f.has(log, "main="+c2+" head="+c2+" file=two")
			if strings.Contains(log, oldBranches) {
				f.t.Fatalf("a warning with no reason:\n%s", log)
			}
		}
		c3 := f.advance("three")
		for _, issue := range []string{"i1", "new"} {
			f.has(f.run(issue, f.c1, showCommits), "main="+c3+" head="+f.c1+" file=one")
		}
	})
}

// A branch that the remote deleted goes away. A branch with a different history
// and a branch whose name is now a folder do not stop the job.
func TestAJobAfterTheRemoteChangedItsBranches(t *testing.T) {
	onBothSystems(t, func(f *branchFixture) {
		git(f.t, f.src, "push", "-q", "origin", ":gone", ":name")
		git(f.t, f.src, "push", "-q", "origin", "main:refs/heads/name/part")
		git(f.t, f.src, "checkout", "-q", "-B", "moved", f.c1)
		moved := f.commit("a different history")
		git(f.t, f.src, "push", "-q", "-f", "origin", "moved")
		git(f.t, f.src, "checkout", "-q", "main")
		c2 := f.advance("two")
		for _, issue := range []string{"i1", "new"} {
			log := f.run(issue, c2, showCommits+`; echo "moved=$(git rev-parse origin/moved)"; git for-each-ref --format='ref %(refname)' refs/remotes`)
			f.has(log, "main="+c2, "moved="+moved, "ref refs/remotes/origin/name/part\n")
			for _, no := range []string{oldBranches, "origin/gone", "ref refs/remotes/origin/name\n"} {
				if strings.Contains(log, no) {
					f.t.Fatalf("%q is in the log:\n%s", no, log)
				}
			}
		}
	})
}

// Two jobs of two issues that start together update the same mirror.
func TestTwoJobsUpdateOneMirror(t *testing.T) {
	onBothSystems(t, func(f *branchFixture) {
		for round := range 2 {
			c := f.advance(fmt.Sprintf("round %d", round))
			jobs := []*jobRun{f.job("i1", c, showCommits), f.job("i2", c, showCommits)}
			var wg sync.WaitGroup
			for _, jr := range jobs {
				wg.Go(func() {
					code, log := f.try(jr)
					if code != 0 || !strings.Contains(log, "main="+c+" head="+c) || strings.Contains(log, oldBranches) {
						f.t.Errorf("round %d: exit %d, log:\n%s", round, code, log)
					}
				})
			}
			wg.Wait()
		}
	})
}

// The branches cannot be updated, but the commit of the job is there: the job
// runs, and its log says that the branches can be old. With no commit it stops.
func TestAJobSaysThatItsBranchesCanBeOld(t *testing.T) {
	onBothSystems(t, func(f *branchFixture) {
		c2 := f.advance("two")
		lock := filepath.Join(f.mirror, "refs", "heads", "main.lock")
		must(f.t, os.WriteFile(lock, nil, 0o644))
		log := f.run("i1", c2, showCommits)
		f.has(log, "WARNING: "+oldBranches, "head="+c2+" file=two")
		if f.system == osLinux && strings.Contains(log, "macos job") {
			f.t.Fatalf("the words of a Mac:\n%s", log)
		}

		// The next job that can update them has no warning.
		must(f.t, os.Remove(lock))
		if log = f.run("i1", c2, showCommits); strings.Contains(log, oldBranches) || !strings.Contains(log, "main="+c2) {
			f.t.Fatalf("log:\n%s", log)
		}

		code, log := f.try(f.job("i1", strings.Repeat("1", 40), showCommits))
		if code != 90 || !strings.Contains(log, "push the base commit to GitHub") || strings.Contains(log, "head=") {
			f.t.Fatalf("exit %d, log:\n%s", code, log)
		}
	})
}

// A work folder uses the objects of the mirror. The clean-up of git in the mirror
// must not delete the commit of an old work folder whose branch is gone.
func TestTheMirrorKeepsTheCommitsOfDeletedBranches(t *testing.T) {
	onBothSystems(t, func(f *branchFixture) {
		gone := git(f.t, f.src, "rev-parse", "gone")
		f.run("i1", gone, "true")
		git(f.t, f.src, "push", "-q", "origin", ":gone")
		for _, kv := range [][2]string{{"gc.pruneExpire", "now"}, {"gc.autoPackLimit", "1"}, {"gc.autoDetach", "false"}, {"maintenance.autoDetach", "false"}, {"fetch.unpackLimit", "1"}} {
			git(f.t, f.mirror, "config", kv[0], kv[1])
		}
		for i := range 3 {
			f.run("other", f.advance(fmt.Sprintf("more %d", i)), "true")
		}
		c := f.advance("last")
		f.has(f.run("i1", c, `git cat-file -t `+gone+`; `+showCommits), "commit\n", "main="+c+" head="+c)
		// A full clean-up of git puts the objects that no branch has into a pack
		// with a .mtimes file. With no such file the test shows nothing.
		if l, _ := filepath.Glob(filepath.Join(f.mirror, "objects", "pack", "*.mtimes")); len(l) == 0 {
			f.t.Fatal("no full clean-up of git ran")
		}
	})
}
