package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// macFix is a MacService with the TLS server for the host agents.
type macFix struct {
	s     *MacService
	ts    *httptest.Server
	state string
}

// newMacFix starts a MacService. The token of a Mac of env is "env-<name>".
func newMacFix(t *testing.T, env []MacSettings, file string) *macFix {
	t.Helper()
	tokens := map[string][sha256.Size]byte{}
	for _, m := range env {
		tokens[m.Name] = hostlink.TokenHash("env-" + m.Name)
	}
	f := &macFix{state: filepath.Join(t.TempDir(), "tart")}
	link := &hostlink.Server{Tokens: tokens, OpenTimeout: 2 * time.Second}
	f.s = &MacService{Env: env, EnvAgents: []string{"Env Agent"}, Default: MacSettings{CPU: 4, MemoryMB: 8192},
		Store: &MacStore{File: file}, Pool: &TartPool{}, Link: link, StateDir: f.state,
		Platforms: NewPlatforms(fakeIssues{}), IdleStop: time.Hour, CleanEvery: time.Hour}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f.s.Start(ctx)
	f.ts = httptest.NewTLSServer(link.Handler())
	t.Cleanup(f.ts.Close)
	return f
}

func hashOf(token string) string {
	h := hostlink.TokenHash(token)
	return hex.EncodeToString(h[:])
}

// pool gives the Macs of the pool as "name jobs/plans/lanes state-folder".
func (f *macFix) pool() []string {
	var out []string
	for _, h := range f.s.Pool.Macs() {
		rel, _ := filepath.Rel(filepath.Dir(f.state), h.M.cfg.StateDir)
		out = append(out, strings.Join([]string{h.Name, strconv.Itoa(h.Jobs) + "/" + strconv.Itoa(h.Plans) + "/" + strconv.Itoa(h.Lanes), rel}, " "))
	}
	return out
}

func (f *macFix) wantPool(t *testing.T, want ...string) {
	t.Helper()
	if got := f.pool(); !slices.Equal(got, want) {
		t.Fatalf("pool:\n got %q\nwant %q", got, want)
	}
}

func agentReq(name string) wire.RunRequest {
	r := req("/work/ws/a/b/workdir")
	r.AgentName = name
	return r
}

var envMacs = []MacSettings{{Name: "mini"}, {Name: "studio", MemoryMB: 12288, DiskGB: 200, Jobs: 2, Plans: 3, Lanes: 2}}

// With no saved Mac, all is as the values of .env say.
func TestMacsOfTheEnvironmentOnly(t *testing.T) {
	file := filepath.Join(t.TempDir(), "macs.json")
	f := newMacFix(t, envMacs, file)
	// The first name has the state folder with no name in it.
	f.wantPool(t, "mini 0/0/0 tart", "studio 2/3/2 tart/studio")
	if m, p, gb := f.s.Capacity(); m != 2 || p != 4 || gb != 8 {
		t.Fatalf("capacity %d %d %d", m, p, gb)
	}
	if !f.s.CanSendJobs(agentReq("env agent")) || f.s.CanSendJobs(agentReq("Leo")) {
		t.Fatal("the agents are not those of .env")
	}
	for name, want := range map[string][3]int{"mini": {4, 8192, 0}, "studio": {4, 12288, 200}} {
		if v := f.s.settings(name); [3]int{v.CPU, v.MemoryMB, v.DiskGB} != want {
			t.Fatalf("%s: %+v", name, v)
		}
	}
	// A person cannot remove a Mac of .env on the page.
	var bad errBadInput
	if err := f.s.Remove("mini"); !errors.As(err, &bad) {
		t.Fatalf("%v", err)
	}
	f.wantPool(t, "mini 0/0/0 tart", "studio 2/3/2 tart/studio")
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("a file with no saved Mac: %v", err)
	}
}

func TestMacsOfTheStoreOnly(t *testing.T) {
	file := filepath.Join(t.TempDir(), "macs.json")
	must(t, (&MacStore{File: file}).Put(MacSettings{Name: "air", TokenSHA256: hashOf("page"), Agents: []string{"Leo"}, MemoryMB: 16384, Plans: 2}))
	f := newMacFix(t, nil, file)
	// Its state folder always has its name.
	f.wantPool(t, "air 0/2/0 tart/air")
	if m, p, gb := f.s.Capacity(); m != 1 || p != 2 || gb != 16 {
		t.Fatalf("capacity %d %d %d", m, p, gb)
	}
	if !f.s.CanSendJobs(agentReq("Leo")) || f.s.CanSendJobs(agentReq("Max")) {
		t.Fatal("the agents are not those of the Mac")
	}
	startHostAgent(t, f.s.Link, f.ts, "air", "page")
}

// A Mac can be in .env and in the store. The saved values win, a value that is
// not saved comes from .env, and the two tokens are good.
func TestMacInTheEnvironmentAndTheStore(t *testing.T) {
	file := filepath.Join(t.TempDir(), "macs.json")
	f := newMacFix(t, envMacs, file)
	stop, _ := startHostAgent(t, f.s.Link, f.ts, "studio", "env-studio")
	info, err := f.s.Link.AgentInfo(context.Background(), "studio")
	must(t, err)
	must(t, f.s.Put(MacSettings{Name: "studio", TokenSHA256: hashOf("page"), Agents: []string{"all"}, CPU: 8, Jobs: 1}))
	must(t, f.s.Put(MacSettings{Name: "mini", Plans: 2}))
	want := []string{"mini 0/2/0 tart", "studio 1/3/2 tart/studio"}
	f.wantPool(t, want...)
	if v := f.s.settings("studio"); v.CPU != 8 || v.MemoryMB != 12288 || v.DiskGB != 200 {
		t.Fatalf("%+v", v)
	}
	if !f.s.CanSendJobs(agentReq("Leo")) {
		t.Fatal("all: each agent can send jobs")
	}
	// The host agent with the token of .env kept its connection.
	if got, err := f.s.Link.AgentInfo(context.Background(), "studio"); err != nil || got.Version != info.Version {
		t.Fatalf("%+v %v", got, err)
	}
	stop()
	waitUntil(t, "the first agent ends", func() bool { return !f.s.Link.Connected("studio") })
	startHostAgent(t, f.s.Link, f.ts, "studio", "page")

	// The next broker start gives the same Macs.
	newMacFix(t, envMacs, file).wantPool(t, want...)

	// Without the saved values, the Mac is as in .env again.
	must(t, f.s.Remove("studio"))
	f.wantPool(t, "mini 0/2/0 tart", "studio 2/3/2 tart/studio")
	waitUntil(t, "the agent with the removed token ends", func() bool { return !f.s.Link.Connected("studio") })
	startHostAgent(t, f.s.Link, f.ts, "studio", "env-studio")
}

func waitUntil(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

// A person adds a Mac while the broker runs, changes it, and removes it. A job
// that runs on it stops the remove, not the change.
func TestMacAddedChangedAndRemovedAtRunTime(t *testing.T) {
	f := newMacFix(t, nil, filepath.Join(t.TempDir(), "macs.json"))
	wd := t.TempDir()
	be := newBlockExec()
	jobs := &JobService{Pool: f.s.Pool, Exec: be.exec, Tick: 5 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { jobs.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; jobs.Drain() })
	tok := jobs.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"}, Workdir: wd, UID: os.Getuid(), GID: os.Getgid()})
	j, err := jobs.Submit(tok, testSpec, nil)
	must(t, err)

	// The Mac has no token before it joins. Then the job starts.
	must(t, f.s.Put(MacSettings{Name: "air"}))
	must(t, f.s.Put(MacSettings{Name: "air", TokenSHA256: hashOf("page")}))
	f.wantPool(t, "air 0/0/0 tart/air")
	_, tart := startHostAgent(t, f.s.Link, f.ts, "air", "page")
	waitStarted(t, be)

	must(t, f.s.Put(MacSettings{Name: "air", Jobs: 2, CPU: 6, MemoryMB: 10240}))
	var busy errBusy
	if err := f.s.Remove("air"); !errors.As(err, &busy) {
		t.Fatalf("remove with a job: %v", err)
	}
	f.wantPool(t, "air 2/0/0 tart/air")
	if !f.s.Link.Connected("air") || macNames(f.s.Store.List()) != "air" {
		t.Fatal("a remove that was refused changed something")
	}
	be.ch(j.ID) <- 0
	if j, err = jobs.Wait(ctx, tok, j.ID, 3*time.Second); err != nil || j.State != JobPassed || j.Host != "air" {
		t.Fatalf("%+v %v", j, err)
	}

	// The next new VM has the new values, and the clean-up knows the Mac.
	tm := f.s.Pool.Macs()[0].M
	must(t, tm.withVM(ctx, key.BuildVM(), 0, func(VMConn) error { return nil }))
	must(t, f.s.CleanUp(ctx, time.Now().Add(2*time.Hour)))
	calls, _ := os.ReadFile(filepath.Join(tart, "calls"))
	name := vmName(key.BuildVM().ID())
	if !strings.Contains(string(calls), "set "+name+" --cpu 6 --memory 10240\n") || !strings.Contains(string(calls), "stop --timeout 60 "+name) {
		t.Fatalf("calls:\n%s", calls)
	}

	must(t, f.s.Remove("air"))
	f.wantPool(t)
	if f.s.Link.Connected("air") || len(f.s.Store.List()) != 0 {
		t.Fatal("the removed Mac is there")
	}
	if err := f.s.Remove("air"); !errors.Is(err, errNone) {
		t.Fatalf("second remove: %v", err)
	}
	must(t, f.s.CleanUp(ctx, time.Now()))

	// The same name can come again.
	must(t, f.s.Put(MacSettings{Name: "air", TokenSHA256: hashOf("page 2")}))
	f.wantPool(t, "air 0/0/0 tart/air")
	startHostAgent(t, f.s.Link, f.ts, "air", "page 2")
}

// A write that fails changes no Mac.
func TestMacServiceWriteFails(t *testing.T) {
	d := t.TempDir()
	f := newMacFix(t, nil, filepath.Join(d, "dir", "macs.json"))
	must(t, f.s.Put(MacSettings{Name: "air", TokenSHA256: hashOf("page")}))
	startHostAgent(t, f.s.Link, f.ts, "air", "page")
	must(t, os.RemoveAll(filepath.Join(d, "dir")))
	must(t, os.WriteFile(filepath.Join(d, "dir"), nil, 0o600))
	if f.s.Put(MacSettings{Name: "air", Jobs: 2}) == nil || f.s.Put(MacSettings{Name: "studio"}) == nil || f.s.Remove("air") == nil {
		t.Fatal("no error")
	}
	f.wantPool(t, "air 0/0/0 tart/air")
	if !f.s.Link.Connected("air") {
		t.Fatal("the Mac lost its connection")
	}
}

// An agent that a person adds to a Mac can send jobs at its next run, and that
// run gets the skill.
func TestAnAgentOfAMacCanSendJobsAtTheNextRun(t *testing.T) {
	f := newMacFix(t, nil, "")
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	m.cfg.JobsURL = "http://192.168.215.1:18081"
	m.Jobs = &JobService{Pool: f.s.Pool}
	m.JobAgents = f.s.CanSendJobs
	skills := &SkillService{Macs: f.s.Capacity, CanSendJobs: m.JobAgents}
	try := func(want bool) {
		t.Helper()
		env := runEnv(t, m, fs, "Leo")
		g, err := m.Jobs.GrantOf(regexp.MustCompile(`GC_JOBS_TOKEN='([0-9a-f]+)'`).FindStringSubmatch(env)[1])
		must(t, err)
		has := false
		for _, sk := range skills.ForRun(agentReq("Leo"), false) {
			has = has || sk.Name == "macos-run"
		}
		if g.NoMacOS == want || has != want {
			t.Fatalf("want %t: grant %+v, skill %t", want, g, has)
		}
	}
	must(t, f.s.Put(MacSettings{Name: "air"}))
	_, err := f.s.Join("air")
	must(t, err)
	try(false)
	must(t, f.s.Put(MacSettings{Name: "air", Agents: []string{"Leo"}}))
	try(true)
	must(t, f.s.Remove("air"))
	try(false)
}

// A Mac that is only added can take no job. So the skill comes with its first
// join, and the plan of the skills hears of it. A Mac of .env always counts.
func TestAMacCountsForTheSkillAfterItsFirstJoin(t *testing.T) {
	f := newMacFix(t, nil, filepath.Join(t.TempDir(), "macs.json"))
	changed := 0
	f.s.Changed = func() { changed++ }
	want := func(macs, plans, memoryGB, changes int) {
		t.Helper()
		if m, p, gb := f.s.Capacity(); m != macs || p != plans || gb != memoryGB || changed != changes {
			t.Fatalf("got %d %d %d, %d changes; want %d %d %d, %d", m, p, gb, changed, macs, plans, memoryGB, changes)
		}
	}
	join := func(name string) {
		t.Helper()
		_, err := f.s.Join(name)
		must(t, err)
	}
	must(t, f.s.Add(MacSettings{Name: "air", Agents: []string{"Leo"}, MemoryMB: 4096, Plans: 2}))
	want(0, 0, 8, 1)
	join("air")
	want(1, 2, 4, 2)
	join("air") // a second join changes nothing for the skill
	want(1, 2, 4, 2)
	must(t, f.s.Add(MacSettings{Name: "pro", Agents: []string{"Leo"}, MemoryMB: 2048}))
	want(1, 2, 4, 3)

	// The page has values for a Mac of .env, and it never joined with a code.
	f = newMacFix(t, envMacs, filepath.Join(t.TempDir(), "macs.json"))
	must(t, f.s.Put(MacSettings{Name: "mini", Plans: 2}))
	if m, p, _ := f.s.Capacity(); m != 2 || p != 5 {
		t.Fatalf("the Macs of .env: %d %d", m, p)
	}
}

// The list of the Macs is not readable at a broker start. A job that ran on
// one of its Macs does not go away without a word.
func TestARunningJobOfAnUnknownMacIsInTheLog(t *testing.T) {
	logs := captureLog(t)
	file := filepath.Join(t.TempDir(), "macs.json")
	must(t, os.WriteFile(file, []byte("{"), 0o600))
	f := newMacFix(t, nil, file)
	wd, id := t.TempDir(), "0123456789abcdef"
	mkJobDir(t, wd, id)
	s := &JobService{Pool: f.s.Pool, StateDir: t.TempDir()}
	s.init()
	s.jobs[id] = &jobRun{job: Job{ID: id, State: JobRunning, Host: "air", Dir: filepath.Join(wd, jobsDirName, id)}, spec: testSpec,
		grant: JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"}, Workdir: wd, UID: os.Getuid(), GID: os.Getgid()}}
	s.save()
	next := &JobService{Pool: f.s.Pool, StateDir: s.StateDir}
	next.Restore(context.Background())
	if j := readResult(t, wd, id); j.State != JobFailed {
		t.Fatalf("%+v", j)
	}
	out := logs.String()
	if !strings.Contains(out, "macOS job "+id+" ran on the Mac air") || !strings.Contains(out, file+".bad") {
		t.Fatalf("log:\n%s", out)
	}
}
