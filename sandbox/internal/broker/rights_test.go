package broker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The same agent ID at Multica and at a different platform.
var (
	multicaBot = key.Key{Platform: key.PlatformMultica, Scope: "s", Agent: "bot", Kind: key.KindTask, TaskID: "1"}
	acmeBot    = key.Key{Platform: "acme", Scope: "s", Agent: "bot", Kind: key.KindTask, TaskID: "1"}
	otherBot   = key.Key{Platform: "other", Scope: "s", Agent: "bot", Kind: key.KindTask, TaskID: "1"}
)

func TestRightsOfAgentsOfDifferentPlatforms(t *testing.T) {
	for entry, want := range map[string][3]bool{ // Multica, acme, other
		"bot":         {true, false, false},
		"Bot":         {false, false, false}, // a list of IDs
		"acme/bot":    {false, true, false},
		"acme-bot":    {false, false, false},
		"acme bot":    {false, false, false},
		"other/bot":   {false, false, true},
		"acme/":       {false, false, false},
		"acme/bot/x":  {false, false, false},
		"multica/bot": {false, false, false}, // an ID of Multica has no platform before it
		"all":         {true, true, true},
	} {
		for i, k := range []key.Key{multicaBot, acmeBot, otherBot} {
			if got := listed([]string{"x", entry}, k); got != want[i] {
				t.Errorf("the ID list with %q gives the agent bot of %s: %v", entry, k.Platform, got)
			}
			if got := GitHubProxyAgents([]string{entry})(wire.RunRequest{Key: k}); got != want[i] {
				t.Errorf("the proxy list with %q gives the agent bot of %s: %v", entry, k.Platform, got)
			}
			_, err := (&TestAccounts{Tokens: map[string]string{"x": "token-123"}, Agents: []string{entry}}).token(k, "x")
			if entry != "all" && (err == nil) != want[i] {
				t.Errorf("the test accounts of %q for the agent bot of %s: %v", entry, k.Platform, err)
			}
		}
	}

	// The lists of the Macs have IDs or names.
	for entry, want := range map[string][3]bool{
		"My Bot":         {true, false, false},
		"my-bot":         {true, false, false},
		"multica/My Bot": {true, false, false},
		"acme/My Bot":    {false, true, false},
		"acme/bot":       {false, true, false},
		"acme-my-bot":    {false, false, false},
		"ACME/My Bot":    {false, false, false}, // no platform has this name
		"acme/":          {false, false, false},
		"all":            {true, true, true},
	} {
		for i, k := range []key.Key{multicaBot, acmeBot, otherBot} {
			if got := AgentSet([]string{entry})(wire.RunRequest{Key: k, AgentName: "My Bot"}); got != want[i] {
				t.Errorf("the Mac list with %q gives the agent My Bot of %s: %v", entry, k.Platform, got)
			}
		}
	}
	// An agent with no name gets nothing of an entry with no name.
	if AgentSet([]string{"acme/", "/", ""})(wire.RunRequest{Key: key.Key{Platform: "acme"}}) {
		t.Error("an agent with no name is in a list")
	}
	// The page gives each agent the value that selects only this agent.
	bot := []adapter.PageAgent{{ID: "bot", Name: "My Bot", Scope: "Demo"}, {ID: "7f3a", Name: "机器人"}, {ID: "-", Name: "-"}}
	for i, want := range []string{"[{bot bot my-bot My Bot Demo } {7f3a 7f3a  机器人  }]", "[{bot acme/bot  My Bot Demo } {7f3a acme/7f3a  机器人  }]", "[{bot other/bot  My Bot Demo } {7f3a other/7f3a  机器人  }]"} {
		k := []key.Key{multicaBot, acmeBot, otherBot}[i]
		list := agentChoices(k.Platform, bot)
		if got := fmt.Sprint(list); got != want {
			t.Errorf("the choices of %s: %s", k.Platform, got)
		}
		for j, k := range []key.Key{multicaBot, acmeBot, otherBot} {
			if got := AgentSet([]string{list[0].Ref})(wire.RunRequest{Key: k, AgentName: "My Bot"}); got != (i == j) {
				t.Errorf("the choice %s gives the agent of %s: %v", list[0].Ref, k.Platform, got)
			}
		}
	}
	// Two agents with names that look the same stay in the list of the page.
	if got := strings.Join(eachAgent([]string{"acme/bot", "acme-bot"}, []string{"Acme Bot", "acme/Bot"}), ","); got != "acme/bot,acme-bot" {
		t.Errorf("agents %s", got)
	}
}

func TestTokenFilesOfDifferentPlatforms(t *testing.T) {
	m, _ := newTestManager(t, &fakeSandboxes{})
	for name, v := range map[string]string{"gh_pat_bot": "multica-id", "gh_pat_my-bot": "multica-name", "gh_pat_acme.bot": "acme-id"} {
		must(t, os.WriteFile(filepath.Join(m.cfg.SecretsDir, name), []byte(v), 0o600))
	}
	look := func(k key.Key, name, want string) {
		t.Helper()
		if got, err := m.ghToken(k, name); got != want || err != nil {
			t.Errorf("the token of %s %q: %q %v, want %q", k.Platform, name, got, err, want)
		}
	}
	look(multicaBot, "", "multica-id")
	look(multicaBot, "My Bot", "multica-name")
	look(acmeBot, "My Bot", "acme-id")
	look(otherBot, "My Bot", "")
	look(key.Key{Platform: key.PlatformMultica, Agent: "acme.bot"}, "acme/bot", "")
	must(t, os.WriteFile(filepath.Join(m.cfg.SecretsDir, "gh_pat"), []byte("shared"), 0o600))
	look(otherBot, "My Bot", "shared")
	must(t, os.WriteFile(filepath.Join(m.cfg.SecretsDir, "gh_pat_acme.my-bot"), []byte("acme-name"), 0o600))
	look(acmeBot, "My Bot", "acme-name")
}

func TestTaskNamesOfDifferentPlatforms(t *testing.T) {
	if got := taskRef(multicaBot); got != "s|task|1" { // the form in the saved use of audio
		t.Errorf("ref %q", got)
	}
	if got := taskFolder(multicaBot); got != "1" {
		t.Errorf("folder %q", got)
	}
	second := acmeBot
	second.Agent = "second"
	for name, f := range map[string]func(key.Key) string{"ref": taskRef, "folder": taskFolder} {
		if f(acmeBot) != f(second) {
			t.Errorf("%s: two agents of one task do not share it", name)
		}
		if a, b, c := f(multicaBot), f(acmeBot), f(otherBot); a == b || b == c || a == c {
			t.Errorf("%s: tasks of two platforms share it: %q %q %q", name, a, b, c)
		}
	}
}

func TestPathsOfDifferentPlatforms(t *testing.T) {
	local := key.Local("bot", "1")
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	must(t, err)
	own := map[key.Key][]string{
		multicaBot: {"ws/s/task-1", "claude/bot"},
		local:      {"ws/local/1", "claude/bot"},
		acmeBot:    {"ws/p-acme/" + acmeBot.ID()},
		otherBot:   {"ws/p-other/" + otherBot.ID()},
	}
	shared := "claude/bot" // Multica and this computer have it since before the platforms
	for _, dirs := range own {
		for _, d := range dirs {
			must(t, os.MkdirAll(filepath.Join(root, d, "workdir"), 0o755))
		}
	}
	try := func(k key.Key, p string) error {
		_, err := MountsFor(k, []string{p}, root, filepath.EvalSymlinks)
		return err
	}
	for k, dirs := range own {
		mine := filepath.Join(root, dirs[0])
		for _, d := range dirs {
			got, err := MountsFor(k, []string{filepath.Join(root, d, "workdir")}, root, filepath.EvalSymlinks)
			if err != nil || len(got) != 1 || got[0].SubPath != d {
				t.Errorf("%s: its folder %s: %+v %v", k.Platform, d, got, err)
			}
		}
		for other, dirs := range own {
			if other == k {
				continue
			}
			for i, d := range dirs {
				if d == shared && shortNames(k.Platform) {
					continue
				}
				if err := try(k, filepath.Join(root, d, "workdir")); err == nil {
					t.Errorf("%s can use the folder %s of %s", k.Platform, d, other.Platform)
				} else if !strings.Contains(err.Error(), k.Platform) || strings.Contains(err.Error(), "/work/") {
					t.Errorf("text: %v", err)
				}
				if err := try(k, mine+"/../../../"+d); err == nil {
					t.Errorf("%s gets to %s with ..", k.Platform, d)
				}
				link := filepath.Join(mine, "link-"+other.Platform+string(rune('a'+i)))
				must(t, os.Symlink(filepath.Join(root, d), link))
				if err := try(k, link); err == nil {
					t.Errorf("%s gets to %s through a link", k.Platform, d)
				}
			}
		}
	}
	for _, p := range []string{"", "ws", "ws/p-acme", "ws/p-acme/" + otherBot.ID(), "ws/p-acme2/" + acmeBot.ID(), "claude", "artifacts/" + acmeBot.ID(), "p/acme/x"} {
		if err := try(acmeBot, filepath.Join(root, p)); err == nil {
			t.Errorf("acme can use %q", p)
		}
	}
}
