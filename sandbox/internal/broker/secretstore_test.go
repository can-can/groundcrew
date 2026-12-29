package broker

import (
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

func TestStoreValueWinsOverTheFile(t *testing.T) {
	m, _ := newTestManager(t, &fakeSandboxes{})
	writeSharedGHPat(t, m, "file")
	m.Store = testSecrets(t, m.cfg.SecretsDir)
	must(t, m.Store.Set(secretGitHubToken, "store"))
	if v := m.GHTokenFor(key.Key{Platform: key.PlatformMultica, Agent: "a"}, "a", "o/r"); v != "store" {
		t.Fatalf("with a stored value: %q", v)
	}
	// The token of one agent is a file in the secrets folder.
	if v := m.GHTokenFor(testKey, "My Agent", "o/r"); v != "gh-tok" {
		t.Fatalf("token file of the agent: %q", v)
	}
	// An empty value is no value.
	must(t, m.Store.Set(secretGitHubToken, " \n"))
	if v := m.GHTokenFor(key.Key{Platform: key.PlatformMultica, Agent: "a"}, "a", "o/r"); v != "file" {
		t.Fatalf("with an empty stored value: %q", v)
	}
	must(t, m.Store.Set(secretGitHubToken, "store"))
	must(t, m.Store.Delete(secretGitHubToken))
	if v := m.GHTokenFor(key.Key{Platform: key.PlatformMultica, Agent: "a"}, "a", "o/r"); v != "file" {
		t.Fatalf("after Delete: %q", v)
	}
}

// A secret of the store that the broker cannot read is an error: the broker
// must not use the older file in its place.
func TestUnreadableStoreValueIsAnError(t *testing.T) {
	m, _ := newTestManager(t, &fakeSandboxes{})
	writeSharedGHPat(t, m, "file")
	m.Store = testSecrets(t, m.cfg.SecretsDir)
	breakSecret(t, m.Store, secretGitHubToken)
	if v, err := m.ghToken(key.Key{}, ""); err == nil {
		t.Fatalf("ghToken = %q with no error", v)
	}
}
