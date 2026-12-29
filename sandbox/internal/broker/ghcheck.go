package broker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// The check of a GitHub token that the owner gives: the broker asks GitHub who
// the token is, when the token ends, and which repositories it reaches. No
// error text has the token in it.

const (
	ghCheckKeep = 10 * time.Minute // "good" and "refused" are kept this long
	// ghCheckKeepNoNet is for a result that says nothing about the token: no
	// answer, or an answer with a different status.
	ghCheckKeepNoNet = time.Minute
	ghCheckTimeout   = 10 * time.Second
	ghCheckMax       = 64 // results that are kept
	// ghNoAnswer is the detail of a good token when the last check got no
	// answer about it.
	ghNoAnswer = "The last check of the token did not get a result from GitHub."
	// ghEndHeader is the header of each answer of GitHub to a token that has an
	// end time.
	ghEndHeader = "GitHub-Authentication-Token-Expiration"
	// ghTokenSoon is the time before the end of the token when the portal warns.
	ghTokenSoon = 14 * 24 * time.Hour
	// ghReposShown is how many names of repositories the broker keeps.
	ghReposShown = 20
)

// GitHubInfo is what GitHub tells about a good token.
type GitHubInfo struct {
	// Ends is the end time of the token. nil: the token has no end, or GitHub
	// did not tell it.
	Ends *time.Time
	// ReposKnown tells if GitHub gave the list of the repositories.
	ReposKnown bool
	Repos      []string // the first names (owner/name), at most ghReposShown
	RepoCount  int      // the repositories on the first page of the list
	MoreRepos  bool     // GitHub has more pages
}

// GitHubCheck asks GitHub if a token is good.
type GitHubCheck struct {
	Base string // default https://api.github.com
	HTTP *http.Client
	Now  func() time.Time

	mu   sync.Mutex
	kept []ghResult // the oldest first
	// busy has the keys of the tokens for which a request of Refresh runs.
	busy map[[sha256.Size]byte]bool
}

// GitHubResult is the result of one check of a token.
type GitHubResult struct {
	OK      bool
	Refused bool // GitHub refused the token (HTTP 401)
	// Detail is what is wrong. When OK it is "" or ghNoAnswer.
	Detail string
}

type ghResult struct {
	key   [sha256.Size]byte // SHA-256 of the token
	until time.Time
	res   GitHubResult
	// user is the user of the last good answer for the token, and info is
	// what GitHub told about the token then.
	user ghUser
	info GitHubInfo
}

// ghUser is the part of the answer of GET /user that the broker keeps.
type ghUser struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
}

// Check asks GitHub and gives nil when GitHub accepts the token. It keeps the
// answer as Refresh does.
func (g *GitHubCheck) Check(ctx context.Context, token string) error {
	status, user, info, err := g.ask(ctx, token)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.put(sha256.Sum256([]byte(token)), status, user, info, err)
	return err
}

// Info gives what GitHub told about the token at the last good answer. It
// makes no request. known is false when there is no good answer.
func (g *GitHubCheck) Info(token string) (info GitHubInfo, known bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := g.find(sha256.Sum256([]byte(token)))
	if i < 0 || !g.kept[i].res.OK {
		return GitHubInfo{}, false
	}
	return g.kept[i].info, true
}

// Identity gives the git identity of the GitHub user of the token, from the
// last good answer. It makes no request.
func (g *GitHubCheck) Identity(token string) (gitIdentity, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := g.find(sha256.Sum256([]byte(token)))
	if i < 0 || g.kept[i].user.Login == "" || g.kept[i].user.ID <= 0 {
		return gitIdentity{}, false
	}
	u := g.kept[i].user
	return gitIdentity{Name: u.Login, Email: strconv.FormatInt(u.ID, 10) + "+" + u.Login + "@users.noreply.github.com"}, true
}

// get sends one GET request to GitHub with the token.
func (g *GitHubCheck) get(ctx context.Context, token, path string) (*http.Response, error) {
	base := g.Base
	if base == "" {
		base = "https://api.github.com"
	}
	hc := g.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: ghCheckTimeout}
	}
	rq, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	rq.Header.Set("Authorization", "Bearer "+token)
	rq.Header.Set("User-Agent", "groundcrew")
	return hc.Do(rq)
}

// ask asks GitHub who the token is. status is the HTTP status (0: no answer).
// For a good token it asks also for the repositories of the token: a fault of
// that second request does not make the token bad.
func (g *GitHubCheck) ask(ctx context.Context, token string) (status int, user ghUser, info GitHubInfo, err error) {
	resp, err := g.get(ctx, token, "/user")
	if err != nil {
		return 0, user, info, fmt.Errorf("GitHub did not answer: %s", safetext.Cause(err))
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		// The token is good also when the answer cannot be read.
		if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&user) != nil {
			user = ghUser{}
		}
		info.Ends = ghTokenEnd(resp.Header.Get(ghEndHeader))
		g.askRepos(ctx, token, &info)
		return resp.StatusCode, user, info, nil
	case http.StatusUnauthorized:
		return resp.StatusCode, user, info, errors.New("GitHub refused the token")
	}
	return resp.StatusCode, user, info, fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)
}

// ghTokenEnd reads the end time of a token from the header of GitHub. The
// documents of GitHub do not give the form of the value, so more than one
// form is read. nil: no value, or a form that is not known.
func ghTokenEnd(v string) *time.Time {
	v = strings.TrimSpace(v)
	for _, form := range []string{"2006-01-02 15:04:05 UTC", "2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05 Z0700", time.RFC3339} {
		if t, err := time.Parse(form, v); err == nil {
			t = t.UTC()
			return &t
		}
	}
	return nil
}

// ghRepoName is the form of a name that the portal shows: owner/name. The
// names come from GitHub, so the broker shows only names of this form.
var ghRepoName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)

// askRepos asks GitHub for the first page of the repositories of the token.
func (g *GitHubCheck) askRepos(ctx context.Context, token string, info *GitHubInfo) {
	resp, err := g.get(ctx, token, "/user/repos?per_page=100&sort=full_name")
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var list []struct {
		FullName string `json:"full_name"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&list) != nil {
		return
	}
	info.ReposKnown, info.RepoCount = true, len(list)
	info.MoreRepos = strings.Contains(resp.Header.Get("Link"), `rel="next"`)
	for _, r := range list {
		if len(info.Repos) < ghReposShown && ghRepoName.MatchString(r.FullName) {
			info.Repos = append(info.Repos, r.FullName)
		}
	}
}

func (g *GitHubCheck) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// find gives the index of the kept result of key, or -1. g.mu is held.
func (g *GitHubCheck) find(key [sha256.Size]byte) int {
	return slices.IndexFunc(g.kept, func(r ghResult) bool { return r.key == key })
}

// Peek gives the kept result for the token, also when it is too old. It makes
// no request. known is false when there is no result.
func (g *GitHubCheck) Peek(token string) (res GitHubResult, known bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	i := g.find(sha256.Sum256([]byte(token)))
	if i < 0 {
		return GitHubResult{}, false
	}
	return g.kept[i].res, true
}

// Refresh starts a check of the token when the kept result is too old or not
// there, and no check of this token runs. It returns at once.
func (g *GitHubCheck) Refresh(token string) {
	key := sha256.Sum256([]byte(token))
	g.mu.Lock()
	defer g.mu.Unlock()
	if i := g.find(key); g.busy[key] || i >= 0 && g.now().Before(g.kept[i].until) {
		return
	}
	if g.busy == nil {
		g.busy = map[[sha256.Size]byte]bool{}
	}
	g.busy[key] = true
	go g.keep(key, token)
}

// keep asks GitHub and keeps the result.
func (g *GitHubCheck) keep(key [sha256.Size]byte, token string) {
	ctx, cancel := context.WithTimeout(context.Background(), ghCheckTimeout)
	defer cancel()
	status, user, info, err := g.ask(ctx, token)

	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.busy, key)
	g.put(key, status, user, info, err)
}

// put keeps the answer of ask for the token of key. g.mu is held.
func (g *GitHubCheck) put(key [sha256.Size]byte, status int, user ghUser, info GitHubInfo, err error) {
	r := ghResult{key: key, res: GitHubResult{OK: err == nil, Refused: status == http.StatusUnauthorized}, user: user, info: info}
	if err != nil {
		r.res.Detail = err.Error()
	}
	keep := ghCheckKeepNoNet
	if r.res.OK || r.res.Refused {
		keep = ghCheckKeep
	} else if i := g.find(key); i >= 0 {
		// An answer that says nothing about the token does not remove the
		// user, and a good token stays good.
		r.user, r.info = g.kept[i].user, g.kept[i].info
		if g.kept[i].res.OK {
			r.res = GitHubResult{OK: true, Detail: ghNoAnswer}
		}
	}
	r.until = g.now().Add(keep)
	g.kept = append(slices.DeleteFunc(g.kept, func(o ghResult) bool { return o.key == key }), r)
	if len(g.kept) > ghCheckMax {
		g.kept = slices.Delete(g.kept, 0, 1)
	}
}
