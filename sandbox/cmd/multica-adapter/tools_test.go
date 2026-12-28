package main

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func inodeOf(t *testing.T, path string) uint64 {
	t.Helper()
	fi, err := os.Stat(path)
	must(t, err)
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("stat_t not available for %s", path)
	}
	return st.Ino
}

func TestSyncTools(t *testing.T) {
	src := t.TempDir()
	dst := filepath.Join(t.TempDir(), "bin")
	srcFile := filepath.Join(src, "multica")
	dstFile := filepath.Join(dst, "multica")
	must(t, os.WriteFile(srcFile, []byte("multica-v1"), 0o644))

	// First copy creates the file with mode 0755.
	must(t, syncTools(src, dst))
	fi, err := os.Stat(dstFile)
	must(t, err)
	if fi.Mode().Perm() != 0o755 {
		t.Errorf("mode = %#o, want 0755", fi.Mode().Perm())
	}
	got, err := os.ReadFile(dstFile)
	must(t, err)
	if string(got) != "multica-v1" {
		t.Errorf("content = %q, want multica-v1", got)
	}

	// Second start with the same file does not write it again (same inode and mtime).
	oldTime := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	must(t, os.Chtimes(dstFile, oldTime, oldTime))
	ino1 := inodeOf(t, dstFile)
	must(t, syncTools(src, dst))
	fi, err = os.Stat(dstFile)
	must(t, err)
	if ino2 := inodeOf(t, dstFile); ino2 != ino1 || !fi.ModTime().Equal(oldTime) {
		t.Errorf("unchanged file was rewritten: ino %d->%d, mtime %v->%v", ino1, ino2, oldTime, fi.ModTime())
	}

	// A running sandbox that has the old binary open keeps reading it while a
	// changed file is replaced atomically with mode 0755.
	openOld, err := os.Open(dstFile)
	must(t, err)
	defer openOld.Close()
	must(t, os.WriteFile(srcFile, []byte("multica-v2-longer"), 0o644))
	must(t, syncTools(src, dst))
	fi, err = os.Stat(dstFile)
	must(t, err)
	if ino3 := inodeOf(t, dstFile); ino3 == ino1 || fi.Mode().Perm() != 0o755 {
		t.Errorf("changed file not replaced cleanly: ino %d (was %d), mode %#o", ino3, ino1, fi.Mode().Perm())
	}
	got, err = os.ReadFile(dstFile)
	must(t, err)
	if string(got) != "multica-v2-longer" {
		t.Errorf("new content = %q", got)
	}
	oldBytes, err := io.ReadAll(openOld)
	must(t, err)
	if string(oldBytes) != "multica-v1" {
		t.Errorf("open fd saw %q, want multica-v1", oldBytes)
	}

	// A target that cannot be written returns an error and leaves no temp file.
	blocked := filepath.Join(t.TempDir(), "not-a-dir")
	must(t, os.WriteFile(blocked, []byte("x"), 0o600))
	if err := syncTools(src, filepath.Join(blocked, "bin")); err == nil {
		t.Error("expected error when target directory cannot be created")
	}
	dirBlock := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dirBlock, "multica"), 0o755))
	if err := syncTools(src, dirBlock); err == nil {
		t.Error("expected error when target path is a directory")
	}
	if entries, err := os.ReadDir(dirBlock); err != nil || len(entries) != 1 {
		t.Errorf("failed copy left temporary files: %v %v", entries, err)
	}
	if os.Geteuid() != 0 {
		roDir := t.TempDir()
		must(t, os.Chmod(roDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })
		if err := syncTools(src, roDir); err == nil {
			t.Error("expected error when target directory is read-only")
		}
	}

	// Missing or empty source directory returns an error.
	if err := syncTools(t.TempDir(), filepath.Join(t.TempDir(), "bin")); err == nil {
		t.Error("expected error for empty source directory")
	}
	if err := syncTools(filepath.Join(t.TempDir(), "missing"), filepath.Join(t.TempDir(), "bin")); err == nil {
		t.Error("expected error for missing source directory")
	}
}
