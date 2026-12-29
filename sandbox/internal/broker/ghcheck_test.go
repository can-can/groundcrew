package broker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

func TestCleanToken(t *testing.T) {
	if v, err := safetext.Token(" ghp_x \n"); err != nil || v != "ghp_x" {
		t.Fatalf("cleanToken = %q, %v", v, err)
	}
	long := strings.Repeat("a", 255)
	if v, err := safetext.Token(long); err != nil || v != long {
		t.Fatalf("255 characters: %v", err)
	}
	for _, in := range []string{"a b", "a\tb", "a\nb", "a\x00b", "", "  ", long + "a"} {
		v, err := safetext.Token(in)
		if err == nil || err.Error() != "The token must be one line with no space in it." || v != "" {
			t.Errorf("safetext.Token(%q) = %q, %v", in, v, err)
		}
	}
}

// fakeGitHub answers GET /user: 200 for the token "good", 401 for "bad" and
// 500 for all others. It counts the requests.
func fakeGitHub(t *testing.T) (*GitHubCheck, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// This GitHub does not have the list of the repositories of a token.
		if r.Method == http.MethodGet && r.URL.Path == "/user/repos" {
			http.NotFound(w, r)
			return
		}
		n.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/user" || r.Header.Get("User-Agent") != "groundcrew" {
			t.Errorf("request %s %s, user agent %q", r.Method, r.URL.Path, r.Header.Get("User-Agent"))
		}
		switch r.Header.Get("Authorization") {
		case "Bearer good":
		case "Bearer bad":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	return &GitHubCheck{Base: srv.URL}, &n
}

// refreshed is the result for the token after Refresh and the end of its
// request.
func refreshed(t *testing.T, g *GitHubCheck, token string) GitHubResult {
	t.Helper()
	g.Refresh(token)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		g.mu.Lock()
		busy := len(g.busy)
		g.mu.Unlock()
		if busy == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the check did not end")
		}
	}
	r, known := g.Peek(token)
	if !known {
		t.Fatal("no result")
	}
	return r
}

func TestGitHubCheck(t *testing.T) {
	g, n := fakeGitHub(t)
	ctx := context.Background()
	must(t, g.Check(ctx, "good"))
	if err := g.Check(ctx, "bad"); err == nil || err.Error() != "GitHub refused the token" {
		t.Fatalf("401: %v", err)
	}
	if err := g.Check(ctx, "other"); err == nil || !strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "other") {
		t.Fatalf("500: %v", err)
	}
	n.Store(0)
	if r, known := g.Peek("never-asked"); known || r != (GitHubResult{}) || n.Load() != 0 {
		t.Fatalf("Peek with no result = %+v, %v, %d requests", r, known, n.Load())
	}
	for range 2 {
		for token, want := range map[string]GitHubResult{
			"good":  {OK: true},
			"bad":   {Refused: true, Detail: "GitHub refused the token"},
			"other": {Detail: "GitHub answered HTTP 500"},
		} {
			if r := refreshed(t, g, token); r != want {
				t.Fatalf("%s: %+v, want %+v", token, r, want)
			}
		}
	}
	// Each answer of Check is kept, so no token is asked again.
	if n.Load() != 0 {
		t.Fatalf("%d requests after Check, want 0", n.Load())
	}
}

// Check keeps a refusal also. An answer that says nothing about the token does
// not replace a good one.
func TestGitHubCheckAfterGood(t *testing.T) {
	status := http.StatusOK
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" { // not the list of the repositories
			n.Add(1)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	g := &GitHubCheck{Base: srv.URL, Now: func() time.Time { return now }}
	ctx := context.Background()

	must(t, g.Check(ctx, "tok"))
	status = http.StatusInternalServerError
	if g.Check(ctx, "tok") == nil {
		t.Fatal("HTTP 500: no error")
	}
	if r, _ := g.Peek("tok"); !r.OK {
		t.Errorf("after HTTP 500 of Check: %+v", r)
	}
	// The kept time of such an answer is 1 minute, and Refresh keeps "good" also.
	now = now.Add(time.Minute)
	if r := refreshed(t, g, "tok"); !r.OK || r.Detail != "The last check of the token did not get a result from GitHub." {
		t.Errorf("after HTTP 500 of Refresh: %+v", r)
	}
	if n.Load() != 3 {
		t.Errorf("%d requests, want 3", n.Load())
	}

	status = http.StatusUnauthorized
	if g.Check(ctx, "tok") == nil {
		t.Fatal("HTTP 401: no error")
	}
	if r, _ := g.Peek("tok"); r.OK || !r.Refused {
		t.Errorf("after HTTP 401 of Check: %+v", r)
	}
	// After a refusal there is no good answer to keep.
	status = http.StatusInternalServerError
	now = now.Add(time.Hour)
	if r := refreshed(t, g, "tok"); r.OK {
		t.Errorf("HTTP 500 after a refusal: %+v", r)
	}
}

func TestGitHubCheckCacheTime(t *testing.T) {
	g, n := fakeGitHub(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	g.Now = func() time.Time { return now }
	for _, c := range []struct {
		token string
		keep  time.Duration
	}{
		{"good", 10 * time.Minute},
		{"bad", 10 * time.Minute},
		{"other", time.Minute}, // HTTP 500
	} {
		n.Store(0)
		refreshed(t, g, c.token)
		now = now.Add(c.keep - time.Second)
		refreshed(t, g, c.token)
		if n.Load() != 1 {
			t.Fatalf("%s: %d requests before %s", c.token, n.Load(), c.keep)
		}
		now = now.Add(time.Second)
		// A result that is too old is still there for Peek.
		if _, known := g.Peek(c.token); !known || n.Load() != 1 {
			t.Fatalf("%s: known %v, %d requests", c.token, known, n.Load())
		}
		refreshed(t, g, c.token)
		if n.Load() != 2 {
			t.Fatalf("%s: %d requests after %s", c.token, n.Load(), c.keep)
		}
	}
}

type failingTransport struct{ n atomic.Int32 }

func (f *failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	f.n.Add(1)
	return nil, &timeoutError{}
}

type timeoutError struct{}

func (*timeoutError) Error() string { return "no route to GitHub" }

func TestGitHubCheckNetworkError(t *testing.T) {
	tr := &failingTransport{}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	g := &GitHubCheck{HTTP: &http.Client{Transport: tr}, Now: func() time.Time { return now }}
	for range 2 {
		r := refreshed(t, g, "secret-token")
		if r.OK || r.Refused || !strings.Contains(r.Detail, "no route to GitHub") || !strings.Contains(r.Detail, "GitHub did not answer") || strings.Contains(r.Detail, "secret-token") {
			t.Fatalf("result %+v", r)
		}
	}
	if tr.n.Load() != 1 {
		t.Fatalf("%d requests, want 1", tr.n.Load())
	}
	now = now.Add(time.Minute)
	refreshed(t, g, "secret-token")
	if tr.n.Load() != 2 {
		t.Fatalf("%d requests after 1 minute", tr.n.Load())
	}
}

func TestGitHubCheckCacheHasALimit(t *testing.T) {
	g, n := fakeGitHub(t)
	for i := range ghCheckMax + 1 {
		refreshed(t, g, "t"+strconv.Itoa(i))
	}
	n.Store(0)
	refreshed(t, g, "t"+strconv.Itoa(ghCheckMax))
	refreshed(t, g, "t1")
	if n.Load() != 0 {
		t.Fatalf("%d requests for results that stay", n.Load())
	}
	refreshed(t, g, "t0")
	if n.Load() != 1 {
		t.Fatal("the oldest result is still there")
	}

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			g.Refresh("t" + strconv.Itoa(i%10))
			g.Peek("t" + strconv.Itoa(i%10))
		})
	}
	wg.Wait()
	refreshed(t, g, "t0")
}

func TestGitHubIdentity(t *testing.T) {
	status := http.StatusOK
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" { // not the list of the repositories
			n.Add(1)
		}
		w.WriteHeader(status)
		w.Write([]byte(`{"login":"octo","id":42}`))
	}))
	defer srv.Close()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	g := &GitHubCheck{Base: srv.URL, Now: func() time.Time { return now }}
	want := gitIdentity{Name: "octo", Email: "42+octo@users.noreply.github.com"}
	known := func(when string) {
		t.Helper()
		if id, ok := g.Identity("tok"); !ok || id != want {
			t.Fatalf("%s: %+v %v", when, id, ok)
		}
	}
	unknown := func(token, when string) {
		t.Helper()
		if id, ok := g.Identity(token); ok || id != (gitIdentity{}) {
			t.Fatalf("%s: %+v %v", when, id, ok)
		}
	}

	unknown("tok", "before a check")
	must(t, g.Check(context.Background(), "tok"))
	known("after Check")
	unknown("other", "another token")
	now = now.Add(time.Hour)
	known("an old result")

	// No answer about the token: the last good answer stays.
	status = http.StatusInternalServerError
	refreshed(t, g, "tok")
	known("after HTTP 500")
	status = http.StatusUnauthorized
	now = now.Add(time.Hour)
	refreshed(t, g, "tok")
	unknown("tok", "a refused token")

	status = http.StatusOK
	now = now.Add(time.Hour)
	refreshed(t, g, "tok")
	known("after Refresh")
	if n.Load() != 4 {
		t.Fatalf("%d requests: Identity must make none", n.Load())
	}
}

// gitHubWithRepos is a GitHub that tells the end time of a token and its
// repositories. ends is the value of the header ("": no header).
func gitHubWithRepos(t *testing.T, ends, repos, link string) *GitHubCheck {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer good" || r.Header.Get("User-Agent") != "groundcrew" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if ends != "" {
			w.Header().Set("GitHub-Authentication-Token-Expiration", ends)
		}
		switch r.URL.Path {
		case "/user":
			_, _ = io.WriteString(w, `{"login":"ada","id":7}`)
		case "/user/repos":
			if r.URL.Query().Get("per_page") != "100" {
				t.Errorf("the list of the repositories: query %q", r.URL.RawQuery)
			}
			if link != "" {
				w.Header().Set("Link", link)
			}
			_, _ = io.WriteString(w, repos)
		default:
			t.Errorf("request %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return &GitHubCheck{Base: srv.URL}
}

// Given a token that GitHub accepts. When the broker checks it. Then the
// broker knows the end time of the token and the repositories that it reaches.
func TestGitHubCheckKnowsTheEndAndTheRepositories(t *testing.T) {
	g := gitHubWithRepos(t, "2027-03-27 12:00:00 UTC",
		`[{"full_name":"ada/shop-app"},{"full_name":"ada/shop-api"},{"full_name":"<script>alert(1)</script>"}]`, "")
	if err := g.Check(context.Background(), "good"); err != nil {
		t.Fatal(err)
	}
	info, known := g.Info("good")
	if !known || info.Ends == nil || !info.Ends.Equal(time.Date(2027, 3, 27, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("Info = %+v, %t", info, known)
	}
	// A name that is not owner/name is counted, but not shown.
	if !info.ReposKnown || info.RepoCount != 3 || info.MoreRepos || !slices.Equal(info.Repos, []string{"ada/shop-app", "ada/shop-api"}) {
		t.Fatalf("repositories: %+v", info)
	}
	if _, known := g.Info("other"); known {
		t.Fatal("Info of a token that was not checked")
	}
	// A refused token has no info.
	if err := g.Check(context.Background(), "bad"); err == nil {
		t.Fatal("a bad token is good")
	}
	if _, known := g.Info("bad"); known {
		t.Fatal("Info of a refused token")
	}
}

// The header of GitHub with the end time has more than one form, and can be
// absent (a token with no end).
func TestGitHubTokenEndForms(t *testing.T) {
	want := time.Date(2027, 3, 27, 19, 0, 0, 0, time.UTC)
	for _, v := range []string{"2027-03-27 19:00:00 UTC", "2027-03-27 12:00:00 -0700", "2027-03-27T19:00:00Z", " 2027-03-27 19:00:00 +0000 "} {
		if got := ghTokenEnd(v); got == nil || !got.Equal(want) {
			t.Errorf("ghTokenEnd(%q) = %v, want %v", v, got, want)
		}
	}
	for _, v := range []string{"", "never", "27 March 2027"} {
		if got := ghTokenEnd(v); got != nil {
			t.Errorf("ghTokenEnd(%q) = %v, want nil", v, got)
		}
	}
	g := gitHubWithRepos(t, "", `[]`, `<https://api.github.com/user/repos?page=2>; rel="next"`)
	if err := g.Check(context.Background(), "good"); err != nil {
		t.Fatal(err)
	}
	if info, _ := g.Info("good"); info.Ends != nil || !info.ReposKnown || info.RepoCount != 0 || !info.MoreRepos {
		t.Fatalf("a token with no end: %+v", info)
	}
}

// A list of the repositories that GitHub does not give, or that cannot be
// read, does not make a good token bad.
func TestGitHubCheckWithNoListOfRepositories(t *testing.T) {
	g := gitHubWithRepos(t, "", `not json`, "")
	if err := g.Check(context.Background(), "good"); err != nil {
		t.Fatal(err)
	}
	if info, known := g.Info("good"); !known || info.ReposKnown || len(info.Repos) != 0 {
		t.Fatalf("Info = %+v, %t", info, known)
	}
}
