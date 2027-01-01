package broker

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

var testIdentity = gitIdentity{Name: "octo", Email: "42+octo@users.noreply.github.com"}

const cloneFailed = "The sandbox could not clone octo/app. Connect its account on the page Sign-ins and keys, or check the name."

func TestRepoPrepText(t *testing.T) {
	text := repoPrep(&wire.Repo{Name: "octo/app", Ref: "main"}, testIdentity)
	for _, want := range []string{
		"gc_git clone --quiet --no-checkout 'https://github.com/octo/app.git' .groundcrew-clone",
		"gc_git fetch --quiet origin 'main'",
		"git checkout --quiet -f --detach FETCH_HEAD",
		"git -c 'credential.https://github.com.helper=!gh auth git-credential'",
		"git config 'credential.https://github.com.helper' '!gh auth git-credential'",
		"'The sandbox could not find main in octo/app.' >&2",
		"git config user.name 'octo'",
		"git config user.email '42+octo@users.noreply.github.com'",
		"'" + cloneFailed + "' >&2",
		"exit 128",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %q", want, text)
		}
	}
	if !strings.HasSuffix(text, " && ") {
		t.Errorf("end of %q", text)
	}
	// Only a ref that can be a commit ID is tried as one.
	if strings.Contains(text, "--detach 'main'") {
		t.Errorf("main is not a commit ID: %q", text)
	}
	if got := repoPrep(&wire.Repo{Name: "octo/app", Ref: "1c0ffee"}, testIdentity); !strings.Contains(got, "git checkout --quiet -f --detach '1c0ffee'") {
		t.Errorf("short commit: %q", got)
	}
	if got := repoPrep(&wire.Repo{Name: "octo/app"}, testIdentity); strings.Contains(got, " fetch ") || strings.Contains(got, "git checkout") {
		t.Errorf("no ref, but: %q", got)
	}
	if got := repoPrep(nil, testIdentity); got != "" {
		t.Errorf("nil repo: %q", got)
	}
}

// repoFix is a local repository octo/app in place of GitHub. The branch main
// has a.txt, and the branch feature/x has b.txt also.
type repoFix struct {
	t    *testing.T
	base string
}

func newRepoFix(t *testing.T) *repoFix {
	t.Helper()
	f := &repoFix{t: t, base: t.TempDir()}
	// The person who runs the test can have a git config or a token: they
	// must not count.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GC_GH_PROXY", "")
	old := repoURLBase
	repoURLBase = f.base + "/"
	t.Cleanup(func() { repoURLBase = old })

	seed := filepath.Join(f.base, "seed")
	f.git(f.base, "init", "--quiet", "-b", "main", seed)
	f.commit(seed, "a.txt")
	f.git(seed, "checkout", "--quiet", "-b", "feature/x")
	f.commit(seed, "b.txt")
	f.git(seed, "checkout", "--quiet", "main")
	f.git(f.base, "clone", "--quiet", "--bare", seed, filepath.Join(f.base, "octo", "app.git"))
	return f
}

func (f *repoFix) git(dir string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=seed", "-c", "user.email=seed@localhost"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *repoFix) commit(dir, file string) {
	f.t.Helper()
	must(f.t, os.WriteFile(filepath.Join(dir, file), []byte(file+"\n"), 0o644))
	f.git(dir, "add", file)
	f.git(dir, "commit", "--quiet", "-m", file)
}

// run runs the text for r in dir with sh. The program part is "echo started".
func (f *repoFix) run(dir string, r wire.Repo) (stdout, stderr string, code int) {
	f.t.Helper()
	var o, e bytes.Buffer
	cmd := exec.Command("sh", "-c", repoPrep(&r, testIdentity)+"echo started")
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &o, &e
	var exit *exec.ExitError
	if err := cmd.Run(); errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		f.t.Fatal(err)
	}
	return o.String(), e.String(), code
}

// entries are the names in dir.
func entries(t *testing.T, dir string) string {
	t.Helper()
	list, err := os.ReadDir(dir)
	must(t, err)
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return strings.Join(names, " ")
}

func TestRepoPrepRuns(t *testing.T) {
	f := newRepoFix(t)
	app := wire.Repo{Name: "octo/app"}
	work := t.TempDir()
	out, errOut, code := f.run(work, app)
	short := f.git(work, "rev-parse", "--short", "HEAD")
	if code != 0 || out != "cloned octo/app at "+short+"\nstarted\n" {
		t.Fatalf("first run: %d, %q, %q", code, out, errOut)
	}
	if got := entries(t, work); got != ".git a.txt" {
		t.Fatalf("files: %q", got)
	}
	if n, e := f.git(work, "config", "--local", "user.name"), f.git(work, "config", "--local", "user.email"); n != testIdentity.Name || e != testIdentity.Email {
		t.Fatalf("identity %q %q", n, e)
	}
	if s := f.git(work, "status", "--porcelain", "--branch"); s != "## main...origin/main" {
		t.Fatalf("status %q", s)
	}

	// A continued task keeps its state and its name.
	must(t, os.WriteFile(filepath.Join(work, "a.txt"), []byte("changed\n"), 0o644))
	f.git(work, "config", "--local", "user.name", "other")
	out, errOut, code = f.run(work, wire.Repo{Name: "octo/app", Ref: "feature/x"})
	if code != 0 || out != "continues in octo/app at "+short+"\nstarted\n" {
		t.Fatalf("second run: %d, %q, %q", code, out, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "a.txt")); string(b) != "changed\n" {
		t.Fatalf("the change is gone: %q", b)
	}
	if n := f.git(work, "config", "--local", "user.name"); n != "other" {
		t.Fatalf("user.name %q", n)
	}

	// A branch, a full commit ID and a short one.
	tip := f.git(filepath.Join(f.base, "seed"), "rev-parse", "feature/x")
	for _, ref := range []string{"feature/x", tip, tip[:7]} {
		work = t.TempDir()
		out, errOut, code = f.run(work, wire.Repo{Name: "octo/app", Ref: ref})
		if code != 0 || !strings.HasPrefix(out, "cloned octo/app at "+tip[:7]) || errOut != "" {
			t.Fatalf("ref %q: %d, %q, %q", ref, code, out, errOut)
		}
		if got := entries(t, work); got != ".git a.txt b.txt" {
			t.Fatalf("ref %q: files %q", ref, got)
		}
	}

	// A repository with no commit.
	f.git(f.base, "init", "--quiet", "--bare", filepath.Join(f.base, "octo", "empty.git"))
	work = t.TempDir()
	out, errOut, code = f.run(work, wire.Repo{Name: "octo/empty"})
	if code != 0 || !strings.HasSuffix(out, "started\n") {
		t.Fatalf("empty repository: %d, %q, %q", code, out, errOut)
	}
}

func TestRepoPrepRefNotThere(t *testing.T) {
	f := newRepoFix(t)
	for _, ref := range []string{"gone", "abcdef12"} {
		work := t.TempDir()
		out, errOut, code := f.run(work, wire.Repo{Name: "octo/app", Ref: ref})
		if code != 128 || out != "" || !strings.HasSuffix(errOut, "The sandbox could not find "+ref+" in octo/app.\n") || strings.Contains(errOut, "token") {
			t.Fatalf("%s: %d, %q, %q", ref, code, out, errOut)
		}
		// The next run does not continue on a branch that the person did not
		// ask for: it does the check-out.
		out, errOut, code = f.run(work, wire.Repo{Name: "octo/app", Ref: "feature/x"})
		if code != 0 || !strings.HasPrefix(out, "cloned octo/app at ") || entries(t, work) != ".git a.txt b.txt" {
			t.Fatalf("after %s: %d, %q, %q", ref, code, out, errOut)
		}
	}
}

func TestRepoPrepCloneFails(t *testing.T) {
	f := newRepoFix(t)
	work := t.TempDir()
	out, errOut, code := f.run(work, wire.Repo{Name: "octo/gone"})
	if code != 128 || out != "" || !strings.Contains(errOut, "fatal:") || !strings.HasSuffix(errOut, strings.Replace(cloneFailed, "octo/app", "octo/gone", 1)+"\n") {
		t.Fatalf("no repository: %d, %q, %q", code, out, errOut)
	}

	// Files that are there with no .git stay, also with a good repository.
	for _, name := range []string{"octo/gone", "octo/app"} {
		work = t.TempDir()
		must(t, os.WriteFile(filepath.Join(work, "a.txt"), []byte("mine\n"), 0o644))
		must(t, os.WriteFile(filepath.Join(work, ".mine"), nil, 0o644))
		out, errOut, code = f.run(work, wire.Repo{Name: name})
		if code != 128 || out != "" || !strings.Contains(errOut, "The sandbox could not clone "+name+".") {
			t.Fatalf("%s with files: %d, %q, %q", name, code, out, errOut)
		}
		if b, _ := os.ReadFile(filepath.Join(work, "a.txt")); string(b) != "mine\n" || entries(t, work) != ".mine a.txt" {
			t.Fatalf("%s: the files changed: %q %q", name, b, entries(t, work))
		}
	}
}

// fakeTool puts a program name in front of the PATH.
func fakeTool(t *testing.T, name, script string) {
	t.Helper()
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A run that stops in the clone or in the check-out leaves no folder that looks
// complete.
func TestRepoPrepStopped(t *testing.T) {
	real, err := exec.LookPath("git")
	must(t, err)
	for _, at := range []string{"clone", "reset"} {
		t.Run(at, func(t *testing.T) {
			f := newRepoFix(t)
			path := os.Getenv("PATH")
			// The fake git stops the shell of the run: before the check-out,
			// or after a clone that is half done.
			fakeTool(t, "git", `if [ "$1" = `+at+` ]; then
  if [ "$1" = clone ]; then mkdir -p .groundcrew-clone/.git; echo x > .groundcrew-clone/half; else : > .git/index.lock; fi
  kill -9 $PPID; exit 1
fi
exec `+real+` "$@"
`)
			work := t.TempDir()
			if out, errOut, code := f.run(work, wire.Repo{Name: "octo/app"}); code == 0 || out != "" {
				t.Fatalf("the run did not stop: %d, %q, %q", code, out, errOut)
			}
			t.Setenv("PATH", path)
			out, errOut, code := f.run(work, wire.Repo{Name: "octo/app"})
			if code != 0 || !strings.HasPrefix(out, "cloned octo/app at ") || entries(t, work) != ".git a.txt" {
				t.Fatalf("next run: %d, %q, %q, files %q", code, out, errOut, entries(t, work))
			}
			if s := f.git(work, "status", "--porcelain"); s != "" {
				t.Fatalf("status %q", s)
			}
		})
	}
}

// With no GitHub proxy, git gets the token from gh, also for a later push.
func TestRepoPrepToken(t *testing.T) {
	f := newRepoFix(t)
	backend, err := exec.Command("git", "--exec-path").Output()
	must(t, err)
	f.git(filepath.Join(f.base, "octo", "app.git"), "config", "http.receivepack", "true")
	git := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(backend)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + f.base, "GIT_HTTP_EXPORT_ALL=1"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pass, _ := r.BasicAuth(); pass != "tok-123" {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		git.ServeHTTP(w, r)
	}))
	defer srv.Close()
	repoURLBase = srv.URL + "/"
	fakeTool(t, "gh", `[ "$*" = "auth git-credential get" ] || exit 0
printf 'username=x-access-token\npassword=%s\n' "$GH_TOKEN"
`)
	key := "credential." + srv.URL + ".helper"
	helper := func(dir string) string {
		cmd := exec.Command("git", "config", "--local", "--get", key)
		cmd.Dir = dir
		out, _ := cmd.Output()
		return strings.TrimSpace(string(out))
	}

	// No token: no access.
	if _, _, code := f.run(t.TempDir(), wire.Repo{Name: "octo/app"}); code != 128 {
		t.Fatalf("no token: %d", code)
	}

	t.Setenv("GH_TOKEN", "tok-123")
	work := t.TempDir()
	out, errOut, code := f.run(work, wire.Repo{Name: "octo/app", Ref: "feature/x"})
	if code != 0 {
		t.Fatalf("with a token: %d, %q, %q", code, out, errOut)
	}
	if got := helper(work); got != "!gh auth git-credential" {
		t.Fatalf("helper %q", got)
	}
	config, err := os.ReadFile(filepath.Join(work, ".git", "config"))
	must(t, err)
	if strings.Contains(string(config), "tok-123") || strings.Contains(repoPrep(&wire.Repo{Name: "octo/app"}, testIdentity), "tok-123") {
		t.Fatal("the token is in the config or in the text")
	}
	f.commit(work, "c.txt")
	f.git(work, "push", "--quiet", "origin", "HEAD:refs/heads/pushed")

	// With the proxy, git gets no helper.
	repoURLBase = f.base + "/"
	t.Setenv("GC_GH_PROXY", "http://x:y@127.0.0.1:1")
	work = t.TempDir()
	if out, errOut, code = f.run(work, wire.Repo{Name: "octo/app"}); code != 0 {
		t.Fatalf("proxy: %d, %q, %q", code, out, errOut)
	}
	if got := f.git(work, "config", "--local", "--list"); strings.Contains(got, "credential") {
		t.Fatalf("proxy: config %q", got)
	}
}

func TestProgramCommandWithPrep(t *testing.T) {
	f := "/home/sandbox/.gc/r.env"
	const before = "set -a; . '/home/sandbox/.gc/r.env'; rm -f '/home/sandbox/.gc/r.env'; set +a; cd '/work/ws/a' && "
	argv := []string{"-p", "x"}
	if got := programCommand(f, "/work/ws/a", argv, wire.ProgramClaude, ""); got != before+"exec claude '-p' 'x'" {
		t.Fatalf("no prep: %q", got)
	}
	if got := programCommand(f, "/work/ws/a", argv, wire.ProgramClaude, "PREP && "); got != before+"PREP && exec claude '-p' 'x'" {
		t.Fatalf("prep: %q", got)
	}
	if got := programCommand(f, "/work/ws/a", nil, wire.ProgramCodex, "PREP && "); got != strings.Replace(before, "cd ", loginLink(wire.ProgramCodex)+"cd ", 1)+"PREP && "+codexAuthLink+"exec codex" {
		t.Fatalf("codex: %q", got)
	}
}

func TestStartRunWithRepo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"login":"octo","id":42}`))
	}))
	defer srv.Close()
	m, _ := newTestManager(t, &fakeSandboxes{})
	repo := &wire.Repo{Name: "octo/app", Ref: "main"}
	command := func() string {
		t.Helper()
		rq := req("/work/ws/a/b/workdir")
		rq.Repo = repo
		run, err := m.StartRun(context.Background(), rq)
		must(t, err)
		defer m.EndRun(run.ID)
		return run.Command
	}
	unknown := repoPrep(repo, gitIdentity{Name: "Groundcrew", Email: "groundcrew@localhost"})
	// No check at all, and then a check that does not know the token yet.
	none := httptest.NewServer(http.NotFoundHandler())
	defer none.Close()
	for _, g := range []*GitHubCheck{nil, {Base: none.URL}} {
		m.GitHubUser = g
		if c := command(); !strings.Contains(c, " && "+unknown+"exec claude ") {
			t.Fatalf("check %v: %q", g != nil, c)
		}
	}
	// The token of the agent is the one of the run.
	m.GitHubUser = &GitHubCheck{Base: srv.URL}
	must(t, m.GitHubUser.Check(context.Background(), "gh-tok"))
	known := " && " + repoPrep(repo, testIdentity) + "exec claude "
	if c := command(); !strings.Contains(c, known) {
		t.Fatalf("known user: %q", c)
	}

	// After a start of the broker, a request in the background finds the user.
	// A run that does not know the user starts one also.
	wait := func(what string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, ok := m.GitHubUser.Identity("gh-tok"); ok {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("%s: no user", what)
			}
		}
		if c := command(); !strings.Contains(c, known) {
			t.Fatalf("%s: %q", what, c)
		}
	}
	writeSharedGHPat(t, m, "gh-tok")
	m.GitHubUser = &GitHubCheck{Base: srv.URL}
	m.ReadGitHubUser()
	wait("at the start")
	m.GitHubUser = &GitHubCheck{Base: srv.URL}
	command()
	wait("at a run")
}

func TestRunRequestRefusesBadRepo(t *testing.T) {
	fr := &fakeRuns{run: Run{ID: "r1"}, ended: make(chan string, 1)}
	srv := httptest.NewServer(NewServer(fr, testToken).Handler())
	defer srv.Close()
	good := &wire.Repo{Name: "octo/app"}
	for _, c := range []struct {
		program string
		repo    *wire.Repo
		status  int
		body    string
	}{
		{"claude", &wire.Repo{Name: "octo/app;x"}, 400, "The repository must have the form owner/name."},
		{"codex", &wire.Repo{Name: "octo/app", Ref: "a b"}, 400, "The branch, tag or commit has a character that is not permitted."},
		{"agy", good, 400, "A repository is possible only with Claude Code or Codex."},
		{"grok", good, 400, "A repository is possible only with Claude Code or Codex."},
		{"", good, 201, ""},
		{"codex", good, 201, ""},
	} {
		resp := postRunKeep(t, srv.URL, wire.RunRequest{Program: c.program, Repo: c.repo})
		var body bytes.Buffer
		body.ReadFrom(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.status || c.body != "" && strings.TrimSpace(body.String()) != c.body {
			t.Errorf("%q %+v: %d %q", c.program, *c.repo, resp.StatusCode, body.String())
		}
	}
}

// The folders that Groundcrew writes into a work folder stay out of the
// repository: the results of macOS jobs and the Codex home.
func TestRepoPrepExclude(t *testing.T) {
	f := newRepoFix(t)
	app := wire.Repo{Name: "octo/app"}
	work := t.TempDir()
	exclude := filepath.Join(work, ".git", "info", "exclude")
	check := func(when string) {
		t.Helper()
		if _, errOut, code := f.run(work, app); code != 0 {
			t.Fatalf("%s: %d %q", when, code, errOut)
		}
		b, err := os.ReadFile(exclude)
		must(t, err)
		for _, line := range []string{"/.macos-jobs/", "/.codex-home/", "/.claude-home/"} {
			if n := strings.Count("\n"+string(b), "\n"+line+"\n"); n != 1 {
				t.Fatalf("%s: %q is there %d times in %q", when, line, n, b)
			}
		}
		for _, file := range []string{".macos-jobs/1/log.txt", ".codex-home/auth.json", ".claude-home/projects/p/s.jsonl"} {
			must(t, os.MkdirAll(filepath.Dir(filepath.Join(work, file)), 0o755))
			must(t, os.WriteFile(filepath.Join(work, file), []byte("x"), 0o644))
		}
		if s := f.git(work, "status", "--porcelain", "--untracked-files=all"); s != "" {
			t.Fatalf("%s: status %q", when, s)
		}
	}
	check("after the clone")
	check("after a continue")

	// A line of the person with no line end, and no info folder.
	must(t, os.WriteFile(exclude, []byte("mine"), 0o644))
	check("a file with no line end")
	if b, _ := os.ReadFile(exclude); !strings.HasPrefix(string(b), "mine\n") {
		t.Fatalf("the line of the person changed: %q", b)
	}
	must(t, os.RemoveAll(filepath.Dir(exclude)))
	check("no info folder")
}
