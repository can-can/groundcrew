package hostlink

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// newImageTart is a Tart with no base image, on a fake Mac. The build of the
// image starts from the local VM "source", which vm-image.env names.
func newImageTart(t *testing.T) (*Tart, string) {
	t.Helper()
	tt, d := newTart(t)
	os.Remove(filepath.Join(d, "vms", "gc-base"))
	setVM(t, d, "source", "stopped")
	mac, _ := filepath.Abs("testdata/mac")
	t.Setenv("PATH", mac+":"+os.Getenv("PATH"))
	home := filepath.Join(d, "person")
	t.Setenv("HOME", home)
	cfg := filepath.Join(home, ".config", "gc-host")
	if err := os.MkdirAll(cfg, 0o755); err != nil {
		t.Fatal(err)
	}
	// BASE_IMAGE: the name in the configuration of the host agent wins.
	put(t, filepath.Join(cfg, "vm-image.env"), "SOURCE_IMAGE=source\nBASE_IMAGE=wrong-name\nBREW_FORMULAE='git gh openjdk@17'\n")
	return tt, d
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func imageStatus(t *testing.T, tt *Tart) ImageStatus {
	t.Helper()
	st, err := tt.ImageStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// waitImage waits until the build has the state and a phase with the text.
func waitImage(t *testing.T, tt *Tart, state, phase string) ImageStatus {
	t.Helper()
	var st ImageStatus
	for range 1500 {
		if st = imageStatus(t, tt); st.State == state && strings.Contains(st.Phase, phase) {
			return st
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, _ := os.ReadFile(filepath.Join(tt.LogDir, "image-build.log"))
	t.Fatalf("not %s %q: %+v\n%s", state, phase, st, b)
	return st
}

func TestImageStatusWithNoBuild(t *testing.T) {
	tt, d := newImageTart(t)
	if st := imageStatus(t, tt); st != (ImageStatus{State: ImageNone}) {
		t.Fatalf("no image: %+v", st)
	}
	// An image that a person made.
	setVM(t, d, "gc-base", "stopped")
	if st := imageStatus(t, tt); st != (ImageStatus{State: ImageReady}) {
		t.Fatalf("with an image: %+v", st)
	}
	st, err := tt.ImageBuild(context.Background())
	if err != nil || st.State != ImageReady || strings.Contains(calls(t, d), "clone") {
		t.Fatalf("a build with an image: %+v %v\n%s", st, err, calls(t, d))
	}
}

// The full life of a build: start, progress, a second request, the end.
func TestImageBuild(t *testing.T) {
	tt, d := newImageTart(t)
	put(t, filepath.Join(d, "guest"), `echo "$1 $2" >> "$FAKE_TART_DIR/guest-calls"
printf 'downloading 10%%\r\033[31mred\033[0m\n== Homebrew \033[1mformulae\033[0m: %s\nplain output\n' "$2"
while [ ! -e "$FAKE_TART_DIR/go-on" ]; do sleep 0.05; done
`)
	begin := time.Now().Add(-time.Second)
	st, err := tt.ImageBuild(context.Background())
	if err != nil || st.State != ImageBuilding {
		t.Fatalf("start: %+v %v", st, err)
	}
	st = waitImage(t, tt, ImageBuilding, "formulae")
	if st.Phase != "== Homebrew formulae: git gh openjdk@17" || st.Started.Before(begin) || !st.Ended.IsZero() || st.Error != "" {
		t.Fatalf("progress: %+v", st)
	}
	if st.LastOutput.Before(st.Started) {
		t.Fatalf("last output: %+v", st)
	}
	// A second request: the same build.
	again, err := tt.ImageBuild(context.Background())
	if err != nil || again.State != ImageBuilding || !again.Started.Equal(st.Started) {
		t.Fatalf("second request: %+v %v", again, err)
	}
	put(t, filepath.Join(d, "go-on"), "")
	st = waitImage(t, tt, ImageReady, "")
	if st.Ended.Before(st.Started) || st.Phase != "" || st.Error != "" {
		t.Fatalf("end: %+v", st)
	}
	c := calls(t, d)
	if n := strings.Count(c, "clone "); n != 1 || !strings.Contains(c, "clone source gc-base-build\nno auto prune: 1\n") {
		t.Fatalf("%d builds, or tart can delete images of the person:\n%s", n, c)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "guest-calls")); string(b) != "provision git gh openjdk@17\ncheck git gh openjdk@17\n" {
		t.Fatalf("in the VM: %s", b)
	}
	if _, err := os.Stat(filepath.Join(d, "vms", "gc-base")); err != nil {
		t.Fatal("no image after the build")
	}
	// The person deletes the image: there is none, and a new build can start.
	os.Remove(filepath.Join(d, "vms", "gc-base"))
	if st := imageStatus(t, tt); st != (ImageStatus{State: ImageNone}) {
		t.Fatalf("after the image was deleted: %+v", st)
	}
}

func TestImageBuildFailures(t *testing.T) {
	for _, c := range []struct {
		name  string
		set   func(t *testing.T, d string)
		cause string
		clone bool
	}{
		{"no source image", func(t *testing.T, d string) { os.Remove(filepath.Join(d, "vms", "source")) }, "no source", true},
		{"little free disk for a download", func(t *testing.T, d string) {
			t.Setenv("SOURCE_IMAGE", "registry.example/xcode:1")
			t.Setenv("FAKE_FREE_GB", "109")
		}, "109 GB of free disk space", false},
		{"little free disk", func(t *testing.T, d string) { t.Setenv("FAKE_FREE_GB", "19") }, "19 GB of free disk space", false},
		{"no JDK for Maestro", func(t *testing.T, d string) { t.Setenv("BREW_FORMULAE", "git gh") }, "Maestro needs Java", false},
		{"the VM does not start", func(t *testing.T, d string) { put(t, filepath.Join(d, "run-fail"), "") }, "exceeds the system limit", true},
		{"Intel", func(t *testing.T, d string) { t.Setenv("FAKE_ARCH", "x86_64") }, "Apple silicon", false},
		{"old macOS", func(t *testing.T, d string) { t.Setenv("FAKE_MACOS", "12.7.6") }, "macOS 13", false},
		{"a fault in the VM", func(t *testing.T, d string) {
			put(t, filepath.Join(d, "guest"), "echo '== Maestro 1'\necho 'curl: (22) error 404' >&2\nexit 22\n")
		}, "curl: (22) error 404", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			tt, d := newImageTart(t)
			c.set(t, d)
			if _, err := tt.ImageBuild(context.Background()); err != nil {
				t.Fatal(err)
			}
			st := waitImage(t, tt, ImageFailed, "")
			if !strings.Contains(st.Error, c.cause) || st.Started.IsZero() || st.Ended.IsZero() {
				t.Fatalf("%+v", st)
			}
			if got := strings.Contains(calls(t, d), "clone "); got != c.clone {
				t.Fatalf("a download started: %v\n%s", got, calls(t, d))
			}
		})
	}
}

// After a failure the next request builds again.
func TestImageBuildAfterAFailure(t *testing.T) {
	tt, d := newImageTart(t)
	os.Remove(filepath.Join(d, "vms", "source"))
	for n := 1; n <= 2; n++ {
		if st, err := tt.ImageBuild(context.Background()); err != nil || st.State != ImageBuilding || st.Error != "" {
			t.Fatalf("request %d: %+v %v", n, st, err)
		}
		waitImage(t, tt, ImageFailed, "== clone")
	}
	if n := strings.Count(calls(t, d), "clone "); n != 2 {
		t.Fatalf("%d builds", n)
	}
}

// A failed build leaves its VM, which uses the free disk space. The next build
// deletes it before it looks at the space, and it needs less when the source
// image is on the Mac.
func TestImageBuildAgainWithLittleSpace(t *testing.T) {
	for _, source := range []string{"source", "registry.example/xcode:1"} {
		t.Run(source, func(t *testing.T) {
			tt, d := newImageTart(t)
			put(t, filepath.Join(d, "oci"), "registry.example/xcode:1\n")
			t.Setenv("SOURCE_IMAGE", source)
			put(t, filepath.Join(d, "guest"), "exit 22\n")
			if _, err := tt.ImageBuild(context.Background()); err != nil {
				t.Fatal(err)
			}
			waitImage(t, tt, ImageFailed, "")
			if _, err := os.Stat(filepath.Join(d, "vms", "gc-base-build")); err != nil {
				t.Fatal("the failed build left no VM; this test needs one")
			}
			put(t, filepath.Join(d, "guest"), "exit 0\n")
			t.Setenv("FAKE_FREE_GB", "30") // 5 with the VM of the failed build
			if _, err := tt.ImageBuild(context.Background()); err != nil {
				t.Fatal(err)
			}
			waitImage(t, tt, ImageReady, "")
		})
	}
}

// waitScript is a script in the VM that waits for the file go-on.
const waitScript = `echo '== in the VM'
while [ ! -e "$FAKE_TART_DIR/go-on" ]; do sleep 0.05; done
`

// The host agent of the next test. It is a process of its own.
func TestImageBuildAgentProcess(t *testing.T) {
	bin := os.Getenv("GC_TEST_AGENT_TART")
	if bin == "" {
		t.Skip("only for TestImageBuildSurvivesTheHostAgent")
	}
	tt := &Tart{Bin: bin, Base: "gc-base", LogDir: os.Getenv("GC_TEST_AGENT_LOGS"), RunPrefix: []string{}}
	if st, err := tt.ImageBuild(context.Background()); err != nil || st.State != ImageBuilding {
		t.Fatalf("%+v %v", st, err)
	}
	time.Sleep(time.Minute)
}

// The host agent stops during the build, with all processes of its group. The
// build continues, and the next host agent finds it.
func TestImageBuildSurvivesTheHostAgent(t *testing.T) {
	tt, d := newImageTart(t)
	put(t, filepath.Join(d, "guest"), waitScript)
	agent := exec.Command(os.Args[0], "-test.run=^TestImageBuildAgentProcess$")
	agent.Env = append(os.Environ(), "GC_TEST_AGENT_TART="+tt.Bin, "GC_TEST_AGENT_LOGS="+tt.LogDir)
	agent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	st := waitImage(t, tt, ImageBuilding, "in the VM")
	if err := syscall.Kill(-agent.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = agent.Wait()
	again, err := tt.ImageBuild(context.Background())
	if err != nil || again.State != ImageBuilding || !again.Started.Equal(st.Started) {
		t.Fatalf("after the stop: %+v %v", again, err)
	}
	put(t, filepath.Join(d, "go-on"), "")
	waitImage(t, tt, ImageReady, "")
	if n := strings.Count(calls(t, d), "clone "); n != 1 {
		t.Fatalf("%d builds", n)
	}
}

// byHand is the command of a person who builds the image.
func byHand(t *testing.T, tt *Tart) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/bin/bash", "vmimage/build-image.sh")
	cmd.Env = append(os.Environ(), "BASE_IMAGE="+tt.Base, "TART_BIN="+tt.Bin)
	return cmd
}

func TestImageBuildByHand(t *testing.T) {
	tt, d := newImageTart(t)
	put(t, filepath.Join(d, "guest"), waitScript)
	hand := byHand(t, tt)
	if err := hand.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- hand.Wait() }()
	st := waitImage(t, tt, ImageBuilding, "by hand")
	if st.Started.IsZero() {
		t.Fatalf("%+v", st)
	}
	if st, err := tt.ImageBuild(context.Background()); err != nil || st.State != ImageBuilding {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := os.Stat(tt.imageDir()); err == nil {
		t.Fatal("the host agent started a second build")
	}
	put(t, filepath.Join(d, "go-on"), "")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitImage(t, tt, ImageReady, "")
}

// A build by hand does not break the build of the host agent. A lock of a
// build that is gone stops nobody.
func TestImageBuildLock(t *testing.T) {
	tt, d := newImageTart(t)
	put(t, filepath.Join(d, "guest"), waitScript)
	if err := os.MkdirAll(tt.imageLock(), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(tt.imageLock(), "pid"), strconv.Itoa(os.Getpid())) // not a build
	if st, err := tt.ImageBuild(context.Background()); err != nil || st.State != ImageBuilding {
		t.Fatalf("%+v %v", st, err)
	}
	waitImage(t, tt, ImageBuilding, "in the VM")
	out, err := byHand(t, tt).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "runs already") {
		t.Fatalf("%v %s", err, out)
	}
	put(t, filepath.Join(d, "go-on"), "")
	waitImage(t, tt, ImageReady, "")
	if _, err := os.Stat(tt.imageLock()); err == nil {
		t.Fatal("the lock is there after the build")
	}
}

// The host agent ends a build that gives no output for a long time.
func TestImageBuildThatHangs(t *testing.T) {
	tt, d := newImageTart(t)
	put(t, filepath.Join(d, "guest"), "for i in 1 2 3 4 5 6 7 8; do echo $i; sleep 0.5; done\n"+waitScript)
	tt.ImageSilence = 3 * time.Second // the script waits 2 s between two looks at the VM
	if _, err := tt.ImageBuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := waitImage(t, tt, ImageFailed, "")
	// The output of the first part kept the build on for 4 s.
	if !strings.Contains(st.Error, "no output for") || st.Phase != "== in the VM" || st.LastOutput.IsZero() {
		t.Fatalf("%+v", st)
	}
	waitFor(t, "the VM stops", func() bool {
		b, _ := os.ReadFile(filepath.Join(d, "vms", "gc-base-build"))
		_, err := os.Stat(tt.imageLock())
		return string(b) == "stopped\n" && err != nil
	})
	// The person can try again.
	tt.ImageSilence = 0
	put(t, filepath.Join(d, "guest"), "exit 0\n")
	if _, err := tt.ImageBuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitImage(t, tt, ImageReady, "")
}

// The Mac started again during the build: the process is gone, and it left no
// exit code. A different process can have its number now.
func TestImageBuildThatStopped(t *testing.T) {
	tt, _ := newImageTart(t)
	if err := os.MkdirAll(tt.imageDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(imageRun{Pid: os.Getpid(), Started: time.Now().Add(-time.Hour)})
	put(t, filepath.Join(tt.imageDir(), "run.json"), string(b))
	put(t, tt.imageLog(), "== clone a -> b\npulling disk\n")
	st := imageStatus(t, tt)
	if st.State != ImageFailed || !strings.Contains(st.Error, "stopped before its end") || st.Phase != "== clone a -> b" {
		t.Fatalf("%+v", st)
	}
}

func TestReadImageLog(t *testing.T) {
	long := strings.Repeat("é", 300)
	for _, c := range []struct{ in, phase, tail string }{
		{"", "", ""},
		{"== one\na\n== two\nb\n\n  c \n", "== two", "b c"},
		{"==> brew\n== part", "== part", ""},
		{"== " + long + "\n", "== " + long[:2*197], ""},
		{"== a\x00b\x1b[2Kc\u202ed\n", "== abcd", ""},
		{"== x\n" + strings.Repeat("012345678\n", 100), "== x", strings.Repeat("012345678 ", 20)[:199]},
	} {
		phase, tail := readImageLog(strings.NewReader(c.in))
		if phase != c.phase || tail != c.tail {
			t.Errorf("%.40q: %q %q", c.in, phase, tail)
		}
	}
}

// The environment wins over vm-image.env, and that file over config.env. An
// empty Maestro version is a value: no Maestro.
func TestImageSettings(t *testing.T) {
	script, _ := filepath.Abs("vmimage/build-image.sh")
	b, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	head, _, ok := strings.Cut(string(b), "\ndie() ")
	if !ok {
		t.Fatal("build-image.sh has no die function")
	}
	d := t.TempDir()
	conf, _ := os.ReadFile("vmimage/config.env")
	put(t, filepath.Join(d, "config.env"), string(conf))
	put(t, filepath.Join(d, "s.sh"), head+"\necho \"$VM_CPU|$VM_MEMORY_MB|$MAESTRO_VERSION|$BASE_IMAGE\"\n")
	if err := os.MkdirAll(filepath.Join(d, ".config", "gc-host"), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(d, ".config", "gc-host", "vm-image.env"), "VM_CPU=6\nVM_MEMORY_MB=9000\nMAESTRO_VERSION=\n")
	cmd := exec.Command("/bin/bash", filepath.Join(d, "s.sh"))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + d, "VM_CPU=2", "BASE_IMAGE=a \"b\" $c"}
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "2|9000||a \"b\" $c\n" {
		t.Fatalf("%q %v", out, err)
	}
}

// The two verbs from the broker to the Mac and back, with a build.
func TestImageVerbs(t *testing.T) {
	tt, d := newImageTart(t)
	os.Remove(filepath.Join(d, "vms", "source"))
	srv, ts := newServer(t)
	srv.OpenTimeout = 5 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{Name: "mini", Version: "abc1234", BrokerAddr: ts.Listener.Addr().String(), Token: "secret-token", CertSHA256: certSHA(ts),
		Runner: tt, PingEvery: 100 * time.Millisecond, Logf: t.Logf}
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, "the agent connects", func() bool { return srv.Connected("mini") })

	info, err := srv.AgentInfo(ctx, "mini")
	if err != nil || info.Version != "abc1234" || info.Old() || !info.Can("image-build") || !info.Can("image-status") || !info.Can("list") {
		t.Fatalf("%+v %v", info, err)
	}
	if st, err := srv.ImageStatus(ctx, "mini"); err != nil || st.State != ImageNone {
		t.Fatalf("%+v %v", st, err)
	}
	if st, err := srv.ImageBuild(ctx, "mini"); err != nil || st.State != ImageBuilding || st.Started.IsZero() {
		t.Fatalf("%+v %v", st, err)
	}
	waitFor(t, "the build fails", func() bool {
		st, err := srv.ImageStatus(ctx, "mini")
		return err == nil && st.State == ImageFailed && strings.Contains(st.Error, "no source")
	})
	// The general gate does not have these verbs.
	if _, err := srv.Gate(ctx, "mini", "image-build", "", 0, 0); err == nil {
		t.Fatal("Gate accepted image-build")
	}
	if _, err := srv.ImageStatus(ctx, "studio"); !errors.As(err, new(*ErrNotConnected)) {
		t.Fatalf("%v", err)
	}
}

// The broker can only ask for the verb: a parameter is refused on the Mac.
func TestImageVerbsHaveNoParameter(t *testing.T) {
	a := &Agent{Runner: &Tart{}}
	for _, verb := range []string{"image-status", "image-build"} {
		if err := a.check(Open{Op: "open", ID: "1", Kind: "gate", Verb: verb}); err != nil {
			t.Errorf("%s: %v", verb, err)
		}
		for _, o := range []Open{{Name: vm}, {Name: "x; y"}, {Cmd: "true"}, {CPU: 4}, {MemoryMB: 8192}, {DiskGB: 100}} {
			o.Op, o.ID, o.Kind, o.Verb = "open", "1", "gate", verb
			if a.check(o) == nil {
				t.Errorf("accepted: %+v", o)
			}
		}
	}
	// A runner that cannot build an image does not say that it can.
	b := &Agent{Runner: &fakeRunner{}}
	if b.check(Open{Kind: "gate", Verb: "image-build"}) == nil || slices.Contains(b.verbs(), "image-build") {
		t.Error("a runner with no image build accepted the verb")
	}
}

// A host agent from before this version: no hello, only pings. Jobs work, and
// the broker does not send it a verb that it does not know.
func TestOldAgent(t *testing.T) {
	srv, ts := newServer(t)
	a := &Agent{Name: "mini", BrokerAddr: ts.Listener.Addr().String(), Token: "secret-token", CertSHA256: certSHA(ts),
		Runner: &fakeRunner{}, Logf: t.Logf}
	ctx := context.Background()
	c, err := a.dial(ctx, ControlPath, url.Values{})
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); c.Close() })
	go func() {
		for c.WriteMessage(ws.TextMessage, []byte(`{"op":"ping"}`)) == nil {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	var newVerbs atomic.Int32
	go func() {
		for {
			_, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			var o Open
			if json.Unmarshal(b, &o) == nil && o.Op == "open" {
				if !gateVerbs[o.Verb] {
					newVerbs.Add(1)
				}
				go a.serve(ctx, o)
			}
		}
	}()
	waitFor(t, "the agent connects", func() bool { return srv.Connected("mini") })
	info, err := srv.AgentInfo(ctx, "mini")
	if err != nil || !info.Old() || info.Version != "" {
		t.Fatalf("%+v %v", info, err)
	}
	for _, f := range []func(context.Context, string) (ImageStatus, error){srv.ImageStatus, srv.ImageBuild} {
		if _, err := f(ctx, "mini"); !errors.As(err, new(*ErrOldAgent)) {
			t.Fatalf("%v", err)
		}
	}
	if out, err := srv.Gate(ctx, "mini", "list", "", 0, 0); err != nil || out == "" {
		t.Fatalf("list: %q %v", out, err)
	}
	if newVerbs.Load() != 0 {
		t.Fatal("the broker sent a new verb to an old agent")
	}
}

// A broker from before this version reads the messages of the host agent and
// ignores all of them. Its operations work with a new host agent.
func TestOldBroker(t *testing.T) {
	result := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+ControlPath, func(w http.ResponseWriter, r *http.Request) {
		c, err := (&ws.Upgrader{}).Upgrade(w, r)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteMessage(ws.TextMessage, []byte(`{"op":"open","id":"1","kind":"gate","verb":"list"}`))
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("GET "+StreamPath, func(w http.ResponseWriter, r *http.Request) {
		c, err := (&ws.Upgrader{}).Upgrade(w, r)
		if err != nil {
			return
		}
		defer c.Close()
		_, b, _ := c.ReadMessage()
		result <- string(b)
	})
	ts := httptest.NewTLSServer(mux)
	defer ts.Close()
	startAgent(t, ts, "mini", "secret-token", certSHA(ts))
	select {
	case got := <-result:
		if got != `{"ok":true,"out":"gc-00000000000000aa running\n"}` {
			t.Fatal(got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no result")
	}
}
