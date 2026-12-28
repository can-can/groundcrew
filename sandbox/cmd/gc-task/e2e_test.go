package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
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
	"github.com/can-can/groundcrew/sandbox/internal/broker"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/tasktool"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

func init() {
	adapter.EventRetry = 5 * time.Millisecond
	adapter.ConnectPause = 2 * time.Millisecond
	adapter.ConnectPauseMax = 10 * time.Millisecond
}

const (
	e2eMasterToken = "e2e-broker-master-token-0123456789"
	e2eAcmeToken   = "e2e-acme-adapter-token-0123456789"
)

type e2eSandboxes struct {
	mu      sync.Mutex
	seq     int
	list    []broker.SandboxInfo
	uploads []struct{ path, data string }
}

func (f *e2eSandboxes) Create(_ context.Context, s broker.CreateSpec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	id := fmt.Sprintf("sb-%d", f.seq)
	f.list = append(f.list, broker.SandboxInfo{
		ID:        id,
		State:     "Running",
		Metadata:  s.Metadata,
		CreatedAt: time.Now(),
	})
	return id, nil
}

func (f *e2eSandboxes) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = slices.DeleteFunc(f.list, func(sb broker.SandboxInfo) bool { return sb.ID == id })
	return nil
}

func (f *e2eSandboxes) Pause(_ context.Context, _ string) error  { return nil }
func (f *e2eSandboxes) Resume(_ context.Context, _ string) error { return nil }

func (f *e2eSandboxes) List(_ context.Context) ([]broker.SandboxInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.list), nil
}

func (f *e2eSandboxes) ExecdEndpoint(_ context.Context, id string) (broker.Endpoint, error) {
	return broker.Endpoint{Addr: "execd-" + id}, nil
}

func (f *e2eSandboxes) UploadFile(_ context.Context, _, path string, _ os.FileMode, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, struct{ path, data string }{path: path, data: string(data)})
	return nil
}

func (f *e2eSandboxes) jobTokenForRun(t *testing.T, runID string) string {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.uploads) - 1; i >= 0; i-- {
		if strings.HasSuffix(f.uploads[i].path, runID+".env") {
			m := regexp.MustCompile(`GC_JOBS_TOKEN='([0-9a-f]+)'`).FindStringSubmatch(f.uploads[i].data)
			if m != nil {
				return m[1]
			}
		}
	}
	t.Fatalf("no GC_JOBS_TOKEN uploaded for run %s", runID)
	return ""
}

// tcpSwitch keeps one stable listen address across broker replacements and drops
// active connections when the backend switches so clients see a real disconnect.
type tcpSwitch struct {
	ln     net.Listener
	addr   string
	target atomic.Pointer[string]

	mu    sync.Mutex
	conns map[net.Conn]struct{}
	wg    sync.WaitGroup
}

func newTCPSwitch(t *testing.T) *tcpSwitch {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sw := &tcpSwitch{
		ln:    ln,
		addr:  ln.Addr().String(),
		conns: map[net.Conn]struct{}{},
	}
	sw.wg.Add(1)
	go sw.acceptLoop()
	t.Cleanup(func() {
		sw.ln.Close()
		sw.point("")
		sw.wg.Wait()
	})
	return sw
}

func (sw *tcpSwitch) url() string { return "http://" + sw.addr }

func (sw *tcpSwitch) point(target string) {
	if target == "" {
		sw.target.Store(nil)
	} else {
		cp := target
		sw.target.Store(&cp)
	}
	sw.mu.Lock()
	for c := range sw.conns {
		c.Close()
	}
	sw.mu.Unlock()
}

func (sw *tcpSwitch) track(c net.Conn) {
	sw.mu.Lock()
	sw.conns[c] = struct{}{}
	sw.mu.Unlock()
}

func (sw *tcpSwitch) untrack(c net.Conn) {
	sw.mu.Lock()
	delete(sw.conns, c)
	sw.mu.Unlock()
}

func (sw *tcpSwitch) acceptLoop() {
	defer sw.wg.Done()
	for {
		client, err := sw.ln.Accept()
		if err != nil {
			return
		}
		tp := sw.target.Load()
		if tp == nil || *tp == "" {
			client.Close()
			continue
		}
		backend, err := net.DialTimeout("tcp", *tp, 2*time.Second)
		if err != nil {
			client.Close()
			continue
		}
		sw.track(client)
		sw.track(backend)
		sw.wg.Add(1)
		go func() {
			defer sw.wg.Done()
			defer func() {
				sw.untrack(client)
				sw.untrack(backend)
				client.Close()
				backend.Close()
			}()
			done := make(chan struct{})
			go func() {
				_, _ = io.Copy(backend, client)
				backend.Close()
				close(done)
			}()
			_, _ = io.Copy(client, backend)
			client.Close()
			<-done
		}()
	}
}

type e2eBroker struct {
	stop      chan struct{}
	connected chan struct{}
	adapters  *broker.Adapters
	platforms *broker.Platforms
	manager   *broker.Manager
	jobs      *broker.JobService
	taskTool  *broker.TaskToolService
	runSrv    *httptest.Server
	apiSrv    *httptest.Server
}

func (b *e2eBroker) shutdown() {
	select {
	case <-b.stop:
	default:
		close(b.stop)
	}
	b.apiSrv.CloseClientConnections()
	b.runSrv.CloseClientConnections()
	b.apiSrv.Close()
	b.runSrv.Close()
}

type e2eEnv struct {
	t         *testing.T
	manifests string
	secrets   string
	home      string
	fs        *e2eSandboxes
	runSw     *tcpSwitch
	apiSw     *tcpSwitch
	cur       *e2eBroker
}

func newE2EEnv(t *testing.T) *e2eEnv {
	t.Helper()
	e := &e2eEnv{
		t:         t,
		manifests: t.TempDir(),
		secrets:   t.TempDir(),
		home:      t.TempDir(),
		fs:        &e2eSandboxes{},
		runSw:     newTCPSwitch(t),
		apiSw:     newTCPSwitch(t),
	}
	dir := filepath.Join(e.manifests, "acme")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"protocol":"gc-adapter.v1","platform":"acme","title":"Acme","kinds":{"task":["task_state"],"session":[]}}`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.secrets, "adapter_acme_token"), []byte(e2eAcmeToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.secrets, "claude_oauth_token"), []byte("cc-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.startBroker(false)
	t.Cleanup(func() {
		e.apiSw.point("")
		e.runSw.point("")
		if e.cur != nil {
			e.cur.shutdown()
		}
	})
	return e
}

func (e *e2eEnv) startBroker(restore bool) *e2eBroker {
	e.t.Helper()
	stop := make(chan struct{})
	connected := make(chan struct{}, 4)
	a := &broker.Adapters{
		ManifestDir: e.manifests,
		SecretsDir:  e.secrets,
		Dir:         filepath.Join(e.home, ".adapters"),
		Stopping:    stop,
		Connected: func(string) {
			select {
			case connected <- struct{}{}:
			default:
			}
		},
	}
	ps := broker.NewPlatforms(a.Load()...)
	ps.Adapters = a
	jobs := &broker.JobService{}
	tt := &broker.TaskToolService{
		Jobs:     jobs,
		Adapters: a,
		Dir:      filepath.Join(e.home, "task-files"),
	}
	a.TaskTool = tt
	m := broker.NewManager(e.fs, broker.Config{
		Image:        "img:1",
		Relay:        ps.Relay,
		ToolsVolume:  ps.ToolsVolume,
		SecretsDir:   e.secrets,
		HomeRoot:     e.home,
		WorkRoot:     "/work",
		JobsURL:      e.apiSw.url(),
		RunsFile:     filepath.Join(e.home, ".runs", "state.json"),
		SandboxUID:   os.Getuid(),
		SandboxGID:   os.Getgid(),
		EvalSymlinks: func(p string) (string, error) { return p, nil },
	})
	m.Jobs = jobs
	m.TaskTool = tt
	if restore {
		if err := m.Rebuild(context.Background()); err != nil {
			e.t.Fatalf("Rebuild: %v", err)
		}
		restored, gone := m.RestoreRuns(context.Background())
		if len(restored) != 1 || len(gone) != 0 {
			e.t.Fatalf("RestoreRuns: restored=%d gone=%d, want 1 and 0", len(restored), len(gone))
		}
	}
	srv := broker.NewServer(m, e2eMasterToken)
	srv.Adapters, srv.Platforms = a, ps
	b := &e2eBroker{
		stop:      stop,
		connected: connected,
		adapters:  a,
		platforms: ps,
		manager:   m,
		jobs:      jobs,
		taskTool:  tt,
		runSrv:    httptest.NewServer(srv.Handler()),
		apiSrv:    httptest.NewServer(broker.SandboxAPI(jobs, nil, nil, nil, tt)),
	}
	e.cur = b
	e.runSw.point(b.runSrv.Listener.Addr().String())
	e.apiSw.point(b.apiSrv.Listener.Addr().String())
	return b
}

func (e *e2eEnv) replaceBroker() *e2eBroker {
	e.t.Helper()
	old := e.cur
	e.apiSw.point("")
	e.runSw.point("")
	if old != nil {
		old.shutdown()
	}
	return e.startBroker(true)
}

func (e *e2eEnv) waitConnected(b *e2eBroker) {
	e.t.Helper()
	select {
	case <-b.connected:
	case <-time.After(5 * time.Second):
		e.t.Fatal("adapter did not connect to broker")
	}
}

func TestE2EBrokerAndAdapter(t *testing.T) {
	env := newE2EEnv(t)
	runKey := key.Key{Platform: "acme", Scope: "ws-1", Agent: "ag-1", Kind: key.KindTask, TaskID: "T-1"}
	startedRun, err := env.cur.manager.StartRun(context.Background(), wire.RunRequest{
		Key:           runKey,
		Argv:          []string{"-p", "hi"},
		Cwd:           "/work/ws/p-acme/" + runKey.ID(),
		ExternalRunID: "ext-e2e-1",
		TaskTool:      true,
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	if !env.cur.manager.SetSession(startedRun.ID, "sess-e2e-1") {
		t.Fatal("SetSession failed")
	}
	jobTok := env.fs.jobTokenForRun(t, startedRun.ID)

	work := t.TempDir()
	mustWrite := func(rel, data string) {
		t.Helper()
		p := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("reply.md", "Fixed and verified.")
	mustWrite("replace.md", "Comment across broker restart.")
	mustWrite("desc.md", "Sub-task details.")
	mustWrite("wake.md", "Check PR status.")
	mustWrite("q.json", `{"questions":[{"id":"q1","type":"single","title":"Ship?","options":[{"id":"y","label":"Yes"},{"id":"n","label":"No"}]}]}`)
	mustWrite("shots/a.png", "PNG-BYTES-A")
	mustWrite("shots/b.png", "PNG-BYTES-B")
	mustWrite("shots/refuse.png", "PNG-REFUSE")
	mustWrite("shots/replace.png", "PNG-BYTES-REPLACE")

	const dlOutID = "abcdef0123456789abcdef0123456789"

	var (
		mu              sync.Mutex
		seenOps         []string
		twoAttachFiles  map[string][]byte
		replaceMode     atomic.Bool
		replaceReqIDs   []string
		replaceCreated  int
		replaceFileData []byte
		replaceResult   = map[string]json.RawMessage{}
		gotFirstReplace = make(chan struct{}, 1)
		releaseReplace  = make(chan struct{})
	)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseReplace) }) }
	t.Cleanup(release)

	var ac *adapter.Client
	ac = &adapter.Client{
		URL:      env.runSw.url(),
		Platform: "acme",
		Token:    func() (string, error) { return e2eAcmeToken, nil },
		Calls: map[string]func(context.Context, json.RawMessage) (any, error){
			adapter.TaskToolMethod: adapter.Method(func(ctx context.Context, p adapter.ToolParams) (adapter.ToolResult, error) {
				if replaceMode.Load() && p.Op == "comment" {
					if p.ExternalRunID != "ext-e2e-2" {
						return adapter.ToolResult{}, fmt.Errorf("unexpected replace run identity: %+v", p)
					}
					mu.Lock()
					replaceReqIDs = append(replaceReqIDs, p.RequestID)
					attempt := len(replaceReqIDs)
					mu.Unlock()
					if attempt == 1 {
						select {
						case gotFirstReplace <- struct{}{}:
						default:
						}
						<-releaseReplace
						return adapter.ToolResult{Result: json.RawMessage(`{"id":"c-stale"}`)}, nil
					}
					if len(p.Files) != 1 || p.Files[0].Name != "replace.png" {
						return adapter.ToolResult{}, fmt.Errorf("retry files = %+v", p.Files)
					}
					rc, err := ac.GetFile(ctx, p.Files[0].ID)
					if err != nil {
						return adapter.ToolResult{}, err
					}
					data, err := io.ReadAll(rc)
					rc.Close()
					if err != nil {
						return adapter.ToolResult{}, err
					}
					mu.Lock()
					replaceFileData = data
					res, exists := replaceResult[p.RequestID]
					if !exists {
						replaceCreated++
						res = json.RawMessage(`{"id":"c-once","started":[]}`)
						replaceResult[p.RequestID] = res
					}
					mu.Unlock()
					return adapter.ToolResult{Result: res}, nil
				}
				if p.ExternalRunID != "ext-e2e-1" || p.Key != adapter.KeyOf(runKey) {
					return adapter.ToolResult{}, fmt.Errorf("unexpected run identity: %+v", p)
				}

				mu.Lock()
				seenOps = append(seenOps, p.Op)
				mu.Unlock()

				switch p.Op {
				case "comment":
					if len(p.Files) == 2 {
						got := map[string][]byte{}
						for _, f := range p.Files {
							rc, err := ac.GetFile(ctx, f.ID)
							if err != nil {
								return adapter.ToolResult{}, err
							}
							b, err := io.ReadAll(rc)
							rc.Close()
							if err != nil {
								return adapter.ToolResult{}, err
							}
							got[f.Name] = b
						}
						mu.Lock()
						twoAttachFiles = got
						mu.Unlock()
					}
					return adapter.ToolResult{Result: json.RawMessage(`{"id":"c-1","started":[]}`)}, nil
				case "file":
					if err := ac.PutFile(ctx, dlOutID, strings.NewReader("DOWNLOADED-SPEC-PNG")); err != nil {
						return adapter.ToolResult{}, err
					}
					return adapter.ToolResult{
						Result: json.RawMessage(`{"name":"spec.png"}`),
						Files:  []adapter.ToolFile{{ID: dlOutID, Name: "spec.png", Size: 19}},
					}, nil
				case "attach":
					if len(p.Files) == 1 && p.Files[0].Name == "refuse.png" {
						return adapter.ToolResult{Refused: "Use gc-task comment --attach PATH."}, nil
					}
					if len(p.Files) != 1 || p.Files[0].Name != "a.png" {
						return adapter.ToolResult{}, fmt.Errorf("attach files = %+v", p.Files)
					}
					rc, err := ac.GetFile(ctx, p.Files[0].ID)
					if err != nil {
						return adapter.ToolResult{}, err
					}
					b, err := io.ReadAll(rc)
					rc.Close()
					if err != nil || string(b) != "PNG-BYTES-A" {
						return adapter.ToolResult{}, fmt.Errorf("attach body = %q, err=%v", b, err)
					}
					return adapter.ToolResult{Result: json.RawMessage(`{"uploaded":["a.png"]}`)}, nil
				default:
					res, _ := json.Marshal(map[string]any{"op": p.Op, "ok": true})
					return adapter.ToolResult{Result: res}, nil
				}
			}),
		},
	}

	adapterCtx, stopAdapter := context.WithCancel(context.Background())
	adapterDone := make(chan struct{})
	go func() {
		defer close(adapterDone)
		_ = ac.Run(adapterCtx)
	}()
	t.Cleanup(func() {
		stopAdapter()
		<-adapterDone
	})
	env.waitConnected(env.cur)

	opts := runOptions{
		baseURL:    env.apiSw.url(),
		token:      jobTok,
		cwd:        work,
		backoff:    []time.Duration{5 * time.Millisecond, 10 * time.Millisecond, 20 * time.Millisecond},
		retryLimit: 5 * time.Second,
	}

	// 1. Run every operation once, plus a comment with two attachments.
	allCommands := [][]string{
		{"show", "--children"},
		{"comments", "--threads"},
		{"comment", "--file", "reply.md"},
		{"comment", "--file", "reply.md", "--attach", "shots/a.png", "--attach", "shots/b.png"},
		{"outcome", "action", "--reason", "handed off"},
		{"history", "--active"},
		{"status", "in_review"},
		{"wake", "list"},
		{"wake", "get", "w-1"},
		{"wake", "off", "w-1"},
		{"wake", "check", "w-1", "--note", "still waiting"},
		{"wake", "create", "--instruction-file", "wake.md", "--after", "10m"},
		{"file", "att-1", "--to", "dl"},
		{"attach", "shots/a.png"},
		{"find", "login bug", "--closed"},
		{"find", "--projects"},
		{"ask", "--questions", "q.json", "--file", "reply.md"},
		{"people"},
		{"create", "--title", "Follow-up", "--file", "desc.md", "--attach", "shots/a.png"},
		{"doc", "find", "plan"},
	}

	for _, args := range allCommands {
		var out, errb bytes.Buffer
		code := run(context.Background(), args, opts, &out, &errb)
		if code != 0 || errb.Len() != 0 {
			t.Fatalf("gc-task %v: code=%d stderr=%q stdout=%q", args, code, errb.String(), out.String())
		}
		if !json.Valid(out.Bytes()) {
			t.Fatalf("gc-task %v: stdout is not valid JSON:\n%s", args, out.String())
		}
		if args[0] == "file" {
			var res struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Path != filepath.Join("dl", "spec.png") {
				t.Fatalf("file stdout = %q", out.String())
			}
			got, err := os.ReadFile(filepath.Join(work, "dl", "spec.png"))
			if err != nil || string(got) != "DOWNLOADED-SPEC-PNG" {
				t.Fatalf("downloaded file = %q, err=%v", got, err)
			}
		}
	}

	mu.Lock()
	if string(twoAttachFiles["a.png"]) != "PNG-BYTES-A" || string(twoAttachFiles["b.png"]) != "PNG-BYTES-B" {
		t.Fatalf("two attachments received by adapter = %q", twoAttachFiles)
	}
	for _, op := range []tasktool.Op{
		tasktool.Show, tasktool.Comments, tasktool.Comment, tasktool.Outcome,
		tasktool.History, tasktool.Status, tasktool.Wake, tasktool.File,
		tasktool.Attach, tasktool.Find, tasktool.Ask, tasktool.People, tasktool.Create,
		tasktool.Doc,
	} {
		if !slices.Contains(seenOps, string(op)) {
			t.Errorf("operation %q was not seen by adapter (%v)", op, seenOps)
		}
	}
	mu.Unlock()

	// Refused operation (409) stops at once with the broker/adapter sentence verbatim.
	var refOut, refErr bytes.Buffer
	if code := run(context.Background(), []string{"attach", "shots/refuse.png"}, opts, &refOut, &refErr); code != 1 || strings.TrimSpace(refErr.String()) != "Use gc-task comment --attach PATH." {
		t.Fatalf("refused attach: code=%d stdout=%q stderr=%q", code, refOut.String(), refErr.String())
	}

	// 2. Replace the broker mid-call (after adapter received the call and before its answer)
	// on a fresh run so the per-run 5-file limit is not exhausted by the operations above.
	env.cur.manager.EndRun(startedRun.ID)
	replaceKey := key.Key{Platform: "acme", Scope: "ws-1", Agent: "ag-1", Kind: key.KindTask, TaskID: "T-2"}
	replaceRun, err := env.cur.manager.StartRun(context.Background(), wire.RunRequest{
		Key:           replaceKey,
		Argv:          []string{"-p", "hi"},
		Cwd:           "/work/ws/p-acme/" + replaceKey.ID(),
		ExternalRunID: "ext-e2e-2",
		TaskTool:      true,
	})
	if err != nil {
		t.Fatalf("StartRun (replace): %v", err)
	}
	if !env.cur.manager.SetSession(replaceRun.ID, "sess-e2e-2") {
		t.Fatal("SetSession (replace) failed")
	}
	replaceOpts := opts
	replaceOpts.token = env.fs.jobTokenForRun(t, replaceRun.ID)

	replaceMode.Store(true)
	type runRes struct {
		code   int
		stdout string
		stderr string
	}
	resCh := make(chan runRes, 1)
	go func() {
		var out, errb bytes.Buffer
		code := run(context.Background(), []string{"comment", "--file", "replace.md", "--attach", "shots/replace.png"}, replaceOpts, &out, &errb)
		resCh <- runRes{code: code, stdout: out.String(), stderr: errb.String()}
	}()

	select {
	case <-gotFirstReplace:
	case early := <-resCh:
		t.Fatalf("gc-task exited before adapter received call: code=%d stdout=%q stderr=%q", early.code, early.stdout, early.stderr)
	case <-time.After(5 * time.Second):
		t.Fatal("adapter did not receive first comment call before broker replacement")
	}

	// Stop old broker and start a new Manager/Adapters/TaskToolService on the same state folder.
	b2 := env.replaceBroker()
	env.waitConnected(b2)
	release()

	var final runRes
	select {
	case final = <-resCh:
	case <-time.After(5 * time.Second):
		t.Fatal("gc-task did not finish after broker replacement")
	}
	if final.code != 0 || final.stderr != "" {
		t.Fatalf("after broker replacement: code=%d stderr=%q stdout=%q", final.code, final.stderr, final.stdout)
	}

	// gc-task prints exactly one JSON answer.
	dec := json.NewDecoder(strings.NewReader(final.stdout))
	var ans struct {
		ID string `json:"id"`
	}
	if err := dec.Decode(&ans); err != nil || ans.ID != "c-once" {
		t.Fatalf("answer = %+v (err=%v) raw=%q", ans, err, final.stdout)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		t.Fatalf("expected exactly one JSON document on stdout, got extra data: %q", final.stdout)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(replaceReqIDs) != 2 || replaceReqIDs[0] != replaceReqIDs[1] {
		t.Fatalf("adapter saw request_ids %v, want the same request_id two times", replaceReqIDs)
	}
	if replaceCreated != 1 {
		t.Fatalf("replaceCreated = %d, want 1", replaceCreated)
	}
	if string(replaceFileData) != "PNG-BYTES-REPLACE" {
		t.Fatalf("attachment bytes after broker replacement = %q, want PNG-BYTES-REPLACE", replaceFileData)
	}
}
