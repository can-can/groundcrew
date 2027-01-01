package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// The code accounts: the accounts of code platforms that the owner connected. An
// agent clones, pushes and opens pull requests with them. For each request the
// broker selects the account that can push to the repository, so an agent does not
// know how many accounts there are.

const (
	// firstCodeAccount is the ID of the account whose token is the secret
	// secretGitHubToken. An older version of the broker knows only this one.
	firstCodeAccount = "github"
	platformGitHub   = "github"

	wayToken = "token"
	wayApp   = "app" // a GitHub App of the owner, see githubapp.go

	reachKeep     = 10 * time.Minute
	reachTimeout  = 10 * time.Second
	reachMax      = 2000 // answers that are kept
	codeNeedsMax  = 20
	codeNeedKeep  = 7 * 24 * time.Hour
	needsCheck    = time.Minute
	tryReposMax   = ghReposShown // repositories that the check of a new token asks for
	codeAccessMsg = "Groundcrew: the code account of this agent cannot push to %s. Push one more time: Groundcrew looks for a different account now. If this fails too, the owner can connect an account in the portal, on the page Sign-ins and keys.\n"
	codeGoneMsg   = "Groundcrew: the code account for %s does not work now. The owner can see the cause in the portal, on the page Sign-ins and keys.\n"
)

// CodeAccount is one account. It has no token: the token, or the key of the app, is
// in the secret store.
type CodeAccount struct {
	ID       string `json:"id"`
	Platform string `json:"platform"`
	Way      string `json:"way"`
	// Owner is the user or the organization whose repositories the account
	// reaches. For a token it is what GitHub told at the connection.
	Owner  string     `json:"owner"`
	App    *GitHubApp `json:"app,omitempty"`
	Access Access     `json:"access"`
	// Repos are the repositories for which the owner selected this account.
	Repos []string  `json:"repos,omitempty"`
	Added time.Time `json:"added"`

	// AsBefore: the owner did not select who can use the token of before the code
	// accounts. An agent with a token file of its own does not get it.
	AsBefore bool `json:"as_before,omitempty"`
}

func (a CodeAccount) secret() string {
	if a.ID == firstCodeAccount {
		return secretGitHubToken
	}
	return "code-" + a.ID
}

// CodeNeed is a repository to which an agent could not push.
type CodeNeed struct {
	ID    string    `json:"id"`
	Repo  string    `json:"repo"`
	Owner string    `json:"owner"` // of the repository
	Agent string    `json:"agent"`
	At    time.Time `json:"at"`
	// Account can push there, but the agent cannot use it. The owner can permit it.
	Account string `json:"account,omitempty"`

	key  key.Key
	name string // of the agent
}

// CannotPush is the error for a token that reads repositories but cannot push.
type CannotPush struct{ Repo string }

func (e *CannotPush) Error() string {
	return "This token can read " + e.Repo + ", but it cannot push to it."
}

// CodeAccounts has the code accounts of the installation.
type CodeAccounts struct {
	File string // the state file; "": only in memory
	Git  string // default https://github.com
	API  string // default https://api.github.com
	HTTP *http.Client
	Now  func() time.Time

	m *Manager // for the secret store and the token files, which can change

	mu     sync.Mutex
	loaded bool
	// closed: the state file cannot be read, so the broker does not know what
	// the owner closed.
	closed bool
	list   []CodeAccount
	reach  map[string]reachResult
	needs  []CodeNeed
	// settled is the time of the last settleNeeds. A change of the accounts makes it zero.
	settled  time.Time
	settling bool
	apps     appState
}

func (c *CodeAccounts) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *CodeAccounts) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: reachTimeout}
}

// load reads the state file one time. c.mu is held.
func (c *CodeAccounts) load() {
	if c.loaded {
		return
	}
	c.loaded = true
	if c.File == "" {
		return
	}
	b, err := os.ReadFile(c.File)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var st struct {
		Accounts []CodeAccount `json:"accounts"`
	}
	if err == nil {
		err = json.Unmarshal(b, &st)
	}
	if err != nil {
		log.Printf("code accounts: the file %s is not readable, and its copy is %s.bad; only an agent with a token file has an account until the owner selects the agents again: %v", c.File, c.File, err)
		c.closed = true
		_ = os.Remove(c.File + ".bad")
		if err := os.Link(c.File, c.File+".bad"); err != nil {
			log.Printf("code accounts: %v", err)
		}
		return
	}
	c.list = st.Accounts
}

// save writes list as the new list. c.mu is held.
func (c *CodeAccounts) save(list []CodeAccount) error {
	if c.File != "" {
		b, err := json.MarshalIndent(map[string]any{"accounts": list}, "", " ")
		if err == nil {
			err = filestore.Write(c.File, b)
		}
		if err != nil {
			return fmt.Errorf("the broker cannot save the accounts: %w", err)
		}
	}
	c.list, c.settled = list, time.Time{}
	return nil
}

// Accounts gives the accounts, the earliest first.
func (c *CodeAccounts) Accounts() []CodeAccount {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.accounts()
}

// accounts is Accounts. c.mu is held.
func (c *CodeAccounts) accounts() []CodeAccount {
	c.load()
	list := slices.Clone(c.list)
	i := slices.IndexFunc(list, func(a CodeAccount) bool { return a.ID == firstCodeAccount })
	// A token that cannot be read is there also.
	_, err := c.m.Store.Get(secretGitHubToken)
	there := !errors.Is(err, os.ErrNotExist)
	switch {
	case there && i < 0:
		a := CodeAccount{ID: firstCodeAccount, Platform: platformGitHub, Way: wayToken, Access: Access{All: !c.closed}, AsBefore: true}
		if at, ok := c.m.Store.Time(secretGitHubToken); ok {
			a.Added = at
		}
		list = slices.Insert(list, 0, a)
	case !there && i >= 0:
		list = slices.Delete(list, i, i+1)
	}
	return list
}

// change changes the account id with f and saves it. For the token of before the
// code accounts, it makes the entry.
func (c *CodeAccounts) change(id string, f func(list []CodeAccount, i int) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.accounts()
	i := slices.IndexFunc(list, func(a CodeAccount) bool { return a.ID == id })
	if i < 0 {
		return errNone
	}
	for j := range list {
		list[j].Repos = slices.Clone(list[j].Repos)
	}
	if err := f(list, i); err != nil {
		return err
	}
	return c.save(c.saved(list))
}

// saved gives the accounts for the state file. The token of before the code accounts
// has no entry while there is nothing to keep about it. After a fault of the file it has one:
// else the next start gives it to all agents again. c.mu is held.
func (c *CodeAccounts) saved(list []CodeAccount) []CodeAccount {
	return slices.DeleteFunc(list, func(a CodeAccount) bool { return a.AsBefore && a.Owner == "" && len(a.Repos) == 0 && !c.closed })
}

// add saves a new account and its secret. The account is first: a secret with no account
// is the token of before the code accounts, which is for all agents.
func (c *CodeAccounts) add(a CodeAccount, secret string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.saved(c.accounts())
	list := slices.DeleteFunc(slices.Clone(old), func(o CodeAccount) bool { return o.ID == a.ID })
	at := len(list)
	if a.ID == firstCodeAccount {
		at = 0
	}
	if err := c.save(slices.Insert(list, at, a)); err != nil {
		return err
	}
	if err := c.m.Store.Set(a.secret(), secret); err != nil {
		_ = c.save(old)
		return err
	}
	return nil
}

// FirstAccess tells who can use a new account when the owner does not say it: all agents
// when no other account can work, else nobody. An app with no repositories does not count.
func (c *CodeAccounts) FirstAccess() Access {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, there := firstThatWorks(c.accounts())
	return Access{All: !there && !c.closed}
}

func firstThatWorks(list []CodeAccount) (CodeAccount, bool) {
	i := slices.IndexFunc(list, func(a CodeAccount) bool { return a.App == nil || a.App.Installation != 0 })
	if i < 0 {
		return CodeAccount{}, false
	}
	return list[i], true
}

// SetFirst saves the token of the onboarding. It replaces the first token. When there is
// none, the agents that can use it are those of the first other account.
func (c *CodeAccounts) SetFirst(token string) error {
	who := c.FirstAccess()
	list := c.Accounts()
	defer c.Forget()
	if slices.ContainsFunc(list, func(a CodeAccount) bool { return a.ID == firstCodeAccount }) {
		return c.m.Store.Set(secretGitHubToken, token)
	}
	if a, ok := firstThatWorks(list); ok {
		who = a.Access
	}
	return c.add(CodeAccount{ID: firstCodeAccount, Platform: platformGitHub, Way: wayToken, Owner: c.tokenOwner(token), Access: who, Added: c.now().UTC()}, token)
}

// SetAccess saves who can use the account. was is the list that the owner saw (nil:
// not known), see ConnectorAdmin.SetAccess.
func (c *CodeAccounts) SetAccess(id string, a Access, was *Access) error {
	a, err := a.check()
	if err != nil {
		return errBadInput(err.Error())
	}
	return c.change(id, func(list []CodeAccount, i int) error {
		if was != nil {
			now, _ := list[i].Access.check()
			if seen, err := was.check(); err != nil {
				return errBadInput(err.Error())
			} else if !now.equal(seen) {
				return errOldList
			}
		}
		list[i].Access, list[i].AsBefore = a, false
		log.Printf("code accounts: the owner set who can use %s: all %t, %d workspaces, %d agents", id, a.All, len(a.Scopes), len(a.Agents))
		return nil
	})
}

// Select makes id the account for repo, or (on false) lets the broker select again.
func (c *CodeAccounts) Select(id, repo string, on bool) error {
	if !ghRepoName.MatchString(repo) {
		return errBadInput("the name of a repository is owner/name")
	}
	return c.change(id, func(list []CodeAccount, i int) error {
		for j := range list {
			list[j].Repos = slices.DeleteFunc(list[j].Repos, func(r string) bool { return strings.EqualFold(r, repo) })
		}
		if on {
			list[i].Repos = append(list[i].Repos, repo)
		}
		return nil
	})
}

// newCodeID gives the ID of a new account.
func newCodeID() string { return randomID()[:12] }

// Connect checks a token with GitHub and saves it as a new account. With readOnly,
// it also saves a token that cannot push. No error text has the token.
func (c *CodeAccounts) Connect(ctx context.Context, token string, who Access, readOnly bool) (id string, err error) {
	who, err = who.check()
	if err != nil {
		return "", errBadInput(err.Error())
	}
	token, owner, err := c.try(ctx, token, readOnly)
	if err != nil {
		return "", err
	}
	accounts := c.Accounts()
	if err := c.isNew(token, ""); err != nil {
		return "", err
	}
	a := CodeAccount{ID: firstCodeAccount, Platform: platformGitHub, Way: wayToken, Owner: owner, Access: who, Added: c.now().UTC()}
	if slices.ContainsFunc(accounts, func(a CodeAccount) bool { return a.ID == firstCodeAccount }) {
		a.ID = newCodeID()
	}
	if err := c.add(a, token); err != nil {
		return "", err
	}
	c.setProblem("")
	log.Printf("code accounts: the owner connected %s with a token (%s)", owner, a.ID)
	c.lookAgain(ctx)
	return a.ID, nil
}

// isNew refuses a token that an account different from id has.
func (c *CodeAccounts) isNew(token, id string) error {
	for _, a := range c.Accounts() {
		if v, _ := c.m.Store.Get(a.secret()); a.ID != id && v == token {
			return errBadInput("This token is the token of an account that is here already.")
		}
	}
	return nil
}

// Replace gives the account id a new token.
func (c *CodeAccounts) Replace(ctx context.Context, id, token string, readOnly bool) error {
	a, ok := c.account(id)
	if !ok {
		return errNone
	}
	if a.Way != wayToken {
		return errBadInput("This account has no token to replace.")
	}
	token, owner, err := c.try(ctx, token, readOnly)
	if err == nil {
		err = c.isNew(token, id)
	}
	if err != nil {
		return err
	}
	if err := c.m.Store.Set(a.secret(), token); err != nil {
		return err
	}
	if err := c.change(id, func(list []CodeAccount, i int) error { list[i].Owner = owner; return nil }); err != nil {
		return err
	}
	log.Printf("code accounts: the owner replaced the token of %s (%s)", owner, id)
	c.lookAgain(ctx)
	return nil
}

// Remove deletes the account and its token.
func (c *CodeAccounts) Remove(id string) error {
	a, ok := c.account(id)
	if !ok {
		return errNone
	}
	if id == firstCodeAccount && c.m.Store.FromHand(secretGitHubToken) {
		return errBadInput("A person put this token in the file secrets/gh_pat on the computer of Groundcrew. Delete the file to remove the account.")
	}
	if err := c.m.Store.Delete(a.secret()); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.apps.forget(id)
	c.apps.unstart(id)
	list := slices.DeleteFunc(c.saved(c.accounts()), func(o CodeAccount) bool { return o.ID == id })
	log.Printf("code accounts: the owner removed %s (%s)", a.Owner, id)
	return c.save(list)
}

// tokenGone forgets who could use the first account, after a delete of its token. When
// a person made the token file by hand, the token is there again and the list stays.
func (c *CodeAccounts) tokenGone() error {
	if _, err := c.m.Store.Get(secretGitHubToken); !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	if !slices.ContainsFunc(c.list, func(a CodeAccount) bool { return a.ID == firstCodeAccount }) {
		return nil
	}
	return c.save(slices.DeleteFunc(slices.Clone(c.list), func(a CodeAccount) bool { return a.ID == firstCodeAccount }))
}

// account gives the account id.
func (c *CodeAccounts) account(id string) (CodeAccount, bool) {
	for _, a := range c.Accounts() {
		if a.ID == id {
			return a, true
		}
	}
	return CodeAccount{}, false
}

// try asks GitHub if a new token is good, and if it can push to one of its
// repositories. It gives the clean token and whose repositories it reaches.
func (c *CodeAccounts) try(ctx context.Context, token string, readOnly bool) (clean, owner string, err error) {
	clean, err = safetext.Token(token)
	if err != nil {
		return "", "", errBadInput(err.Error())
	}
	if err := c.m.GitHubUser.Check(ctx, clean); err != nil {
		return "", "", errBadInput(err.Error())
	}
	info, _ := c.m.GitHubUser.Info(clean)
	owner = c.tokenOwner(clean)
	if readOnly || !info.ReposKnown {
		return clean, owner, nil
	}
	if info.RepoCount == 0 {
		return "", "", errBadInput("GitHub accepts the token, but it reaches no repository. On GitHub, open the token and select the repositories.")
	}
	repos := info.Repos[:min(len(info.Repos), tryReposMax)]
	levels := c.reachAll(ctx, codeCand{keep: tokenHash(clean), token: fixedToken(clean)}, repos)
	if info.MoreRepos || len(repos) < info.RepoCount || slices.ContainsFunc(levels, func(l reachLevel) bool { return l == reachPush || l == reachUnknown }) {
		return clean, owner, nil
	}
	return "", "", &CannotPush{Repo: repos[0]}
}

// tokenOwner tells whose repositories a token reaches: the one owner of all its
// repositories, else the user of the token.
func (c *CodeAccounts) tokenOwner(token string) string {
	if c.m.GitHubUser == nil {
		return ""
	}
	login := ""
	if id, ok := c.m.GitHubUser.Identity(token); ok {
		login = id.Name
	}
	info, _ := c.m.GitHubUser.Info(token)
	owner := ""
	for _, r := range info.Repos {
		o, _, _ := strings.Cut(r, "/")
		if owner != "" && !strings.EqualFold(o, owner) {
			return login
		}
		owner = o
	}
	if owner == "" {
		return login
	}
	return owner
}

// codeCand is an account that an agent can use, or its token file.
type codeCand struct {
	acct CodeAccount
	file string // the name of the token file
	keep string // names the account in the kept answers; a different token has a different name
	// token gives the token. repo not empty: the token can be only for this
	// repository. fresh: for a program that keeps it, so it must live as long as
	// possible. It can ask GitHub.
	token func(ctx context.Context, repo string, fresh bool) (string, error)
}

func fixedToken(v string) func(context.Context, string, bool) (string, error) {
	return func(context.Context, string, bool) (string, error) { return v, nil }
}

// fileToken gives the token file of an agent: gh_pat_<agent-slug>, by its name and
// then by its ID. For an agent of another platform it is gh_pat_<platform>.<agent-slug>.
// It checks secrets/ first, then tokens imported into the secret store.
// A file that is not there or empty is not an error.
func (c *CodeAccounts) fileToken(k key.Key, agentName string) (file, token string, err error) {
	var seen []string
	stored := c.m.Store.AgentTokens()
	for _, a := range []string{agentName, k.Agent} {
		agent := strings.Replace(nameRef(k.Platform, a), "/", ".", 1)
		n := "gh_pat_" + agent
		if n == "gh_pat_" || slices.Contains(seen, n) {
			continue
		}
		seen = append(seen, n)
		if c.m.cfg.SecretsDir != "" {
			b, err := os.ReadFile(filepath.Join(c.m.cfg.SecretsDir, n))
			if v := strings.TrimSpace(string(b)); err == nil && v != "" {
				return n, v, nil
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				return "", "", err
			}
		}
		if v := strings.TrimSpace(stored[agent]); v != "" {
			return n, v, nil
		}
	}
	return "", "", nil
}

// candidates gives the accounts that an agent can use, the first one first. err is
// the fault of an account that cannot be read.
func (c *CodeAccounts) candidates(k key.Key, agentName string) (out []codeCand, err error) {
	file, token, err := c.fileToken(k, agentName)
	if err != nil {
		return nil, fmt.Errorf("gh token: %w", err)
	}
	if token != "" {
		out = append(out, codeCand{file: file, keep: tokenHash(token), token: fixedToken(token)})
	}
	for _, a := range c.Accounts() {
		if !a.Access.Has(k) || a.AsBefore && token != "" || a.App != nil && a.App.Installation == 0 {
			continue
		}
		cd, cerr := c.cand(a)
		if cerr != nil {
			err = cerr
			continue
		}
		out = append(out, cd)
	}
	if len(out) > 0 {
		err = nil
	}
	return out, err
}

func (c *CodeAccounts) cand(a CodeAccount) (codeCand, error) {
	if a.Way == wayApp {
		return codeCand{acct: a, keep: a.ID, token: func(ctx context.Context, repo string, fresh bool) (string, error) {
			return c.appToken(ctx, a, repo, fresh)
		}}, nil
	}
	v, err := c.m.Store.Get(a.secret())
	if err != nil {
		return codeCand{}, fmt.Errorf("gh token: %w", err)
	}
	return codeCand{acct: a, keep: tokenHash(v), token: fixedToken(v)}, nil
}

// Has tells if an agent has an account. The error is for an account that cannot be
// read when there is no other one.
func (c *CodeAccounts) Has(k key.Key, agentName string) (bool, error) {
	cands, err := c.candidates(k, agentName)
	return len(cands) > 0, err
}

// CodeChoice is the account for one request. With no Token, there is no account.
type CodeChoice struct {
	Account string // the ID; "" for a token file
	Token   string
	app     *GitHubApp
}

// Pick gives the account of an agent for repo (owner/name; "": not known): the one
// that the owner selected, else the first one that can push, else the first one that
// can read, else the first one. With one account, it does not ask GitHub.
func (c *CodeAccounts) Pick(ctx context.Context, k key.Key, agentName, repo string) (CodeChoice, error) {
	return c.pick(ctx, k, agentName, repo, "", false)
}

// PickToKeep is Pick for a sandbox that gets the token itself: the token is new.
func (c *CodeAccounts) PickToKeep(ctx context.Context, k key.Key, agentName, repo string) (CodeChoice, error) {
	return c.pick(ctx, k, agentName, repo, "", true)
}

// PickFor is Pick for a machine that runs a job: the token is new, and that of an app is
// only for this repository.
func (c *CodeAccounts) PickFor(ctx context.Context, k key.Key, agentName, repo string) (CodeChoice, error) {
	return c.pick(ctx, k, agentName, repo, repo, true)
}

func (c *CodeAccounts) pick(ctx context.Context, k key.Key, agentName, repo, only string, fresh bool) (CodeChoice, error) {
	cands, err := c.candidates(k, agentName)
	if len(cands) == 0 {
		return CodeChoice{}, err
	}
	best := cands[0]
	if len(cands) > 1 && ghRepoName.MatchString(repo) {
		best = c.best(ctx, cands, repo)
	}
	tok, err := best.token(ctx, only, fresh)
	return CodeChoice{Account: best.acct.ID, Token: tok, app: best.acct.App}, err
}

// For gives the accounts of one agent, for the GitHub proxy.
func (c *CodeAccounts) For(k key.Key, agentName string) codeSource { return codeAgent{c, k, agentName} }

type codeAgent struct {
	c    *CodeAccounts
	key  key.Key
	name string
}

func (a codeAgent) Pick(ctx context.Context, repo string) (CodeChoice, error) {
	return a.c.Pick(ctx, a.key, a.name, repo)
}

func (a codeAgent) Pushed(repo string) { a.c.Pushed(repo) }

// Dead looks at an app again: a person can remove it at GitHub and install it again.
func (a codeAgent) Dead(account string) { a.c.deadToken(account) }

// Refused does not keep the agent waiting.
func (a codeAgent) Refused(repo string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*reachTimeout)
		defer cancel()
		a.c.Refused(ctx, a.key, a.name, repo)
	}()
}

// best gives the account for repo.
func (c *CodeAccounts) best(ctx context.Context, cands []codeCand, repo string) codeCand {
	// The one that the owner selected is the first one, but it can lose its rights.
	if i := slices.IndexFunc(cands, func(cd codeCand) bool {
		return slices.ContainsFunc(cd.acct.Repos, func(r string) bool { return strings.EqualFold(r, repo) })
	}); i >= 0 {
		selected := cands[i]
		if c.reachOf(ctx, selected, repo) == reachUnknown {
			return selected
		}
		cands = slices.Insert(slices.Delete(slices.Clone(cands), i, i+1), 0, selected)
	}
	best, level := cands[0], reachNone
	for _, cd := range cands {
		l := c.reachOf(ctx, cd, repo)
		if l == reachPush {
			return cd
		}
		if l > level {
			best, level = cd, l
		}
	}
	return best
}

// reachLevel is what a token can do in a repository. A higher one is better.
type reachLevel int

const (
	reachNone    reachLevel = iota
	reachUnknown            // GitHub did not answer
	reachRead
	reachPush
)

type reachResult struct {
	level reachLevel
	until time.Time
}

func reachKey(keep, repo string) string { return keep + "|" + strings.ToLower(repo) }

// known gives the kept answer for the account and the repository. old: it is time to ask
// again.
func (c *CodeAccounts) known(keep, repo string) (level reachLevel, old bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.reach[reachKey(keep, repo)]; ok {
		return r.level, !c.now().Before(r.until)
	}
	return reachUnknown, true
}

// reachOf tells what the account can do in repo. It keeps the answer of GitHub for
// some minutes. It asks with the first request of a push, which changes nothing: the
// API of GitHub says "push" also for a token that cannot push.
func (c *CodeAccounts) reachOf(ctx context.Context, cd codeCand, repo string) reachLevel {
	id := reachKey(cd.keep, repo)
	c.mu.Lock()
	r, ok := c.reach[id]
	c.mu.Unlock()
	if ok && c.now().Before(r.until) {
		return r.level
	}
	level := reachUnknown
	switch token, err := cd.token(ctx, "", false); {
	case errors.Is(err, errAppGone):
		level = reachNone
	case err == nil:
		level = c.ask(ctx, token, repo)
	}
	if level == reachUnknown {
		return level
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reach == nil || len(c.reach) >= reachMax {
		c.reach = map[string]reachResult{}
	}
	c.reach[id] = reachResult{level, c.now().Add(reachKeep)}
	return level
}

// reachAll is reachOf for many repositories, some at the same time.
func (c *CodeAccounts) reachAll(ctx context.Context, cd codeCand, repos []string) []reachLevel {
	out := make([]reachLevel, len(repos))
	slots := make(chan struct{}, 5)
	var wg sync.WaitGroup
	for i, r := range repos {
		wg.Go(func() {
			slots <- struct{}{}
			out[i] = c.reachOf(ctx, cd, r)
			<-slots
		})
	}
	wg.Wait()
	return out
}

// ask asks GitHub what the token can do in repo.
func (c *CodeAccounts) ask(ctx context.Context, token, repo string) reachLevel {
	base := strings.TrimRight(c.Git, "/")
	if base == "" {
		base = "https://github.com"
	}
	service := func(name string) int {
		ctx, cancel := context.WithTimeout(ctx, reachTimeout)
		defer cancel()
		rq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/"+repo+".git/info/refs?service="+url.QueryEscape(name), nil)
		if err != nil {
			return 0
		}
		rq.SetBasicAuth("x-access-token", token)
		rq.Header.Set("User-Agent", "git/2 groundcrew")
		resp, err := c.client().Do(rq)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		_, _ = io.CopyN(io.Discard, resp.Body, 4096)
		return resp.StatusCode
	}
	level := func(status int, good reachLevel) reachLevel {
		switch status {
		case http.StatusOK:
			return good
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
			return reachNone
		}
		return reachUnknown
	}
	if l := level(service("git-receive-pack"), reachPush); l != reachNone {
		return l
	}
	return level(service("git-upload-pack"), reachRead)
}

// Forget forgets the kept answers of GitHub.
func (c *CodeAccounts) Forget() {
	c.mu.Lock()
	c.reach = nil
	c.mu.Unlock()
}

// lookAgain runs after a change of the accounts: a repository that no account could
// push can have an account now.
func (c *CodeAccounts) lookAgain(ctx context.Context) {
	c.Forget()
	for _, n := range c.Needs() {
		if c.canPush(ctx, n.key, n.name, n.Repo) {
			_ = c.HideNeed(n.ID)
		}
	}
}

// canPush tells if one of the accounts of the agent can push to repo.
func (c *CodeAccounts) canPush(ctx context.Context, k key.Key, agentName, repo string) bool {
	cands, _ := c.candidates(k, agentName)
	for _, cd := range cands {
		if c.reachOf(ctx, cd, repo) == reachPush {
			return true
		}
	}
	return false
}

// Refused records that GitHub refused a push of an agent. It asks GitHub again
// before it tells the owner: the kept answers can be old.
func (c *CodeAccounts) Refused(ctx context.Context, k key.Key, agentName, repo string) {
	if !ghRepoName.MatchString(repo) {
		return
	}
	cands, _ := c.candidates(k, agentName)
	c.mu.Lock()
	for _, cd := range cands {
		delete(c.reach, reachKey(cd.keep, repo))
	}
	c.mu.Unlock()
	if c.canPush(ctx, k, agentName, repo) {
		return
	}
	owner, _, _ := strings.Cut(repo, "/")
	agent := agentName
	if agent == "" {
		agent = k.Agent
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	same := func(n CodeNeed) bool { return strings.EqualFold(n.Repo, repo) && n.Agent == agent }
	if i := slices.IndexFunc(c.needs, same); i >= 0 {
		c.needs[i].At = c.now().UTC()
		return
	}
	c.needs = append(c.needs, CodeNeed{ID: randomID()[:12], Repo: repo, Owner: owner, Agent: agent, At: c.now().UTC(), key: k, name: agentName})
	if n := len(c.needs) - codeNeedsMax; n > 0 {
		c.needs = slices.Delete(c.needs, 0, n)
	}
}

// Pushed records that GitHub accepted a push to repo.
func (c *CodeAccounts) Pushed(repo string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.needs = slices.DeleteFunc(c.needs, func(n CodeNeed) bool { return strings.EqualFold(n.Repo, repo) })
}

// Needs gives the repositories to which an agent could not push, the newest first.
func (c *CodeAccounts) Needs() []CodeNeed {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.needs = slices.DeleteFunc(c.needs, func(n CodeNeed) bool { return c.now().Sub(n.At) > codeNeedKeep })
	out := slices.Clone(c.needs)
	slices.SortStableFunc(out, func(a, b CodeNeed) int { return b.At.Compare(a.At) })
	return out
}

// PeekNeeds gives the needs. When their check is old, or an account changed, it looks in
// the background if they are still there.
func (c *CodeAccounts) PeekNeeds() []CodeNeed {
	out := c.Needs()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(out) > 0 && !c.settling && c.now().Sub(c.settled) > needsCheck {
		c.settling, c.settled = true, c.now()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 4*reachTimeout)
			defer cancel()
			c.settleNeeds(ctx)
			c.mu.Lock()
			c.settling = false
			c.mu.Unlock()
		}()
	}
	return out
}

// settleNeeds removes each need for which the agent has an account now. For the others,
// it looks for an account that can push and that the agent cannot use.
func (c *CodeAccounts) settleNeeds(ctx context.Context) {
	for _, n := range c.Needs() {
		if c.canPush(ctx, n.key, n.name, n.Repo) {
			_ = c.HideNeed(n.ID)
			continue
		}
		other := ""
		for _, a := range c.Accounts() {
			if a.Access.Has(n.key) || a.App != nil && a.App.Installation == 0 {
				continue
			}
			if cd, err := c.cand(a); err == nil && c.reachOf(ctx, cd, n.Repo) == reachPush {
				other = a.ID
				break
			}
		}
		c.mu.Lock()
		if i := slices.IndexFunc(c.needs, func(x CodeNeed) bool { return x.ID == n.ID }); i >= 0 {
			c.needs[i].Account = other
		}
		c.mu.Unlock()
	}
}

// HideNeed removes a need.
func (c *CodeAccounts) HideNeed(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(c.needs)
	if c.needs = slices.DeleteFunc(c.needs, func(n CodeNeed) bool { return n.ID == id }); len(c.needs) == n {
		return errNone
	}
	return nil
}

// Reset clears the saved code accounts when the owner empties the secret store.
func (c *CodeAccounts) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loaded = true
	c.closed = false
	c.reach = nil
	c.apps = appState{}
	_ = c.save(nil)
}
