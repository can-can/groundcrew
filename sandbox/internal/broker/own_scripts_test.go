package broker

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// The scripts of the skill groundcrew with this broker: the owner permits the agent, a
// change that is not pushed goes to a Mac, a test fails, only this test runs again, and
// the film comes back. scripts/test/skill_test.mjs has the other tests of the scripts.
func TestSkillScriptsWithTheBroker(t *testing.T) {
	for _, p := range []string{"sh", "git", "curl"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	f := newOwnFix(t)
	skill, err := filepath.Abs("../../../skills/groundcrew")
	must(t, err)
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	must(t, os.MkdirAll(bin, 0o755))
	// A keychain that is a file.
	must(t, os.WriteFile(filepath.Join(bin, "security"), []byte(`#!/bin/sh
case "$1" in
  -i) sed -n 's/.*-w "\([^"]*\)".*/\1/p' > "$HOME/keychain" ;;
  *) [ -s "$HOME/keychain" ] && cat "$HOME/keychain" ;;
esac
`), 0o755))
	repo := filepath.Join(home, "app")
	env := append(os.Environ(), "HOME="+home, "PATH="+bin+":"+os.Getenv("PATH"), "GC_URL="+f.page.url, "GC_POLL=0.05", "TMPDIR="+home, "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
	command := func(dir, name string, args ...string) *exec.Cmd {
		c := exec.Command(name, args...)
		c.Dir, c.Env = dir, env
		return c
	}
	run := func(want int, script string, args ...string) string {
		t.Helper()
		c := command(repo, "sh", append([]string{filepath.Join(skill, script)}, args...)...)
		var errs strings.Builder
		c.Stderr = &errs
		b, _ := c.Output()
		if c.ProcessState.ExitCode() != want {
			t.Fatalf("%s %v: exit %d\n%s%s", script, args, c.ProcessState.ExitCode(), b, errs.String())
		}
		return string(b)
	}
	must(t, os.MkdirAll(filepath.Join(repo, "tests"), 0o755))
	must(t, os.WriteFile(filepath.Join(repo, "tests", "plan.yml"), []byte("tests:\n  - xctest: App/Login\n  - xctest: App/Pay\n"), 0o644))
	for _, args := range [][]string{{"init", "-q", "-b", "gc-11"}, {"remote", "add", "origin", "https://github.com/own/rep.git"}, {"add", "-A"}, {"commit", "-q", "-m", "first"}, {"update-ref", "refs/remotes/origin/gc-11", "HEAD"}} {
		if b, err := command(repo, "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
	}
	// The change is not in a commit.
	must(t, os.WriteFile(filepath.Join(repo, "fix.swift"), []byte("let fixed = true\n"), 0o644))

	connect := command(repo, "sh", filepath.Join(skill, "api.sh"), "connect")
	var said strings.Builder
	connect.Stdout = &said
	must(t, connect.Start())
	until(t, "a request of the agent", func() bool { return len(f.o.pairs.Waiting()) == 1 })
	code := f.view().Requests[0].Code
	f.owner(204, "POST", "/api/own-agents/allow", `{"code":"`+code+`","macos":true,"services":["linear"]}`)
	must(t, connect.Wait())
	if !strings.Contains(said.String(), code) || !strings.Contains(said.String(), "http://localhost:3200/#connect") || !strings.Contains(said.String(), "Claude Code is connected") {
		t.Fatalf("connect: %s", said.String())
	}
	if out := run(0, "api.sh", "GET", "/v1/me"); !strings.Contains(out, `"task":"own/rep gc-11"`) {
		t.Fatalf("the name of the task: %s", out)
	}
	if out := run(0, "api.sh", "POST", "/v1/connector/v1/actions/linear.list_issues", "-d", `{"input":{}}`); !strings.Contains(out, "The app stops") {
		t.Fatalf("the connector: %s", out)
	}
	run(1, "api.sh", "POST", "/v1/connector/v1/actions/linear.create_issue", "-d", `{"input":{}}`)

	// The job and the test both use these three. The programs between them give no order that
	// the race detector knows.
	var mu sync.Mutex
	results := testplan.Results{Plan: "tests/plan.yml", Exit: 1, Items: []testplan.ItemResult{item("App/Login", testplan.Failed, "test_open failed"), item("App/Pay", testplan.Passed)}}
	var patch string
	var selected []testplan.Sel
	f.jobs.mu.Lock()
	f.jobs.Exec = func(_ context.Context, _ *TartManager, jr *jobRun, logw *os.File) (int, error) {
		mu.Lock()
		patch, selected = string(jr.patch), jr.spec.Test.Select
		exit := results.Exit
		b, _ := json.Marshal(results)
		mu.Unlock()
		_, _ = logw.WriteString("test_open: the button is not there\n")
		dir := filepath.Join(jr.dir, "artifacts", "test", "videos")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return -1, err
		}
		if err := os.WriteFile(filepath.Join(dir, "iphone 17.mp4"), []byte("film"), 0o644); err != nil {
			return -1, err
		}
		time.Sleep(300 * time.Millisecond) // longer than the read limit of the page
		return exit, os.WriteFile(filepath.Join(dir, "..", "results.json"), b, 0o644)
	}
	f.jobs.mu.Unlock()
	first := strings.TrimSpace(run(0, "send.sh", "test", "tests/plan.yml"))
	if out := run(1, "send.sh", "wait", first); !strings.Contains(out, "failed") || !strings.Contains(out, "--failed-of "+first) {
		t.Fatalf("wait: %s", out)
	}
	mu.Lock()
	if !strings.Contains(patch, "+let fixed = true") || len(selected) != 0 {
		t.Errorf("the patch: %s, selection %v", patch, selected)
	}
	mu.Unlock()
	if out := run(0, "send.sh", "files", first, filepath.Join(home, "got")); !strings.Contains(out, "iphone 17.mp4") {
		t.Fatalf("files: %s", out)
	}
	if b, _ := os.ReadFile(filepath.Join(home, "got", "artifacts", "test", "videos", "iphone 17.mp4")); string(b) != "film" {
		t.Fatalf("the film has %q", b)
	}
	mu.Lock()
	results.Exit, results.Partial, results.Items = 0, true, []testplan.ItemResult{item("App/Login", testplan.Passed, "test_open passed")}
	mu.Unlock()
	second := strings.TrimSpace(run(0, "send.sh", "test", "tests/plan.yml", "--failed-of", first))
	run(0, "send.sh", "wait", second)
	mu.Lock()
	if len(selected) != 1 || selected[0].Entry != "App/Login" {
		t.Errorf("the second job ran %+v", selected)
	}
	mu.Unlock()
	// The access ends at once.
	f.owner(204, "POST", "/api/own-agents/"+f.view().Agents[0].ID+"/remove", "")
	run(1, "api.sh", "GET", "/v1/me")
	if len(f.sb.creates) != 0 {
		t.Fatalf("%d sandboxes started", len(f.sb.creates))
	}
}
