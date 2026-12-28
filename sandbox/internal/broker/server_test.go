package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

const testToken = "s3cret"

// fakeRuns is a RunService that hands out one prepared run.
type fakeRuns struct {
	mu    sync.Mutex
	run   Run
	err   error
	taken bool
	ended chan string
}

func (f *fakeRuns) StartRun(ctx context.Context, r wire.RunRequest) (Run, error) {
	if f.err != nil {
		return Run{}, f.err
	}
	return f.run, nil
}
func (f *fakeRuns) StartProbe(ctx context.Context, r wire.ProbeRequest) (Run, error) {
	if f.err != nil {
		return Run{}, f.err
	}
	return f.run, nil
}
func (f *fakeRuns) TakeRun(id string) (Run, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id != f.run.ID || f.taken {
		return Run{}, false
	}
	f.taken = true
	return f.run, true
}
func (f *fakeRuns) EndRun(id string) { f.ended <- id }

// RunKey: a run of a test that gives no key is a run of the page.
func (f *fakeRuns) RunKey(id string) (key.Key, bool) {
	k := f.run.Key
	if k.Platform == "" {
		k = key.Local("claude", "a1b2c3")
	}
	return k, id == f.run.ID
}

func (f *fakeRuns) SetState(string, string) {}

func (f *fakeRuns) Continues(string) bool { return true }

func (f *fakeRuns) SetSession(id, session string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.run.Session = session
	return true
}

func (f *fakeRuns) AttachRun(_ context.Context, id string) (Run, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.run, id == f.run.ID && f.run.Session != "", nil
}

func postRun(t *testing.T, url, token string, body any) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	rq, _ := http.NewRequest("POST", url+"/v1/runs", bytes.NewReader(b))
	if token != "" {
		rq.Header.Set("X-GC-Token", token)
	}
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// postRunKeep is postRun with the broker token, and the body stays open.
func postRunKeep(t *testing.T, url string, body any) *http.Response {
	t.Helper()
	b, _ := json.Marshal(body)
	rq, _ := http.NewRequest("POST", url+"/v1/runs", bytes.NewReader(b))
	rq.Header.Set("X-GC-Token", testToken)
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestRunsRequiresToken(t *testing.T) {
	fr := &fakeRuns{run: Run{ID: "r1"}, ended: make(chan string, 1)}
	srv := httptest.NewServer(NewServer(fr, testToken).Handler())
	defer srv.Close()
	for _, tok := range []string{"", "wrong"} {
		if resp := postRun(t, srv.URL, tok, wire.RunRequest{}); resp.StatusCode != 401 {
			t.Fatalf("token %q: status %d", tok, resp.StatusCode)
		}
	}
	resp, err := http.Get(srv.URL + "/v1/runs/r1/stream")
	if err != nil || resp.StatusCode != 401 {
		t.Fatalf("stream without token: %v %v", resp, err)
	}
	if resp := postRun(t, srv.URL, testToken, wire.RunRequest{}); resp.StatusCode != 201 {
		t.Fatalf("valid token: status %d", resp.StatusCode)
	}
}

func TestRunsMountError(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	srv := httptest.NewServer(NewServer(m, testToken).Handler())
	defer srv.Close()
	if resp := postRun(t, srv.URL, testToken, req("/etc/x")); resp.StatusCode != 400 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	b, _ := json.Marshal(req("/work/ws/a/b/workdir"))
	rq, _ := http.NewRequest("POST", srv.URL+"/v1/runs", bytes.NewReader(b))
	rq.Header.Set("X-GC-Token", testToken)
	resp, err := http.DefaultClient.Do(rq)
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("good request: %v %v", resp, err)
	}
	var rr struct {
		RunID string `json:"run_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&rr)
	resp.Body.Close()
	if rr.RunID == "" {
		t.Fatal("no run_id")
	}
}

type execdSeen struct {
	mu       sync.Mutex
	ptyBody  map[string]string
	query    string
	header   http.Header
	frames   []string
	gotFrame chan string
}

func (e *execdSeen) add(s string) {
	e.mu.Lock()
	e.frames = append(e.frames, s)
	e.mu.Unlock()
	e.gotFrame <- s
}

// fakeExecd serves POST /pty and the pipe WebSocket; script runs on the server side of the WS.
func fakeExecd(t *testing.T, seen *execdSeen, script func(c *ws.Conn)) *httptest.Server {
	up := ws.Upgrader{Subprotocols: []string{"opensandbox-pty"}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /proxy/44772/pty", func(w http.ResponseWriter, r *http.Request) {
		seen.mu.Lock()
		_ = json.NewDecoder(r.Body).Decode(&seen.ptyBody)
		seen.mu.Unlock()
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"session_id":"s1"}`))
	})
	mux.HandleFunc("GET /proxy/44772/pty/s1/ws", func(w http.ResponseWriter, r *http.Request) {
		seen.mu.Lock()
		seen.query = r.URL.RawQuery
		seen.header = r.Header.Clone()
		seen.mu.Unlock()
		c, err := up.Upgrade(w, r)
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.WriteMessage(ws.TextMessage, []byte(`{"type":"connected","session_id":"s1","mode":"pipe"}`))
		script(c)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func readFrames(c *ws.Conn, seen *execdSeen) {
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			return
		}
		if mt == ws.BinaryMessage {
			seen.add("bin:" + string(b))
		} else {
			seen.add("text:" + string(b))
		}
	}
}

func waitFrame(t *testing.T, seen *execdSeen, want string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case f := <-seen.gotFrame:
			if f == want {
				return
			}
		case <-deadline:
			seen.mu.Lock()
			defer seen.mu.Unlock()
			t.Fatalf("execd never got %q; got %q", want, seen.frames)
		}
	}
}

func relaySetup(t *testing.T, script func(c *ws.Conn), seen *execdSeen) (*fakeRuns, *ws.Conn) {
	t.Helper()
	ex := fakeExecd(t, seen, script)
	ep := Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772", Header: http.Header{"X-Execd-Access-Token": {"etok"}}}
	fr := &fakeRuns{run: Run{ID: "r1", SandboxID: "sb-1", Command: "exec claude", Endpoint: ep}, ended: make(chan string, 1)}
	srv := httptest.NewServer(NewServer(fr, testToken).Handler())
	t.Cleanup(srv.Close)
	d := ws.Dialer{Subprotocols: []string{wire.Subprotocol}}
	c, resp, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/runs/r1/stream", http.Header{"X-GC-Token": {testToken}})
	if err != nil {
		t.Fatalf("dial: %v %v", err, resp)
	}
	t.Cleanup(func() { c.Close() })
	if c.Subprotocol() != wire.Subprotocol {
		t.Fatalf("subprotocol %q", c.Subprotocol())
	}
	return fr, c
}

func TestRelayPassesFramesAndStdinClose(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 16)}
	release := make(chan struct{})
	fr, c := relaySetup(t, func(ec *ws.Conn) {
		go readFrames(ec, seen)
		<-release
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Replay, 0, 0, 0, 0, 0, 0, 0, 0}, "old"...))
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, "out"...))
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stderr}, "err"...))
		_ = ec.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":3}`))
		time.Sleep(200 * time.Millisecond)
	}, seen)

	if err := c.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdin}, "hello"...)); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteMessage(ws.TextMessage, []byte(`{"type":"stdin_close"}`)); err != nil {
		t.Fatal(err)
	}
	waitFrame(t, seen, "bin:\x00hello")
	waitFrame(t, seen, `text:{"type":"stdin_close"}`)
	close(release)

	var got []string
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			break
		}
		if mt == ws.BinaryMessage {
			got = append(got, "bin:"+string(b))
		} else {
			got = append(got, "text:"+string(b))
		}
	}
	want := []string{"bin:\x01old", "bin:\x01out", "bin:\x02err", `text:{"type":"exit","exit_code":3}`}
	var data []string
	for _, g := range got {
		if strings.HasPrefix(g, "bin:") || strings.Contains(g, `"exit"`) {
			data = append(data, g)
		}
	}
	if strings.Join(data, "|") != strings.Join(want, "|") {
		t.Fatalf("shim got %q", got)
	}
	seen.mu.Lock()
	if seen.query != "pty=0" || seen.header.Get("X-EXECD-ACCESS-TOKEN") != "etok" || seen.ptyBody["command"] != "exec claude" {
		t.Fatalf("execd saw query=%q header=%v body=%v", seen.query, seen.header, seen.ptyBody)
	}
	seen.mu.Unlock()
	select {
	case id := <-fr.ended:
		if id != "r1" {
			t.Fatal(id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("EndRun not called")
	}
}

func TestRelayShimDisconnectSendsSIGTERM(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 16)}
	fr, c := relaySetup(t, func(ec *ws.Conn) {
		for {
			mt, b, err := ec.ReadMessage()
			if err != nil {
				return
			}
			if mt == ws.TextMessage {
				seen.add("text:" + string(b))
				if strings.Contains(string(b), "SIGTERM") {
					_ = ec.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":143}`))
					return
				}
			}
		}
	}, seen)
	// Wait until the relay is connected to execd (connected frame reaches the shim).
	_, _, _ = c.ReadMessage()
	c.Close()
	waitFrame(t, seen, `text:{"type":"signal","signal":"SIGTERM"}`)
	select {
	case <-fr.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("EndRun not called")
	}
}

func TestRelayExecdGoneSendsError(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 16)}
	_, c := relaySetup(t, func(ec *ws.Conn) {}, seen)
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			t.Fatal("closed without error frame")
		}
		if mt != ws.TextMessage {
			continue
		}
		var f wire.TextFrame
		_ = json.Unmarshal(b, &f)
		if f.Type == "error" {
			return
		}
		if f.Type == "exit" {
			t.Fatal("fake exit frame")
		}
	}
}

func TestStreamUnknownRun(t *testing.T) {
	fr := &fakeRuns{run: Run{ID: "r1"}, ended: make(chan string, 1)}
	srv := httptest.NewServer(NewServer(fr, testToken).Handler())
	defer srv.Close()
	rq, _ := http.NewRequest("GET", srv.URL+"/v1/runs/nope/stream", nil)
	rq.Header.Set("X-GC-Token", testToken)
	resp, err := http.DefaultClient.Do(rq)
	if err != nil || resp.StatusCode != 404 {
		t.Fatalf("%v %v", resp, err)
	}
}

func TestOldShimKeepsItsAgent(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	m.cfg.JobsURL = "http://192.168.215.1:18081"
	m.Jobs = &JobService{}
	m.JobAgents = AgentSet([]string{"My Agent"})
	var cancelWS, cancelID string
	w := &limitWaker{cancel: func(_ context.Context, ws, task string) error {
		cancelWS, cancelID = ws, task
		return nil
	}}
	ps := NewPlatforms(w)
	l := &LimitService{Platforms: ps, Now: func() time.Time { return limitT0 }}

	s := NewServer(m, testToken)
	s.Limits = l
	s.Platforms = ps
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// Old claude-shim JSON: no platform, no agent_name, no external_run_id.
	raw := `{
		"key": {"workspace_id": "ws1", "agent_id": "ag1", "kind": "issue", "parent_id": "iss1"},
		"argv": ["-p", "hi"],
		"env": {"MULTICA_AGENT_NAME": "My Agent", "MULTICA_TASK_ID": "task-99", "CLAUDE_CONFIG_DIR": "/work/claude/ag1"},
		"cwd": "/work/ws/a/b/workdir",
		"paths": ["/work/ws/a/b/workdir"]
	}`
	postRaw := func(body string) *http.Response {
		rq, _ := http.NewRequest("POST", ts.URL+"/v1/runs", strings.NewReader(body))
		rq.Header.Set("X-GC-Token", testToken)
		resp, err := http.DefaultClient.Do(rq)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := postRaw(raw)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("first run: status %d", resp.StatusCode)
	}
	var rr struct {
		RunID string `json:"run_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&rr)
	resp.Body.Close()
	if rr.RunID == "" {
		t.Fatal("empty run_id")
	}

	env := fs.uploads[len(fs.uploads)-1].data
	if !strings.Contains(env, "GH_TOKEN='gh-tok'") {
		t.Fatalf("old shim did not get the GitHub token of its agent:\n%s", env)
	}
	tok := regexp.MustCompile(`GC_JOBS_TOKEN='([0-9a-f]+)'`).FindStringSubmatch(env)
	if tok == nil {
		t.Fatalf("no GC_JOBS_TOKEN:\n%s", env)
	}
	if g, err := m.Jobs.GrantOf(tok[1]); err != nil || g.NoMacOS || g.AgentName != "My Agent" {
		t.Fatalf("old shim macOS job grant: %+v %v", g, err)
	}
	m.EndRun(rr.RunID)

	// Hit the usage limit for this key; the next refused run must trigger CancelTask.
	k := key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "iss1"}
	l.Hit(k, "claude", "5-hour limit", limitT0.Add(time.Hour))
	resp2 := postRaw(raw)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("refused run: status %d", resp2.StatusCode)
	}
	if cancelWS != "ws1" || cancelID != "task-99" {
		t.Fatalf("cancel call: ws=%q task=%q", cancelWS, cancelID)
	}
}

func TestRunRequestUsesAgentNameAndExternalRunID(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	m.cfg.JobsURL = "http://192.168.215.1:18081"
	m.Jobs = &JobService{}
	m.JobAgents = AgentSet([]string{"My Agent"})
	var cancelWS, cancelID string
	w := &limitWaker{cancel: func(_ context.Context, ws, task string) error {
		cancelWS, cancelID = ws, task
		return nil
	}}
	ps := NewPlatforms(w)
	l := &LimitService{Platforms: ps, Now: func() time.Time { return limitT0 }}

	s := NewServer(m, testToken)
	s.Limits = l
	s.Platforms = ps
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	// New format: agent_name and external_run_id set, no MULTICA_* in env.
	raw := `{
		"key": {"platform": "multica", "workspace_id": "ws1", "agent_id": "ag1", "kind": "issue", "parent_id": "iss1"},
		"agent_name": "My Agent",
		"external_run_id": "run-42",
		"argv": ["-p", "hi"],
		"env": {"CLAUDE_CONFIG_DIR": "/work/claude/ag1"},
		"cwd": "/work/ws/a/b/workdir",
		"paths": ["/work/ws/a/b/workdir"]
	}`
	postRaw := func(body string) *http.Response {
		rq, _ := http.NewRequest("POST", ts.URL+"/v1/runs", strings.NewReader(body))
		rq.Header.Set("X-GC-Token", testToken)
		resp, err := http.DefaultClient.Do(rq)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	resp := postRaw(raw)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("first run: status %d", resp.StatusCode)
	}
	var rr struct {
		RunID string `json:"run_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&rr)
	resp.Body.Close()

	env := fs.uploads[len(fs.uploads)-1].data
	if !strings.Contains(env, "GH_TOKEN='gh-tok'") {
		t.Fatalf("missing agent GH_TOKEN:\n%s", env)
	}
	tok := regexp.MustCompile(`GC_JOBS_TOKEN='([0-9a-f]+)'`).FindStringSubmatch(env)
	if tok == nil {
		t.Fatalf("no GC_JOBS_TOKEN:\n%s", env)
	}
	if g, err := m.Jobs.GrantOf(tok[1]); err != nil || g.NoMacOS || g.AgentName != "My Agent" {
		t.Fatalf("macOS job grant: %+v %v", g, err)
	}
	m.EndRun(rr.RunID)

	k := key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "iss1"}
	l.Hit(k, "claude", "5-hour limit", limitT0.Add(time.Hour))
	resp2 := postRaw(raw)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("refused run: status %d", resp2.StatusCode)
	}
	if cancelWS != "ws1" || cancelID != "run-42" {
		t.Fatalf("cancel call: ws=%q task=%q", cancelWS, cancelID)
	}
}
