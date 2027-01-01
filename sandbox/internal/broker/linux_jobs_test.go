package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// fakeDocker is a docker program with a list of containers and one of networks.
const fakeDocker = `#!/bin/sh
D=$FAKE_DOCKER
echo "docker $*" >> "$D/log"
[ ! -f "$D/off" ] || exit 1
drop() { f="$D/$1"; shift; for i in "$@"; do grep -vx "$i" "$f" > "$f.new"; mv "$f.new" "$f"; done; }
case "$1 $2" in
  "info --format") cat "$D/root" 2>/dev/null ;;
  "system df") cat "$D/size" 2>/dev/null ;;
  "ps -aq") cat "$D/containers" ;;
  "network ls") cat "$D/networks" ;;
  "network rm") shift 2; drop networks "$@" ;;
  "rm -fv") shift 2; drop containers "$@" ;;
esac
`

// dockerConn is a localConn whose commands find the fake docker program.
type dockerConn struct {
	localConn
	set string
}

func (c dockerConn) Run(ctx context.Context, s string, in io.Reader) ([]byte, error) {
	return c.localConn.Run(ctx, c.set+s, in)
}
func (c dockerConn) Start(s string) (VMProc, error) { return c.localConn.Start(c.set + s) }

// dockerFixture gives the folder of a fake docker program with one container and
// one network of a different person, and the connection to its machine.
func dockerFixture(t *testing.T, home string) (string, dockerConn) {
	t.Helper()
	dir, bin := t.TempDir(), t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "docker"), []byte(fakeDocker), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "containers"), []byte("old-container\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "networks"), []byte("old-network\n"), 0o644))
	return dir, dockerConn{localConn{home}, "export FAKE_DOCKER='" + dir + "' PATH='" + bin + "':\"$PATH\"\n"}
}

func fileText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return string(b)
}

const leaveInDocker = `echo job-container >> "$FAKE_DOCKER/containers"; echo job-network >> "$FAKE_DOCKER/networks"`

// A Linux job gets the repository and gives its results as a macOS job does. The
// containers and networks that it leaves go away, and those of others stay.
func TestALinuxJobEndToEnd(t *testing.T) {
	home, mk := vmJobFixture(t)
	d, conn := dockerFixture(t, home)
	run := func(id, cmd string) (int, string) {
		t.Helper()
		jr := mk(id, "i1", cmd)
		jr.spec.OS = osLinux
		var log strings.Builder
		code, err := runJobOnConn(context.Background(), conn, jr, &log)
		must(t, err)
		return code, log.String()
	}
	code, log := run("0123456789abcdef", leaveInDocker+`; cat a.txt; exit 3`)
	if code != 3 || !strings.Contains(log, "one\n") || !strings.Contains(log, "== linux job 0123456789abcdef: exit 3") || strings.Contains(log, "macos job") {
		t.Fatalf("exit %d, log:\n%s", code, log)
	}
	if !strings.Contains(log, "removed the containers and networks that the job left") ||
		fileText(t, filepath.Join(d, "containers")) != "old-container\n" || fileText(t, filepath.Join(d, "networks")) != "old-network\n" {
		t.Fatalf("containers %q, log:\n%s", fileText(t, filepath.Join(d, "containers")), log)
	}

	if l, err := os.ReadDir(filepath.Join(home, "gc-jobs", "tmp")); err != nil || len(l) != 0 {
		t.Fatalf("files that stay: %v %v", l, err)
	}

	// While a different job runs, a new container can be of that job.
	active := filepath.Join(home, "gc-jobs", "active", "2222222222222222")
	mark := exec.Command("bash", "-c", vmBoot+`; printf '%s\n%s\n%s\n' "$1" "$BOOT" none > "$2"`, "mark", strconv.Itoa(os.Getpid()), active)
	if out, err := mark.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if code, log = run("1123456789abcdef", leaveInDocker); code != 0 || strings.Contains(log, "removed the containers") ||
		!strings.Contains(fileText(t, filepath.Join(d, "containers")), "job-container") {
		t.Fatalf("exit %d, log:\n%s", code, log)
	}
	must(t, os.Remove(active))

	// Docker did not answer before the command: nothing is known, so all stays.
	must(t, os.WriteFile(filepath.Join(d, "off"), nil, 0o644))
	must(t, os.WriteFile(filepath.Join(d, "log"), nil, 0o644))
	if code, log = run("3123456789abcdef", `rm "$FAKE_DOCKER/off"`); code != 0 || strings.Contains(fileText(t, filepath.Join(d, "log")), " rm ") {
		t.Fatalf("exit %d, log:\n%s\n%s", code, log, fileText(t, filepath.Join(d, "log")))
	}
}

// git in a Linux job reads the private repositories of GitHub with the token of
// the job, and the token is in no file.
func TestTheGitOfALinuxJobHasTheToken(t *testing.T) {
	x := exec.Command("bash", "-c", linuxGit+"\ngit config --list --show-origin | grep -c secret-token\n"+
		`printf 'protocol=https\nhost=github.com\n\n' | git credential fill`)
	x.Dir = t.TempDir()
	x.Env = append(os.Environ(), "HOME="+x.Dir, "GH_TOKEN=secret-token")
	out, _ := x.CombinedOutput()
	if s := string(out); !strings.HasPrefix(s, "0\n") || !strings.Contains(s, "password=secret-token\n") {
		t.Fatalf("%s", s)
	}
}

func TestTheSpecOfALinuxJob(t *testing.T) {
	ok := testSpec
	ok.OS = osLinux
	must(t, checkSpec(&ok))
	plan := JobSpec{OS: osLinux, Repo: ok.Repo, Base: ok.Base, Test: &TestSpec{Plan: "p.yml"}}
	if err := checkSpec(&plan); err == nil || !strings.Contains(err.Error(), "needs macOS") {
		t.Fatalf("%v", err)
	}
	bad := testSpec
	bad.OS = "windows"
	if err := checkSpec(&bad); err == nil {
		t.Fatal("an unknown system")
	}
}

// Each system has its own places: a job waits only for a computer of its system.
func TestJobsGoToAComputerOfTheirSystem(t *testing.T) {
	s, be, wd, _ := jobFixture(t)
	s.mu.Lock()
	s.Pool.Hosts[1].OS = osLinux // mini is a Mac, and studio a Linux machine
	s.mu.Unlock()
	grant := func(issue string) string {
		return s.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: issue},
			Workdir: wd, Linux: true, UID: os.Getuid(), GID: os.Getgid()})
	}
	submit := func(tok, system string) Job {
		t.Helper()
		sp := testSpec
		sp.OS = system
		j, err := s.Submit(tok, sp, nil)
		must(t, err)
		return j
	}
	i1, i2, i3 := grant("i1"), grant("i2"), grant("i3")
	mac := submit(i1, "")
	if id := waitStarted(t, be); id != mac.ID {
		t.Fatalf("%s started", id)
	}
	mac2 := submit(i2, "")
	queuedAt(t, s, i2, mac2.ID, 1)
	linux := submit(i3, osLinux)
	if id := waitStarted(t, be); id != linux.ID {
		t.Fatalf("%s started; the Linux machine was free", id)
	}
	if j, _ := s.Wait(context.Background(), i3, linux.ID, 0); j.Host != "studio" || j.OS != osLinux {
		t.Fatalf("%+v", j)
	}
	// The same command for the other system is a different job.
	linux2 := submit(i2, osLinux)
	queuedAt(t, s, i2, mac2.ID, 1)
	be.ch(linux.ID) <- 0
	if id := waitStarted(t, be); id != linux2.ID {
		t.Fatalf("%s started", id)
	}
	be.ch(mac.ID) <- 0
	if id := waitStarted(t, be); id != mac2.ID {
		t.Fatalf("%s started", id)
	}
	be.ch(linux2.ID) <- 0
	be.ch(mac2.ID) <- 0
}

// An agent needs the permission for each system.
func TestThePermissionForLinuxJobs(t *testing.T) {
	s, be, wd, _ := jobFixture(t)
	s.Pool.Hosts[1].OS = osLinux
	try := func(g JobGrant, system string) error {
		g.Key, g.Workdir, g.UID, g.GID = key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i" + system}, wd, os.Getuid(), os.Getgid()
		sp := testSpec
		sp.OS = system
		j, err := s.Submit(s.Grant(g), sp, nil)
		if err == nil {
			waitStarted(t, be)
			be.ch(j.ID) <- 0
		}
		return err
	}
	var je *JobError
	if err := try(JobGrant{}, osLinux); !errors.As(err, &je) || je.Status != 403 || !strings.Contains(err.Error(), "Linux jobs") {
		t.Fatalf("%v", err)
	}
	if err := try(JobGrant{NoMacOS: true, Linux: true}, ""); !errors.As(err, &je) || je.Status != 403 || !strings.Contains(err.Error(), "macOS jobs") {
		t.Fatalf("%v", err)
	}
	must(t, try(JobGrant{NoMacOS: true, Linux: true}, osLinux))
	must(t, try(JobGrant{}, ""))
}

// The agents of a Linux machine get linux-run from its first join, and no
// macOS jobs. The agents of .env are only for the Macs.
func TestTheAgentsOfALinuxMachine(t *testing.T) {
	f := newMacFix(t, nil, "")
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	m.cfg.JobsURL = "http://192.168.215.1:18081"
	m.Jobs = &JobService{Pool: f.s.Pool}
	m.JobAgents, m.LinuxJobAgents = f.s.CanSendJobs, f.s.CanSendLinuxJobs
	skills := &SkillService{Macs: f.s.Capacity, CanSendJobs: m.JobAgents, LinuxMachines: f.s.LinuxCapacity, CanSendLinuxJobs: m.LinuxJobAgents}
	try := func(agent string, wantMac, wantLinux bool) {
		t.Helper()
		g, err := m.Jobs.GrantOf(regexp.MustCompile(`GC_JOBS_TOKEN='([0-9a-f]+)'`).FindStringSubmatch(runEnv(t, m, fs, agent))[1])
		must(t, err)
		var names []string
		for _, sk := range skills.ForRun(agentReq(agent), false) {
			names = append(names, sk.Name)
		}
		if g.NoMacOS == wantMac || g.Linux != wantLinux || slices.Contains(names, "macos-run") || slices.Contains(names, "linux-run") != wantLinux {
			t.Fatalf("%s: %+v %v", agent, g, names)
		}
	}
	must(t, f.s.Add(MacSettings{Name: "box", OS: osLinux, Agents: []string{"Leo"}, Jobs: 2}))
	if n, _ := f.s.LinuxCapacity(); n != 0 {
		t.Fatal("a machine that did not join counts")
	}
	_, err := f.s.Join("box")
	must(t, err)
	try("Leo", false, true)
	try("Max", false, false)
	try("Env Agent", true, false)
	if n, jobs := f.s.LinuxCapacity(); n != 1 || jobs != 2 {
		t.Fatalf("%d %d", n, jobs)
	}
	if n, _, _ := f.s.Capacity(); n != 0 {
		t.Fatal("a Linux machine counts as a Mac")
	}
	if h := f.s.Pool.Macs(); len(h) != 1 || h[0].OS != osLinux || h[0].Jobs != 2 {
		t.Fatalf("%+v", h)
	}
	if AgentSet(f.s.JobAgents())(wire.RunRequest{Key: key.Key{Platform: key.PlatformMultica, Agent: "Leo"}}) {
		t.Fatal("an agent of the Linux machine can send macOS jobs")
	}
}

var linuxCommandRe = regexp.MustCompile(`^curl -q --noproxy '\*' -fsSk --pinnedpubkey 'sha256//[A-Za-z0-9+/]{43}=' https://192\.0\.2\.20:8093/join-linux\.sh \| bash -s -- ([0-9A-Z]{4}-[0-9A-Z]{4})$`)

// A Linux machine joins with its own script and program. Its code is not good on
// a Mac, and the code of a Mac is not good on a Linux machine.
func TestALinuxMachineJoins(t *testing.T) {
	f := newJoinFix(t, envMacs, filepath.Join(t.TempDir(), "macs.json"))
	script := fileText(t, "../../../linux/join.sh")
	must(t, os.WriteFile(filepath.Join(f.j.Files, "join-linux.sh"), []byte(script), 0o644))
	must(t, os.WriteFile(filepath.Join(f.j.Files, "gc-host-linux-amd64"), []byte("program"), 0o755))
	if status, v := f.api("POST", "/api/macs", `{"name":"mini","os":"linux","agents":["Leo"]}`); status != 409 {
		t.Fatalf("the name of a Mac of .env: %d %v", status, v)
	}
	if status, v := f.api("POST", "/api/macs", `{"name":"box","os":"plan9","agents":["Leo"]}`); status != 400 {
		t.Fatalf("%d %v", status, v)
	}
	if status, v := f.api("POST", "/api/macs", `{"name":"box","os":"linux","agents":[]}`); status != 400 || !strings.Contains(v["error"], "Linux jobs") {
		t.Fatalf("%d %v", status, v)
	}
	newCode := func(path, body string) string {
		t.Helper()
		status, v := f.api("POST", path, body)
		m := linuxCommandRe.FindStringSubmatch(v["command"])
		if status != 200 || m == nil {
			t.Fatalf("%d %v", status, v)
		}
		return m[1]
	}
	code := newCode("/api/macs", `{"name":"box","os":"linux","agents":["Leo"]}`)
	status, got := f.mac("GET", "/join-linux.sh", "")
	if status != 200 || !strings.Contains(got, "address='"+f.j.addr()+"'\n") || strings.Contains(got, "__") {
		t.Fatalf("join-linux.sh: %d", status)
	}
	if status, b := f.mac("GET", "/v1/join/gc-host-linux-amd64", ""); status != 200 || b != "program" {
		t.Fatalf("%d %q", status, b)
	}
	if status, text := f.mac("POST", "/v1/join", `{"code":"`+code+`"}`); status != 409 || !strings.Contains(text, "different type of computer") {
		t.Fatalf("the join of a Mac: %d %s", status, text)
	}
	code = newCode("/api/macs/box/code", "")
	status, text := f.mac("POST", "/v1/join", `{"code":"`+code+`","os":"linux"}`)
	var a joinAnswer
	if status != 200 || json.Unmarshal([]byte(text), &a) != nil || a.Name != "box" {
		t.Fatalf("%d", status)
	}
	f.agent(a)
	if m, _ := f.s.Store.get("box"); m.OS != osLinux || m.TokenSHA256 != hashOf(a.Token) {
		t.Fatalf("%+v", m)
	}
	if status, _ := f.mac("POST", "/v1/join", `{"code":"`+f.code("air", "")+`","os":"linux"}`); status != 409 {
		t.Fatalf("the code of a Mac on a Linux machine: %d", status)
	}
}

// The check of a new Linux machine is one job. It needs no VM image and no
// sample, and the optional part macos of the setup does not see the machine.
func TestTheCheckOfALinuxMachine(t *testing.T) {
	f := newCheckFix(t)
	must(t, f.svc.Add(MacSettings{Name: "box", OS: osLinux, Agents: []string{"Leo"}}))
	f.fakeOnline()
	_, err := f.svc.Join("box")
	must(t, err)
	if len(f.c.stepsOf("box")) != 4 {
		t.Fatalf("%s", f.states("box"))
	}
	if s := f.step("box", stepMacOnline); strings.Contains(s.Say+s.Detail, "Mac") {
		t.Fatalf("%+v", s)
	}
	f.online("box", true)
	jr := f.job()
	if jr.spec.Cmd != linuxCheckCmd || jr.spec.OS != osLinux || jr.job.Host != "box" {
		t.Fatalf("%+v", jr.spec)
	}
	f.exec.release <- 1
	if s := f.wait("box", stepMacFirstJob, stepFailed, linuxCheckCmd); strings.Contains(s.Detail+s.Say, "Mac") {
		t.Fatalf("%+v", s)
	}
	if f.c.Listed() || f.c.Part() != nil {
		t.Fatal("the setup shows a Linux machine as a Mac")
	}
	if status, b := f.check("box", "image"); status != http.StatusBadRequest {
		t.Fatalf("%d %s", status, b)
	}
	if status, b := f.check("box", "job"); status != http.StatusAccepted {
		t.Fatalf("%d %s", status, b)
	}
	f.job()
	f.exec.release <- 0
	f.wait("box", stepMacFirstJob, stepDone, "The job docker version passed.")
	if f.macs.built() != 0 || f.states("box") != "done done done done" {
		t.Fatalf("%d builds, %s", f.macs.built(), f.states("box"))
	}
	f.restart()
	if f.states("box") != "done done done done" {
		t.Fatalf("after a start: %s", f.states("box"))
	}
}

// The texts about a Mac have no Mac in them for a Linux machine.
func TestTheWordsForALinuxMachine(t *testing.T) {
	for _, text := range append(slices.Collect(func(yield func(string) bool) {
		for _, v := range faultText {
			if !yield(v) {
				return
			}
		}
	}), errMacGone.Error(), errNoRoom.Error(), cause{fault: faultDiskFull}.ownText(), cause{fault: faultProcLimit}.ownText(), "fault of the Mac: x. The broker ran the job 2 times") {
		if got := says(osLinux, text); strings.Contains(got, "Mac") || strings.Contains(got, "macOS") || strings.Contains(got, " VM") {
			if text != faultText[faultSimulator] {
				t.Errorf("%q", got)
			}
		}
		if says("", text) != text {
			t.Errorf("a text for a Mac changed: %q", text)
		}
	}
}
