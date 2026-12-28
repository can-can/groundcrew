package secretstore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testKey(b byte) []byte { return bytes.Repeat([]byte{b}, KeyBytes) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Each store must pass these: the rules of the interface Store.
func storeRules(t *testing.T, s Store) {
	t.Helper()
	if _, _, err := s.Get("github-token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get of no secret: %v", err)
	}
	v1, err := s.Put("github-token", []byte("one"))
	must(t, err)
	got, ver, err := s.Get("github-token")
	if err != nil || string(got) != "one" || ver != v1 {
		t.Fatalf("Get after Put = %q, %q, %v; want the value and the version %q", got, ver, err, v1)
	}
	// A second Put gives a new version, also for the same value.
	v2, err := s.Put("github-token", []byte("one"))
	must(t, err)
	if v2 == v1 {
		t.Fatal("the second Put gave the same version")
	}
	// PutIf with an old version changes nothing.
	if _, err := s.PutIf("github-token", []byte("old"), v1); !errors.Is(err, ErrChanged) {
		t.Fatalf("PutIf with an old version: %v", err)
	}
	if got, _, _ := s.Get("github-token"); string(got) != "one" {
		t.Fatalf("a refused PutIf changed the value to %q", got)
	}
	v3, err := s.PutIf("github-token", []byte("two"), v2)
	must(t, err)
	if got, ver, _ := s.Get("github-token"); string(got) != "two" || ver != v3 {
		t.Fatalf("Get after PutIf = %q, %q", got, ver)
	}
	// PutIf with no version is only for a name that the store does not have.
	if _, err := s.PutIf("github-token", []byte("x"), ""); !errors.Is(err, ErrChanged) {
		t.Fatalf("PutIf with no version on a secret that is there: %v", err)
	}
	if _, err := s.PutIf("signin-claude", []byte("c"), ""); err != nil {
		t.Fatalf("PutIf with no version on a new name: %v", err)
	}
	es, err := s.List()
	must(t, err)
	if len(es) != 2 || es[0].Name != "github-token" || es[1].Name != "signin-claude" || es[0].Version != v3 || es[0].Time.IsZero() {
		t.Fatalf("List = %+v", es)
	}
	// The largest value goes in, one more byte does not.
	big := bytes.Repeat([]byte("a"), MaxValue)
	if _, err := s.Put("big", big); err != nil {
		t.Fatalf("Put of 24 KB: %v", err)
	}
	if _, err := s.Put("big", append(big, 'a')); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Put of more than 24 KB: %v", err)
	}
	for _, name := range []string{"", "A", "a_b", "../x", "-a", "a-", "a.b", strings.Repeat("a", 65)} {
		if _, err := s.Put(name, []byte("v")); !errors.Is(err, ErrBadName) {
			t.Errorf("Put(%q): %v", name, err)
		}
		if _, _, err := s.Get(name); !errors.Is(err, ErrBadName) {
			t.Errorf("Get(%q): %v", name, err)
		}
		if err := s.Delete(name); !errors.Is(err, ErrBadName) {
			t.Errorf("Delete(%q): %v", name, err)
		}
	}
	must(t, s.Delete("github-token"))
	if _, _, err := s.Get("github-token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete: %v", err)
	}
	must(t, s.Delete("github-token")) // not an error
	if !s.Describe().Writable || s.Describe().Title == "" || s.Describe().Place == "" {
		t.Fatalf("Describe = %+v", s.Describe())
	}
}

func TestBuiltinStoreRules(t *testing.T) {
	t.Run("encrypted", func(t *testing.T) { storeRules(t, &Builtin{Dir: filepath.Join(t.TempDir(), "store"), Key: testKey(1)}) })
	t.Run("not encrypted", func(t *testing.T) { storeRules(t, &Builtin{Dir: filepath.Join(t.TempDir(), "store")}) })
}

// A second store behind the same interface passes the same rules.
func TestMemoryStoreRules(t *testing.T) { storeRules(t, &Memory{}) }

// Given the built-in store with a key. When it keeps a secret. Then no file
// of the store has the value, and the files are private.
func TestBuiltinFilesHaveNoPlainValue(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	s := &Builtin{Dir: dir, Key: testKey(1)}
	_, err := s.Put("github-token", []byte("github_pat_SECRETVALUE"))
	must(t, err)
	if !s.Describe().Encrypted {
		t.Fatal("Describe says: not encrypted")
	}
	des, err := os.ReadDir(dir)
	must(t, err)
	if len(des) != 1 {
		t.Fatalf("files: %v", des)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "github-token"))
	must(t, err)
	if bytes.Contains(raw, []byte("SECRETVALUE")) || bytes.Contains(raw, []byte("Z2l0aHViX3BhdF9TRUNSRVRWQUxVRQ")) {
		t.Fatalf("the file has the value: %s", raw)
	}
	for path, mode := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, "github-token"): 0o600} {
		fi, err := os.Stat(path)
		must(t, err)
		if fi.Mode().Perm() != mode {
			t.Fatalf("mode of %s = %o, want %o", path, fi.Mode().Perm(), mode)
		}
	}
}

// Given a secret of the store. When the store has no key, a different key, or
// the file was moved to a different name. Then the store gives ErrNoKey, and
// no value.
func TestBuiltinDoesNotOpenWithTheWrongKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	for name, s := range map[string]*Builtin{"no key": {Dir: dir}, "a different key": {Dir: dir, Key: testKey(2)}} {
		_, err := (&Builtin{Dir: dir, Key: testKey(1)}).Put("github-token", []byte("value"))
		must(t, err)
		if v, _, err := s.Get("github-token"); !errors.Is(err, ErrNoKey) || v != nil {
			t.Errorf("%s: Get = %q, %v", name, v, err)
		}
		// The owner gives the secret again: it works with the key of now.
		if _, err := s.Put("github-token", []byte("again")); err != nil {
			t.Errorf("%s: Put: %v", name, err)
		}
		if v, _, err := s.Get("github-token"); err != nil || string(v) != "again" {
			t.Errorf("%s: Get after Put = %q, %v", name, v, err)
		}
	}
	s := &Builtin{Dir: dir, Key: testKey(1)}
	_, err := s.Put("github-token", []byte("value"))
	must(t, err)
	must(t, os.Rename(filepath.Join(dir, "github-token"), filepath.Join(dir, "signin-claude")))
	if v, _, err := s.Get("signin-claude"); !errors.Is(err, ErrNoKey) || v != nil {
		t.Fatalf("a file with a different name: Get = %q, %v", v, err)
	}
}

// Given a store that had no key. When the key file is there at the next
// start. Then Seal encrypts each secret, with the same value and time.
func TestBuiltinSealEncryptsPlainSecrets(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	plain := &Builtin{Dir: dir, Now: func() time.Time { return at }}
	_, err := plain.Put("signin-claude", []byte("sk-PLAINVALUE"))
	must(t, err)
	s := &Builtin{Dir: dir, Key: testKey(1)}
	if n, err := s.Seal(); err != nil || n != 1 {
		t.Fatalf("Seal = %d, %v", n, err)
	}
	if n, err := s.Seal(); err != nil || n != 0 {
		t.Fatalf("the second Seal = %d, %v", n, err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "signin-claude"))
	if bytes.Contains(raw, []byte("c2stUExBSU5WQUxVRQ")) {
		t.Fatalf("the file has the value after Seal: %s", raw)
	}
	v, _, err := s.Get("signin-claude")
	if err != nil || string(v) != "sk-PLAINVALUE" {
		t.Fatalf("Get after Seal = %q, %v", v, err)
	}
	if es, _ := s.List(); len(es) != 1 || !es[0].Time.Equal(at) {
		t.Fatalf("List after Seal = %+v, want the time %v", es, at)
	}
}

func TestReadKey(t *testing.T) {
	dir := t.TempDir()
	if k, err := ReadKey(filepath.Join(dir, "none")); k != nil || err != nil {
		t.Fatalf("no file: %v, %v", k, err)
	}
	good := filepath.Join(dir, "store_key")
	must(t, os.WriteFile(good, []byte(strings.Repeat("ab", 32)+"\n"), 0o600))
	if k, err := ReadKey(good); err != nil || len(k) != KeyBytes {
		t.Fatalf("a good file: %d bytes, %v", len(k), err)
	}
	bad := filepath.Join(dir, "bad")
	must(t, os.WriteFile(bad, []byte("SECRET-not-hex"), 0o600))
	if k, err := ReadKey(bad); err == nil || k != nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("a bad file: %v, %v", k, err)
	}
}

// Given the plain file of an older version of the broker. When the store
// takes it. Then the store has the value with the time of the file, the file
// stays and gets each new value, and DropOld removes it.
func TestBuiltinKeepsTheFilesOfAnOlderVersionUntilDropOld(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "codex.json")
	must(t, os.WriteFile(old, []byte(`{"refresh":"r1"}`), 0o600))
	at := time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)
	must(t, os.Chtimes(old, at, at))
	s := &Builtin{Dir: filepath.Join(root, "store"), Key: testKey(1)}
	if took, err := s.KeepOld("signin-codex", old); err != nil || !took {
		t.Fatalf("KeepOld = %t, %v", took, err)
	}
	v, _, err := s.Get("signin-codex")
	if err != nil || string(v) != `{"refresh":"r1"}` {
		t.Fatalf("Get = %q, %v", v, err)
	}
	if es, _ := s.List(); len(es) != 1 || !es[0].Time.Equal(at) {
		t.Fatalf("List = %+v, want the time of the file", es)
	}
	// A renewed sign-in goes to the old file too.
	_, err = s.Put("signin-codex", []byte(`{"refresh":"r2"}`))
	must(t, err)
	if b, _ := os.ReadFile(old); string(b) != `{"refresh":"r2"}` {
		t.Fatalf("the old file = %q, want the new value", b)
	}
	// The next start: the store has the secret, and takes nothing.
	s2 := &Builtin{Dir: s.Dir, Key: testKey(1)}
	if took, err := s2.KeepOld("signin-codex", old); err != nil || took {
		t.Fatalf("the second KeepOld = %t, %v", took, err)
	}
	// The older version ran again and renewed the sign-in: the store takes
	// the newer value.
	must(t, os.WriteFile(old, []byte(`{"refresh":"r3"}`), 0o600))
	later := time.Now().Add(time.Hour)
	must(t, os.Chtimes(old, later, later))
	s3 := &Builtin{Dir: s.Dir, Key: testKey(1)}
	if took, err := s3.KeepOld("signin-codex", old); err != nil || !took {
		t.Fatalf("KeepOld after the older version ran = %t, %v", took, err)
	}
	if v, _, _ := s3.Get("signin-codex"); string(v) != `{"refresh":"r3"}` {
		t.Fatalf("Get = %q, want the value of the older version", v)
	}
	if n, err := s3.DropOld(); err != nil || n != 1 {
		t.Fatalf("DropOld = %d, %v", n, err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the old file is there after DropOld: %v", err)
	}
	// After DropOld a Put does not make the old file again.
	_, err = s3.Put("signin-codex", []byte(`{"refresh":"r4"}`))
	must(t, err)
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a Put made the old file again: %v", err)
	}
}

// Two files of an older version make one secret (a certificate and its key).
// A file that is not there gives nothing. Delete removes the old files too.
func TestBuiltinKeepOldWithTwoFilesAndDelete(t *testing.T) {
	root := t.TempDir()
	cert, key := filepath.Join(root, "cert.pem"), filepath.Join(root, "key.pem")
	s := &Builtin{Dir: filepath.Join(root, "store"), Key: testKey(1)}
	must(t, os.WriteFile(cert, []byte("CERT\n"), 0o600))
	if took, err := s.KeepOld("machines-cert", cert, key); err != nil || took {
		t.Fatalf("KeepOld with one file of two = %t, %v", took, err)
	}
	must(t, os.WriteFile(key, []byte("KEY\n"), 0o600))
	if took, err := s.KeepOld("machines-cert", cert, key); err != nil || !took {
		t.Fatalf("KeepOld = %t, %v", took, err)
	}
	if v, _, _ := s.Get("machines-cert"); string(v) != "CERT\nKEY\n" {
		t.Fatalf("Get = %q", v)
	}
	must(t, s.Delete("machines-cert"))
	for _, p := range []string{cert, key} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s is there after Delete: %v", p, err)
		}
	}
	// DropOld does not remove the file of a secret that the store does not have.
	only := filepath.Join(root, "only")
	must(t, os.WriteFile(only, []byte(" \n"), 0o600)) // empty: the store takes nothing
	if took, _ := s.KeepOld("github-token", only); took {
		t.Fatal("KeepOld took an empty file")
	}
	if n, err := s.DropOld(); err != nil || n != 0 {
		t.Fatalf("DropOld = %d, %v", n, err)
	}
	if _, err := os.Stat(only); err != nil {
		t.Fatalf("DropOld removed a file that is the only copy: %v", err)
	}
}

// Given a plain file of an older version, and a store that has the secret.
// When the key file is a different one, or it is not there. Then DropOld
// leaves the plain file: it is the only copy that can be read. With the good
// key, DropOld removes it.
func TestBuiltinDropOldLeavesAFileThatTheStoreCannotReplace(t *testing.T) {
	root := t.TempDir()
	old, dir := filepath.Join(root, "codex.json"), filepath.Join(root, "store")
	must(t, os.WriteFile(old, []byte("SIGN-IN"), 0o600))
	if took, err := (&Builtin{Dir: dir, Key: testKey(1)}).KeepOld("signin-codex", old); err != nil || !took {
		t.Fatalf("KeepOld = %t, %v", took, err)
	}
	for name, key := range map[string][]byte{"a different key": testKey(2), "no key": nil} {
		s := &Builtin{Dir: dir, Key: key}
		if _, err := s.KeepOld("signin-codex", old); !errors.Is(err, ErrNoKey) {
			t.Fatalf("%s: KeepOld gave %v", name, err)
		}
		if n, err := s.DropOld(); n != 0 || !errors.Is(err, ErrNoKey) || strings.Contains(err.Error(), "SIGN-IN") {
			t.Fatalf("%s: DropOld = %d, %v; want 0 files and the cause", name, n, err)
		}
		if v, err := os.ReadFile(old); err != nil || string(v) != "SIGN-IN" {
			t.Fatalf("%s: the plain file = %q, %v", name, v, err)
		}
	}
	s := &Builtin{Dir: dir, Key: testKey(1)}
	if _, err := s.KeepOld("signin-codex", old); err != nil {
		t.Fatal(err)
	}
	if n, err := s.DropOld(); err != nil || n != 1 {
		t.Fatalf("DropOld with the good key = %d, %v", n, err)
	}
}

// OldSince tells when the store took the first plain file. A start later does
// not change it, so an update each day does not keep the plain files for
// always. When the older version ran again and the store took its value, the
// time starts again. With no plain files there is no time.
func TestBuiltinOldSince(t *testing.T) {
	root := t.TempDir()
	old, dir := filepath.Join(root, "codex.json"), filepath.Join(root, "store")
	start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	since := func(at time.Time, fresh bool) (time.Time, bool) {
		t.Helper()
		s := &Builtin{Dir: dir, Key: testKey(1), Now: func() time.Time { return at }}
		if _, err := s.KeepOld("signin-codex", old); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.OldSince(fresh)
		must(t, err)
		return got, ok
	}
	if _, ok := since(start, false); ok {
		t.Fatal("a time with no plain files")
	}
	must(t, os.WriteFile(old, []byte("SIGN-IN"), 0o600))
	if got, ok := since(start, true); !ok || !got.Equal(start) {
		t.Fatalf("the first start: %v, %t", got, ok)
	}
	if got, ok := since(start.Add(5*time.Hour), false); !ok || !got.Equal(start) {
		t.Fatalf("a start later: %v, %t; want the first time", got, ok)
	}
	again := start.Add(48 * time.Hour)
	if got, ok := since(again, true); !ok || !got.Equal(again) {
		t.Fatalf("after the older version ran: %v, %t; want the time of this start", got, ok)
	}
	s := &Builtin{Dir: dir, Key: testKey(1)}
	if _, err := s.KeepOld("signin-codex", old); err != nil {
		t.Fatal(err)
	}
	if es, err := s.List(); err != nil || len(es) != 1 {
		t.Fatalf("the time is not a secret of the store: %+v, %v", es, err)
	}
	if n, err := s.DropOld(); err != nil || n != 1 {
		t.Fatalf("DropOld = %d, %v", n, err)
	}
	if des, _ := os.ReadDir(dir); len(des) != 1 {
		t.Fatalf("DropOld left the time: %v", des)
	}
}
