package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The code accounts on the page Sign-ins and keys of the portal. No answer has a token.

// CodeRepoView is a repository of a code account.
type CodeRepoView struct {
	Name string `json:"name"`
	// Push is yes, no, or unknown (GitHub did not answer yet).
	Push string `json:"push"`
	// Selected: the owner selected this account for the repository.
	Selected bool `json:"selected"`
}

// CodeAppView is the GitHub App of a code account.
type CodeAppView struct {
	Name string `json:"name"`
	// Manage is the page of GitHub where the owner selects the repositories.
	Manage string `json:"manage"`
	// Settings is the page of GitHub where the owner deletes the app.
	Settings string `json:"settings"`
}

// CodeAccountView is one code account for the portal.
type CodeAccountView struct {
	ID       string `json:"id"`
	Platform string `json:"platform"`
	Way      string `json:"way"`
	Owner    string `json:"owner"`
	Login    string `json:"login,omitempty"` // the user of the token
	// State is ok, pending (an app with no repositories), checking, ended, or fault.
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// Source is page, file (the token is the file secrets/gh_pat) or agents (the
	// files secrets/gh_pat_<agent>, with the same token).
	Source     string         `json:"source"`
	Agents     []string       `json:"agents,omitempty"`
	Ends       *time.Time     `json:"ends"`
	EndsSoon   bool           `json:"ends_soon"`
	Added      *time.Time     `json:"added"`
	Repos      []CodeRepoView `json:"repos"` // the first ones, 20 at most
	RepoCount  int            `json:"repo_count"`
	MoreRepos  bool           `json:"more_repos"`
	ReposKnown bool           `json:"repos_known"`
	Access     Access         `json:"access"`
	App        *CodeAppView   `json:"app,omitempty"`
}

// CodeAccountsView is the answer of GET /api/code-accounts.
type CodeAccountsView struct {
	Accounts []CodeAccountView `json:"accounts"`
	// Problem tells why the last connection of an app failed.
	Problem string `json:"problem,omitempty"`
}

// Views gives the accounts for the portal. It does not wait for GitHub: it gives the
// last answers, and asks again in the background when they are old.
func (c *CodeAccounts) Views() []CodeAccountView {
	out := []CodeAccountView{}
	for _, a := range c.Accounts() {
		out = append(out, c.view(a))
	}
	return append(out, c.fileViews()...)
}

func (c *CodeAccounts) view(a CodeAccount) CodeAccountView {
	v := CodeAccountView{ID: a.ID, Platform: a.Platform, Way: a.Way, Owner: a.Owner, Source: "page", Repos: []CodeRepoView{}, Access: a.Access}
	v.Access.Scopes = append([]AgentScope{}, a.Access.Scopes...)
	v.Access.Agents = append([]AgentRef{}, a.Access.Agents...)
	if !a.Added.IsZero() {
		v.Added = &a.Added
	}
	if a.App != nil {
		s := c.appPeek(a.ID)
		v.State, v.Detail, v.RepoCount, v.ReposKnown, v.MoreRepos = s.State, s.Detail, s.RepoCount, s.ReposKnown, s.RepoCount > len(s.Repos)
		v.App = &CodeAppView{Name: a.App.Name, Manage: s.Manage, Settings: "https://github.com/settings/apps/" + a.App.Slug}
		if v.App.Manage == "" {
			v.App.Manage = installPage(a.App)
		}
		if a.App.Organization {
			v.App.Settings = "https://github.com/organizations/" + a.Owner + "/settings/apps/" + a.App.Slug
		}
		c.viewRepos(&v, a, a.ID, s.Repos)
		return v
	}
	token, err := c.m.Store.Get(a.secret())
	if err != nil {
		v.State, v.Detail = "fault", "Groundcrew cannot read the token. Give a new token."
		return v
	}
	if a.ID == firstCodeAccount && c.m.Store.FromHand(secretGitHubToken) {
		v.Source = "file"
	}
	c.viewToken(&v, a, token)
	return v
}

// viewToken adds what GitHub told about a token.
func (c *CodeAccounts) viewToken(v *CodeAccountView, a CodeAccount, token string) {
	g := c.m.GitHubUser
	if g == nil {
		v.State = codeOK
		return
	}
	g.Refresh(token)
	r, known := g.Peek(token)
	switch {
	case !known:
		v.State = codeChecking
		return
	case r.Refused:
		v.State, v.Detail = codeEnded, "GitHub refused the token. Give a new token."
		return
	case !r.OK:
		v.State, v.Detail = codeChecking, r.Detail
		return
	}
	v.State, v.Detail = codeOK, r.Detail
	info, _ := g.Info(token)
	if id, ok := g.Identity(token); ok {
		v.Login = id.Name
	}
	if o := c.tokenOwner(token); o != "" {
		v.Owner = o
	}
	v.RepoCount, v.ReposKnown, v.MoreRepos = info.RepoCount, info.ReposKnown, info.MoreRepos || info.RepoCount > len(info.Repos)
	v.Ends = info.Ends
	v.EndsSoon = info.Ends != nil && c.now().Add(ghTokenSoon).After(*info.Ends)
	c.viewRepos(v, a, tokenHash(token), info.Repos)
}

// viewRepos adds the repositories. When the broker does not know if the account can push
// to one of them, it asks GitHub in the background.
func (c *CodeAccounts) viewRepos(v *CodeAccountView, a CodeAccount, keep string, repos []string) {
	ask := false
	for _, r := range repos {
		p, old := c.known(keep, r)
		ask = ask || old
		v.Repos = append(v.Repos, CodeRepoView{Name: r, Push: map[reachLevel]string{reachPush: "yes", reachUnknown: "unknown"}[p],
			Selected: slices.ContainsFunc(a.Repos, func(s string) bool { return strings.EqualFold(s, r) })})
		if p := &v.Repos[len(v.Repos)-1].Push; *p == "" {
			*p = "no"
		}
	}
	busy := "repos|" + v.ID
	c.mu.Lock()
	defer c.mu.Unlock()
	if !ask || v.State != codeOK || c.apps.busy[busy] {
		return
	}
	setIn(&c.apps.busy, busy, true)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*reachTimeout)
		defer cancel()
		if cd, ok := c.candOf(v.ID); ok {
			c.reachAll(ctx, cd, repos)
		}
		// GitHub does not answer: not too many questions.
		time.Sleep(time.Second)
		c.mu.Lock()
		delete(c.apps.busy, busy)
		c.mu.Unlock()
	}()
}

// candOf gives the account id, or the token file with this ID.
func (c *CodeAccounts) candOf(id string) (codeCand, bool) {
	if a, ok := c.account(id); ok {
		cd, err := c.cand(a)
		return cd, err == nil
	}
	for token := range c.agentFiles() {
		if fileAccountID(token) == id {
			return codeCand{keep: tokenHash(token), token: fixedToken(token)}, true
		}
	}
	return codeCand{}, false
}

func fileAccountID(token string) string { return "file-" + tokenHash(token)[:12] }

// agentFiles gives the agents of each per-agent token (disk files and imported
// store entries), grouped by the token.
func (c *CodeAccounts) agentFiles() map[string][]string {
	byAgent := map[string]string{}
	for agent, tok := range c.m.Store.AgentTokens() {
		if t := strings.TrimSpace(tok); t != "" {
			byAgent[agent] = t
		}
	}
	if c.m.cfg.SecretsDir != "" {
		files, _ := filepath.Glob(filepath.Join(c.m.cfg.SecretsDir, "gh_pat_*")) // sorted
		for _, p := range files {
			if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
				continue
			}
			b, err := os.ReadFile(p)
			if t := strings.TrimSpace(string(b)); err == nil && t != "" {
				byAgent[strings.TrimPrefix(filepath.Base(p), "gh_pat_")] = t
			}
		}
	}
	agents := make([]string, 0, len(byAgent))
	for a := range byAgent {
		agents = append(agents, a)
	}
	slices.Sort(agents)
	out := map[string][]string{}
	for _, a := range agents {
		out[byAgent[a]] = append(out[byAgent[a]], a)
	}
	return out
}

// fileViews gives one account for each token of the token files.
func (c *CodeAccounts) fileViews() (out []CodeAccountView) {
	for token, agents := range c.agentFiles() {
		v := CodeAccountView{ID: fileAccountID(token), Platform: platformGitHub, Way: wayToken, Source: "agents", Agents: agents,
			Repos: []CodeRepoView{}, Access: Access{Scopes: []AgentScope{}, Agents: []AgentRef{}}}
		c.viewToken(&v, CodeAccount{}, token)
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b CodeAccountView) int { return strings.Compare(a.Agents[0], b.Agents[0]) })
	return out
}

// CheckAgain asks GitHub now about the account and its repositories.
func (c *CodeAccounts) CheckAgain(ctx context.Context, id string) (CodeAccountView, error) {
	find := func() (CodeAccountView, bool) {
		for _, v := range c.Views() {
			if v.ID == id {
				return v, true
			}
		}
		return CodeAccountView{}, false
	}
	cd, ok := c.candOf(id)
	if !ok {
		v, there := find() // its token cannot be read
		if !there {
			return v, errNone
		}
		return v, nil
	}
	var repos []string
	if cd.acct.App != nil {
		repos = c.appView(ctx, id, true).Repos
	} else {
		token, _ := cd.token(ctx, "", false)
		_ = c.m.GitHubUser.Check(ctx, token)
		info, _ := c.m.GitHubUser.Info(token)
		repos = info.Repos
	}
	c.mu.Lock()
	for _, r := range repos {
		delete(c.reach, reachKey(cd.keep, r))
	}
	c.mu.Unlock()
	if cd, ok = c.candOf(id); ok {
		c.reachAll(ctx, cd, repos)
	}
	c.settleNeeds(ctx)
	v, ok := find()
	if !ok {
		return v, errNone
	}
	return v, nil
}

// browserAddress gives the address of the portal in the browser of the owner. GitHub
// sends the browser back there. Without it, it is page (GC_PAGE_URL).
func browserAddress(r *http.Request, page string) string {
	u, err := url.Parse(r.Header.Get("Origin"))
	if err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.Host == r.Host {
		return u.Scheme + "://" + u.Host
	}
	return strings.TrimRight(page, "/")
}

// routes adds the API of the code accounts to the page mux.
func (c *CodeAccounts) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc, page string) {
	read := func(w http.ResponseWriter, r *http.Request, in any) bool {
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(in)
		if err != nil && !errors.Is(err, io.EOF) {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return false
		}
		return true
	}
	fail := func(w http.ResponseWriter, r *http.Request, err error) {
		var (
			bad    errBadInput
			cannot *CannotPush
		)
		switch {
		case errors.As(err, &cannot):
			adminReply(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error(), "code": "cannot_push", "repo": cannot.Repo})
		case errors.As(err, &bad):
			adminFail(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, errNone):
			adminFail(w, http.StatusNotFound, "This account is not here now.")
		case errors.Is(err, errOldList):
			adminFail(w, http.StatusConflict, err.Error())
		default:
			log.Printf("code accounts: %s: %v", r.URL.Path, err)
			adminFail(w, http.StatusInternalServerError, err.Error())
		}
	}
	done := func(w http.ResponseWriter, r *http.Request, err error) {
		if err != nil {
			fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	mux.HandleFunc("GET /api/code-accounts", auth(func(w http.ResponseWriter, _ *http.Request) {
		adminReply(w, http.StatusOK, CodeAccountsView{Accounts: c.Views(), Problem: c.Problem()})
	}))
	// A token that the owner gives. No answer and no log line has it.
	type tokenIn struct {
		Token    string  `json:"token"`
		ReadOnly bool    `json:"read_only"`
		Access   *Access `json:"access"`
	}
	mux.HandleFunc("POST /api/code-accounts/token", auth(func(w http.ResponseWriter, r *http.Request) {
		var in tokenIn
		if !read(w, r, &in) {
			return
		}
		// The first account is for all. For each other one, the owner selects.
		who := c.FirstAccess()
		if in.Access != nil {
			who = *in.Access
		}
		id, err := c.Connect(r.Context(), in.Token, who, in.ReadOnly)
		if err != nil {
			fail(w, r, err)
			return
		}
		adminReply(w, http.StatusCreated, map[string]string{"id": id})
	}))
	mux.HandleFunc("POST /api/code-accounts/app", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Org  string `json:"org"`
			From string `json:"from"`
		}
		if !read(w, r, &in) {
			return
		}
		if in.From != "" && in.From != "onboarding" {
			adminFail(w, http.StatusBadRequest, `"from" can only be "onboarding"`)
			return
		}
		state, err := c.StartApp(strings.TrimSpace(in.Org), browserAddress(r, page), in.From)
		if err != nil {
			fail(w, r, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]string{"url": "/github/app/new?state=" + state})
	}))
	mux.HandleFunc("POST /api/code-accounts/{id}/token", auth(func(w http.ResponseWriter, r *http.Request) {
		var in tokenIn
		if read(w, r, &in) {
			done(w, r, c.Replace(r.Context(), r.PathValue("id"), in.Token, in.ReadOnly))
		}
	}))
	mux.HandleFunc("POST /api/code-accounts/{id}/access", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Access
			Was *Access `json:"was"`
		}
		if read(w, r, &in) {
			done(w, r, c.SetAccess(r.PathValue("id"), in.Access, in.Was))
		}
	}))
	mux.HandleFunc("POST /api/code-accounts/{id}/repo", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Repo string `json:"repo"`
			On   bool   `json:"on"`
		}
		if read(w, r, &in) {
			done(w, r, c.Select(r.PathValue("id"), in.Repo, in.On))
		}
	}))
	mux.HandleFunc("POST /api/code-accounts/{id}/check", auth(func(w http.ResponseWriter, r *http.Request) {
		v, err := c.CheckAgain(r.Context(), r.PathValue("id"))
		if err != nil {
			fail(w, r, err)
			return
		}
		adminReply(w, http.StatusOK, v)
	}))
	mux.HandleFunc("DELETE /api/code-accounts/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		done(w, r, c.Remove(r.PathValue("id")))
	}))
	mux.HandleFunc("POST /api/code-accounts/needs/{need}/hide", auth(func(w http.ResponseWriter, r *http.Request) {
		done(w, r, c.HideNeed(r.PathValue("need")))
	}))
	c.pageRoutes(mux)
}
