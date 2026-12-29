package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// connectApp connects an app as the owner does it: start, "Create" at GitHub, and
// "Install" at GitHub.
func connectApp(t *testing.T, m *Manager, f *codeHub, org string) string {
	t.Helper()
	ctx := context.Background()
	state, err := m.Code.StartApp(org, "http://localhost:3210", "")
	must(t, err)
	id, next, err := m.Code.FinishApp(ctx, state, "good-code")
	must(t, err)
	if next != "https://github.com/apps/groundcrew-x1/installations/new" {
		t.Fatalf("the next page is %q", next)
	}
	f.set(func() { f.installed = true })
	m.Code.Installed(ctx, 501)
	return id
}

// Given the owner starts the connection of a GitHub App. Then the form for GitHub has
// the rights that an agent needs, and no web hook.
func TestTheManifestOfTheApp(t *testing.T) {
	m, _ := newCodeFixture(t)
	state, err := m.Code.StartApp("", "https://portal.example.test", "")
	must(t, err)
	action, manifest, ok := m.Code.AppForm(state)
	if !ok || !strings.HasPrefix(action, "https://github.com/settings/apps/new?state="+state) {
		t.Fatalf("the form goes to %q %t", action, ok)
	}
	var got struct {
		Name        string            `json:"name"`
		URL         string            `json:"url"`
		Public      bool              `json:"public"`
		Redirect    string            `json:"redirect_url"`
		Setup       string            `json:"setup_url"`
		Permissions map[string]string `json:"default_permissions"`
		Hook        struct {
			URL    string `json:"url"`
			Active *bool  `json:"active"`
		} `json:"hook_attributes"`
	}
	must(t, json.Unmarshal([]byte(manifest), &got))
	if got.Public || got.URL == "" || got.Hook.URL == "" || got.Hook.Active == nil || *got.Hook.Active || len(got.Name) > 34 {
		t.Fatalf("manifest %s", manifest)
	}
	if got.Redirect != "https://portal.example.test/github/app/created" || got.Setup != "https://portal.example.test/github/app/installed" {
		t.Fatalf("GitHub sends the browser to %s and %s", got.Redirect, got.Setup)
	}
	if p := got.Permissions; p["contents"] != "write" || p["pull_requests"] != "write" || p["metadata"] != "read" || p["checks"] != "read" || p["actions"] != "read" || p["administration"] != "" || p["workflows"] != "" {
		t.Fatalf("permissions %v", got.Permissions)
	}
	state, err = m.Code.StartApp("acme", "http://localhost:3210", "")
	must(t, err)
	if action, _, _ = m.Code.AppForm(state); !strings.HasPrefix(action, "https://github.com/organizations/acme/settings/apps/new?state=") {
		t.Fatalf("for an organization: %q", action)
	}
	for _, bad := range []string{"a/b", "acme?x", "-acme", strings.Repeat("a", 60)} {
		if _, err := m.Code.StartApp(bad, "http://localhost:3210", ""); err == nil {
			t.Errorf("the organization %q is accepted", bad)
		}
	}
	if _, _, ok := m.Code.AppForm("other"); ok {
		t.Fatal("a form for an unknown state")
	}
}

// Given the owner confirms at GitHub and selects the repositories. Then the account
// works, the broker has a token of one hour, and a job gets a token for only its
// repository.
func TestConnectAGitHubApp(t *testing.T) {
	m, f := newCodeFixture(t)
	f.appRepos = []string{"ada/tool", "ada/site"}
	id := connectApp(t, m, f, "")
	must(t, m.Code.SetAccess(id, allAgents, nil))
	k := codeKey("w1", "a1")
	first := wantPick(t, m, k, "", "ada/tool", "inst-1")
	wantPick(t, m, k, "", "ada/site", "inst-1")
	if len(f.limited) != 0 {
		t.Fatalf("the token of the proxy is only for %v", f.limited)
	}
	if first.app == nil || first.app.Author != (gitIdentity{Name: "ada", Email: "7+ada@users.noreply.github.com"}) {
		t.Fatalf("the author of the commits: %+v", first.app)
	}
	job, err := m.Code.PickFor(context.Background(), k, "", "ada/tool")
	if err != nil || job.Token == "inst-1" || !slices.Equal(f.limited, []string{"tool"}) {
		t.Fatalf("the token for a job: %q %v, only for %v", job.Token, err, f.limited)
	}
	// One hour later there is a new token.
	m.Code.Now = func() time.Time { return time.Now().Add(56 * time.Minute) }
	if got, _ := m.Code.Pick(context.Background(), k, "", "ada/tool"); got.Token == "inst-1" || got.Token == job.Token {
		t.Fatalf("the token after one hour: %q", got.Token)
	}
	// The key of the app is only in the secret store.
	b, err := os.ReadFile(m.Code.File)
	must(t, err)
	if s := string(b); strings.Contains(s, "PRIVATE KEY") || strings.Contains(s, "inst-") || strings.Contains(s, "wh") {
		t.Fatalf("the state file has a secret: %s", s)
	}
	n := nextBroker(t, m, f)
	if got, err := n.Code.Pick(context.Background(), k, "", "ada/tool"); err != nil || got.Token == "" {
		t.Fatalf("after a start of the broker: %+v %v", got, err)
	}
	must(t, m.Code.Remove(id))
	if _, err := m.Store.Get("code-" + id); err == nil {
		t.Fatal("the key is still in the store")
	}
	wantPick(t, m, k, "", "ada/tool", "")
}

// Given an app of an organization. Then the author of the commits is the app.
func TestTheAuthorForAnOrganization(t *testing.T) {
	m, f := newCodeFixture(t)
	f.appOwner, f.appRepos = "acme", []string{"acme/shop"}
	id := connectApp(t, m, f, "acme")
	a, _ := m.Code.account(id)
	if a.Owner != "acme" || a.App.Author != (gitIdentity{Name: "groundcrew-x1[bot]", Email: "4242+groundcrew-x1[bot]@users.noreply.github.com"}) {
		t.Fatalf("account %+v %+v", a, a.App)
	}
}

// Given the owner closes the page of GitHub. Then nothing is there, or an app that is
// not finished: no agent gets it, and the owner can continue.
func TestAConnectionThatDoesNotEnd(t *testing.T) {
	m, f := newCodeFixture(t)
	ctx := context.Background()
	state, err := m.Code.StartApp("", "http://localhost:3210", "")
	must(t, err)
	if n := len(m.Code.Accounts()); n != 0 {
		t.Fatalf("%d accounts before GitHub made the app", n)
	}
	if _, _, err := m.Code.FinishApp(ctx, state, "bad-code"); err == nil {
		t.Fatal("GitHub does not know the code")
	}
	if _, _, err := m.Code.FinishApp(ctx, state, "good-code"); err == nil {
		t.Fatal("a state is good two times")
	}
	state, err = m.Code.StartApp("", "http://localhost:3210", "")
	must(t, err)
	id, _, err := m.Code.FinishApp(ctx, state, "good-code")
	must(t, err)
	must(t, m.Code.SetAccess(id, allAgents, nil))
	if ok, _ := m.Code.Has(codeKey("w1", "a"), ""); ok {
		t.Fatal("an agent gets an app with no repository")
	}
	if s := m.Code.appView(ctx, id, true); s.State != codePending {
		t.Fatalf("state %+v", s)
	}
	// The browser does not come back from GitHub: the page of the portal asks.
	f.set(func() { f.installed, f.appRepos = true, []string{"ada/tool"} })
	if s := m.Code.appView(ctx, id, true); s.State != codeOK || !slices.Equal(s.Repos, []string{"ada/tool"}) {
		t.Fatalf("state after the installation %+v", s)
	}
	wantPick(t, m, codeKey("w1", "a"), "", "ada/tool", "inst-1")
	old, err := m.Code.StartApp("", "http://localhost:3210", "")
	must(t, err)
	m.Code.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, _, err := m.Code.FinishApp(ctx, old, "good-code"); err == nil {
		t.Fatal("a state of two hours before is good")
	}
}

// Given the owner removes the app at GitHub. Then the account shows it, and the other
// accounts work. When GitHub does not answer, the account does not show an end.
func TestAnAppThatIsRemovedAtGitHub(t *testing.T) {
	m, f := newCodeFixture(t)
	ctx := context.Background()
	f.appRepos, f.push["shared"] = []string{"ada/tool"}, []string{"acme/shop"}
	must(t, m.Store.Set(secretGitHubToken, "shared"))
	id := connectApp(t, m, f, "")
	must(t, m.Code.SetAccess(id, allAgents, nil))
	k := codeKey("w1", "a")
	wantPick(t, m, k, "", "ada/tool", "inst-1")
	f.set(func() { f.down = true })
	if s := m.Code.appView(ctx, id, true); s.State != codeOK || s.Detail == "" {
		t.Fatalf("with no answer of GitHub: %+v", s)
	}
	f.set(func() { f.down, f.installed, f.push["inst-1"] = false, false, nil })
	if s := m.Code.appView(ctx, id, true); s.State != codeEnded || s.Detail == "" {
		t.Fatalf("after the removal: %+v", s)
	}
	wantPick(t, m, k, "", "acme/shop", "shared")
	wantPick(t, m, k, "", "ada/tool", "shared")
	f.set(func() { f.appGone = true })
	if s := m.Code.appView(ctx, id, true); s.State != codeEnded {
		t.Fatalf("after the delete of the app: %+v", s)
	}
	if _, err := m.Code.appToken(ctx, mustAccount(t, m, id), ""); !errors.Is(err, errAppGone) {
		t.Fatalf("appToken: %v", err)
	}
}

func mustAccount(t *testing.T, m *Manager, id string) CodeAccount {
	t.Helper()
	a, ok := m.Code.account(id)
	if !ok {
		t.Fatalf("no account %s", id)
	}
	return a
}

// Given the pages for the return from GitHub. They need no session, because the browser
// does not send the cookie then: the state value is the proof.
func TestThePagesForTheReturnFromGitHub(t *testing.T) {
	m, f := newCodeFixture(t)
	mux := http.NewServeMux()
	m.Code.pageRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, err := c.Get(srv.URL + path)
		must(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	state, err := m.Code.StartApp("", "http://localhost:3210", "onboarding")
	must(t, err)
	resp, body := get("/github/app/new?state=" + state)
	csp := resp.Header.Get("Content-Security-Policy")
	if resp.StatusCode != 200 || !strings.Contains(csp, "form-action https://github.com") || !strings.Contains(csp, "script-src 'sha256-") || strings.Contains(csp, "unsafe") {
		t.Fatalf("the page with the form: %d %q", resp.StatusCode, csp)
	}
	if !strings.Contains(body, `method="post"`) || !strings.Contains(body, `name="manifest"`) || strings.Contains(body, `{"name"`) {
		t.Fatalf("the form is not there, or its text is not escaped: %s", body)
	}
	if resp, _ = get("/github/app/new?state=x"); resp.StatusCode != 303 || resp.Header.Get("Location") != "/#access" {
		t.Fatalf("an unknown state: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ = get("/github/app/created?state=x&code=good-code"); resp.Header.Get("Location") != "/#access" || len(m.Code.Accounts()) != 0 {
		t.Fatalf("a return with an unknown state: %s", resp.Header.Get("Location"))
	}
	if m.Code.Problem() == "" {
		t.Fatal("the owner does not see why the connection failed")
	}
	if resp, _ = get("/github/app/created?state=" + state + "&code=good-code"); resp.Header.Get("Location") != "https://github.com/apps/groundcrew-x1/installations/new" {
		t.Fatalf("after Create: %s", resp.Header.Get("Location"))
	}
	f.set(func() { f.installed, f.appRepos = true, []string{"ada/tool"} })
	if resp, _ = get("/github/app/installed?installation_id=501&setup_action=install"); resp.Header.Get("Location") != "/#onboarding/github" {
		t.Fatalf("after Install: %s", resp.Header.Get("Location"))
	}
	if a := m.Code.Accounts(); len(a) != 1 || a[0].App.Installation != 501 || m.Code.Problem() != "" {
		t.Fatalf("accounts %+v", a)
	}
}
