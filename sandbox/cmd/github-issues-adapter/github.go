package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// github is a client for the few routes of the GitHub API that the adapter uses.
type github struct {
	api   string
	token string
}

type issue struct {
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	State       string    `json:"state"` // open or closed
	URL         string    `json:"html_url"`
	Updated     time.Time `json:"updated_at"` // in seconds
	Comments    int       `json:"comments"`
	User        user      `json:"user"`
	Association string    `json:"author_association"`
	Labels      []label   `json:"labels"`
	PullRequest *struct{} `json:"pull_request"` // not nil: it is a pull request
}

type label struct {
	Name string `json:"name"`
}

// worksOn tells if agent has this issue: it is open and has the label.
func (i issue) worksOn(agent string) bool {
	return i.State == "open" && slices.ContainsFunc(i.Labels, func(l label) bool { return strings.EqualFold(l.Name, labelOf(agent)) })
}

// event is a change of an issue.
type event struct {
	Event string `json:"event"` // labeled, reopened, and more
	Actor user   `json:"actor"`
	Label label  `json:"label"`
}

type user struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Type  string `json:"type"` // User, Bot, Organization
}

type comment struct {
	ID          int64     `json:"id"`
	Body        string    `json:"body"`
	User        user      `json:"user"`
	Created     time.Time `json:"created_at"`
	Association string    `json:"author_association"`
}

// marker is in each comment that is not from a person for the agent.
const marker = "<!-- groundcrew -->"

// canWrite tells if a person with this association can write to the repository. On a public
// repository, each person of the world can write an issue or a comment.
func canWrite(association string) bool {
	return slices.Contains([]string{"OWNER", "MEMBER", "COLLABORATOR"}, association)
}

// forAgent tells if c is from a person who can give work to an agent.
func (c comment) forAgent() bool {
	return canWrite(c.Association) && c.User.Type != "Bot" && !c.marked()
}

// marked: a reply that has the marker in a quote is from a person.
func (c comment) marked() bool {
	return strings.Contains("\n"+c.Body, "\n"+marker)
}

// apiError is an answer of GitHub that is not a success.
type apiError struct {
	Status  int
	Message string
	Until   time.Time // not zero: a rate limit that ends then
}

func (e *apiError) Error() string { return fmt.Sprintf("GitHub answered %d: %s", e.Status, e.Message) }

func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

const (
	pageSize = 100
	pagesMax = 10
)

var githubClient = &http.Client{
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		first := via[0]
		if req.URL.Host != first.URL.Host || (first.URL.Scheme == "https" && req.URL.Scheme != "https") {
			return errors.New("refused redirect to another host")
		}
		// Go turns POST into GET on 301/302/303; stop so a write is not lost.
		if req.Method != first.Method {
			return http.ErrUseLastResponse
		}
		return nil
	},
}

// do sends a request. With an etag, the status can be 304, and out does not change.
func (g github) do(ctx context.Context, method, path, etag string, in, out any) (http.Header, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.api+path, body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "groundcrew")
	req.Header.Set("Authorization", "Bearer "+g.token)
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := githubClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return resp.Header, resp.StatusCode, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode/100 != 2 {
		e := &apiError{Status: resp.StatusCode, Until: limitEnd(resp)}
		var v struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(b, &v) == nil {
			e.Message = v.Message
		}
		return nil, e.Status, e
	}
	if out != nil {
		err = json.Unmarshal(b, out)
	}
	return resp.Header, resp.StatusCode, err
}

func limitEnd(r *http.Response) time.Time {
	if r.StatusCode != http.StatusForbidden && r.StatusCode != http.StatusTooManyRequests {
		return time.Time{}
	}
	if s, err := strconv.Atoi(r.Header.Get("Retry-After")); err == nil {
		return time.Now().Add(time.Duration(s) * time.Second)
	}
	if t, err := strconv.ParseInt(r.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && r.Header.Get("X-RateLimit-Remaining") == "0" {
		return time.Unix(t, 0)
	}
	return time.Time{}
}

// all reads each page of a list.
func all[T any](ctx context.Context, g github, path string, q url.Values, etag string) (list []T, newTag string, err error) {
	q.Set("per_page", strconv.Itoa(pageSize))
	for page := 1; page <= pagesMax; page++ {
		q.Set("page", strconv.Itoa(page))
		var part []T
		h, status, err := g.do(ctx, "GET", path+"?"+q.Encode(), etag, nil, &part)
		if err != nil {
			return nil, "", err
		}
		if status == http.StatusNotModified {
			return nil, etag, nil
		}
		if page == 1 {
			etag = ""
			// An ETag of page 1 covers the whole list only when there is no page 2.
			if len(part) < pageSize {
				newTag = h.Get("ETag")
			}
		}
		list = append(list, part...)
		if len(part) < pageSize {
			break
		}
	}
	return list, newTag, nil
}

func (g github) repo(ctx context.Context, name string) (r struct {
	ID        int64  `json:"id"`
	Name      string `json:"full_name"`
	HasIssues bool   `json:"has_issues"`
	Archived  bool   `json:"archived"`
}, err error) {
	_, _, err = g.do(ctx, "GET", "/repos/"+name, "", nil, &r)
	return r, err
}

func (g github) repoByID(ctx context.Context, id int64) (r struct {
	ID   int64  `json:"id"`
	Name string `json:"full_name"`
}, err error) {
	_, _, err = g.do(ctx, "GET", fmt.Sprintf("/repositories/%d", id), "", nil, &r)
	return r, err
}

// addLabel makes the label of agent. It is good when the label is there.
func (g github) addLabel(ctx context.Context, repo, agent string) error {
	_, status, err := g.do(ctx, "POST", "/repos/"+repo+"/labels", "", map[string]string{
		"name": labelOf(agent), "color": "5319e7", "description": "Groundcrew: " + agents[agent] + " works on this issue",
	}, nil)
	if status == http.StatusUnprocessableEntity {
		return nil
	}
	return err
}

// openIssues are the open issues with the label of agent.
func (g github) openIssues(ctx context.Context, repo, agent string) ([]issue, error) {
	list, _, err := all[issue](ctx, g, "/repos/"+repo+"/issues", url.Values{"state": {"open"}, "labels": {labelOf(agent)}}, "")
	return list, err
}

// changedIssues are the issues that changed at since or later, the oldest change first.
// The list is empty when nothing is different from the answer with etag.
func (g github) changedIssues(ctx context.Context, repo string, since time.Time, etag string) ([]issue, string, error) {
	return all[issue](ctx, g, "/repos/"+repo+"/issues", url.Values{
		"state": {"all"}, "sort": {"updated"}, "direction": {"asc"}, "since": {since.UTC().Format(time.RFC3339)},
	}, etag)
}

func (g github) issue(ctx context.Context, repo string, n int) (i issue, err error) {
	_, _, err = g.do(ctx, "GET", issuePath(repo, n), "", nil, &i)
	return i, err
}

// given tells if a person who can write to the repository gave this issue to agent. The
// author can have no right to write, and can then change the text and open the closed issue
// again, or use a template that sets the label. Only a person with the right can do one of
// the two on an issue of a different person.
func (g github) given(ctx context.Context, repo string, i issue, agent string) (bool, error) {
	if canWrite(i.Association) {
		return true, nil
	}
	list, _, err := all[event](ctx, g, issuePath(repo, i.Number)+"/events", url.Values{}, "")
	if err != nil || len(list) >= pageSize*pagesMax { // the last events are not in the list
		return false, err
	}
	good := false
	for _, e := range list {
		switch {
		case e.Event == "transferred":
			good = false // events before a transfer are from a different repository
		case e.Event == "reopened" || e.Event == "labeled" && strings.EqualFold(e.Label.Name, labelOf(agent)):
			same := strings.EqualFold(e.Actor.Login, i.User.Login) || e.Actor.ID != 0 && e.Actor.ID == i.User.ID
			good = e.Actor.Login != "" && e.Actor.Type != "Bot" && !same
		}
	}
	return good, nil
}

// comments are the comments of an issue that changed at since or later (zero: all), the oldest first.
func (g github) comments(ctx context.Context, repo string, n int, since time.Time) ([]comment, error) {
	q := url.Values{}
	if !since.IsZero() {
		q.Set("since", since.UTC().Format(time.RFC3339))
	}
	list, _, err := all[comment](ctx, g, issuePath(repo, n)+"/comments", q, "")
	return list, err
}

func (g github) addComment(ctx context.Context, repo string, n int, text string) error {
	_, _, err := g.do(ctx, "POST", issuePath(repo, n)+"/comments", "", map[string]string{"body": text + "\n\n" + marker}, nil)
	return err
}

// eyes shows the person that the agent has the issue, or the comment with this ID.
func (g github) eyes(ctx context.Context, repo string, n int, comment int64) error {
	path := issuePath(repo, n)
	if comment != 0 {
		path = fmt.Sprintf("/repos/%s/issues/comments/%d", repo, comment)
	}
	_, _, err := g.do(ctx, "POST", path+"/reactions", "", map[string]string{"content": "eyes"}, nil)
	return err
}

func issuePath(repo string, n int) string { return fmt.Sprintf("/repos/%s/issues/%d", repo, n) }
