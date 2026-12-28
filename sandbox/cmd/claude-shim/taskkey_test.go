package main

import (
	"os"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

func taskFS(files map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, os.ErrNotExist
	}
}

func baseTaskEnv() map[string]string {
	return map[string]string{"MULTICA_WORKSPACE_ID": "ws-1", "MULTICA_AGENT_ID": "ag-1", "MULTICA_TASK_ID": "task-1"}
}

const taskMarker = "/.multica/daemon_task_context.json"

func TestResolveIssueMarker(t *testing.T) {
	files := map[string]string{"/work/ws/abc" + taskMarker: `{"managed_by":"multica-daemon-task","agent_id":"ag-1","issue_id":"iss-1"}`}
	k, err := Resolve(baseTaskEnv(), "/work/ws/abc/workdir/sub", taskFS(files))
	if err != nil {
		t.Fatal(err)
	}
	if k.Platform != key.PlatformMultica || k.Kind != key.KindIssue || k.TaskID != "iss-1" || k.Scope != "ws-1" || k.Agent != "ag-1" {
		t.Fatalf("got %+v", k)
	}
}

func TestResolveSkipsOtherAgentMarker(t *testing.T) {
	files := map[string]string{
		"/work/ws/abc/inner" + taskMarker: `{"managed_by":"multica-daemon-task","agent_id":"other","issue_id":"iss-X"}`,
		"/work/ws/abc" + taskMarker:       `{"managed_by":"multica-daemon-task","agent_id":"ag-1","issue_id":"iss-1"}`,
	}
	k, err := Resolve(baseTaskEnv(), "/work/ws/abc/inner", taskFS(files))
	if err != nil || k.Platform != key.PlatformMultica || k.TaskID != "iss-1" {
		t.Fatalf("got %+v %v", k, err)
	}
}

func TestResolveSkipsRootMarkerWithoutIDs(t *testing.T) {
	files := map[string]string{"/work/ws" + taskMarker: `{"managed_by":"multica-daemon-task"}`}
	k, err := Resolve(baseTaskEnv(), "/work/ws/abc", taskFS(files))
	if err != nil || k.Platform != key.PlatformMultica || k.Kind != key.KindTask || k.TaskID != "task-1" {
		t.Fatalf("got %+v %v", k, err)
	}
}

func TestResolveChat(t *testing.T) {
	files := map[string]string{"/work/ws/abc" + taskMarker: `{"managed_by":"multica-daemon-task","agent_id":"ag-1","chat_session_id":"chat-9"}`}
	k, err := Resolve(baseTaskEnv(), "/work/ws/abc", taskFS(files))
	if err != nil || k.Platform != key.PlatformMultica || k.Kind != key.KindChat || k.TaskID != "chat-9" {
		t.Fatalf("got %+v %v", k, err)
	}
}

func TestResolveAutopilotEnv(t *testing.T) {
	env := baseTaskEnv()
	env["MULTICA_AUTOPILOT_RUN_ID"] = "run-5"
	k, err := Resolve(env, "/work/ws/abc", taskFS(nil))
	if err != nil || k.Platform != key.PlatformMultica || k.Kind != key.KindAutopilot || k.TaskID != "run-5" {
		t.Fatalf("got %+v %v", k, err)
	}
}

func TestResolveMissingAgentID(t *testing.T) {
	env := baseTaskEnv()
	delete(env, "MULTICA_AGENT_ID")
	if _, err := Resolve(env, "/work", taskFS(nil)); err == nil {
		t.Fatal("want error")
	}
	env = baseTaskEnv()
	delete(env, "MULTICA_WORKSPACE_ID")
	if _, err := Resolve(env, "/work", taskFS(nil)); err == nil {
		t.Fatal("want error")
	}
}
