package broker

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The wrapper of gh in a sandbox tells the proxy the repository of the command.
func TestTheWrapperOfGhGivesTheRepository(t *testing.T) {
	sh, err := exec.LookPath("sh")
	must(t, err)
	wrapper, err := filepath.Abs("../../gh-wrapper.sh")
	must(t, err)
	dir := t.TempDir()
	real := filepath.Join(dir, "gh")
	must(t, os.WriteFile(real, []byte("#!/bin/sh\nprintf '%s|%s|' \"$HTTPS_PROXY\" \"$SSL_CERT_FILE\"\nprintf '%s,' \"$@\"\n"), 0o755))
	repo := func(url string) string {
		d := t.TempDir()
		must(t, exec.Command("git", "init", "-q", d).Run())
		if url != "" {
			must(t, exec.Command("git", "-C", d, "remote", "add", "origin", url).Run())
		}
		return d
	}
	run := func(dir string, env []string, args ...string) string {
		cmd := exec.Command(sh, append([]string{wrapper}, args...)...)
		cmd.Dir = dir
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GC_GH_REAL=" + real}, env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	on := []string{"GC_GH_PROXY=http://x:abc123@10.0.0.2:8191", "GC_GH_CA=/ca.pem"}
	for _, c := range []struct {
		name, origin, want string
		env, args          []string
	}{
		{"the origin", "https://github.com/ada/tool.git", "ada%2Ftool", nil, []string{"pr", "list"}},
		{"the origin with ssh", "git@github.com:ada/my.tool.git", "ada%2Fmy.tool", nil, []string{"pr", "list"}},
		{"-R", "https://github.com/ada/tool", "acme%2Fshop", nil, []string{"pr", "list", "-R", "acme/shop"}},
		{"--repo with a host", "", "acme%2Fshop", nil, []string{"--repo=github.com/acme/shop", "pr", "list"}},
		{"GH_REPO", "https://github.com/ada/tool", "acme%2Fshop", []string{"GH_REPO=acme/shop"}, []string{"pr", "list"}},
		{"no repository", "", "x", nil, []string{"api", "user"}},
		{"not a name", "", "x", nil, []string{"-R", "a b|c/d&e", "api", "user"}},
		{"a folder", "/srv/git/tool.git", "x", nil, []string{"pr", "list"}},
		{name: "a text that looks like a flag", origin: "https://github.com/ada/tool.git", args: []string{"issue", "create", "--body", "-R", "--title", "-Rx/y"}, want: "ada%2Ftool"},
	} {
		want := "http://" + c.want + ":abc123@10.0.0.2:8191|/ca.pem|" + strings.Join(c.args, ",") + ","
		if got := run(repo(c.origin), append(c.env, on...), c.args...); got != want {
			t.Errorf("%s: %s, want %s", c.name, got, want)
		}
	}
	if got := run(repo("https://github.com/ada/tool"), nil, "pr", "list"); got != "||pr,list," {
		t.Errorf("with no proxy: %s", got)
	}
}

// gh pr checks in a sandbox, with all its parts: the wrapper, gh-checks and the GitHub
// proxy. GitHub is fake. With GC_TEST_GH=/usr/local/libexec/gh (in a sandbox), gh is the
// real one; else it is a script that gives the errors of the real one.
func TestGhPrChecksInASandbox(t *testing.T) {
	sh, err := exec.LookPath("sh")
	must(t, err)
	wrapper, err := filepath.Abs("../../gh-wrapper.sh")
	must(t, err)
	dir := t.TempDir()
	checks := filepath.Join(dir, "gh-checks")
	if out, err := exec.Command("go", "build", "-o", checks, "../../cmd/gh-checks").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	gh := os.Getenv("GC_TEST_GH")
	realGH := gh != ""
	if !realGH {
		gh = filepath.Join(dir, "gh")
		must(t, os.WriteFile(gh, []byte(`#!/bin/sh
case "$*" in
  "pr view --json headRefOid,url"*) echo '{"headRefOid":"`+ghTestSHA+`","url":"https://github.com/acme/shop/pull/7"}' ;;
  *) echo "GraphQL: Resource not accessible by personal access token (node.statusCheckRollup.nodes.0.commit.statusCheckRollup.contexts.nodes.0)" >&2; exit 1 ;;
esac
`), 0o755))
	}
	const (
		refused  = `{"message":"Resource not accessible by personal access token"}`
		noneSeen = `{"total_count":0,"workflow_runs":[],"statuses":[]}`
		scope    = "This list has only GitHub Actions and commit statuses."
	)
	run := func(status, conclusion string) string {
		return fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":5,"workflow_id":1,"name":"CI","event":"pull_request","status":%q,"conclusion":%q}]}`, status, conclusion)
	}
	jobs := func(second string) string {
		return `{"total_count":2,"jobs":[{"name":"lint","status":"completed","conclusion":"success","started_at":"2027-01-02T03:00:00Z","completed_at":"2027-01-02T03:01:05Z","html_url":"https://github.com/acme/shop/actions/runs/5/job/6"},
			{"name":"test",` + second + `,"started_at":"2027-01-02T03:00:00Z","html_url":"https://github.com/acme/shop/actions/runs/5/job/7"}]}`
	}
	for _, c := range []struct {
		name                 string
		app                  bool
		runs, jobs, statuses string
		code                 int
		want                 []string
	}{
		{"1 passed", false, run("completed", "success"), jobs(`"status":"completed","conclusion":"success","completed_at":"2027-01-02T03:04:10Z"`), noneSeen, 0, []string{"lint\tpass\t1m5s", "test\tpass\t4m10s", "passed (2 pass)", scope}},
		{"2 failed", false, run("completed", "failure"), jobs(`"status":"completed","conclusion":"failure","completed_at":"2027-01-02T03:04:10Z"`), noneSeen, 1, []string{"test\tfail\t4m10s", "failed (1 fail, 1 pass)", scope}},
		{"3 not finished", false, run("in_progress", ""), jobs(`"status":"in_progress","conclusion":null`), noneSeen, 8, []string{"test\tpending", "not finished (1 pending, 1 pass)", scope}},
		{"4 no checks", false, noneSeen, "", noneSeen, 1, []string{"no checks seen. This is not a pass", scope}},
		{"5 a GitHub App", true, run("completed", "success"), jobs(`"status":"completed","conclusion":"success"`), noneSeen, 0, []string{"lint\tpass\t1m5s", "other service\tpass"}},
		{"6 no permission", false, refused, "", noneSeen, 1, []string{"not known", `does not have the permission "Actions" (Read-only) for acme/shop`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.app && !realGH {
				t.Skip("only with the real gh: GC_TEST_GH=/usr/local/libexec/gh")
			}
			f := newGHProxyFixture(t)
			var asked []string
			f.proxy.Upstream = roundTrip(func(r *http.Request) (*http.Response, error) {
				if a := r.Header.Get("Authorization"); a != "Bearer github_pat_real" {
					t.Errorf("%s has Authorization %q", r.URL.Path, a)
				}
				code, body := 200, ""
				switch path := r.URL.Path; {
				case path == "/graphql":
					b, _ := io.ReadAll(r.Body)
					body = fakeGraphQL(string(b), c.app)
				case strings.HasSuffix(path, "/actions/runs"):
					body = c.runs
				case strings.HasSuffix(path, "/jobs"):
					body = c.jobs
				case strings.HasSuffix(path, "/status"):
					body = c.statuses
				}
				if r.URL.Path != "/graphql" {
					asked = append(asked, r.URL.Path)
				}
				if body == refused {
					code = 403
				}
				return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			ca := filepath.Join(t.TempDir(), "ca.pem")
			must(t, os.WriteFile(ca, f.proxy.CAPEM(), 0o600))
			tok := f.proxy.Grant(issueKey("i1"), fixedSource("github_pat_real"), "")
			cmd := exec.Command(sh, wrapper, "pr", "checks", "7", "-R", "acme/shop")
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GH_TOKEN=" + GitHubTokenPlaceholder, "GC_GH_REAL=" + gh, "GC_GH_CHECKS=" + checks, "GC_GH_PROXY=http://x:" + tok + "@" + f.addr, "GC_GH_CA=" + ca}
			out, _ := cmd.CombinedOutput()
			t.Logf("$ gh pr checks 7\n%s[exit code %d]", out, cmd.ProcessState.ExitCode())
			if cmd.ProcessState.ExitCode() != c.code {
				t.Errorf("exit code %d, want %d", cmd.ProcessState.ExitCode(), c.code)
			}
			for _, want := range c.want {
				if !strings.Contains(string(out), want) {
					t.Errorf("no %q", want)
				}
			}
			if c.app != !strings.Contains(string(out), scope) || c.app != (len(asked) == 0) {
				t.Errorf("the GitHub App: %t, asked %v", c.app, asked)
			}
			if strings.Contains(string(out), tok) || strings.Contains(string(out), "github_pat_real") {
				t.Error("the output has a token")
			}
		})
	}
}

const ghTestSHA = "0123456789abcdef0123456789abcdef01234567"

// fakeGraphQL answers the questions of gh 2 about the pull request 7 of acme/shop. GitHub
// refuses the checks to a token, and gives them to a GitHub App.
func fakeGraphQL(query string, app bool) string {
	switch {
	case strings.Contains(query, "__type("):
		return `{"data":{}}`
	case !strings.Contains(query, "contexts("):
		return `{"data":{"repository":{"pullRequest":{"id":"PR_7","number":7,"url":"https://github.com/acme/shop/pull/7","headRefName":"fix","headRefOid":"` + ghTestSHA + `"}}}}`
	}
	nodes, errs := `null`, `,"errors":[{"type":"FORBIDDEN","path":["node","statusCheckRollup","nodes",0,"commit","statusCheckRollup","contexts","nodes",0],"message":"Resource not accessible by personal access token"}]`
	if app {
		one := `{"__typename":"CheckRun","name":"%s","checkSuite":{"workflowRun":{"event":"pull_request","workflow":{"name":"%s"}}},"status":"COMPLETED","conclusion":"SUCCESS","startedAt":"2027-01-02T03:00:00Z","completedAt":"2027-01-02T03:01:05Z","detailsUrl":"https://github.com/acme/shop/actions/runs/5/job/6"}`
		nodes, errs = fmt.Sprintf(one, "lint", "CI")+","+fmt.Sprintf(one, "other service", ""), ""
	}
	return `{"data":{"node":{"statusCheckRollup":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":[` + nodes + `],"pageInfo":{"hasNextPage":false,"endCursor":""}}}}}]}}}` + errs + `}`
}
