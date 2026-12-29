package broker

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// A code account with a GitHub App. The owner makes the app in their own GitHub
// account from a form that Groundcrew fills in (the "app manifest" of GitHub), and
// selects the repositories there. GitHub gives the key of the app one time, to the
// broker. With the key the broker gets a token for one hour. The app is private: GitHub
// lets only the account that has it install it, so each account has an app of its own.

const (
	appStartKeep = time.Hour // as long as the code of GitHub is good
	appSeenKeep  = 10 * time.Minute
	appSeenShort = 30 * time.Second // for "not finished" and "GitHub did not answer"
	appTokenEnd  = 5 * time.Minute  // a token that ends sooner is not given
	productURL   = "https://github.com/can-can/groundcrew"

	codeOK       = "ok"
	codePending  = "pending"  // the app is at GitHub, with no repositories
	codeEnded    = "ended"    // GitHub refuses the account
	codeChecking = "checking" // no answer of GitHub yet
)

// GitHubApp is what the broker keeps about an app. The key is in the secret store.
type GitHubApp struct {
	ID           int64  `json:"id"`
	Slug         string `json:"slug"`
	Name         string `json:"name"`
	OwnerID      int64  `json:"owner_id"`
	Organization bool   `json:"organization,omitempty"`
	// Installation is 0 until the owner selects the repositories.
	Installation int64       `json:"installation,omitempty"`
	Author       gitIdentity `json:"author"` // of the commits of the agents
}

// errAppGone: GitHub does not know the app, or the owner took its repositories away.
var errAppGone = errors.New("the GitHub App is not installed")

type appStart struct {
	org, base, from, name string
	at                    time.Time
	used                  bool
	id                    string // of the account that came from it
}

type appToken struct {
	token string
	ends  time.Time
}

// appSeen is what GitHub told about an app the last time.
type appSeen struct {
	State, Detail string
	Repos         []string // the first names, ghReposShown at most
	RepoCount     int
	ReposKnown    bool
	Manage        string // the page of GitHub where the owner selects the repositories
	At            time.Time
	until         time.Time
}

// appState is the part of CodeAccounts in memory for the apps. CodeAccounts.mu keeps it.
type appState struct {
	starts  map[string]appStart // by state
	tokens  map[string]appToken // by account ID, "|" and repository
	seen    map[string]appSeen  // by account ID
	from    map[string]string   // by account ID: the page that started the connection
	busy    map[string]bool     // by account ID: a look at GitHub runs
	problem string              // why the last connection failed
}

func (s *appState) forget(id string) {
	for k := range s.tokens {
		if strings.HasPrefix(k, id+"|") {
			delete(s.tokens, k)
		}
	}
	delete(s.seen, id)
}

// unstart forgets the start of an account.
func (s *appState) unstart(id string) {
	for k, v := range s.starts {
		if v.id == id {
			delete(s.starts, k)
		}
	}
}

func setIn[K comparable, V any](m *map[K]V, k K, v V) {
	if *m == nil {
		*m = map[K]V{}
	}
	(*m)[k] = v
}

// githubLogin is the form of the name of a user or an organization.
var githubLogin = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)

// StartApp starts the connection of an app for the organization org ("": the owner
// themself). base is the address of the portal in the browser. from is "onboarding" or
// "". The answer is the state value: the proof that the return from GitHub is of this
// start.
func (c *CodeAccounts) StartApp(org, base, from string) (state string, err error) {
	if org != "" && !githubLogin.MatchString(org) {
		return "", errBadInput("This is not the name of an organization at GitHub.")
	}
	if u, err := url.Parse(base); err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", errors.New("the address of the portal is not known")
	}
	state = randomID()
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, s := range c.apps.starts {
		if c.now().Sub(s.at) > appStartKeep || len(c.apps.starts) >= 20 {
			delete(c.apps.starts, k)
		}
	}
	setIn(&c.apps.starts, state, appStart{org: org, base: strings.TrimRight(base, "/"), from: from, name: "Groundcrew " + randomID()[:6], at: c.now()})
	c.apps.problem = ""
	return state, nil
}

// AppForm gives the form for GitHub: its address and the manifest of the app.
func (c *CodeAccounts) AppForm(state string) (action, manifest string, ok bool) {
	c.mu.Lock()
	s, ok := c.apps.starts[state]
	c.mu.Unlock()
	if !ok || c.now().Sub(s.at) > appStartKeep {
		return "", "", false
	}
	b, err := json.Marshal(map[string]any{
		"name":   s.name,
		"url":    productURL,
		"public": false,
		// GitHub needs an address here. Groundcrew uses no web hook.
		"hook_attributes": map[string]any{"url": productURL, "active": false},
		"redirect_url":    s.base + "/github/app/created",
		"setup_url":       s.base + "/github/app/installed",
		"setup_on_update": true,
		"default_events":  []string{},
		"default_permissions": map[string]string{
			"contents": "write", "pull_requests": "write",
			"actions": "read", "checks": "read", "statuses": "read", "metadata": "read",
		},
	})
	if err != nil {
		return "", "", false
	}
	path := "/settings/apps/new"
	if s.org != "" {
		path = "/organizations/" + s.org + path
	}
	return "https://github.com" + path + "?state=" + url.QueryEscape(state), string(b), true
}

// FinishApp gets the key of the app that GitHub made, and saves the account. next is
// the page of GitHub where the owner selects the repositories.
func (c *CodeAccounts) FinishApp(ctx context.Context, state, code string) (id, next string, err error) {
	c.mu.Lock()
	s, ok := c.apps.starts[state]
	if ok && !s.used {
		s.used = true
		c.apps.starts[state] = s
		s.used = false
	}
	c.mu.Unlock()
	if s.id != "" {
		// "Back" in the browser: the account is there.
		if a, there := c.account(s.id); there {
			return s.id, installPage(a.App), nil
		}
	}
	if !ok || s.used || c.now().Sub(s.at) > appStartKeep {
		return "", "", errBadInput("This connection is too old, or it is not from this Groundcrew. Start again.")
	}
	if code == "" || len(code) > 200 {
		return "", "", errBadInput("GitHub did not make the app. Start again.")
	}
	var out struct {
		ID    int64  `json:"id"`
		Slug  string `json:"slug"`
		Name  string `json:"name"`
		PEM   string `json:"pem"`
		Owner struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
			Type  string `json:"type"`
		} `json:"owner"`
	}
	status, err := c.call(ctx, http.MethodPost, "/app-manifests/"+url.PathEscape(code)+"/conversions", "", nil, &out)
	if err != nil {
		return "", "", err
	}
	if status != http.StatusCreated && status != http.StatusOK {
		return "", "", fmt.Errorf("GitHub did not give the key of the app (HTTP %d). Start again", status)
	}
	if _, err := appKey(out.PEM); err != nil || out.ID <= 0 || !githubLogin.MatchString(out.Slug) && !appSlug.MatchString(out.Slug) || !githubLogin.MatchString(out.Owner.Login) {
		return "", "", errors.New("the answer of GitHub about the app is not complete")
	}
	app := &GitHubApp{ID: out.ID, Slug: out.Slug, Name: safetext.Cut(out.Name, 60), OwnerID: out.Owner.ID, Organization: out.Owner.Type == "Organization"}
	if !app.Organization {
		app.Author = noReply(out.Owner.Login, out.Owner.ID)
	}
	a := CodeAccount{ID: newCodeID(), Platform: platformGitHub, Way: wayApp, Owner: out.Owner.Login, App: app,
		// The first account is for all. For each other one, the owner selects.
		Access: c.FirstAccess(), Added: c.now().UTC()}
	if err := c.add(a, out.PEM); err != nil {
		return "", "", err
	}
	c.mu.Lock()
	s.used, s.id = true, a.ID
	c.apps.starts[state] = s
	setIn(&c.apps.from, a.ID, s.from)
	c.mu.Unlock()
	log.Printf("code accounts: the owner made the GitHub App %s for %s (%s)", app.Slug, a.Owner, a.ID)
	return a.ID, installPage(app), nil
}

var appSlug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)

func installPage(app *GitHubApp) string {
	return "https://github.com/apps/" + app.Slug + "/installations/new"
}

func noReply(login string, id int64) gitIdentity {
	return gitIdentity{Name: login, Email: strconv.FormatInt(id, 10) + "+" + login + "@users.noreply.github.com"}
}

// Installed looks at the apps after the owner selected repositories at GitHub.
// installation is the number that GitHub gave. It gives the ID of the account.
func (c *CodeAccounts) Installed(ctx context.Context, installation int64) (id string) {
	// An app that a person installed again has a new number, so all are looked at when
	// no app has it.
	list := slices.DeleteFunc(c.Accounts(), func(a CodeAccount) bool { return a.App == nil })
	if i := slices.IndexFunc(list, func(a CodeAccount) bool { return a.App.Installation == installation }); i >= 0 {
		list = list[i : i+1]
	}
	for _, a := range list {
		c.mu.Lock()
		recent := c.now().Sub(c.apps.seen[a.ID].At) < 2*time.Second
		c.mu.Unlock()
		if !recent {
			c.appView(ctx, a.ID, true)
		}
		if b, _ := c.account(a.ID); id == "" || b.App != nil && b.App.Installation == installation {
			id = a.ID
		}
	}
	if id != "" {
		c.lookAgain(ctx)
	}
	return id
}

// call sends one request to the API of GitHub, with auth as the bearer ("": none). The
// answer goes to out when the status is good. The error is for no answer.
func (c *CodeAccounts) call(ctx context.Context, method, path, auth string, in, out any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, reachTimeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	rq, err := http.NewRequestWithContext(ctx, method, cmp.Or(strings.TrimRight(c.API, "/"), "https://api.github.com")+path, body)
	if err != nil {
		return 0, err
	}
	rq.Header.Set("Accept", "application/vnd.github+json")
	rq.Header.Set("User-Agent", "groundcrew")
	if auth != "" {
		rq.Header.Set("Authorization", "Bearer "+auth)
	}
	resp, err := c.client().Do(rq)
	if err != nil {
		return 0, fmt.Errorf("GitHub did not answer: %s", safetext.Cause(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 && out != nil {
		if json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out) != nil {
			return 0, errors.New("the answer of GitHub cannot be read")
		}
	}
	return resp.StatusCode, nil
}

// appKey reads the key of an app. No error text has a part of the key.
func appKey(text string) (*rsa.PrivateKey, error) {
	b, _ := pem.Decode([]byte(text))
	if b == nil {
		return nil, errors.New("the key of the app cannot be read")
	}
	if k, err := x509.ParsePKCS1PrivateKey(b.Bytes); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS8PrivateKey(b.Bytes); err == nil {
		if r, ok := k.(*rsa.PrivateKey); ok {
			return r, nil
		}
	}
	return nil, errors.New("the key of the app cannot be read")
}

// appSign gives the JWT with which the broker is the app a at GitHub, for some minutes.
func (c *CodeAccounts) appSign(a CodeAccount) (string, error) {
	text, err := c.m.Store.Get(a.secret())
	if err != nil {
		return "", fmt.Errorf("the key of the app: %w", err)
	}
	k, err := appKey(text)
	if err != nil {
		return "", err
	}
	now := c.now()
	claims, err := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(8 * time.Minute).Unix(), "iss": strconv.FormatInt(a.App.ID, 10)})
	if err != nil {
		return "", err
	}
	e := base64.RawURLEncoding
	head := e.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + e.EncodeToString(claims)
	sum := sha256.Sum256([]byte(head))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, sum[:])
	if err != nil {
		return "", errors.New("the key of the app cannot sign")
	}
	return head + "." + e.EncodeToString(sig), nil
}

// appToken gives a token of the app. With repo, it is only for this repository. fresh:
// it is a new one, that lives one hour. The error is errAppGone when GitHub gives none.
func (c *CodeAccounts) appToken(ctx context.Context, a CodeAccount, repo string, fresh bool) (string, error) {
	in := map[string]any{}
	if owner, name, ok := strings.Cut(repo, "/"); ok {
		// GitHub gets only the name, so the owner must be the one of the app.
		if !strings.EqualFold(owner, a.Owner) {
			return "", fmt.Errorf("the GitHub App of %s does not have the repository %s", a.Owner, repo)
		}
		in["repositories"] = []string{name}
	}
	id := fmt.Sprintf("%s|%d|%s", a.ID, a.App.Installation, strings.ToLower(repo))
	c.mu.Lock()
	t, ok := c.apps.tokens[id]
	c.mu.Unlock()
	if ok && !fresh && c.now().Add(appTokenEnd).Before(t.ends) {
		return t.token, nil
	}
	sign, err := c.appSign(a)
	if err != nil {
		return "", err
	}
	var out struct {
		Token string    `json:"token"`
		Ends  time.Time `json:"expires_at"`
	}
	status, err := c.call(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", a.App.Installation), sign, in, &out)
	switch {
	case err != nil:
		return "", err
	case status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound:
		return "", errAppGone
	case status == http.StatusUnprocessableEntity && repo != "":
		return "", fmt.Errorf("the GitHub App of %s does not have the repository %s", a.Owner, repo)
	case status/100 != 2 || out.Token == "":
		return "", fmt.Errorf("GitHub gave no token for the app (HTTP %d)", status)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, t := range c.apps.tokens {
		if !c.now().Before(t.ends) {
			delete(c.apps.tokens, k)
		}
	}
	setIn(&c.apps.tokens, id, appToken{out.Token, out.Ends})
	return out.Token, nil
}

// deadToken looks at the app of the account id again after GitHub refused its token, at
// most each 30 seconds.
func (c *CodeAccounts) deadToken(id string) {
	a, ok := c.account(id)
	if !ok || a.App == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.apps.seen[id]; ok && c.now().Sub(s.At) < appSeenShort {
		return
	}
	for k := range c.apps.tokens {
		if strings.HasPrefix(k, id+"|") {
			delete(c.apps.tokens, k)
		}
	}
	c.lookInBackground(id)
}

// lookInBackground asks GitHub about the app. c.mu is held.
func (c *CodeAccounts) lookInBackground(id string) {
	if c.apps.busy[id] {
		return
	}
	setIn(&c.apps.busy, id, true)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*reachTimeout)
		defer cancel()
		c.appView(ctx, id, true)
		c.mu.Lock()
		delete(c.apps.busy, id)
		c.mu.Unlock()
	}()
}

// appView gives what GitHub tells about the app of the account id. It asks GitHub when
// the last answer is old, or with now.
func (c *CodeAccounts) appView(ctx context.Context, id string, now bool) appSeen {
	c.mu.Lock()
	old, had := c.apps.seen[id]
	c.mu.Unlock()
	if had && !now && c.now().Before(old.until) {
		return old
	}
	a, ok := c.account(id)
	if !ok || a.App == nil {
		return appSeen{State: codeEnded}
	}
	s := c.lookAtApp(ctx, a)
	s.At, s.until = c.now().UTC(), c.now().Add(appSeenKeep)
	if s.State == "" { // GitHub did not answer: the state stays
		detail := s.Detail
		s = old
		if !had {
			s.State = codeChecking
			if a.App.Installation == 0 {
				s.State = codePending
			}
		}
		s.Detail, s.At, s.until = detail, c.now().UTC(), c.now().Add(appSeenShort)
	}
	c.mu.Lock()
	if s.State == codeEnded {
		c.apps.forget(id)
		for k := range c.reach {
			if strings.HasPrefix(k, reachKey(id, "")) {
				delete(c.reach, k)
			}
		}
	}
	if s.State == codePending {
		s.until = c.now().Add(appSeenShort)
	}
	setIn(&c.apps.seen, id, s)
	c.mu.Unlock()
	return s
}

// appPeek gives the last answer of GitHub about the app, and asks again in the
// background when it is old.
func (c *CodeAccounts) appPeek(id string) appSeen {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.apps.seen[id]
	if !ok || !c.now().Before(s.until) {
		c.lookInBackground(id)
	}
	if !ok {
		s.State = codeChecking
	}
	return s
}

// appInstallation is an account at GitHub that gave repositories to an app.
type appInstallation struct {
	ID        int64      `json:"id"`
	Page      string     `json:"html_url"`
	Suspended *time.Time `json:"suspended_at"`
	Account   struct {
		ID int64 `json:"id"`
	} `json:"account"`
}

// lookAtApp asks GitHub about the app. State is empty when GitHub does not tell it.
func (c *CodeAccounts) lookAtApp(ctx context.Context, a CodeAccount) appSeen {
	sign, err := c.appSign(a)
	if err != nil {
		return appSeen{State: codeEnded, Detail: "Groundcrew cannot read the key of the app. Remove the account and connect it again."}
	}
	var list []appInstallation
	status, err := c.call(ctx, http.MethodGet, "/app/installations?per_page=100", sign, nil, &list)
	switch {
	case err != nil:
		return appSeen{Detail: err.Error()}
	case status == http.StatusUnauthorized || status == http.StatusNotFound:
		return appSeen{State: codeEnded, Detail: "GitHub does not know the app " + a.App.Name + ". Remove this account and connect it again."}
	case status != http.StatusOK:
		return appSeen{Detail: fmt.Sprintf("GitHub answered HTTP %d", status)}
	}
	if len(list) == 0 {
		if a.App.Installation == 0 {
			return appSeen{State: codePending, Manage: installPage(a.App)}
		}
		return appSeen{State: codeEnded, Manage: installPage(a.App), Detail: "The app has no repositories at GitHub now. Select them again."}
	}
	at := max(0, slices.IndexFunc(list, func(i appInstallation) bool { return i.Account.ID == a.App.OwnerID }))
	in := list[at]
	s := appSeen{State: codeOK, Manage: installPage(a.App)}
	if strings.HasPrefix(in.Page, "https://github.com/") {
		s.Manage = in.Page
	}
	if in.Suspended != nil {
		s.State, s.Detail = codeEnded, "The app is suspended at GitHub."
		return s
	}
	app := *a.App // the agents read the other one now
	app.Installation = in.ID
	a.App = &app
	token, err := c.appToken(ctx, a, "", false)
	if err != nil {
		if errors.Is(err, errAppGone) {
			s.State, s.Detail = codeEnded, "GitHub gives no token for the app."
			return s
		}
		return appSeen{Detail: err.Error()}
	}
	author := a.App.Author
	if author.Name == "" {
		var bot ghUser
		login := a.App.Slug + "[bot]"
		if status, err := c.call(ctx, http.MethodGet, "/users/"+url.PathEscape(login), token, nil, &bot); err == nil && status == http.StatusOK && bot.ID > 0 {
			author = noReply(login, bot.ID)
		}
	}
	if err := c.change(a.ID, func(l []CodeAccount, i int) error {
		app := *l[i].App
		app.Installation, app.Author = in.ID, author
		l[i].App = &app
		return nil
	}); err != nil {
		return appSeen{Detail: err.Error()}
	}
	var repos struct {
		Count int `json:"total_count"`
		List  []struct {
			Name string `json:"full_name"`
		} `json:"repositories"`
	}
	if status, err := c.call(ctx, http.MethodGet, "/installation/repositories?per_page=100", token, nil, &repos); err == nil && status == http.StatusOK {
		s.ReposKnown, s.RepoCount = true, repos.Count
		for _, r := range repos.List {
			if len(s.Repos) < ghReposShown && ghRepoName.MatchString(r.Name) {
				s.Repos = append(s.Repos, r.Name)
			}
		}
	}
	return s
}

// Problem tells why the last connection of an app failed ("": it did not).
func (c *CodeAccounts) Problem() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.apps.problem
}

func (c *CodeAccounts) setProblem(text string) {
	c.mu.Lock()
	c.apps.problem = text
	c.mu.Unlock()
}

// appSend sends the form of appPage. The policy of the page has its hash, so no other
// script runs there.
const appSend = "document.forms[0].submit()"

var appPagePolicy = func() string {
	sum := sha256.Sum256([]byte(appSend))
	return "default-src 'none'; script-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; base-uri 'none'; form-action https://github.com; frame-ancestors 'none'"
}()

// pageRoutes adds the pages for the browser on its way to GitHub and back. They have no
// owner check: the browser does not send the session cookie on the way back from another
// site. The state value of the start is the proof, and it is good one time.
func (c *CodeAccounts) pageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /github/app/new", func(w http.ResponseWriter, r *http.Request) {
		action, manifest, ok := c.AppForm(r.URL.Query().Get("state"))
		if !ok {
			http.Redirect(w, r, "/#access", http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Security-Policy", appPagePolicy)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!DOCTYPE html><html lang="en"><meta charset="utf-8"><title>GitHub</title><form method="post" action="`+html.EscapeString(action)+
			`"><input type="hidden" name="manifest" value="`+html.EscapeString(manifest)+`"><button>Continue on GitHub</button></form><script>`+appSend+`</script></html>`)
	})
	mux.HandleFunc("GET /github/app/created", func(w http.ResponseWriter, r *http.Request) {
		_, next, err := c.FinishApp(r.Context(), r.URL.Query().Get("state"), r.URL.Query().Get("code"))
		if err != nil {
			log.Printf("code accounts: the connection of a GitHub App failed: %v", err)
			next = "/#access"
			c.setProblem(err.Error())
		} else {
			c.setProblem("")
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
	})
	mux.HandleFunc("GET /github/app/installed", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.ParseInt(r.URL.Query().Get("installation_id"), 10, 64)
		id := c.Installed(r.Context(), n)
		c.mu.Lock()
		from := c.apps.from[id]
		c.mu.Unlock()
		next := "/#access"
		switch {
		case from == "onboarding":
			next = "/#onboarding/github"
		case id != "":
			next += "/" + id
		}
		http.Redirect(w, r, next, http.StatusSeeOther)
	})
}
