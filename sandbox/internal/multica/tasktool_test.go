package multica

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/tasktool"
)

const (
	ttWorkspace = "11111111-1111-1111-1111-111111111111"
	ttAgent     = "22222222-2222-2222-2222-222222222222"
	ttIssue     = "33333333-3333-3333-3333-333333333333"
	ttExtRun    = "44444444-4444-4444-4444-444444444444"
	ttToken     = "mat_0123456789abcdef0123456789abcdef01234567"
)

type ttFix struct {
	t          *testing.T
	p          *Platform
	runs       *RunTokenStore
	mcSrv      *httptest.Server
	brokerSrv  *httptest.Server
	brokerMu   sync.Mutex
	brokerIn   map[string][]byte
	brokerOut  map[string][]byte
	defaultKey adapter.Key
}

func newTTFix(t *testing.T, mcHandler http.HandlerFunc) *ttFix {
	t.Helper()
	f := &ttFix{
		t:         t,
		brokerIn:  map[string][]byte{},
		brokerOut: map[string][]byte{},
		defaultKey: adapter.Key{
			Platform: key.PlatformMultica,
			Scope:    ttWorkspace,
			Agent:    ttAgent,
			Kind:     key.KindIssue,
			TaskID:   ttIssue,
		},
	}
	f.mcSrv = httptest.NewServer(mcHandler)
	t.Cleanup(f.mcSrv.Close)

	f.brokerSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const pfx = "/v1/adapters/multica/files/"
		if !strings.HasPrefix(r.URL.Path, pfx) {
			http.NotFound(w, r)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, pfx)
		switch r.Method {
		case http.MethodGet:
			f.brokerMu.Lock()
			b, ok := f.brokerIn[id]
			f.brokerMu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(b)
		case http.MethodPut:
			b, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			f.brokerMu.Lock()
			f.brokerOut[id] = b
			f.brokerMu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "method", http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(f.brokerSrv.Close)

	set := &Settings{Env: Env{BaseURL: f.mcSrv.URL, BrokerToken: mulBroker}}
	f.runs = &RunTokenStore{Dir: filepath.Join(t.TempDir(), "runs")}
	must(t, f.runs.Put(ttExtRun, RunRecord{
		Token:       ttToken,
		WorkspaceID: ttWorkspace,
		AgentID:     ttAgent,
		Kind:        string(key.KindIssue),
		TaskID:      ttIssue,
	}))
	f.p = New(set, "", "")
	f.p.Runs = f.runs
	f.p.Adapter = &adapter.Client{
		URL:      f.brokerSrv.URL,
		Platform: key.PlatformMultica,
		Token:    func() (string, error) { return "adapter-tok", nil },
	}
	return f
}

// callCLI parses gc-task argv using tasktool.Parse and runs task.tool through Platform.Calls.
func (f *ttFix) callCLI(k adapter.Key, extRunID, reqID string, argv []string, files []adapter.ToolFile) (adapter.ToolResult, error) {
	f.t.Helper()
	req, err := tasktool.Parse(argv)
	must(f.t, err)
	argsBytes, err := json.Marshal(req.Args)
	must(f.t, err)
	return f.callRaw(adapter.ToolParams{
		Key:           k,
		ExternalRunID: extRunID,
		RequestID:     reqID,
		Op:            string(req.Op),
		Task:          req.Task,
		Args:          argsBytes,
		Files:         files,
	})
}

func (f *ttFix) callRaw(params adapter.ToolParams) (adapter.ToolResult, error) {
	f.t.Helper()
	h := f.p.Calls()[adapter.TaskToolMethod]
	if h == nil {
		f.t.Fatal("TaskToolMethod not registered in Platform.Calls()")
	}
	raw, err := json.Marshal(params)
	must(f.t, err)
	out, err := h(context.Background(), raw)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	res, ok := out.(adapter.ToolResult)
	if !ok {
		f.t.Fatalf("unexpected return type %T", out)
	}
	return res, nil
}

func TestTaskToolAuthIdentityErrorsAndScrubbing(t *testing.T) {
	var mode string
	f := newTTFix(t, func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad token ` + r.Header.Get("Authorization") + `"}`))
		case "429":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"slow down"}`))
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
		case "echo-ok":
			// Echo all request headers back to prove scrubbing strips the task token.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":              ttIssue,
				"title":           "leaked " + r.Header.Get("Authorization") + " " + mulBroker,
				"pinned_comments": []any{},
			})
		case "parent":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"cannot create top-level comments; set parent_id (--parent) to c-1. Read ` + "`multica issue get DEMO-1 --output json`" + ` first."}`))
		case "echo-400":
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error": "invalid with " + r.Header.Get("Authorization") + " and " + mulDaemon,
			})
		default:
			http.NotFound(w, r)
		}
	})

	// 1. Missing record or mismatched key -> refused.
	for _, tc := range []struct {
		name string
		k    adapter.Key
		ext  string
	}{
		{"unknown run", f.defaultKey, "unknown-run"},
		{"wrong workspace", adapter.Key{Platform: key.PlatformMultica, Scope: "other-ws", Agent: ttAgent, Kind: key.KindIssue, TaskID: ttIssue}, ttExtRun},
		{"wrong agent", adapter.Key{Platform: key.PlatformMultica, Scope: ttWorkspace, Agent: "other-ag", Kind: key.KindIssue, TaskID: ttIssue}, ttExtRun},
		{"wrong task", adapter.Key{Platform: key.PlatformMultica, Scope: ttWorkspace, Agent: ttAgent, Kind: key.KindIssue, TaskID: "other-iss"}, ttExtRun},
	} {
		res, err := f.callCLI(tc.k, tc.ext, "r1", []string{"show"}, nil)
		if err != nil || res.Refused != "This run ended, or the adapter does not know it." {
			t.Errorf("%s: res=%+v err=%v", tc.name, res, err)
		}
	}

	// 2. Unknown operation -> ErrUnsupported.
	_, err := f.callRaw(adapter.ToolParams{Key: f.defaultKey, ExternalRunID: ttExtRun, RequestID: "u1", Op: "unknownop"})
	if !errors.Is(err, adapter.ErrUnsupported) {
		t.Fatalf("unknown op err = %v, want ErrUnsupported", err)
	}

	// 3. Token scrubbing on both 200 JSON and 400 Refused.
	mode = "echo-ok"
	res, err := f.callCLI(f.defaultKey, ttExtRun, "s1", []string{"show"}, nil)
	if err != nil || res.Refused != "" {
		t.Fatalf("echo-ok: res=%+v err=%v", res, err)
	}
	if strings.Contains(string(res.Result), ttToken) || strings.Contains(string(res.Result), mulBroker) {
		t.Fatalf("token leaked in 200 result: %s", res.Result)
	}
	if !json.Valid(res.Result) {
		t.Fatalf("scrubbed result is not valid JSON: %s", res.Result)
	}

	mode = "echo-400"
	res, err = f.callCLI(f.defaultKey, ttExtRun, "s2", []string{"show"}, nil)
	if err != nil || res.Refused == "" {
		t.Fatalf("echo-400: res=%+v err=%v", res, err)
	}
	if strings.Contains(res.Refused, ttToken) || strings.Contains(res.Refused, mulDaemon) {
		t.Fatalf("token leaked in 400 refused: %q", res.Refused)
	}

	// A refusal of Multica names the options and the commands of gc-task.
	mode = "parent"
	res, err = f.callCLI(f.defaultKey, ttExtRun, "s3", []string{"show"}, nil)
	if want := "cannot create top-level comments; set --reply-to to c-1. Read `gc-task show DEMO-1` first."; err != nil || res.Refused != want {
		t.Fatalf("refused: %q, want %q (err=%v)", res.Refused, want, err)
	}

	// 4. 429 and 500 become transient Go errors (so broker returns 503 and gc-task retries).
	for _, m := range []string{"429", "500"} {
		mode = m
		_, err = f.callCLI(f.defaultKey, ttExtRun, "err-"+m, []string{"show"}, nil)
		if err == nil {
			t.Errorf("status %s should return error", m)
		}
	}

	// 5. 401 deletes the run record and refuses with no token.
	mode = "401"
	res, err = f.callCLI(f.defaultKey, ttExtRun, "unauth", []string{"show"}, nil)
	if err != nil || res.Refused == "" || strings.Contains(res.Refused, ttToken) {
		t.Fatalf("401: res=%+v err=%v", res, err)
	}
	if _, ok := f.runs.Get(ttExtRun); ok {
		t.Fatal("401 did not delete run record")
	}
}

func TestTaskToolReadOperations(t *testing.T) {
	var extFileHitHeaders http.Header
	extSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		extFileHitHeaders = r.Header.Clone()
		_, _ = w.Write([]byte("EXTERNAL-PNG-DATA"))
	}))
	defer extSrv.Close()

	var (
		mu           sync.Mutex
		gotCommentQ  string
		bigShow      bool
		bigHistory   bool
		bigFind      bool
		manyComments bool
		seenHeaders  http.Header
	)

	f := newTTFix(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenHeaders = r.Header.Clone()
		bs, bh, bf, mc := bigShow, bigHistory, bigFind, manyComments
		mu.Unlock()

		if bearer(r) != ttToken || r.Header.Get("X-Workspace-ID") != ttWorkspace {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/issues/"+ttIssue:
			if bs {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": ttIssue, "title": "Huge", "description": strings.Repeat("x", 950<<10), "pinned_comments": []any{},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           ttIssue,
				"workspace_id": ttWorkspace,
				"identifier":   "DEMO-1",
				"title":        "Fix login",
				"status":       "in_progress",
				"description":  "Details",
				"pinned_comments": []map[string]any{
					{"id": "pc-1", "content": "Always test on iPad", "reactions": []any{"+1"}},
				},
			})
		case r.Method == "GET" && r.URL.Path == "/api/issues/DEMO-99":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"issue not found"}`))
		case r.Method == "GET" && r.URL.Path == "/api/issues/"+ttIssue+"/children":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issues": []map[string]any{
					{"id": "c-2", "identifier": "DEMO-3", "title": "Stage 2", "stage": 2},
					{"id": "c-1", "identifier": "DEMO-2", "title": "Stage 1", "stage": 1},
				},
			})
		case r.Method == "GET" && r.URL.Path == "/api/issues/"+ttIssue+"/comments":
			mu.Lock()
			gotCommentQ = r.URL.RawQuery
			mu.Unlock()
			if mc {
				// Return 20 comments of 20 KB each (= 400 KB > 200 KB cap).
				list := make([]map[string]any, 20)
				for i := range list {
					list[i] = map[string]any{
						"id":         fmt.Sprintf("cm-%02d", i),
						"created_at": fmt.Sprintf("2026-12-26T10:%02d:00Z", i),
						"content":    strings.Repeat("a", 20<<10),
					}
				}
				_ = json.NewEncoder(w).Encode(list)
				return
			}
			w.Header().Set("X-Multica-Next-Before", "2026-12-26T09:00:00Z")
			w.Header().Set("X-Multica-Next-Before-Id", "cm-0")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "cm-1", "content": "Hello", "created_at": "2026-12-26T10:00:00Z"},
			})
		case r.Method == "GET" && r.URL.Path == "/api/issues/"+ttIssue+"/task-runs":
			if bh {
				_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "run-1", "error": strings.Repeat("e", 950<<10)}})
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "run-1", "status": "running", "active_q": r.URL.Query().Get("active"),
				"attribution": map[string]any{"initiator": map[string]any{"name": "Sam", "email": "sam@private.example"}}}})
		case r.Method == "GET" && r.URL.Path == "/api/issues/"+ttIssue+"/timeline":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"type": "activity", "action": "status_changed"}})
		case r.Method == "GET" && r.URL.Path == "/api/tasks/run-1/messages":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"seq": 5, "type": "text", "content": "since=" + r.URL.Query().Get("since")}})
		case r.Method == "GET" && r.URL.Path == "/api/issues/"+ttIssue+"/wakeups":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "wk-1", "instruction": "Check CI"}})
		case r.Method == "GET" && r.URL.Path == "/api/attachments/att-ext":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           "att-ext",
				"filename":     "nested/cap.png",
				"download_url": extSrv.URL + "/signed/cap.png?sig=abc",
				"size_bytes":   len("EXTERNAL-PNG-DATA"),
			})
		case r.Method == "GET" && r.URL.Path == "/api/attachments/att-rel":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           "att-rel",
				"filename":     "notes.txt",
				"download_url": "/api/attachments/att-rel/download",
				"size_bytes":   len("RELATIVE-DATA"),
			})
		case r.Method == "GET" && r.URL.Path == "/api/attachments/att-rel/download":
			_, _ = w.Write([]byte("RELATIVE-DATA"))
		case r.Method == "GET" && r.URL.Path == "/api/attachments/att-huge":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           "att-huge",
				"filename":     "huge.bin",
				"download_url": extSrv.URL + "/signed/huge.bin",
				"size_bytes":   60 << 20,
			})
		case r.Method == "GET" && r.URL.Path == "/api/issues/search":
			if bf {
				_ = json.NewEncoder(w).Encode(map[string]any{"issues": []map[string]any{{"id": "i1", "title": strings.Repeat("t", 950<<10)}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": []map[string]any{{"id": "i1", "identifier": "DEMO-5", "title": "Login bug", "q": r.URL.Query().Get("q")}}})
		case r.Method == "GET" && r.URL.Path == "/api/issues":
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": []map[string]any{{"id": "i2", "identifier": "DEMO-6"}}})
		case r.Method == "GET" && r.URL.Path == "/api/projects":
			_ = json.NewEncoder(w).Encode(map[string]any{"projects": []map[string]any{{"id": "p1", "title": "Mobile"}}, "total": 1, "has_more": false})
		case r.Method == "GET" && r.URL.Path == "/api/agents":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "ag-1", "name": "Ada", "status": "idle", "runtime_id": "rt-1", "skills": []map[string]string{{"id": "s1", "name": "macos-run"}}},
				{"id": "ag-2", "name": "Off", "status": "offline", "runtime_id": "rt-2"},
				{"id": "ag-3", "name": "Old", "status": "idle", "archived_at": "2026-01-01T00:00:00Z"},
			})
		case r.Method == "GET" && r.URL.Path == "/api/squads":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "sq-1", "name": "Core"}})
		case r.Method == "GET" && r.URL.Path == "/api/workspaces/"+ttWorkspace+"/members":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"user_id": "u-1", "name": "Sam", "email": "sam@private.example", "role": "owner"},
			})
		default:
			http.NotFound(w, r)
		}
	})

	// 1. show with pinned comments (reactions stripped) and --children sorted by stage.
	res, err := f.callCLI(f.defaultKey, ttExtRun, "r-show", []string{"show", "--children"}, nil)
	if err != nil || res.Refused != "" {
		t.Fatalf("show: res=%+v err=%v", res, err)
	}
	if seenHeaders.Get("X-Agent-ID") != ttAgent || seenHeaders.Get("X-Task-ID") != ttExtRun {
		t.Errorf("missing agent/task headers: %v", seenHeaders)
	}
	var showOut struct {
		Identifier     string           `json:"identifier"`
		PinnedComments []map[string]any `json:"pinned_comments"`
		Children       []map[string]any `json:"children"`
	}
	must(t, json.Unmarshal(res.Result, &showOut))
	if showOut.Identifier != "DEMO-1" || len(showOut.PinnedComments) != 1 || len(showOut.Children) != 2 {
		t.Fatalf("show output = %+v", showOut)
	}
	if _, hasReactions := showOut.PinnedComments[0]["reactions"]; hasReactions {
		t.Errorf("pinned comment kept reactions: %+v", showOut.PinnedComments[0])
	}
	if showOut.Children[0]["identifier"] != "DEMO-2" {
		t.Errorf("children not sorted by stage: %+v", showOut.Children)
	}

	// show unknown task -> clear 404 refusal.
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-show-404", []string{"show", "DEMO-99"}, nil)
	if err != nil || res.Refused != "There is no task DEMO-99 in this workspace." {
		t.Fatalf("show 404: res=%+v err=%v", res, err)
	}

	// show in chat with no TASK -> refused.
	chatExt := "55555555-5555-5555-5555-555555555555"
	chatKey := adapter.Key{Platform: key.PlatformMultica, Scope: ttWorkspace, Agent: ttAgent, Kind: key.KindChat, TaskID: "chat-1"}
	must(t, f.runs.Put(chatExt, RunRecord{Token: ttToken, WorkspaceID: ttWorkspace, AgentID: ttAgent, Kind: "chat", TaskID: "chat-1"}))
	res, err = f.callCLI(chatKey, chatExt, "r-chat-show", []string{"show"}, nil)
	if err != nil || res.Refused != "This run is a chat: it has no task." {
		t.Fatalf("chat show: res=%+v err=%v", res, err)
	}

	// show > 900 KB -> refused with --fields hint.
	mu.Lock()
	bigShow = true
	mu.Unlock()
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-show-big", []string{"show"}, nil)
	if err != nil || !strings.Contains(res.Refused, "--fields") {
		t.Fatalf("big show: res=%+v err=%v", res, err)
	}
	mu.Lock()
	bigShow = false
	mu.Unlock()

	// 2. comments: cursor header -> next, --before splits composite cursor, and > 200 KB keeps newest + next.
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-cm1", []string{"comments", "--recent", "10"}, nil)
	if err != nil || res.Refused != "" {
		t.Fatalf("comments: res=%+v err=%v", res, err)
	}
	var cmOut struct {
		Comments []map[string]any `json:"comments"`
		Next     string           `json:"next"`
	}
	must(t, json.Unmarshal(res.Result, &cmOut))
	if cmOut.Next != "2026-12-26T09:00:00Z|cm-0" {
		t.Fatalf("comments next = %q", cmOut.Next)
	}
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-cm2", []string{"comments", "--before", cmOut.Next}, nil)
	if err != nil || res.Refused != "" {
		t.Fatalf("comments --before: res=%+v err=%v", res, err)
	}
	if !strings.Contains(gotCommentQ, "before=2026-12-26T09%3A00%3A00Z") || !strings.Contains(gotCommentQ, "before_id=cm-0") {
		t.Fatalf("comments --before query = %q", gotCommentQ)
	}

	mu.Lock()
	manyComments = true
	mu.Unlock()
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-cm-cap", []string{"comments"}, nil)
	if err != nil || res.Refused != "" {
		t.Fatalf("comments cap: res=%+v err=%v", res, err)
	}
	if len(res.Result) > 200<<10 || !json.Valid(res.Result) {
		t.Fatalf("comments cap len=%d valid=%t", len(res.Result), json.Valid(res.Result))
	}
	var capOut struct {
		Comments []struct {
			ID string `json:"id"`
		} `json:"comments"`
		Next string `json:"next"`
	}
	must(t, json.Unmarshal(res.Result, &capOut))
	if len(capOut.Comments) == 0 || capOut.Comments[len(capOut.Comments)-1].ID != "cm-19" || capOut.Next == "" {
		t.Fatalf("capped comments should keep newest cm-19 and set next: count=%d last=%v next=%q", len(capOut.Comments), capOut.Comments[len(capOut.Comments)-1], capOut.Next)
	}
	mu.Lock()
	manyComments = false
	mu.Unlock()

	// 3. history (active, events, run --since, > 900 KB refused).
	for _, argv := range [][]string{
		{"history", "--active"},
		{"history", "--events"},
		{"history", "--run", "run-1", "--since", "4"},
	} {
		res, err = f.callCLI(f.defaultKey, ttExtRun, "r-hist", argv, nil)
		if err != nil || res.Refused != "" || !json.Valid(res.Result) {
			t.Fatalf("history %v: res=%+v err=%v", argv, res, err)
		}
		if strings.Contains(string(res.Result), "private.example") || argv[1] == "--active" && !strings.Contains(string(res.Result), "Sam") {
			t.Errorf("history %v: %s", argv, res.Result)
		}
	}
	mu.Lock()
	bigHistory = true
	mu.Unlock()
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-hist-big", []string{"history"}, nil)
	if err != nil || !strings.Contains(res.Refused, "--run ID --since N") {
		t.Fatalf("big history: res=%+v err=%v", res, err)
	}
	mu.Lock()
	bigHistory = false
	mu.Unlock()

	// 4. wake list and wake get.
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-wl", []string{"wake", "list"}, nil)
	if err != nil || !strings.Contains(string(res.Result), "wk-1") {
		t.Fatalf("wake list: res=%+v err=%v", res, err)
	}
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-wg", []string{"wake", "get", "wk-1"}, nil)
	if err != nil || !strings.Contains(string(res.Result), "Check CI") {
		t.Fatalf("wake get: res=%+v err=%v", res, err)
	}
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-wg-miss", []string{"wake", "get", "wk-99"}, nil)
	if err != nil || res.Refused == "" {
		t.Fatalf("wake get missing: res=%+v err=%v", res, err)
	}

	// 5. file: external download URL receives NO auth token; bytes streamed to broker; > 50 MB refused.
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-file", []string{"file", "att-ext"}, nil)
	if err != nil || res.Refused != "" || len(res.Files) != 1 || res.Files[0].Name != "cap.png" {
		t.Fatalf("file: res=%+v err=%v", res, err)
	}
	if extFileHitHeaders.Get("Authorization") != "" || extFileHitHeaders.Get("X-Workspace-ID") != "" {
		t.Fatalf("external file download received auth headers: %v", extFileHitHeaders)
	}
	f.brokerMu.Lock()
	gotBytes := f.brokerOut[res.Files[0].ID]
	f.brokerMu.Unlock()
	if !bytes.Equal(gotBytes, []byte("EXTERNAL-PNG-DATA")) {
		t.Fatalf("broker PutFile got %q", gotBytes)
	}
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-file-rel", []string{"file", "att-rel"}, nil)
	if err != nil || res.Refused != "" || len(res.Files) != 1 || res.Files[0].Name != "notes.txt" {
		t.Fatalf("relative file: res=%+v err=%v", res, err)
	}
	f.brokerMu.Lock()
	gotRel := f.brokerOut[res.Files[0].ID]
	f.brokerMu.Unlock()
	if !bytes.Equal(gotRel, []byte("RELATIVE-DATA")) {
		t.Fatalf("relative PutFile got %q", gotRel)
	}
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-file-huge", []string{"file", "att-huge"}, nil)
	if err != nil || !strings.Contains(res.Refused, "50 MB") {
		t.Fatalf("huge file: res=%+v err=%v", res, err)
	}

	// 6. find (words, list, --projects, > 900 KB refused).
	for _, argv := range [][]string{
		{"find", "login"},
		{"find", "--closed", "--limit", "10"},
		{"find", "--projects"},
	} {
		res, err = f.callCLI(f.defaultKey, ttExtRun, "r-find", argv, nil)
		if err != nil || res.Refused != "" || !json.Valid(res.Result) {
			t.Fatalf("find %v: res=%+v err=%v", argv, res, err)
		}
		if argv[1] == "--projects" && string(res.Result) != `{"projects":[{"id":"p1","title":"Mobile"}]}` {
			t.Errorf("find --projects: %s", res.Result)
		}
	}
	mu.Lock()
	bigFind = true
	mu.Unlock()
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-find-big", []string{"find", "login"}, nil)
	if err != nil || !strings.Contains(res.Refused, "--limit N") {
		t.Fatalf("big find: res=%+v err=%v", res, err)
	}
	mu.Lock()
	bigFind = false
	mu.Unlock()

	// 7. people: agents (skills + can_run, no archived), squads, members (no email!).
	res, err = f.callCLI(f.defaultKey, ttExtRun, "r-people", []string{"people"}, nil)
	if err != nil || res.Refused != "" {
		t.Fatalf("people: res=%+v err=%v", res, err)
	}
	if strings.Contains(string(res.Result), "sam@private.example") {
		t.Fatalf("people leaked email address: %s", res.Result)
	}
	var peopleOut struct {
		People []struct {
			Name    string   `json:"name"`
			Kind    string   `json:"kind"`
			ID      string   `json:"id"`
			Mention string   `json:"mention"`
			Skills  []string `json:"skills"`
			CanRun  *bool    `json:"can_run"`
		} `json:"people"`
	}
	must(t, json.Unmarshal(res.Result, &peopleOut))
	if len(peopleOut.People) != 4 { // Ada, Off, Core, Sam (archived Old excluded)
		t.Fatalf("people count = %d (%+v), want 4", len(peopleOut.People), peopleOut.People)
	}
	ada := peopleOut.People[0]
	if ada.Kind != "agent" || ada.Mention != "[@Ada](mention://agent/ag-1)" || ada.CanRun == nil || !*ada.CanRun || len(ada.Skills) != 1 || ada.Skills[0] != "macos-run" {
		t.Errorf("ada = %+v", ada)
	}
	off := peopleOut.People[1]
	if off.CanRun == nil || *off.CanRun {
		t.Errorf("offline agent should have can_run=false: %+v", off)
	}
}

func TestTaskToolWriteOperations(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	var (
		mu              sync.Mutex
		uploads         []string
		uploadTaskIDs   []string
		commentPosts    int
		lastCommentBody map[string]any
		lastCommentIdem string
		idempotentHit   bool
		askPosts        int
		outcomeBody     map[string]any
		statusBody      map[string]any
		wakeups         []map[string]any
		wakePosts       int
		wakeDisabled    string
		wakeCheckedIn   map[string]any
		createdIssues   = map[string]map[string]any{}
		createPosts     int
		lastCreateBody  map[string]any
	)

	f := newTTFix(t, func(w http.ResponseWriter, r *http.Request) {
		if bearer(r) != ttToken || r.Header.Get("X-Workspace-ID") != ttWorkspace {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()

		switch {
		case r.Method == "POST" && r.URL.Path == "/api/upload-file":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			fh := r.MultipartForm.File["file"][0]
			uploads = append(uploads, fh.Filename)
			uploadTaskIDs = append(uploadTaskIDs, r.FormValue("task_id"))
			idx := len(uploads)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           fmt.Sprintf("att-%d", idx),
				"filename":     fh.Filename,
				"content_type": "image/png",
				"markdown_url": fmt.Sprintf("/api/attachments/att-%d/download", idx),
			})

		case r.Method == "GET" && r.URL.Path == "/api/issues/"+ttIssue+"/comments/idempotent":
			if idempotentHit {
				w.Header().Set("Idempotent-Replayed", "true")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": "cm-replayed",
					"trigger_outcomes": []map[string]any{
						{"target_type": "agent", "target_id": "ag-2", "status": "queued"},
					},
				})
				return
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no receipt"}`))

		case r.Method == "POST" && r.URL.Path == "/api/issues/"+ttIssue+"/comments":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, isQ := body["question"]; isQ {
				askPosts++
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":       "q-cm-1",
					"question": body["question"],
				})
				return
			}
			commentPosts++
			lastCommentBody = body
			lastCommentIdem = r.Header.Get("Idempotency-Key")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "cm-new-1",
				"trigger_outcomes": []map[string]any{
					{"target_type": "agent", "target_id": "ag-2", "status": "queued"},
					{"target_type": "agent", "target_id": "ag-3", "status": "blocked", "reason_code": "runtime_offline"},
				},
			})

		case r.Method == "GET" && r.URL.Path == "/api/issues/"+ttIssue+"/task-runs":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "run-peer-1", "agent_id": "ag-2", "can_supplement": true},
				{"id": ttExtRun, "agent_id": ttAgent, "can_supplement": true},
			})

		case r.Method == "GET" && r.URL.Path == "/api/agents/ag-2":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "ag-2", "name": "Bob"})

		case r.Method == "POST" && r.URL.Path == "/api/issues/"+ttIssue+"/squad-evaluated":
			_ = json.NewDecoder(r.Body).Decode(&outcomeBody)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "outcome": outcomeBody["outcome"]})

		case r.Method == "PUT" && r.URL.Path == "/api/issues/"+ttIssue:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			statusBody = body
			if body["status"] == "bogus_status" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid status bogus_status"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         ttIssue,
				"identifier": "DEMO-1",
				"status":     body["status"],
			})

		case r.Method == "GET" && r.URL.Path == "/api/issue-statuses":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"statuses": []map[string]any{
					{"key": "todo", "name": "Todo"},
					{"key": "in_progress", "name": "In Progress"},
					{"key": "done", "name": "Done"},
					{"key": "old", "name": "Old", "archived_at": "2026-01-01T00:00:00Z"},
				},
			})

		case r.Method == "GET" && r.URL.Path == "/api/issues/DEMO-10":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", "workspace_id": ttWorkspace, "identifier": "DEMO-10"})

		case r.Method == "GET" && r.URL.Path == "/api/issues/"+ttIssue+"/wakeups":
			_ = json.NewEncoder(w).Encode(wakeups)

		case r.Method == "POST" && r.URL.Path == "/api/issues/"+ttIssue+"/wakeups":
			wakePosts++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			row := map[string]any{
				"id":             fmt.Sprintf("wk-%d", wakePosts),
				"agent_id":       ttAgent,
				"source_task_id": r.Header.Get("X-Task-ID"),
				"enabled":        true,
				"fire_count":     0,
				"created_at":     now.Format(time.RFC3339),
			}
			for _, k := range []string{"instruction", "kind", "interval_seconds", "condition"} {
				row[k] = body[k]
			}
			if after, ok := body["after_seconds"].(float64); ok {
				row["next_fire_at"] = now.Add(time.Duration(after) * time.Second).Format(time.RFC3339)
			} else if body["kind"] == "at" {
				row["next_fire_at"] = body["at"]
			}
			wakeups = append(wakeups, row)
			_ = json.NewEncoder(w).Encode(row)

		case r.Method == "POST" && r.URL.Path == "/api/issues/"+ttIssue+"/wakeups/wk-1/disable":
			wakeDisabled = "wk-1"
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "wk-1", "enabled": false})

		case r.Method == "POST" && r.URL.Path == "/api/issues/"+ttIssue+"/wakeups/wk-1/checkin":
			_ = json.NewDecoder(r.Body).Decode(&wakeCheckedIn)
			w.WriteHeader(http.StatusNoContent)

		case r.Method == "GET" && r.URL.Path == "/api/agents":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": "ag-2", "name": "Bob"}})
		case r.Method == "GET" && r.URL.Path == "/api/squads":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case r.Method == "GET" && r.URL.Path == "/api/workspaces/"+ttWorkspace+"/members":
			_ = json.NewEncoder(w).Encode([]map[string]any{})

		case r.Method == "POST" && r.URL.Path == "/api/issues":
			createPosts++
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastCreateBody = body
			title, _ := body["title"].(string)
			if existing, dup := createdIssues[title]; dup {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":  "active_duplicate_issue",
					"error": fmt.Sprintf("An active issue %s already has this title.", existing["identifier"]),
				})
				return
			}
			ident := fmt.Sprintf("DEMO-%d", 40+createPosts)
			iss := map[string]any{
				"id":           fmt.Sprintf("99999999-9999-9999-9999-%012d", createPosts),
				"workspace_id": ttWorkspace,
				"identifier":   ident,
				"title":        title,
				"creator_type": "agent",
				"creator_id":   ttAgent,
				"created_at":   now.Format(time.RFC3339),
			}
			createdIssues[title] = iss
			createdIssues[ident] = iss
			_ = json.NewEncoder(w).Encode(iss)

		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/issues/DEMO-"):
			ident := strings.TrimPrefix(r.URL.Path, "/api/issues/")
			if iss, ok := createdIssues[ident]; ok {
				_ = json.NewEncoder(w).Encode(iss)
				return
			}
			http.NotFound(w, r)

		default:
			http.NotFound(w, r)
		}
	})
	f.p.now = func() time.Time { return now }

	// Seed broker input file for streaming uploads.
	const fID = "1234567890abcdef1234567890abcdef"
	f.brokerMu.Lock()
	f.brokerIn[fID] = []byte("PNG-STREAM-BYTES")
	f.brokerMu.Unlock()

	callArgs := func(k adapter.Key, extRunID, reqID string, op tasktool.Op, task string, args map[string]any, files []adapter.ToolFile) (adapter.ToolResult, error) {
		b, err := json.Marshal(args)
		must(t, err)
		return f.callRaw(adapter.ToolParams{
			Key: k, ExternalRunID: extRunID, RequestID: reqID,
			Op: string(op), Task: task, Args: b, Files: files,
		})
	}

	// 1. comment with attachment, --steer-active, Idempotency-Key, and mention outcomes.
	res, err := callArgs(f.defaultKey, ttExtRun, "req-cm-1", tasktool.Comment, "", map[string]any{
		tasktool.ArgText:        "See screenshot",
		tasktool.ArgReplyTo:     "parent-1",
		tasktool.ArgSteerActive: true,
	}, []adapter.ToolFile{{ID: fID, Name: "shot.png", Size: 16}})
	if err != nil || res.Refused != "" {
		t.Fatalf("comment: res=%+v err=%v", res, err)
	}
	if lastCommentIdem != "req-cm-1" || len(uploads) != 1 || uploads[0] != "shot.png" {
		t.Fatalf("comment idem=%q uploads=%v", lastCommentIdem, uploads)
	}
	if content, _ := lastCommentBody["content"].(string); !strings.Contains(content, "[@Bob](mention://agent/ag-2)") {
		t.Errorf("steer-active did not mention peer agent: %q", content)
	}
	var cmRes struct {
		ID       string `json:"id"`
		Mentions []struct {
			TargetID string `json:"target_id"`
			Started  bool   `json:"started"`
			Reason   string `json:"reason"`
		} `json:"mentions"`
	}
	must(t, json.Unmarshal(res.Result, &cmRes))
	if cmRes.ID != "cm-new-1" || len(cmRes.Mentions) != 2 || !cmRes.Mentions[0].Started || cmRes.Mentions[1].Started || cmRes.Mentions[1].Reason == "" {
		t.Fatalf("comment result = %+v", cmRes)
	}

	// A second try while the adapter runs: the same answer, no request to Multica.
	again, err := callArgs(f.defaultKey, ttExtRun, "req-cm-1", tasktool.Comment, "", map[string]any{
		tasktool.ArgText: "See screenshot", tasktool.ArgReplyTo: "parent-1", tasktool.ArgSteerActive: true,
	}, []adapter.ToolFile{{ID: fID, Name: "shot.png", Size: 16}})
	if err != nil || string(again.Result) != string(res.Result) || len(uploads) != 1 || commentPosts != 1 {
		t.Fatalf("second try: res=%s uploads=%d posts=%d err=%v", again.Result, len(uploads), commentPosts, err)
	}

	// The adapter started again between the tries: Multica knows the comment. No second
	// upload and no second POST.
	restart := func() { f.p.answers = answers{} }
	restart()
	mu.Lock()
	idempotentHit = true
	mu.Unlock()
	res, err = callArgs(f.defaultKey, ttExtRun, "req-cm-1", tasktool.Comment, "", map[string]any{
		tasktool.ArgText:    "See screenshot",
		tasktool.ArgReplyTo: "parent-1",
	}, []adapter.ToolFile{{ID: fID, Name: "shot.png", Size: 16}})
	if err != nil || !strings.Contains(string(res.Result), "cm-replayed") || len(uploads) != 1 || commentPosts != 1 {
		t.Fatalf("idempotent replay: res=%+v uploads=%d posts=%d", res, len(uploads), commentPosts)
	}

	// 2. ask with questions JSON + text.
	res, err = callArgs(f.defaultKey, ttExtRun, "req-ask-1", tasktool.Ask, "", map[string]any{
		tasktool.ArgText:      "Choose branch",
		tasktool.ArgQuestions: map[string]any{"questions": []any{map[string]any{"id": "b", "title": "Branch"}}},
	}, nil)
	if err != nil || askPosts != 1 || !strings.Contains(string(res.Result), "q-cm-1") {
		t.Fatalf("ask: res=%+v posts=%d err=%v", res, askPosts, err)
	}

	// 3. outcome.
	res, err = f.callCLI(f.defaultKey, ttExtRun, "req-out-1", []string{"outcome", "action", "--reason", "delegated"}, nil)
	if err != nil || outcomeBody["outcome"] != "action" || outcomeBody["reason"] != "delegated" {
		t.Fatalf("outcome: res=%+v body=%+v err=%v", res, outcomeBody, err)
	}

	// 4. status: valid, duplicate-of, and unknown status lists valid ones ("Use one of: ...").
	res, err = f.callCLI(f.defaultKey, ttExtRun, "req-st-1", []string{"status", "cancelled", "--duplicate-of", "DEMO-10", "--no-start"}, nil)
	if err != nil || res.Refused != "" || statusBody["duplicate_of_issue_id"] != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa" || statusBody["suppress_run"] != true {
		t.Fatalf("status cancelled: res=%+v body=%+v err=%v", res, statusBody, err)
	}
	res, err = f.callCLI(f.defaultKey, ttExtRun, "req-st-bad", []string{"status", "bogus_status"}, nil)
	if err != nil || !strings.Contains(res.Refused, "Use one of: todo, in_progress, done") || strings.Contains(res.Refused, "old") {
		t.Fatalf("unknown status refusal = %q (err=%v)", res.Refused, err)
	}

	// 5. wake create (idempotent on second try within 10 minutes), wake off, wake check.
	res1, err := callArgs(f.defaultKey, ttExtRun, "req-wk-1", tasktool.Wake, "", map[string]any{
		tasktool.ArgAction:      "create",
		tasktool.ArgInstruction: "Check CI again",
		tasktool.ArgAfter:       "10m",
	}, nil)
	if err != nil || wakePosts != 1 || !strings.Contains(string(res1.Result), "wk-1") {
		t.Fatalf("wake create 1: res=%+v posts=%d err=%v", res1, wakePosts, err)
	}
	restart()
	res2, err := callArgs(f.defaultKey, ttExtRun, "req-wk-1", tasktool.Wake, "", map[string]any{
		tasktool.ArgAction:      "create",
		tasktool.ArgInstruction: "Check CI again",
		tasktool.ArgAfter:       "10m",
	}, nil)
	if err != nil || wakePosts != 1 || !strings.Contains(string(res2.Result), "wk-1") {
		t.Fatalf("wake create retry should reuse wk-1 without second POST: res=%+v posts=%d err=%v", res2, wakePosts, err)
	}
	res, err = f.callCLI(f.defaultKey, ttExtRun, "req-wk-off", []string{"wake", "off", "wk-1"}, nil)
	if err != nil || wakeDisabled != "wk-1" {
		t.Fatalf("wake off: res=%+v disabled=%q err=%v", res, wakeDisabled, err)
	}
	res, err = f.callCLI(f.defaultKey, ttExtRun, "req-wk-chk", []string{"wake", "check", "wk-1", "--note", "still green"}, nil)
	if err != nil || wakeCheckedIn["note"] != "still green" {
		t.Fatalf("wake check: res=%+v body=%+v err=%v", res, wakeCheckedIn, err)
	}

	// 6. attach: refused on issue, uploads with task_id in chat.
	res, err = callArgs(f.defaultKey, ttExtRun, "req-att-iss", tasktool.Attach, "", map[string]any{}, []adapter.ToolFile{{ID: fID, Name: "shot.png", Size: 16}})
	if err != nil || res.Refused != "Use gc-task comment --attach PATH." {
		t.Fatalf("attach in issue: res=%+v err=%v", res, err)
	}
	chatExt := "66666666-6666-6666-6666-666666666666"
	chatKey := adapter.Key{Platform: key.PlatformMultica, Scope: ttWorkspace, Agent: ttAgent, Kind: key.KindChat, TaskID: "chat-9"}
	must(t, f.runs.Put(chatExt, RunRecord{Token: ttToken, WorkspaceID: ttWorkspace, AgentID: ttAgent, Kind: "chat", TaskID: "chat-9"}))
	res, err = callArgs(chatKey, chatExt, "req-att-chat", tasktool.Attach, "", map[string]any{}, []adapter.ToolFile{{ID: fID, Name: "shot.png", Size: 16}})
	if err != nil || res.Refused != "" || uploadTaskIDs[len(uploadTaskIDs)-1] != chatExt || !strings.Contains(string(res.Result), "![shot.png]") {
		t.Fatalf("attach in chat: res=%+v taskIDs=%v err=%v", res, uploadTaskIDs, err)
	}

	// 7. create: resolves assignee + parent + attachment; second try with same request_id
	//    hits 409 active_duplicate_issue and returns the same task (created by this agent <= 10m ago).
	cArgs := map[string]any{
		tasktool.ArgTitle:    "Add dark mode",
		tasktool.ArgText:     "Spec text",
		tasktool.ArgParent:   "DEMO-10",
		tasktool.ArgAssignee: "Bob",
	}
	c1, err := callArgs(f.defaultKey, ttExtRun, "req-cr-1", tasktool.Create, "", cArgs, []adapter.ToolFile{{ID: fID, Name: "shot.png", Size: 16}})
	if err != nil || c1.Refused != "" || !strings.Contains(string(c1.Result), "DEMO-41") {
		t.Fatalf("create 1: res=%+v err=%v", c1, err)
	}
	if lastCreateBody["parent_issue_id"] != "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa" || lastCreateBody["assignee_id"] != "ag-2" {
		t.Fatalf("create body = %+v", lastCreateBody)
	}
	if desc, _ := lastCreateBody["description"].(string); !strings.Contains(desc, "![shot.png]") {
		t.Errorf("create description missing attachment markdown: %q", desc)
	}
	// The adapter started again: 409 of Multica, and the task of the first try is the answer.
	restart()
	c2, err := callArgs(f.defaultKey, ttExtRun, "req-cr-1", tasktool.Create, "", cArgs, nil)
	if err != nil || c2.Refused != "" || !strings.Contains(string(c2.Result), "DEMO-41") {
		t.Fatalf("create retry after 409 duplicate: res=%+v err=%v", c2, err)
	}
	// If the duplicate is older than 10 minutes, it is refused instead of returned.
	now = now.Add(11 * time.Minute)
	c3, err := callArgs(f.defaultKey, ttExtRun, "req-cr-old", tasktool.Create, "", cArgs, nil)
	if err != nil || c3.Refused == "" {
		t.Fatalf("create old duplicate should refuse: res=%+v err=%v", c3, err)
	}
}

// The answer of an operation that changes something does not depend on the connection
// to the broker, and each operation runs one time.
func TestAnswers(t *testing.T) {
	var a answers
	now := time.Now()
	start, end := make(chan struct{}), make(chan struct{})
	var works atomic.Int32
	work := func(ctx context.Context) (adapter.ToolResult, error) {
		works.Add(1)
		close(start)
		<-end
		return adapter.ToolResult{Refused: "one"}, ctx.Err()
	}
	ctx, cut := context.WithCancel(t.Context())
	first := make(chan error)
	go func() { _, err := a.do(ctx, "run r1", now, work); first <- err }()
	<-start
	cut() // the broker starts again
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("the first try: %v", err)
	}
	second := make(chan adapter.ToolResult)
	go func() { res, _ := a.do(t.Context(), "run r1", now, work); second <- res }()
	close(end)
	if res := <-second; res.Refused != "one" || works.Load() != 1 {
		t.Fatalf("the second try: %+v, works %d", res, works.Load())
	}

	fails := func(context.Context) (adapter.ToolResult, error) {
		works.Add(1)
		return adapter.ToolResult{}, errNoSettings
	}
	for range 2 {
		if _, err := a.do(t.Context(), "run r2", now, fails); !errors.Is(err, errNoSettings) {
			t.Fatal(err)
		}
	}
	if works.Load() != 3 {
		t.Fatalf("an error must not stay: works %d", works.Load())
	}
	_, _ = a.do(t.Context(), "run r3", now.Add(answerKept+time.Second), fails)
	if len(a.m) != 0 {
		t.Fatalf("old answers stay: %d", len(a.m))
	}
}

func TestIsWakeOf(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	row := func(change map[string]any) map[string]any {
		r := map[string]any{"source_task_id": "run-1", "enabled": true, "fire_count": float64(0), "instruction": "Look", "kind": "at", "next_fire_at": "2026-12-26T12:10:00Z"}
		maps.Copy(r, change)
		return r
	}
	after := map[string]any{"instruction": "Look\n", "kind": "at", "after_seconds": int64(600)}
	at := map[string]any{"instruction": "Look", "kind": "at", "at": "2026-12-26T13:10:00+01:00"}
	every := map[string]any{"instruction": "Look", "kind": "every", "interval_seconds": int64(60)}
	event := map[string]any{"instruction": "Look", "kind": "event", "condition": map[string]any{"type": "pull_request", "event": "merged"}}
	for name, c := range map[string]struct {
		row, body map[string]any
		late      time.Duration
		want      bool
	}{
		"the same":                    {row(nil), after, 0, true},
		"the second try":              {row(nil), after, 100 * time.Second, true},
		"asked for a later time":      {row(nil), after, 10 * time.Minute, false},
		"it came":                     {row(map[string]any{"fire_count": float64(1)}), after, 0, false},
		"it is off":                   {row(map[string]any{"enabled": false}), after, 0, false},
		"a different run":             {row(map[string]any{"source_task_id": "run-0"}), after, 0, false},
		"a different text":            {row(map[string]any{"instruction": "Go"}), after, 0, false},
		"no time":                     {row(map[string]any{"next_fire_at": nil}), after, 0, false},
		"at, a different time zone":   {row(nil), at, 0, true},
		"at, a different time":        {row(map[string]any{"next_fire_at": "2026-12-26T12:11:00Z"}), at, 0, false},
		"every":                       {row(map[string]any{"kind": "every", "interval_seconds": float64(60)}), every, 0, true},
		"every, a different interval": {row(map[string]any{"kind": "every", "interval_seconds": float64(90)}), every, 0, false},
		"event":                       {row(map[string]any{"kind": "event", "condition": map[string]any{"type": "pull_request", "event": "merged", "pr": nil}}), event, 0, true},
		"a different event":           {row(map[string]any{"kind": "event", "condition": map[string]any{"type": "pull_request", "event": "conflicts"}}), event, 0, false},
	} {
		if got := isWakeOf(c.row, c.body, "run-1", now.Add(c.late)); got != c.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

func TestLinkFiles(t *testing.T) {
	files := []mcAttachment{
		{ID: "a", MarkdownURL: "/files/a", sent: "shot one.png"},
		{ID: "b", sent: "b.txt"},
		{ID: "c", sent: "two.png"}, {ID: "d", sent: "two.png"},
	}
	const in = "![s](<./out/shot one.png>) ![s](/w/shot%20one.png) [b](b.txt) ![t](two.png) [x](https://x.test/b.txt) `[b](b.txt)`"
	const want = "![s](</files/a>) ![s](/files/a) [b](/api/attachments/b/download) ![t](two.png) [x](https://x.test/b.txt) `[b](b.txt)`"
	if got := linkFiles(in, files); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestCommentResultTellsWhatTheAgentGets(t *testing.T) {
	out := formatCommentResult(map[string]any{"id": "c1", "trigger_outcomes": []any{
		map[string]any{"target_type": "agent", "target_id": "a", "status": "queued", "reason_code": "queued"},
		map[string]any{"target_type": "agent", "target_id": "b", "status": "coalesced", "reason_code": "coalesced"},
		map[string]any{"target_type": "agent", "target_id": "c", "status": "deferred", "reason_code": "deferred"},
		map[string]any{"target_type": "agent", "target_id": "d", "status": "blocked", "reason_code": "runtime_offline"},
	}}, false)
	want := []string{
		"",
		"a run that waits gets this comment, do not post it again (coalesced)",
		"a later run gets this comment, do not post it again (deferred)",
		"the agent's runtime is offline (runtime_offline)",
	}
	for i, m := range out["mentions"].([]map[string]any) {
		if got, _ := m["reason"].(string); got != want[i] {
			t.Errorf("%v: reason %q, want %q", m["status"], got, want[i])
		}
	}
}
