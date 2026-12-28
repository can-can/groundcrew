package broker

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The page Sign-ins and keys: each thing that the owner gave to Groundcrew, who can use it,
// where it is kept, and when it ends. It has no value of a secret.

// The places where a key is kept.
const (
	keptStore     = "store"     // the secret store of the broker
	keptConnector = "connector" // OpenConnector
	keptAdapter   = "adapter"   // the adapter of a task platform
	keptMachine   = "machine"   // a Mac or a Linux machine
	keptFile      = "file"      // a file in the secrets folder
)

// KeyView is one row of the page Sign-ins and keys.
type KeyView struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Who   string `json:"who"`  // who can use it
	Kept  string `json:"kept"` // one of the kept values
	// State is ok, ending (it ends soon), ended, or fault (Warn tells the cause).
	State string `json:"state"`
	// Ends is the end time. nil: EndsText tells why there is none.
	Ends     *time.Time `json:"ends"`
	EndsText string     `json:"ends_text,omitempty"`
	// Since is the time when Groundcrew got it (nil: not known).
	Since *time.Time `json:"since"`
	// Warn is a sentence for the first page of the portal ("": none).
	Warn string `json:"warn,omitempty"`
	// Page is the page of the portal where the owner changes it.
	Page string `json:"page"`
}

// KeyStoreView is the secret store of the installation on the page Sign-ins and keys.
type KeyStoreView struct {
	Title     string `json:"title"`
	Place     string `json:"place"`
	Encrypted bool   `json:"encrypted"`
	Count     int    `json:"count"` // the secrets in the store
	// Error is the fault of the store ("": it answers).
	Error string `json:"error,omitempty"`
}

// KeysView is the data of the page Sign-ins and keys.
type KeysView struct {
	Store KeyStoreView `json:"store"`
	Keys  []KeyView    `json:"keys"`
	// HandFiles are the files that a person put in the secrets folder and that
	// Groundcrew does not need any more: the secret store has their secrets.
	HandFiles []string `json:"hand_files"`
	// ToolsError tells why the keys of the tools are not in the list ("":
	// they are, or there is no connector).
	ToolsError string `json:"tools_error,omitempty"`
}

var programTitles = map[string]string{
	wire.ProgramClaude: "Claude", wire.ProgramCodex: "Codex", wire.ProgramGrok: "Grok", wire.ProgramAgy: "Antigravity",
}

// daysText says a number of days in words.
func daysText(d time.Duration) string {
	days := int(d.Hours() / 24)
	switch {
	case days < 1:
		return "in less than 1 day"
	case days == 1:
		return "in 1 day"
	}
	return fmt.Sprintf("in %d days", days)
}

// Keys gives the data of the page Sign-ins and keys. It asks OpenConnector for the tools,
// and no other service.
func (a *Admin) Keys(ctx context.Context) KeysView {
	now := time.Now().UTC()
	store := a.M.Store
	info := store.Describe()
	v := KeysView{Store: KeyStoreView{Title: info.Title, Place: info.Place, Encrypted: info.Encrypted}, Keys: []KeyView{}, HandFiles: []string{}}
	entries, err := store.Entries()
	if err != nil {
		v.Store.Error = "The secret store does not answer. The log of the broker has the cause."
	}
	v.Store.Count = len(entries)
	since := func(name string) *time.Time {
		if at, ok := store.Time(name); ok && !at.IsZero() {
			return &at
		}
		return nil
	}
	has := func(name string) bool {
		return slices.ContainsFunc(entries, func(e secretstore.Entry) bool { return e.Name == name })
	}

	// The sign-ins of the agent programs.
	for _, l := range a.loginViews(now) {
		if l.State == "missing" {
			continue
		}
		title := programTitles[l.Program]
		if title == "" {
			title = l.Program
		}
		k := KeyView{ID: signInSecret(l.Program), Title: title + " sign-in", Kept: keptStore, State: "ok", Ends: l.Ends, Since: l.Since, Page: "access"}
		if k.Since == nil {
			k.Since = since(k.ID)
		}
		switch l.Kind {
		case "token":
			k.Who = "Each task of " + title + ", in its sandbox. A task can read it."
		case "agent":
			k.Who = "Each task of " + title + ", in its sandbox, with its renew key. A task can read it."
			k.EndsText = "Renewed by " + title + " in each sandbox"
		default:
			k.Who = "Each task of " + title + ", in its sandbox, with no renew key. A task can read it."
			k.EndsText = "Renewed by Groundcrew"
		}
		switch l.State {
		case "ending":
			k.State = "ending"
			if l.Ends != nil {
				k.Warn = "The " + title + " sign-in ends " + daysText(l.Ends.Sub(now)) + ". After that, the tasks of " + title + " cannot start."
			}
		case statusEnded:
			k.State = statusEnded
			k.Warn = "The " + title + " sign-in ended. The tasks of " + title + " cannot start."
		}
		v.Keys = append(v.Keys, k)
	}

	// The shared GitHub token.
	token, err := a.M.ghToken(key.Key{}, "")
	switch {
	case err != nil:
		v.Keys = append(v.Keys, KeyView{ID: secretGitHubToken, Title: "GitHub token", Kept: keptStore, State: "fault", Page: "settings/setup",
			Who: "No task: Groundcrew cannot read it.", EndsText: "Not known", Warn: "Groundcrew cannot read the GitHub token. Give a new token."})
	case token != "":
		k := KeyView{ID: secretGitHubToken, Title: "GitHub token", Kept: keptStore, State: "ok", Since: since(secretGitHubToken), Page: "settings/setup", EndsText: "Not known"}
		k.Who = "Each task gets it in its sandbox."
		if a.M.GitHub != nil {
			k.Who = "Each task, through the GitHub proxy. No sandbox has it. A macOS job gets it."
		}
		if a.M.GitHubUser != nil {
			if g, ok := a.M.GitHubUser.Info(token); ok {
				if g.ReposKnown {
					n := fmt.Sprintf("%d repositories", g.RepoCount)
					if g.RepoCount == 1 {
						n = "1 repository"
					}
					if g.MoreRepos {
						n = fmt.Sprintf("%d repositories or more", g.RepoCount)
					}
					k.Who += " " + n + "."
				}
				k.Ends, k.EndsText = g.Ends, ""
				switch {
				case g.Ends == nil:
					k.EndsText = "No end that GitHub tells"
				case !now.Before(*g.Ends):
					k.State, k.Warn = statusEnded, "The GitHub token ended. Your agents cannot push."
				case now.Add(ghTokenSoon).After(*g.Ends):
					k.State, k.Warn = "ending", "The GitHub token ends "+daysText(g.Ends.Sub(now))+". After that, your agents cannot push."
				}
			}
			if r, known := a.M.GitHubUser.Peek(token); known && r.Refused {
				k.State, k.Warn = statusEnded, "GitHub refused the token. Your agents cannot push. Give a new token."
			}
		}
		v.Keys = append(v.Keys, k)
	}
	// The GitHub token of one agent: a file that a person made by hand.
	files, _ := filepath.Glob(filepath.Join(a.M.cfg.SecretsDir, "gh_pat_*")) // sorted
	for _, p := range files {
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 {
			continue
		}
		name := filepath.Base(p)
		at := time.Time{}
		if fi, err := os.Stat(p); err == nil {
			at = fi.ModTime().UTC()
		}
		v.Keys = append(v.Keys, KeyView{ID: "file:" + name, Title: "GitHub token of one agent: " + strings.TrimPrefix(name, "gh_pat_"), Kept: keptFile, State: "ok",
			Who: "Each task of that agent, in place of the shared GitHub token.", EndsText: "Not known", Since: &at, Page: "settings/setup"})
	}

	// The other secrets of the store.
	if m := a.Mobbin.view(); m.State == "ok" || m.State == "ended" {
		k := KeyView{ID: secretMobbin, Title: "Mobbin sign-in", Kept: keptStore, State: "ok", Since: m.Connected, Page: "tools",
			Who: "The agents that can search Mobbin, through the broker. No sandbox has it.", EndsText: "Renewed by Groundcrew"}
		if m.State == "ended" {
			k.State, k.Warn = statusEnded, "The Mobbin sign-in ended. The agents cannot search Mobbin."
		}
		v.Keys = append(v.Keys, k)
	}
	if has(secretAudioKey) {
		v.Keys = append(v.Keys, KeyView{ID: secretAudioKey, Title: "ElevenLabs key", Kept: keptStore, State: "ok", Since: since(secretAudioKey), Page: "tools",
			Who: "The agents that can make audio, through the broker. No sandbox has it.", EndsText: "No end"})
	}
	if has(secretGitHubCA) {
		v.Keys = append(v.Keys, KeyView{ID: secretGitHubCA, Title: "Certificate key of the GitHub proxy", Kept: keptStore, State: "ok", Since: since(secretGitHubCA), Page: "settings/health",
			Who: "The broker only. Groundcrew made it.", EndsText: "Renewed by Groundcrew"})
	}
	if has(secretMachinesCert) {
		v.Keys = append(v.Keys, KeyView{ID: secretMachinesCert, Title: "Certificate key of the port for the machines", Kept: keptStore, State: "ok", Since: since(secretMachinesCert), Page: "machines",
			Who: "The broker only. Groundcrew made it.", EndsText: "No end"})
	}

	// The keys of the tools: OpenConnector keeps them.
	if a.Connectors.On() {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, rows, err := a.Connectors.List(cctx, "", "", true, 200, 0)
		cancel()
		if err != nil {
			v.ToolsError = "OpenConnector does not answer, so the keys of the tools are not in this list."
		}
		for _, r := range rows {
			if !r.Connected || r.Way == "ready" {
				continue // no key of the owner
			}
			who, what := "The agents that you selected", "read actions only"
			switch {
			case r.Access.All:
				who = "All agents"
			case r.Access.nobody():
				who = "No agent now. The agents that you select"
			}
			switch r.Level {
			case ConnectorWrite:
				what = "read and write actions"
			case ConnectorAll:
				what = "all actions"
			}
			v.Keys = append(v.Keys, KeyView{ID: "connector:" + r.Service, Title: r.Name + " key", Kept: keptConnector, State: "ok",
				Who: who + ", through the broker: " + what + ". No sandbox has it.", EndsText: "No end that Groundcrew knows", Page: "tools/" + r.Service})
		}
	}

	// The tokens of a task platform: its adapter keeps them.
	for _, p := range a.Platforms.All() {
		if p.Name() == key.PlatformLocal || p.Name() == key.PlatformCore {
			continue
		}
		v.Keys = append(v.Keys, KeyView{ID: "adapter:" + p.Name(), Title: p.Title() + " tokens", Kept: keptAdapter, State: "ok",
			Who: "The adapter for " + p.Title() + ". Not the broker, not a sandbox.", EndsText: "No end that Groundcrew knows", Page: "settings/platform"})
	}

	// The token of each Mac and Linux machine: the machine keeps it.
	if a.MacJoin != nil && a.MacJoin.Macs != nil && a.MacJoin.Macs.Store != nil {
		for _, m := range a.MacJoin.Macs.Store.List() {
			if m.TokenSHA256 == "" {
				continue // it did not join
			}
			kind, jobs := "Mac", "macOS jobs"
			if m.OS == osLinux {
				kind, jobs = "Linux machine", "Linux jobs"
			}
			v.Keys = append(v.Keys, KeyView{ID: "machine:" + m.Name, Title: kind + " “" + m.Name + "”", Kept: keptMachine, State: "ok",
				Who: "That machine, to take " + jobs + ". The broker keeps only a SHA-256 of its token.", EndsText: "No end", Page: "machines"})
		}
	}

	if files := store.HandCopies(); files != nil {
		v.HandFiles = files
	}
	return v
}

// keyRoutes adds the route of the page Sign-ins and keys.
func (a *Admin) keyRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/keys", auth(func(w http.ResponseWriter, r *http.Request) {
		adminReply(w, http.StatusOK, a.Keys(r.Context()))
	}))
}
