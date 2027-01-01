package broker

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

func rootOf(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	must(t, err)
	t.Cleanup(func() { root.Close() })
	return root
}

func mkJobDir(t *testing.T, workdir, id string) {
	t.Helper()
	must(t, makeJobDir(rootOf(t, workdir), id, os.Getuid(), os.Getgid()))
}

// outside is a folder with a file of the broker, which no sandbox can read. The
// files have the names that the broker looks for in the folder of a job.
func outside(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "test"), 0o755))
	must(t, os.MkdirAll(filepath.Join(dir, "artifacts", "test"), 0o755))
	for _, name := range []string{"log.txt", "test/summary.txt", "artifacts/test/summary.txt"} {
		must(t, os.WriteFile(filepath.Join(dir, name), []byte("BROKER-SECRET\n"), 0o600))
	}
	return dir
}

// tree gives the files below dir with their content.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	must(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		out.WriteString(p + ": " + string(b) + "\n")
		return err
	}))
	return out.String()
}

// changed runs one job. While it runs, change does what a program in the sandbox can
// do: it changes the work folder of its own task. The result is the text of the
// wake-up, which goes into the next run of the agent.
func changed(t *testing.T, change func(t *testing.T, workdir, dir string)) string {
	t.Helper()
	root := t.TempDir()
	workdir := filepath.Join(root, "ws", "w1", "t1", "workdir")
	must(t, os.MkdirAll(workdir, 0o755))
	p, _, _ := newTwoHostPool(t)
	fw := newFakeWaker()
	s := &JobService{Pool: p, WorkRoot: root, Platforms: NewPlatforms(fw), Tick: 5 * time.Millisecond}
	s.Exec = func(_ context.Context, _ *TartManager, jr *jobRun, logw *os.File) (int, error) {
		_, err := logw.WriteString("the log of the job\n")
		change(t, workdir, jr.dir)
		return 1, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	defer func() { cancel(); <-done; s.Drain() }()
	k := key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"}
	_, err := s.Submit(s.Grant(JobGrant{Key: k, Workdir: workdir, GHToken: "g", UID: os.Getuid(), GID: os.Getgid()}), testSpec, nil)
	must(t, err)
	return fw.waitWake(t).instruction
}

func relink(t *testing.T, to, at string) {
	t.Helper()
	must(t, os.RemoveAll(at))
	must(t, os.Symlink(to, at))
}

// The sandbox can change all that is in its work folder, also the folder of its job. A
// link there must not lead the broker to a file that the sandbox itself cannot use.
func TestALinkInTheFolderOfAJobDoesNotLeadOut(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, workdir, dir, out string){
		"the log": func(t *testing.T, _, dir, out string) {
			relink(t, filepath.Join(out, "log.txt"), filepath.Join(dir, "log.txt"))
		},
		"the summary of a test plan": func(t *testing.T, _, dir, out string) {
			must(t, os.MkdirAll(filepath.Join(dir, "artifacts", "test"), 0o755))
			relink(t, filepath.Join(out, "test", "summary.txt"), filepath.Join(dir, "artifacts", "test", "summary.txt"))
		},
		"the folder of the artifacts": func(t *testing.T, _, dir, out string) { relink(t, out, filepath.Join(dir, "artifacts")) },
		"the folder of the job":       func(t *testing.T, _, dir, out string) { relink(t, out, dir) },
		"the folder of the jobs": func(t *testing.T, workdir, dir, out string) {
			must(t, os.MkdirAll(filepath.Join(out, filepath.Base(dir)), 0o755))
			must(t, os.WriteFile(filepath.Join(out, filepath.Base(dir), "log.txt"), []byte("BROKER-SECRET\n"), 0o600))
			relink(t, out, filepath.Dir(dir))
		},
		"the work folder": func(t *testing.T, workdir, dir, out string) {
			at := filepath.Join(out, jobsDirName, filepath.Base(dir))
			must(t, os.MkdirAll(at, 0o755))
			must(t, os.WriteFile(filepath.Join(at, "log.txt"), []byte("BROKER-SECRET\n"), 0o600))
			relink(t, out, workdir)
		},
	} {
		t.Run(name, func(t *testing.T) {
			out, before := outside(t), ""
			text := changed(t, func(t *testing.T, workdir, dir string) {
				change(t, workdir, dir, out)
				before = tree(t, out)
			})
			if strings.Contains(text, "BROKER-SECRET") {
				t.Errorf("the wake-up has a file of the broker:\n%s", text)
			}
			if after := tree(t, out); after != before {
				t.Errorf("the broker wrote out of the work folder:\n%s\nbefore:\n%s", after, before)
			}
		})
	}
}

// An open of a pipe waits for the other side. The broker must not wait: it holds the
// lock of all jobs.
func TestAPipeInTheFolderOfAJobDoesNotStopTheBroker(t *testing.T) {
	for _, name := range []string{"log.txt", "result.json.tmp", "artifacts/test/summary.txt", "artifacts/test/results.json"} {
		t.Run(name, func(t *testing.T) {
			done := make(chan string, 1)
			var at string
			go func() {
				done <- changed(t, func(t *testing.T, _, dir string) {
					at = filepath.Join(dir, name)
					must(t, os.MkdirAll(filepath.Dir(at), 0o755))
					must(t, os.RemoveAll(at))
					must(t, syscall.Mkfifo(at, 0o644))
				})
			}()
			select {
			case text := <-done:
				if !strings.Contains(text, "exit 1") {
					t.Errorf("wake-up:\n%s", text)
				}
			case <-time.After(2500 * time.Millisecond):
				t.Error("the broker waits for the pipe")
				// Give each side its other side, so that the broker can end.
				if f, err := os.OpenFile(at, os.O_RDWR, 0); err == nil {
					defer f.Close()
					select {
					case <-done:
					case <-time.After(3 * time.Second):
					}
				}
			}
		})
	}
}

// A pipe with a reader that does not read stops a writer when it is full.
func TestAPipeWithAReaderDoesNotStopTheBroker(t *testing.T) {
	text := changed(t, func(t *testing.T, _, dir string) {
		at := filepath.Join(dir, "result.json.tmp")
		must(t, os.RemoveAll(at))
		must(t, syscall.Mkfifo(at, 0o644))
		f, err := os.OpenFile(at, os.O_RDWR, 0) // both sides
		must(t, err)
		t.Cleanup(func() { f.Close() })
		must(t, f.SetDeadline(time.Now().Add(20*time.Millisecond)))
		_, err = f.Write(make([]byte, 1<<20)) // the pipe is full now
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("fill the pipe: %v", err)
		}
	})
	if !strings.Contains(text, "exit 1") {
		t.Errorf("wake-up:\n%s", text)
	}
}

// tarConn is a build VM whose artifacts the test writes one after the other.
type tarConn struct{ out *io.PipeReader }

func (c tarConn) Run(context.Context, string, io.Reader) ([]byte, error) { return nil, nil }
func (c tarConn) Start(string) (VMProc, error)                           { return c, nil }
func (c tarConn) Stdin() io.WriteCloser                                  { return nopWriteCloser{io.Discard} }
func (c tarConn) Stdout() io.Reader                                      { return c.out }
func (c tarConn) Stderr() io.Reader                                      { return strings.NewReader("GC-OUT rc=0\n") }
func (c tarConn) Wait() (int, error)                                     { return 0, nil }
func (c tarConn) Close() error                                           { return nil }

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// The copy of the artifacts takes a long time, and the sandbox can change the folder
// in this time.
func TestArtifactsStayInTheFolderOfTheJob(t *testing.T) {
	for name, at := range map[string]func(workdir, dir string) string{
		"the folder of the artifacts": func(_, dir string) string { return filepath.Join(dir, "artifacts") },
		"a folder in the artifacts":   func(_, dir string) string { return filepath.Join(dir, "artifacts", "sub") },
		"the folder of the job":       func(_, dir string) string { return dir },
		"the work folder":             func(workdir, _ string) string { return workdir },
	} {
		t.Run(name, func(t *testing.T) {
			root, out := t.TempDir(), t.TempDir()
			workdir := filepath.Join(root, "ws", "w1", "t1", "workdir")
			id := "0123456789abcdef"
			dir := filepath.Join(workdir, jobsDirName, id)
			must(t, os.MkdirAll(dir, 0o755))
			for _, d := range []string{"sub", "artifacts/sub", filepath.Join(jobsDirName, id, "artifacts", "sub")} {
				must(t, os.MkdirAll(filepath.Join(out, d), 0o755))
			}
			jr := &jobRun{dir: dir, workRoot: root, grant: JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"},
				Workdir: workdir, UID: os.Getuid(), GID: os.Getgid()}}
			jr.job.ID = id
			r, w := io.Pipe()
			end := make(chan error, 1)
			go func() {
				_, err := pullArtifacts(tarConn{r}, jr)
				end <- err
			}()
			tw := tar.NewWriter(w)
			put := func(name, text string) {
				if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(text))}); err != nil {
					return // the copy ended with an error, which is good
				}
				_, _ = io.WriteString(tw, text)
				_ = tw.Flush()
			}
			put("sub/first.txt", strings.Repeat("a", 1024))
			relink(t, out, at(workdir, dir))
			put("sub/state.json", "FROM-THE-AGENT")
			put("state.json", "FROM-THE-AGENT")
			_ = tw.Close()
			_ = w.Close()
			t.Logf("the copy: %v", <-end)
			if got := tree(t, out); got != "" {
				t.Errorf("the broker wrote out of the work folder:\n%s", got)
			}
		})
	}
}

// A job of one task has no way into the folder of another task, also not with a link.
func TestALinkToAnotherTask(t *testing.T) {
	text := changed(t, func(t *testing.T, workdir, dir string) {
		other := filepath.Join(filepath.Dir(filepath.Dir(workdir)), "t2", "workdir")
		must(t, os.MkdirAll(other, 0o755))
		must(t, os.WriteFile(filepath.Join(other, "log.txt"), []byte("OTHER-TASK\n"), 0o600))
		rel, err := filepath.Rel(dir, filepath.Join(other, "log.txt"))
		must(t, err)
		relink(t, rel, filepath.Join(dir, "log.txt"))
	})
	if strings.Contains(text, "OTHER-TASK") {
		t.Errorf("the wake-up has a file of another task:\n%s", text)
	}
}
