package broker

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

func writeAged(t *testing.T, path, data string, at time.Time) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o700))
	must(t, os.WriteFile(path, []byte(data), 0o600))
	must(t, os.Chtimes(path, at, at))
}

// Given a file that a person put in the secrets folder. When a part of the
// broker reads the secret. Then the secret store has the content, with the
// time of the file. A changed file is taken again. An empty file, or a file
// that the person deleted, changes nothing.
func TestSecretStoreTakesAFileByHand(t *testing.T) {
	hand := t.TempDir()
	s := testSecrets(t, hand)
	name := signInSecret(wire.ProgramClaude)
	file := filepath.Join(hand, "claude_oauth_token")
	if _, err := s.Get(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no file: %v", err)
	}
	old := time.Now().Add(-100 * 24 * time.Hour).Truncate(time.Second)
	writeAged(t, file, "token-1\n", old)
	if v, err := s.Get(name); err != nil || v != "token-1" {
		t.Fatalf("after the first file: %q, %v", v, err)
	}
	if at, ok := s.Time(name); !ok || !at.Equal(old) {
		t.Fatalf("time of the secret = %v, %t; want the time of the file %v", at, ok, old)
	}
	if !s.FromHand(name) || !slices.Equal(s.HandCopies(), []string{"claude_oauth_token"}) {
		t.Fatalf("FromHand = %t, HandCopies = %v", s.FromHand(name), s.HandCopies())
	}
	// The value is in the store, and the store is not plain text.
	dir := s.Store.(*secretstore.Builtin).Dir
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || bytes.Contains(raw, []byte("token-1")) {
		t.Fatalf("the file of the store: %v, has the value: %t", err, bytes.Contains(raw, []byte("token-1")))
	}
	writeAged(t, file, "token-2\n", old.Add(time.Hour))
	if v, _ := s.Get(name); v != "token-2" {
		t.Fatalf("after a changed file: %q", v)
	}
	writeAged(t, file, "\n", time.Now())
	if v, _ := s.Get(name); v != "token-2" {
		t.Fatalf("after an empty file: %q", v)
	}
	must(t, os.Remove(file))
	if v, _ := s.Get(name); v != "token-2" {
		t.Fatalf("after the person deleted the file: %q", v)
	}
	if s.FromHand(name) || len(s.HandCopies()) != 0 {
		t.Fatalf("with no file: FromHand = %t, HandCopies = %v", s.FromHand(name), s.HandCopies())
	}
}

// Given a GitHub token from the portal, and a file gh_pat by hand. When the
// broker looks at the file the first time. Then the token of the portal
// stays (the rule before the secret store). When the person changes the file,
// or removes the token in the portal, the store takes the file.
func TestSecretStoreKeepsThePortalTokenAtTheFirstLook(t *testing.T) {
	hand := t.TempDir()
	s := testSecrets(t, hand)
	must(t, s.Set(secretGitHubToken, "from-portal"))
	file := filepath.Join(hand, "gh_pat")
	writeAged(t, file, "from-file\n", time.Now().Add(time.Hour)) // newer than the portal token
	if v, _ := s.Get(secretGitHubToken); v != "from-portal" {
		t.Fatalf("at the first look: %q", v)
	}
	if s.FromHand(secretGitHubToken) {
		t.Fatal("FromHand is true for a token of the portal")
	}
	// The store does not need the file: the person can delete it.
	if !slices.Equal(s.HandCopies(), []string{"gh_pat"}) {
		t.Fatalf("HandCopies = %v", s.HandCopies())
	}
	must(t, s.Delete(secretGitHubToken))
	if v, _ := s.Get(secretGitHubToken); v != "from-file" || !s.FromHand(secretGitHubToken) {
		t.Fatalf("after Remove in the portal: %q, FromHand %t", v, s.FromHand(secretGitHubToken))
	}
	must(t, s.Set(secretGitHubToken, "from-portal-2"))
	if v, _ := s.Get(secretGitHubToken); v != "from-portal-2" {
		t.Fatalf("a new token of the portal: %q", v)
	}
	writeAged(t, file, "from-file-2\n", time.Now().Add(2*time.Hour))
	if v, _ := s.Get(secretGitHubToken); v != "from-file-2" {
		t.Fatalf("after a changed file: %q", v)
	}
}

// Given a Claude sign-in from the portal, and a file by hand. At the first
// look, the newer one of the two stays (the rule before the secret store).
func TestSecretStoreKeepsTheNewerSignInAtTheFirstLook(t *testing.T) {
	name := signInSecret(wire.ProgramClaude)
	now := time.Now().Truncate(time.Second)
	for _, c := range []struct {
		title    string
		fileTime time.Time
		want     string
	}{
		{"the file is older", now.Add(-time.Hour), "from-portal"},
		{"the file is newer", now.Add(time.Hour), "from-file"},
	} {
		hand := t.TempDir()
		s := testSecrets(t, hand)
		putSecretAt(t, s, name, "from-portal", now)
		writeAged(t, filepath.Join(hand, "claude_oauth_token"), "from-file\n", c.fileTime)
		if v, _ := s.Get(name); v != c.want {
			t.Errorf("%s: %q, want %q", c.title, v, c.want)
		}
	}
}

// Given a file by hand that the store took, and then a newer sign-in from the
// portal. When the broker starts again. Then the sign-in of the portal stays:
// the store knows that it took this file before.
func TestSecretStoreDoesNotTakeAFileAgainAfterAStart(t *testing.T) {
	hand, marks := t.TempDir(), filepath.Join(t.TempDir(), "hand")
	st := &secretstore.Builtin{Dir: filepath.Join(t.TempDir(), "store"), Key: bytes.Repeat([]byte{7}, secretstore.KeyBytes)}
	name := signInSecret(wire.ProgramClaude)
	writeAged(t, filepath.Join(hand, "claude_oauth_token"), "from-file\n", time.Now().Add(-time.Hour))
	first := NewSecrets(st, hand, marks, nil)
	if v, _ := first.Get(name); v != "from-file" {
		t.Fatalf("the first broker: %q", v)
	}
	must(t, first.Set(name, "from-portal"))
	// The file is "newer" now, but its content is the same.
	later := time.Now().Add(time.Hour)
	must(t, os.Chtimes(filepath.Join(hand, "claude_oauth_token"), later, later))
	second := NewSecrets(st, hand, marks, nil)
	if v, _ := second.Get(name); v != "from-portal" {
		t.Fatalf("the next broker: %q, want the sign-in of the portal", v)
	}
	// The mark has no part of the token.
	b, err := os.ReadFile(filepath.Join(marks, "claude_oauth_token.sha256"))
	if err != nil || strings.Contains(string(b), "from-file") {
		t.Fatalf("the mark file: %q, %v", b, err)
	}
}

// The LoginService takes the files by hand of its programs with its own
// rules, so the secret store leaves them alone.
func TestSecretStoreLeavesTheFilesOfManagedProgramsAlone(t *testing.T) {
	hand := t.TempDir()
	st := &secretstore.Memory{}
	managed := map[string]bool{wire.ProgramCodex: true, wire.ProgramGrok: true}
	s := NewSecrets(st, hand, "", managed)
	writeAged(t, filepath.Join(hand, "grok_auth.json"), `{"k":"v"}`, time.Now())
	writeAged(t, filepath.Join(hand, "agy_auth.json"), `{"a":"b"}`, time.Now())
	es, err := s.Entries()
	must(t, err)
	if len(es) != 1 || es[0].Name != signInSecret(wire.ProgramAgy) {
		t.Fatalf("the store took: %+v, want only the sign-in of agy", es)
	}
}

func TestNilSecretStoreIsEmpty(t *testing.T) {
	var s *Secrets
	if _, err := s.Get(secretGitHubToken); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get: %v", err)
	}
	must(t, s.Delete(secretGitHubToken))
	if err := s.Set(secretGitHubToken, "x"); err == nil {
		t.Fatal("Set on no store gave no error")
	}
	if es, err := s.Entries(); es != nil || err != nil {
		t.Fatalf("Entries: %v, %v", es, err)
	}
	if _, ok := s.Time(secretGitHubToken); ok || s.FromHand(secretGitHubToken) || s.HandCopies() != nil || s.AudioKey() != "" {
		t.Fatal("a nil store has a secret")
	}
	s.Reload()
	if s.Describe().Writable {
		t.Fatal("a nil store says that it can write")
	}
}

// oldLoginStore makes the files of a broker before the secret store.
func oldLoginStore(t *testing.T) (dir string, at time.Time) {
	t.Helper()
	dir = t.TempDir()
	at = time.Now().Add(-40 * 24 * time.Hour).Truncate(time.Second)
	for name, data := range map[string]string{
		"claude.token":            "OLD-claude-token\n",
		"agy_auth.json":           `{"token":{"refresh_token":"OLD-agy-refresh"}}`,
		"codex.json":              `{"refresh":"OLD-codex-refresh"}`,
		"codex.state":             `{"status":"ok"}`,
		"codex.seed.sha256":       "abc\n",
		"grok.json":               `{"refresh":"OLD-grok-refresh"}`,
		"mobbin.json":             `{"refresh_token":"OLD-mobbin-refresh"}`,
		"secrets/gh_pat":          "OLD-github-token\n",
		"secrets/github_proxy_ca": "OLD-CA-CERT\nOLD-CA-KEY\n",
		"hosts/hosts_cert.pem":    "OLD-MAC-CERT\n",
		"hosts/hosts_key.pem":     "OLD-MAC-KEY\n",
	} {
		writeAged(t, filepath.Join(dir, filepath.FromSlash(name)), data, at)
	}
	return dir, at
}

// Given the login store of a broker before the secret store. When the new
// broker starts. Then the secret store has each secret, encrypted, with the
// time of its file. The old files stay for a return to the older version, and
// DropOld removes them.
func TestTakeOldSecrets(t *testing.T) {
	old, at := oldLoginStore(t)
	st := &secretstore.Builtin{Dir: filepath.Join(old, "store"), Key: bytes.Repeat([]byte{7}, secretstore.KeyBytes)}
	managed := map[string]bool{wire.ProgramCodex: true, wire.ProgramGrok: true}
	took, err := TakeOldSecrets(st, old, managed)
	must(t, err)
	want := []string{secretGitHubCA, secretGitHubToken, secretMachinesCert, secretMobbin, "signin-agy", "signin-claude", "signin-codex", "signin-grok"}
	if !slices.Equal(took, want) {
		t.Fatalf("took %v, want %v", took, want)
	}
	s := NewSecrets(st, "", "", managed)
	for name, wantValue := range map[string]string{
		secretGitHubToken:  "OLD-github-token",
		secretGitHubCA:     "OLD-CA-CERT\nOLD-CA-KEY",
		secretMachinesCert: "OLD-MAC-CERT\nOLD-MAC-KEY",
		secretMobbin:       `{"refresh_token":"OLD-mobbin-refresh"}`,
		"signin-claude":    "OLD-claude-token",
		"signin-agy":       `{"token":{"refresh_token":"OLD-agy-refresh"}}`,
		"signin-codex":     `{"refresh":"OLD-codex-refresh"}`,
		"signin-grok":      `{"refresh":"OLD-grok-refresh"}`,
	} {
		if v, err := s.Get(name); err != nil || v != wantValue {
			t.Errorf("%s = %q, %v; want %q", name, v, err, wantValue)
		}
		if got, ok := s.Time(name); !ok || !got.Equal(at) {
			t.Errorf("time of %s = %v, want the time of its file %v", name, got, at)
		}
	}
	// No file of the store has a value.
	des, err := os.ReadDir(st.Dir)
	must(t, err)
	for _, de := range des {
		raw, err := os.ReadFile(filepath.Join(st.Dir, de.Name()))
		must(t, err)
		if bytes.Contains(raw, []byte("OLD-")) {
			t.Errorf("the file %s of the store has a value in plain text", de.Name())
		}
	}
	// A second start takes nothing.
	if took, err := TakeOldSecrets(st, old, managed); err != nil || len(took) != 0 {
		t.Fatalf("the second start took %v, %v", took, err)
	}
	// The older version can start again: its files are there.
	if b, _ := os.ReadFile(filepath.Join(old, "codex.json")); string(b) != `{"refresh":"OLD-codex-refresh"}` {
		t.Fatalf("the old file of codex: %q", b)
	}
	n, err := st.DropOld()
	if err != nil || n != 9 {
		t.Fatalf("DropOld = %d, %v; want 9 files", n, err)
	}
	var left []string
	must(t, filepath.WalkDir(old, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !strings.HasPrefix(p, st.Dir) {
			rel, _ := filepath.Rel(old, p)
			left = append(left, filepath.ToSlash(rel))
		}
		return err
	}))
	// What is not a secret stays: the state of a sign-in and the mark of its file.
	if !slices.Equal(left, []string{"codex.seed.sha256", "codex.state"}) {
		t.Fatalf("files after DropOld: %v", left)
	}
	if v, _ := s.Get("signin-codex"); v != `{"refresh":"OLD-codex-refresh"}` {
		t.Fatalf("after DropOld the store has %q", v)
	}
}

// Given a login service with the secret store. When the owner gives a login
// and the broker renews it. Then the current login is in the secret store
// only, not in a plain file of the login store.
func TestLoginServiceKeepsTheLoginInTheSecretStore(t *testing.T) {
	e := newLsEnv(t)
	st := &secretstore.Builtin{Dir: filepath.Join(e.store, "store"), Key: bytes.Repeat([]byte{7}, secretstore.KeyBytes)}
	s := NewSecrets(st, e.secrets, "", e.svc.Managed)
	e.svc.UseStore(s)
	e.answer(e.newGrok(), nil)
	sec := e.grok(-time.Minute) // it ended: the first Access renews it
	e.putSecret("grok_auth.json", sec)
	got, err := e.access("grok")
	must(t, err)
	lsHas(t, got, "new-grok-key", true)
	lsHas(t, got, "new-grok-refresh", false)
	cur, err := s.Read("signin-grok")
	if err != nil || !strings.Contains(string(cur), "new-grok-refresh") {
		t.Fatalf("the secret store lacks the renewed login: %v", err)
	}
	if _, err := os.Stat(filepath.Join(e.store, "grok.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a plain login file is in the login store: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(st.Dir, "signin-grok"))
	if bytes.Contains(raw, []byte("new-grok-refresh")) {
		t.Fatal("the file of the store has the renew token in plain text")
	}
	// The state and the mark of the file by hand are not secrets: they stay files.
	if e.state().Status != "ok" || strings.TrimSpace(e.readStore("grok.seed.sha256")) != sumHex(sec) {
		t.Fatalf("state %+v, seed %q", e.state(), e.readStore("grok.seed.sha256"))
	}
	if cur, ok := e.svc.Current("grok"); !ok || !strings.Contains(string(cur), "new-grok-key") {
		t.Fatalf("Current: %q, %t", cur, ok)
	}
	// The next broker reads the same login, and does not renew it again.
	e2 := NewLoginService(e.store, e.secrets, []string{"grok", "codex"})
	e2.Now, e2.Renew = e.svc.Now, e.svc.Renew
	e2.UseStore(NewSecrets(st, e.secrets, "", e2.Managed))
	asked := e.reqs.Load()
	if got, err := e2.Access(t.Context(), "grok"); err != nil || !strings.Contains(string(got), "new-grok-key") {
		t.Fatalf("the next broker: %q, %v", got, err)
	}
	if e.reqs.Load() != asked {
		t.Fatal("the next broker renewed the login again")
	}
	// A sign-in in the portal replaces it.
	must(t, e2.Install("grok", e.grok(2*time.Hour)))
	if cur, _, _ := s.Store.Get("signin-grok"); !bytes.Contains(cur, []byte(lcGrokRefresh)) {
		t.Fatal("Install did not write the secret store")
	}
}

// Given an update from a broker before the secret store. When the new broker
// renews a login, and then the update goes back to the older version. Then
// the file of the older version has the renewed login: the old renew token is
// dead.
func TestRenewedLoginGoesToTheOldFileForAReturn(t *testing.T) {
	e := newLsEnv(t)
	must(t, os.MkdirAll(e.store, 0o700))
	must(t, os.WriteFile(filepath.Join(e.store, "grok.json"), e.grok(10*time.Minute), 0o600))
	st := &secretstore.Builtin{Dir: filepath.Join(e.store, "store"), Key: bytes.Repeat([]byte{7}, secretstore.KeyBytes)}
	if took, err := TakeOldSecrets(st, e.store, e.svc.Managed); err != nil || !slices.Equal(took, []string{"signin-grok"}) {
		t.Fatalf("took %v, %v", took, err)
	}
	e.svc.UseStore(NewSecrets(st, e.secrets, "", e.svc.Managed))
	e.answer(e.newGrok(), nil)
	e.tick()
	if !strings.Contains(e.readStore("grok.json"), "new-grok-refresh") {
		t.Fatal("the file of the older version lacks the renewed login")
	}
	if _, err := st.DropOld(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.store, "grok.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the plain file is there after DropOld: %v", err)
	}
	if cur, ok := e.svc.Current("grok"); !ok || !strings.Contains(string(cur), "new-grok-key") {
		t.Fatalf("after DropOld: %q, %t", cur, ok)
	}
}

// The sign-in of Mobbin is in the secret store, and the next broker reads it.
func TestMobbinLoginIsInTheSecretStore(t *testing.T) {
	store := testSecrets(t, "")
	a := &MobbinService{Agents: []string{"mia"}, Store: store}
	a.mu.Lock()
	must(t, a.load())
	a.login = mobbinLogin{Refresh: "mobbin-refresh-secret", Connected: time.Now()}
	a.save()
	dirty := a.dirty
	a.mu.Unlock()
	if dirty {
		t.Fatal("the login was not saved")
	}
	if v, err := store.Get(secretMobbin); err != nil || !strings.Contains(v, "mobbin-refresh-secret") {
		t.Fatalf("the secret store: %v", err)
	}
	b := &MobbinService{Agents: []string{"mia"}, Store: store}
	b.mu.Lock()
	err := b.load()
	got := b.login.Refresh
	b.mu.Unlock()
	if err != nil || got != "mobbin-refresh-secret" {
		t.Fatalf("the next broker: %q, %v", got, err)
	}
	if b.view().State != "ok" {
		t.Fatalf("view: %+v", b.view())
	}
}

// The certificate that the broker makes for the Macs is in the secret store,
// with its key. The next broker has the same one. The files of
// scripts/add-mac.sh win.
func TestHostsCertIsInTheSecretStore(t *testing.T) {
	store := testSecrets(t, "")
	dir := t.TempDir()
	first, err := loadHostsCert("", "", dir, store)
	must(t, err)
	if v, err := store.Get(secretMachinesCert); err != nil || !strings.Contains(v, "PRIVATE KEY") || !strings.Contains(v, "CERTIFICATE") {
		t.Fatalf("the secret store: %v", err)
	}
	if des, _ := os.ReadDir(dir); len(des) != 0 {
		t.Fatalf("files in the folder: %v", des)
	}
	store.Reload()
	second, err := loadHostsCert("", "", dir, store)
	must(t, err)
	if !bytes.Equal(first.Certificate[0], second.Certificate[0]) {
		t.Fatal("a new certificate at the next start")
	}
	// The files by hand win.
	other := t.TempDir()
	hand, err := loadHostsCert("", "", other, nil)
	must(t, err)
	got, err := loadHostsCert(filepath.Join(other, "hosts_cert.pem"), filepath.Join(other, "hosts_key.pem"), dir, store)
	must(t, err)
	if !bytes.Equal(got.Certificate[0], hand.Certificate[0]) {
		t.Fatal("the certificate of the files was not used")
	}
	// A certificate in the store that cannot be read is an error with no key text.
	must(t, store.Set(secretMachinesCert, "-----BEGIN PRIVATE KEY-----\nSECRETKEYTEXT\n"))
	if _, err := loadHostsCert("", "", dir, store); err == nil || strings.Contains(err.Error(), "SECRETKEYTEXT") {
		t.Fatalf("a bad certificate in the store: %v", err)
	}
}
