// Package ghchecks reads the results of the checks of a commit from the parts of the
// GitHub API that a fine-grained token can read: GitHub Actions and commit statuses.
// GitHub has no permission "Checks" for such a token, so the checks of other services
// (check runs of a GitHub App) are not in the answer. A caller must say so: a check that
// nobody can see did not pass.
package ghchecks

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// Refused is the text of GitHub when a fine-grained token does not have a permission.
// For a GitHub App the text is different.
const Refused = "Resource not accessible by personal access token"

// The buckets of a check. They are those of "gh pr checks".
const (
	Pass    = "pass"
	Fail    = "fail"
	Pending = "pending"
	Skipped = "skipping"
	Cancel  = "cancel"
)

// order of the buckets in a report: what needs work is first.
var order = []string{Fail, Cancel, Pending, Pass, Skipped}

// maxPages bounds a list. More than that is an error, not a short answer.
const maxPages = 10

// Get reads one path of the GitHub API, for example "/repos/o/r/actions/runs".
type Get func(ctx context.Context, path string) (status int, body []byte, err error)

// Check is one check, with the fields of "gh pr checks --json".
type Check struct {
	Bucket      string    `json:"bucket"`
	CompletedAt time.Time `json:"completedAt"`
	Description string    `json:"description"`
	Event       string    `json:"event"`
	Link        string    `json:"link"`
	Name        string    `json:"name"`
	StartedAt   time.Time `json:"startedAt"`
	State       string    `json:"state"`
	Workflow    string    `json:"workflow"`
}

// Report has the checks of one commit that the token can see.
type Report struct {
	Checks []Check
	// Missing are the permissions that the token does not have, with their names on
	// GitHub. The checks behind them are not known.
	Missing []string
}

// Count gives the number of checks in a bucket.
func (r Report) Count(bucket string) int {
	n := 0
	for _, c := range r.Checks {
		if c.Bucket == bucket {
			n++
		}
	}
	return n
}

type run struct {
	ID         int64     `json:"id"`
	Workflow   int64     `json:"workflow_id"`
	Name       string    `json:"name"`
	Event      string    `json:"event"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	Link       string    `json:"html_url"`
	Started    time.Time `json:"run_started_at"`
	Updated    time.Time `json:"updated_at"`
}

type job struct {
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	Link       string    `json:"html_url"`
	Started    time.Time `json:"started_at"`
	Completed  time.Time `json:"completed_at"`
}

type status struct {
	Context     string    `json:"context"`
	State       string    `json:"state"`
	Description string    `json:"description"`
	Link        string    `json:"target_url"`
	Created     time.Time `json:"created_at"`
}

// Read gives the checks of the commit sha in repo (owner/name).
func Read(ctx context.Context, get Get, repo, sha string) (Report, error) {
	var out Report
	runs, ok, err := list[run](ctx, get, "/repos/"+repo+"/actions/runs?head_sha="+url.QueryEscape(sha), "workflow_runs")
	if err != nil {
		return Report{}, err
	}
	if !ok {
		out.Missing = append(out.Missing, "Actions")
	}
	for _, r := range newest(runs) {
		jobs, ok, err := list[job](ctx, get, fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?filter=latest", repo, r.ID), "jobs")
		if err != nil {
			return Report{}, err
		}
		if !ok {
			return Report{}, fmt.Errorf("GitHub gives the run %d but not its jobs", r.ID)
		}
		out.Checks = append(out.Checks, ofRun(r, jobs)...)
	}
	statuses, ok, err := list[status](ctx, get, "/repos/"+repo+"/commits/"+url.PathEscape(sha)+"/status?", "statuses")
	if err != nil {
		return Report{}, err
	}
	if !ok {
		out.Missing = append(out.Missing, "Commit statuses")
	}
	for _, s := range statuses {
		out.Checks = append(out.Checks, Check{Bucket: bucket(s.State), Description: s.Description, Link: s.Link, Name: s.Context, StartedAt: s.Created, State: strings.ToUpper(s.State)})
	}
	for i := range out.Checks {
		c := &out.Checks[i]
		// The names come from the repository: one line, and no control characters.
		c.Name, c.Workflow, c.Description = safetext.Line(c.Name, 200), safetext.Line(c.Workflow, 200), safetext.Line(c.Description, 200)
	}
	slices.SortStableFunc(out.Checks, func(a, b Check) int {
		if d := slices.Index(order, a.Bucket) - slices.Index(order, b.Bucket); d != 0 {
			return d
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out, nil
}

// newest keeps the newest run of each workflow and event: a pull request that was closed
// and opened again has an old run for the same commit.
func newest(runs []run) []run {
	type key struct {
		workflow int64
		event    string
	}
	last := map[key]run{}
	for _, r := range runs {
		k := key{r.Workflow, r.Event}
		if r.ID > last[k].ID {
			last[k] = r
		}
	}
	return slices.DeleteFunc(slices.Clone(runs), func(r run) bool { return last[key{r.Workflow, r.Event}].ID != r.ID })
}

// ofRun gives the jobs of a run as checks. The jobs alone do not tell all: a job that
// needs another one comes later, and a run with a fault in its file has no job. Then the
// run is a check too.
func ofRun(r run, jobs []job) []Check {
	var out []Check
	for _, j := range jobs {
		state := stateOf(j.Status, j.Conclusion)
		out = append(out, Check{Bucket: bucket(state), CompletedAt: j.Completed, Event: r.Event, Link: j.Link, Name: j.Name, StartedAt: j.Started, State: strings.ToUpper(state), Workflow: r.Name})
	}
	state := stateOf(r.Status, r.Conclusion)
	b := bucket(state)
	if slices.ContainsFunc(out, func(c Check) bool { return c.Bucket == b }) || b == Pass && len(out) > 0 {
		return out
	}
	own := Check{Bucket: b, Event: r.Event, Link: r.Link, Name: r.Name, StartedAt: r.Started, State: strings.ToUpper(state), Workflow: r.Name}
	if b != Pending {
		own.CompletedAt = r.Updated
	}
	return append(out, own)
}

// stateOf gives the conclusion of a completed run or job, else its status.
func stateOf(status, conclusion string) string {
	if status != "completed" {
		return status
	}
	if conclusion == "" {
		return "unknown"
	}
	return conclusion
}

func bucket(state string) string {
	switch state {
	case "success":
		return Pass
	case "skipped", "neutral":
		return Skipped
	case "cancelled":
		return Cancel
	case "queued", "in_progress", "waiting", "requested", "pending":
		return Pending
	}
	// failure, error, timed_out, action_required, startup_failure, stale, and a word that
	// is new: nothing that is not known passes.
	return Fail
}

// list reads all pages of a list. ok is false when the token does not have the permission.
func list[T any](ctx context.Context, get Get, path, field string) (all []T, ok bool, err error) {
	for page := 1; page <= maxPages; page++ {
		code, body, err := get(ctx, fmt.Sprintf("%s&per_page=100&page=%d", path, page))
		if err != nil {
			return nil, false, err
		}
		var in map[string]json.RawMessage
		bad := json.Unmarshal(body, &in)
		if code != http.StatusOK {
			var message string
			_ = json.Unmarshal(in["message"], &message)
			if code == http.StatusForbidden && strings.Contains(message, Refused) {
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("GitHub answered HTTP %d: %s", code, safetext.Line(message, 200))
		}
		var total int
		var some []T
		if bad == nil {
			bad = json.Unmarshal(in["total_count"], &total)
		}
		if bad == nil {
			bad = json.Unmarshal(in[field], &some)
		}
		if bad != nil {
			return nil, false, fmt.Errorf("the answer of GitHub is not readable: %w", bad)
		}
		all = append(all, some...)
		if len(all) >= total || len(some) == 0 {
			return all, true, nil
		}
	}
	return nil, false, fmt.Errorf("the commit has more than %d results", maxPages*100)
}
