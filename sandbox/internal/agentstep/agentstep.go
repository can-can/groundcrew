// Package agentstep gives one line of text about what an agent does now: the tool that
// it calls, or the first line of what it says.
package agentstep

import (
	"encoding/json"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// fields are the fields of a tool call that say what it does, the best first.
var fields = []string{"description", "command", "cmd", "file_path", "path", "skill", "url", "query", "pattern", "prompt"}

// ToolLine gives one line of at most n bytes about the input of a tool call ("": the
// input has nothing to show). The secrets that Groundcrew knows are not in it.
func ToolLine(in map[string]any, n int) string {
	for _, f := range fields {
		var s string
		switch v := in[f].(type) {
		case string:
			s = v
		case []any: // Codex gives the parts of a command
			b, _ := json.Marshal(v)
			s = string(b)
		}
		if s = strings.Join(strings.Fields(s), " "); s != "" {
			return safetext.Cut(safetext.Secrets(s), n)
		}
	}
	return ""
}

// Of gives the step in one line of the output of an agent program ("": none). It knows
// the JSON lines of Claude Code and Codex. A line that is not JSON is a text of the
// program. A JSON line in a different form has no step.
func Of(line []byte, n int) string {
	text := strings.TrimSpace(string(line))
	if text == "" {
		return ""
	}
	if text[0] != '{' {
		return say(text, n)
	}
	var v struct {
		Type    string `json:"type"`
		Method  string `json:"method"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Item   item `json:"item"` // codex exec --json
		Params struct {
			Item item `json:"item"`
		} `json:"params"` // codex app-server
	}
	if json.Unmarshal([]byte(text), &v) != nil {
		return ""
	}
	switch {
	case v.Type == "assistant":
		return claude(v.Message.Content, n)
	case v.Method == "item/started", v.Method == "item/completed":
		return v.Params.Item.step(n)
	case v.Type == "item.started", v.Type == "item.completed":
		return v.Item.step(n)
	}
	return ""
}

// claude gives the last step in a message of Claude Code.
func claude(content json.RawMessage, n int) (step string) {
	var parts []struct {
		Type  string         `json:"type"`
		Text  string         `json:"text"`
		Name  string         `json:"name"`
		Input map[string]any `json:"input"`
	}
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	for _, p := range parts {
		switch p.Type {
		case "text":
			if s := say(p.Text, n); s != "" {
				step = s
			}
		case "tool_use":
			step = tool(p.Name, ToolLine(p.Input, n), n)
		}
	}
	return step
}

// item is a part of a turn of Codex. The app-server writes the types as
// commandExecution, and "codex exec" as command_execution.
type item struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Command any    `json:"command"`
	Query   string `json:"query"`
	Server  string `json:"server"`
	Tool    string `json:"tool"`
	Changes any    `json:"changes"`
}

func (i item) step(n int) string {
	switch strings.ToLower(strings.ReplaceAll(i.Type, "_", "")) {
	case "agentmessage":
		return say(i.Text, n)
	case "commandexecution":
		return tool("Command", ToolLine(map[string]any{"command": i.Command}, n), n)
	case "websearch":
		return tool("Web search", ToolLine(map[string]any{"query": i.Query}, n), n)
	case "mcptoolcall":
		return tool(strings.Trim(i.Server+"."+i.Tool, "."), "", n)
	case "filechange":
		return tool("Edit", i.file(), n)
	}
	return ""
}

// file gives the first file of a change: a list of {path}, or an object by path.
func (i item) file() string {
	switch v := i.Changes.(type) {
	case []any:
		for _, c := range v {
			if m, ok := c.(map[string]any); ok {
				path, _ := m["path"].(string)
				return path
			}
		}
	case map[string]any:
		if len(v) == 1 {
			for path := range v {
				return path
			}
		}
	}
	return ""
}

func tool(name, what string, n int) string {
	switch {
	case name == "":
		return ""
	case what != "":
		name += ": " + what
	}
	return safetext.Line(safetext.Secrets(name), n)
}

// say gives the first line of a text that has a word.
func say(text string, n int) string {
	for line := range strings.Lines(text) {
		line = strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(line), "**", ""), "#*->` ")
		if line = safetext.Line(safetext.Secrets(line), n); line != "" {
			return line
		}
	}
	return ""
}
