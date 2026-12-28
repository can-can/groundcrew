package filestore

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestSecretStoreSetGetDelete(t *testing.T) {
	s := &Secrets{Dir: filepath.Join(t.TempDir(), "secrets")}
	must(t, s.Set("gh_pat", "x"))
	if v, err := s.Get("gh_pat"); err != nil || v != "x" {
		t.Fatalf("Get = %q, %v", v, err)
	}
	for path, mode := range map[string]os.FileMode{s.Dir: 0o700, filepath.Join(s.Dir, "gh_pat"): 0o600} {
		fi, err := os.Stat(path)
		must(t, err)
		if fi.Mode().Perm() != mode {
			t.Fatalf("mode of %s = %o, want %o", path, fi.Mode().Perm(), mode)
		}
	}
	// A second Set replaces the value and leaves no temporary file.
	must(t, s.Set("gh_pat", " y \n"))
	if v, err := s.Get("gh_pat"); err != nil || v != "y" {
		t.Fatalf("Get = %q, %v", v, err)
	}
	if e, err := os.ReadDir(s.Dir); err != nil || len(e) != 1 {
		t.Fatalf("files in the store: %v, %v", e, err)
	}
	must(t, s.Delete("gh_pat"))
	if _, err := s.Get("gh_pat"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get after Delete: %v", err)
	}
	// Delete of a name that the store does not have changes nothing.
	must(t, s.Delete("gh_pat"))
}

func TestSecretStoreRefusesBadNames(t *testing.T) {
	root := t.TempDir()
	s := &Secrets{Dir: filepath.Join(root, "secrets")}
	for _, name := range []string{"../x", "", "A", "a-b", "a.tmp", "a2345678901234567890123456789012345678901"} {
		if err := s.Set(name, "v"); err == nil {
			t.Errorf("Set(%q) gave no error", name)
		}
		if _, err := s.Get(name); err == nil {
			t.Errorf("Get(%q) gave no error", name)
		}
		if err := s.Delete(name); err == nil {
			t.Errorf("Delete(%q) gave no error", name)
		}
	}
	if e, err := os.ReadDir(root); err != nil || len(e) != 0 {
		t.Fatalf("the store wrote files: %v, %v", e, err)
	}
}

func TestNilSecretStoreIsEmpty(t *testing.T) {
	var s *Secrets
	if _, err := s.Get("gh_pat"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Get: %v", err)
	}
	must(t, s.Delete("gh_pat"))
	if err := s.Set("gh_pat", "x"); err == nil {
		t.Fatal("Set on no store gave no error")
	}
}
