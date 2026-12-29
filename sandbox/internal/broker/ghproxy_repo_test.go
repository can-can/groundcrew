package broker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// repoSource is a codeSource that keeps what the proxy asked and told.
type repoSource struct {
	mu              sync.Mutex
	asked           []string
	pushed, refused []string
	dead            []string
	err             error
}

func (s *repoSource) Pick(_ context.Context, repo string) (CodeChoice, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, repo)
	return CodeChoice{Token: "token-of-" + strings.ReplaceAll(repo, "/", "-")}, s.err
}

func (s *repoSource) Pushed(repo string) {
	s.mu.Lock()
	s.pushed = append(s.pushed, repo)
	s.mu.Unlock()
}
func (s *repoSource) Dead(account string) {
	s.mu.Lock()
	s.dead = append(s.dead, account)
	s.mu.Unlock()
}
func (s *repoSource) Refused(repo string) {
	s.mu.Lock()
	s.refused = append(s.refused, repo)
	s.mu.Unlock()
}

// hintClient is gh in a sandbox: the wrapper puts the repository of the folder into the
// user name of the proxy.
func (f *ghProxyFixture) hintClient(t *testing.T, hint, proxyTok string) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(f.proxy.CAPEM())
	tr := &http.Transport{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword(hint, proxyTok), Host: f.addr}),
		TLSClientConfig: &tls.Config{RootCAs: pool},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

// Given an agent with more than one code account. When gh and git send requests. Then
// the proxy finds the repository of each request.
func TestTheProxyFindsTheRepositoryOfARequest(t *testing.T) {
	f := newGHProxyFixture(t)
	src := &repoSource{}
	tok := f.proxy.Grant(issueKey("i1"), src, "run/repo")
	send := func(c *http.Client, method, rawURL, body, want string) {
		t.Helper()
		rq, _ := http.NewRequest(method, rawURL, strings.NewReader(body))
		resp, err := c.Do(rq)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		src.mu.Lock()
		got := src.asked[len(src.asked)-1]
		src.mu.Unlock()
		if got != want {
			t.Errorf("%s %s %s is about %q, want %q", method, rawURL, body, got, want)
		}
		if a := f.last(t).Header.Get("Authorization"); !strings.HasPrefix(rawURL, "https://github.com") && a != "Bearer token-of-"+strings.ReplaceAll(want, "/", "-") {
			t.Errorf("GitHub got %q", a)
		}
	}
	plain := f.client(t, tok)
	const api = "https://api.github.com"
	send(plain, "GET", api+"/user", "", "run/repo")
	send(plain, "GET", "https://github.com/ada/tool.git/info/refs?service=git-upload-pack", "", "ada/tool")
	send(plain, "POST", "https://github.com/ada/tool/git-receive-pack", "x", "ada/tool")
	send(plain, "GET", api+"/repos/acme/shop/pulls/4", "", "acme/shop")
	send(plain, "POST", "https://uploads.github.com/repos/acme/shop.js/releases/1/assets", "x", "acme/shop.js")
	send(plain, "POST", api+"/graphql", `{"query":"query($owner:String!,$name:String!){x}","variables":{"owner":"ada","name":"site"}}`, "ada/site")
	send(plain, "POST", api+"/graphql", `{"query":"query($owner:String!){x}","variables":{"owner":"ada","repo":"app"}}`, "ada/app")
	send(plain, "POST", api+"/graphql", `{"query":"{ repo_000: repository(owner: \"ada\", name: \"net\") { id } }"}`, "ada/net")
	// The next request of gh has only the ID of the pull request.
	send(plain, "POST", api+"/graphql", `{"query":"mutation{createPullRequest(input:{repositoryId:\"R_1\"}){id}}"}`, "ada/net")
	send(plain, "GET", api+"/user", "", "ada/net")
	// The folder where gh runs wins over the last request, the request itself over both.
	hint := f.hintClient(t, "ada/folder", tok)
	send(hint, "POST", api+"/graphql", `{"query":"mutation{mergePullRequest(input:{pullRequestId:\"P_1\"}){id}}"}`, "ada/folder")
	send(hint, "GET", api+"/repos/acme/shop", "", "acme/shop")
	// A user name that is not a repository says nothing.
	send(f.hintClient(t, "../../x", tok), "GET", api+"/user", "", "acme/shop")
}

// Given a GraphQL request. When the proxy reads it for the name of the repository. Then
// GitHub gets all of it.
func TestTheProxySendsTheGraphQLRequestOn(t *testing.T) {
	f := newGHProxyFixture(t)
	var got string
	f.proxy.Upstream = roundTrip(func(r *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(r.Body)
		got = string(b)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}")), Request: r, Header: http.Header{}}, err
	})
	tok := f.proxy.Grant(issueKey("i1"), fixedSource("g"), "")
	body := `{"query":"` + strings.Repeat("q", graphQLMax+100) + `"}`
	resp, err := f.client(t, tok).Post("https://api.github.com/graphql", "application/json", strings.NewReader(body))
	must(t, err)
	_ = resp.Body.Close()
	if got != body {
		t.Fatalf("GitHub got %d bytes of %d", len(got), len(body))
	}
}

// Given GitHub refuses a push. Then git gets a text that tells what to do, and the
// owner gets to know it. The text has no name of an account.
func TestARefusedPushTellsWhatToDo(t *testing.T) {
	f := newGHProxyFixture(t)
	status := 403
	hub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "Permission to ada/tool.git denied to acme-bot.")
	}))
	t.Cleanup(hub.Close)
	f.proxy.Upstream = roundTrip(func(r *http.Request) (*http.Response, error) {
		r.URL.Host = strings.TrimPrefix(hub.URL, "https://")
		return hub.Client().Transport.RoundTrip(r)
	})
	src := &repoSource{}
	c := f.client(t, f.proxy.Grant(issueKey("i1"), src, ""))
	get := func(url string) (int, string, string) {
		t.Helper()
		resp, err := c.Get(url)
		must(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
	}
	const push = "https://github.com/ada/tool.git/info/refs?service=git-receive-pack"
	code, kind, text := get(push)
	if code != 403 || !strings.HasPrefix(kind, "text/plain") || !strings.Contains(text, "cannot push to ada/tool") || strings.Contains(text, "acme-bot") {
		t.Fatalf("a refused push: %d %s %q", code, kind, text)
	}
	if len(src.refused) != 1 || src.refused[0] != "ada/tool" {
		t.Fatalf("the owner gets to know %v", src.refused)
	}
	// A fetch that GitHub refuses stays as it is: the repository can have a wrong name.
	status = 404
	if code, _, text = get("https://github.com/ada/tool.git/info/refs?service=git-upload-pack"); code != 404 || !strings.HasPrefix(text, "Permission") || len(src.refused) != 1 {
		t.Fatalf("a refused fetch: %d %q %v", code, text, src.refused)
	}
	// GitHub refuses the token: git must not ask for a password.
	status = 401
	if code, _, text = get(push); code != 403 || !strings.Contains(text, "does not work now") {
		t.Fatalf("a bad token: %d %q", code, text)
	}
	status = 200
	get(push)
	if len(src.pushed) != 1 {
		t.Fatalf("a good push: %v", src.pushed)
	}
	src.err = errAppGone
	if code, _, text = get(push); code != 403 || !strings.Contains(text, "does not work now") {
		t.Fatalf("an account with no token: %d %q", code, text)
	}
}

// Given an active run. When the owner removes its account and connects a different one.
// Then the next request of the run has the new token.
func TestAnActiveRunGetsTheNewToken(t *testing.T) {
	m, hub := newCodeFixture(t)
	f := newGHProxyFixture(t)
	hub.login["new"], hub.push["new"] = "ada", []string{"ada/tool"}
	must(t, m.Store.Set(secretGitHubToken, "old"))
	tok := f.proxy.Grant(issueKey("i1"), m.Code.For(codeKey("w1", "a"), "Leo"), "")
	c := f.client(t, tok)
	auth := func(want string) {
		t.Helper()
		ghGet(t, c, "https://api.github.com/repos/ada/tool")
		if a := f.last(t).Header.Get("Authorization"); a != want {
			t.Fatalf("GitHub got %q, want %q", a, want)
		}
	}
	auth("Bearer old")
	must(t, m.Code.Remove(firstCodeAccount))
	auth("")
	connectToken(t, m, "new", allAgents)
	auth("Bearer new")
}

// Given an agent pushes and no account can push. Then the owner sees it in the portal.
func TestARefusedPushIsANeed(t *testing.T) {
	m, _ := newCodeFixture(t)
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	m.Code.For(codeKey("w1", "a"), "Tim").Refused("ada/tool")
	for range 100 {
		if len(m.Code.Needs()) == 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the owner does not see it")
}

// Given a list of GitHub with more than one page. The address of the next page has no name
// ("/repositories/123/..."). Then it is about the last repository of the run, and not about
// the folder where gh runs.
func TestTheNextPageOfAListHasTheSameAccount(t *testing.T) {
	f := newGHProxyFixture(t)
	src := &repoSource{}
	c := f.hintClient(t, "ada/tool", f.proxy.Grant(issueKey("i1"), src, ""))
	ghGet(t, c, "https://api.github.com/repos/acme/shop/issues")
	ghGet(t, c, "https://api.github.com/repositories/123/issues?page=2")
	if !slices.Equal(src.asked, []string{"acme/shop", "acme/shop"}) {
		t.Fatalf("the proxy asked for %q", src.asked)
	}
}
