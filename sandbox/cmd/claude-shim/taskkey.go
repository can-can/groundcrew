package main

import (
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

const (
	markerRel  = ".multica/daemon_task_context.json"
	markerName = "multica-daemon-task"
)

type marker struct {
	ManagedBy     string `json:"managed_by"`
	AgentID       string `json:"agent_id"`
	IssueID       string `json:"issue_id"`
	ChatSessionID string `json:"chat_session_id"`
}

// Resolve builds the Key of a Multica task from the task marker (walking up
// from cwd) and env.
func Resolve(env map[string]string, cwd string, readFile func(string) ([]byte, error)) (key.Key, error) {
	ws, ag := env["MULTICA_WORKSPACE_ID"], env["MULTICA_AGENT_ID"]
	if ws == "" {
		return key.Key{}, errors.New("MULTICA_WORKSPACE_ID is empty")
	}
	if ag == "" {
		return key.Key{}, errors.New("MULTICA_AGENT_ID is empty")
	}
	k := key.Key{Platform: key.PlatformMultica, Scope: ws, Agent: ag}
	dir := filepath.Clean(cwd)
	for {
		if b, err := readFile(filepath.Join(dir, markerRel)); err == nil {
			var m marker
			if json.Unmarshal(b, &m) == nil && m.ManagedBy == markerName && m.AgentID == ag {
				if m.IssueID != "" {
					k.Kind, k.TaskID = key.KindIssue, m.IssueID
					return k, nil
				}
				if m.ChatSessionID != "" {
					k.Kind, k.TaskID = key.KindChat, m.ChatSessionID
					return k, nil
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if id := env["MULTICA_AUTOPILOT_RUN_ID"]; id != "" {
		k.Kind, k.TaskID = key.KindAutopilot, id
		return k, nil
	}
	if id := env["MULTICA_TASK_ID"]; id != "" {
		k.Kind, k.TaskID = key.KindTask, id
		return k, nil
	}
	return key.Key{}, errors.New("cannot resolve key: no marker IDs, MULTICA_AUTOPILOT_RUN_ID or MULTICA_TASK_ID")
}
