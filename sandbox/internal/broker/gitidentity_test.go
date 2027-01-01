package broker

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

const (
	byAda  = "ada <7+ada@users.noreply.github.com>"
	byZoe  = "zoe <7+zoe@users.noreply.github.com>"
	byApp  = "groundcrew-x1[bot] <4242+groundcrew-x1[bot]@users.noreply.github.com>"
	byNone = "Groundcrew <groundcrew@localhost>"
)

// gitRunFix is a run from a task platform, with the real git and the files that the
// broker gave to the sandbox. GitHub is a folder with bare repositories.
type gitRunFix struct {
	*repoFix
	m   *Manager
	hub *codeHub
}

func newGitRunFix(t *testing.T) *gitRunFix {
	t.Helper()
	f := &gitRunFix{repoFix: newRepoFix(t)}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0") // the run must not need it
	for _, name := range []string{"acme/shop", "ada/tool", "other/lib", "zoe/site"} {
		f.repoFix.git(f.base, "clone", "--quiet", "--bare", filepath.Join(f.base, "seed"), filepath.Join(f.base, name+".git"))
	}
	f.m, f.hub = newCodeFixture(t)
	f.m.cfg.JobsURL = "http://192.168.215.1:18081"
	p, err := NewGitHubProxy(nil)
	must(t, err)
	f.m.GitHub, f.m.GitHubAgents = p, GitHubProxyAgents([]string{"all"})
	return f
}

// gitRun is the shell of one run.
type gitRun struct {
	f       *gitRunFix
	command string
	env     string // the path of the env file
	work    string
}

// start starts a run. The adapter gives no repository, so the agent makes the clones.
func (f *gitRunFix) start(repo *wire.Repo) gitRun {
	f.t.Helper()
	rq := req("/work/ws/a/b/workdir")
	rq.AgentName, rq.Repo = "Other", repo // My Agent has a token file
	fs := &fakeSandboxes{}
	f.m.sb = fs
	f.m.keys = map[string]*keyState{}
	run, err := f.m.StartRun(context.Background(), rq)
	must(f.t, err)
	f.t.Cleanup(func() { f.m.EndRun(run.ID) })
	// The home folder of the sandbox is a folder of the test.
	r := gitRun{f: f, command: run.Command, work: f.t.TempDir()}
	home := f.t.TempDir()
	for _, u := range fs.uploads {
		p := filepath.Join(home, filepath.Base(u.path))
		must(f.t, os.WriteFile(p, []byte(strings.ReplaceAll(u.data, envDir, home)), 0o600))
		if strings.HasSuffix(p, ".env") {
			r.env = p
		} else if strings.Contains(u.data, "tok-") || strings.Contains(u.data, "inst-") {
			f.t.Errorf("%s has a token:\n%s", u.path, u.data)
		}
	}
	return r
}

// sh runs a command line of the agent in dir.
func (r gitRun) sh(dir, line string) string {
	r.f.t.Helper()
	var out, errOut bytes.Buffer
	cmd := exec.Command("sh", "-c", "set -a; . '"+r.env+"'; set +a; "+line)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &out, &errOut
	if err := cmd.Run(); err != nil {
		r.f.t.Fatalf("%s: %v\n%s%s", line, err, out.String(), errOut.String())
	}
	return strings.TrimSpace(out.String())
}

// clone clones a repository as an agent does it, and gives its folder.
func (r gitRun) clone(name string) string {
	r.f.t.Helper()
	dir := strings.ReplaceAll(name, "/", "-")
	r.sh(r.work, "git clone --quiet '"+repoURLBase+name+"' "+dir)
	return filepath.Join(r.work, dir)
}

// wantCommit makes a commit in dir and looks at its author and its committer.
func (r gitRun) wantCommit(dir, want string) {
	r.f.t.Helper()
	got := r.sh(dir, "git commit --quiet --allow-empty -m change && git log -1 --format='%an <%ae>|%cn <%ce>'")
	r.f.t.Logf("%s: %s", filepath.Base(dir), got)
	if got != want+"|"+want {
		r.f.t.Errorf("%s: the commit is of %s, want %s", filepath.Base(dir), got, want)
	}
}

// Given a run from a task platform, and the agent clones the repository. When it runs
// git commit and git rebase. Then both work with no setup, as the code account.
func TestAnAgentCommitsInItsOwnClone(t *testing.T) {
	f := newGitRunFix(t)
	f.hub.login["tok-ada"], f.hub.push["tok-ada"] = "ada", []string{"ada/tool"}
	connectToken(t, f.m, "tok-ada", allAgents)
	r := f.start(nil)
	dir := r.clone("ada/tool")
	r.wantCommit(dir, byAda)

	// main gets a commit of a different person, and the agent rebases on it.
	seed := filepath.Join(f.base, "seed")
	f.commit(seed, "new.txt")
	f.git(seed, "push", "--quiet", filepath.Join(f.base, "ada", "tool.git"), "main")
	r.sh(dir, "git fetch --quiet origin && git rebase --quiet origin/main")
	if got := r.sh(dir, "git log -2 --format='%an: %s'; git rev-list --merges --count HEAD"); got != "ada: change\nseed: new.txt\n0" {
		t.Errorf("after the rebase: %q", got)
	}
	if got := r.sh(dir, "git log -1 --format='%cn <%ce>'"); got != byAda {
		t.Errorf("the committer after the rebase: %s", got)
	}
}

// Given three code accounts. When one run commits in the repositories of all of them. Then each
// commit has the identity of its account.
func TestEachRepositoryGetsTheAuthorOfItsAccount(t *testing.T) {
	f := newGitRunFix(t)
	f.hub.login["tok-zoe"], f.hub.push["tok-zoe"] = "zoe", []string{"zoe/site"}
	connectToken(t, f.m, "tok-zoe", allAgents)
	f.hub.appOwner, f.hub.appRepos = "acme", []string{"acme/shop"}
	must(t, f.m.Code.SetAccess(connectApp(t, f.m, f.hub, "acme"), allAgents, nil))
	f.hub.login["tok-ada"], f.hub.push["tok-ada"] = "ada", []string{"ada/tool", "other/lib"}
	second := connectToken(t, f.m, "tok-ada", allAgents)

	r := f.start(nil)
	r.wantCommit(r.clone("zoe/site"), byZoe)
	r.wantCommit(r.clone("acme/shop"), byApp)
	r.wantCommit(r.clone("ada/tool"), byAda)
	// ada can push to a repository of a different owner.
	r.wantCommit(r.clone("other/lib"), byAda)
	// GitHub does not look at the case of a name.
	tool := r.clone("ada/tool.git")
	r.sh(tool, "git remote set-url origin '"+repoURLBase+"Ada/Tool.git'")
	r.wantCommit(tool, byAda)
	// A new repository has no remote: the first account.
	r.sh(r.work, "git init --quiet new")
	r.wantCommit(filepath.Join(r.work, "new"), byZoe)

	// The owner selects the other account for the repository.
	must(t, f.m.Code.Select(second, "acme/shop", true))
	r = f.start(nil)
	r.wantCommit(r.clone("acme/shop"), byAda)
	r.wantCommit(r.clone("acme/shop.git"), byAda)
}

// Given a run with no GitHub proxy. Then it has the token of one account, and each
// commit has the identity of this account.
func TestARunWithTheTokenHasOneAuthor(t *testing.T) {
	f := newGitRunFix(t)
	f.hub.login["tok-ada"], f.hub.push["tok-ada"] = "ada", []string{"ada/tool"}
	connectToken(t, f.m, "tok-ada", allAgents)
	f.hub.appOwner, f.hub.appRepos = "acme", []string{"acme/shop"}
	must(t, f.m.Code.SetAccess(connectApp(t, f.m, f.hub, "acme"), allAgents, nil))
	f.m.GitHub = nil
	r := f.start(nil)
	r.wantCommit(r.clone("ada/tool"), byAda)
	r.wantCommit(r.clone("acme/shop"), byAda)
}

// Given a repository or a home folder with a name. When a run starts. Then the name
// stays, and the commits have it.
func TestTheNameOfARepositoryStays(t *testing.T) {
	f := newGitRunFix(t)
	f.hub.login["tok-ada"], f.hub.push["tok-ada"] = "ada", []string{"ada/tool"}
	connectToken(t, f.m, "tok-ada", allAgents)
	r := f.start(nil)
	dir := r.clone("ada/tool")
	r.sh(dir, "git config user.name Own && git config user.email own@example.test")
	config := filepath.Join(dir, ".git", "config")
	before, err := os.ReadFile(config)
	must(t, err)
	next := f.start(nil)
	next.wantCommit(dir, "Own <own@example.test>")
	if after, _ := os.ReadFile(config); !bytes.Equal(before, after) {
		t.Errorf("the config changed:\n%s", after)
	}
	next.sh(r.work, "git config --global user.name Home && git config --global user.email home@example.test")
	next.wantCommit(next.clone("ada/tool"), "Home <home@example.test>")
}

// Given no code account, or an account whose user the broker does not know. When an
// agent commits. Then it works with the default name.
func TestACommitWithNoKnownUser(t *testing.T) {
	f := newGitRunFix(t)
	r := f.start(nil)
	r.wantCommit(r.clone("ada/tool"), byNone)
	must(t, f.m.Store.Set(secretGitHubToken, "tok-other"))
	r = f.start(nil)
	r.wantCommit(r.clone("ada/tool"), byNone)
}

// Given a run whose repository the broker clones. Then the repository gets the identity
// in its own config, as before, and the config of the run does not hide that it has none.
func TestTheCloneOfTheBrokerKeepsItsIdentity(t *testing.T) {
	f := newGitRunFix(t)
	f.hub.login["tok-ada"], f.hub.push["tok-ada"] = "ada", []string{"ada/tool"}
	connectToken(t, f.m, "tok-ada", allAgents)
	repo := &wire.Repo{Name: "ada/tool"}
	r := f.start(repo)
	prep := repoPrep(repo, gitIdentity{Name: "ada", Email: "7+ada@users.noreply.github.com"})
	if !strings.Contains(r.command, prep) {
		t.Fatalf("the command: %s", r.command)
	}
	r.sh(r.work, prep+"true")
	if got := r.sh(r.work, "git config --local user.name; git config --local user.email"); got != "ada\n7+ada@users.noreply.github.com" {
		t.Errorf("the config of the repository: %q", got)
	}
	r.wantCommit(r.work, byAda)
}
