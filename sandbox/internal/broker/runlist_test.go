package broker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// listFixture is a broker with one active run that is in the list, and the
// parts that the next broker uses.
type listFixture struct {
	gone   []string // of the last next
	t      *testing.T
	fs     *fakeSandboxes
	file   string
	home   string
	work   string
	secret string
	run    Run
	jobTok string
	ghTok  string
}

func (f *listFixture) workdir() string { return filepath.Join(f.work, "ws/a/b/workdir") }

func (f *listFixture) manager() *Manager {
	f.t.Helper()
	m := NewManager(f.fs, Config{Image: "img:1", SecretsDir: f.secret, HomeRoot: f.home, WorkRoot: f.work, EvalSymlinks: noLinks,
		SandboxUID: os.Getuid(), SandboxGID: os.Getgid(), JobsURL: "http://192.168.215.1:18081", RunsFile: f.file})
	p, err := NewGitHubProxy(nil)
	must(f.t, err)
	m.GitHub, m.GitHubAgents = p, GitHubProxyAgents([]string{"all"})
	m.Jobs, m.JobAgents = &JobService{}, AgentSet([]string{"My Agent"})
	return m
}

// next is the broker after a stop, as main starts it.
func (f *listFixture) next() (*Manager, []Run) {
	f.t.Helper()
	m := f.manager()
	must(f.t, m.CleanStaleEnv())
	must(f.t, m.Rebuild(context.Background()))
	runs, gone := m.RestoreRuns(context.Background())
	f.gone = gone
	return m, runs
}

func newListFixture(t *testing.T) (*listFixture, *Manager) {
	t.Helper()
	f := &listFixture{t: t, fs: &fakeSandboxes{}, home: t.TempDir(), work: t.TempDir(), secret: t.TempDir()}
	must(t, os.MkdirAll(f.workdir(), 0o755))
	f.file = filepath.Join(f.home, ".runs", "state.json")
	must(t, os.WriteFile(filepath.Join(f.secret, "claude_oauth_token"), []byte("cc-tok"), 0o600))
	must(t, os.WriteFile(filepath.Join(f.secret, "gh_pat"), []byte("gh-tok"), 0o600))
	m := f.manager()
	run, err := m.StartRun(context.Background(), req(f.workdir()))
	must(t, err)
	f.run = run
	env := ""
	for _, u := range f.fs.uploads {
		if strings.HasSuffix(u.path, run.ID+".env") {
			env = u.data
		}
	}
	find := func(re string) string {
		s := regexp.MustCompile(re).FindStringSubmatch(env)
		if s == nil {
			t.Fatalf("no %s in the env file", re)
		}
		return s[1]
	}
	f.jobTok, f.ghTok = find(`GC_JOBS_TOKEN='([0-9a-f]+)'`), find(`GC_GH_PROXY='http://x:([0-9a-f]+)@`)
	if !m.SetSession(run.ID, "session-1") {
		t.Fatal("SetSession: false")
	}
	c := f.fs.creates[0]
	f.fs.list = []SandboxInfo{{ID: run.SandboxID, State: "Running", Metadata: c.Metadata, CreatedAt: time.Now()}}
	return f, m
}

func TestRunListHasNoToken(t *testing.T) {
	f, _ := newListFixture(t)
	b, err := os.ReadFile(f.file)
	must(t, err)
	for _, s := range []string{f.jobTok, f.ghTok, "gh-tok", "cc-tok"} {
		if strings.Contains(string(b), s) {
			t.Fatalf("the list has the token %q", s)
		}
	}
	if !strings.Contains(string(b), tokenHash(f.jobTok)) || !strings.Contains(string(b), `"session-1"`) {
		t.Fatalf("list %s", b)
	}
	st, err := os.Stat(f.file)
	must(t, err)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
}

func TestRunListNextBrokerKnowsTheRun(t *testing.T) {
	f, _ := newListFixture(t)
	m, runs := f.next()
	if len(runs) != 1 || runs[0].ID != f.run.ID || runs[0].Session != "session-1" || runs[0].Key != testKey || runs[0].Program != "claude" {
		t.Fatalf("runs %+v", runs)
	}
	run, ok, err := m.AttachRun(context.Background(), f.run.ID)
	if err != nil || !ok || run.Endpoint.Addr != "execd-"+f.run.SandboxID {
		t.Fatalf("attach: %+v %v %v", run, ok, err)
	}
	g, err := m.Jobs.GrantOf(f.jobTok)
	if err != nil || g.Key != testKey || g.Workdir != f.workdir() || g.GHToken != "" || g.AgentName != "My Agent" || g.NoMacOS {
		t.Fatalf("job token: %+v %v", g, err)
	}
	if _, err := m.Jobs.GrantOf(tokenHash(f.jobTok)); err == nil {
		t.Fatal("the hash in the list is a token")
	}
	if v := m.GHTokenFor(g.Key, g.AgentName, "o/r"); v != "gh-tok" {
		t.Fatalf("the token for a job: %q", v)
	}
	if c, err := m.GitHub.grants[tokenHash(f.ghTok)].from.Pick(context.Background(), "o/r"); err != nil || c.Token != "gh-tok" {
		t.Fatalf("GitHub token: %+v %v", c, err)
	}
	// The sandbox trusts the CA of the new proxy.
	last := f.fs.uploads[len(f.fs.uploads)-1]
	if last.path != githubCAPath || last.data != string(m.GitHub.CAPEM()) || last.id != f.run.SandboxID {
		t.Fatalf("CA upload %s in %s", last.path, last.id)
	}

	// The end of the run ends all of this.
	m.EndRun(f.run.ID)
	if _, err := m.Jobs.GrantOf(f.jobTok); err == nil {
		t.Fatal("the job token is good after the end of the run")
	}
	if len(m.GitHub.grants) != 0 {
		t.Fatal("the GitHub token is good after the end of the run")
	}
	if _, runs := f.next(); len(runs) != 0 {
		t.Fatalf("the run is in the list after its end: %+v", runs)
	}
}

func TestRunListKeepsTheSandbox(t *testing.T) {
	f, _ := newListFixture(t)
	m, _ := f.next()
	gc := NewGC(m, nil, time.Minute)
	must(t, gc.Tick(context.Background(), time.Now().Add(100*time.Hour)))
	if len(f.fs.pauses)+len(f.fs.deletes) != 0 {
		t.Fatalf("pauses %v deletes %v", f.fs.pauses, f.fs.deletes)
	}
	m.EndRun(f.run.ID)
	must(t, gc.Tick(context.Background(), time.Now().Add(100*time.Hour)))
	if len(f.fs.deletes) != 1 {
		t.Fatalf("deletes after the end of the run: %v", f.fs.deletes)
	}
}

func TestRunListKeepsTheEnvFile(t *testing.T) {
	f, _ := newListFixture(t)
	dir := filepath.Join(f.home, testKey.ID(), ".gc")
	must(t, os.MkdirAll(dir, 0o700))
	mine, other := filepath.Join(dir, f.run.ID+".env"), filepath.Join(dir, "old.env")
	must(t, os.WriteFile(mine, nil, 0o600))
	must(t, os.WriteFile(other, nil, 0o600))
	f.next()
	if _, err := os.Stat(mine); err != nil {
		t.Fatalf("env file of the active run: %v", err)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("env file of an old run: %v", err)
	}
}

func TestRunListSandboxGone(t *testing.T) {
	f, _ := newListFixture(t)
	f.fs.list = nil
	m, runs := f.next()
	if len(runs) != 0 {
		t.Fatalf("runs %+v", runs)
	}
	if _, ok, _ := m.AttachRun(context.Background(), f.run.ID); ok {
		t.Fatal("a run with no sandbox can be attached")
	}
	b, err := os.ReadFile(f.file)
	must(t, err)
	// It stays for one more start: the old version can come back.
	if !strings.Contains(string(b), f.run.ID) || !strings.Contains(string(b), `"state": "gone"`) {
		t.Fatalf("list %s", b)
	}
	f.next()
	if b, _ = os.ReadFile(f.file); strings.Contains(string(b), f.run.ID) {
		t.Fatal("the run stays in the list")
	}
}

// A sandbox that comes back a long time later: no update waits for its run.
func TestRunListSandboxComesBackLate(t *testing.T) {
	for age, state := range map[time.Duration]string{time.Minute: "", time.Hour: runAway} {
		f, _ := newListFixture(t)
		all := f.fs.list
		f.fs.list = nil
		f.next()
		b, err := os.ReadFile(f.file)
		must(t, err)
		var s savedRuns
		must(t, json.Unmarshal(b, &s))
		s.Runs[0].GoneAt = time.Now().Add(-age)
		b, _ = json.Marshal(s)
		must(t, os.WriteFile(f.file, b, 0o600))
		f.fs.list = all
		if _, runs := f.next(); len(runs) != 1 || runs[0].State != state {
			t.Errorf("%s: %+v", age, runs)
		}
	}
}

func TestRunListBadFile(t *testing.T) {
	f, _ := newListFixture(t)
	must(t, os.WriteFile(f.file, []byte("{"), 0o600))
	if _, runs := f.next(); len(runs) != 0 {
		t.Fatalf("runs %+v", runs)
	}
	if _, err := os.Stat(f.file + ".bad"); err != nil {
		t.Fatal(err)
	}
}

// A field that a newer broker added does not matter to this one.
func TestRunListFromANewerBroker(t *testing.T) {
	f, _ := newListFixture(t)
	b, err := os.ReadFile(f.file)
	must(t, err)
	must(t, os.WriteFile(f.file, []byte(strings.Replace(string(b), `"id"`, `"new_field": {"a": 1}, "id"`, 1)), 0o600))
	if _, runs := f.next(); len(runs) != 1 {
		t.Fatalf("runs %+v", runs)
	}
}

func TestRunListWithoutSessionIsNotInIt(t *testing.T) {
	f, m := newListFixture(t)
	r := req(f.workdir())
	r.Key = key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "is2"}
	run, err := m.StartRun(context.Background(), r)
	must(t, err)
	m.saveRuns()
	var s savedRuns
	b, err := os.ReadFile(f.file)
	must(t, err)
	must(t, json.Unmarshal(b, &s))
	if len(s.Runs) != 1 || s.Runs[0].ID == run.ID {
		t.Fatalf("list %+v", s.Runs)
	}
	// With no file, no run can come back.
	m2, _ := newTestManager(t, &fakeSandboxes{})
	run2, err := m2.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	must(t, err)
	if m2.SetSession(run2.ID, "s") {
		t.Fatal("a session with no list")
	}
	if _, err := os.Stat(f.file + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("a temporary file stays")
	}
}
