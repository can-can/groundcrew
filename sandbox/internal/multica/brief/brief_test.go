package brief

import (
	"strings"
	"testing"
)

func sampleBrief() string {
	return "Owner repo header.\n\n" +
		"<!-- BEGIN MULTICA-RUNTIME (auto-managed; do not edit) -->\n" +
		"<!-- MULTICA-RUNTIME original-boundary: \"\\n\\n\" -->\n" +
		"# Multica Agent Runtime\n\n" +
		"You are a coding agent in the Multica platform. Use the `multica` CLI to interact with the platform.\n\n" +
		"## Background Task Safety\n\n" +
		"Multica marks the task terminal when your turn exits; an issue or chat wakeup (`multica issue wakeup create` / `multica chat wakeup create`) is different.\n\n" +
		"Keep a persistent service detached. When the repository declares the service in `.multica/environments.toml`, start it with `multica env start <name>` instead: the daemon supervises it.\n\n" +
		"Never terminate `multica` or `multica.exe` by executable name: compare PID with `multica daemon status --output json`.\n\n" +
		"## Agent Identity\n\n" +
		"**You are: Squad Lead** (ID: `ag-1`)\n\n" +
		"Owner rule with same heading:\n\n" +
		"## Available Commands\n\n" +
		"Run `make test` before you finish.\n\n" +
		"```markdown\n## Output\nFake heading inside code fence.\n```\n\n" +
		"Our tool has `--parent`.\n" +
		"Record decision: `multica squad activity <issue-id> <outcome> --reason \"<short reason>\"`.\n" +
		"Other issue example: `multica issue get OTHER-9 --compact --output json`.\n\n" +
		"## Available Commands\n\n" +
		"Prefer `--output json` for structured data. See `multica --help`.\n\n" +
		"### Core\n" +
		"- `multica issue get <id> --compact --output json` — issue detail.\n" +
		"- `multica issue status <id> <status>` — flip status. Available statuses by lifecycle category:\n" +
		"  - unstarted category: `backlog`, `todo` (built-in)\n" +
		"  - started category: `in_progress`, `in_review` (built-in), `qa_review` (QA Review)\n" +
		"- `multica repo checkout <url>` — checkout.\n\n" +
		"### Squad maintenance\n" +
		"- `multica squad member set-role <squad-id> --member-id <id> --member-type agent --role member` — change role.\n\n" +
		"## Shell Safety\n\n" +
		"With `--output json`, `multica` writes JSON to stdout; confirmations go to stderr.\n\n" +
		"Keep the Git identity configured in the checkout.\n\n" +
		"## Issue Body Formatting\n\n" +
		"An issue title already serves as its H1.\n\n" +
		"## Comment Formatting\n\n" +
		"For issue comments, **always write the comment body to a UTF-8 file** and pass `--content-file <path>`.\n\n" +
		"## Repositories\n\n" +
		"Available in this workspace — `multica repo checkout <url> [--ref <branch-or-sha>]` to fetch.\n\n" +
		"- https://github.com/org/repo (starts from `release`)\n\n" +
		"A repository that starts from a branch is already checked out there. Open pull requests with `gh pr create --base <that-branch>`.\n\n" +
		"If `multica repo checkout` reports that it KEPT an existing checkout, keep delivering to the same base.\n\n" +
		"## Project Context\n\n" +
		"The active project for this task is **Core**.\n\n" +
		"For `github_repo` resources, use `multica repo checkout <url>` to fetch the code.\n\n" +
		"## Instruction Precedence\n\n" +
		"Agent Identity instructions have priority over the issue workflow below.\n\n" +
		"### Workflow\n\n" +
		"**Every issue turn runs the same workflow.**\n\n" +
		"1. Read the issue (`multica issue get`).\n" +
		"4. Post with `multica issue comment add`, with the `--parent` value of this turn.\n" +
		"Files: pass `--attachment <path>` to `multica issue comment add`.\n\n" +
		"## Sub-issue Creation\n\n" +
		"Default to one issue, one PR.\n\n" +
		"`--stage <N>` groups children into ordered stages. Before creating sub-issues, read `references/sub-issues.md` in the `multica-platform` skill — it covers when to split, ordering with stages, promotion, and stage wake semantics.\n\n" +
		"## Skills\n\n" +
		"You have the following skills installed (discovered automatically):\n\n" +
		"- **multica-platform**\n" +
		"- **macos-run**\n\n" +
		"For a Multica platform action this brief does not fully cover — issues — load the `multica-platform` skill.\n\n" +
		"## Attachments\n\n" +
		"Fetch issue/comment attachments via the authenticated CLI (`multica attachment --help`).\n\n" +
		"## Important: Always Use the `multica` CLI\n\n" +
		"Access Multica platform resources only through the `multica` CLI — never `curl` / `wget`.\n\n" +
		"## Output\n\n" +
		"⚠️ **Final results MUST be delivered via `multica issue comment add`.**\n" +
		"Edit the comment in place only when it reached no other agent (`references/mentions.md` in the `multica-platform` skill says how to tell); a blocked target is reported with its `reason_code`.\n" +
		"Only a wakeup run offering `multica issue wakeup checkin` may check in.\n\n" +
		"**Charts and diagrams:** put them in the text as a fenced `html` code block. An attached file shows as a card instead. Theming and sizing: the multica-platform issues reference.\n" +
		"<!-- END MULTICA-RUNTIME -->\n" +
		"Owner repo footer.\n"
}

func TestInstructionsFull(t *testing.T) {
	out, missing := Instructions(sampleBrief())
	if len(missing) > 0 {
		t.Fatalf("unexpected missing sections: %v", missing)
	}
	// Owner content outside markers and markers themselves stay intact.
	for _, keep := range []string{
		"Owner repo header.\n\n<!-- BEGIN MULTICA-RUNTIME (auto-managed; do not edit) -->",
		"<!-- MULTICA-RUNTIME original-boundary: \"\\n\\n\" -->",
		"<!-- END MULTICA-RUNTIME -->\nOwner repo footer.\n",
		"# Your task",
		"Groundcrew runs you in a sandbox. Use `gc-task` for all that the task platform has.",
		"There is no `multica` program and no skill `multica-platform` here.",
		"`gc-task OPERATION --help` has more.",
		"When the list has no such command, say in your result what you could not do.",
		"Run `make test` before you finish.",
		"```markdown\n## Output\nFake heading inside code fence.\n```",
		"`gc-task outcome <outcome> --reason \"<short reason>\"`",
		"`gc-task show OTHER-9`",
		"`gc-task status [TASK] STATUS` — flip status. Available statuses by lifecycle category:",
		"  - started category: `in_progress`, `in_review` (built-in), `qa_review` (QA Review)",
		"Keep the Git identity configured in the checkout.",
		"- https://github.com/org/repo (starts from `release`)",
		"git clone",
		"gh pr create --base",
		"use `git clone <url>` to fetch the code",
		"Read the issue (`gc-task show`).",
		"Post with `gc-task comment`, with the `--reply-to` value of this turn.",
		"Files: pass `--attach PATH` to `gc-task comment`.",
		"To show a picture in the text, attach it and link it in the file: `![name](./a.png)`.",
		"An attached file shows as a card instead.\n",
		"`--stage <N>` groups children into ordered stages.\n\n",
		"only when it reached no other agent (see `mentions` in the result of `gc-task comment`); a blocked target",
		"Our tool has `--parent`.",
		"- **macos-run**",
		"`gc-task file",
		"`gc-task wake check`",
	} {
		if !strings.Contains(out, keep) {
			t.Errorf("translated brief missing %q\n--- out ---\n%s", keep, out)
		}
	}
	for _, drop := range []string{
		"# Multica Agent Runtime",
		"Never terminate `multica`",
		"multica env start",
		"With `--output json`, `multica` writes JSON to stdout",
		"### Squad maintenance",
		"KEPT an existing checkout",
		"- **multica-platform**",
		"load the `multica-platform` skill",
		"multica-platform issues reference",
		"references/",
		"how to tell",
		"stage wake semantics",
	} {
		if strings.Contains(out, drop) {
			t.Errorf("translated brief still contains %q", drop)
		}
	}
	if left := Leftover(out); len(left) > 0 {
		t.Errorf("unexpected leftovers: %v", left)
	}
	if left := SkillReferences(out); len(left) > 0 {
		t.Errorf("the text names a skill that is not in the sandbox: %q", left)
	}

	// Running Instructions a second time gives the exact same text.
	out2, missing2 := Instructions(out)
	if len(missing2) > 0 {
		t.Fatalf("second pass missing: %v", missing2)
	}
	if out2 != out {
		t.Fatalf("second pass changed output:\n--- pass 1 ---\n%s\n--- pass 2 ---\n%s", out, out2)
	}
}

func TestInstructionsSkillsRemovedWhenOnlyPlatform(t *testing.T) {
	in := strings.Replace(sampleBrief(), "- **macos-run**\n", "", 1)
	out, missing := Instructions(in)
	if len(missing) > 0 {
		t.Fatalf("unexpected missing: %v", missing)
	}
	if strings.Contains(out, "## Skills") {
		t.Fatalf("## Skills should be dropped when only multica-platform was listed:\n%s", out)
	}
}

// The skills of Groundcrew come after those of Multica, one time each.
func TestInstructionsNameTheSkillsOfGroundcrew(t *testing.T) {
	out, _ := Instructions(sampleBrief(), "usage", "macos-run", "connector")
	want := "## Skills\n\nYou have the following skills installed (discovered automatically):\n\n- **macos-run**\n- **usage**\n- **connector**\n\n## Attachments"
	if !strings.Contains(out, want) {
		t.Errorf("with a skill of the owner:\n%s", out)
	}
	out, _ = Instructions(strings.Replace(sampleBrief(), "- **macos-run**\n", "", 1), "usage", "connector")
	want = "## Skills\n\nYou have the following skills installed (discovered automatically):\n\n- **usage**\n- **connector**\n\n## Attachments"
	if !strings.Contains(out, want) {
		t.Errorf("with no skill of the owner:\n%s", out)
	}
}

func TestInstructionsNoMarkerUnchanged(t *testing.T) {
	in := "# Repo README\n\nUse `multica issue get 1`.\n"
	out, missing := Instructions(in)
	if len(missing) > 0 || out != in {
		t.Fatalf("no-marker file changed: missing=%v out=%q", missing, out)
	}
}

func TestInstructionsChatHasNoUnexpectedLeftovers(t *testing.T) {
	in := "<!-- BEGIN MULTICA-RUNTIME (auto-managed; do not edit) -->\n" +
		"# Multica Agent Runtime\n\nYou are a coding agent in the Multica platform.\n\n" +
		"## Available Commands\n\nPrefer `--output json` for structured data.\n\n### Core\n- `multica issue get <id>` — get.\n\n" +
		"## Shell Safety\n\nWith `--output json`, `multica` writes JSON to stdout.\n\nKeep Git identity.\n\n" +
		"## Issue Body Formatting\n\nAn issue title already serves as its H1.\n\n" +
		"### Workflow\n\n**You are in chat mode.**\n\n" +
		"- List with `multica issue list --fields id,title --output json`; read with `multica issue get <id> --compact --output json`\n" +
		"- Workspace: `multica workspace get --output json`\n" +
		"- Code: `multica repo checkout <url>`\n" +
		"- Wakeup: `multica chat wakeup create --help`\n\n" +
		"## Mention References\n\nIn direct chat, `mention://` links (`multica issue get`, `multica doc get`).\n\n" +
		"## Important: Always Use the `multica` CLI\n\nAccess Multica platform resources only through the `multica` CLI.\n\n" +
		"## Output\n\nThis is a chat session.\n\n**Delivering files here:** run `multica attachment upload <local-path>`.\n" +
		"<!-- END MULTICA-RUNTIME -->\n"
	out, missing := Instructions(in)
	if len(missing) > 0 {
		t.Fatalf("unexpected missing: %v", missing)
	}
	for _, want := range []string{"`gc-task find`", "`gc-task show <id>`", "`git clone <url>`", "`gc-task show`", "`gc-task attach <local-path>`"} {
		if !strings.Contains(out, want) {
			t.Errorf("chat brief missing %q\n%s", want, out)
		}
	}
	if left := Leftover(out); len(left) > 0 {
		t.Errorf("chat brief unexpected leftovers: %v", left)
	}
}

// gc-task has no command to make a folder or to write a whole document again.
func TestInstructionsNameTheDocumentCommandsOfGcTask(t *testing.T) {
	in := "<!-- BEGIN MULTICA-RUNTIME (auto-managed; do not edit) -->\n" +
		"# Multica Agent Runtime\n\nYou are a coding agent in the Multica platform.\n\n" +
		"## Available Commands\n\nPrefer `--output json` for structured data.\n\n### Core\n- `multica doc list|search|get|edit|update` — read and maintain docs.\n\n" +
		"## Shell Safety\n\nWith `--output json`, `multica` writes JSON to stdout.\n\n" +
		"## Issue Body Formatting\n\nAn issue title already serves as its H1.\n\n" +
		"### Workflow\n\n**Every issue turn runs the same workflow.**\n\n" +
		"## Mentions\n\nMention links are **side-effecting actions**:\n\n- `[Doc Title](mention://doc/<doc-id>)` — clickable link (no side effect); read it with `multica doc get <doc-id>`\n\n" +
		"## Important: Always Use the `multica` CLI\n\nAccess Multica platform resources only through the `multica` CLI.\n\n" +
		"## Output\n\n⚠️ **Final results MUST be delivered** in a comment.\n\n" +
		"Only run `multica doc create` or `multica doc folder create` when the user or task instructions (issue, comment, or autopilot prompt) explicitly ask for one; reading and updating existing docs (`doc get` / `doc edit` / `doc update`) remain fine whenever the task references them.\n" +
		"<!-- END MULTICA-RUNTIME -->\n"
	out, missing := Instructions(in)
	if len(missing) > 0 {
		t.Fatalf("missing: %v", missing)
	}
	for _, want := range []string{
		"- `gc-task doc find [WORDS]",
		"read it with `gc-task doc get <doc-id>`",
		"Only run `gc-task doc create` when the user",
		"existing docs (`gc-task doc get` / `gc-task doc edit`) remain fine",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q\n%s", want, out)
		}
	}
	if left := Leftover(out); len(left) > 0 {
		t.Errorf("leftovers: %v", left)
	}
}

func TestInstructionsMissingSectionCutsNothing(t *testing.T) {
	in := "<!-- BEGIN MULTICA-RUNTIME (auto-managed; do not edit) -->\n" +
		"# Multica Agent Runtime\n\n" +
		"You are a coding agent in the Multica platform.\n\n" +
		"## Unknown Future Section\n\n" +
		"Run `multica issue get ISS-1 --compact --output json`.\n" +
		"<!-- END MULTICA-RUNTIME -->\n"
	out, missing := Instructions(in)
	if len(missing) == 0 {
		t.Fatal("expected missing mandatory sections, got none")
	}
	for _, keep := range []string{
		"# Your task",
		"- `gc-task show",
		"# Multica Agent Runtime",
		"## Unknown Future Section",
		"`gc-task show ISS-1`",
	} {
		if !strings.Contains(out, keep) {
			t.Errorf("fallback output missing %q\n%s", keep, out)
		}
	}
}

func TestDropSkillReferences(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"no reference", "One. Two (three).\n", "One. Two (three).\n"},
		{"sentence at the end", "One. Read `references/x.md` in the `multica-platform` skill — it covers a, b.\n\nNext.\n", "One.\n\nNext.\n"},
		{"sentence in the middle", "One. Read the multica-platform issues reference. Two.\n", "One. Two.\n"},
		{"first sentence", "Read the multica-platform issues reference. Two.\nThree.\n", "Two.\nThree.\n"},
		{"words in brackets", "Edit it only then (`references/mentions.md` in the `multica-platform-2` skill says how), or not. Two.\n", "Edit it only then, or not. Two.\n"},
		{"brackets of a different part", "Use one (a). Read the multica-platform (new) reference. Two (b).\n", "Use one (a). Two (b).\n"},
		{"only sentence of a list line", "- a\n- Read the multica-platform issues reference.\n- b\n", "- a\n- b\n"},
	} {
		if got := dropSkillReferences(c.in); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestSkillReferences(t *testing.T) {
	text := Notice + "\nFirst line.\nRead the multica-platform issues reference.\n> multica-platform in a comment\n"
	if got := SkillReferences(text); len(got) != 1 || got[0] != "Read the multica-platform issues reference." {
		t.Errorf("got %q", got)
	}
}
