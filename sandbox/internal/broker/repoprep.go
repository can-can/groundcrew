package broker

import (
	"context"
	"regexp"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The shell text that gets the repository of a run in its work folder before
// the program starts. git in the sandbox has the same access to GitHub as the
// program (the token, or the GitHub proxy).

// gitIdentity is the author of the commits that are made in a run.
type gitIdentity struct {
	Name, Email string
}

var defaultIdentity = gitIdentity{Name: "Groundcrew", Email: "groundcrew@localhost"}

// repoURLBase is a variable so that the tests can use a local repository.
var repoURLBase = "https://github.com/"

const (
	// cloneDir is the folder in the work folder in which the clone is made.
	cloneDir = ".groundcrew-clone"
	// incomplete marks a .git that has no complete check-out yet.
	incomplete = ".git/gc-incomplete"
	// ghHelper lets git ask gh for the token in GH_TOKEN.
	ghHelper = "!gh auth git-credential"
	// ghNoProxy is true in the shell when the run has the token itself. With
	// the GitHub proxy (GC_GH_PROXY), GH_TOKEN is only a placeholder.
	ghNoProxy = `[ -n "${GH_TOKEN:-}" ] && [ -z "${GC_GH_PROXY:-}" ]`
)

// excludeOwn keeps the folders that Groundcrew writes into a work folder out
// of the repository: the results of macOS jobs (they must not go into the
// patch of the next job or into a commit) and the config folders of Codex and
// Claude Code.
const excludeOwn = `{ x=$(git rev-parse --git-path info/exclude) && mkdir -p "${x%/*}" && ` +
	`for l in /.macos-jobs/ /.codex-home/ /.claude-home/; do grep -qxF "$l" "$x" 2>/dev/null || printf '\n%s\n' "$l" >>"$x" || exit; done; } && `

var commitIDRe = regexp.MustCompile(`^[0-9a-fA-F]{4,40}$`)

// repoPrep gives the shell text for r that runs in the work folder before the
// program, or "" when r is nil. It ends with " && ". The values of r must be
// good (wire.RepoOK).
//
// git does not read GH_TOKEN. With no proxy, gh gives git the token: for the
// clone and the fetch, and from the config of the repository for the program.
// No token is in the text, in an argument or in the config.
//
// A run can stop at any point, and the next run must not continue in a half
// made folder. Thus the clone is made in cloneDir with no check-out, and its
// .git comes into the work folder with one rename, marked incomplete. The mark
// goes away after the check-out. A run that finds the mark does the check-out
// again. The text removes only cloneDir: no file that the clone did not make
// is lost. The work folder must be empty for a clone, as for git clone.
func repoPrep(r *wire.Repo, id gitIdentity) string {
	if r == nil {
		return ""
	}
	q := shellQuote
	// The helper is only for the host of the repository.
	key := "credential." + strings.TrimSuffix(repoURLBase, "/") + ".helper"
	head := func(what string) string {
		return "echo " + q(what+" "+r.Name+" at ") + `"$(git rev-parse --short HEAD)"`
	}
	fail := func(line string) string {
		return " || { echo " + q(line) + " >&2; exit 128; }; "
	}
	cloneFailed := "The sandbox could not clone " + r.Name + ". Connect its account on the page Sign-ins and keys, or check the name."

	get := "{ [ -e .git ] || { rm -rf " + cloneDir +
		` && { [ -z "$(ls -A .)" ] || { echo 'The folder for the repository is not empty.' >&2; false; }; }` +
		" && gc_git clone --quiet --no-checkout " + q(repoURLBase+r.Name+".git") + " " + cloneDir +
		" && : > " + cloneDir + "/" + incomplete +
		" && mv " + cloneDir + "/.git . && rmdir " + cloneDir + "; }; }" + fail(cloneFailed)

	checkout, checkoutFailed := "git reset --quiet --hard", cloneFailed
	if r.Ref != "" {
		checkoutFailed = "The sandbox could not find " + r.Ref + " in " + r.Name + "."
		fetch := "gc_git fetch --quiet origin " + q(r.Ref)
		checkout = "{ " + fetch + " && git checkout --quiet -f --detach FETCH_HEAD; }"
		if commitIDRe.MatchString(r.Ref) {
			// A fetch does not take a short commit ID. The clone has the
			// history, so the check-out can find it.
			checkout = "{ " + fetch + " 2>/dev/null && git checkout --quiet -f --detach FETCH_HEAD; }" +
				" || git checkout --quiet -f --detach " + q(r.Ref)
		}
	}
	// A run that was stopped can leave the lock files of git.
	checkout = "rm -f .git/index.lock .git/HEAD.lock; " + checkout + fail(checkoutFailed)

	return "{ gc_git() { if " + ghNoProxy + "; then git -c " + q(key+"="+ghHelper) + ` "$@"; else git "$@"; fi; }; ` +
		"if [ -e .git ] && [ ! -e " + incomplete + " ]; then " + head("continues in") + "; else " +
		get + checkout + "rm -f " + incomplete + " && " + head("cloned") + "; fi; } && " +
		excludeOwn +
		"{ ! { " + ghNoProxy + "; } || git config --get " + q(key) + " >/dev/null || git config " + q(key) + " " + q(ghHelper) + "; } && " +
		// The git config of the run (gitidentity.go) always has a name: it does not count here.
		"{ ( unset GIT_CONFIG_SYSTEM; git config user.name ) >/dev/null || { git config user.name " + q(id.Name) +
		" && git config user.email " + q(id.Email) + "; }; } && "
}

// gitIdentityFor gives the identity for the repository of a run (none: for the run): the
// one of the code account that the broker selects for it.
func (m *Manager) gitIdentityFor(ctx context.Context, req wire.RunRequest) gitIdentity {
	repo := ""
	if req.Repo != nil {
		repo = req.Repo.Name
	}
	c, err := m.Code.Pick(ctx, req.Key, req.AgentName, repo)
	if err != nil || c.Token == "" {
		return defaultIdentity
	}
	return m.identityOf(c.app, c.Token)
}

// identityOf gives the identity of a code account: the author of its app, or the user of
// its token when the broker knows the user. Else it reads the user in the background for
// the next run.
func (m *Manager) identityOf(app *GitHubApp, token string) gitIdentity {
	if app != nil {
		if app.Author.Name == "" {
			return defaultIdentity
		}
		return app.Author
	}
	if token == "" || m.GitHubUser == nil {
		return defaultIdentity
	}
	if id, ok := m.GitHubUser.Identity(token); ok {
		return id
	}
	m.GitHubUser.Refresh(token)
	return defaultIdentity
}

// ReadGitHubUser reads the GitHub user of the tokens of the tasks, in the
// background, so that the first run after a start of the broker knows the author
// of its commits.
func (m *Manager) ReadGitHubUser() {
	if m.GitHubUser == nil {
		return
	}
	for _, a := range m.Code.Accounts() {
		if token, err := m.Store.Get(a.secret()); a.Way == wayToken && err == nil {
			m.GitHubUser.Refresh(token)
		}
	}
	// The agent name of a task is its program (see newTask).
	for _, agent := range []string{wire.ProgramClaude, wire.ProgramCodex} {
		if _, token, err := m.Code.fileToken(key.Key{Platform: key.PlatformLocal, Agent: agent}, ""); err == nil && token != "" {
			m.GitHubUser.Refresh(token)
		}
	}
}
