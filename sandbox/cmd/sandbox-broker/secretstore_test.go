package main

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Given the files of an installation before the secret store, and the key
// file that scripts/setup.sh makes. When the broker starts. Then its secret
// store is encrypted and has the GitHub token of the older version. A key
// file that is not good stops the start, with no part of the file in the text.
func TestOpenSecretStore(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	secrets, logins := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(logins, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logins, "secrets", "gh_pat"), []byte("OLD-github-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(secrets, "store_key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("0f", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := openSecretStore(t.Context(), "", "", secrets, logins, []string{"codex", "grok"})
	if err != nil {
		t.Fatal(err)
	}
	if d := s.Describe(); !d.Encrypted || d.Title != "built-in" {
		t.Fatalf("Describe = %+v", d)
	}
	es, err := s.Entries()
	if err != nil || len(es) != 1 || es[0].Name != "github-token" {
		t.Fatalf("Entries = %+v, %v", es, err)
	}
	raw, err := os.ReadFile(filepath.Join(logins, "store", "github-token"))
	if err != nil || bytes.Contains(raw, []byte("OLD-github-token")) {
		t.Fatalf("the file of the store: %v", err)
	}
	if strings.Contains(logs.String(), "OLD-github-token") {
		t.Fatal("the token is in the log")
	}

	// With no key file the broker starts, and says that the store is not encrypted.
	logs.Reset()
	plain, err := openSecretStore(t.Context(), filepath.Join(t.TempDir(), "s"), filepath.Join(secrets, "none"), secrets, t.TempDir(), nil)
	if err != nil || plain.Describe().Encrypted || !strings.Contains(logs.String(), "NOT encrypted") {
		t.Fatalf("with no key file: %v, %+v, log %q", err, plain.Describe(), logs.String())
	}

	if err := os.WriteFile(keyFile, []byte("SECRET-not-a-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openSecretStore(context.Background(), "", "", secrets, logins, nil); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("a bad key file: %v", err)
	}
}

// The plain files of an older version stay for 24 hours after the store took
// them, also when the broker starts again in that time. After each start they
// stay for 1 hour or more: an update that fails can go back in that time.
func TestOldFilesWait(t *testing.T) {
	since := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	for after, want := range map[time.Duration]time.Duration{
		0:                24 * time.Hour,
		10 * time.Hour:   14 * time.Hour,
		23*time.Hour + 1: time.Hour,
		72 * time.Hour:   time.Hour,
		-5 * time.Hour:   24 * time.Hour, // the clock went back
	} {
		if got := oldFilesWait(since, since.Add(after)); got != want {
			t.Errorf("a start %s after: %s, want %s", after, got, want)
		}
	}
}
