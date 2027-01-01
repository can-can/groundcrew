package broker

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// GitHubTokenPlaceholder is GH_TOKEN in a sandbox whose GitHub requests go
// through the GitHubProxy. gh does not start with no token; this value is not
// a token and GitHub refuses it.
const GitHubTokenPlaceholder = "gc-github-proxy"

// ghTokenHosts get the GitHub token of the run from the proxy. github.com is
// git over HTTPS (Basic), the other two are the API (Bearer).
var ghTokenHosts = []string{"github.com", "api.github.com", "uploads.github.com"}

// ghProxyHosts are all the hosts that the proxy connects to: the hosts with a
// token and the other hosts that gh and git use (downloads, CI logs). These
// get no token.
func ghProxyHosts() []string {
	return slices.Concat(ghTokenHosts, githubHosts)
}

// GitHubProxy keeps the GitHub token out of the sandbox. gh and git in the
// sandbox use it as their HTTPS proxy, with a proxy token of the run as the
// proxy password. The proxy ends the TLS connection with a certificate of its
// own CA (the sandbox trusts that CA only for gh and for git to github.com),
// puts the real token in the Authorization header, and sends the request to
// GitHub. It connects to GitHub hosts only.
//
// The CA stays the same after a broker start: a program such as "gh run watch"
// reads it one time and continues with the next broker. Its key is in the store
// of the broker, which no sandbox can read.
type GitHubProxy struct {
	// Upstream sends the requests to GitHub. nil: a transport with no proxy.
	Upstream http.RoundTripper

	store *Secrets

	mu     sync.Mutex
	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey
	caPEM  []byte
	grants map[string]ghGrant // by tokenHash
	certs  map[string]*tls.Certificate
	// tunnels has the server of each open tunnel. http.Server.Shutdown of the
	// job API does not know them.
	tunnels map[*http.Server]bool
}

type ghGrant struct {
	key  key.Key
	from codeSource
	// repo is the repository of the last request that named one. A request that
	// names none (GraphQL often has only the ID of a pull request) is about it.
	repo string
}

// codeSource gives the account for a request of one run.
type codeSource interface {
	Pick(ctx context.Context, repo string) (CodeChoice, error)
	// Pushed and Refused tell the answer of GitHub to the first request of a push.
	Pushed(repo string)
	Refused(repo string)
	// Dead tells that GitHub refused the token of the account.
	Dead(account string)
}

// NewGitHubProxy makes a proxy with the CA (certificate and key) of the secret
// store. When store has no good CA, it makes one. When store is locked, it waits
// until EnsureCA runs after unlock. store nil: the CA is only in memory.
func NewGitHubProxy(store *Secrets) (*GitHubProxy, error) {
	p := &GitHubProxy{store: store, grants: map[string]ghGrant{}, certs: map[string]*tls.Certificate{}, tunnels: map[*http.Server]bool{}}
	if err := p.EnsureCA(); err != nil && !errors.Is(err, secretstore.ErrLocked) {
		return nil, err
	}
	return p, nil
}

// EnsureCA loads the proxy CA from the secret store, or creates and saves one
// when none is stored. Calling it again after the secret store unlocks loads
// the stored CA.
func (p *GitHubProxy) EnsureCA() error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.caCert != nil {
		return nil
	}
	save := p.store != nil
	if p.store != nil {
		switch text, err := p.store.Get(secretGitHubCA); {
		case err == nil:
			if err = p.useCA([]byte(text)); err == nil {
				p.certs = map[string]*tls.Certificate{}
				return nil
			}
			log.Printf("ghproxy: a new CA, because the CA in the store is not good: %v", err)
		case errors.Is(err, secretstore.ErrLocked):
			return err
		case !errors.Is(err, os.ErrNotExist):
			// The CA can be good: with the correct key file the store gives it again.
			save = false
			log.Printf("ghproxy: a CA only in memory, because the store cannot read its CA: %v", err)
		}
	}
	text, err := newGitHubCA()
	if err != nil {
		return err
	}
	if err := p.useCA(text); err != nil {
		return err
	}
	p.certs = map[string]*tls.Certificate{}
	if save {
		if err := p.store.Set(secretGitHubCA, string(text)); err != nil {
			log.Printf("ghproxy: the CA is only in memory: %v", err)
		}
	}
	return nil
}

// ResetCA forgets the loaded CA in memory so the next EnsureCA reads or creates
// a new CA in the secret store (used after emptying the store).
func (p *GitHubProxy) ResetCA() {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.caCert, p.caKey, p.caPEM = nil, nil, nil
	p.certs = map[string]*tls.Certificate{}
	p.mu.Unlock()
	_ = p.EnsureCA()
}

// newGitHubCA makes a CA: the certificate and the key as PEM.
func newGitHubCA() ([]byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(now.UnixNano()),
		Subject:               pkix.Name{CommonName: "sandbox-broker GitHub proxy"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(366 * 24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		MaxPathLenZero:        true,
		KeyUsage:              x509.KeyUsageCertSign,
		// The CA can sign only names of the proxy hosts.
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         ghProxyHosts(),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		return nil, err
	}
	kb, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})...), nil
}

// useCA uses the CA text (PEM). A CA for a different list of hosts, or one that
// ends in the next 30 days, is not good.
func (p *GitHubProxy) useCA(text []byte) error {
	pair, err := tls.X509KeyPair(text, text)
	if err != nil {
		return errors.New("it cannot be read") // the error could have parts of the key
	}
	k, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	switch {
	case !ok || !pair.Leaf.IsCA:
		return errors.New("it is not a CA of this proxy")
	case !slices.Equal(pair.Leaf.PermittedDNSDomains, ghProxyHosts()):
		return errors.New("it is for a different list of hosts")
	case time.Until(pair.Leaf.NotAfter) < 30*24*time.Hour:
		return errors.New("it ends soon")
	}
	p.caCert, p.caKey = pair.Leaf, k
	p.caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})
	return nil
}

// CAPEM is the CA certificate that a sandbox must trust for gh and git.
func (p *GitHubProxy) CAPEM() []byte {
	_ = p.EnsureCA()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.caPEM
}

// Grant gives a proxy token for one run. Requests with it get the account of from.
// repo is the repository of the run ("": not known).
func (p *GitHubProxy) Grant(k key.Key, from codeSource, repo string) string {
	tok := randomID() + randomID()
	p.mu.Lock()
	p.grants[tokenHash(tok)] = ghGrant{key: k, from: from, repo: repo}
	p.mu.Unlock()
	return tok
}

// Regrant makes the proxy token with the tokenHash hash valid again after a
// broker start.
func (p *GitHubProxy) Regrant(hash string, k key.Key, from codeSource) {
	p.mu.Lock()
	p.grants[hash] = ghGrant{key: k, from: from}
	p.mu.Unlock()
}

// Revoke ends a proxy token.
func (p *GitHubProxy) Revoke(tok string) { p.revokeHash(tokenHash(tok)) }

func (p *GitHubProxy) revokeHash(hash string) {
	p.mu.Lock()
	delete(p.grants, hash)
	p.mu.Unlock()
}

// grant gives what the proxy token with the tokenHash hash permits now.
func (p *GitHubProxy) grant(hash string) (ghGrant, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	g, ok := p.grants[hash]
	return g, ok
}

// repoOf gives the repository of a request: repo when the request names one, else
// hint, else the last one of the run. The address of the next page of a list has only the
// number of the repository (numbered): it is about the last one.
func (p *GitHubProxy) repoOf(hash, repo, hint string, numbered bool) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	g, ok := p.grants[hash]
	switch {
	case repo == "" && numbered && g.repo != "":
		return g.repo
	case repo == "" && hint != "":
		repo = hint
	case repo == "":
		return g.repo
	}
	if ok {
		g.repo = repo
		p.grants[hash] = g
	}
	return repo
}

// proxyAuth gives the user and the password of the Proxy-Authorization header
// (Basic). The password is the proxy token. The user can be the repository of the
// folder where gh runs (owner/name); the wrapper of gh in the sandbox puts it there.
func proxyAuth(r *http.Request) (hint, pass string) {
	const pre = "Basic "
	h := r.Header.Get("Proxy-Authorization")
	if !strings.HasPrefix(h, pre) {
		return "", ""
	}
	b, err := base64.StdEncoding.DecodeString(h[len(pre):])
	if err != nil {
		return "", ""
	}
	user, pass, _ := strings.Cut(string(b), ":")
	if !ghRepoName.MatchString(user) {
		user = ""
	}
	return user, pass
}

// ServeHTTP answers a CONNECT request of gh or git in a sandbox.
func (p *GitHubProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "the GitHub proxy accepts CONNECT only", http.StatusMethodNotAllowed)
		return
	}
	hint, pass := proxyAuth(r)
	hash := tokenHash(pass)
	g, ok := p.grant(hash)
	if !ok {
		w.Header().Set("Proxy-Authenticate", `Basic realm="sandbox-broker"`)
		http.Error(w, "proxy token not valid (the run ended)", http.StatusProxyAuthRequired)
		return
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || port != "443" || !slices.Contains(ghProxyHosts(), host) {
		log.Printf("ghproxy: key=%s refused CONNECT %s", g.key.ID(), safetext.Cut(r.Host, 80))
		http.Error(w, "the GitHub proxy connects only to GitHub hosts on port 443", http.StatusForbidden)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "proxy not available on this connection", http.StatusInternalServerError)
		return
	}
	srv := &http.Server{Handler: p.forward(host, hash, hint), ReadHeaderTimeout: 30 * time.Second}
	srv.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateClosed {
			p.tunnel(srv, false)
		}
	}
	// Before Hijack: after it, Shutdown of the job API does not wait for this
	// request.
	p.tunnel(srv, true)
	conn, _, err := hj.Hijack()
	if err != nil {
		p.tunnel(srv, false)
		return
	}
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = conn.Close()
		p.tunnel(srv, false)
		return
	}
	tc := tls.Server(conn, &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return p.leaf(host)
		},
	})
	// Serve returns when the listener has no more connections; the server
	// continues with the one connection until the client closes it.
	_ = srv.Serve(&oneConnListener{conn: tc})
}

func (p *GitHubProxy) tunnel(srv *http.Server, open bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if open {
		p.tunnels[srv] = true
	} else {
		delete(p.tunnels, srv)
	}
}

// Shutdown closes each tunnel when it has no request in progress. Use it after
// Shutdown of the job API, which stops new tunnels.
func (p *GitHubProxy) Shutdown(ctx context.Context) {
	p.mu.Lock()
	open := slices.Collect(maps.Keys(p.tunnels))
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, srv := range open {
		wg.Go(func() {
			if err := srv.Shutdown(ctx); err != nil {
				log.Printf("ghproxy: a request did not end before the stop of the broker: %v", err)
			}
		})
	}
	wg.Wait()
}

// forward sends the requests of one tunnel to host on GitHub. The tunnel can stay open
// after the end of its run, so each request must have a proxy token that is good now.
func (p *GitHubProxy) forward(host, hash, hint string) http.Handler {
	up := p.Upstream
	if up == nil {
		up = &http.Transport{ForceAttemptHTTP2: true, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 2 * time.Minute}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g, ok := p.grant(hash)
		if !ok {
			w.Header().Set("Connection", "close")
			http.Error(w, "proxy token not valid (the run ended)", http.StatusForbidden)
			return
		}
		if !slices.Contains(ghTokenHosts, host) {
			forwardTo(up, host, g, CodeChoice{}, "").ServeHTTP(w, r)
			return
		}
		repo := p.repoOf(hash, requestRepo(host, r), hint, strings.HasPrefix(r.URL.Path, "/repositories/"))
		c, err := g.from.Pick(r.Context(), repo)
		if err != nil {
			if errors.Is(err, errAppGone) {
				g.from.Dead(c.Account)
			}
			log.Printf("ghproxy: key=%s %s %s%s: %v", g.key.ID(), r.Method, host, safetext.Cut(r.URL.Path, 120), err)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintf(w, codeGoneMsg, cmp.Or(repo, host))
			return
		}
		forwardTo(up, host, g, c, repo).ServeHTTP(w, r)
	})
}

// repoInQuery finds the repository in the text of a GraphQL request.
var repoInQuery = regexp.MustCompile(`\brepository\s*\(\s*owner\s*:\s*"([^"]+)"\s*,\s*name\s*:\s*"([^"]+)"`)

// graphQLMax is the most of a GraphQL request that the proxy reads for the name.
const graphQLMax = 1 << 20

// requestRepo gives the repository that a request names (owner/name), or "".
func requestRepo(host string, r *http.Request) string {
	good := func(owner, name string) string {
		if n := owner + "/" + strings.TrimSuffix(name, ".git"); ghRepoName.MatchString(n) {
			return n
		}
		return ""
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case host == "github.com":
		// The paths of git: /owner/name.git/info/refs, /owner/name.git/git-upload-pack.
		if len(parts) >= 3 && (parts[2] == "info" || strings.HasPrefix(parts[2], "git-")) {
			return good(parts[0], parts[1])
		}
		return ""
	case len(parts) >= 3 && parts[0] == "repos":
		return good(parts[1], parts[2])
	case r.Method != http.MethodPost || r.URL.Path != "/graphql" || r.Body == nil:
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, graphQLMax))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(b), r.Body), r.Body}
	if err != nil {
		return ""
	}
	var in struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if json.Unmarshal(b, &in) != nil {
		return ""
	}
	owner, _ := in.Variables["owner"].(string)
	for _, n := range []string{"name", "repo"} {
		if name, _ := in.Variables[n].(string); owner != "" && name != "" {
			return good(owner, name)
		}
	}
	if m := repoInQuery.FindStringSubmatch(in.Query); m != nil {
		return good(m[1], m[2])
	}
	return ""
}

// forwardTo sends one request of the run of g to host, with the token of c ("": none).
func forwardTo(up http.RoundTripper, host string, g ghGrant, c CodeChoice, repo string) http.Handler {
	token := c.Token
	return &httputil.ReverseProxy{
		Transport:     up,
		FlushInterval: -1, // git and log downloads are streams
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "https"
			pr.Out.URL.Host = host
			pr.Out.Host = host
			pr.Out.Header.Del("Proxy-Authorization")
			if !slices.Contains(ghTokenHosts, host) {
				return
			}
			// The header from the sandbox has the placeholder; it never goes on.
			if token == "" {
				pr.Out.Header.Del("Authorization")
			} else if host == "github.com" {
				pr.Out.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)))
			} else {
				pr.Out.Header.Set("Authorization", "Bearer "+token)
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			// The path only: a query can have a signed download address.
			log.Printf("ghproxy: key=%s %s %s%s status=%d", g.key.ID(), resp.Request.Method, host, safetext.Cut(resp.Request.URL.Path, 120), resp.StatusCode)
			if resp.StatusCode == http.StatusUnauthorized && token != "" {
				g.from.Dead(c.Account)
			}
			if host == "github.com" && repo != "" && strings.HasSuffix(resp.Request.URL.Path, "/info/refs") {
				answerOfGit(resp, g.from, repo)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("ghproxy: key=%s %s %s%s: %v", g.key.ID(), r.Method, host, safetext.Cut(r.URL.Path, 120), err)
			http.Error(w, "the GitHub proxy cannot reach "+host, http.StatusBadGateway)
		},
	}
}

// answerOfGit looks at the answer of GitHub to the first request of a push or a fetch.
// When GitHub refuses it, git shows the text of the broker: it tells the agent and the
// owner what to do.
func answerOfGit(resp *http.Response, from codeSource, repo string) {
	push := resp.Request.URL.Query().Get("service") == "git-receive-pack"
	text := ""
	switch s := resp.StatusCode; {
	case s == http.StatusOK && push:
		from.Pushed(repo)
	case s == http.StatusUnauthorized:
		// With 401, git asks for a password and shows no text.
		text = fmt.Sprintf(codeGoneMsg, repo)
	case push && (s == http.StatusForbidden || s == http.StatusNotFound):
		text = fmt.Sprintf(codeAccessMsg, repo)
	}
	if text == "" {
		return
	}
	if push {
		from.Refused(repo)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		resp.StatusCode, resp.Status = http.StatusForbidden, ""
		resp.Header.Del("WWW-Authenticate")
	}
	resp.Body = io.NopCloser(strings.NewReader(text))
	resp.ContentLength = int64(len(text))
	resp.Header.Set("Content-Length", strconv.Itoa(len(text)))
	resp.Header.Del("Content-Encoding")
	resp.Header.Set("Content-Type", "text/plain; charset=utf-8")
}

// leaf gives the certificate of host, signed by the CA.
func (p *GitHubProxy) leaf(host string) (*tls.Certificate, error) {
	if err := p.EnsureCA(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.caCert == nil || p.caKey == nil {
		return nil, secretstore.ErrLocked
	}
	if c, ok := p.certs[host]; ok && time.Now().Before(c.Leaf.NotAfter.Add(-time.Hour)) {
		return c, nil
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()),
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(7 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &k.PublicKey, p.caKey)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k, Leaf: leaf}
	p.certs[host] = c
	return c, nil
}

// oneConnListener gives one connection to an http.Server.
type oneConnListener struct {
	mu   sync.Mutex
	conn net.Conn
}

func (l *oneConnListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return nil, errors.New("no more connections")
	}
	c := l.conn
	l.conn = nil
	return c, nil
}

func (l *oneConnListener) Close() error   { return nil }
func (l *oneConnListener) Addr() net.Addr { return &net.TCPAddr{} }

// WithGitHubProxy sends the CONNECT requests on the job API to p and all
// other requests to next. p nil: next only.
func WithGitHubProxy(p *GitHubProxy, next http.Handler) http.Handler {
	if p == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			p.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// GitHubProxyAgents tells for which runs the GitHub token stays in the broker:
// the agent IDs in ids, or every run when ids has "all".
func GitHubProxyAgents(ids []string) func(wire.RunRequest) bool {
	return func(req wire.RunRequest) bool {
		return listed(ids, req.Key)
	}
}
