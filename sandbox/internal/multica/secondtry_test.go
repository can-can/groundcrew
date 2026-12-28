package multica

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/tasktool"
)

// A chat shows each file that has the ID of its run. So a second try of the same request
// must not give a file to Multica again that Multica has.
func TestSecondTryDoesNotUploadAgain(t *testing.T) {
	const a, b = "0000000000000000000000000000000a", "0000000000000000000000000000000b"
	var mu sync.Mutex
	var got []string
	down := true
	f := newTTFix(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path != "/api/upload-file" {
			http.NotFound(w, r)
			return
		}
		must(t, r.ParseMultipartForm(1<<20))
		name := r.MultipartForm.File["file"][0].Filename
		if name == "b.png" && down {
			down = false
			http.Error(w, `{"error":"away"}`, http.StatusServiceUnavailable)
			return
		}
		got = append(got, name)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "att-" + name, "filename": name, "content_type": "image/png"})
	})
	f.brokerIn[a], f.brokerIn[b] = []byte("A"), []byte("B")
	const run = "66666666-6666-6666-6666-666666666666"
	chat := adapter.Key{Platform: key.PlatformMultica, Scope: ttWorkspace, Agent: ttAgent, Kind: key.KindChat, TaskID: "chat-9"}
	must(t, f.runs.Put(run, RunRecord{Token: ttToken, WorkspaceID: ttWorkspace, AgentID: ttAgent, Kind: "chat", TaskID: "chat-9"}))
	call := func(id string) (adapter.ToolResult, error) {
		return f.callRaw(adapter.ToolParams{Key: chat, ExternalRunID: run, RequestID: id, Op: string(tasktool.Attach), Args: json.RawMessage(`{}`),
			Files: []adapter.ToolFile{{ID: a, Name: "a.png", Size: 1}, {ID: b, Name: "b.png", Size: 1}}})
	}
	if _, err := call("r1"); err == nil {
		t.Fatal("the first try has no error")
	}
	res, err := call("r1")
	if err != nil || !slices.Equal(got, []string{"a.png", "b.png"}) || !strings.Contains(string(res.Result), "att-a.png") || !strings.Contains(string(res.Result), "att-b.png") {
		t.Fatalf("Multica has the files %v, res=%s err=%v", got, res.Result, err)
	}
	// A different request of the agent gives the files again.
	if _, err := call("r2"); err != nil || len(got) != 4 {
		t.Fatalf("Multica has the files %v, err=%v", got, err)
	}
}

// Multica makes a new record for each decision of a squad leader. The decision of a run
// whose answer was lost is in the events of the task.
func TestSecondTryOfAnOutcome(t *testing.T) {
	var mu sync.Mutex
	var events []map[string]any
	f := newTTFix(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/issues/" + ttIssue + "/timeline":
			_ = json.NewEncoder(w).Encode(events)
		case "POST /api/issues/" + ttIssue + "/squad-evaluated":
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			events = append(events, map[string]any{"type": "activity", "action": "squad_leader_evaluated", "actor_id": ttAgent,
				"details": map[string]any{"outcome": in["outcome"], "reason": in["reason"], "task_id": r.Header.Get("X-Task-ID")}})
			panic(http.ErrAbortHandler) // the record is there, the answer is lost
		default:
			http.NotFound(w, r)
		}
	})
	records := func() int { mu.Lock(); defer mu.Unlock(); return len(events) }
	argv := []string{"outcome", "action", "--reason", "Gave it to the coder"}
	if _, err := f.callCLI(f.defaultKey, ttExtRun, "r1", argv, nil); err == nil {
		t.Fatal("the first try has no error")
	}
	f.p.answers = answers{} // the adapter started again
	res, err := f.callCLI(f.defaultKey, ttExtRun, "r1", argv, nil)
	if err != nil || records() != 1 || !strings.Contains(string(res.Result), "squad_leader_evaluated") {
		t.Fatalf("%d records, res=%+v err=%v", records(), res, err)
	}
	// A different decision of the same run is a new record.
	_, _ = f.callCLI(f.defaultKey, ttExtRun, "r2", []string{"outcome", "no_action", "--reason", "The coder has the answer"}, nil)
	if n := records(); n != 2 {
		t.Fatalf("%d records", n)
	}
}

// gc-task has no option for a second task with the same title.
func TestDuplicateTaskNamesNoOption(t *testing.T) {
	f := newTTFix(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/api/issues" {
			http.Error(w, `{"code":"active_duplicate_issue","error":"An active issue DEMO-7 already has this title. Set allow_duplicate=true or use --allow-duplicate to create another."}`, http.StatusConflict)
			return
		}
		http.NotFound(w, r)
	})
	res, err := f.callCLI(f.defaultKey, ttExtRun, "r1", []string{"create", "--title", "Same"}, nil)
	if err != nil || res.Refused != "An active issue DEMO-7 already has this title." {
		t.Fatalf("refused %q, err=%v", res.Refused, err)
	}
}
