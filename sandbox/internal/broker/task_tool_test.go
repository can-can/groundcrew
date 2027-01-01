package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

type taskToolFix struct {
	*gateFix
	jobs    *JobService
	tt      *TaskToolService
	apiSrv  *httptest.Server
	runsDir string
	ttDir   string
}

func newTaskToolFix(t *testing.T) *taskToolFix {
	t.Helper()
	g := newGate(t)
	tf := &taskToolFix{
		gateFix: g,
		runsDir: filepath.Join(g.home, ".runs", "state.json"),
		ttDir:   filepath.Join(g.home, "task-files"),
	}
	tf.wireBroker()
	return tf
}

func (tf *taskToolFix) wireBroker() {
	tf.t.Helper()
	if tf.apiSrv != nil {
		tf.apiSrv.Close()
	}
	tf.jobs = &JobService{}
	tf.tt = &TaskToolService{Jobs: tf.jobs, Adapters: tf.a, Dir: tf.ttDir}
	tf.a.TaskTool = tf.tt
	tf.m.cfg.JobsURL = "http://192.168.215.1:18081"
	tf.m.cfg.RunsFile = tf.runsDir
	tf.m.cfg.ToolsVolume = tf.ps.ToolsVolume
	tf.m.cfg.SandboxUID, tf.m.cfg.SandboxGID = os.Getuid(), os.Getgid()
	tf.m.Jobs = tf.jobs
	tf.m.TaskTool = tf.tt
	// Rebuild the run API server so Adapters.routes sees tf.a.TaskTool.
	tf.srv.Close()
	tf.server = NewServer(tf.m, masterToken)
	tf.server.Adapters, tf.server.Platforms = tf.a, tf.ps
	tf.srv = httptest.NewServer(tf.server.Handler())
	tf.apiSrv = httptest.NewServer(SandboxAPI(tf.jobs, nil, nil, nil, tf.tt))
	srv, apiSrv := tf.srv, tf.apiSrv
	tf.t.Cleanup(func() {
		apiSrv.Close()
		srv.Close()
	})
}

func (tf *taskToolFix) restart() ([]Run, []string) {
	tf.t.Helper()
	prevList := tf.fs.list
	tf.start()
	tf.fs.list = prevList
	tf.wireBroker()
	must(tf.t, tf.m.Rebuild(context.Background()))
	return tf.m.RestoreRuns(context.Background())
}

func (tf *taskToolFix) startTaskRun(k key.Key, extRunID string, taskTool bool) (run Run, jobTok string) {
	tf.t.Helper()
	cwd := "/work/ws/p-" + k.Platform + "/" + k.ID()
	if k.Platform == key.PlatformLocal {
		cwd = "/work/ws/local/1"
	} else if k.Platform == key.PlatformMultica {
		cwd = "/work/ws/a/b"
	}
	r, err := tf.m.StartRun(context.Background(), wire.RunRequest{
		Key:           k,
		Argv:          []string{"-p", "hi"},
		Cwd:           cwd,
		ExternalRunID: extRunID,
		TaskTool:      taskTool,
	})
	must(tf.t, err)
	env := ""
	for i := len(tf.fs.uploads) - 1; i >= 0; i-- {
		if strings.HasSuffix(tf.fs.uploads[i].path, r.ID+".env") {
			env = tf.fs.uploads[i].data
			break
		}
	}
	m := regexp.MustCompile(`GC_JOBS_TOKEN='([0-9a-f]+)'`).FindStringSubmatch(env)
	if m == nil {
		tf.t.Fatalf("no GC_JOBS_TOKEN in env for run %s", r.ID)
	}
	return r, m[1]
}

func (tf *taskToolFix) doAPI(method, path, tok string, body io.Reader) (*http.Response, []byte) {
	tf.t.Helper()
	rq, err := http.NewRequest(method, tf.apiSrv.URL+path, body)
	must(tf.t, err)
	if tok != "" {
		rq.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(rq)
	must(tf.t, err)
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	must(tf.t, err)
	return resp, b
}

func TestTaskToolRoutesAndFiles(t *testing.T) {
	tf := newTaskToolFix(t)

	// Start one run with task_tool and one without.
	runOn, tokOn := tf.startTaskRun(acmeBot, "ext-1", true)
	runOff, tokOff := tf.startTaskRun(key.Key{Platform: "acme", Scope: "s", Agent: "a", Kind: key.KindTask, TaskID: "t2"}, "ext-2", false)
	defer tf.m.EndRun(runOff.ID)

	// Without task_tool -> 404.
	resp, body := tf.doAPI("POST", "/v1/task/show", tokOff, strings.NewReader(`{"request_id":"req1"}`))
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "This task has no task platform tool.") {
		t.Fatalf("no task_tool: %d %s", resp.StatusCode, body)
	}

	// Bad bearer token -> 401.
	resp, _ = tf.doAPI("POST", "/v1/task/show", "bad-token", strings.NewReader(`{"request_id":"req1"}`))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", resp.StatusCode)
	}

	// Invalid op names -> 400.
	for _, badOp := range []string{"Show", "a-b", "a_b", strings.Repeat("a", 21)} {
		resp, _ = tf.doAPI("POST", "/v1/task/"+badOp, tokOn, strings.NewReader(`{"request_id":"req1"}`))
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("bad op %q: status %d, want 400", badOp, resp.StatusCode)
		}
	}

	// Oversized request body (> 1 MiB) -> 413.
	big := `{"request_id":"req1","args":{"text":"` + strings.Repeat("a", 1<<20) + `"}}`
	resp, _ = tf.doAPI("POST", "/v1/task/comment", tokOn, strings.NewReader(big))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized op body: %d, want 413", resp.StatusCode)
	}

	// Adapter away -> 503.
	resp, _ = tf.doAPI("POST", "/v1/task/show", tokOn, strings.NewReader(`{"request_id":"req1"}`))
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("adapter away: %d, want 503", resp.StatusCode)
	}

	// Connect an adapter WITHOUT task.tool handler -> 409 unsupported, and features header advertised.
	cUnsup := &adapter.Client{}
	leaveUnsup := tf.connect(cUnsup)
	eventually(t, "feature task-tool advertised", func() bool { has, _ := cUnsup.HasFeature(adapter.FeatureTaskTool); return has })
	resp, body = tf.doAPI("POST", "/v1/task/show", tokOn, strings.NewReader(`{"request_id":"req1"}`))
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "This task platform cannot do this here.") {
		t.Fatalf("unsupported adapter: %d %s", resp.StatusCode, body)
	}
	leaveUnsup()

	// Connect an adapter WITH task.tool handler.
	var c *adapter.Client
	var gotParams adapter.ToolParams
	var gotUpload []byte
	const inID = "0123456789abcdef0123456789abcdef"
	const outID = "fedcba9876543210fedcba9876543210"
	c = &adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskToolMethod: adapter.Method(func(ctx context.Context, p adapter.ToolParams) (adapter.ToolResult, error) {
			gotParams = p
			switch p.Op {
			case "comment":
				if len(p.Files) == 1 {
					rc, err := c.GetFile(ctx, p.Files[0].ID)
					if err != nil {
						return adapter.ToolResult{}, err
					}
					gotUpload, err = io.ReadAll(rc)
					rc.Close()
					if err != nil {
						return adapter.ToolResult{}, err
					}
				}
				return adapter.ToolResult{Result: json.RawMessage(`{"id":"c-1"}`)}, nil
			case "file":
				if err := c.PutFile(ctx, outID, strings.NewReader("downloaded-bytes")); err != nil {
					return adapter.ToolResult{}, err
				}
				return adapter.ToolResult{
					Result: json.RawMessage(`{"name":"shot.png"}`),
					Files:  []adapter.ToolFile{{ID: outID, Name: "shot.png", Size: 16}},
				}, nil
			case "attach":
				return adapter.ToolResult{Refused: "Use gc-task comment --attach PATH (not mat_0123456789abcdef0123456789abcdef01234567)."}, nil
			case "fail":
				return adapter.ToolResult{}, errors.New("upstream 503")
			default:
				return adapter.ToolResult{}, adapter.ErrUnsupported
			}
		}),
	}}
	tf.connect(c)

	// Missing input file -> 410 with missing IDs.
	resp, body = tf.doAPI("POST", "/v1/task/comment", tokOn, strings.NewReader(`{"request_id":"req-miss","files":[{"id":"`+inID+`","name":"a.png"}]}`))
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("missing file: %d %s, want 410", resp.StatusCode, body)
	}
	var missResp struct {
		Missing []string `json:"missing"`
	}
	must(t, json.Unmarshal(body, &missResp))
	if !slices.Equal(missResp.Missing, []string{inID}) {
		t.Fatalf("missing list = %v, want [%s]", missResp.Missing, inID)
	}

	// Bad file ID -> 400.
	resp, _ = tf.doAPI("PUT", "/v1/task/files/not-hex", tokOn, strings.NewReader("x"))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad file id: %d, want 400", resp.StatusCode)
	}

	// Upload input file -> 204, mode 0600, idempotent with same bytes, 409 with different bytes.
	resp, _ = tf.doAPI("PUT", "/v1/task/files/"+inID, tokOn, strings.NewReader("png-bytes"))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put file: %d", resp.StatusCode)
	}
	st, err := os.Stat(filepath.Join(tf.ttDir, runOn.ID, "in", inID))
	must(t, err)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %o, want 0600", st.Mode().Perm())
	}
	resp, _ = tf.doAPI("PUT", "/v1/task/files/"+inID, tokOn, strings.NewReader("png-bytes"))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("idempotent put: %d, want 204", resp.StatusCode)
	}
	resp, _ = tf.doAPI("PUT", "/v1/task/files/"+inID, tokOn, strings.NewReader("different"))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("conflicting put: %d, want 409", resp.StatusCode)
	}

	// Sandbox cannot download its own in-file via GET /v1/task/files while it is on disk.
	resp, _ = tf.doAPI("GET", "/v1/task/files/"+inID, tokOn, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("get in-file from sandbox: %d, want 404", resp.StatusCode)
	}

	// Call comment with uploaded file -> 200 and adapter received exact bytes + Key + ExternalRunID.
	resp, body = tf.doAPI("POST", "/v1/task/comment", tokOn, strings.NewReader(`{"request_id":"req-c1","task":"DEMO-7","args":{"text":"hi"},"files":[{"id":"`+inID+`","name":"a.png"}]}`))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("comment: %d %s", resp.StatusCode, body)
	}
	if string(gotUpload) != "png-bytes" || gotParams.Key != adapter.KeyOf(acmeBot) || gotParams.ExternalRunID != "ext-1" || gotParams.Task != "DEMO-7" {
		t.Fatalf("adapter got upload=%q params=%+v", gotUpload, gotParams)
	}
	if !strings.Contains(string(body), `"id":"c-1"`) {
		t.Fatalf("comment body = %s", body)
	}

	// Download flow: adapter PutFile -> sandbox GET /v1/task/files/{outID}.
	resp, body = tf.doAPI("POST", "/v1/task/file", tokOn, strings.NewReader(`{"request_id":"req-f1","args":{"id":"att-1"}}`))
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), outID) {
		t.Fatalf("file op: %d %s", resp.StatusCode, body)
	}
	resp, body = tf.doAPI("GET", "/v1/task/files/"+outID, tokOn, nil)
	if resp.StatusCode != http.StatusOK || string(body) != "downloaded-bytes" {
		t.Fatalf("get out file: %d %q", resp.StatusCode, body)
	}

	// Refused -> 409 (with secret tokens redacted).
	resp, body = tf.doAPI("POST", "/v1/task/attach", tokOn, strings.NewReader(`{"request_id":"req-ref"}`))
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), "Use gc-task comment --attach PATH") || strings.Contains(string(body), "mat_012345") {
		t.Fatalf("refused: %d %s", resp.StatusCode, body)
	}

	// Adapter error -> 503.
	resp, _ = tf.doAPI("POST", "/v1/task/fail", tokOn, strings.NewReader(`{"request_id":"req-fail"}`))
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("adapter error: %d, want 503", resp.StatusCode)
	}

	// Size limits -> 413 (inID was removed after comment returned 200).
	tf.tt.maxFileBytes = 20
	tf.tt.maxRunBytes = 35
	resp, _ = tf.doAPI("PUT", "/v1/task/files/11111111111111111111111111111111", tokOn, strings.NewReader(strings.Repeat("x", 21)))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("file > maxFileBytes: %d, want 413", resp.StatusCode)
	}
	// Put 15 + 15 bytes (total 30 <= 35) -> ok; add 10 more (total 40 > 35) -> 413.
	resp, _ = tf.doAPI("PUT", "/v1/task/files/11111111111111111111111111111111", tokOn, strings.NewReader(strings.Repeat("x", 15)))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("first file: %d, want 204", resp.StatusCode)
	}
	resp, _ = tf.doAPI("PUT", "/v1/task/files/22222222222222222222222222222222", tokOn, strings.NewReader(strings.Repeat("a", 15)))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("second file: %d, want 204", resp.StatusCode)
	}
	resp, _ = tf.doAPI("PUT", "/v1/task/files/33333333333333333333333333333333", tokOn, strings.NewReader(strings.Repeat("b", 10)))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("bytes of a command exceeded: %d, want 413", resp.StatusCode)
	}

	tf.m.EndRun(runOn.ID)
}

// The limits are for one command. What an earlier command left must not stop the next one:
// agents made their evidence smaller and smaller, and each try was refused for 10 minutes.
func TestTaskToolFileLimitIsForOneCommand(t *testing.T) {
	tf := newTaskToolFix(t)
	run, tok := tf.startTaskRun(acmeBot, "ext-limit", true)
	defer tf.m.EndRun(run.ID)

	var c *adapter.Client
	var got atomic.Int32
	started, release := make(chan struct{}, 1), make(chan struct{})
	c = &adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskToolMethod: adapter.Method(func(ctx context.Context, p adapter.ToolParams) (adapter.ToolResult, error) {
			if p.RequestID == "slow" {
				started <- struct{}{}
				<-release
			}
			got.Store(0)
			for _, f := range p.Files {
				rc, err := c.GetFile(ctx, f.ID)
				if err != nil {
					return adapter.ToolResult{}, err
				}
				b, err := io.ReadAll(rc)
				rc.Close()
				if err != nil || string(b) != f.ID {
					return adapter.ToolResult{}, fmt.Errorf("file %s = %q, %v", f.ID, b, err)
				}
				got.Add(1)
			}
			return adapter.ToolResult{Result: json.RawMessage(`{"ok":true}`)}, nil
		}),
	}}
	tf.connect(c)

	ids := func(command, n int) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf("%016x%016x", command, i))
		}
		return out
	}
	put := func(request string, ids []string) int {
		t.Helper()
		query := ""
		if request != "" {
			query = "?request=" + request
		}
		for i, id := range ids {
			resp, body := tf.doAPI("PUT", "/v1/task/files/"+id+query, tok, strings.NewReader(id))
			if resp.StatusCode != http.StatusNoContent {
				t.Logf("file %d of %q: %d %s", i+1, request, resp.StatusCode, strings.TrimSpace(string(body)))
				return resp.StatusCode
			}
		}
		return http.StatusNoContent
	}
	post := func(request string, ids []string) (int, string) {
		t.Helper()
		var files []map[string]string
		for _, id := range ids {
			files = append(files, map[string]string{"id": id, "name": "a.png"})
		}
		b, err := json.Marshal(map[string]any{"request_id": request, "files": files})
		must(t, err)
		resp, body := tf.doAPI("POST", "/v1/task/comment", tok, bytes.NewReader(b))
		return resp.StatusCode, string(body)
	}
	onDisk := func() int {
		t.Helper()
		entries, err := os.ReadDir(filepath.Join(tf.ttDir, run.ID, "in"))
		must(t, err)
		return len(entries)
	}

	// 1. A command was killed after its uploads. The next one has the full limit at once.
	killed := ids(1, 20)
	if code := put("killed", killed); code != http.StatusNoContent {
		t.Fatalf("20 files: %d", code)
	}
	next := ids(2, 20)
	if code := put("next", next); code != http.StatusNoContent {
		t.Fatalf("20 files after a killed command: %d, want 204", code)
	}
	if n := onDisk(); n != 20 {
		t.Fatalf("the run keeps %d files, want at most 20", n)
	}

	// 2. The first command was not dead, only slow: 410 tells it to send its files again.
	if code, body := post("killed", killed); code != http.StatusGone || !strings.Contains(body, killed[0]) {
		t.Fatalf("command without its files: %d %s, want 410", code, body)
	}
	if code, body := post("next", next); code != http.StatusOK || got.Load() != 20 {
		t.Fatalf("20 files: %d %s, the adapter got %d", code, body, got.Load())
	}
	if code := put("killed", killed); code != http.StatusNoContent {
		t.Fatalf("files sent again: %d", code)
	}
	if code, body := post("killed", killed); code != http.StatusOK || got.Load() != 20 {
		t.Fatalf("second try: %d %s, the adapter got %d", code, body, got.Load())
	}

	// 3. The files of an operation that runs stay, and the next command waits for them.
	slow := ids(3, 20)
	if code := put("slow", slow); code != http.StatusNoContent {
		t.Fatalf("slow: %d", code)
	}
	slowDone := make(chan int, 1)
	go func() {
		b := `{"request_id":"slow","files":[{"id":"` + strings.Join(slow, `","name":"a.png"},{"id":"`) + `","name":"a.png"}]}`
		resp, _ := tf.doAPI("POST", "/v1/task/comment", tok, strings.NewReader(b))
		slowDone <- resp.StatusCode
	}()
	<-started
	if code := put("waits", ids(4, 1)); code != http.StatusTooManyRequests {
		t.Fatalf("upload while 20 files are in use: %d, want 429", code)
	}
	close(release)
	if code := <-slowDone; code != http.StatusOK || got.Load() != 20 {
		t.Fatalf("slow operation: %d, the adapter got %d files", code, got.Load())
	}
	if code := put("waits", ids(4, 1)); code != http.StatusNoContent {
		t.Fatalf("upload after the operation: %d, want 204", code)
	}

	// 4. Too many files of one command: 413, and nothing of it stays. This also helps an
	// older gc-task, which gives no request: the sandbox of a task keeps it during an update.
	for _, request := range []string{"large", ""} {
		if code := put(request, ids(5, 21)); code != http.StatusRequestEntityTooLarge {
			t.Fatalf("21 files of %q: %d, want 413", request, code)
		}
		fewer := ids(6, 20)
		if code := put(request, fewer); code != http.StatusNoContent {
			t.Fatalf("20 files of %q after 413: %d, want 204", request, code)
		}
		if code, body := post("fewer"+request, fewer); code != http.StatusOK || got.Load() != 20 {
			t.Fatalf("comment of %q after 413: %d %s, the adapter got %d", request, code, body, got.Load())
		}
	}

	// 5. The size of the files follows the same rules.
	tf.tt.maxRunBytes = 100 // each file has 32 bytes
	if code := put("a", ids(7, 3)); code != http.StatusNoContent {
		t.Fatalf("96 bytes: %d", code)
	}
	if code := put("b", ids(8, 3)); code != http.StatusNoContent {
		t.Fatalf("96 bytes of the next command: %d", code)
	}
	if code := put("b", []string{ids(9, 1)[0]}); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("128 bytes of one command: %d, want 413", code)
	}

	// 6. Bad requests.
	if code, body := post("many", ids(10, 21)); code != http.StatusBadRequest || !strings.Contains(body, "at most 20 attachments") {
		t.Fatalf("operation with 21 files: %d %s", code, body)
	}
	if code := put("a%2Fb", ids(11, 1)); code != http.StatusBadRequest {
		t.Fatalf("bad request ID: %d, want 400", code)
	}
}

func TestTaskToolCoalesceAndConcurrencyLimit(t *testing.T) {
	tf := newTaskToolFix(t)
	run, tok := tf.startTaskRun(acmeBot, "ext-1", true)
	defer tf.m.EndRun(run.ID)

	var calls atomic.Int32
	gate := make(chan struct{})
	started := make(chan string, 10)
	tf.connect(&adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskToolMethod: adapter.Method(func(ctx context.Context, p adapter.ToolParams) (adapter.ToolResult, error) {
			n := calls.Add(1)
			started <- p.RequestID
			select {
			case <-gate:
			case <-ctx.Done():
				return adapter.ToolResult{}, ctx.Err()
			}
			return adapter.ToolResult{Result: json.RawMessage(fmt.Sprintf(`{"n":%d}`, n))}, nil
		}),
	}})

	// Two concurrent requests with the SAME request_id make one adapter call and both get its answer.
	joined := make(chan struct{}, 2)
	tf.tt.onJoin = func() { joined <- struct{}{} }
	var wg sync.WaitGroup
	results := make([]string, 2)
	statuses := make([]int, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp, b := tf.doAPI("POST", "/v1/task/comment", tok, strings.NewReader(`{"request_id":"same-id"}`))
			statuses[idx] = resp.StatusCode
			results[idx] = strings.TrimSpace(string(b))
		}(i)
	}
	<-started
	select {
	case <-joined:
	case <-time.After(5 * time.Second):
		t.Fatal("second request did not join the in-flight operation")
	}
	close(gate)
	wg.Wait()
	if statuses[0] != 200 || statuses[1] != 200 || results[0] != results[1] {
		t.Fatalf("coalesce: statuses=%v results=%v", statuses, results)
	}
	if calls.Load() != 1 {
		t.Fatalf("same request_id ran %d times, want 1", calls.Load())
	}

	// After completion, broker does not keep answers: a second try calls the adapter again.
	resp, _ := tf.doAPI("POST", "/v1/task/comment", tok, strings.NewReader(`{"request_id":"same-id"}`))
	if resp.StatusCode != 200 || calls.Load() != 2 {
		t.Fatalf("after completion: status=%d calls=%d, want 200 and 2", resp.StatusCode, calls.Load())
	}
	<-started

	// At most 4 concurrent operations per run; a 5th gets 429.
	gate = make(chan struct{})
	var wg4 sync.WaitGroup
	for i := range 4 {
		wg4.Add(1)
		go func(idx int) {
			defer wg4.Done()
			resp, _ := tf.doAPI("POST", "/v1/task/show", tok, strings.NewReader(fmt.Sprintf(`{"request_id":"r-%d"}`, idx)))
			if resp.StatusCode != 200 {
				t.Errorf("slot %d: status %d", idx, resp.StatusCode)
			}
		}(i)
	}
	for range 4 {
		<-started
	}
	resp, body := tf.doAPI("POST", "/v1/task/show", tok, strings.NewReader(`{"request_id":"r-5"}`))
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(string(body), "Wait for the operation that runs.") {
		t.Fatalf("5th concurrent op: %d %s, want 429", resp.StatusCode, body)
	}
	close(gate)
	wg4.Wait()
}

func TestTaskToolIsolationEndRunAndTTL(t *testing.T) {
	tf := newTaskToolFix(t)
	runA, tokA := tf.startTaskRun(acmeBot, "ext-a", true)
	runB, tokB := tf.startTaskRun(key.Key{Platform: "acme", Scope: "s", Agent: "b", Kind: key.KindTask, TaskID: "t2"}, "ext-b", true)
	defer tf.m.EndRun(runB.ID)

	const inID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const outID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	var c *adapter.Client
	releaseSlow := make(chan struct{})
	t.Cleanup(func() { close(releaseSlow) })
	inOp := make(chan struct{}, 1)
	c = &adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskToolMethod: adapter.Method(func(ctx context.Context, p adapter.ToolParams) (adapter.ToolResult, error) {
			if p.Op == "file" {
				if err := c.PutFile(ctx, outID, strings.NewReader("secret-of-a")); err != nil {
					return adapter.ToolResult{}, err
				}
				return adapter.ToolResult{Files: []adapter.ToolFile{{ID: outID, Name: "a.txt", Size: 11}}}, nil
			}
			inOp <- struct{}{}
			select {
			case <-releaseSlow:
			case <-ctx.Done():
			}
			return adapter.ToolResult{}, ctx.Err()
		}),
	}}
	tf.connect(c)

	// Upload inID for runA and download outID for runA.
	resp, _ := tf.doAPI("PUT", "/v1/task/files/"+inID, tokA, strings.NewReader("upload-a"))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put inID: %d", resp.StatusCode)
	}
	resp, _ = tf.doAPI("POST", "/v1/task/file", tokA, strings.NewReader(`{"request_id":"dl-a"}`))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("file op: %d", resp.StatusCode)
	}

	// Review focus 2: Run B cannot download Run A's outID.
	resp, _ = tf.doAPI("GET", "/v1/task/files/"+outID, tokB, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("runB reading runA file: %d, want 404", resp.StatusCode)
	}

	// Platform "other" cannot download platform "acme"'s uploaded inID.
	rq, _ := http.NewRequest("GET", tf.srv.URL+"/v1/adapters/other/files/"+inID, nil)
	rq.Header.Set("X-GC-Token", otherToken)
	ar, err := http.DefaultClient.Do(rq)
	must(t, err)
	ar.Body.Close()
	if ar.StatusCode != http.StatusNotFound {
		t.Fatalf("other platform reading acme file: %d, want 404", ar.StatusCode)
	}

	// File TTL: 10 minutes after last use, file goes away.
	now := time.Now()
	tf.tt.now = func() time.Time { return now }
	tf.tt.Sweep(now.Add(11 * time.Minute))
	resp, _ = tf.doAPI("GET", "/v1/task/files/"+outID, tokA, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expired out file: %d, want 404", resp.StatusCode)
	}
	resp, body := tf.doAPI("POST", "/v1/task/comment", tokA, strings.NewReader(`{"request_id":"after-ttl","files":[{"id":"`+inID+`","name":"a.txt"}]}`))
	if resp.StatusCode != http.StatusGone || !strings.Contains(string(body), inID) {
		t.Fatalf("expired in file: %d %s, want 410", resp.StatusCode, body)
	}

	// EndRun cancels active operations and removes the run's file folder.
	resp, _ = tf.doAPI("PUT", "/v1/task/files/"+inID, tokA, strings.NewReader("before-end"))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("re-put inID: %d", resp.StatusCode)
	}
	opDone := make(chan int, 1)
	go func() {
		r, _ := tf.doAPI("POST", "/v1/task/show", tokA, strings.NewReader(`{"request_id":"slow"}`))
		opDone <- r.StatusCode
	}()
	<-inOp
	tf.m.EndRun(runA.ID)
	select {
	case code := <-opDone:
		if code != http.StatusServiceUnavailable {
			t.Fatalf("active op status on EndRun = %d, want 503", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("active op was not cancelled on EndRun")
	}
	if _, err := os.Stat(filepath.Join(tf.ttDir, runA.ID)); !os.IsNotExist(err) {
		t.Fatalf("runA task-files folder was not deleted on EndRun: %v", err)
	}
	// Token after EndRun gets 401.
	resp, _ = tf.doAPI("POST", "/v1/task/show", tokA, strings.NewReader(`{"request_id":"after-end"}`))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token after EndRun: %d, want 401", resp.StatusCode)
	}
}

func TestTaskToolRestartAndGone(t *testing.T) {
	tf := newTaskToolFix(t)
	run, tok := tf.startTaskRun(acmeBot, "ext-resume", true)
	if !tf.m.SetSession(run.ID, "sess-1") {
		t.Fatal("SetSession failed")
	}
	c := tf.fs.creates[len(tf.fs.creates)-1]
	tf.fs.list = []SandboxInfo{{ID: run.SandboxID, State: "Running", Metadata: c.Metadata, CreatedAt: time.Now()}}

	// Also add an old-format savedRun (no task_tool field) and an orphan task-files dir.
	oldRun, oldTok := tf.startTaskRun(key.Key{Platform: "acme", Scope: "s", Agent: "old", Kind: key.KindTask, TaskID: "t-old"}, "", false)
	if !tf.m.SetSession(oldRun.ID, "sess-old") {
		t.Fatal("SetSession old failed")
	}
	cOld := tf.fs.creates[len(tf.fs.creates)-1]
	tf.fs.list = append(tf.fs.list, SandboxInfo{ID: oldRun.SandboxID, State: "Running", Metadata: cOld.Metadata, CreatedAt: time.Now()})

	const inID = "cccccccccccccccccccccccccccccccc"
	resp, _ := tf.doAPI("PUT", "/v1/task/files/"+inID, tok, strings.NewReader("survives-restart"))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put before restart: %d", resp.StatusCode)
	}
	orphanDir := filepath.Join(tf.ttDir, "deadbeefdeadbeefdeadbeefdeadbeef")
	must(t, os.MkdirAll(orphanDir, 0o700))

	// Restart broker on the same state folder (Decision 7 & Review Focus 1).
	restored, gone := tf.restart()
	if len(restored) != 2 || len(gone) != 0 {
		t.Fatalf("restored=%d gone=%d", len(restored), len(gone))
	}
	if _, err := os.Stat(orphanDir); !os.IsNotExist(err) {
		t.Errorf("orphan task-files folder was not cleaned on Restore")
	}

	// Old run without task_tool still gets 404.
	resp, _ = tf.doAPI("POST", "/v1/task/show", oldTok, strings.NewReader(`{"request_id":"old-1"}`))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("old run after restart: %d, want 404", resp.StatusCode)
	}

	// Continuing run retries same request_id with its preserved input file on the new broker.
	var ac *adapter.Client
	var readAfterRestart []byte
	var gotExt string
	ac = &adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskToolMethod: adapter.Method(func(ctx context.Context, p adapter.ToolParams) (adapter.ToolResult, error) {
			gotExt = p.ExternalRunID
			rc, err := ac.GetFile(ctx, p.Files[0].ID)
			if err != nil {
				return adapter.ToolResult{}, err
			}
			readAfterRestart, err = io.ReadAll(rc)
			rc.Close()
			return adapter.ToolResult{Result: json.RawMessage(`{"ok":true}`)}, err
		}),
	}}
	tf.connect(ac)
	resp, body := tf.doAPI("POST", "/v1/task/comment", tok, strings.NewReader(`{"request_id":"retry-after-restart","files":[{"id":"`+inID+`","name":"a.png"}]}`))
	if resp.StatusCode != http.StatusOK || string(readAfterRestart) != "survives-restart" || gotExt != "ext-resume" {
		t.Fatalf("after restart: %d %s file=%q ext=%q", resp.StatusCode, body, readAfterRestart, gotExt)
	}

	// Now simulate sandbox missing on next restart -> run enters "gone" (Decision 6: 503, not 401).
	tf.fs.list = nil
	restored, gone = tf.restart()
	if len(restored) != 0 || !slices.Contains(gone, run.ID) {
		t.Fatalf("gone restart: restored=%d gone=%v", len(restored), gone)
	}
	resp, _ = tf.doAPI("POST", "/v1/task/show", tok, strings.NewReader(`{"request_id":"while-gone"}`))
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("gone run op: %d, want 503", resp.StatusCode)
	}
	// After goneTime expires -> 401.
	tf.jobs.MarkGone(tokenHash(tok), time.Now().Add(-time.Second))
	resp, _ = tf.doAPI("POST", "/v1/task/show", tok, strings.NewReader(`{"request_id":"after-gone"}`))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired gone run op: %d, want 401", resp.StatusCode)
	}
}

func TestTaskToolNeutralSandboxAndRunResponse(t *testing.T) {
	tf := newTaskToolFix(t)
	t.Setenv("GC_ACME_URL", "http://192.168.215.1:19001")
	t.Setenv("GC_MULTICA_URL", "http://192.168.215.1:18080")
	tf.manifest("acme", `{"protocol":"gc-adapter.v1","platform":"acme","title":"The acme","kinds":{"task":[]},"relay":{"from":"GC_ACME_URL","to":"ACME_URL"},"tools":true}`)
	tf.manifest("multica", `{"protocol":"gc-adapter.v1","platform":"multica","title":"Multica","kinds":{"issue":[]},"relay":{"from":"GC_MULTICA_URL","to":"MULTICA_SERVER_URL"},"tools":true}`)
	tf.manifest("other", `{"protocol":"gc-adapter.v1","platform":"other","title":"The other","kinds":{"task":[]}}`)
	tf.start()
	tf.wireBroker()

	postRun := func(tok string, rr wire.RunRequest) (*http.Response, []byte) {
		b, _ := json.Marshal(rr)
		rq, _ := http.NewRequest("POST", tf.srv.URL+"/v1/runs", bytes.NewReader(b))
		rq.Header.Set("X-GC-Token", tok)
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		rb, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, rb
	}

	// 1. Run with task_tool=false: response has no task_tool field; sandbox gets relay + tools volume + ACME_URL.
	cwdAcme := "/work/ws/p-acme/" + acmeBot.ID()
	resp, rb := postRun(acmeToken, wire.RunRequest{Key: acmeBot, Argv: []string{"-p", "x"}, Cwd: cwdAcme})
	if resp.StatusCode != http.StatusCreated || strings.Contains(string(rb), "task_tool") {
		t.Fatalf("task_tool=false POST /v1/runs: %d %s", resp.StatusCode, rb)
	}
	var r1 struct {
		RunID string `json:"run_id"`
	}
	must(t, json.Unmarshal(rb, &r1))
	specOld := tf.fs.creates[len(tf.fs.creates)-1]
	tf.m.EndRun(r1.RunID)

	// 2. Next run on the SAME key with task_tool=true: response has "task_tool":true, idle sandbox is replaced,
	//    and its NetworkPolicy, Volumes and env var names match platform "other" (no relay, no tools volume).
	resp, rb = postRun(acmeToken, wire.RunRequest{Key: acmeBot, Argv: []string{"-p", "x"}, Cwd: cwdAcme, TaskTool: true})
	if resp.StatusCode != http.StatusCreated || !strings.Contains(string(rb), `"task_tool":true`) {
		t.Fatalf("task_tool=true POST /v1/runs: %d %s", resp.StatusCode, rb)
	}
	var r2 struct {
		RunID string `json:"run_id"`
	}
	must(t, json.Unmarshal(rb, &r2))
	specNeutral := tf.fs.creates[len(tf.fs.creates)-1]
	envNeutral := tf.fs.uploads[len(tf.fs.uploads)-1].data
	tf.m.EndRun(r2.RunID)

	if len(tf.fs.deletes) != 1 || specNeutral.Metadata[MetaSpec] == specOld.Metadata[MetaSpec] {
		t.Fatalf("idle non-task_tool sandbox was not replaced: deletes=%v old=%s new=%s", tf.fs.deletes, specOld.Metadata[MetaSpec], specNeutral.Metadata[MetaSpec])
	}

	// Compare with a run of platform "other" (no relay, no tools).
	otherKey := key.Key{Platform: "other", Scope: "s", Agent: "a", Kind: key.KindTask, TaskID: "t1"}
	cwdOther := "/work/ws/p-other/" + otherKey.ID()
	resp, rb = postRun(otherToken, wire.RunRequest{Key: otherKey, Argv: []string{"-p", "x"}, Cwd: cwdOther})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("other POST /v1/runs: %d %s", resp.StatusCode, rb)
	}
	specOther := tf.fs.creates[len(tf.fs.creates)-1]
	envOther := tf.fs.uploads[len(tf.fs.uploads)-1].data

	if specNeutral.Metadata[MetaSpec] != specOther.Metadata[MetaSpec] {
		t.Errorf("neutral specID %s != no-relay platform specID %s", specNeutral.Metadata[MetaSpec], specOther.Metadata[MetaSpec])
	}
	for _, v := range specNeutral.Volumes {
		if v.Name == "tools" {
			t.Errorf("neutral sandbox mounted tools volume: %+v", v)
		}
	}
	envKeys := func(s string) []string {
		var keys []string
		for line := range strings.Lines(s) {
			if k, _, ok := strings.Cut(line, "="); ok {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		return keys
	}
	if !slices.Equal(envKeys(envNeutral), envKeys(envOther)) {
		t.Errorf("env keys differ:\n neutral: %v\n other:   %v", envKeys(envNeutral), envKeys(envOther))
	}

	// 3. Request with task_tool=true and a platform env var is refused with 400.
	resp, _ = postRun(acmeToken, wire.RunRequest{Key: acmeBot, Argv: []string{"-p", "x"}, Cwd: cwdAcme, Env: map[string]string{"ACME_TOKEN": "sec"}, TaskTool: true})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("ACME_TOKEN with task_tool: %d, want 400", resp.StatusCode)
	}
	mcKey := key.Key{Platform: key.PlatformMultica, Scope: "ws", Agent: "ag", Kind: key.KindIssue, TaskID: "iss1"}
	resp, _ = postRun(masterToken, wire.RunRequest{Key: mcKey, Argv: []string{"-p", "x"}, Cwd: "/work/ws/a/b", Env: map[string]string{"MULTICA_TOKEN": "mat_secret"}, TaskTool: true})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("MULTICA_TOKEN with task_tool: %d, want 400", resp.StatusCode)
	}
}

func TestTaskToolInputFileLifecycle(t *testing.T) {
	tf := newTaskToolFix(t)
	run, tok := tf.startTaskRun(acmeBot, "ext-files", true)
	defer tf.m.EndRun(run.ID)

	var (
		failOnce    atomic.Bool
		blockLost   atomic.Bool
		inLost      = make(chan struct{}, 1)
		releaseLost = make(chan struct{})
	)
	var c *adapter.Client
	c = &adapter.Client{Calls: map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskToolMethod: adapter.Method(func(ctx context.Context, p adapter.ToolParams) (adapter.ToolResult, error) {
			if p.Op == "attach" {
				return adapter.ToolResult{Refused: "Use gc-task comment --attach PATH."}, nil
			}
			if failOnce.CompareAndSwap(true, false) {
				return adapter.ToolResult{}, errors.New("upstream 503")
			}
			if blockLost.CompareAndSwap(true, false) {
				inLost <- struct{}{}
				<-releaseLost
				return adapter.ToolResult{Result: json.RawMessage(`{"id":"c-lost"}`)}, nil
			}
			for _, f := range p.Files {
				rc, err := c.GetFile(ctx, f.ID)
				if err != nil {
					return adapter.ToolResult{}, err
				}
				_, _ = io.ReadAll(rc)
				rc.Close()
			}
			return adapter.ToolResult{Result: json.RawMessage(`{"ok":true}`)}, nil
		}),
	}}
	tf.connect(c)

	// 1. 12 comments in a row, each with 2 files (24 total > 20-file cap), succeed because 200 deletes input files.
	for i := range 12 {
		idA := fmt.Sprintf("a%031x", i)
		idB := fmt.Sprintf("b%031x", i)
		for _, id := range []string{idA, idB} {
			resp, _ := tf.doAPI("PUT", "/v1/task/files/"+id, tok, strings.NewReader("img"))
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("comment %d put %s: %d, want 204", i, id, resp.StatusCode)
			}
		}
		body := fmt.Sprintf(`{"request_id":"c-%d","files":[{"id":"%s","name":"a.png"},{"id":"%s","name":"b.png"}]}`, i, idA, idB)
		resp, rb := tf.doAPI("POST", "/v1/task/comment", tok, strings.NewReader(body))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("comment %d: %d %s, want 200", i, resp.StatusCode, rb)
		}
		for _, id := range []string{idA, idB} {
			if _, err := os.Stat(filepath.Join(tf.ttDir, run.ID, "in", id)); !os.IsNotExist(err) {
				t.Fatalf("comment %d input file %s still exists after 200", i, id)
			}
		}
	}

	// 2. 409 (refused) deletes its input files too.
	const refID = "c0000000000000000000000000000001"
	resp, _ := tf.doAPI("PUT", "/v1/task/files/"+refID, tok, strings.NewReader("ref"))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put refID: %d", resp.StatusCode)
	}
	resp, _ = tf.doAPI("POST", "/v1/task/attach", tok, strings.NewReader(`{"request_id":"ref-1","files":[{"id":"`+refID+`","name":"a.png"}]}`))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("refused attach: %d, want 409", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(tf.ttDir, run.ID, "in", refID)); !os.IsNotExist(err) {
		t.Fatalf("input file %s still exists after 409", refID)
	}

	// 3. 503 keeps its input files so the next retry succeeds without re-uploading.
	const retryID = "d0000000000000000000000000000001"
	resp, _ = tf.doAPI("PUT", "/v1/task/files/"+retryID, tok, strings.NewReader("keep"))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put retryID: %d", resp.StatusCode)
	}
	failOnce.Store(true)
	resp, _ = tf.doAPI("POST", "/v1/task/comment", tok, strings.NewReader(`{"request_id":"r-503","files":[{"id":"`+retryID+`","name":"a.png"}]}`))
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("first try: %d, want 503", resp.StatusCode)
	}
	resp, rb := tf.doAPI("POST", "/v1/task/comment", tok, strings.NewReader(`{"request_id":"r-503","files":[{"id":"`+retryID+`","name":"a.png"}]}`))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("retry after 503: %d %s, want 200", resp.StatusCode, rb)
	}

	// 4. Lost answer: client disconnects before 200 arrives, broker finishes and deletes the file,
	//    and the second try gets 410 with the missing file ID.
	const lostID = "e0000000000000000000000000000001"
	resp, _ = tf.doAPI("PUT", "/v1/task/files/"+lostID, tok, strings.NewReader("lost"))
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("put lostID: %d", resp.StatusCode)
	}
	blockLost.Store(true)
	reqCtx, cancelReq := context.WithCancel(context.Background())
	reqDone := make(chan struct{})
	go func() {
		defer close(reqDone)
		rq, _ := http.NewRequestWithContext(reqCtx, "POST", tf.apiSrv.URL+"/v1/task/comment", strings.NewReader(`{"request_id":"r-lost","files":[{"id":"`+lostID+`","name":"a.png"}]}`))
		rq.Header.Set("Authorization", "Bearer "+tok)
		if r, err := http.DefaultClient.Do(rq); err == nil {
			r.Body.Close()
		}
	}()
	<-inLost
	cancelReq()
	<-reqDone
	close(releaseLost)
	eventually(t, "lost-answer op finished and removed input file", func() bool {
		_, err := os.Stat(filepath.Join(tf.ttDir, run.ID, "in", lostID))
		return os.IsNotExist(err)
	})
	resp, rb = tf.doAPI("POST", "/v1/task/comment", tok, strings.NewReader(`{"request_id":"r-lost","files":[{"id":"`+lostID+`","name":"a.png"}]}`))
	if resp.StatusCode != http.StatusGone || !strings.Contains(string(rb), lostID) {
		t.Fatalf("retry after lost answer: %d %s, want 410 missing %s", resp.StatusCode, rb, lostID)
	}
}

func TestTaskToolEndRunUnblocksSlowUpload(t *testing.T) {
	tf := newTaskToolFix(t)
	run, tok := tf.startTaskRun(acmeBot, "ext-slow", true)

	pr, pw := io.Pipe()
	t.Cleanup(func() {
		pw.Close()
		pr.Close()
	})
	putDone := make(chan struct{})
	go func() {
		defer close(putDone)
		rq, _ := http.NewRequest("PUT", tf.apiSrv.URL+"/v1/task/files/f0000000000000000000000000000001", pr)
		rq.Header.Set("Authorization", "Bearer "+tok)
		if resp, err := http.DefaultClient.Do(rq); err == nil {
			resp.Body.Close()
		}
	}()
	// Send one byte so putInFile creates its temp file and blocks waiting for more body bytes.
	if _, err := pw.Write([]byte("x")); err != nil {
		t.Fatalf("pipe write: %v", err)
	}
	inDir := filepath.Join(tf.ttDir, run.ID, "in")
	eventually(t, "putInFile started reading body", func() bool {
		entries, err := os.ReadDir(inDir)
		return err == nil && len(entries) > 0
	})

	endDone := make(chan struct{})
	go func() {
		tf.m.EndRun(run.ID)
		close(endDone)
	}()
	select {
	case <-endDone:
	case <-time.After(2 * time.Second):
		pw.Close()
		t.Fatal("EndRun did not return within 2 seconds during a slow PUT")
	}
	pw.Close()
	<-putDone
}
