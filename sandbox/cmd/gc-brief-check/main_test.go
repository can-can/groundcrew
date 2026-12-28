package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/multica/brief"
)

const issue = "01a00000-0000-7000-8000-000000000001"

// record writes one run into dir, as the recorder does it.
func writeRecord(t *testing.T, dir, id, instructions, message string) {
	t.Helper()
	run := filepath.Join(dir, "claude-"+id)
	if err := os.MkdirAll(filepath.Join(run, "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(object{"type": "user", "message": object{"content": message}})
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"work/CLAUDE.md": instructions, "stdin.ndjson": string(line) + "\n"} {
		if err := os.WriteFile(filepath.Join(run, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// instructions is a file of the daemon with only the first words of each section.
func instructions(change func(string) string) string {
	return change("<!-- BEGIN MULTICA-RUNTIME (auto-managed; do not edit) -->\n" +
		"# Multica Agent Runtime\n\nYou are a coding agent in the Multica platform.\n\n" +
		"## Agent Identity\n\n" + ownerRules + "\n" +
		"## Available Commands\n\nPrefer `--output json` for structured data.\n\n" +
		"## Shell Safety\n\nWith `--output json`, `multica` writes JSON to stdout.\n\n" +
		"## Issue Body Formatting\n\nAn issue title already serves as its H1.\n\n" +
		"### Workflow\n\n**Every issue turn runs the same workflow.**\n\n1. Read the issue (`multica issue get`).\n\n" +
		"## Important: Always Use the `multica` CLI\n\nAccess Multica platform resources only through the `multica` CLI.\n\n" +
		"## Output\n\n⚠️ **Final results MUST be delivered via `multica issue comment add`**.\n" +
		"<!-- END MULTICA-RUNTIME -->\n")
}

func TestCheckAll(t *testing.T) {
	same := func(s string) string { return s }
	message := "You are running as a local coding agent for a Multica workspace.\n\nYour assigned issue ID is: " + issue + "\n\n> `multica issue frob` is slow\n\nRun `multica issue get " + issue + " --output json`."
	for _, c := range []struct {
		name, instructions, message string
		want                        []string // "": no fault
	}{
		{"good", instructions(same), message, nil},
		{"a section has a new name", instructions(func(s string) string { return strings.Replace(s, "## Shell Safety", "## Shell Rules", 1) }), message,
			[]string{"section not found: ## Shell Safety"}},
		{"a new command in the instructions", instructions(func(s string) string { return strings.Replace(s, "`multica issue get`", "`multica issue frob`", 1) }), message,
			[]string{"work/CLAUDE.md: multica issue frob"}},
		{"a new command in the message", instructions(same), message + " Then `multica issue frob " + issue + "`.",
			[]string{"in the message: multica issue frob " + issue}},
		{"a skill that is not in the sandbox", instructions(func(s string) string {
			return strings.Replace(s, "1. Read the issue", "See the `multica-platform` skill.\n1. Read the issue", 1)
		}), message + " Open the `multica-platform` skill.",
			[]string{"the message names a skill that is not in the sandbox: "}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeRecord(t, dir, "r1", c.instructions, c.message)
			if err := os.WriteFile(filepath.Join(dir, kindsFile), []byte(`{"r1":"a new issue"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			err := checkAll(dir, &out)
			if (err == nil) != (c.want == nil) {
				t.Fatalf("error %v, output:\n%s", err, out.String())
			}
			for _, w := range c.want {
				if !strings.Contains(out.String(), w) {
					t.Errorf("no %q in:\n%s", w, out.String())
				}
			}
		})
	}
}

func TestCheckAllWithNoRecord(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, kindsFile), []byte(`{"r1":"a chat"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := checkAll(dir, &out); err == nil || !strings.Contains(out.String(), "a chat: the run r1 has no record") {
		t.Fatalf("error %v, output:\n%s", err, out.String())
	}
}

// The check needs a line of the owner that has the words of Multica, and one that has none.
func TestOwnerRulesHaveTraps(t *testing.T) {
	if len(brief.Leftover(ownerRules)) != 2 {
		t.Errorf("the rules of the owner have the commands %q", brief.Leftover(ownerRules))
	}
	for _, h := range []string{"## Available Commands", "## Skills", "## Comment Formatting"} {
		if !strings.Contains(ownerRules, h+"\n") {
			t.Errorf("no heading %q", h)
		}
	}
}

func TestCheckFilesRejectsModelDecisionRule(t *testing.T) {
	dir := t.TempDir()
	rulesDir := filepath.Join(dir, "work", ".agents", "rules")
	if err := os.MkdirAll(rulesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	good := "---\ntrigger: always_on\n---\n" + brief.Notice + "\n" + ownerRules + "\n"
	bad := "---\ntrigger: model_decision\ndescription: \"old\"\n---\n## Available Commands\n"
	if err := os.WriteFile(filepath.Join(rulesDir, "multica-runtime-01.md"), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rulesDir, "multica-runtime-02.md"), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	faults, err := checkFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(faults, "\n")
	if !strings.Contains(joined, "trigger: model_decision") {
		t.Fatalf("expected model_decision fault, got: %v", faults)
	}
}
