package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/ghchecks"
)

const (
	refusal = "GraphQL: Resource not accessible by personal access token (node.statusCheckRollup.nodes.0.commit.statusCheckRollup.contexts.nodes.0)"
	passed  = `{"total_count":1,"workflow_runs":[{"id":5,"workflow_id":1,"name":"CI","event":"push","status":"completed","conclusion":"success"}]}`
	runs    = `{"total_count":1,"workflow_runs":[{"id":5,"workflow_id":1,"name":"CI","event":"push","status":"in_progress","conclusion":null}]}`
	jobs    = `{"total_count":1,"jobs":[{"name":"lint","status":"completed","conclusion":"success","started_at":"2027-01-02T03:00:00Z","completed_at":"2027-01-02T03:01:05Z","html_url":"https://github.com/acme/shop/actions/runs/5/job/6"}]}`
	none    = `{"total_count":0,"statuses":[]}`
)

// fixture runs gh-checks with a fake gh (a script) and a fake GitHub API.
type fixture struct {
	program
	out, errs bytes.Buffer
	runs      []string // the answers for the list of the runs, one after the other
	asked     []string // what the API got
	waits     []time.Duration
}

func newFixture(t *testing.T, script string) *fixture {
	t.Helper()
	f := &fixture{runs: []string{passed}}
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.asked = append(f.asked, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			body := f.runs[0]
			if len(f.runs) > 1 {
				f.runs = f.runs[1:]
			}
			if strings.Contains(body, ghchecks.Refused) {
				w.WriteHeader(403)
			}
			fmt.Fprint(w, body)
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			fmt.Fprint(w, jobs)
		default:
			fmt.Fprint(w, none)
		}
	}))
	t.Cleanup(api.Close)
	f.program = program{gh: gh, api: api.URL, token: "tok", http: api.Client(), stdout: &f.out, stderr: &f.errs, wait: func(d time.Duration) { f.waits = append(f.waits, d) }}
	return f
}

// token is the gh of a token: GitHub refuses the checks, and gives the pull request.
const token = `case "$*" in
  "pr view --json headRefOid,url"*) echo '{"headRefOid":"0123456789abcdef","url":"https://github.com/acme/shop/pull/7"}' ;;
  *) echo "` + refusal + `" >&2; exit 1 ;;
esac
`

func TestTheAnswerOfGhDoesNotChange(t *testing.T) {
	for name, c := range map[string]struct {
		script    string
		code      int
		out, errs string
	}{
		"passed":                      {"echo lint; echo note >&2", 0, "lint\n", "note\n"},
		"pending":                     {"echo lint; exit 8", 8, "lint\n", ""},
		"failed":                      {"echo lint; exit 1", 1, "lint\n", ""},
		"no checks":                   {`echo "no checks reported on the 'x' branch" >&2; exit 1`, 1, "", "no checks reported on the 'x' branch\n"},
		"refused to a GitHub App":     {`echo "GraphQL: Resource not accessible by integration (x)" >&2; exit 1`, 1, "", "GraphQL: Resource not accessible by integration (x)\n"},
		"the pull request is refused": {"echo '" + refusal + "' >&2; exit 1", 1, "", refusal + "\n"},
	} {
		f := newFixture(t, c.script)
		if code := f.run([]string{"pr", "checks", "7"}); code != c.code || f.out.String() != c.out || f.errs.String() != c.errs || len(f.asked) != 0 {
			t.Errorf("%s: code %d, out %q, errs %q, asked %v", name, code, f.out.String(), f.errs.String(), f.asked)
		}
	}
}

func TestATokenGetsTheAnswerOfActions(t *testing.T) {
	f := newFixture(t, token)
	code := f.run([]string{"pr", "checks", "7", "-R", "acme/shop"})
	want := "lint\tpass\t1m5s\thttps://github.com/acme/shop/actions/runs/5/job/6\t\n\nResult for commit 0123456: passed (1 pass).\n" + scope + "\n"
	if code != 0 || f.out.String() != want || f.errs.Len() != 0 {
		t.Errorf("code %d, out %q, errs %q", code, f.out.String(), f.errs.String())
	}
	if len(f.asked) != 3 || f.asked[0] != "GET /repos/acme/shop/actions/runs Bearer tok" {
		t.Errorf("asked %q", f.asked)
	}
}

func TestAMissingPermissionIsNotAPass(t *testing.T) {
	refused := `{"message":"` + ghchecks.Refused + `"}`
	f := newFixture(t, token)
	f.runs = []string{refused}
	if code := f.run([]string{"pr", "checks"}); code != 1 || !strings.Contains(f.out.String(), `does not have the permission "Actions" (Read-only) for acme/shop`) || !strings.Contains(f.out.String(), "commit 0123456: not known.") {
		t.Errorf("code %d, out %q", code, f.out.String())
	}
	f = newFixture(t, token)
	f.runs = []string{refused}
	if code := f.run([]string{"pr", "checks", "--json", "name"}); code != 1 || f.out.Len() != 0 || !strings.Contains(f.errs.String(), `"Actions"`) {
		t.Errorf("JSON: code %d, out %q, errs %q", code, f.out.String(), f.errs.String())
	}
}

func TestWatch(t *testing.T) {
	f := newFixture(t, token)
	f.runs = []string{runs, runs, passed}
	if code := f.run([]string{"pr", "checks", "--watch", "-i", "30"}); code != 0 || fmt.Sprint(f.waits) != "[30s 30s]" || strings.Count(f.out.String(), "lint") != 1 {
		t.Errorf("code %d, waits %v, out %q", code, f.waits, f.out.String())
	}
	f = newFixture(t, token)
	f.runs = []string{runs}
	if code := f.run([]string{"pr", "checks"}); code != 8 || len(f.waits) != 0 || !strings.Contains(f.out.String(), "not finished (1 pending, 1 pass)") {
		t.Errorf("with no --watch: code %d, waits %v, out %q", code, f.waits, f.out.String())
	}
}

func TestJSON(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--json", "name,bucket"}, `[{"bucket":"pass","name":"lint"}]` + "\n"},
		{[]string{"--json=name,bucket,completedAt", "--jq", ".[].completedAt"}, "2027-01-02T03:01:05Z\n"},
		{[]string{"--json=name", "--jq", "-1"}, "-1\n"},
	} {
		if _, err := exec.LookPath("jq"); err != nil && slices.Contains(c.args, "--jq") {
			continue // the image of the Go tests has no jq; the sandbox image has it
		}
		f := newFixture(t, token)
		if code := f.run(append([]string{"pr", "checks", "7"}, c.args...)); code != 0 || f.out.String() != c.want || !strings.Contains(f.errs.String(), scope) {
			t.Errorf("%q: code %d, out %q, errs %q", c.args, code, f.out.String(), f.errs.String())
		}
	}
}

func TestWhatATokenCannotDo(t *testing.T) {
	for _, flag := range []string{"--required", "--template=x"} {
		f := newFixture(t, token)
		if code := f.run([]string{"pr", "checks", flag}); code != 1 || f.out.Len() != 0 || strings.Count(f.errs.String(), "\n") != 1 || !strings.Contains(f.errs.String(), strings.Split(flag, "=")[0]) {
			t.Errorf("%s: code %d, out %q, errs %q", flag, code, f.out.String(), f.errs.String())
		}
	}
}

func TestTheOtherCommandsSayWhatToRun(t *testing.T) {
	plain := `echo "gh: Resource not accessible by personal access token (HTTP 403)" >&2; exit 1`
	for _, c := range []struct {
		script string
		args   []string
		hint   bool
	}{
		{token, []string{"pr", "view", "7", "--json", "title,statusCheckRollup"}, true},
		{plain, []string{"api", "repos/acme/shop/commits/abc/check-runs"}, true},
		{plain, []string{"api", "graphql", "-f", "query={ statusCheckRollup }"}, true},
		// Here GitHub refuses a different thing.
		{plain, []string{"issue", "create", "--body", "see pr checks and statusCheckRollup"}, false},
	} {
		f := newFixture(t, c.script)
		code := f.run(c.args)
		if code != 1 || !strings.Contains(f.errs.String(), ghchecks.Refused) || strings.Contains(f.errs.String(), hint) != c.hint || len(f.asked) != 0 {
			t.Errorf("%q: code %d, errs %q, asked %v", c.args, code, f.errs.String(), f.asked)
		}
	}
}

func TestParse(t *testing.T) {
	for args, want := range map[string]options{
		"pr checks":                           {checks: true, interval: 10 * time.Second},
		"-R acme/shop pr checks 7 --watch":    {checks: true, repo: "acme/shop", pr: "7", watch: true, interval: 10 * time.Second},
		"pr checks -Racme/shop --watch=false": {checks: true, repo: "acme/shop", interval: 10 * time.Second},
		"pr checks -i=5 --fail-fast my-fix":   {checks: true, pr: "my-fix", failFast: true, interval: 5 * time.Second},
		"pr view checks":                      {interval: 10 * time.Second},
		"pr checks -- -odd":                   {checks: true, pr: "-odd", interval: 10 * time.Second},
		"pr checks -q .[0] --json a,b -t x":   {checks: true, jq: ".[0]", json: []string{"a", "b"}, template: true, interval: 10 * time.Second},
	} {
		if got := parse(strings.Fields(args)); fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
			t.Errorf("%s: %+v, want %+v", args, got, want)
		}
	}
}
