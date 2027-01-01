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
	Error          string     `json:"error,omitempty"`
	KeyMode        string     `json:"key_mode,omitempty"`
	KeyPlace       string     `json:"key_place,omitempty"`
	KeyTag         string     `json:"key_tag,omitempty"`
	HasRecovery    bool       `json:"has_recovery,omitempty"`
	RecoveryAt     *time.Time `json:"recovery_at,omitempty"`
	RecoveryRemind bool       `json:"recovery_remind,omitempty"`
	CanTypeSecret  bool       `json:"can_type_secret,omitempty"`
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

// codeKeys gives the rows of the code accounts.
func (a *Admin) codeKeys(now time.Time, since func(string) *time.Time) (out []KeyView) {
	c := a.M.Code
	how := "in its sandbox"
	if a.M.GitHub != nil {
		how = "through the GitHub proxy. No sandbox has it. A job on a machine gets it"
	}
	for _, x := range c.Views() {
		k := KeyView{Kept: keptStore, State: "ok", Page: "access/" + x.ID, Ends: x.Ends, EndsText: "Not known"}
		push := "Your agents cannot push"
		who := "The tasks of the agents that you selected"
		switch {
		case x.Source == "agents":
			who, push = "Each task of these agents", "These agents cannot push"
		case x.Access.All:
			who = "Each task"
		case x.Access.nobody():
			who = "No agent now. The tasks of the agents that you select"
		}
		k.Who = who + ", " + how + "."
		if x.ReposKnown {
			n := fmt.Sprintf("%d repositories", x.RepoCount)
			if x.RepoCount == 1 {
				n = "1 repository"
			}
			if x.MoreRepos && x.RepoCount%100 == 0 && x.App == nil {
				n += " or more" // GitHub gave the first page
			}
			k.Who += " " + n + "."
			k.EndsText = "No end that GitHub tells"
		}
		if x.Ends != nil {
			k.EndsText = ""
		}
		if x.Source == "agents" {
			// A row for each agent token (file on disk, or imported into the secret store).
			for _, agent := range x.Agents {
				f := k
				f.ID, f.Title, f.Kept = "file:gh_pat_"+agent, "GitHub token of one agent: "+agent, keptStore
				if fi, err := os.Stat(filepath.Join(a.M.cfg.SecretsDir, "gh_pat_"+agent)); err == nil {
					f.Kept = keptFile
					at := fi.ModTime().UTC()
					f.Since = &at
				} else if at := since(secretAgentGHTokens); at != nil {
					f.Since = at
				}
				out = append(out, codeKeyState(f, x, now, "The GitHub token of the agent "+agent, "That agent cannot push"))
			}
			continue
		}
		k.ID = CodeAccount{ID: x.ID}.secret()
		k.Since = since(k.ID)
		k.Title = "GitHub token of " + x.Owner
		switch {
		case x.App != nil:
			k.Title, k.EndsText = "GitHub App of "+x.Owner, "No end"
		case x.ID == firstCodeAccount:
			k.Title = "GitHub token"
		}
		out = append(out, codeKeyState(k, x, now, "The "+k.Title, push))
	}
	return out
}

// codeKeyState adds the state of a code account to its row. name is its name in a
// sentence, and push is what does not work when it ends.
func codeKeyState(k KeyView, x CodeAccountView, now time.Time, name, push string) KeyView {
	after := "After that, " + strings.ToLower(push[:1]) + push[1:] + "."
	switch {
	case x.State == "fault":
		k.State, k.Who, k.EndsText, k.Warn = "fault", "No task: Groundcrew cannot read it.", "Not known", "Groundcrew cannot read "+strings.Replace(name, "The ", "the ", 1)+". Give a new token."
	case x.State == codeEnded && x.App != nil:
		k.State, k.Warn = statusEnded, name+" does not work. "+x.Detail
	case x.State == codeEnded:
		k.State, k.Warn = statusEnded, "GitHub refused "+strings.Replace(name, "The ", "the ", 1)+". "+push+". Give a new token."
	case x.Ends != nil && !now.Before(*x.Ends):
		k.State, k.Warn = statusEnded, name+" ended. "+push+"."
	case x.EndsSoon:
		k.State, k.Warn = "ending", name+" ends "+daysText(x.Ends.Sub(now))+". "+after
	}
	return k
}

// Keys gives the data of the page Sign-ins and keys. It asks OpenConnector for the tools,
// and no other service.
func (a *Admin) Keys(ctx context.Context) KeysView { return a.KeysFor(ctx, nil) }

// KeysFor gives the data of the page Sign-ins and keys for HTTP request r.
func (a *Admin) KeysFor(ctx context.Context, r *http.Request) KeysView {
	now := time.Now().UTC()
	store := a.M.Store
	info := store.Describe()
	v := KeysView{Store: KeyStoreView{Title: info.Title, Place: info.Place, Encrypted: info.Encrypted}, Keys: []KeyView{}, HandFiles: []string{}}
	if a.Lock != nil {
		canType := isSecureUnlockRequest(r)
		v.Store.KeyMode, v.Store.KeyPlace, v.Store.KeyTag, v.Store.HasRecovery, v.Store.RecoveryAt, v.Store.RecoveryRemind = a.Lock.KeyStoreDetails(canType)
		v.Store.CanTypeSecret = canType
	}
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

	v.Keys = append(v.Keys, a.codeKeys(now, since)...)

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
	if has(secretConnectorKey) {
		v.Keys = append(v.Keys, KeyView{ID: secretConnectorKey, Title: "Encryption key of OpenConnector", Kept: keptStore, State: "ok", Since: since(secretConnectorKey), Page: "tools",
			Who: "OpenConnector only, in memory. Groundcrew made it.", EndsText: "No end"})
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
		v.HandFiles = append(v.HandFiles, files...)
	}
	if a.Logins != nil {
		v.HandFiles = append(v.HandFiles, a.Logins.SeededHandFiles()...)
	}
	if a.Lock != nil && a.Lock.Mode() != KeyModeDisk {
		v.HandFiles = append(v.HandFiles, a.Lock.PlainKeyFiles()...)
	}
	slices.Sort(v.HandFiles)
	v.HandFiles = slices.Compact(v.HandFiles)
	return v
}

// keyRoutes adds the route of the page Sign-ins and keys.
func (a *Admin) keyRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/keys", auth(func(w http.ResponseWriter, r *http.Request) {
		adminReply(w, http.StatusOK, a.KeysFor(r.Context(), r))
	}))
}
