package wire

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

func TestFillLegacy(t *testing.T) {
	t.Run("sets both for multica", func(t *testing.T) {
		r := RunRequest{
			Key: key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "iss1"},
			Env: map[string]string{"MULTICA_AGENT_NAME": "My Agent", "MULTICA_TASK_ID": "task-1"},
		}
		r.FillLegacy()
		if r.AgentName != "My Agent" || r.ExternalRunID != "task-1" {
			t.Fatalf("got AgentName=%q ExternalRunID=%q", r.AgentName, r.ExternalRunID)
		}
	})

	t.Run("keeps values that are already set", func(t *testing.T) {
		r := RunRequest{
			Key:           key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "iss1"},
			AgentName:     "Set Agent",
			ExternalRunID: "set-run",
			Env:           map[string]string{"MULTICA_AGENT_NAME": "Env Agent", "MULTICA_TASK_ID": "env-run"},
		}
		r.FillLegacy()
		if r.AgentName != "Set Agent" || r.ExternalRunID != "set-run" {
			t.Fatalf("got AgentName=%q ExternalRunID=%q", r.AgentName, r.ExternalRunID)
		}

		// One set, one empty: only the empty field gets the legacy value.
		r2 := RunRequest{
			Key:       key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "iss1"},
			AgentName: "Set Agent",
			Env:       map[string]string{"MULTICA_AGENT_NAME": "Env Agent", "MULTICA_TASK_ID": "env-run"},
		}
		r2.FillLegacy()
		if r2.AgentName != "Set Agent" || r2.ExternalRunID != "env-run" {
			t.Fatalf("partial: got AgentName=%q ExternalRunID=%q", r2.AgentName, r2.ExternalRunID)
		}
	})

	t.Run("does nothing for local or unknown platform", func(t *testing.T) {
		for _, k := range []key.Key{
			key.Local("claude", "t1"),
			{Platform: "linear", Scope: "team1", Agent: "ag1", Kind: key.KindTask, TaskID: "t1"},
			{Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "iss1"},
		} {
			r := RunRequest{
				Key: k,
				Env: map[string]string{"MULTICA_AGENT_NAME": "Env Agent", "MULTICA_TASK_ID": "env-run"},
			}
			r.FillLegacy()
			if r.AgentName != "" || r.ExternalRunID != "" {
				t.Fatalf("platform %q: got AgentName=%q ExternalRunID=%q", k.Platform, r.AgentName, r.ExternalRunID)
			}
		}
	})
}

func TestLegacyEnvPrefixAndTaskToolJSON(t *testing.T) {
	if got := LegacyEnvPrefix(key.Key{Platform: key.PlatformMultica}); got != "MULTICA_" {
		t.Fatalf("multica prefix = %q, want MULTICA_", got)
	}
	if got := LegacyEnvPrefix(key.Local("claude", "t1")); got != "" {
		t.Fatalf("local prefix = %q, want empty", got)
	}
	if got := LegacyEnvPrefix(key.Key{Platform: "acme"}); got != "" {
		t.Fatalf("acme prefix = %q, want empty", got)
	}

	bOff, _ := json.Marshal(RunRequest{Key: key.Local("claude", "t1")})
	if strings.Contains(string(bOff), "task_tool") {
		t.Fatalf("task_tool=false should omit field: %s", bOff)
	}
	bOn, _ := json.Marshal(RunRequest{Key: key.Local("claude", "t1"), TaskTool: true})
	if !strings.Contains(string(bOn), `"task_tool":true`) {
		t.Fatalf("task_tool=true missing field: %s", bOn)
	}
	var decoded RunRequest
	if err := json.Unmarshal(bOn, &decoded); err != nil || !decoded.TaskTool {
		t.Fatalf("decode TaskTool: %+v %v", decoded, err)
	}
}
