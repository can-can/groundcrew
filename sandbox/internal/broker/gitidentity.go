package broker

import (
	"cmp"
	"context"
	"log"
	"slices"
	"strings"
	"unicode"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The author of the commits in the repositories that an agent clones. The broker does
// not see such a clone, so each run gets a git config with the identity of its first
// code account, and with a rule for the repositories of each other one. git selects the
// rule by the remote of the repository.
//
// The config takes the place of the system config (GIT_CONFIG_SYSTEM). This is the
// weakest one: a name in the repository, in the home folder or in the environment wins.
// It has only names and noreply addresses: no token, and no right to push.

const gitConfigPath = envDir + "/gitconfig"

// gitRule gives the repositories of a pattern (owner/** or owner/name) an identity.
type gitRule struct {
	repos string
	id    gitIdentity
}

// gitRules gives the identity of a run, and the rules for its other code accounts. Of
// two rules for one repository, the later one counts.
func (m *Manager) gitRules(ctx context.Context, req wire.RunRequest) (gitIdentity, []gitRule) {
	if !m.githubProxyFor(req) {
		return m.gitIdentityFor(ctx, req), nil // the run has the token of one account
	}
	cands, err := m.Code.candidates(req.Key, req.AgentName)
	if err != nil {
		log.Printf("git config: key %s: %v", req.Key.ID(), err)
	}
	if len(cands) == 0 {
		return defaultIdentity, nil
	}
	// As in CodeAccounts.best, the account that the owner selected is the strongest, and
	// then the earlier account. The list of a token has also repositories that it can
	// only read, so the account of the owner of a repository is stronger.
	var first gitIdentity
	var reached, owned, selected []gitRule
	for _, cd := range slices.Backward(cands) {
		token, owner := "", cd.acct.Owner
		if cd.acct.App == nil {
			if token, err = cd.token(ctx, "", false); err != nil {
				continue
			}
			owner = cmp.Or(owner, m.Code.tokenOwner(token))
		}
		id := m.identityOf(cd.acct.App, token)
		first = id
		if token != "" && m.GitHubUser != nil {
			info, _ := m.GitHubUser.Info(token)
			for _, r := range info.Repos {
				reached = append(reached, gitRule{r, id})
			}
		}
		if ghRepoName.MatchString(owner + "/x") {
			owned = append(owned, gitRule{owner + "/**", id})
		}
		for _, r := range cd.acct.Repos {
			selected = append(selected, gitRule{r, id})
		}
	}
	if len(cands) == 1 {
		return first, nil
	}
	return first, slices.Concat(reached, owned, selected)
}

// gitConfigFile is a file for the sandbox.
type gitConfigFile struct{ path, text string }

// gitConfigFiles gives the git config of a run. A rule of git can only name a file, so
// each identity of a rule has one. The config is the last file.
func gitConfigFiles(first gitIdentity, rules []gitRule) []gitConfigFile {
	quote := func(s string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
	}
	user := func(id gitIdentity) string {
		return "[user]\n\tname = " + quote(id.Name) + "\n\temail = " + quote(id.Email) + "\n"
	}
	var files []gitConfigFile
	text := user(first)
	for _, r := range rules {
		// The name comes from the identity: a run that started earlier can read its files.
		f := gitConfigFile{gitConfigPath + "-" + tokenHash(r.id.Name + "\n" + r.id.Email)[:12], user(r.id)}
		if !slices.Contains(files, f) {
			files = append(files, f)
		}
		urls := []string{r.repos}
		if !strings.HasSuffix(r.repos, "/**") {
			urls = append(urls, r.repos+".git")
		}
		for _, u := range urls {
			text += "[includeIf " + quote("hasconfig:remote.*.url:"+repoURLBase+anyCase(u)) + "]\n\tpath = " + quote(f.path) + "\n"
		}
	}
	// The sandbox image can have a system config.
	text += "[include]\n\tpath = /etc/gitconfig\n"
	return append(files, gitConfigFile{gitConfigPath, text})
}

// anyCase gives a pattern of git for s in small and capital letters. GitHub does not look
// at the case of a name, but git does.
func anyCase(s string) string {
	var b strings.Builder
	for _, r := range s {
		if l, u := unicode.ToLower(r), unicode.ToUpper(r); l != u {
			b.WriteString("[" + string(l) + string(u) + "]")
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
