package broker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// codePage is the page of the portal with the code accounts, and its GitHub.
type codePage struct {
	t      *testing.T
	m      *Manager
	hub    *codeHub
	a      *Admin
	url    string
	cookie *http.Cookie
}

func newCodePage(t *testing.T) *codePage {
	t.Helper()
	m, hub := newCodeFixture(t)
	a := &Admin{M: m, PageURL: "http://localhost:3210"}
	srv := httptest.NewServer(AdminHandler(a, false))
	t.Cleanup(srv.Close)
	c := &http.Cookie{Name: "broker_session_3210", Value: a.Sessions.New("Test browser", adminSession)}
	return &codePage{t: t, m: m, hub: hub, a: a, url: srv.URL, cookie: c}
}

func (p *codePage) call(method, path, body string, want int, out any) string {
	p.t.Helper()
	rq, err := http.NewRequest(method, p.url+path, strings.NewReader(body))
	must(p.t, err)
	rq.AddCookie(p.cookie)
	rq.Header.Set("X-Broker-Page", "1")
	resp, err := http.DefaultClient.Do(rq)
	must(p.t, err)
	defer resp.Body.Close()
	var raw json.RawMessage
	_ = json.NewDecoder(resp.Body).Decode(&raw)
	if resp.StatusCode != want {
		p.t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, raw, want)
	}
	if out != nil {
		must(p.t, json.Unmarshal(raw, out))
	}
	return string(raw)
}

// list gives the accounts after GitHub answered.
func (p *codePage) list() (CodeAccountsView, string) {
	p.t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var v CodeAccountsView
		body := p.call("GET", "/api/code-accounts", "", 200, &v)
		open := func(a CodeAccountView) bool {
			return a.State == codeChecking || slices.ContainsFunc(a.Repos, func(r CodeRepoView) bool { return r.Push == "unknown" })
		}
		if !slices.ContainsFunc(v.Accounts, open) {
			return v, body
		}
		if time.Now().After(end) {
			p.t.Fatalf("GitHub answered, but the page does not show it: %s", body)
		}
	}
}

// Given the token of before, the token files of agents, and a new account. When the
// owner opens the page. Then it shows what each account can push, with no token.
func TestThePageOfTheCodeAccounts(t *testing.T) {
	p := newCodePage(t)
	p.hub.login["gh-tok"], p.hub.push["gh-tok"] = "ada", []string{"ada/tool"}
	p.hub.login["shared"], p.hub.push["shared"], p.hub.read["shared"] = "bot", []string{"acme/shop"}, []string{"acme/docs"}
	p.hub.login["fresh"], p.hub.push["fresh"] = "ada", []string{"ada/tool", "ada/site"}
	must(t, p.m.Store.Set(secretGitHubToken, "shared"))
	must(t, os.WriteFile(filepath.Join(p.m.cfg.SecretsDir, "gh_pat_second"), []byte("gh-tok"), 0o600))
	var made struct{ ID string }
	p.call("POST", "/api/code-accounts/token", `{"token":"fresh","access":{"scopes":[{"platform":"multica","scope":"w1"}]}}`, 201, &made)
	v, body := p.list()
	if len(v.Accounts) != 3 {
		t.Fatalf("accounts %s", body)
	}
	first, fresh, file := v.Accounts[0], v.Accounts[1], v.Accounts[2]
	if first.ID != firstCodeAccount || first.Owner != "acme" || first.Way != wayToken || !first.Access.All || first.State != codeOK ||
		len(first.Repos) != 2 || first.Repos[0] != (CodeRepoView{Name: "acme/shop", Push: "yes"}) || first.Repos[1].Push != "no" {
		t.Fatalf("the first account %+v", first)
	}
	if fresh.ID != made.ID || fresh.Owner != "ada" || fresh.RepoCount != 2 || fresh.Access.All || len(fresh.Access.Scopes) != 1 {
		t.Fatalf("the new account %+v", fresh)
	}
	// Two agents with the same token are one account.
	if file.Source != "agents" || !slices.Equal(file.Agents, []string{"my-agent", "second"}) || !strings.HasPrefix(file.ID, "file-") || file.Repos[0].Push != "yes" {
		t.Fatalf("the token files %+v", file)
	}
	for _, s := range []string{"shared", "fresh", "gh-tok"} {
		if strings.Contains(body, s) {
			t.Fatalf("the page has the token %q: %s", s, body)
		}
	}
}

// Given the owner gives a token that cannot push. Then the answer tells it in a form
// that the page can use, and nothing is saved.
func TestTheAPIOfTheCodeAccounts(t *testing.T) {
	p := newCodePage(t)
	p.hub.login["reader"], p.hub.read["reader"] = "ada", []string{"ada/tool"}
	p.hub.login["one"], p.hub.push["one"] = "ada", []string{"ada/tool"}
	p.hub.login["two"], p.hub.push["two"] = "ada", []string{"ada/tool"}
	var bad struct{ Error, Code, Repo string }
	p.call("POST", "/api/code-accounts/token", `{"token":"reader"}`, 422, &bad)
	if bad.Code != "cannot_push" || bad.Repo != "ada/tool" || len(p.m.Code.Accounts()) != 0 {
		t.Fatalf("%+v", bad)
	}
	p.call("POST", "/api/code-accounts/token", `{"token":"nobody"}`, 400, nil)
	p.call("POST", "/api/code-accounts/token", `{"token":"one","access":{"scopes":[{"platform":"../x"}]}}`, 400, nil)
	// With no selection of agents, the first account is for all and the next for nobody.
	var one, two struct{ ID string }
	p.call("POST", "/api/code-accounts/token", `{"token":"one"}`, 201, &one)
	p.call("POST", "/api/code-accounts/token", `{"token":"two"}`, 201, &two)
	list := p.m.Code.Accounts()
	if one.ID != firstCodeAccount || !list[0].Access.All || !list[1].Access.nobody() {
		t.Fatalf("accounts %+v", list)
	}
	at := "/api/code-accounts/" + two.ID
	p.call("POST", at+"/access", `{"all":true,"scopes":[],"agents":[],"was":{"all":false,"scopes":[],"agents":[]}}`, 204, nil)
	p.call("POST", at+"/access", `{"all":true,"was":{"all":false}}`, 409, nil)
	p.call("POST", at+"/repo", `{"repo":"ada/tool","on":true}`, 204, nil)
	v, _ := p.list()
	if !v.Accounts[1].Repos[0].Selected || v.Accounts[0].Repos[0].Selected {
		t.Fatalf("%+v", v.Accounts)
	}
	p.hub.set(func() { p.hub.read["two"], p.hub.push["two"] = []string{"ada/tool"}, nil })
	var seen CodeAccountView
	p.call("POST", at+"/check", "", 200, &seen)
	if seen.Repos[0].Push != "no" {
		t.Fatalf("after Check again: %+v", seen)
	}
	p.call("POST", at+"/token", `{"token":"one"}`, 400, nil) // the token of the other account
	p.call("DELETE", at, "", 204, nil)
	p.call("DELETE", at, "", 404, nil)
	p.call("POST", at+"/check", "", 404, nil)

	var start struct{ URL string }
	p.call("POST", "/api/code-accounts/app", `{"org":"acme"}`, 200, &start)
	if !strings.HasPrefix(start.URL, "/github/app/new?state=") {
		t.Fatalf("the start of an app: %q", start.URL)
	}
	_, state, _ := strings.Cut(start.URL, "state=")
	if _, form, _ := p.m.Code.AppForm(state); !strings.Contains(form, `"redirect_url":"http://localhost:3210/github/app/created"`) {
		t.Fatalf("with no address of a browser, GitHub sends it to %s", form)
	}
	p.call("POST", "/api/code-accounts/app", `{"org":"a/b"}`, 400, nil)

	// Each of them needs the sign-in of the owner.
	for _, rq := range [][2]string{{"GET", ""}, {"POST", "/token"}, {"POST", "/app"}, {"POST", "/github/access"}, {"POST", "/github/repo"}, {"POST", "/github/check"}, {"POST", "/github/token"}, {"DELETE", "/github"}, {"POST", "/needs/x/hide"}} {
		r, err := http.NewRequest(rq[0], p.url+"/api/code-accounts"+rq[1], strings.NewReader("{}"))
		must(t, err)
		r.Header.Set("X-Broker-Page", "1")
		resp, err := http.DefaultClient.Do(r)
		must(t, err)
		_ = resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("%s %s with no sign-in: %d", rq[0], rq[1], resp.StatusCode)
		}
	}
}

// GitHub sends the browser back to the address that the owner uses.
func TestTheReturnAddressIsTheOneOfTheBrowser(t *testing.T) {
	for _, c := range []struct{ host, origin, want string }{
		{"portal.example.test", "https://portal.example.test", "https://portal.example.test"},
		{"192.0.2.7:3211", "http://192.0.2.7:3211", "http://192.0.2.7:3211"},
		{"portal.example.test", "https://other.example.test", "http://localhost:3210"},
		{"portal.example.test", "", "http://localhost:3210"},
		{"portal.example.test", "javascript://portal.example.test", "http://localhost:3210"},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Host = c.host
		r.Header.Set("Origin", c.origin)
		if got := browserAddress(r, "http://localhost:3210/"); got != c.want {
			t.Errorf("host %s, origin %q: %s, want %s", c.host, c.origin, got, c.want)
		}
	}
}

// Given a push that no account can do. Then the first page of the portal has it, and
// the owner can hide it.
func TestTheNeedOfACodeAccountIsInTheState(t *testing.T) {
	p := newCodePage(t)
	must(t, p.m.Store.Set(secretGitHubToken, "shared"))
	p.m.Code.Refused(t.Context(), codeKey("w1", "a"), "Tim", "ada/tool")
	st := p.a.State()
	if len(st.CodeNeeds) != 1 || st.CodeNeeds[0].Repo != "ada/tool" || st.CodeNeeds[0].Agent != "Tim" {
		t.Fatalf("needs %+v", st.CodeNeeds)
	}
	p.call("POST", "/api/code-accounts/needs/"+st.CodeNeeds[0].ID+"/hide", "", 204, nil)
	if st = p.a.State(); st.CodeNeeds == nil || len(st.CodeNeeds) != 0 {
		t.Fatalf("needs after Hide %+v", st.CodeNeeds)
	}
}

// Given an account that can push, but that the agent cannot use. Then the need names it.
// When the owner permits it, the need goes away.
func TestANeedNamesTheAccountThatIsClosed(t *testing.T) {
	p := newCodePage(t)
	p.hub.login["fresh"], p.hub.push["fresh"] = "ada", []string{"ada/tool"}
	must(t, p.m.Store.Set(secretGitHubToken, "shared"))
	p.m.Code.Refused(t.Context(), codeKey("w1", "a"), "Tim", "ada/tool")
	p.a.State() // looks at the need one time: there is no account
	var made struct{ ID string }
	p.call("POST", "/api/code-accounts/token", `{"token":"fresh"}`, 201, &made)
	waitFor(t, "the need names the account", func() bool {
		n := p.a.State().CodeNeeds
		return len(n) == 1 && n[0].Account == made.ID
	})
	p.call("POST", "/api/code-accounts/"+made.ID+"/access", `{"scopes":[{"platform":"multica","scope":"w1"}]}`, 204, nil)
	waitFor(t, "the need is gone", func() bool { return len(p.a.State().CodeNeeds) == 0 })
}

// Given a GitHub App and no token. Then the page Keys has a row for the app, and the
// GitHub step of the setup is done.
func TestAnAppIsAKeyAndEndsTheGitHubStep(t *testing.T) {
	p := newCodePage(t)
	o := &OnboardingService{A: p.a, Store: p.m.Store, GitHub: p.m.GitHubUser}
	if s := o.gitHubStep(false); s.State != stepTodo {
		t.Fatalf("with no account: %+v", s)
	}
	state, err := p.m.Code.StartApp("", "http://localhost:3210", "")
	must(t, err)
	id, _, err := p.m.Code.FinishApp(t.Context(), state, "good-code")
	must(t, err)
	p.list()
	if s := o.gitHubStep(false); s.State != stepTodo || s.Detail == "" {
		t.Fatalf("with an app that is not finished: %+v", s)
	}
	p.hub.set(func() { p.hub.installed, p.hub.appRepos = true, []string{"ada/tool"} })
	p.m.Code.Installed(t.Context(), 501)
	p.m.Code.appView(t.Context(), id, true)
	v, _ := p.list()
	if a := v.Accounts[0]; a.State != codeOK || a.App == nil || a.App.Manage != "https://github.com/settings/installations/501" || a.Repos[0].Push != "yes" {
		t.Fatalf("the app on the page: %+v %+v", a, a.App)
	}
	if s := o.gitHubStep(false); s.State != stepDone || s.Source != "page" {
		t.Fatalf("with an app: %+v", s)
	}
	if g := o.gitHubView(); g == nil || g.Way != wayApp || g.Login != "ada" || g.RepoCount != 1 {
		t.Fatalf("what GitHub told: %+v", g)
	}
	k := keyOf(t, p.a.Keys(t.Context()), "code-"+id)
	if k.Title != "GitHub App of ada" || k.Page != "access/"+id || k.State != "ok" || k.EndsText != "No end" || k.Warn != "" {
		t.Fatalf("the row of the app: %+v", k)
	}
	p.hub.set(func() { p.hub.installed = false })
	p.m.Code.appView(t.Context(), id, true)
	k = keyOf(t, p.a.Keys(t.Context()), "code-"+id)
	if k.State != "ended" || !strings.HasPrefix(k.Warn, "The GitHub App of ada does not work. ") {
		t.Fatalf("the row after the removal at GitHub: %+v", k)
	}
	if s := o.gitHubStep(false); s.State != stepFailed {
		t.Fatalf("after the removal at GitHub: %+v", s)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not in 5 seconds: %s", what)
		}
	}
}
