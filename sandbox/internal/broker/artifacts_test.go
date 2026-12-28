package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// fakeArtifacts plays the daemon of Open Artifacts.
type fakeArtifacts struct {
	t     *testing.T
	srv   *httptest.Server
	conns chan *harnessConn

	mu    sync.Mutex
	calls []string // method, and the parameters
	inbox []json.RawMessage
}

func (f *fakeArtifacts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/__harness" {
		w.Header().Set("X-Host", r.Host)
		w.Header().Set("X-Cookie", r.Header.Get("Cookie"))
		w.Header().Set("X-Auth", r.Header.Get("Authorization"))
		if r.URL.Path == "/api/open-artifacts.artifacts" {
			fmt.Fprint(w, `{"artifacts":[
				{"id":"art_1","title":"Old","type":"page","updatedAt":"2026-12-25T10:00:00.000Z","contentAt":null,"owner":null},
				{"id":"art_2","title":"New","type":"docs","updatedAt":"2026-12-25T10:00:00.000Z","contentAt":"2026-12-25T11:00:00.000Z","owner":{"session":"task.local.claude.t1","working":true},"requests":[{"state":"waiting"},{"state":"handled"}]}]}`)
			return
		}
		fmt.Fprint(w, "page of "+r.URL.Path)
		return
	}
	if r.Host != "127.0.0.1:3200" {
		http.Error(w, "Misdirected request", 421)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"open-artifacts-harness"}})
	if err != nil {
		f.t.Error(err)
		return
	}
	c := &harnessConn{ws: ws, ctx: r.Context(), wait: map[string]chan rpcMessage{}}
	for {
		_, b, err := ws.Read(r.Context())
		if err != nil {
			return
		}
		var m rpcMessage
		if err := json.Unmarshal(b, &m); err != nil {
			f.t.Error(err)
		}
		if m.Method == "" {
			c.mu.Lock()
			ch := c.wait[string(m.ID)]
			c.mu.Unlock()
			ch <- m
			continue
		}
		f.mu.Lock()
		f.calls = append(f.calls, m.Method+" "+string(m.Params))
		result := json.RawMessage(`{}`)
		switch m.Method {
		case "hello":
			result = json.RawMessage(`{"daemon":"0.36.0"}`)
		case "tools.call":
			// As the real daemon: the messages that wait go into the answer.
			result = json.RawMessage(fmt.Sprintf(`{"view_url":"http://127.0.0.1:3200/a/art_1","messages":%d}`, len(f.inbox)))
			f.inbox = nil
		case "inbox.take":
			result, _ = json.Marshal(map[string]any{"messages": f.inbox})
			f.inbox = nil
		case "inbox.return":
			var p struct{ Messages []json.RawMessage }
			_ = json.Unmarshal(m.Params, &p)
			f.inbox = append(f.inbox, p.Messages...)
		}
		f.mu.Unlock()
		_ = c.send(r.Context(), rpcMessage{ID: m.ID, Result: result})
		if m.Method == "hello" {
			f.conns <- c
		}
	}
}

func (f *fakeArtifacts) log() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, "\n")
}

func (f *fakeArtifacts) waiting() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.inbox)
}

func startArtifacts(t *testing.T) (*ArtifactService, *fakeArtifacts, *harnessConn) {
	t.Helper()
	f := &fakeArtifacts{t: t, conns: make(chan *harnessConn, 4)}
	f.srv = httptest.NewServer(f)
	dir := t.TempDir()
	info := filepath.Join(dir, "daemon.json")
	if err := os.WriteFile(info, []byte(`{"port":3200,"token":"daemon-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &ArtifactService{Agents: []string{"all"}, URL: f.srv.URL, InfoFile: info, WorkRoot: dir, PageURL: "http://localhost:3200", Log: t.Logf}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; f.srv.Close() })
	c := <-f.conns
	until(t, "the connection", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.conn != nil })
	return s, f, c
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no " + what)
}

var taskT1 = key.Local("claude", "t1")

func wakeOf(k key.Key, from, reason string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"session": artifactSession(k), "text": "Make it green. http://127.0.0.1:3200/a/art_1",
		"source": map[string]any{"reason": reason, "from": map[string]string{"kind": from}}})
	return b
}

func deliver(t *testing.T, c *harnessConn, m json.RawMessage) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var out struct{ Status string }
	if err := c.call(ctx, "wake.deliver", m, &out); err != nil {
		t.Fatal(err)
	}
	return out.Status
}

func TestArtifactSessionNames(t *testing.T) {
	k, ok := keyOfSession(artifactSession(taskT1))
	if !ok || k != taskT1 {
		t.Errorf("%+v %t", k, ok)
	}
	for _, bad := range []string{"", "a.b.c", "task.local.claude.t1.x", "task.local.claude.", "task.lo/cal.claude.t1"} {
		if _, ok := keyOfSession(bad); ok {
			t.Errorf("%q is a key", bad)
		}
	}
}

// The words of the owner on a page continue the task that made the artifact.
func TestArtifactPageContinuesTheTask(t *testing.T) {
	s, _, c := startArtifacts(t)
	var specs []PageRunSpec
	known := true
	s.StartTask = func(p PageRunSpec) (PageRunView, error) {
		if p.Continue && !known {
			return PageRunView{}, errNoTask
		}
		specs = append(specs, p)
		return PageRunView{}, nil
	}
	if got := deliver(t, c, wakeOf(taskT1, "owner", "request")); got != "resumed" {
		t.Fatal(got)
	}
	p := specs[0]
	if p.Task != "t1" || !p.Continue || p.From != fromArtifact || !strings.Contains(p.Prompt, "Make it green. http://localhost:3200/a/art_1") {
		t.Errorf("%+v", p)
	}
	// The broker does not have the task in its list any more.
	known = false
	if got := deliver(t, c, wakeOf(taskT1, "owner", "comment")); got != "resumed" {
		t.Fatal(got)
	}
	if p := specs[1]; p.Task != "t1" || p.Program != "claude" || p.Continue || !p.Resume {
		t.Errorf("%+v", p)
	}
	// No other sender starts a run.
	for _, m := range []json.RawMessage{wakeOf(taskT1, "shared", "comment"), wakeOf(taskT1, "system", "request"), wakeOf(taskT1, "owner", "task"), []byte(`{"session":"x","source":{"reason":"request","from":{"kind":"owner"}}}`)} {
		if got := deliver(t, c, m); got != "held" {
			t.Errorf("%s: %s", m, got)
		}
	}
	if len(specs) != 2 {
		t.Errorf("%d runs", len(specs))
	}
	// A faulty page cannot start runs with no end.
	for range artifactRunsMax - 2 {
		deliver(t, c, wakeOf(taskT1, "owner", "request"))
	}
	if got := deliver(t, c, wakeOf(taskT1, "owner", "request")); got != "failed" || len(specs) != artifactRunsMax {
		t.Errorf("%s after %d runs", got, len(specs))
	}
}

type fakePageIssues struct {
	noPlatform
	got []string
}

func (*fakePageIssues) Name() string { return key.PlatformMultica }
func (*fakePageIssues) Has(kind key.Kind, c adapter.Capability) bool {
	return kind == key.KindIssue && c == adapter.CapWake
}
func (*fakePageIssues) On() bool { return true }
func (f *fakePageIssues) Wake(_ context.Context, k key.Key, e WakeEvent) error {
	f.got = append(f.got, k.Scope+" "+k.TaskID+" "+k.Agent+" "+e.Text)
	if e.Done != nil {
		e.Done()
	}
	return nil
}

func TestArtifactPageContinuesTheIssue(t *testing.T) {
	s, _, c := startArtifacts(t)
	w := &fakePageIssues{}
	s.Platforms = NewPlatforms(w)
	k := key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"}
	if got := deliver(t, c, wakeOf(k, "owner", "comment")); got != "resumed" || len(w.got) != 1 || !strings.HasPrefix(w.got[0], "ws1 i1 a1 ") {
		t.Errorf("%s %q", got, w.got)
	}
	s.Agents = []string{"a2"}
	if got := deliver(t, c, wakeOf(k, "owner", "comment")); got != "held" || len(w.got) != 1 {
		t.Errorf("an agent with no artifacts: %s %q", got, w.got)
	}
}

// A message that comes while the agent works waits for the end of the run.
func TestArtifactMessageWaitsForTheRun(t *testing.T) {
	s, f, c := startArtifacts(t)
	var mu sync.Mutex
	active, tries, prompt := true, 0, ""
	s.Active = func(key.Key) bool { mu.Lock(); defer mu.Unlock(); return active }
	s.StartTask = func(p PageRunSpec) (PageRunView, error) {
		mu.Lock()
		defer mu.Unlock()
		if tries++; tries < 3 { // the task ends a moment after its run
			return PageRunView{}, taskRunsNow
		}
		prompt = p.Prompt
		return PageRunView{}, nil
	}
	if got := deliver(t, c, wakeOf(taskT1, "owner", "request")); got != "held" {
		t.Fatal(got)
	}
	f.inbox = []json.RawMessage{wakeOf(taskT1, "owner", "request"), wakeOf(taskT1, "system", "task")}
	s.RunEnded(taskT1) // no artifact in the folder: nothing to do
	mt, err := s.Mount(taskT1)
	if err != nil || mt.SubPath != "artifacts/"+taskT1.ID() || mt.MountPath != filepath.Join(s.WorkRoot, "artifacts", taskT1.ID()) {
		t.Fatalf("%+v %v", mt, err)
	}
	if err := os.WriteFile(filepath.Join(mt.MountPath, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	active = false
	mu.Unlock()
	s.RunEnded(taskT1)
	until(t, "run", func() bool { mu.Lock(); defer mu.Unlock(); return prompt != "" })
	if n := strings.Count(prompt, "Make it green."); n != 1 {
		t.Errorf("%d messages in %q", n, prompt)
	}
	if !strings.Contains(f.log(), `"status":"idle"`) {
		t.Error(f.log())
	}
}

// When no run can start, the messages go back to the daemon.
func TestArtifactMessageGoesBack(t *testing.T) {
	s, f, _ := startArtifacts(t)
	s.StartTask = func(PageRunSpec) (PageRunView, error) { return PageRunView{}, errors.New("no") }
	f.inbox = []json.RawMessage{wakeOf(taskT1, "owner", "request")}
	s.deliverWaiting(taskT1)
	if f.waiting() != 1 {
		t.Errorf("%d messages wait", f.waiting())
	}
}

func TestArtifactToolCalls(t *testing.T) {
	s, f, _ := startArtifacts(t)
	s.Jobs = &JobService{}
	token := s.Jobs.Grant(JobGrant{Key: taskT1})
	mux := http.NewServeMux()
	s.routes(mux)
	do := func(tool, tok, body string) (int, string) {
		r := httptest.NewRequest("POST", artifactsPrefix+tool, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	code, body := do("Artifact", token, `{"action":"publish","title":"T","open":"now"}`)
	if code != 200 || !strings.Contains(body, `"http://localhost:3200/a/art_1"`) {
		t.Fatalf("%d %s", code, body)
	}
	// The words of the owner do not go into an answer that the agent can miss.
	f.mu.Lock()
	f.inbox = []json.RawMessage{wakeOf(taskT1, "owner", "request")}
	f.mu.Unlock()
	if _, body := do("Artifact", token, `{"action":"list"}`); !strings.Contains(body, `"messages":0`) || f.waiting() != 1 {
		t.Errorf("%s, %d wait", body, f.waiting())
	}
	log := f.log()
	for _, want := range []string{`"caller":{"session":"task.local.claude.t1","workspace":"` + s.workspace(taskT1) + `"}`, `"open":"never"`, `session.attach`} {
		if !strings.Contains(log, want) {
			t.Errorf("no %s in %s", want, log)
		}
	}
	if strings.Contains(body, "daemon-token") {
		t.Error("the token of the daemon goes to the agent")
	}
	for _, c := range []struct {
		tool, token, body string
		code              int
	}{
		{"Artifact", "bad", `{}`, 401},
		{"Shell", token, `{}`, 404},
		{"Artifact", token, `[]`, 400},
		{"Artifact", token, `{"action":"share"}`, 403},
		{"Artifact", token, `{"action":"import"}`, 403},
		{"ArtifactComments", token, `{"action":"wait"}`, 403},
	} {
		if code, body := do(c.tool, c.token, c.body); code != c.code {
			t.Errorf("%+v: %d %s", c, code, body)
		}
	}
	s.Agents = []string{"other"}
	if code, _ := do("Artifact", token, `{}`); code != 403 {
		t.Errorf("an agent with no access: %d", code)
	}
}

func TestArtifactGate(t *testing.T) {
	s, _, _ := startArtifacts(t)
	a := &Admin{Artifacts: s, PageURL: "http://localhost:3200", Portal: testPortal()}
	a.init()
	h := AdminHandler(a, "owner-key")
	api := &adminAPI{a: a, key: "owner-key", now: time.Now}
	cookie := "broker_session_3200=" + api.sessions().New("A browser", time.Hour)
	get := func(host, path, cookies string, head ...string) *http.Response {
		r := httptest.NewRequest("GET", "http://"+host+path, nil)
		if cookies != "" {
			r.Header.Set("Cookie", cookies)
		}
		for i := 0; i+1 < len(head); i += 2 {
			r.Header.Set(head[i], head[i+1])
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Result()
	}
	r := get("localhost:3200", "/a/art_1", cookie+"; broker_session=old; broker_session_3300=other; lang=en")
	if r.StatusCode != 200 || r.Header.Get("X-Host") != "localhost:3200" || r.Header.Get("X-Cookie") != "lang=en" {
		t.Errorf("with a session: %d %v", r.StatusCode, r.Header)
	}
	r = get("localhost:3200", "/a/art_1", "")
	if b, _ := io.ReadAll(r.Body); r.StatusCode != 401 || strings.Contains(string(b), "page of") || !strings.Contains(string(b), "http://localhost:3200/") {
		t.Errorf("with no session: %d %s", r.StatusCode, b)
	}
	for _, p := range []string{"/api/open-artifacts.artifacts", "/a/art_1"} {
		if r = get("localhost:3200", p, "broker_session_3200=1.bad"); r.StatusCode != 401 {
			t.Errorf("%s with a bad session: %d", p, r.StatusCode)
		}
	}
	// A link from a different site: the page opens itself one time more.
	r = get("localhost:3200", "/a/art_1", "", "Sec-Fetch-Site", "cross-site", "Sec-Fetch-Dest", "document")
	if r.StatusCode != 200 || r.Header.Get("Refresh") != "0" || r.Header.Get("X-Host") != "" {
		t.Errorf("from a different site: %d %v", r.StatusCode, r.Header)
	}
	for _, c := range []struct {
		host, path, to string
		code           int
	}{
		{"127.0.0.1:3200", "/a/art_1?x=1", "http://localhost:3200/a/art_1?x=1", 307},
		{"localhost:3200", "/", "", 200},
		{"evil.example:3200", "/", "", 200}, // the portal has other names on a network
		{"localhost:3200", "/__harness", "", 404},
		{"localhost:3200", "/mcp", "", 404},
		{"x.frame.localhost:3200", "/mcp", "", 404},
		{"x.type.localhost:3200", "/__harness/x", "", 404},
		{"x.type.localhost:3200", "/a/../MCP/", "", 404},
		{"x.frame.localhost:3200", "/mcp-notes.html", "", 200},
		{"evil.example:3200", "/a/art_1", "", 421},
		{"localhost.evil.example", "/a/art_1", "", 421},
	} {
		r := get(c.host, c.path, cookie)
		if r.StatusCode != c.code || r.Header.Get("Location") != c.to {
			t.Errorf("%s%s: %d %q", c.host, c.path, r.StatusCode, r.Header.Get("Location"))
		}
	}
	// The portal and the artifacts have one address. Each path has one owner.
	if r = get("localhost:3200", "/", cookie); r.Header.Get("X-Host") != "" || !strings.Contains(r.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("the portal: %v", r.Header)
	}
	if r = get("localhost:3200", "/api/artifacts", cookie); r.StatusCode != 200 || r.Header.Get("X-Host") != "" {
		t.Errorf("the API of the portal: %d %v", r.StatusCode, r.Header)
	}
	r = get("localhost:3200", "/", cookie, "Referer", "http://localhost:3200/a/art_1")
	if r.StatusCode != 303 || r.Header.Get("Location") != "/?from=artifact#artifacts" {
		t.Errorf("home from an artifact: %d %v", r.StatusCode, r.Header)
	}
	// The browser sends the same referrer to the new address.
	if r = get("localhost:3200", "/?from=artifact", cookie, "Referer", "http://localhost:3200/a/art_1"); r.StatusCode != 200 {
		t.Errorf("home, after the redirect: %d %v", r.StatusCode, r.Header)
	}
	// The name of an agent's page never shows the portal.
	for _, p := range []string{"/", "/assets/index-a1.js", "/api/state"} {
		if r = get("art_1.frame.localhost:3200", p, ""); r.Header.Get("X-Host") != "art_1.frame.localhost:3200" {
			t.Errorf("a frame at %s: %d %v", p, r.StatusCode, r.Header)
		}
	}
	// The parts with their own origin have an address that nobody can guess.
	r = get("art_1.frame.localhost:3200", "/index.html", cookie, "Authorization", "Bearer x")
	if r.StatusCode != 200 || r.Header.Get("X-Host") != "art_1.frame.localhost:3200" || r.Header.Get("X-Cookie") != "" || r.Header.Get("X-Auth") != "" {
		t.Errorf("a frame: %d %v", r.StatusCode, r.Header)
	}
}

func TestArtifactList(t *testing.T) {
	s, _, _ := startArtifacts(t)
	list, err := s.List(context.Background())
	if err != nil || len(list) != 2 {
		t.Fatalf("%v %v", list, err)
	}
	if v := list[0]; v.Title != "New" || v.Task != "t1" || v.Kind != "task" || !v.Working || v.Waiting != 1 || v.URL != "http://localhost:3200/a/art_2" {
		t.Errorf("%+v", v)
	}
}

func TestArtifactsOff(t *testing.T) {
	var s *ArtifactService
	if s.On() || s.OnFor(testKey) || (&ArtifactService{Agents: []string{"all"}}).On() {
		t.Error("on")
	}
	s.RunStarted(taskT1) // the manager calls these with no service
	s.RunEnded(taskT1)
}

// A page at a different port of localhost gets the cookie of the portal in its requests. It
// can still not change an artifact.
func TestArtifactGateRefusesAnotherOrigin(t *testing.T) {
	s, _, _ := startArtifacts(t)
	a := &Admin{Artifacts: s, PageURL: "http://localhost:3200", Portal: testPortal()}
	a.init()
	h := AdminHandler(a, "owner-key")
	api := &adminAPI{a: a, key: "owner-key", now: time.Now}
	cookie := "broker_session_3200=" + api.sessions().New("A browser", time.Hour)
	for site, code := range map[string]int{"same-origin": 200, "same-site": 403, "cross-site": 403} {
		r := httptest.NewRequest("POST", "http://localhost:3200/api/open-artifacts.comments", strings.NewReader("{}"))
		r.Header.Set("Cookie", cookie)
		r.Header.Set("Sec-Fetch-Site", site)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code || (code == 403) != (w.Header().Get("X-Host") == "") {
			t.Errorf("%s: %d %v, want %d", site, w.Code, w.Header(), code)
		}
	}
}
