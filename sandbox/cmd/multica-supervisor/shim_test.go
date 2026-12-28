package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// script is a shim that tells its version and its name. With "wait" it runs
// until a line comes.
func script(version string) string {
	return fmt.Sprintf("#!/bin/sh\n[ \"$1\" != wait ] || read -r line\necho \"%s $(basename \"$0\")\"\n", version)
}

type shimFixture struct {
	*fixture
	shim     string // of the adapter; "": the adapter is an old version
	etag     string // "" gives the correct one
	requests int
	full     int // answers with the file
}

func newShimFixture(t *testing.T) *shimFixture {
	f := &shimFixture{fixture: newFixture(t)}
	old := f.s.adapterURL
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/shim" {
			http.Redirect(w, r, old+r.URL.String(), http.StatusTemporaryRedirect)
			return
		}
		if !f.allowed(w, r) {
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests++
		if f.shim == "" {
			http.NotFound(w, r)
			return
		}
		tag := f.etag
		if tag == "" {
			tag = `"` + sum([]byte(f.shim)) + `"`
		}
		w.Header().Set("ETag", tag)
		if r.Header.Get("If-None-Match") != tag {
			f.full++
		}
		http.ServeContent(w, r, "claude-shim", time.Time{}, strings.NewReader(f.shim))
	}))
	t.Cleanup(srv.Close)
	f.s.adapterURL = srv.URL
	f.s.binDir = filepath.Join(f.s.home, ".groundcrew", "bin")
	f.s.imageShim = filepath.Join(t.TempDir(), "claude-shim")
	write(t, f.s.imageShim, script("image"), 0o755)
	return f
}

func (f *shimFixture) says(name string) string {
	out, err := exec.Command(filepath.Join(f.s.binDir, name)).CombinedOutput()
	if err != nil {
		return err.Error()
	}
	return strings.TrimSpace(string(out))
}

func TestTheShimComesFromTheAdapter(t *testing.T) {
	f := newShimFixture(t)
	f.shim = script("one")
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	// The daemon starts after the shim is there.
	for _, name := range []string{"claude-shim", "codex-shim", "agy-shim", "grok-shim"} {
		if got := f.says(name); got != "one "+name {
			t.Fatalf("%s: %q", name, got)
		}
	}
	// A shim that is active keeps its program; the daemon stays.
	cmd := exec.Command(filepath.Join(f.s.binDir, "codex-shim"), "wait")
	in, _ := cmd.StdinPipe()
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	f.change(func() { f.shim = script("two") })
	f.wait("the new shim", func() bool { return f.says("claude-shim") == "two claude-shim" })
	_, _ = in.Write([]byte("go\n"))
	if err := cmd.Wait(); err != nil || out.String() != "one codex-shim\n" {
		t.Fatalf("%v %q", err, out.String())
	}
	f.change(func() { f.requests = 0 })
	f.wait("more requests", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.requests > 3 })
	f.change(func() {
		if f.full != 2 {
			t.Errorf("the file was sent %d times", f.full)
		}
	})
	if got := strings.Join(f.lines("events"), ","); got != "started" {
		t.Fatalf("events %s", got)
	}
	// Back to an adapter that gives no shim: its shim is the one of the image.
	f.change(func() { f.shim = "" })
	f.wait("the shim of the image", func() bool { return f.says("claude-shim") == "image claude-shim" })
}

func TestABadShimIsNotUsed(t *testing.T) {
	for name, bad := range map[string]func(*shimFixture){
		"does not start": func(f *shimFixture) { f.shim = "#!/bin/sh\nexit 3\n" },
		"wrong checksum": func(f *shimFixture) { f.shim, f.etag = script("two"), `"0000"` },
	} {
		t.Run(name, func(t *testing.T) {
			f := newShimFixture(t)
			f.shim = script("one")
			f.on(1, tokenOne)
			f.start()
			f.waitEvents("started")
			f.change(func() { bad(f); f.requests = 0 })
			f.wait("more requests", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.requests > 2 })
			if got := f.says("claude-shim"); got != "one claude-shim" {
				t.Fatal(got)
			}
			if left, _ := filepath.Glob(filepath.Join(f.s.binDir, ".new*")); len(left) != 0 && f.requests == 0 {
				t.Fatalf("%v", left)
			}
		})
	}
}

// The image of the daemon must not change with the package wire, so this
// program has its own copy of the value.
func TestTokenKinds(t *testing.T) {
	if tokenKinds != wire.MulticaTokenKinds {
		t.Fatal("tokenKinds is not wire.MulticaTokenKinds")
	}
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	shim, err := os.ReadFile("shim.go")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`"github.com/can-can/`).Match(append(src, shim...)) {
		t.Fatal("scripts/build-agent.sh does not know the other packages of this program")
	}
}
