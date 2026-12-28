package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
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

// repoFixture: a bare "remote" with one commit, and a clone with one local
// commit, one changed file and one new file. origin is then set to GitHub.
func repoFixture(t *testing.T) (clone, remote, pushed string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	d := t.TempDir()
	src, remote, clone := filepath.Join(d, "src"), filepath.Join(d, "remote.git"), filepath.Join(d, "clone")
	must(t, os.MkdirAll(src, 0o755))
	git(t, src, "init", "-q", "-b", "main")
	must(t, os.WriteFile(filepath.Join(src, "a.txt"), []byte("one\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(src, ".gitignore"), []byte("build/\n"), 0o644))
	git(t, src, "add", ".")
	git(t, src, "commit", "-q", "-m", "c1")
	pushed = git(t, src, "rev-parse", "HEAD")
	git(t, d, "clone", "-q", "--bare", src, remote)
	git(t, d, "clone", "-q", remote, clone)
	must(t, os.WriteFile(filepath.Join(clone, "b.txt"), []byte("local commit\n"), 0o644))
	git(t, clone, "add", ".")
	git(t, clone, "commit", "-q", "-m", "local")
	must(t, os.WriteFile(filepath.Join(clone, "a.txt"), []byte("changed\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(clone, "new.txt"), []byte("new\n"), 0o644))
	must(t, os.MkdirAll(filepath.Join(clone, "build"), 0o755))
	must(t, os.WriteFile(filepath.Join(clone, "build", "big.o"), []byte("ignored"), 0o644))
	git(t, clone, "remote", "set-url", "origin", "https://github.com/own/rep.git")
	return clone, remote, pushed
}

func TestGitBaseAndPatch(t *testing.T) {
	clone, remote, pushed := repoFixture(t)
	base, err := gitBase(clone)
	must(t, err)
	if base != pushed {
		t.Fatalf("base %s, want the pushed commit %s", base, pushed)
	}
	patch, err := gitPatch(clone, base)
	must(t, err)
	if strings.Contains(string(patch), "big.o") {
		t.Fatal("ignored file in the patch")
	}
	// The real index is not changed.
	if st := git(t, clone, "status", "--porcelain"); !strings.Contains(st, "?? new.txt") {
		t.Fatalf("index changed: %q", st)
	}
	// The patch on a fresh clone at base gives the same files.
	fresh := filepath.Join(t.TempDir(), "fresh")
	git(t, filepath.Dir(fresh), "clone", "-q", remote, fresh)
	git(t, fresh, "checkout", "-q", "--detach", base)
	pf := filepath.Join(t.TempDir(), "p.diff")
	must(t, os.WriteFile(pf, patch, 0o644))
	git(t, fresh, "apply", "--binary", pf)
	for f, want := range map[string]string{"a.txt": "changed\n", "b.txt": "local commit\n", "new.txt": "new\n"} {
		b, _ := os.ReadFile(filepath.Join(fresh, f))
		if string(b) != want {
			t.Fatalf("%s = %q, want %q", f, b, want)
		}
	}
}

func TestGitBaseNeedsPushedCommit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	d := t.TempDir()
	git(t, d, "init", "-q", "-b", "main")
	must(t, os.WriteFile(filepath.Join(d, "a"), []byte("x"), 0o644))
	git(t, d, "add", ".")
	git(t, d, "commit", "-q", "-m", "only local")
	if _, err := gitBase(d); err == nil || !strings.Contains(err.Error(), "push the branch") {
		t.Fatalf("want push error, got %v", err)
	}
}

func TestGitRepoURLs(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	d := t.TempDir()
	git(t, d, "init", "-q")
	for url, want := range map[string]string{
		"https://github.com/own/rep.git":            "own/rep",
		"https://x-access-token@github.com/own/rep": "own/rep",
		"git@github.com:own/rep.git":                "own/rep",
		"https://gitlab.com/own/rep.git":            "",
	} {
		_ = exec.Command("git", "-C", d, "remote", "remove", "origin").Run()
		git(t, d, "remote", "add", "origin", url)
		got, err := gitRepo(d)
		if want == "" {
			if err == nil {
				t.Errorf("%s: want error", url)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%s: got %q %v", url, got, err)
		}
	}
	_ = exec.Command("true").Run()
}

func TestSubmitSendsRepoBasePatch(t *testing.T) {
	clone, _, pushed := repoFixture(t)
	var spec map[string]any
	var patchLen int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		must(t, r.ParseMultipartForm(1<<20))
		must(t, json.Unmarshal([]byte(r.FormValue("spec")), &spec))
		f, _, err := r.FormFile("patch")
		must(t, err)
		var b bytes.Buffer
		_, _ = b.ReadFrom(f)
		patchLen = b.Len()
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"0123456789abcdef","state":"queued","wake":true,"position":1,"dir":"/w/.macos-jobs/0123456789abcdef"}`))
	}))
	defer srv.Close()
	t.Setenv("GC_JOBS_URL", srv.URL)
	t.Setenv("GC_JOBS_TOKEN", "tok")
	var out, errb bytes.Buffer
	code := run([]string{"submit", "-C", clone, "--artifact", "build/out", "--", "xcodebuild", "-scheme", "My App"}, &out, &errb)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if strings.TrimSpace(out.String()) != "0123456789abcdef" {
		t.Fatalf("stdout %q", out.String())
	}
	if !strings.Contains(errb.String(), "next: end your turn now") || strings.Contains(errb.String(), "macos-run wait") {
		t.Fatalf("submit stderr %q", errb.String())
	}
	if spec["repo"] != "own/rep" || spec["base"] != pushed || spec["cmd"] != "'xcodebuild' '-scheme' 'My App'" || patchLen == 0 {
		t.Fatalf("spec %v patch %d", spec, patchLen)
	}
	if _, ok := spec["test_account"]; ok {
		t.Fatalf("test_account without the flag: %v", spec)
	}
	if code := run([]string{"submit", "-C", clone, "--test-account", "cloudflare", "--", "true"}, &out, &errb); code != 0 || spec["test_account"] != "cloudflare" {
		t.Fatalf("exit %d, spec %v", code, spec)
	}
	if code := run([]string{"submit", "-C", clone, "--artifact", "../x", "--", "true"}, &out, &errb); code != 3 {
		t.Fatalf("bad artifact exit %d", code)
	}
}

func TestNoJobEnv(t *testing.T) {
	t.Setenv("GC_JOBS_URL", "")
	var out, errb bytes.Buffer
	if code := run([]string{"list"}, &out, &errb); code != 3 || !strings.Contains(errb.String(), "the owner must add it to a Mac on the page Machines of the portal, or to GC_MACOS_JOB_AGENTS in .env") {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if code := run([]string{"help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "Async flow") || !strings.Contains(out.String(), "macos-run wait ID") {
		t.Fatalf("help exit %d: %s", code, out.String())
	}
}

func TestWait(t *testing.T) {
	waitPause = time.Millisecond
	var n int
	wake := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		state := "running"
		if n >= 3 {
			state = "passed"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "0123456789abcdef", "state": state, "exit_code": 0, "wake": wake, "host": "mac-1"})
	}))
	defer srv.Close()
	t.Setenv("GC_JOBS_URL", srv.URL)
	t.Setenv("GC_JOBS_TOKEN", "tok")

	// A run with a wake-up must not wait.
	var out, errb bytes.Buffer
	if code := run([]string{"wait", "0123456789abcdef"}, &out, &errb); code != 3 || n != 1 {
		t.Fatalf("wait exit %d after %d requests, want 3 after 1", code, n)
	}
	if !strings.Contains(errb.String(), "async-only") || !strings.Contains(errb.String(), "end your turn") {
		t.Fatalf("wait stderr %q", errb.String())
	}
	// A run with no wake-up waits for the end of the job.
	wake, n = false, 0
	out.Reset()
	errb.Reset()
	if code := run([]string{"wait", "0123456789abcdef"}, &out, &errb); code != 0 || n != 3 {
		t.Fatalf("wait exit %d after %d requests, want 0 after 3: %s %s", code, n, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "passed") {
		t.Fatalf("wait stdout %q", out.String())
	}
}

func TestStatusRunningDoesNotSuggestWait(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"0123456789abcdef","state":"running","wake":true,"host":"mini","dir":"/w/.macos-jobs/0123456789abcdef","started":"2026-12-10T01:02:03Z"}`))
	}))
	defer srv.Close()
	t.Setenv("GC_JOBS_URL", srv.URL)
	t.Setenv("GC_JOBS_TOKEN", "tok")

	var out, errb bytes.Buffer
	code := run([]string{"status", "0123456789abcdef"}, &out, &errb)
	if code != 2 {
		t.Fatalf("status exit %d, want 2 (stderr: %s)", code, errb.String())
	}
	if strings.Contains(out.String(), "macos-run wait") || !strings.Contains(out.String(), "End your turn") {
		t.Fatalf("status stdout %q", out.String())
	}
}

// A run that reads only the start of the help gets the right rule, with a
// wake-up and with none.
func TestUsageFirstRule(t *testing.T) {
	_, rest, _ := strings.Cut(usage, "\n\n")
	first, _, _ := strings.Cut(rest, "\n\n")
	first = strings.Join(strings.Fields(first), " ")
	for _, want := range []string{`then do what the "next:" line says`, "end your turn", "macos-run wait ID"} {
		if !strings.Contains(first, want) {
			t.Errorf("no %q in the first rule: %s", want, first)
		}
	}
}

// With its second name, the program sends Linux jobs and has its own texts.
func TestLinuxRun(t *testing.T) {
	linux = true
	t.Cleanup(func() { linux = false })
	clone, _, _ := repoFixture(t)
	var spec map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		must(t, json.Unmarshal([]byte(r.FormValue("spec")), &spec))
		_ = json.NewEncoder(w).Encode(job{ID: "0123456789abcdef", State: "queued", Position: 1})
	}))
	defer srv.Close()
	t.Setenv("GC_JOBS_URL", srv.URL)
	t.Setenv("GC_JOBS_TOKEN", "tok")
	try := func(want int, args ...string) string {
		t.Helper()
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != want {
			t.Fatalf("%v: exit %d: %s", args, code, errb.String())
		}
		return out.String() + errb.String()
	}
	if s := try(0, "submit", "-C", clone, "--", "docker", "version"); spec["os"] != "linux" || !strings.Contains(s, "linux-run wait 0123456789abcdef") {
		t.Fatalf("%v: %s", spec, s)
	}
	for _, s := range []string{try(3, "test", "plan.yml"), try(3, "plan-help"), try(3, "wait"), try(3, "submit", "--"), try(0, "help")} {
		if !strings.Contains(s, "linux-run") || strings.Contains(s, "macos-run") || strings.Contains(s, "macOS") {
			t.Errorf("%s", s)
		}
	}
	t.Setenv("GC_JOBS_URL", "")
	if s := try(3, "list"); !strings.Contains(s, "add it to a Linux machine on the page Machines") {
		t.Error(s)
	}
}
