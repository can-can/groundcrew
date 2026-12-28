package brief

import (
	"reflect"
	"testing"
)

// The instructions of an agent can name the documents with no command after them.
func TestDocumentsWithNoCommand(t *testing.T) {
	in := "A private fact goes into the knowledge base (`multica doc`), never into the repository.\n"
	want := "A private fact goes into the knowledge base (`gc-task doc`), never into the repository.\n"
	if got := Message(in); got != want {
		t.Errorf("message: %q", got)
	}
}

func TestCommand(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		// Basic subcommand mappings and dropped flags.
		{"issue get", "multica issue get ISS-1 --compact --output json", "gc-task show ISS-1", true},
		{"issue get fields", "multica issue get ISS-1 --fields id,title --output=json", "gc-task show ISS-1 --fields id,title", true},
		{"issue get bare", "multica issue get", "gc-task show", true},
		{"issue children", "multica issue children ISS-1 --output json --full-id", "gc-task show ISS-1 --children", true},
		{"issue comment list threads", "multica issue comment list ISS-1 --roots-only --summary --compact --output json", "gc-task comments ISS-1 --threads", true},
		{"issue comment list roots-only", "multica issue comment list ISS-1 --roots-only", "gc-task comments ISS-1 --threads", true},
		{"issue comment list thread tail", "multica issue comment list ISS-1 --thread c-1 --tail 30 --compact --output json", "gc-task comments ISS-1 --thread c-1 --tail 30", true},
		{"issue comment list since", "multica issue comment list ISS-1 --since 2026-01-01T00:00:00Z --compact --output json", "gc-task comments ISS-1 --since 2026-01-01T00:00:00Z", true},
		{"issue comment list bare", "multica issue comment list", "gc-task comments", true},
		{"issue comment add", "multica issue comment add ISS-1 --parent c-1 --content-file ./reply.md --attachment shot.png --output table", "gc-task comment ISS-1 --reply-to c-1 --file ./reply.md --attach shot.png", true},
		{"issue comment add steer", "multica issue comment add ISS-1 --content-file ./reply.md --steer run-1 --steer-active", "gc-task comment ISS-1 --file ./reply.md --steer run-1 --steer-active", true},
		{"issue comment add bare", "multica issue comment add", "gc-task comment", true},
		{"issue comment get unsupported", "multica issue comment get c-1", "", false},
		{"issue status", "multica issue status ISS-1 in_review", "gc-task status ISS-1 in_review", true},
		{"issue status duplicate", "multica issue status ISS-1 cancelled --duplicate-of ISS-2 --no-start", "gc-task status ISS-1 cancelled --duplicate-of ISS-2 --no-start", true},
		{"issue status bare", "multica issue status", "gc-task status", true},
		{"issue runs", "multica issue runs ISS-1 --active --output json", "gc-task history ISS-1 --active", true},
		{"issue run-messages", "multica issue run-messages run-9 --since 5 --output json", "gc-task history --run run-9 --since 5", true},
		{"issue run-messages with issue", "multica issue run-messages run-9 --issue ISS-1 --since 5", "gc-task history ISS-1 --run run-9 --since 5", true},
		{"issue timeline", "multica issue timeline ISS-1 --output json", "gc-task history ISS-1 --events", true},
		{"issue wakeup list", "multica issue wakeup list ISS-1 --output json", "gc-task wake list", true},
		{"issue wakeup get", "multica issue wakeup get ISS-1 w-1 --output json", "gc-task wake get w-1", true},
		{"issue wakeup disable", "multica issue wakeup disable ISS-1 w-1", "gc-task wake off w-1", true},
		{"issue wakeup checkin", `multica issue wakeup checkin ISS-1 w-1 --note "<what you checked and found>"`, `gc-task wake check w-1 --note "<what you checked and found>"`, true},
		{"issue wakeup create", "multica issue wakeup create ISS-1 --instruction-file wake.md --until-issue ISS-2 --parent c-1 --expires-in 24h --on-timeout wake", "gc-task wake create --instruction-file wake.md --until-task ISS-2 --reply-to c-1 --expires-in 24h --on-timeout wake", true},
		{"issue wakeup create bare", "multica issue wakeup create", "gc-task wake create", true},
		{"issue search", `multica issue search "login bug" --include-closed --limit 10 --project p-1`, `gc-task find "login bug" --closed --limit 10 --project p-1`, true},
		{"issue list with fields", "multica issue list --fields id,title,status --status todo --output json --resolve-properties", "gc-task find --status todo", true},
		{"issue create keeps parent", `multica issue create --title "Sub task" --description-file desc.md --parent ISS-1 --attachment a.png --stage 2 --blocked-by ISS-2 --no-start`, `gc-task create --title "Sub task" --file desc.md --parent ISS-1 --attach a.png --stage 2 --blocked-by ISS-2 --no-start`, true},
		{"issue question ask", "multica issue question ask ISS-1 --file q.json --content-file body.md --parent c-1", "gc-task ask ISS-1 --questions q.json --file body.md --reply-to c-1", true},
		{"squad activity", `multica squad activity ISS-1 action --reason "assigned worker"`, `gc-task outcome action --reason "assigned worker"`, true},
		{"squad activity bare", "multica squad activity", "gc-task outcome", true},
		{"attachment download", "multica attachment download att-1 -o ./shots", "gc-task file att-1 --to ./shots", true},
		{"attachment download output-dir", "multica attachment download <id> --output-dir ./dl", "gc-task file <id> --to ./dl", true},
		{"attachment upload", "multica attachment upload <local-path>", "gc-task attach <local-path>", true},
		{"attachment upload bare", "multica attachment upload", "gc-task attach", true},
		{"project list", "multica project list --output json", "gc-task find --projects", true},
		{"agent list", "multica agent list --output json", "gc-task people", true},
		{"squad list", "multica squad list --output json", "gc-task people", true},
		{"squad member list", "multica squad member list sq-1 --output json", "gc-task people", true},
		{"workspace members", "multica workspace members --output json", "gc-task people", true},
		{"workspace member list", "multica workspace member list --output json", "gc-task people", true},
		{"doc list", "multica doc list --output json", "gc-task doc find", true},
		{"doc search", `multica doc search "wishes of the owner" --limit 5 --output json`, `gc-task doc find "wishes of the owner" --limit 5`, true},
		{"doc search bare", "multica doc search", "gc-task doc find", true},
		{"doc get", "multica doc get d-1 --output content", "gc-task doc get d-1", true},
		{"doc create", `multica doc create --title "Plan" --content-file plan.md --folder f-1 --message "first"`, `gc-task doc create --title "Plan" --file plan.md --folder f-1 --note "first"`, true},
		{"doc create bare", "multica doc create", "gc-task doc create", true},
		{"doc edit", `multica doc edit d-1 --old "a b" --new "c"`, `gc-task doc edit d-1 --old "a b" --new "c"`, true},
		{"doc edit files", "multica doc edit d-1 --old-file o.md --new-file n.md --message why --output json", "gc-task doc edit d-1 --old-file o.md --new-file n.md --note why", true},
		{"doc private", "multica doc list --scope private", "", false},
		{"doc update", "multica doc update d-1 --content-file a.md --base-revision 4", "", false},
		{"repo checkout", "multica repo checkout <url>", "git clone <url>", true},

		// MULTICA_CLI_PATH forms (with and without quotes and braces).
		{"cli path quoted", `"$MULTICA_CLI_PATH" issue get ISS-1 --output json`, "gc-task show ISS-1", true},
		{"cli path unquoted", `$MULTICA_CLI_PATH issue status ISS-1 done`, "gc-task status ISS-1 done", true},
		{"cli path braces", `"${MULTICA_CLI_PATH}" squad activity ISS-1 no_action --reason "done"`, `gc-task outcome no_action --reason "done"`, true},

		// Unknown options keep the whole command untouched.
		{"unknown option keeps command", "multica issue list --property Score>=3", "", false},
		{"unknown subcommand", "multica issue frobnicate ISS-1", "", false},
		{"not a multica command", "git status", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Command(tc.in)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("Command(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestMessage(t *testing.T) {
	const iss = "11111111-1111-1111-1111-111111111111"
	const other = "22222222-2222-2222-2222-222222222222"

	in := "Read the issue with `multica issue get " + iss + " --compact --output json`.\n" +
		"Post:\n    multica issue comment add " + iss + " --parent c-1 --content-file ./reply.md --output table && rm ./reply.md\n" +
		"Checkin: `multica issue wakeup checkin " + iss + " w-1 --note \"<what you checked>\"`.\n" +
		"Fetch: `multica attachment download <id>` and `multica attachment upload <local-path>`.\n" +
		"Do NOT run `multica issue get` or `multica issue comment list`; exit via `multica squad activity`.\n" +
		"> `multica issue get` and `multica issue comment list` and `multica issue get " + iss + "` are slow.\n" +
		">`multica squad activity` and `multica attachment download <id>`.\n" +
		"Read the parent: `multica issue children " + other + " --output json`.\n" +
		"For repository work, use the listed checkout command directly with --ref for a requested revision. Check the returned path.\n" +
		"> For repository work, use the listed checkout command directly with --ref for a requested revision.\n" +
		"```json\n{\"description\":\"Run `multica issue get " + other + "`.\"}\n```\n" +
		"Use the trigger comment ID below, do NOT reuse --parent values from previous turns.\n" +
		"The scan is the same command with `--roots-only --summary` in place of `--thread ... --tail 30`.\n" +
		"> My script has `--parent`.\n" +
		"The last: `multica issue runs`"

	want := "Read the issue with `gc-task show " + iss + "`.\n" +
		"Post:\n    gc-task comment " + iss + " --reply-to c-1 --file ./reply.md && rm ./reply.md\n" +
		"Checkin: `gc-task wake check w-1 --note \"<what you checked>\"`.\n" +
		"Fetch: `gc-task file <id>` and `gc-task attach <local-path>`.\n" +
		"Do NOT run `gc-task show` or `gc-task comments`; exit via `gc-task outcome`.\n" +
		"> `multica issue get` and `multica issue comment list` and `multica issue get " + iss + "` are slow.\n" +
		">`multica squad activity` and `multica attachment download <id>`.\n" +
		"Read the parent: `gc-task show " + other + " --children`.\n" +
		"For repository work, get the listed repository with `git clone`, and check out the revision that the task names. Check the returned path.\n" +
		"> For repository work, use the listed checkout command directly with --ref for a requested revision.\n" +
		"```json\n{\"description\":\"Run `multica issue get " + other + "`.\"}\n```\n" +
		"Use the trigger comment ID below, do NOT reuse --reply-to values from previous turns.\n" +
		"The scan is the same command with `--threads` in place of `--thread ... --tail 30`.\n" +
		"> My script has `--parent`.\n" +
		"The last: `gc-task history`"

	got := Message(in)
	if got != want {
		t.Fatalf("Message mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

// Multica puts ">" only before the first line of a comment. Its own commands come after it.
func TestMessageAfterACodeBlockOfAPerson(t *testing.T) {
	const cmd, want = "Read it with `multica issue get`.\n", "Read it with `gc-task show`.\n"
	for name, comment := range map[string]string{
		"starts with a block":      "> ```sh\nmultica issue get\n```\n\n",
		"a block later":            "> Look:\n```\nmultica issue get\n```\n\n",
		"a block in a longer one":  "> ````\n```\nmultica issue get\n````\n\n",
		"each line has the mark":   "  > ```\n  > multica issue get\n  > ```\n",
		"more than one block":      "> ```\na\n```\nand\n```\nmultica issue get\n```\n\n",
		"three marks in the words": "> Use ``` for code.\n\n",
	} {
		if got := Message(comment + cmd); got != comment+want {
			t.Errorf("%s:\n%s", name, got)
		}
	}
	// A block with no end is no block: the commands of Multica after it stay usable, and its
	// own record of the task (JSON) stays as it is.
	record := "```json\n{\"description\":\"`multica issue get`\"}\n```\n"
	if got := Message("> ```\nx\n\n" + cmd + record + cmd); got != "> ```\nx\n\n"+want+record+want {
		t.Errorf("a block with no end:\n%s", got)
	}
}

func TestLeftover(t *testing.T) {
	text := "There is no `multica` program here.\n" +
		"Allowed: `multica chat history`, `multica workspace get --output json`, `multica app list`.\n" +
		"Unexpected: `multica doc folder create`, `multica issue frobnicate ISS-1` and `\"$MULTICA_CLI_PATH\" repo checkout https://example.com/a/b --fresh`.\n"
	got := Leftover(text)
	want := []string{
		"multica doc folder create",
		"multica issue frobnicate ISS-1",
		`"$MULTICA_CLI_PATH" repo checkout https://example.com/a/b --fresh`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Leftover = %#v, want %#v", got, want)
	}
}
