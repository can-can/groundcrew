package broker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

func (f *pageFix) keys() (KeysView, string) {
	f.t.Helper()
	resp, body := f.do("GET", "/api/keys", pageKey, "", false)
	var v KeysView
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &v) != nil {
		f.t.Fatalf("GET /api/keys: %d %s", resp.StatusCode, body)
	}
	return v, body
}

func keyOf(t *testing.T, v KeysView, id string) KeyView {
	t.Helper()
	for _, k := range v.Keys {
		if k.ID == id {
			return k
		}
	}
	t.Fatalf("the page Keys has no row %s: %+v", id, v.Keys)
	return KeyView{}
}

// Given an installation with a Claude sign-in, a GitHub token and the token
// file of one agent. When the owner opens the page Keys. Then the page names
// the secret store, and has one row for each key with who can use it, where it
// is kept and when it ends. It has no value of a key.
func TestKeysPageShowsEachKey(t *testing.T) {
	f := newPageFix(t)
	f.m.Store = testSecrets(t, f.m.cfg.SecretsDir)
	ends := time.Now().UTC().Add(60 * 24 * time.Hour).Truncate(time.Second)
	f.m.GitHubUser = gitHubWithRepos(t, ends.Format("2006-01-02 15:04:05 UTC"), `[{"full_name":"ada/shop-app"},{"full_name":"ada/shop-api"}]`, "")
	must(t, f.m.Store.Set(secretGitHubToken, "good"))
	must(t, f.m.GitHubUser.Check(context.Background(), "good"))

	if resp, _ := f.do("GET", "/api/keys", "", "", false); resp.StatusCode != 401 {
		t.Fatalf("the page Keys with no sign-in: %d", resp.StatusCode)
	}
	v, body := f.keys()
	if v.Store.Title != "built-in" || !v.Store.Encrypted || v.Store.Place != "On this computer, encrypted." || v.Store.Error != "" || v.Store.Count != 2 {
		t.Fatalf("the secret store: %+v", v.Store)
	}
	c := keyOf(t, v, signInSecret(wire.ProgramClaude))
	if c.Title != "Claude sign-in" || c.Kept != "store" || c.State != "ok" || c.Ends == nil || c.Since == nil || c.Page != "access" ||
		c.Who != "Each task of Claude, in its sandbox. A task can read it." || c.Warn != "" {
		t.Fatalf("the row of Claude: %+v", c)
	}
	g := keyOf(t, v, secretGitHubToken)
	if g.Title != "GitHub token" || g.Kept != "store" || g.State != "ok" || g.Ends == nil || !g.Ends.Equal(ends) || g.Page != "settings/setup" ||
		g.Who != "Each task gets it in its sandbox. 2 repositories." {
		t.Fatalf("the row of the GitHub token: %+v", g)
	}
	a := keyOf(t, v, "file:gh_pat_my-agent")
	if a.Kept != "file" || a.Title != "GitHub token of one agent: my-agent" {
		t.Fatalf("the row of the token file of an agent: %+v", a)
	}
	// The file claude_oauth_token is in the secrets folder, and the store has its token.
	if !slices.Contains(v.HandFiles, "claude_oauth_token") {
		t.Fatalf("files by hand: %v", v.HandFiles)
	}
	for _, secret := range []string{"good", "gh-tok", "cc-tok"} {
		if strings.Contains(body, `"`+secret) {
			t.Fatalf("the page Keys has a value (%q): %s", secret, body)
		}
	}
}

// Given a GitHub token that ends in 12 days and a Claude sign-in that is 350
// days old. Then each row says "ending", with a sentence for the first page
// of the portal. A token that GitHub refuses is "ended".
func TestKeysPageWarnsBeforeAKeyEnds(t *testing.T) {
	f := newPageFix(t)
	f.m.Store = testSecrets(t, "")
	now := time.Now().UTC()
	ends := now.Add(12*24*time.Hour + time.Hour).Truncate(time.Second)
	f.m.GitHubUser = gitHubWithRepos(t, ends.Format("2006-01-02 15:04:05 UTC"), `[{"full_name":"ada/shop-app"}]`, "")
	must(t, f.m.Store.Set(secretGitHubToken, "good"))
	must(t, f.m.GitHubUser.Check(context.Background(), "good"))
	putSecretAt(t, f.m.Store, signInSecret(wire.ProgramClaude), "sk-ant-oat01-x", now.Add(-350*24*time.Hour))

	v, _ := f.keys()
	g := keyOf(t, v, secretGitHubToken)
	if g.State != "ending" || g.Warn != "The GitHub token ends in 12 days. After that, your agents cannot push." || !strings.HasSuffix(g.Who, "1 repository.") {
		t.Fatalf("the row of the GitHub token: %+v", g)
	}
	c := keyOf(t, v, signInSecret(wire.ProgramClaude))
	if c.State != "ending" || !strings.HasPrefix(c.Warn, "The Claude sign-in ends in 1") {
		t.Fatalf("the row of Claude: %+v", c)
	}

	must(t, f.m.Store.Set(secretGitHubToken, "bad"))
	_ = f.m.GitHubUser.Check(context.Background(), "bad")
	v, _ = f.keys()
	if g := keyOf(t, v, secretGitHubToken); g.State != "ended" || !strings.HasPrefix(g.Warn, "GitHub refused the token.") {
		t.Fatalf("the row of a refused token: %+v", g)
	}

	// A token that the store cannot read is a fault, not "no token".
	breakSecret(t, f.m.Store, secretGitHubToken)
	v, _ = f.keys()
	if g := keyOf(t, v, secretGitHubToken); g.State != "fault" || g.Warn == "" {
		t.Fatalf("the row of a token that cannot be read: %+v", g)
	}
}

// The row of a tool says who can use its key, and for what.
func TestKeysPageSaysWhoUsesATool(t *testing.T) {
	f := newPageFix(t)
	f.m.Store = testSecrets(t, "")
	c, _, page := newConnectorAdmin(t)
	f.a.Connectors = c
	pageCall(t, "POST", page.URL+"/api/connectors/linear/key", `{"api_key":"k"}`)
	ctx := context.Background()
	for _, x := range []struct {
		level string
		a     Access
		want  string
	}{
		{ConnectorRead, Access{}, "No agent now. The agents that you select, through the broker: read actions only."},
		{ConnectorWrite, Access{Scopes: []AgentScope{{"multica", "app"}}}, "The agents that you selected, through the broker: read and write actions."},
		{ConnectorAll, Access{All: true}, "All agents, through the broker: all actions."},
	} {
		must(t, c.SetLevel("linear", x.level))
		must(t, c.SetAccess(ctx, "linear", x.a, nil))
		if k := keyOf(t, f.a.Keys(ctx), "connector:linear"); k.Who != x.want+" No sandbox has it." {
			t.Errorf("%s: %s", x.level, k.Who)
		}
	}
}

// The Macs and the task platforms keep their own tokens. The page Keys has a
// row for each, and says where it is kept.
func TestKeysPageHasTheKeysThatOthersKeep(t *testing.T) {
	f := newPageFix(t)
	f.m.Store = testSecrets(t, "")
	store := &MacStore{File: filepath.Join(t.TempDir(), "macs.json")}
	must(t, store.Put(MacSettings{Name: "studio", TokenSHA256: hashOf("t1")}))
	must(t, store.Put(MacSettings{Name: "box", OS: osLinux, TokenSHA256: hashOf("t2")}))
	must(t, store.Put(MacSettings{Name: "not-joined"}))
	f.a.MacJoin = &MacJoin{Macs: &MacService{Store: store}}
	v := f.a.Keys(context.Background())
	if k := keyOf(t, v, "machine:studio"); k.Kept != "machine" || k.Title != "Mac “studio”" || !strings.Contains(k.Who, "macOS jobs") {
		t.Fatalf("the row of the Mac: %+v", k)
	}
	if k := keyOf(t, v, "machine:box"); k.Title != "Linux machine “box”" || !strings.Contains(k.Who, "Linux jobs") {
		t.Fatalf("the row of the Linux machine: %+v", k)
	}
	if slices.ContainsFunc(v.Keys, func(k KeyView) bool { return k.ID == "machine:not-joined" }) {
		t.Fatal("a machine that did not join has a row")
	}
	b, _ := json.Marshal(v)
	if strings.Contains(string(b), hashOf("t1")) {
		t.Fatal("the page Keys has the SHA-256 of a machine token")
	}
	_ = os.Remove(store.File)
}
