package tasktool

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestParseTable(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want Request
	}{
		{
			name: "show default task",
			args: []string{"show", "--fields", "id,title,status", "--compact", "--output", "json"},
			want: Request{
				Op:   Show,
				Args: map[string]any{"fields": "id,title,status"},
			},
		},
		{
			name: "show with task and children",
			args: []string{"show", "DEMO-7", "--children"},
			want: Request{
				Op:   Show,
				Task: "DEMO-7",
				Args: map[string]any{"children": true},
			},
		},
		{
			name: "comments threads",
			args: []string{"comments", "DEMO-7", "--threads", "--since=2026-01-01T00:00:00Z", "--output=json"},
			want: Request{
				Op:   Comments,
				Task: "DEMO-7",
				Args: map[string]any{"threads": true, "since": "2026-01-01T00:00:00Z"},
			},
		},
		{
			name: "comments thread with tail and cursor",
			args: []string{"comments", "--thread", "c-1", "--tail", "30", "--before", "cur-1", "--full"},
			want: Request{
				Op:   Comments,
				Args: map[string]any{"thread": "c-1", "tail": float64(30), "before": "cur-1", "full": true},
			},
		},
		{
			name: "comments recent",
			args: []string{"comments", "--recent", "5"},
			want: Request{
				Op:   Comments,
				Args: map[string]any{"recent": float64(5)},
			},
		},
		{
			name: "comment with two attaches and steer",
			args: []string{"comment", "DEMO-7", "--file", "./reply.md", "--reply-to", "c-1", "--attach", "a.png", "--attach=b.png", "--steer", "r-1", "--steer", "r-2", "--steer-active"},
			want: Request{
				Op:    Comment,
				Task:  "DEMO-7",
				Args:  map[string]any{"file": "./reply.md", "reply_to": "c-1", "attach": []string{"a.png", "b.png"}, "steer": []string{"r-1", "r-2"}, "steer_active": true},
				Files: []string{"./reply.md", "a.png", "b.png"},
			},
		},
		{
			name: "comments legacy roots-only summary",
			args: []string{"comments", "DEMO-7", "--roots-only", "--summary", "--compact", "--output", "json"},
			want: Request{
				Op:   Comments,
				Task: "DEMO-7",
				Args: map[string]any{"threads": true},
			},
		},
		{
			name: "comment with legacy aliases",
			args: []string{"comment", "--content-file", "reply.md", "--parent", "c-9", "--attachment", "shot.png", "--output", "table"},
			want: Request{
				Op:    Comment,
				Args:  map[string]any{"file": "reply.md", "reply_to": "c-9", "attach": []string{"shot.png"}},
				Files: []string{"reply.md", "shot.png"},
			},
		},
		{
			name: "outcome",
			args: []string{"outcome", "no_action", "--reason", "handled already"},
			want: Request{
				Op:   Outcome,
				Args: map[string]any{"outcome": "no_action", "reason": "handled already"},
			},
		},
		{
			name: "outcome with task",
			args: []string{"outcome", "DEMO-7", "action", "--reason", "assigned to bob"},
			want: Request{
				Op:   Outcome,
				Task: "DEMO-7",
				Args: map[string]any{"outcome": "action", "reason": "assigned to bob"},
			},
		},
		{
			name: "history active",
			args: []string{"history", "DEMO-7", "--active"},
			want: Request{
				Op:   History,
				Task: "DEMO-7",
				Args: map[string]any{"active": true},
			},
		},
		{
			name: "history events",
			args: []string{"history", "--events"},
			want: Request{
				Op:   History,
				Args: map[string]any{"events": true},
			},
		},
		{
			name: "history run steps",
			args: []string{"history", "--run", "run-1", "--since", "12"},
			want: Request{
				Op:   History,
				Args: map[string]any{"run": "run-1", "since": float64(12)},
			},
		},
		{
			name: "status default task",
			args: []string{"status", "done"},
			want: Request{
				Op:   Status,
				Args: map[string]any{"status": "done"},
			},
		},
		{
			name: "status explicit task with flags",
			args: []string{"status", "DEMO-7", "cancelled", "--duplicate-of", "DEMO-1", "--no-start"},
			want: Request{
				Op:   Status,
				Task: "DEMO-7",
				Args: map[string]any{"status": "cancelled", "duplicate_of": "DEMO-1", "no_start": true},
			},
		},
		{
			name: "wake list",
			args: []string{"wake", "list"},
			want: Request{
				Op:   Wake,
				Args: map[string]any{"action": "list"},
			},
		},
		{
			name: "wake get",
			args: []string{"wake", "get", "w-1"},
			want: Request{
				Op:   Wake,
				Args: map[string]any{"action": "get", "id": "w-1"},
			},
		},
		{
			name: "wake off",
			args: []string{"wake", "off", "w-1"},
			want: Request{
				Op:   Wake,
				Args: map[string]any{"action": "off", "id": "w-1"},
			},
		},
		{
			name: "wake check",
			args: []string{"wake", "check", "w-1", "--note", "nothing new"},
			want: Request{
				Op:   Wake,
				Args: map[string]any{"action": "check", "id": "w-1", "note": "nothing new"},
			},
		},
		{
			name: "wake create after",
			args: []string{"wake", "create", "--instruction-file", "wake.md", "--after", "10m", "--reply-to", "c-2", "--expires-in", "24h", "--on-timeout", "wake"},
			want: Request{
				Op:    Wake,
				Args:  map[string]any{"action": "create", "instruction_file": "wake.md", "after": "10m", "reply_to": "c-2", "expires_in": "24h", "on_timeout": "wake"},
				Files: []string{"wake.md"},
			},
		},
		{
			name: "wake create until-pr",
			args: []string{"wake", "create", "--instruction-file", "wake.md", "--until-pr", "checks"},
			want: Request{
				Op:    Wake,
				Args:  map[string]any{"action": "create", "instruction_file": "wake.md", "until_pr": "checks"},
				Files: []string{"wake.md"},
			},
		},
		{
			name: "wake create until-children-done",
			args: []string{"wake", "create", "--instruction-file", "wake.md", "--until-children-done"},
			want: Request{
				Op:    Wake,
				Args:  map[string]any{"action": "create", "instruction_file": "wake.md", "until_children_done": true},
				Files: []string{"wake.md"},
			},
		},
		{
			name: "wake create until-issue alias",
			args: []string{"wake", "create", "--instruction-file", "wake.md", "--until-issue", "DEMO-2"},
			want: Request{
				Op:    Wake,
				Args:  map[string]any{"action": "create", "instruction_file": "wake.md", "until_task": "DEMO-2"},
				Files: []string{"wake.md"},
			},
		},
		{
			name: "file default dir",
			args: []string{"file", "att-1"},
			want: Request{
				Op:   File,
				Args: map[string]any{"id": "att-1"},
				To:   ".",
			},
		},
		{
			name: "file custom dir",
			args: []string{"file", "att-1", "--to", "./shots"},
			want: Request{
				Op:   File,
				Args: map[string]any{"id": "att-1"},
				To:   "./shots",
			},
		},
		{
			name: "file output-dir alias",
			args: []string{"file", "att-1", "--output-dir", "./dl"},
			want: Request{
				Op:   File,
				Args: map[string]any{"id": "att-1"},
				To:   "./dl",
			},
		},
		{
			name: "attach one or more files",
			args: []string{"attach", "chart.png", "report.pdf"},
			want: Request{
				Op:    Attach,
				Args:  map[string]any{},
				Files: []string{"chart.png", "report.pdf"},
			},
		},
		{
			name: "find projects",
			args: []string{"find", "--projects", "--output", "json"},
			want: Request{
				Op:   Find,
				Args: map[string]any{"projects": true},
			},
		},
		{
			name: "find with words and options",
			args: []string{"find", "login", "bug", "--status", "todo,in_progress", "--project", "p-1", "--closed", "--limit", "10"},
			want: Request{
				Op:   Find,
				Args: map[string]any{"query": "login bug", "status": "todo,in_progress", "project": "p-1", "closed": true, "limit": float64(10)},
			},
		},
		{
			name: "find include-closed alias",
			args: []string{"find", "login", "--include-closed"},
			want: Request{
				Op:   Find,
				Args: map[string]any{"query": "login", "closed": true},
			},
		},
		{
			name: "ask with aliases",
			args: []string{"ask", "--questions", "q.json", "--content-file", "body.md", "--parent", "c-3"},
			want: Request{
				Op:    Ask,
				Args:  map[string]any{"questions": "q.json", "file": "body.md", "reply_to": "c-3"},
				Files: []string{"q.json", "body.md"},
			},
		},
		{
			name: "people",
			args: []string{"people", "--output", "json"},
			want: Request{
				Op:   People,
				Args: map[string]any{},
			},
		},
		{
			name: "doc find",
			args: []string{"doc", "find", "wishes", "of", "the", "owner", "--limit", "5", "--output", "json"},
			want: Request{
				Op:   Doc,
				Args: map[string]any{"action": "find", "query": "wishes of the owner", "limit": float64(5)},
			},
		},
		{
			name: "doc find all",
			args: []string{"doc", "find"},
			want: Request{Op: Doc, Args: map[string]any{"action": "find"}},
		},
		{
			name: "doc get",
			args: []string{"doc", "get", "d-1", "--output", "content"},
			want: Request{Op: Doc, Args: map[string]any{"action": "get", "id": "d-1"}},
		},
		{
			name: "doc create",
			args: []string{"doc", "create", "--title", "Plan", "--content-file", "plan.md", "--folder", "f-1", "--message", "first"},
			want: Request{
				Op:    Doc,
				Args:  map[string]any{"action": "create", "title": "Plan", "file": "plan.md", "folder": "f-1", "note": "first"},
				Files: []string{"plan.md"},
			},
		},
		{
			name: "doc edit",
			args: []string{"doc", "edit", "d-1", "--old", "5 USD", "--new", ""},
			want: Request{Op: Doc, Args: map[string]any{"action": "edit", "id": "d-1", "old": "5 USD", "new": ""}},
		},
		{
			name: "doc edit with files",
			args: []string{"doc", "edit", "d-1", "--old-file", "old.md", "--new-file", "new.md", "--note", "new price"},
			want: Request{
				Op:    Doc,
				Args:  map[string]any{"action": "edit", "id": "d-1", "old_file": "old.md", "new_file": "new.md", "note": "new price"},
				Files: []string{"old.md", "new.md"},
			},
		},
		{
			name: "create full",
			args: []string{
				"create", "--title", "Add check", "--file", "desc.md", "--status", "todo",
				"--priority", "high", "--assignee-id", "u-1", "--parent", "DEMO-1",
				"--stage", "2", "--project", "p-1", "--blocked-by", "DEMO-2", "--blocked-by", "DEMO-3",
				"--attach", "a.png", "--no-start",
			},
			want: Request{
				Op: Create,
				Args: map[string]any{
					"title":       "Add check",
					"file":        "desc.md",
					"status":      "todo",
					"priority":    "high",
					"assignee_id": "u-1",
					"parent":      "DEMO-1",
					"stage":       float64(2),
					"project":     "p-1",
					"blocked_by":  []string{"DEMO-2", "DEMO-3"},
					"attach":      []string{"a.png"},
					"no_start":    true,
				},
				Files: []string{"desc.md", "a.png"},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse(tc.args)
			if err != nil {
				t.Fatalf("Parse(%v): unexpected error: %v", tc.args, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Parse(%v):\n got  %#v\n want %#v", tc.args, got, tc.want)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	const contentErr = "Write the text to a file in your work folder and use --file PATH: the shell changes long texts."
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"empty", nil, "gc-task --help"},
		{"unknown op", []string{"bogus"}, "gc-task --help"},
		{"outcome maybe", []string{"outcome", "maybe", "--reason", "x"}, "gc-task outcome --help"},
		{"outcome no reason", []string{"outcome", "action"}, "--reason"},
		{"comment no file", []string{"comment"}, "gc-task comment --help"},
		{"comment inline content", []string{"comment", "--content", "hi"}, contentErr},
		{"comment content stdin", []string{"comment", "--content-stdin"}, contentErr},
		{"unknown option names op help", []string{"comment", "--bogus", "x"}, "gc-task comment --help"},
		{"unknown short option", []string{"file", "att-1", "-o", "dir"}, "gc-task file --help"},
		{"status missing value", []string{"status"}, "gc-task status --help"},
		{"wake create two triggers", []string{"wake", "create", "--instruction-file", "w.md", "--after", "5m", "--every", "1h"}, "gc-task wake --help"},
		{"wake create bad until-pr", []string{"wake", "create", "--instruction-file", "w.md", "--until-pr", "open"}, "gc-task wake --help"},
		{"wake check no note", []string{"wake", "check", "w-1"}, "--note"},
		{"ask missing questions", []string{"ask", "--file", "a.md"}, "--questions"},
		{"create both assignees", []string{"create", "--title", "x", "--assignee", "a", "--assignee-id", "1"}, "gc-task create --help"},
		{"comments threads and thread", []string{"comments", "--threads", "--thread", "c-1"}, "gc-task comments --help"},
		{"comments tail without thread", []string{"comments", "--tail", "10"}, "gc-task comments --help"},
		{"history since without run", []string{"history", "--since", "5"}, "gc-task history --help"},
		{"file missing id", []string{"file"}, "gc-task file --help"},
		{"attach missing path", []string{"attach"}, "gc-task attach --help"},
		{"find projects with status", []string{"find", "--projects", "--status", "todo"}, "gc-task find --help"},
		{"doc no action", []string{"doc"}, "gc-task doc --help"},
		{"doc unknown action", []string{"doc", "update", "d-1"}, "gc-task doc --help"},
		{"doc get no id", []string{"doc", "get"}, "gc-task doc --help"},
		{"doc create no title", []string{"doc", "create", "--file", "a.md"}, "--title"},
		{"doc create no file", []string{"doc", "create", "--title", "x"}, "--file"},
		{"doc create inline content", []string{"doc", "create", "--title", "x", "--content", "hi"}, contentErr},
		{"doc edit no old", []string{"doc", "edit", "d-1", "--new", "x"}, "--old"},
		{"doc edit empty old", []string{"doc", "edit", "d-1", "--old", "", "--new", "x"}, "--old"},
		{"doc edit two olds", []string{"doc", "edit", "d-1", "--old", "x", "--old-file", "o.md", "--new", "y"}, "--old"},
		{"doc edit no new", []string{"doc", "edit", "d-1", "--old", "x"}, "--new"},
		{"doc edit no id", []string{"doc", "edit", "--old", "x", "--new", "y"}, "gc-task doc --help"},
		{"find projects with words", []string{"find", "bug", "--projects"}, "gc-task find --help"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.args)
			if err == nil {
				t.Fatalf("Parse(%v): expected error containing %q, got nil", tc.args, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse(%v): error %q does not contain %q", tc.args, err.Error(), tc.want)
			}
		})
	}
}

func TestHelp(t *testing.T) {
	h := Help()
	if len(h) >= 5000 {
		t.Fatalf("Help() is %d bytes, must stay below 5 KB", len(h))
	}
	for _, want := range []string{
		"- `gc-task show",
		"- `gc-task comments",
		"- `gc-task comment",
		"- `gc-task outcome",
		"- `gc-task history",
		"- `gc-task status",
		"- `gc-task wake",
		"- `gc-task file",
		"- `gc-task attach",
		"- `gc-task find",
		"- `gc-task ask",
		"- `gc-task people",
		"- `gc-task create",
		"- `gc-task doc",
		"[@Name](mention://agent/ID)",
		"--file",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("Help() missing %q", want)
		}
	}
	for _, op := range []Op{Show, Comments, Comment, Outcome, History, Status, Wake, File, Attach, Find, Ask, People, Create, Doc} {
		oh := OpHelp(op)
		if !strings.Contains(oh, "gc-task "+string(op)) {
			t.Errorf("OpHelp(%q) = %q, missing command name", op, oh)
		}
	}
	// An agent that does not know this writes that it cannot show a picture.
	for _, op := range []Op{Comment, Create} {
		if oh := OpHelp(op); !strings.Contains(oh, "![name](./a.png)") {
			t.Errorf("OpHelp(%q) = %q, does not tell how to show a picture", op, oh)
		}
	}
	// An agent that does not know the limit makes its evidence, and then cannot send it.
	for text, in := range map[string]string{"Help()": h, "comment": OpHelp(Comment), "create": OpHelp(Create), "attach": OpHelp(Attach)} {
		if !strings.Contains(in, "at most 20 attachments, 50 MB each and 100 MB together") {
			t.Errorf("the help %s does not give the limit of attachments: %q", text, in)
		}
	}
	if OpHelp("unknown") != "" {
		t.Errorf("OpHelp(unknown) = %q, want empty", OpHelp("unknown"))
	}
}

func TestAskOpHelpFormat(t *testing.T) {
	oh := OpHelp(Ask)
	for _, want := range []string{
		"1 to 4",
		"2 to 6",
		"single",
		"multiple",
		"starts the next run",
	} {
		if !strings.Contains(oh, want) {
			t.Errorf("OpHelp(Ask) missing %q:\n%s", want, oh)
		}
	}
	start := strings.IndexByte(oh, '{')
	end := strings.LastIndexByte(oh, '}')
	if start < 0 || end <= start {
		t.Fatalf("OpHelp(Ask) has no JSON example:\n%s", oh)
	}
	var doc struct {
		Questions []struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Title   string `json:"title"`
			Options []struct {
				ID          string `json:"id"`
				Label       string `json:"label"`
				Description string `json:"description"`
				Recommended bool   `json:"recommended"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal([]byte(oh[start:end+1]), &doc); err != nil {
		t.Fatalf("OpHelp(Ask) JSON example invalid: %v\n%s", err, oh[start:end+1])
	}
	if len(doc.Questions) == 0 || len(doc.Questions[0].Options) < 2 {
		t.Fatalf("OpHelp(Ask) JSON example incomplete: %+v", doc)
	}
	q := doc.Questions[0]
	if q.ID == "" || (q.Type != "single" && q.Type != "multiple") || q.Title == "" {
		t.Fatalf("OpHelp(Ask) question fields incomplete: %+v", q)
	}
	if q.Options[0].ID == "" || q.Options[0].Label == "" || q.Options[0].Description == "" || !q.Options[0].Recommended {
		t.Fatalf("OpHelp(Ask) option fields incomplete: %+v", q.Options[0])
	}
}
