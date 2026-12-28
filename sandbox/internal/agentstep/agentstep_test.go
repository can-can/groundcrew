package agentstep

import (
	"strings"
	"testing"
)

func TestOf(t *testing.T) {
	for line, want := range map[string]string{
		"":           "",
		"  \t ":      "",
		"## Done\r":  "Done",
		"- a\x07 b ": "a b",
		// Claude Code
		`{"type":"assistant","message":{"content":[{"type":"text","text":"\n**I run the tests.**\nThen more."}]}}`:                                                           "I run the tests.",
		`{"type":"assistant","message":{"content":[{"type":"text","text":"I look."},{"type":"tool_use","name":"Bash","input":{"command":"go test\n ./..."}}]}}`:              "Bash: go test ./...",
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"x","description":"Run the tests"}}]}}`:                               "Bash: Run the tests",
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"TodoWrite","input":{"todos":[]}}]}}`:                                                           "TodoWrite",
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"git push https://x:ghp_0123456789abcdefghijABCDEFGHIJ012345@h"}}]}}`: "Bash: git push https://[REDACTED]@h",
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":"secret plan"}]}}`:                                                                          "",
		`{"type":"assistant","message":{"content":"text"}}`:                                                                                                                  "",
		`{"type":"user","message":{"content":[{"type":"text","text":"the task"}]}}`:                                                                                          "",
		`{"type":"result","result":"All good"}`: "",
		// Codex app-server
		`{"method":"item/started","params":{"item":{"type":"commandExecution","command":"npm test"}}}`:                  "Command: npm test",
		`{"method":"item/started","params":{"item":{"type":"commandExecution","command":["bash","-lc","ls"]}}}`:         `Command: ["bash","-lc","ls"]`,
		`{"method":"item/completed","params":{"item":{"type":"agentMessage","text":"The test passes."}}}`:               "The test passes.",
		`{"method":"item/started","params":{"item":{"type":"agentMessage","text":""}}}`:                                 "",
		`{"method":"item/started","params":{"item":{"type":"mcpToolCall","server":"mobbin","tool":"search_screens"}}}`:  "mobbin.search_screens",
		`{"method":"item/started","params":{"item":{"type":"fileChange","changes":[{"path":"a/b.go","kind":"edit"}]}}}`: "Edit: a/b.go",
		`{"method":"item/started","params":{"item":{"type":"fileChange","changes":{"a/b.go":{}}}}}`:                     "Edit: a/b.go",
		`{"method":"item/started","params":{"item":{"type":"reasoning","text":"x"}}}`:                                   "",
		`{"method":"turn/started","params":{"turn":{"id":"1"}}}`:                                                        "",
		// codex exec --json
		`{"type":"item.started","item":{"type":"command_execution","command":"npm test"}}`: "Command: npm test",
		`{"type":"item.completed","item":{"type":"web_search","query":"go 1.26"}}`:         "Web search: go 1.26",
		// a different form, and a part of a line
		`{"event":"x"}`:         "",
		`{"type":"assistant","`: "",
	} {
		if got := Of([]byte(line), 120); got != want {
			t.Errorf("%s: got %q, want %q", line, got, want)
		}
	}
	if got := Of([]byte(strings.Repeat("é", 500)), 120); got != strings.Repeat("é", 120)+"…" {
		t.Errorf("a long line: %q", got)
	}
}
