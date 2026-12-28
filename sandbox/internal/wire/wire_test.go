package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTextFrameJSON(t *testing.T) {
	var f TextFrame
	if err := json.Unmarshal([]byte(`{"type":"exit","exit_code":3,"data":"x","code":"c","error":"e"}`), &f); err != nil {
		t.Fatal(err)
	}
	if f.Type != "exit" || f.ExitCode == nil || *f.ExitCode != 3 || f.Data != "x" || f.Code != "c" || f.Error != "e" {
		t.Fatalf("got %+v", f)
	}
	b, _ := json.Marshal(TextFrame{Type: "signal", Signal: "SIGTERM"})
	if string(b) != `{"type":"signal","signal":"SIGTERM"}` {
		t.Fatal(string(b))
	}
	if Stdin != 0 || Stdout != 1 || Stderr != 2 || Replay != 3 || Subprotocol != "gc-run.v1" {
		t.Fatal("constants")
	}
}

func TestProgramOfNew(t *testing.T) {
	for _, p := range []string{"agy", "grok"} {
		if got, ok := ProgramOf(p); !ok || got != p {
			t.Fatalf("%s: %q %v", p, got, ok)
		}
	}
	if _, ok := ProgramOf("gemini"); ok {
		t.Fatal("gemini must be unknown")
	}
}

func TestProbeArgvOK(t *testing.T) {
	grok := []string{"--no-auto-update", "agent", "--always-approve", "stdio"}
	if !ProbeArgvOK("agy", []string{"models"}) || !ProbeArgvOK("grok", grok) {
		t.Fatal("exact argv must pass")
	}
	for name, c := range map[string]struct {
		p string
		a []string
	}{
		"agy json":    {"agy", []string{"models", "--json"}},
		"agy version": {"agy", []string{"--version"}},
		"grok effort": {"grok", append(append([]string{}, grok...), "--effort", "high")},
		"grok as agy": {"agy", grok},
		"claude":      {"claude", []string{"models"}},
		"codex":       {"codex", []string{"models"}},
		"nil":         {"agy", nil},
	} {
		if ProbeArgvOK(c.p, c.a) {
			t.Fatalf("%s must fail", name)
		}
	}
}

func TestRepoOK(t *testing.T) {
	if err := RepoOK(nil); err != nil {
		t.Fatalf("nil: %v", err)
	}
	for _, r := range []Repo{{"octo/app", ""}, {"octo/app.js", "main"}, {"a-b/c_d", "feature/x-1"}, {"octo/app", "1c0ffee"}} {
		if err := RepoOK(&r); err != nil {
			t.Errorf("%+v: %v", r, err)
		}
	}
	const badName = "The repository must have the form owner/name."
	for _, n := range []string{"", "app", "octo/app/x", "octo/app;rm", "octo/$(x)", "octo/a b", "octo/a'b", "../x/y", "octo/..", "octo/.", "octo/app\n"} {
		if err := RepoOK(&Repo{Name: n}); err == nil || err.Error() != badName {
			t.Errorf("name %q: %v", n, err)
		}
	}
	const badRef = "The branch, tag or commit has a character that is not permitted."
	for _, ref := range []string{"a b", "a;b", "-x", "a..b", "a'b", "$(x)", "main\n", "a\nb"} {
		if err := RepoOK(&Repo{Name: "octo/app", Ref: ref}); err == nil || err.Error() != badRef {
			t.Errorf("ref %q: %v", ref, err)
		}
	}
}

func TestRunRequestRepoJSON(t *testing.T) {
	var r RunRequest
	if err := json.Unmarshal([]byte(`{"repo":{"name":"octo/app","ref":"main"}}`), &r); err != nil {
		t.Fatal(err)
	}
	if r.Repo == nil || *r.Repo != (Repo{Name: "octo/app", Ref: "main"}) {
		t.Fatalf("repo %+v", r.Repo)
	}
	if b, _ := json.Marshal(RunRequest{}); strings.Contains(string(b), "repo") {
		t.Fatalf("a request with no repo has the field: %s", b)
	}
}
