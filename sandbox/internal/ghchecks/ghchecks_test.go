package ghchecks

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

const refused = `{"message":"` + Refused + `","status":"403"}`

// github is a fake GitHub API: the first key that a path has gives the answer.
func github(answers map[string]string) Get {
	return func(_ context.Context, path string) (int, []byte, error) {
		for part, body := range answers {
			if strings.Contains(path, part) {
				if strings.Contains(body, `"message"`) {
					return 403, []byte(body), nil
				}
				return 200, []byte(body), nil
			}
		}
		return 404, []byte(`{"message":"Not Found"}`), nil
	}
}

const noRuns, noStatuses = `{"total_count":0,"workflow_runs":[]}`, `{"state":"pending","total_count":0,"statuses":[]}`

func lines(r Report) string {
	var out []string
	for _, c := range r.Checks {
		out = append(out, c.Name+" "+c.Bucket+" "+c.State)
	}
	return strings.Join(append(out, r.Missing...), "; ")
}

func TestRead(t *testing.T) {
	one := func(status, conclusion string) string {
		return fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":5,"workflow_id":1,"name":"CI","event":"push","status":%q,"conclusion":%q}]}`, status, conclusion)
	}
	jobs := func(all ...string) string {
		var list []string
		for _, j := range all {
			f := strings.Split(j, " ")
			list = append(list, fmt.Sprintf(`{"name":%q,"status":%q,"conclusion":%q}`, f[0], f[1], f[2]))
		}
		return fmt.Sprintf(`{"total_count":%d,"jobs":[%s]}`, len(list), strings.Join(list, ","))
	}
	for _, c := range []struct{ name, runs, jobs, statuses, want string }{
		{"all passed", one("completed", "success"), jobs("lint completed success", "extra completed skipped"), noStatuses, "lint pass SUCCESS; extra skipping SKIPPED"},
		{"a job failed while the others run", one("in_progress", ""), jobs("lint completed failure", "test in_progress "), noStatuses, "lint fail FAILURE; test pending IN_PROGRESS"},
		{"the next job is not there yet", one("in_progress", ""), jobs("lint completed success"), noStatuses, "CI pending IN_PROGRESS; lint pass SUCCESS"},
		{"a run that failed with no job", one("completed", "startup_failure"), jobs(), noStatuses, "CI fail STARTUP_FAILURE"},
		{"a run that waits for an approval", one("completed", "action_required"), jobs(), noStatuses, "CI fail ACTION_REQUIRED"},
		{"a job that the run ignores", one("completed", "success"), jobs("try completed failure"), noStatuses, "try fail FAILURE"},
		{"a word that is new", one("completed", "odd"), jobs("lint completed odd"), noStatuses, "lint fail ODD"},
		{"cancelled", one("completed", "cancelled"), jobs("lint completed cancelled"), noStatuses, "lint cancel CANCELLED"},
		{"commit statuses", noRuns, "", `{"state":"failure","total_count":3,"statuses":[{"context":"a","state":"success"},{"context":"b","state":"error"},{"context":"c","state":"pending"}]}`, "b fail ERROR; c pending PENDING; a pass SUCCESS"},
		{"nothing", noRuns, "", noStatuses, ""},
		{"no permission for Actions", refused, "", noStatuses, "Actions"},
		{"no permission for commit statuses", one("completed", "success"), jobs("lint completed success"), refused, "lint pass SUCCESS; Commit statuses"},
		{"no permission", refused, "", refused, "Actions; Commit statuses"},
		{"a name with control characters", noRuns, "", `{"total_count":1,"statuses":[{"context":"a\n\u001b[2Jb\tpass","state":"failure"}]}`, "a [2Jb pass fail FAILURE"},
	} {
		r, err := Read(context.Background(), github(map[string]string{"/actions/runs?": c.runs, "/jobs?": c.jobs, "/status?": c.statuses}), "o/r", "abc")
		if got := lines(r); err != nil || got != c.want {
			t.Errorf("%s: %q %v, want %q", c.name, got, err, c.want)
		}
	}
}

// An old run of the same workflow for the same commit does not count.
func TestTheNewestRunCounts(t *testing.T) {
	runs := `{"total_count":3,"workflow_runs":[
		{"id":9,"workflow_id":1,"name":"CI","event":"pull_request","status":"completed","conclusion":"success"},
		{"id":8,"workflow_id":1,"name":"CI","event":"push","status":"completed","conclusion":"success"},
		{"id":7,"workflow_id":1,"name":"CI","event":"pull_request","status":"completed","conclusion":"failure"}]}`
	job := func(name, conclusion string) string {
		return fmt.Sprintf(`{"total_count":1,"jobs":[{"name":%q,"status":"completed","conclusion":%q}]}`, name, conclusion)
	}
	r, err := Read(context.Background(), github(map[string]string{"/actions/runs?": runs, "/9/jobs": job("new", "success"), "/8/jobs": job("other", "success"), "/7/jobs": job("old", "failure"), "/status?": noStatuses}), "o/r", "abc")
	if got := lines(r); err != nil || got != "new pass SUCCESS; other pass SUCCESS" {
		t.Errorf("%q %v", got, err)
	}
}

func TestReadAllPages(t *testing.T) {
	get := func(_ context.Context, path string) (int, []byte, error) {
		u, _ := url.Parse(path)
		if !strings.HasSuffix(u.Path, "/status") {
			return 200, []byte(noRuns), nil
		}
		state := "success"
		if u.Query().Get("page") == "3" {
			state = "failure"
		}
		return 200, []byte(`{"total_count":3,"statuses":[{"context":"s` + u.Query().Get("page") + `","state":"` + state + `"}]}`), nil
	}
	r, err := Read(context.Background(), get, "o/r", "abc")
	if got := lines(r); err != nil || got != "s3 fail FAILURE; s1 pass SUCCESS; s2 pass SUCCESS" {
		t.Errorf("%q %v", got, err)
	}
	// A list that does not end is an error, not a short answer.
	endless := func(context.Context, string) (int, []byte, error) {
		return 200, []byte(`{"total_count":5000,"statuses":[{"context":"s","state":"success"}],"workflow_runs":[{"id":1}],"jobs":[{"name":"j"}]}`), nil
	}
	if _, err := Read(context.Background(), endless, "o/r", "abc"); err == nil {
		t.Error("a list with no end gives an answer")
	}
}

// A fault is an error. It is never an empty list, and never a missing permission.
func TestAFaultIsAnError(t *testing.T) {
	for name, get := range map[string]Get{
		"no answer": func(context.Context, string) (int, []byte, error) { return 0, nil, errors.New("no network") },
		"too many": func(context.Context, string) (int, []byte, error) {
			return 403, []byte(`{"message":"API rate limit exceeded"}`), nil
		},
		"not JSON":      func(context.Context, string) (int, []byte, error) { return 200, []byte(`<html>`), nil },
		"other JSON":    func(context.Context, string) (int, []byte, error) { return 200, []byte(`{"total_count":0}`), nil },
		"fault, a page": func(context.Context, string) (int, []byte, error) { return 502, []byte(`<html>`), nil },
	} {
		if r, err := Read(context.Background(), get, "o/r", "abc"); err == nil || len(r.Checks)+len(r.Missing) != 0 {
			t.Errorf("%s: %v %v", name, r, err)
		}
	}
}
