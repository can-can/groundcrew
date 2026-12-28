package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The VM image has the Maestro version that this program uses, and a JDK. So a
// test plan installs nothing.
func TestImageHasTheToolsOfTheRunner(t *testing.T) {
	cmd := exec.Command("/bin/bash", "-c", `. ../../internal/hostlink/vmimage/config.env; echo "$MAESTRO_VERSION $MAESTRO_SHA256"; echo "$BREW_FORMULAE"`)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	tools, formulae, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if tools != maestroVersion+" "+maestroSHA {
		t.Errorf("config.env has Maestro %s; flow.go has %s %s", tools, maestroVersion, maestroSHA)
	}
	if !slices.Contains(strings.Fields(formulae), "openjdk@17") {
		t.Errorf("no openjdk@17 in %s", formulae)
	}
}

func TestMaestroOfTheImage(t *testing.T) {
	for _, c := range []struct {
		name, script string
		image        bool
	}{
		{"the right version", "echo 'a note'; echo " + maestroVersion, true},
		{"a different version", "echo 2.14.01", false},
		{"does not start", "echo " + maestroVersion + "; exit 1", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := t.TempDir()
			bin := filepath.Join(d, "bin")
			installed := filepath.Join(d, "tools", "maestro-"+maestroVersion, "bin", "maestro")
			for path, script := range map[string]string{
				filepath.Join(bin, "java"):    "exit 0",
				filepath.Join(bin, "maestro"): c.script,
				installed:                     "exit 0",
			} {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			t.Setenv("GC_TEST_MAESTRO", "")
			r := &runner{root: d, tools: filepath.Join(d, "tools"), out: io.Discard}
			if err := r.findMaestro(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := installed
			if c.image {
				want = filepath.Join(bin, "maestro")
			}
			if r.maestro != want {
				t.Fatalf("uses %s, not %s", r.maestro, want)
			}
		})
	}
}
