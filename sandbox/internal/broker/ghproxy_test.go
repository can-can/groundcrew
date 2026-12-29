package broker

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
)

// ghProxyFixture is a GitHubProxy in front of a fake GitHub. seen has the
// requests that the fake GitHub got.
type ghProxyFixture struct {
	proxy *GitHubProxy
	addr  string // host:port of the proxy

	mu   sync.Mutex
	seen []*http.Request
}

func newGHProxyFixture(t *testing.T) *ghProxyFixture {
	t.Helper()
	f := &ghProxyFixture{}
	gitHub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.Clone(r.Context()))
		f.mu.Unlock()
		_, _ = io.WriteString(w, "answer for "+r.Host+r.URL.Path)
	}))
	t.Cleanup(gitHub.Close)
	p, err := NewGitHubProxy(nil)
	if err != nil {
		t.Fatal(err)
	}
	// Each GitHub host goes to the fake server.
	p.Upstream = roundTrip(func(r *http.Request) (*http.Response, error) {
		r.URL.Host = strings.TrimPrefix(gitHub.URL, "https://")
		return gitHub.Client().Transport.RoundTrip(r)
	})
	srv := httptest.NewServer(WithGitHubProxy(p, http.NotFoundHandler()))
	t.Cleanup(srv.Close)
	f.proxy, f.addr = p, strings.TrimPrefix(srv.URL, "http://")
	return f
}

// fixedSource is a codeSource with one token for all.
type fixedSource string

func (s fixedSource) Pick(context.Context, string) (CodeChoice, error) {
	return CodeChoice{Token: string(s)}, nil
}
func (fixedSource) Pushed(string)  {}
func (fixedSource) Refused(string) {}
func (fixedSource) Dead(string)    {}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// client is an HTTP client like gh in a sandbox: it uses the proxy with
// proxyTok as the proxy password and trusts only the CA of the proxy.
func (f *ghProxyFixture) client(t *testing.T, proxyTok string) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(f.proxy.CAPEM()) {
		t.Fatal("the CA of the proxy is not a certificate")
	}
	tr := &http.Transport{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword("x", proxyTok), Host: f.addr}),
		TLSClientConfig: &tls.Config{RootCAs: pool},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func (f *ghProxyFixture) last(t *testing.T) *http.Request {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seen) == 0 {
		t.Fatal("the fake GitHub got no request")
	}
	return f.seen[len(f.seen)-1]
}

func ghGet(t *testing.T, c *http.Client, rawURL string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	req.Header.Set("Authorization", "token "+GitHubTokenPlaceholder)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestGitHubProxyPutsTheRealTokenOnAPIRequests(t *testing.T) {
	f := newGHProxyFixture(t)
	tok := f.proxy.Grant(issueKey("i1"), fixedSource("ghp_real"), "")
	code, body := ghGet(t, f.client(t, tok), "https://api.github.com/repos/o/r/pulls?state=open")
	if code != 200 || body != "answer for api.github.com/repos/o/r/pulls" {
		t.Fatalf("got %d %q", code, body)
	}
	got := f.last(t)
	if a := got.Header.Get("Authorization"); a != "Bearer ghp_real" {
		t.Fatalf("GitHub got Authorization %q, want the real token", a)
	}
	if got.URL.RawQuery != "state=open" {
		t.Fatalf("query %q was changed", got.URL.RawQuery)
	}
	if got.Header.Get("Proxy-Authorization") != "" {
		t.Fatal("the proxy token went on to GitHub")
	}
}

func TestGitHubProxyUsesBasicForGit(t *testing.T) {
	f := newGHProxyFixture(t)
	tok := f.proxy.Grant(issueKey("i1"), fixedSource("ghp_real"), "")
	ghGet(t, f.client(t, tok), "https://github.com/o/r.git/info/refs?service=git-upload-pack")
	user, pass, ok := f.last(t).BasicAuth()
	if !ok || user != "x-access-token" || pass != "ghp_real" {
		t.Fatalf("git request: basic auth %q %q %v", user, pass, ok)
	}
}

func TestGitHubProxyGivesNoTokenToDownloadHosts(t *testing.T) {
	f := newGHProxyFixture(t)
	tok := f.proxy.Grant(issueKey("i1"), fixedSource("ghp_real"), "")
	code, _ := ghGet(t, f.client(t, tok), "https://objects.githubusercontent.com/some/file")
	if code != 200 {
		t.Fatalf("got %d", code)
	}
	if a := f.last(t).Header.Get("Authorization"); strings.Contains(a, "ghp_real") {
		t.Fatalf("a download host got the real token: %q", a)
	}
}

func TestGitHubProxyRefusals(t *testing.T) {
	f := newGHProxyFixture(t)
	tok := f.proxy.Grant(issueKey("i1"), fixedSource("ghp_real"), "")

	// A host that is not GitHub.
	if _, err := f.client(t, tok).Get("https://example.com/"); err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Fatalf("example.com: error %v, want Forbidden", err)
	}
	// A GitHub host on another port.
	if _, err := f.client(t, tok).Get("https://github.com:8443/"); err == nil || !strings.Contains(err.Error(), "Forbidden") {
		t.Fatalf("github.com:8443: error %v, want Forbidden", err)
	}
	// No valid proxy token.
	if _, err := f.client(t, "wrong").Get("https://api.github.com/user"); err == nil || !strings.Contains(err.Error(), "Proxy Authentication Required") {
		t.Fatalf("wrong token: error %v, want Proxy Authentication Required", err)
	}
	// After the run ended.
	f.proxy.Revoke(tok)
	if _, err := f.client(t, tok).Get("https://api.github.com/user"); err == nil {
		t.Fatal("a revoked proxy token still works")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seen) != 0 {
		t.Fatalf("GitHub got %d requests, want 0", len(f.seen))
	}
}

func TestGitHubProxyCACanSignOnlyGitHubNames(t *testing.T) {
	p, err := NewGitHubProxy(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !p.caCert.PermittedDNSDomainsCritical || len(p.caCert.PermittedDNSDomains) == 0 {
		t.Fatal("the CA has no name limit")
	}
	for _, d := range p.caCert.PermittedDNSDomains {
		if !strings.HasSuffix(d, "github.com") && !strings.HasSuffix(d, "githubusercontent.com") && !strings.HasSuffix(d, ".blob.core.windows.net") {
			t.Fatalf("the CA can sign %q", d)
		}
	}
}

func TestWithGitHubProxyKeepsTheJobAPI(t *testing.T) {
	f := newGHProxyFixture(t)
	resp, err := http.Get("http://" + f.addr + "/v1/jobs")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound { // the next handler of the fixture
		t.Fatalf("a plain request got %d, want the answer of the job API handler", resp.StatusCode)
	}
}

// With the GitHub proxy on for the agent, the sandbox gets a placeholder and
// the address of the proxy. The real token is in no file of the sandbox.
func TestRunWithGitHubProxyHasNoRealToken(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	m.cfg.JobsURL = "http://192.168.215.1:18081"
	p, err := NewGitHubProxy(nil)
	if err != nil {
		t.Fatal(err)
	}
	m.GitHub, m.GitHubAgents = p, GitHubProxyAgents([]string{testKey.Agent})
	run, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	var env, ca string
	for _, u := range fs.uploads {
		if strings.Contains(u.data, "gh-tok") {
			t.Fatalf("the real GitHub token is in the sandbox file %s", u.path)
		}
		switch u.path {
		case "/home/sandbox/.gc/" + run.ID + ".env":
			env = u.data
		case "/home/sandbox/.gc/github-ca.pem":
			ca = u.data
		}
	}
	if ca != string(p.CAPEM()) {
		t.Fatal("the CA of the proxy is not in the sandbox")
	}
	p.mu.Lock()
	tok := regexp.MustCompile(`GC_GH_PROXY='http://x:([0-9a-f]+)@`).FindStringSubmatch(env)[1]
	for k, g := range p.grants {
		if c, _ := g.from.Pick(context.Background(), ""); c.Token != "gh-tok" || g.key != testKey || k != tokenHash(tok) {
			t.Fatalf("grant %+v", g)
		}
	}
	n := len(p.grants)
	p.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d proxy tokens, want 1", n)
	}
	proxy := "http://x:" + tok + "@192.168.215.1:18081"
	for _, line := range []string{
		"GH_TOKEN='" + GitHubTokenPlaceholder + "'",
		"GC_GH_PROXY='" + proxy + "'",
		"GC_GH_CA='/home/sandbox/.gc/github-ca.pem'",
		"GIT_CONFIG_COUNT='2'",
		"GIT_CONFIG_KEY_0='http.https://github.com/.proxy'",
		"GIT_CONFIG_VALUE_0='" + proxy + "'",
		"GIT_CONFIG_KEY_1='http.https://github.com/.sslCAInfo'",
		"GIT_CONFIG_VALUE_1='/home/sandbox/.gc/github-ca.pem'",
	} {
		if !strings.Contains(env, line+"\n") {
			t.Fatalf("env file has no line %s:\n%s", line, strings.ReplaceAll(env, tok, "<tok>"))
		}
	}

	// The proxy token ends with the run.
	m.EndRun(run.ID)
	p.mu.Lock()
	n = len(p.grants)
	p.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d proxy tokens after the run ended, want 0", n)
	}
}

// An agent that is not in the list gets the token as before.
func TestRunWithoutGitHubProxyKeepsTheToken(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	m.cfg.JobsURL = "http://192.168.215.1:18081"
	p, err := NewGitHubProxy(nil)
	if err != nil {
		t.Fatal(err)
	}
	m.GitHub, m.GitHubAgents = p, GitHubProxyAgents([]string{"another-agent"})
	if _, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir")); err != nil {
		t.Fatal(err)
	}
	if len(fs.uploads) != 1 || !strings.Contains(fs.uploads[0].data, "GH_TOKEN='gh-tok'\n") || strings.Contains(fs.uploads[0].data, "GC_GH_PROXY") {
		t.Fatalf("uploads: %d, env:\n%s", len(fs.uploads), fs.uploads[0].data)
	}
}

// Given a CA in the secret store. When a broker starts with a key file that does
// not open the store. Then that broker has a CA of its own in memory, and the
// store keeps the first one: with the good key file, the CA is the same again.
func TestGitHubProxyDoesNotWriteOverACAThatItCannotRead(t *testing.T) {
	good := testSecrets(t, "")
	first, err := NewGitHubProxy(good)
	must(t, err)
	dir := good.Store.(*secretstore.Builtin).Dir
	other := NewSecrets(&secretstore.Builtin{Dir: dir, Key: bytes.Repeat([]byte{8}, secretstore.KeyBytes)}, "", "", nil)
	p, err := NewGitHubProxy(other)
	must(t, err)
	if len(p.CAPEM()) == 0 || bytes.Equal(p.CAPEM(), first.CAPEM()) {
		t.Fatal("the broker with the other key has no CA of its own")
	}
	good.Reload()
	again, err := NewGitHubProxy(good)
	must(t, err)
	if !bytes.Equal(again.CAPEM(), first.CAPEM()) {
		t.Fatal("the CA of the store was written over")
	}
}

// The next broker has the same CA, so a program that has read it can continue.
func TestGitHubProxyKeepsItsCA(t *testing.T) {
	store := testSecrets(t, "")
	ca := func() string {
		p, err := NewGitHubProxy(store)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(p.CAPEM()), "PRIVATE") {
			t.Fatal("the sandbox gets the key of the CA")
		}
		return string(p.CAPEM())
	}
	first := ca()
	if ca() != first {
		t.Fatal("a new CA after a start")
	}
	if v, err := store.Get(secretGitHubCA); err != nil || !strings.Contains(v, "PRIVATE KEY") {
		t.Fatalf("the secret store does not have the CA with its key: %v", err)
	}
	if err := store.Set(secretGitHubCA, first); err != nil { // no key
		t.Fatal(err)
	}
	second := ca()
	if second == first || ca() != second {
		t.Fatal("a CA that is not good is not replaced one time")
	}
}

// A push that is active when the broker stops ends correctly. A tunnel with no
// request closes at once.
func TestGitHubProxyShutdown(t *testing.T) {
	f := newGHProxyFixture(t)
	next, arrived, finish := f.proxy.Upstream, make(chan bool), make(chan bool)
	f.proxy.Upstream = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/slow" {
			arrived <- true
			<-finish
		}
		return next.RoundTrip(r)
	})
	tok := f.proxy.Grant(testKey, fixedSource("gh-real"), "")
	resp, err := f.client(t, tok).Get("https://api.github.com/idle")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	answer := make(chan string)
	go func() {
		resp, err := f.client(t, tok).Get("https://github.com/slow")
		if err != nil {
			answer <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		answer <- string(b)
	}()
	<-arrived
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	f.proxy.Shutdown(short)
	if short.Err() == nil {
		t.Fatal("Shutdown did not wait for the request")
	}
	done := make(chan bool)
	go func() { f.proxy.Shutdown(context.Background()); close(done) }()
	finish <- true
	if got := <-answer; got != "answer for github.com/slow" {
		t.Fatal(got)
	}
	<-done
	f.proxy.mu.Lock()
	defer f.proxy.mu.Unlock()
	if len(f.proxy.tunnels) != 0 {
		t.Fatalf("%d tunnels are open", len(f.proxy.tunnels))
	}
}

// A run that prints its environment does not show the token of the GitHub
// proxy.
func TestRedactGitHubProxyEnv(t *testing.T) {
	tok := strings.Repeat("0123456789abcdef", 4)
	env := string(githubProxyEnv("http://sandbox-broker:8095", tok))
	for _, out := range []string{env, strings.ReplaceAll(env, "'", "")} {
		got := safetext.Secrets(out)
		if strings.Contains(got, tok) {
			t.Errorf("leak: %s", got)
		}
		for _, line := range []string{"GC_GH_PROXY=", "GIT_CONFIG_VALUE_0="} {
			if !strings.Contains(got, line) {
				t.Errorf("no %s in %s", line, got)
			}
		}
		if n := strings.Count(got, "http://[REDACTED]@sandbox-broker:8095"); n != 2 {
			t.Errorf("%d proxy addresses in %s", n, got)
		}
	}
}

// gh and git keep a connection for more than one request. The end of the run ends also a
// connection that is open.
func TestAnOpenTunnelEndsWithTheRun(t *testing.T) {
	f := newGHProxyFixture(t)
	tok := f.proxy.Grant(issueKey("i1"), fixedSource("ghp_real"), "")
	c := f.client(t, tok)
	if code, _ := ghGet(t, c, "https://api.github.com/user"); code != 200 {
		t.Fatalf("during the run: %d", code)
	}
	// A broker start can give the run a new GitHub token: the next request has it.
	f.proxy.Regrant(tokenHash(tok), issueKey("i1"), fixedSource("ghp_new"))
	ghGet(t, c, "https://api.github.com/user")
	if a := f.last(t).Header.Get("Authorization"); a != "Bearer ghp_new" {
		t.Errorf("GitHub got Authorization %q, want the new token", a)
	}
	f.proxy.Revoke(tok)
	resp, err := c.Get("https://api.github.com/user") // in the open tunnel
	if err == nil {
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("after the run: %d", resp.StatusCode)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seen) != 2 {
		t.Errorf("GitHub got %d requests, want 2", len(f.seen))
	}
}
