package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testSealKey = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

// onDisk gives the regular files of the home that have text.
func (f *fixture) onDisk(text string) (out []string) {
	f.t.Helper()
	err := filepath.WalkDir(f.s.home, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(p)
		if err == nil && strings.Contains(string(b), text) {
			out = append(out, strings.TrimPrefix(p, f.s.home+"/"))
		}
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) token() string { s, _ := f.config()["token"].(string); return s }

// The move of the keys ends while the daemon has a task: the daemon and its files stay
// until the task ends. Then the token is only in memory.
func TestTokenGoesToTheMemoryWhenThereIsNoTask(t *testing.T) {
	f := newFixture(t)
	f.s.memDir = filepath.Join(t.TempDir(), "gc-multica")
	write(t, filepath.Join(f.s.home, ".multica", "daemon.id"), "0123456789abcdef0123\n", 0o600)
	f.on(1, tokenOne)
	f.health, f.tasks, f.outbox = "running", 1, 0
	f.start()
	f.waitState("running")
	if n := len(f.onDisk(tokenOne)); n != 1 {
		t.Fatalf("%d files with the token before the move", n)
	}
	f.change(func() { f.set.Generation, f.set.Memory, f.set.SealKey = 2, true, testSealKey })
	checks := f.checks()
	f.wait("some checks", func() bool { return f.checks() > checks+5 })
	f.waitEvents("started")
	if len(f.onDisk(tokenOne)) != 1 {
		t.Fatal("the files of a daemon with a task changed")
	}
	// A result that Multica did not get yet is a task too.
	f.change(func() { f.tasks, f.outbox = 0, 1 })
	checks = f.checks()
	f.wait("some checks", func() bool { return f.checks() > checks+5 })
	f.waitEvents("started")

	f.change(func() { f.outbox = 0 })
	f.waitEvents("started,term,started")
	f.waitState("running")
	if files := f.onDisk(tokenOne); len(files) != 0 {
		t.Fatalf("the token is in %v", files)
	}
	if f.token() != tokenOne {
		t.Fatal("the daemon has no token")
	}
	if b, _ := os.ReadFile(filepath.Join(f.s.home, ".multica", "daemon.id")); string(b) != "0123456789abcdef0123\n" {
		t.Fatalf("the ID of the daemon is %q", b)
	}
	checks = f.checks()
	f.wait("some checks", func() bool { return f.checks() > checks+5 })
	f.waitEvents("started,term,started") // it starts again only one time
	f.end()
	f.noSecrets()

	// A new container: its memory is empty.
	if err := os.RemoveAll(f.s.memDir); err != nil {
		t.Fatal(err)
	}
	g := f.again()
	g.start()
	g.waitState("running")
	if g.token() != tokenOne || len(g.onDisk(tokenOne)) != 0 {
		t.Fatal("the token after the new start")
	}
	if b, _ := os.ReadFile(filepath.Join(f.s.home, ".multica", "daemon.id")); string(b) != "0123456789abcdef0123\n" {
		t.Fatalf("the ID of the daemon is %q after the new start", b)
	}
	// The person removes the settings.
	g.change(func() { g.set = settings{Generation: 9, Memory: true, SealKey: testSealKey} })
	g.waitState("waiting")
	if g.token() != "" || len(g.onDisk(tokenOne)) != 0 {
		t.Fatal("the token is there still")
	}
}

// A sign-in by hand in the container stays, encrypted.
func TestTokenOfThePersonIsEncrypted(t *testing.T) {
	f := newFixture(t)
	f.s.memDir = filepath.Join(t.TempDir(), "gc-multica")
	write(t, filepath.Join(f.s.home, ".multica", "config.json"), `{"token":"`+tokenTwo+`","mine":1}`, 0o600)
	f.change(func() {
		f.set = settings{Generation: 1, On: true, Source: "file", URL: "http://multica.test:8080", Token: tokenOne, Memory: true, SealKey: testSealKey}
		f.health = "running"
	})
	f.start()
	f.waitState("running")
	if f.token() != tokenTwo || len(f.onDisk(tokenOne))+len(f.onDisk(tokenTwo)) != 0 {
		t.Fatal("the token of the person")
	}
	// A new sign-in by hand while the daemon runs.
	three := "mul_3333333333333333333333333333333333333333"
	write(t, filepath.Join(f.s.memDir, "config.json"), `{"token":"`+three+`","mine":2}`, 0o600)
	checks := f.checks()
	f.wait("some checks", func() bool { return f.checks() > checks+2 })
	f.end()
	if err := os.RemoveAll(f.s.memDir); err != nil {
		t.Fatal(err)
	}

	g := f.again()
	g.start()
	g.waitState("running")
	if g.token() != three || g.config()["mine"].(float64) != 2 || len(g.onDisk(three)) != 0 {
		t.Fatalf("the sign-in by hand is lost: %v", g.config()["mine"])
	}
	g.end()
	if err := os.RemoveAll(f.s.memDir); err != nil {
		t.Fatal(err)
	}

	// The key is lost with the secret store: the token of the settings is good.
	h := g.again()
	h.change(func() { h.set.SealKey = strings.Repeat("9", 64) })
	h.start()
	h.waitState("running")
	if h.token() != tokenOne {
		t.Fatal("no token after the loss of the key")
	}
}

// A stop at each step of the move loses no file.
func TestStopInTheMiddleOfTheMoveToTheMemory(t *testing.T) {
	set := settings{On: true, Source: "file", URL: "http://multica.test:8080", Memory: true, SealKey: testSealKey}
	for name, prep := range map[string]func(s *supervisor){
		"nothing is done": func(*supervisor) {},
		"a part of the copy": func(s *supervisor) {
			write(t, filepath.Join(s.diskDir(), "daemon.id"), "half", 0o600)
		},
		"the copy is done": func(s *supervisor) {
			if err := s.save(set, s.dir()); err != nil {
				t.Fatal(err)
			}
		},
		"the old folder is half gone": func(s *supervisor) {
			if err := s.save(set, s.dir()); err != nil {
				t.Fatal(err)
			}
			_ = os.Remove(filepath.Join(s.dir(), "config.json"))
		},
		"the old folder is gone": func(s *supervisor) {
			if err := s.save(set, s.dir()); err != nil {
				t.Fatal(err)
			}
			_ = os.RemoveAll(s.dir())
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.s.memDir = filepath.Join(t.TempDir(), "gc-multica")
			write(t, filepath.Join(f.s.home, ".multica", "daemon.id"), "0123456789abcdef0123\n", 0o600)
			write(t, filepath.Join(f.s.home, ".multica", "config.json"), `{"token":"`+tokenTwo+`"}`, 0o600)
			prep(f.s)
			f.s.saved = "" // the next process
			if err := f.s.prepare(set); err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(filepath.Join(f.s.home, ".multica", "daemon.id"))
			if string(b) != "0123456789abcdef0123\n" || f.token() != tokenTwo || !f.s.inMemory() || len(f.onDisk(tokenTwo)) != 0 {
				t.Fatalf("ID %q, in memory %t, on the disk %v", b, f.s.inMemory(), f.onDisk(tokenTwo))
			}
		})
	}
}
