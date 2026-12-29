package broker

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// codeHub is GitHub for the tests of the code accounts: the question of git
// "can this token push?", the API of a token, and the API of a GitHub App.
type codeHub struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	push   map[string][]string // by token: the repositories that it can push
	read   map[string][]string // by token: the repositories that it can only read
	bad    map[string]bool     // the tokens that GitHub refuses
	login  map[string]string   // by token
	down   bool                // GitHub answers HTTP 503
	probes int                 // the questions of git

	appKey    *rsa.PrivateKey
	appOwner  string // "ada" (a user) or "acme" (an organization)
	appRepos  []string
	installed bool
	inst      int // the number of the installation, after 501
	appGone   bool
	issued    int      // the installation tokens
	limited   []string // the repositories of the last installation token
}

func newCodeHub(t *testing.T) *codeHub {
	t.Helper()
	f := &codeHub{t: t, push: map[string][]string{}, read: map[string][]string{}, bad: map[string]bool{}, login: map[string]string{}, appOwner: "ada"}
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	must(t, err)
	f.appKey = k
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *codeHub) set(change func()) {
	f.mu.Lock()
	change()
	f.mu.Unlock()
}

func (f *codeHub) pem() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(f.appKey)}))
}

// signed tells if the request has a good JWT of the app.
func (f *codeHub) signed(r *http.Request) bool {
	parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	if len(parts) != 3 {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&f.appKey.PublicKey, 5 /* crypto.SHA256 */, sum[:], sig) != nil {
		return false
	}
	b, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iss      any
		Iat, Exp int64
	}
	return json.Unmarshal(b, &c) == nil && fmt.Sprint(c.Iss) == "77" && c.Exp > time.Now().Unix() && c.Exp-c.Iat <= 600
}

func (f *codeHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	reply := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	ownerType, ownerID := "User", 7
	if f.appOwner != "ada" {
		ownerType, ownerID = "Organization", 9
	}
	owner := map[string]any{"login": f.appOwner, "id": ownerID, "type": ownerType}
	if repo, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/"), ".git/info/refs"); ok {
		f.probes++
		user, tok, _ := r.BasicAuth()
		push := slices.Contains(f.push[tok], repo)
		switch service := r.URL.Query().Get("service"); {
		case user != "x-access-token" || f.bad[tok]:
			w.WriteHeader(http.StatusUnauthorized)
		case push || service == "git-upload-pack" && slices.Contains(f.read[tok], repo):
			_, _ = io.WriteString(w, "refs")
		default:
			w.WriteHeader(http.StatusForbidden)
		}
		return
	}
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	names := func(list []string) (out []map[string]string) {
		for _, n := range list {
			out = append(out, map[string]string{"full_name": n})
		}
		return out
	}
	inst := 501 + f.inst
	switch r.Method + " " + r.URL.Path {
	case "GET /user", "GET /user/repos":
		if f.login[tok] == "" || f.bad[tok] {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/user" {
			reply(200, map[string]any{"login": f.login[tok], "id": 7})
			return
		}
		reply(200, names(append(slices.Clone(f.push[tok]), f.read[tok]...)))
	case "POST /app-manifests/good-code/conversions":
		reply(201, map[string]any{"id": 77, "slug": "groundcrew-x1", "name": "Groundcrew x1", "owner": owner, "pem": f.pem(), "webhook_secret": "wh", "client_secret": "cs"})
	case "GET /app/installations":
		if !f.signed(r) || f.appGone {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		list := []any{}
		if f.installed {
			list = append(list, map[string]any{"id": inst, "account": owner, "html_url": "https://github.com/settings/installations/501", "suspended_at": nil})
		}
		reply(200, list)
	case fmt.Sprintf("POST /app/installations/%d/access_tokens", inst):
		if !f.signed(r) || !f.installed {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var in struct{ Repositories []string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.issued++
		f.limited = in.Repositories
		t := fmt.Sprintf("inst-%d", f.issued)
		f.push[t] = f.appRepos
		reply(201, map[string]any{"token": t, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	case "GET /installation/repositories":
		reply(200, map[string]any{"total_count": len(f.appRepos), "repositories": names(f.appRepos)})
	case "GET /users/groundcrew-x1[bot]":
		reply(200, map[string]any{"login": "groundcrew-x1[bot]", "id": 4242})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// newCodeFixture is a Manager with a state file, and its GitHub.
func newCodeFixture(t *testing.T) (*Manager, *codeHub) {
	t.Helper()
	m, _ := newTestManager(t, &fakeSandboxes{})
	m.Store = testSecrets(t, m.cfg.SecretsDir)
	f := newCodeHub(t)
	m.GitHubUser = &GitHubCheck{Base: f.srv.URL}
	m.Code.File = filepath.Join(t.TempDir(), "code-accounts.json")
	m.Code.Git, m.Code.API = f.srv.URL, f.srv.URL
	return m, f
}

// nextBroker is the same installation after a start of the broker.
func nextBroker(t *testing.T, m *Manager, f *codeHub) *Manager {
	t.Helper()
	n := NewManager(&fakeSandboxes{}, m.cfg)
	n.Store, n.GitHubUser = m.Store, &GitHubCheck{Base: f.srv.URL}
	n.Code.File, n.Code.Git, n.Code.API = m.Code.File, f.srv.URL, f.srv.URL
	return n
}

func codeKey(scope, agent string) key.Key {
	return key.Key{Platform: key.PlatformMultica, Scope: scope, Agent: agent, Kind: key.KindIssue, TaskID: "t1"}
}

func wantPick(t *testing.T, m *Manager, k key.Key, agent, repo, want string) CodeChoice {
	t.Helper()
	got, err := m.Code.Pick(context.Background(), k, agent, repo)
	if err != nil || got.Token != want {
		t.Fatalf("the token of %s for %s: %q %v, want %q", k.Agent, repo, got.Token, err, want)
	}
	return got
}

// connectToken connects an account with a token, for all agents.
func connectToken(t *testing.T, m *Manager, token string, a Access) string {
	t.Helper()
	id, err := m.Code.Connect(context.Background(), token, a, false)
	must(t, err)
	return id
}

var allAgents = Access{All: true}

// Given an installation with the one token of before. When the broker starts with
// the code accounts. Then the token is the first account, for all agents.
func TestTheTokenOfBeforeIsTheFirstAccount(t *testing.T) {
	m, f := newCodeFixture(t)
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	wantPick(t, m, codeKey("w1", "a1"), "Leo", "acme/shop", "shared")
	if f.probes != 0 {
		t.Fatalf("one account needs no question to GitHub, but there were %d", f.probes)
	}
	list := m.Code.Accounts()
	if len(list) != 1 || list[0].ID != firstCodeAccount || !list[0].Access.All {
		t.Fatalf("accounts %+v", list)
	}
}

// Given two accounts. When agents push to a repository of each one. Then each push
// gets the account that can push there, and the broker asks GitHub one time.
func TestEachRepositoryGetsTheAccountThatCanPush(t *testing.T) {
	m, f := newCodeFixture(t)
	f.login["shared"], f.login["second"] = "acme-bot", "ada"
	// The first account can read the repository of the second one.
	f.push["shared"], f.read["shared"], f.push["second"] = []string{"acme/shop"}, []string{"ada/tool"}, []string{"ada/tool"}
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	connectToken(t, m, "second", allAgents)
	k := codeKey("w1", "a1")
	f.probes = 0
	for range 3 {
		wantPick(t, m, k, "", "acme/shop", "shared")
		wantPick(t, m, k, "", "ada/tool", "second")
		wantPick(t, m, k, "", "Ada/Tool", "second") // GitHub does not look at the case
	}
	if f.probes > 5 {
		t.Fatalf("%d questions to GitHub", f.probes)
	}
	// With no repository, and for a repository that no account can push, it is the
	// first account, or the one that can read.
	wantPick(t, m, k, "", "", "shared")
	wantPick(t, m, k, "", "other/x", "shared")
	f.set(func() { f.read["second"] = []string{"other/y"} })
	wantPick(t, m, k, "", "other/y", "second")
	// All stays after a start of the broker.
	wantPick(t, nextBroker(t, m, f), k, "", "ada/tool", "second")
}

// Given an account for one workspace. When an agent of a different workspace asks for
// its repository. Then the agent does not get the account.
func TestAnAccountIsOnlyForItsAgents(t *testing.T) {
	m, f := newCodeFixture(t)
	f.login["second"], f.push["second"] = "ada", []string{"ada/tool"}
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	id := connectToken(t, m, "second", Access{Scopes: []AgentScope{{Platform: key.PlatformMultica, Scope: "w1"}}})
	wantPick(t, m, codeKey("w1", "new-agent"), "", "ada/tool", "second")
	wantPick(t, m, codeKey("w2", "a1"), "", "ada/tool", "shared")
	must(t, m.Code.SetAccess(id, Access{Agents: []AgentRef{{Platform: key.PlatformMultica, Scope: "w2", Agent: "a1"}}}, nil))
	wantPick(t, m, codeKey("w2", "a1"), "", "ada/tool", "second")
	wantPick(t, m, codeKey("w1", "new-agent"), "", "ada/tool", "shared")
	// The first account can have a list too. With no account, there is no token.
	must(t, m.Code.SetAccess(firstCodeAccount, Access{}, &allAgents))
	wantPick(t, m, codeKey("w3", "z"), "", "acme/shop", "")
	if err := m.Code.SetAccess(id, allAgents, &allAgents); err != errOldList {
		t.Fatalf("a window with an old list: %v", err)
	}
	if err := m.Code.SetAccess("nothing", allAgents, nil); err != errNone {
		t.Fatalf("an account that is not there: %v", err)
	}
}

// Given an agent with a token file of its own. Then it uses this token as before, and
// not the shared one. When the owner gives it an account in the portal. Then it gets
// this account for the repositories that its own token cannot push.
func TestTheTokenFileOfAnAgentStaysFirst(t *testing.T) {
	m, f := newCodeFixture(t)
	f.login["second"], f.push["second"], f.push["shared"] = "ada", []string{"ada/tool"}, []string{"acme/shop"}
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	k := codeKey("w1", "a1")
	wantPick(t, m, k, "My Agent", "acme/shop", "gh-tok") // the file gh_pat_my-agent
	connectToken(t, m, "second", Access{Scopes: []AgentScope{{Platform: key.PlatformMultica, Scope: "w1"}}})
	wantPick(t, m, k, "My Agent", "ada/tool", "second")
	wantPick(t, m, k, "My Agent", "acme/shop", "gh-tok")
	f.set(func() { f.push["gh-tok"] = []string{"ada/other"} })
	wantPick(t, m, k, "My Agent", "ada/other", "gh-tok")
}

// Given two accounts that can push to one repository. Then the broker takes the first
// one, until the owner selects the other one.
func TestTheOwnerSelectsTheAccountOfARepository(t *testing.T) {
	m, f := newCodeFixture(t)
	f.login["second"] = "ada"
	f.push["shared"], f.push["second"] = []string{"acme/shop"}, []string{"acme/shop"}
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	id := connectToken(t, m, "second", allAgents)
	k := codeKey("w1", "a1")
	wantPick(t, m, k, "", "acme/shop", "shared")
	must(t, m.Code.Select(id, "Acme/Shop", true))
	wantPick(t, m, k, "", "acme/shop", "second")
	wantPick(t, nextBroker(t, m, f), k, "", "acme/shop", "second")
	must(t, m.Code.Select(firstCodeAccount, "acme/shop", true)) // only one account has it
	wantPick(t, m, k, "", "acme/shop", "shared")
	must(t, m.Code.Select(firstCodeAccount, "acme/shop", false))
	wantPick(t, m, k, "", "acme/shop", "shared")
	if m.Code.Select(id, "not a repository", true) == nil {
		t.Fatal("a bad name was saved")
	}
}

// Given GitHub does not answer. Then the broker does not keep "this account cannot
// push", and the next request asks again.
func TestNoAnswerIsNotNo(t *testing.T) {
	m, f := newCodeFixture(t)
	f.login["second"], f.push["second"] = "ada", []string{"ada/tool"}
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	connectToken(t, m, "second", allAgents)
	k := codeKey("w1", "a1")
	m.Code.Forget()
	f.set(func() { f.down = true })
	wantPick(t, m, k, "", "ada/tool", "shared")
	f.set(func() { f.down = false })
	wantPick(t, m, k, "", "ada/tool", "second")
}

// Given a token that can read but not push. When the owner connects it. Then the
// broker tells what is missing and saves nothing.
func TestATokenThatCannotPushIsNotSaved(t *testing.T) {
	m, f := newCodeFixture(t)
	f.login["reader"], f.read["reader"] = "ada", []string{"ada/tool"}
	_, err := m.Code.Connect(context.Background(), "reader", allAgents, false)
	var cannot *CannotPush
	if !errors.As(err, &cannot) || cannot.Repo != "ada/tool" || strings.Contains(err.Error(), "reader") {
		t.Fatalf("Connect: %v", err)
	}
	if n := len(m.Code.Accounts()); n != 0 {
		t.Fatalf("%d accounts", n)
	}
	// The owner can want an account that only reads.
	if _, err := m.Code.Connect(context.Background(), "reader", allAgents, true); err != nil {
		t.Fatal(err)
	}
	// GitHub refuses a token, and a token that is there already.
	if _, err := m.Code.Connect(context.Background(), "unknown", allAgents, false); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("Connect of a bad token: %v", err)
	}
	if _, err := m.Code.Connect(context.Background(), "reader", allAgents, true); err == nil {
		t.Fatal("the same token two times")
	}
	f.login["empty"] = "eve"
	if _, err := m.Code.Connect(context.Background(), "empty", allAgents, false); err == nil || !strings.Contains(err.Error(), "no repository") {
		t.Fatalf("Connect of a token with no repository: %v", err)
	}
}

// Given an account with a token. When the owner replaces the token. Then the next
// request of a run gets the new one. When the owner removes the account, its token
// goes too.
func TestReplaceAndRemoveAnAccount(t *testing.T) {
	m, f := newCodeFixture(t)
	for _, tok := range []string{"one", "two", "three"} {
		f.login[tok], f.push[tok] = "ada", []string{"ada/tool"}
	}
	id := connectToken(t, m, "one", allAgents) // with no account, it is the first one
	if v, _ := m.Store.Get(secretGitHubToken); id != firstCodeAccount || v != "one" {
		t.Fatalf("the first account is %q with %q: an older version of the broker reads this secret", id, v)
	}
	second := connectToken(t, m, "two", Access{Scopes: []AgentScope{{Platform: "multica", Scope: "w1"}}})
	must(t, m.Code.Select(second, "ada/tool", true))
	must(t, m.Code.Replace(context.Background(), second, "three", false))
	wantPick(t, m, codeKey("w1", "a"), "", "ada/tool", "three")
	b, err := os.ReadFile(m.Code.File)
	must(t, err)
	if strings.Contains(string(b), "three") || strings.Contains(string(b), "one") {
		t.Fatalf("a token is in the state file: %s", b)
	}
	must(t, m.Code.Remove(second))
	if _, err := m.Store.Get("code-" + second); err == nil {
		t.Fatal("the token of the account is still in the store")
	}
	wantPick(t, m, codeKey("w1", "a"), "", "ada/tool", "one")
	must(t, m.Code.Remove(firstCodeAccount))
	wantPick(t, m, codeKey("w1", "a"), "", "ada/tool", "")
	if m.Code.Remove(second) != errNone {
		t.Fatal("an account that is not there was removed")
	}
	// A token file that a person made by hand comes back, so the page tells it.
	writeSharedGHPat(t, m, "by-hand")
	if err := m.Code.Remove(firstCodeAccount); err == nil || !strings.Contains(err.Error(), "secrets/gh_pat") {
		t.Fatalf("Remove of the file by hand: %v", err)
	}
}

// Given a state file that cannot be read. Then no agent gets an account that the
// owner possibly closed, and the file stays as a copy.
func TestABadStateFileGivesNoAccess(t *testing.T) {
	m, f := newCodeFixture(t)
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	must(t, os.WriteFile(m.Code.File, []byte("{not json"), 0o600))
	wantPick(t, m, codeKey("w1", "a"), "", "acme/shop", "")
	wantPick(t, m, codeKey("w1", "a"), "My Agent", "acme/shop", "gh-tok")
	must(t, m.Code.SetAccess(firstCodeAccount, allAgents, nil))
	wantPick(t, nextBroker(t, m, f), codeKey("w1", "a"), "", "acme/shop", "shared")
	if b, _ := os.ReadFile(m.Code.File + ".bad"); string(b) != "{not json" {
		t.Fatalf("the copy of the bad file: %q", b)
	}
}

// Given no account can push to a repository. When an agent pushes. Then the owner sees
// it one time, until an account can push there.
func TestTheOwnerSeesThatNoAccountCanPush(t *testing.T) {
	m, f := newCodeFixture(t)
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	f.read["shared"] = []string{"ada/tool"}
	k := codeKey("w1", "a1")
	for range 2 {
		m.Code.Refused(context.Background(), k, "Tim", "ada/tool")
	}
	needs := m.Code.Needs()
	if len(needs) != 1 || needs[0].Repo != "ada/tool" || needs[0].Agent != "Tim" || needs[0].Owner != "ada" {
		t.Fatalf("needs %+v", needs)
	}
	f.login["second"], f.push["second"] = "ada", []string{"ada/tool"}
	connectToken(t, m, "second", allAgents)
	if n := m.Code.Needs(); len(n) != 0 {
		t.Fatalf("needs after the connection: %+v", n)
	}
	m.Code.Refused(context.Background(), k, "Tim", "other/x")
	must(t, m.Code.HideNeed(m.Code.Needs()[0].ID))
	if n := m.Code.Needs(); len(n) != 0 {
		t.Fatalf("needs after Hide: %+v", n)
	}
}

// Given an agent with a token file of its own. When the owner replaces the shared token,
// or selects its account for a repository, also over a start of the broker. Then the agent
// does not get the shared token: the owner did not select who can use it.
func TestAReplacedTokenIsNotForAnAgentWithAFile(t *testing.T) {
	m, f := newCodeFixture(t)
	f.login["shared"], f.push["shared"] = "acme", []string{"acme/shop"}
	f.login["new"], f.push["new"] = "acme", []string{"acme/shop"}
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	k := codeKey("w1", "a1")
	must(t, m.Code.Select(firstCodeAccount, "acme/shop", true))
	wantPick(t, m, k, "My Agent", "acme/shop", "gh-tok")
	must(t, m.Code.Replace(context.Background(), firstCodeAccount, "new", false))
	wantPick(t, m, k, "My Agent", "acme/shop", "gh-tok")
	wantPick(t, m, k, "Leo", "acme/shop", "new")
	n := nextBroker(t, m, f)
	wantPick(t, n, k, "My Agent", "acme/shop", "gh-tok")
	must(t, n.Code.SetAccess(firstCodeAccount, allAgents, nil))
	wantPick(t, n, k, "My Agent", "acme/shop", "new")
	wantPick(t, nextBroker(t, n, f), k, "My Agent", "acme/shop", "new")
}

// Given an account that the owner selected for a repository. When its token ends. Then the
// next push gets the other account that can push there.
func TestASelectedAccountThatEndedIsNotUsed(t *testing.T) {
	m, f := newCodeFixture(t)
	f.login["second"] = "ada"
	f.push["shared"], f.push["second"] = []string{"acme/shop"}, []string{"acme/shop"}
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	must(t, m.Code.Select(connectToken(t, m, "second", allAgents), "acme/shop", true))
	k := codeKey("w1", "a1")
	wantPick(t, m, k, "Tim", "acme/shop", "second")
	f.set(func() { f.bad["second"] = true })
	m.Code.Refused(context.Background(), k, "Tim", "acme/shop")
	wantPick(t, m, k, "Tim", "acme/shop", "shared")
}

// Given an app that is for nobody. When the owner gives a token in the onboarding. Then the
// token has the same list: it is not for all agents. With an app that is not finished, the
// token is for all, because no other account works.
func TestATokenOfTheOnboardingTakesTheListOfTheFirstAccount(t *testing.T) {
	m, f := newCodeFixture(t)
	f.appRepos = []string{"ada/tool"}
	f.login["tok"], f.push["tok"] = "acme", []string{"acme/shop"}
	id := connectApp(t, m, f, "")
	must(t, m.Code.SetAccess(id, Access{}, nil))
	o := &OnboardingService{A: &Admin{M: m}, Store: m.Store, GitHub: m.GitHubUser}
	must(t, o.SetGitHub(context.Background(), "tok"))
	wantPick(t, m, codeKey("w9", "any"), "", "acme/shop", "")
	wantPick(t, nextBroker(t, m, f), codeKey("w9", "any"), "", "acme/shop", "")

	m, f = newCodeFixture(t)
	f.login["tok"], f.push["tok"] = "acme", []string{"acme/shop"}
	state, err := m.Code.StartApp("", "http://localhost:3210", "")
	must(t, err)
	_, _, err = m.Code.FinishApp(context.Background(), state, "good-code")
	must(t, err)
	if !m.Code.FirstAccess().All {
		t.Fatal("an app with no repositories counts as an account")
	}
	o = &OnboardingService{A: &Admin{M: m}, Store: m.Store, GitHub: m.GitHubUser}
	must(t, o.SetGitHub(context.Background(), "tok"))
	wantPick(t, m, codeKey("w9", "any"), "", "acme/shop", "tok")
}
