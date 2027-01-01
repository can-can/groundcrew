package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// ownFix is a broker with the API of the own agents: a real portal, job service and
// connector gate, with a connector, Macs and sandboxes that are not real.
type ownFix struct {
	t     *testing.T
	a     *Admin
	o     *OwnAPI
	jobs  *JobService
	exec  *blockExec
	sb    *fakeSandboxes
	conn  *fakeConnectorAdmin
	page  *pageFix
	root  string // the work volume
	stop  chan struct{}
	now   time.Time
	ran   []string // what the connector ran
	mu    sync.Mutex
	macs  int
	linux int
}

const ownTaskName = "own/rep gc-11"

func newOwnFix(t *testing.T) *ownFix {
	t.Helper()
	f := &ownFix{t: t, root: t.TempDir(), stop: make(chan struct{}), sb: &fakeSandboxes{}, macs: 2, linux: 1, now: time.Now()}
	m, _ := newTestManager(t, f.sb)
	m.cfg.WorkRoot = f.root
	pool, _, _ := newTwoHostPool(t)
	f.exec = newBlockExec()
	agents := &OwnAgents{File: filepath.Join(t.TempDir(), "own-agents.json"), Now: f.clock}
	platforms := NewPlatforms(agents.Platform(f.root))
	f.jobs = &JobService{Pool: pool, Exec: f.exec.exec, Tick: 5 * time.Millisecond, WorkRoot: f.root, Platforms: platforms, GHToken: func(key.Key, string, string) string { return "g" }, Runner: NewTestRunner([]byte("x"))}
	admin, conn, _ := newConnectorAdmin(t)
	conn.conns = append(conn.conns, map[string]any{"service": "linear", "connectionName": "default", "profile": map[string]any{"displayName": "Team A"}})
	f.conn = conn
	runtime := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.ran = append(f.ran, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/apps" {
			_, _ = io.WriteString(w, `{"success":true,"data":[{"service":"linear"},{"service":"hackernews"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"success":true,"data":{"title":"The app stops"}}`)
	}))
	t.Cleanup(runtime.Close)
	tok := filepath.Join(t.TempDir(), "tok")
	must(t, os.WriteFile(tok, []byte("rt-secret\n"), 0o600))
	f.a = &Admin{M: m, Portal: testPortal(), PageURL: "http://localhost:3200", Connectors: admin, Jobs: f.jobs, Platforms: platforms}
	f.a.Watch(m)
	f.o = &OwnAPI{Agents: agents, Jobs: f.jobs, Connector: &ConnectorService{Jobs: f.jobs, Agents: []string{"all"}, BaseURL: runtime.URL, TokenFile: tok, Admin: admin},
		PageURL: "http://localhost:3200", WorkRoot: f.root, UID: os.Getuid(), GID: os.Getgid(), Stopping: f.stop,
		Machines: func() (int, int) { return f.macs, f.linux }}
	f.o.pairs.Now = f.clock
	agents.Ended = f.o.EndedIn(m.Code)
	f.a.Own = f.o
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.jobs.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; f.jobs.Drain() })
	srv := httptest.NewUnstartedServer(NewAdminAPI(f.a, false).Handler())
	srv.Config.ReadTimeout = 150 * time.Millisecond // as the portal, but shorter
	srv.Start()
	t.Cleanup(srv.Close)
	f.page = &pageFix{t: t, a: f.a, url: srv.URL}
	return f
}

func (f *ownFix) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *ownFix) later(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

// send sends a request as api.sh does.
func (f *ownFix) send(method, path, tok string, body io.Reader, head ...string) (*http.Response, string) {
	f.t.Helper()
	rq, err := http.NewRequest(method, f.page.url+path, body)
	must(f.t, err)
	if tok != "" {
		rq.Header.Set("Authorization", "Bearer "+tok)
	}
	rq.Header.Set(ownTaskHeader, ownTaskName)
	rq.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(head); i += 2 {
		if head[i] == "Host" {
			rq.Host = head[i+1]
		} else if rq.Header.Del(head[i]); head[i+1] != "" {
			rq.Header.Set(head[i], head[i+1])
		}
	}
	resp, err := http.DefaultTransport.RoundTrip(rq) // no redirect
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// want sends a request and checks the status and the words in the answer.
func (f *ownFix) want(status int, words, method, path, tok, body string, head ...string) string {
	f.t.Helper()
	resp, b := f.send(method, path, tok, strings.NewReader(body), head...)
	if resp.StatusCode != status || !strings.Contains(b, words) {
		f.t.Fatalf("%s %s: %d %s\nwant %d with %q", method, path, resp.StatusCode, b, status, words)
	}
	return b
}

// owner sends a request of the portal.
func (f *ownFix) owner(status int, method, path, body string) string {
	f.t.Helper()
	resp, b := f.page.do(method, path, pageKey, body, true)
	if resp.StatusCode != status {
		f.t.Fatalf("portal: %s %s: %d %s, want %d", method, path, resp.StatusCode, b, status)
	}
	return b
}

type ownAsk struct{ Code, Secret, Page string }

func (f *ownFix) ask(name string) (a ownAsk) {
	f.t.Helper()
	b, _ := json.Marshal(map[string]string{"agent": name})
	must(f.t, json.Unmarshal([]byte(f.want(200, "secret", "POST", "/v1/access", "", string(b))), &a))
	return a
}

func (f *ownFix) poll(a ownAsk) (state, token string) {
	f.t.Helper()
	var v struct{ State, Token string }
	must(f.t, json.Unmarshal([]byte(f.want(200, "state", "POST", "/v1/access", "", `{"secret":"`+a.Secret+`"}`)), &v))
	return v.State, v.Token
}

// connect permits a new agent with the choices, for example `"macos":true`.
func (f *ownFix) connect(name, choices string) (token, id string) {
	f.t.Helper()
	a := f.ask(name)
	if choices != "" {
		choices = "," + choices
	}
	f.owner(204, "POST", "/api/own-agents/allow", `{"code":"`+a.Code+`"`+choices+`}`)
	state, token := f.poll(a)
	if state != "allowed" || token == "" {
		f.t.Fatalf("after Allow: %q", state)
	}
	return token, f.o.Agents.List()[0].ID
}

func (f *ownFix) view() (v OwnView) {
	f.t.Helper()
	must(f.t, json.Unmarshal([]byte(f.owner(200, "GET", "/api/own-agents", "")), &v))
	return v
}

// job sends a job with a patch.
func (f *ownFix) job(tok string, sp any, patch string) (status int, j Job, body string) {
	f.t.Helper()
	var b bytes.Buffer
	form := multipart.NewWriter(&b)
	spec, _ := json.Marshal(sp)
	must(f.t, form.WriteField("spec", string(spec)))
	if patch != "" {
		w, _ := form.CreateFormFile("patch", "patch")
		_, _ = io.WriteString(w, patch)
	}
	must(f.t, form.Close())
	resp, body := f.send("POST", "/v1/jobs", tok, &b, "Content-Type", form.FormDataContentType())
	_ = json.Unmarshal([]byte(body), &j)
	return resp.StatusCode, j, body
}

func (f *ownFix) goodJob(tok string, sp any, patch string) Job {
	f.t.Helper()
	status, j, body := f.job(tok, sp, patch)
	if status != 201 {
		f.t.Fatalf("send a job: %d %s", status, body)
	}
	return j
}

func (f *ownFix) wait(tok, id string, seconds int) (j Job) {
	f.t.Helper()
	must(f.t, json.Unmarshal([]byte(f.want(200, id, "GET", fmt.Sprintf("/v1/jobs/%s?wait=%d", id, seconds), tok, "")), &j))
	return j
}

// The agent asks, the owner compares the code and permits some things, and the agent gets
// a token one time. It can use these things, and no others.
func TestOwnAgentGetsWhatTheOwnerTicks(t *testing.T) {
	f := newOwnFix(t)
	a := f.ask("Claude Code")
	if a.Page != "http://localhost:3200/#connect" || len(a.Code) != 7 {
		t.Fatalf("%+v", a)
	}
	v := f.view()
	if len(v.Requests) != 1 || v.Requests[0].Code != a.Code || v.Requests[0].Name != "Claude Code" || len(v.Agents) != 0 {
		t.Fatalf("the page does not show the request: %+v", v)
	}
	if state, token := f.poll(a); state != pairWaiting || token != "" {
		t.Fatalf("before the choice of the owner: %q %q", state, token)
	}
	f.owner(204, "POST", "/api/own-agents/allow", `{"code":"`+a.Code+`","macos":true,"services":["linear"]}`)
	state, tok := f.poll(a)
	if state != "allowed" || !strings.HasPrefix(tok, ownTokenHead) {
		t.Fatalf("after Allow: %q", state)
	}
	if state, again := f.poll(a); state != pairExpired || again != "" {
		t.Fatalf("the token comes two times: %q", state)
	}
	var me struct {
		Agent, Task          string
		Services             []OwnService
		MacOS                bool `json:"macos_jobs"`
		Linux                bool `json:"linux_jobs"`
		Artifacts            bool
		Macs, Linux_Machines int
	}
	must(t, json.Unmarshal([]byte(f.want(200, "", "GET", "/v1/me", tok, "")), &me))
	if me.Agent != "Claude Code" || me.Task != ownTaskName || !me.MacOS || me.Linux || me.Artifacts || me.Macs != 2 || !slices.Equal(me.Services, []OwnService{{"linear", "Linear", "read"}}) {
		t.Fatalf("/v1/me: %+v", me)
	}
	f.want(200, "The app stops", "POST", "/v1/connector/v1/actions/linear.list_issues", tok, `{"input":{}}`)
	if b := f.want(200, "linear", "GET", "/v1/connector/v1/apps", tok, ""); strings.Contains(b, "hackernews") {
		t.Fatalf("the agent sees a service that the owner did not tick: %s", b)
	}
	// A service for all agents, which needs no account, is not for an own agent.
	f.want(403, "Who can use it", "POST", "/v1/connector/v1/actions/hackernews.top", tok, `{"input":{}}`)
	linux := testSpec
	linux.OS = osLinux
	if status, _, body := f.job(tok, linux, ""); status != 403 || !strings.Contains(body, "#machines") {
		t.Fatalf("a Linux job: %d %s", status, body)
	}
	f.want(503, "not set up", "POST", "/v1/artifacts/Artifact", tok, `{}`)
	b, err := os.ReadFile(f.o.Agents.File)
	must(t, err)
	if strings.Contains(string(b), tok) || strings.Contains(string(b), tok[len(ownTokenHead):]) {
		t.Fatal("the file has the token")
	}
	// A new start of the broker keeps the connection.
	again := &OwnAgents{File: f.o.Agents.File, Now: f.clock}
	if a, ok := again.Use(tok); !ok || !a.MacOS || a.Linux {
		t.Fatalf("after a start: %+v %t", a, ok)
	}
}

func TestOwnAgentRefusedOrLate(t *testing.T) {
	f := newOwnFix(t)
	a := f.ask("Claude Code")
	f.owner(204, "POST", "/api/own-agents/refuse", `{"code":"`+a.Code+`"}`)
	if state, token := f.poll(a); state != pairRefused || token != "" {
		t.Fatalf("after Refuse: %q %q", state, token)
	}
	a = f.ask("")
	if v := f.view(); len(v.Requests) != 1 || v.Requests[0].Name != "A coding agent" {
		t.Fatalf("%+v", v.Requests)
	}
	f.later(pairLife)
	f.owner(404, "POST", "/api/own-agents/allow", `{"code":"`+a.Code+`","macos":true}`)
	if state, _ := f.poll(a); state != pairExpired || len(f.view().Agents) != 0 {
		t.Fatalf("after 5 minutes: %q", state)
	}
	// The owner permitted it, but the agent did not take the token.
	a = f.ask("Claude Code")
	f.owner(204, "POST", "/api/own-agents/allow", `{"code":"`+a.Code+`","services":["linear"]}`)
	if len(f.o.connectors().AccessOf(context.Background(), "linear").Agents) != 1 || len(f.view().Agents) != 0 {
		t.Fatal("an agent with no token is in the list, or it has no rights")
	}
	f.later(3 * pairLife)
	must(t, f.o.Agents.CleanUp(context.Background(), f.clock()))
	if state, _ := f.poll(a); state != pairExpired || len(f.o.connectors().AccessOf(context.Background(), "linear").Agents) != 0 {
		t.Fatalf("the rights of an agent with no token stay: %q", state)
	}
	// Only the owner decides.
	a = f.ask("Claude Code")
	for _, path := range []string{"allow", "refuse"} {
		if resp, _ := f.page.do("POST", "/api/own-agents/"+path, "", `{"code":"`+a.Code+`"}`, true); resp.StatusCode != 401 {
			t.Fatalf("%s with no sign-in: %d", path, resp.StatusCode)
		}
		if resp, _ := f.page.do("POST", "/api/own-agents/"+path, pageKey, `{"code":"`+a.Code+`"}`, false); resp.StatusCode != 403 {
			t.Fatalf("%s not from the page: %d", path, resp.StatusCode)
		}
	}
	// A name is text for a person: it has one line.
	f.ask("Claude\n\x1b[31mCode " + strings.Repeat("x", 300))
	for _, r := range f.view().Requests {
		if strings.ContainsAny(r.Name, "\n\x1b") || len(r.Name) > 60 {
			t.Fatalf("the name %q", r.Name)
		}
	}
}

func TestOwnAgentWithNothingIsRefused(t *testing.T) {
	f := newOwnFix(t)
	tok, id := f.connect("Claude Code", "")
	for _, c := range [][2]string{{"GET", "/v1/me"}, {"GET", "/v1/connector/v1/apps"}, {"POST", "/v1/jobs"}, {"GET", "/v1/jobs"}, {"POST", "/v1/artifacts/Artifact"}, {"PUT", "/v1/artifacts/files/a/b.png"}, {"GET", "/v1/other"}} {
		if b := f.want(403, "the owner permitted nothing", c[0], c[1], tok, "{}"); !strings.Contains(b, "#tools") || !strings.Contains(b, "#machines") {
			t.Fatalf("%v does not say what to turn on: %s", c, b)
		}
	}
	// The owner turns a thing on later: it is good from the next request.
	f.owner(204, "POST", "/api/own-agents/"+id+"/rights", `{"linux":true}`)
	f.want(200, `"linux_jobs":true`, "GET", "/v1/me", tok, "")
	f.want(404, "there is no", "GET", "/v1/other", tok, "")
	f.owner(204, "POST", "/api/own-agents/"+id+"/rights", `{}`)
	f.want(403, "the owner permitted nothing", "GET", "/v1/me", tok, "")
	f.owner(404, "POST", "/api/own-agents/nobody/rights", `{"linux":true}`)
}

// The level of a service is good for an own agent too, and the owner sees the refusal.
func TestOwnAgentKeepsTheLevelOfAService(t *testing.T) {
	f := newOwnFix(t)
	tok, id := f.connect("Claude Code", `"services":["linear"]`)
	f.want(200, "", "POST", "/v1/connector/v1/actions/linear.list_issues", tok, `{"input":{}}`)
	f.want(403, "did not turn that on", "POST", "/v1/connector/v1/actions/linear.create_issue", tok, `{"input":{}}`)
	f.mu.Lock()
	ran := strings.Join(f.ran, "\n")
	f.mu.Unlock()
	if strings.Contains(ran, "create_issue") || !strings.Contains(ran, "linear.list_issues Bearer rt-secret") || strings.Contains(ran, tok) {
		t.Fatalf("the connector got: %s", ran)
	}
	calls := f.a.Connectors.Calls(10)
	if len(calls) != 2 || !calls[0].Refused || calls[0].Agent != id || calls[0].Action != "linear.create_issue" || calls[1].Refused {
		t.Fatalf("the record: %+v", calls)
	}
}

func TestRemovedOwnAgentIsRefusedAtOnce(t *testing.T) {
	f := newOwnFix(t)
	tok, id := f.connect("Claude Code", `"macos":true,"services":["linear"]`)
	other, _ := f.connect("Codex", `"macos":true`)
	f.want(200, "", "GET", "/v1/me", tok, "")
	f.owner(204, "POST", "/api/own-agents/"+id+"/remove", "")
	f.want(401, "api.sh connect", "GET", "/v1/me", tok, "")
	f.want(401, "", "POST", "/v1/connector/v1/actions/linear.list_issues", tok, `{}`)
	f.want(200, "", "GET", "/v1/me", other, "")
	if got := f.a.Connectors.AccessOf(context.Background(), "linear").Agents; len(got) != 0 {
		t.Fatalf("the agent stays in the list of a service: %+v", got)
	}
	f.owner(404, "POST", "/api/own-agents/"+id+"/remove", "")
	// 30 days with no request end the access too. A request in between keeps it.
	f.later(29 * 24 * time.Hour)
	f.want(200, "", "GET", "/v1/me", other, "")
	f.later(29 * 24 * time.Hour)
	f.want(200, "", "GET", "/v1/me", other, "")
	f.later(ownLife)
	f.want(401, "30 days", "GET", "/v1/me", other, "")
	if len(f.view().Agents) != 0 {
		t.Fatal("the page shows an agent whose access ended")
	}
}

// Only a program on the computer of the owner with its token can call the API.
func TestOwnAPIRefusesOthers(t *testing.T) {
	f := newOwnFix(t)
	tok, _ := f.connect("Claude Code", `"macos":true`)
	f.want(401, "not connected", "GET", "/v1/me", "", "")
	f.want(401, "", "GET", "/v1/me", "gco_wrong", "")
	for _, path := range []string{"/v1/me", "/v1/access", "/v1/jobs"} {
		for _, h := range [][2]string{{"Origin", "https://evil.example"}, {"Origin", "null"}, {"Origin", "http://localhost:3200"}, {"Sec-Fetch-Site", "cross-site"}, {"Sec-Fetch-Site", "same-origin"}} {
			resp, b := f.send("POST", path, tok, strings.NewReader("{}"), h[0], h[1])
			if resp.StatusCode != 403 || !strings.Contains(b, "web page") || resp.Header.Get("Access-Control-Allow-Origin") != "" {
				t.Fatalf("%s with %v: %d %s", path, h, resp.StatusCode, b)
			}
		}
	}
	// A browser asks before it sends a header such as Authorization.
	if resp, _ := f.send("OPTIONS", "/v1/me", "", nil, "Origin", "https://evil.example", "Access-Control-Request-Headers", "authorization"); resp.StatusCode != 403 || resp.Header.Get("Access-Control-Allow-Headers") != "" {
		t.Fatalf("a preflight: %d", resp.StatusCode)
	}
	for _, host := range []string{"evil.example", "evil.example:3200", "192.0.2.7:3200", "localhost.evil.example"} {
		f.want(421, "computer of the owner", "GET", "/v1/me", tok, "", "Host", host)
		f.want(421, "", "POST", "/v1/access", "", `{"agent":"x"}`, "Host", host)
	}
	f.want(200, "", "GET", "/v1/me", tok, "", "Host", "127.0.0.1:3200")
	// A page can send text with no question before it.
	f.want(415, "", "POST", "/v1/access", "", `{"agent":"x"}`, "Content-Type", "text/plain")
	// The names of the artifact pages do not have this API.
	if resp, b := f.send("GET", "/v1/me", tok, nil, "Host", "x.frame.localhost:3200"); resp.StatusCode == 200 || strings.Contains(b, "Claude") {
		t.Fatalf("at the name of an artifact: %d %s", resp.StatusCode, b)
	}
	// The cookie of the owner is no token here, and this token is no sign-in there.
	if resp, _ := f.page.do("GET", "/v1/me", pageKey, "", true); resp.StatusCode != 401 {
		t.Fatalf("with the cookie: %d", resp.StatusCode)
	}
	if resp, _ := f.page.do("GET", "/api/state", tok, "", true); resp.StatusCode != 401 {
		t.Fatalf("the portal with the token: %d", resp.StatusCode)
	}
	// The tokens of the sandboxes are not good here, and this one is not good there.
	sandbox := f.jobs.Grant(JobGrant{Key: key.Local("claude", "t1")})
	f.want(401, "", "GET", "/v1/me", sandbox, "")
	side := httptest.NewServer(SandboxAPI(f.jobs, nil, nil, nil, f.o.Connector))
	defer side.Close()
	rq, _ := http.NewRequest("GET", side.URL+"/v1/jobs", nil)
	rq.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(rq)
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("the API of the sandboxes with the token of an own agent: %d", resp.StatusCode)
	}
	// Each request says its task.
	f.want(400, ownTaskHeader, "GET", "/v1/me", tok, "", ownTaskHeader, "")
	f.want(400, ownTaskHeader, "GET", "/v1/me", tok, "", ownTaskHeader, strings.Repeat("x", ownTaskMax+1))
	// No request leaves a job token.
	f.jobs.mu.Lock()
	defer f.jobs.mu.Unlock()
	if len(f.jobs.grants) != 1 {
		t.Fatalf("%d job tokens, want only the one of the sandbox", len(f.jobs.grants))
	}
}

// The changes that are not pushed come to the Mac as a patch, the agent waits longer than
// the read limit of the portal, and no sandbox and no agent starts.
func TestOwnAgentSendsAJobAndWaits(t *testing.T) {
	f := newOwnFix(t)
	tok, _ := f.connect("Claude Code", `"macos":true`)
	got := make(chan string, 1)
	f.jobs.mu.Lock()
	f.jobs.Exec = func(ctx context.Context, m *TartManager, jr *jobRun, logw *os.File) (int, error) {
		got <- string(jr.patch) + " " + jr.grant.Key.Platform
		return f.exec.exec(ctx, m, jr, logw)
	}
	f.jobs.mu.Unlock()
	j := f.goodJob(tok, testSpec, "my change")
	if g := <-got; g != "my change own" || j.Wake {
		t.Fatalf("the Mac got %q, wake %t", g, j.Wake)
	}
	waitStarted(t, f.exec)
	if r := f.wait(tok, j.ID, 0); r.State != JobRunning {
		t.Fatalf("with no wait: %+v", r)
	}
	end := make(chan Job, 1)
	go func() { end <- f.wait(tok, j.ID, 300) }()
	select {
	case r := <-end:
		t.Fatalf("the wait ended before the job: %+v", r)
	case <-time.After(600 * time.Millisecond): // four times the read limit
	}
	f.exec.ch(j.ID) <- 0
	if r := <-end; r.State != JobPassed {
		t.Fatalf("%+v", r)
	}
	f.want(400, "wait", "GET", "/v1/jobs/"+j.ID+"?wait=x", tok, "")
	f.want(200, j.ID, "GET", "/v1/jobs", tok, "")
	// A different task and a different agent do not see the job.
	f.want(404, "no job", "GET", "/v1/jobs/"+j.ID, tok, "", ownTaskHeader, "own/rep main")
	other, _ := f.connect("Codex", `"macos":true`)
	f.want(404, "no job", "GET", "/v1/jobs/"+j.ID, other, "")
	f.want(404, "no such file", "GET", "/v1/jobs/"+j.ID+"/files/log.txt", other, "")
	f.sb.mu.Lock()
	defer f.sb.mu.Unlock()
	if len(f.sb.creates) != 0 {
		t.Fatalf("%d sandboxes started", len(f.sb.creates))
	}
}

func TestOwnAgentCancelsAndNeedsAMachine(t *testing.T) {
	f := newOwnFix(t)
	tok, _ := f.connect("Claude Code", `"macos":true`)
	j := f.goodJob(tok, testSpec, "")
	waitStarted(t, f.exec)
	f.want(200, j.ID, "POST", "/v1/jobs/"+j.ID+"/cancel", tok, "")
	if r := f.wait(tok, j.ID, 60); r.State != JobCancelled {
		t.Fatalf("%+v", r)
	}
	f.macs = 0
	if status, _, body := f.job(tok, testSpec, ""); status != 409 || !strings.Contains(body, "no Mac") {
		t.Fatalf("with no Mac: %d %s", status, body)
	}
}

// A stop of the broker does not wait for the jobs of an own agent: the request gets the
// state of now, and the agent asks the next broker.
func TestOwnWaitEndsWhenTheBrokerStops(t *testing.T) {
	f := newOwnFix(t)
	tok, _ := f.connect("Claude Code", `"macos":true`)
	j := f.goodJob(tok, testSpec, "")
	waitStarted(t, f.exec)
	end := make(chan Job, 1)
	go func() { end <- f.wait(tok, j.ID, 300) }()
	close(f.stop)
	select {
	case r := <-end:
		if r.State != JobRunning {
			t.Fatalf("%+v", r)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the request waits for the job")
	}
	f.exec.ch(j.ID) <- 0
}

// After a start of the broker, a job of the queue continues, and the result of a job that
// ended before is there.
func TestOwnJobsAfterAStartOfTheBroker(t *testing.T) {
	f := newOwnFix(t)
	tok, _ := f.connect("Claude Code", `"macos":true`)
	j := f.goodJob(tok, testSpec, "")
	waitStarted(t, f.exec)
	f.exec.ch(j.ID) <- 0
	f.wait(tok, j.ID, 60)

	state := t.TempDir()
	next := func() *JobService {
		return &JobService{Pool: &TartPool{}, StateDir: state, WorkRoot: f.root, Platforms: f.a.Platforms}
	}
	old := next()
	f.o.Jobs = old
	waits := f.goodJob(tok, testSpec, "my change")
	old.Stop(0)
	f.o.Jobs = next()
	f.o.Jobs.Restore(context.Background())
	if r := f.wait(tok, waits.ID, 0); r.State != JobQueued {
		t.Fatalf("the job of the queue: %+v", r)
	}
	if r := f.wait(tok, j.ID, 300); r.State != JobPassed {
		t.Fatalf("the job that ended: %+v", r)
	}
	f.want(200, "ran", "GET", "/v1/jobs/"+j.ID+"/files/log.txt", tok, "")
}

func TestOwnAgentRunsOnlyTheFailedTests(t *testing.T) {
	f := newOwnFix(t)
	tok, _ := f.connect("Claude Code", `"macos":true`)
	results := testplan.Results{Plan: "tests/plan.yml", Exit: 1, Items: []testplan.ItemResult{item("App/Login", testplan.Failed, "test_open failed", "test_close passed"), item("App/Pay", testplan.Passed)}}
	var sel []testplan.Sel
	f.jobs.mu.Lock()
	f.jobs.Exec = func(_ context.Context, _ *TartManager, jr *jobRun, logw *os.File) (int, error) {
		sel = jr.spec.Test.Select
		_, _ = logw.WriteString("test_open failed: the app stops\n")
		dir := filepath.Join(jr.dir, "artifacts", "test")
		must(t, os.MkdirAll(dir, 0o755))
		b, _ := json.Marshal(results)
		return results.Exit, os.WriteFile(filepath.Join(dir, "results.json"), b, 0o644)
	}
	f.jobs.mu.Unlock()
	plan := map[string]any{"repo": "own/rep", "base": testSpec.Base, "test": map[string]any{"plan": "tests/plan.yml"}}
	first := f.wait(tok, f.goodJob(tok, plan, "").ID, 60)
	if first.State != JobFailed || !strings.Contains(first.Next, "send.sh test tests/plan.yml --failed-of "+first.ID) || strings.Contains(first.Next, "macos-run") {
		t.Fatalf("%+v", first)
	}
	f.want(200, "the app stops", "GET", "/v1/jobs/"+first.ID+"/files/log.txt", tok, "")
	if status, _, body := f.job(tok, plan, ""); status != 409 || strings.Contains(body, "macos-run") || !strings.Contains(body, "send.sh test") {
		t.Fatalf("the full plan with a test that fails: %d %s", status, body)
	}
	again := func(id string) map[string]any {
		return map[string]any{"repo": "own/rep", "base": testSpec.Base, "test": map[string]any{"plan": "tests/plan.yml", "failed_of": id}}
	}
	results.Exit, results.Partial, results.Items = 0, true, []testplan.ItemResult{item("App/Login", testplan.Passed, "test_open passed")}
	second := f.wait(tok, f.goodJob(tok, again(first.ID), "the fix").ID, 60)
	if second.State != JobPassed || len(sel) != 1 || sel[0].Entry != "App/Login" || !slices.Equal(sel[0].Methods, []string{"App/Login/test_open"}) {
		t.Fatalf("%+v, selection %+v", second, sel)
	}
	for id, words := range map[string]string{second.ID: "nothing to run again", strings.Repeat("0", 32): "no results", "../x": "must be the ID"} {
		if status, _, body := f.job(tok, again(id), ""); status/100 != 4 || !strings.Contains(body, words) {
			t.Errorf("failed_of %s: %d %s", id, status, body)
		}
	}
}

// The agent downloads the films and the log of its job, and no other file of the computer.
func TestOwnJobFiles(t *testing.T) {
	f := newOwnFix(t)
	tok, _ := f.connect("Claude Code", `"macos":true`)
	outside := filepath.Join(f.root, "outside.txt")
	must(t, os.WriteFile(outside, []byte("private"), 0o644))
	film := strings.Repeat("film", 1000)
	f.jobs.mu.Lock()
	f.jobs.Exec = func(_ context.Context, _ *TartManager, jr *jobRun, _ *os.File) (int, error) {
		dir := filepath.Join(jr.dir, "artifacts", "test", "videos")
		must(t, os.MkdirAll(dir, 0o755))
		must(t, os.WriteFile(filepath.Join(dir, "iphone.mp4"), []byte(film), 0o644))
		must(t, os.Symlink(outside, filepath.Join(dir, "link.mp4")))
		must(t, os.Symlink(f.root, filepath.Join(dir, "folder")))
		must(t, os.Symlink("../../../log.txt", filepath.Join(dir, "near")))
		return 0, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644)
	}
	f.jobs.mu.Unlock()
	j := f.wait(tok, f.goodJob(tok, testSpec, "").ID, 60)
	files := "/v1/jobs/" + j.ID + "/files/"
	var list struct{ Files []OwnFile }
	must(t, json.Unmarshal([]byte(f.want(200, "", "GET", files, tok, "")), &list))
	var names []string
	for _, x := range list.Files {
		names = append(names, x.Path)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"artifacts/test/videos/iphone.mp4", "log.txt", "result.json"}) {
		t.Fatalf("the list: %q", names)
	}
	resp, b := f.send("GET", files+"artifacts/test/videos/iphone.mp4", tok, nil)
	if b != film || resp.Header.Get("Content-Type") != "application/octet-stream" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("the film: %d, %d bytes, %v", resp.StatusCode, len(b), resp.Header)
	}
	if resp, b := f.send("GET", files+"artifacts/test/videos/iphone.mp4", tok, nil, "Range", "bytes=4-7"); resp.StatusCode != 206 || b != "film" {
		t.Fatalf("a part of the film: %d %q", resp.StatusCode, b)
	}
	for _, name := range []string{"artifacts/test/videos/link.mp4", "artifacts/test/videos/folder/outside.txt", "artifacts/test/videos/pipe", "artifacts/test/videos", "none.txt",
		"%2e%2e/%2e%2e/%2e%2e/outside.txt", "..%2f..%2f..%2f..%2f..%2foutside.txt", "%2fetc%2fpasswd", "artifacts/..%2f..%2f" + j.ID + "%2flog.txt"} {
		if resp, b := f.send("GET", files+name, tok, nil); resp.StatusCode == 200 || strings.Contains(b, "private") || strings.Contains(b, "root:") {
			t.Errorf("%s: %d %s", name, resp.StatusCode, b)
		}
	}
	if resp, b := f.send("GET", "/v1/jobs/..%2f..%2f..%2f/files/outside.txt", tok, nil); resp.StatusCode != 404 || strings.Contains(b, "private") {
		t.Errorf("a job that is a path: %d %s", resp.StatusCode, b)
	}
	// After 7 days the files go. The results of a job that runs stay.
	running := make(chan struct{})
	f.jobs.mu.Lock()
	f.jobs.Exec = func(ctx context.Context, _ *TartManager, _ *jobRun, _ *os.File) (int, error) {
		<-running
		return 0, nil
	}
	f.jobs.mu.Unlock()
	live := f.goodJob(tok, testSpec, "")
	must(t, f.o.CleanUp(context.Background(), time.Now().Add(ownKeep-time.Hour)))
	f.want(200, film, "GET", files+"artifacts/test/videos/iphone.mp4", tok, "")
	must(t, f.o.CleanUp(context.Background(), time.Now().Add(ownKeep+time.Hour)))
	f.want(404, "7 days", "GET", files+"log.txt", tok, "")
	f.want(200, "result.json", "GET", "/v1/jobs/"+live.ID+"/files/", tok, "")
	close(running)
	f.wait(tok, live.ID, 60)
	must(t, f.o.CleanUp(context.Background(), time.Now().Add(ownKeep+time.Hour)))
	if d, _ := os.ReadDir(filepath.Join(f.root, "ws", "p-own")); len(d) != 0 {
		t.Fatalf("folders with no result stay: %v", d)
	}
}

// ownArtifacts gives the fixture a service like Open Artifacts.
func (f *ownFix) artifacts() *fakeArtifacts {
	f.t.Helper()
	d := &fakeArtifacts{t: f.t, conns: make(chan *harnessConn, 4)}
	d.srv = httptest.NewServer(d)
	info := filepath.Join(f.t.TempDir(), "daemon.json")
	must(f.t, os.WriteFile(info, []byte(`{"port":3200,"token":"daemon-token"}`), 0o600))
	s := &ArtifactService{Jobs: f.jobs, URL: d.srv.URL, InfoFile: info, WorkRoot: f.root, PageURL: "http://localhost:3200", Own: f.o.Agents, Log: f.t.Logf}
	f.o.Artifacts = s
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	f.t.Cleanup(func() { cancel(); <-done; d.srv.Close() })
	<-d.conns
	until(f.t, "the connection", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.conn != nil })
	return d
}

// The agent makes an artifact and gets the comments in the next answer. Nothing tells the
// page that a comment wakes the agent.
func TestOwnAgentMakesAnArtifact(t *testing.T) {
	f := newOwnFix(t)
	d := f.artifacts()
	tok, id := f.connect("Claude Code", `"artifacts":true`)
	d.mu.Lock()
	d.inbox = []json.RawMessage{json.RawMessage(`{"text":"Make it green."}`)}
	d.mu.Unlock()
	f.want(200, `"messages":1`, "POST", "/v1/artifacts/Artifact", tok, `{"action":"publish","title":"Proof"}`)
	log := d.log()
	k := f.o.Agents.List()[0].key(ownTaskName)
	for _, want := range []string{`"harness":"own-agent"`, `"wakesIdle":false`, artifactSession(k), `"workspace":"` + f.o.Artifacts.workspace(k) + `"`, `"open":"never"`} {
		if !strings.Contains(log, want) {
			t.Errorf("the service did not get %s:\n%s", want, log)
		}
	}
	if strings.Contains(log, "session.attach") || strings.Contains(log, "session.status") || strings.Contains(log, `"wake":{`) || strings.Contains(log, "inbox.") {
		t.Errorf("the service believes that it can wake the agent:\n%s", log)
	}
	f.want(403, "No comment of a page can start this agent", "POST", "/v1/artifacts/ArtifactComments", tok, `{"action":"wait"}`)
	f.want(403, "Only the owner shares", "POST", "/v1/artifacts/Artifact", tok, `{"action":"share"}`)
	f.want(200, `"artifact_folder":"`+f.o.Artifacts.workspace(k), "GET", "/v1/me", tok, "")
	// A comment that the service sends anyway starts nothing.
	var m artifactMessage
	must(t, json.Unmarshal(wakeOf(k, "owner", "comment"), &m))
	if got := f.o.Artifacts.wake(m); got != "held" {
		t.Fatalf("a comment for an own agent: %s", got)
	}
	f.owner(204, "POST", "/api/own-agents/"+id+"/rights", `{"macos":true}`)
	f.want(403, "#tools", "POST", "/v1/artifacts/Artifact", tok, `{}`)
	f.want(403, "#tools", "PUT", "/v1/artifacts/files/proof/a.png", tok, "x")
}

func TestOwnAgentPutsFilesIntoAnArtifact(t *testing.T) {
	f := newOwnFix(t)
	f.artifacts()
	tok, _ := f.connect("Claude Code", `"artifacts":true`)
	space := f.o.Artifacts.workspace(f.o.Agents.List()[0].key(ownTaskName))
	read := func(name string) string { b, _ := os.ReadFile(filepath.Join(space, name)); return string(b) }
	put := "/v1/artifacts/files/"
	f.want(200, `"path":"`+filepath.Join(space, "proof/media/iphone.mp4")+`"`, "PUT", put+"proof/media/iphone.mp4", tok, "film 1")
	f.want(200, `"size":6`, "PUT", strings.TrimSuffix(put, "/")+space+"/proof/media/iphone.mp4", tok, "film 2")
	if got := read("proof/media/iphone.mp4"); got != "film 2" {
		t.Fatalf("the file has %q", got)
	}
	outside := filepath.Join(f.root, "outside")
	must(t, os.MkdirAll(outside, 0o755))
	must(t, os.WriteFile(filepath.Join(outside, "x.txt"), []byte("private"), 0o644))
	must(t, os.Symlink(outside, filepath.Join(space, "proof", "link")))
	must(t, os.Symlink(filepath.Join(outside, "x.txt"), filepath.Join(space, "proof", "x.txt")))
	must(t, syscall.Mkfifo(filepath.Join(space, "proof", "pipe"), 0o644))
	for _, name := range []string{"proof/link/x.txt", "proof/link/new.txt", "..%2foutside%2fx.txt", "proof%2f..%2f..%2f..%2foutside%2fx.txt", "%2e%2e/%2e%2e/outside/x.txt", "proof/media", "proof/media/iphone.mp4/x", "%2fetc%2fx", "a%00b", ""} {
		if resp, b := f.send("PUT", put+name, tok, strings.NewReader("bad")); resp.StatusCode < 300 {
			t.Errorf("%q: %d %s", name, resp.StatusCode, b)
		}
	}
	// A link or a pipe with the name of the file goes; what it points to stays.
	f.want(200, "", "PUT", put+"proof/x.txt", tok, "mine")
	f.want(200, "", "PUT", put+"proof/pipe", tok, "mine")
	if b, _ := os.ReadFile(filepath.Join(outside, "x.txt")); string(b) != "private" || read("proof/x.txt") != "mine" {
		t.Fatalf("the file behind the link has %q", b)
	}
	if d, _ := os.ReadDir(outside); len(d) != 1 {
		t.Fatalf("new files outside: %v", d)
	}
	one, all := ownUploadMax, ownFolderMax
	defer func() { ownUploadMax, ownFolderMax = one, all }()
	ownUploadMax, ownFolderMax = 100, 150
	f.want(413, "too large", "PUT", put+"proof/big", tok, strings.Repeat("x", 101))
	f.want(200, "", "PUT", put+"proof/a", tok, strings.Repeat("x", 100))
	if resp, _ := f.send("PUT", put+"proof/b", tok, io.MultiReader(strings.NewReader(strings.Repeat("x", 90)))); resp.StatusCode != 413 {
		t.Fatalf("more than the limit of the task: %d", resp.StatusCode)
	}
	left := 0
	must(t, filepath.WalkDir(space, func(p string, _ fs.DirEntry, _ error) error {
		if strings.Contains(p, ownUploadStart) {
			left++
		}
		return nil
	}))
	if left != 0 || read("proof/b") != "" {
		t.Fatalf("%d parts of files stay", left)
	}
}

// Two agents with the same task name are one task in the portal. Each one has its own folder.
func TestOwnTaskInThePortal(t *testing.T) {
	f := newOwnFix(t)
	one, oneID := f.connect("Claude Code", `"macos":true`)
	two, _ := f.connect("Codex", `"macos":true`)
	a, b := f.goodJob(one, testSpec, ""), f.goodJob(two, testSpec, "")
	waitStarted(t, f.exec)
	waitStarted(t, f.exec)
	f.exec.ch(a.ID) <- 0
	f.exec.ch(b.ID) <- 0
	f.wait(one, a.ID, 60)
	f.wait(two, b.ID, 60)
	ja, _ := f.jobs.peek(a.ID)
	jb, _ := f.jobs.peek(b.ID)
	if filepath.Dir(ja.Dir) == filepath.Dir(jb.Dir) {
		t.Fatal("two agents have one folder")
	}
	l := f.a.Platforms.Label(f.o.Agents.List()[1].key(ownTaskName))
	if l.Issue != ownTaskName || l.Agent != "Claude Code" || l.WorkspaceID != ownScope || l.IssueID != ownTaskID(ownTaskName) {
		t.Fatalf("%+v", l)
	}
	// The access ends and the broker forgets its jobs: the page of the task stays.
	f.owner(204, "POST", "/api/own-agents/"+oneID+"/remove", "")
	f.a.Jobs = &JobService{}
	var v IssueTask
	must(t, json.Unmarshal([]byte(f.owner(200, "GET", "/api/platforms/own/tasks/own/"+ownTaskID(ownTaskName), "")), &v))
	if len(v.Jobs) != 2 || v.Label.Issue != ownTaskName || v.Label.Agent != "Claude Code, Codex" || v.Error != "" || len(v.Runs) != 0 {
		t.Fatalf("%+v", v)
	}
	f.owner(404, "GET", "/api/platforms/own/tasks/own/none", "")
	f.owner(404, "GET", "/api/platforms/other/tasks/own/"+ownTaskID(ownTaskName), "")
	// The own agents are in the list of all agents, and there is no platform to install.
	if b := f.owner(200, "GET", "/api/agents", ""); !strings.Contains(b, `"platform":"own"`) || !strings.Contains(b, "Codex") {
		t.Fatalf("/api/agents: %s", b)
	}
	if len(f.a.Platforms.All())+len(f.a.Platforms.Addable()) != 0 {
		t.Fatal("the own agents are in the list of the platforms to install")
	}
}

// "All agents" in a list is for the agents with a sandbox. No token of the run API and no
// adapter can use the name.
func TestOwnAgentsAreNotAllAgents(t *testing.T) {
	k := OwnAgent{ID: "0a1b2c"}.key("t")
	must(t, k.Validate())
	if listed([]string{"all"}, k) || !listed([]string{"all"}, key.Local("claude", "t")) || (Access{All: true, Scopes: []AgentScope{{Platform: "own"}}}).serves(k) {
		t.Fatal("all agents has an own agent")
	}
	if !(Access{Agents: []AgentRef{{"own", "own", "0a1b2c"}}}).serves(k) || (Access{Agents: []AgentRef{{"own", "own", "other"}}}).serves(k) {
		t.Fatal("the name of the agent in the list does not count")
	}
	w := httptest.NewRecorder()
	if mayRun(w, nil, k) || w.Code != 403 {
		t.Fatalf("the token of the broker can start a run of an own agent: %d", w.Code)
	}
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, "own"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "own", "manifest.json"), []byte(`{"protocol":"gc-adapter.v1","platform":"own","title":"X","kinds":{"task":["transcript"],"session":[]}}`), 0o644))
	if got := (&Adapters{ManifestDir: dir}).Load(); len(got) != 0 {
		t.Fatalf("an adapter has the name own: %v", got)
	}
	// The sweep of the work folders of sandboxes leaves the results of own agents.
	m, _ := newTestManager(t, &fakeSandboxes{})
	m.cfg.WorkRoot = t.TempDir()
	work := ownWorkdir(m.cfg.WorkRoot, k)
	must(t, os.MkdirAll(work, 0o755))
	must(t, m.sweepWork(time.Now()))
	must(t, m.sweepWork(time.Now().Add(2*workKeep)))
	if _, err := os.Stat(work); err != nil {
		t.Fatal(err)
	}
}

// A list that cannot be read gives no access, and a service keeps the agents that it had
// when the owner permits one more.
func TestOwnAgentFiles(t *testing.T) {
	file := filepath.Join(t.TempDir(), "own.json")
	must(t, os.WriteFile(file, []byte("{"), 0o600))
	o := &OwnAgents{File: file}
	if _, ok := o.Use("gco_x"); ok || len(o.List()) != 0 {
		t.Fatal("access with a file that is not good")
	}
	if _, err := os.Stat(file + ".bad"); err != nil {
		t.Fatal(err)
	}
	a, err := o.Add("x", OwnRights{})
	must(t, err)
	if _, ok := o.Use(""); ok {
		t.Fatal("an agent that waits for its token has access with no token")
	}
	_, err = o.Mint(a.ID)
	must(t, err)
	if _, err := o.Mint(a.ID); err == nil {
		t.Fatal("a second token for one agent")
	}
	for i := range ownTasksMax + 5 {
		o.note(a, fmt.Sprint("task ", i))
	}
	if n := len(slices.Collect(maps.Keys(o.st.Tasks))); n != ownTasksMax {
		t.Fatalf("%d names of tasks", n)
	}

	c, f, _ := newConnectorAdmin(t)
	ctx := context.Background()
	f.conns = append(f.conns, map[string]any{"service": "linear", "connectionName": "default"})
	must(t, c.oldServices(ctx)) // the page reads the lists first
	must(t, c.SetAccess(ctx, "linear", Access{Scopes: []AgentScope{{"multica", "app"}}}, nil))
	must(t, c.allowAgent(ctx, a.ref(), []string{"hackernews", "linear"}))
	if !c.AccessOf(ctx, "hackernews").All || len(c.AccessOf(ctx, "linear").Scopes) != 1 || !slices.Equal(c.servicesOf(a.ref()), []string{"hackernews", "linear"}) {
		t.Fatalf("%+v %+v", c.AccessOf(ctx, "hackernews"), c.AccessOf(ctx, "linear"))
	}
	if err := c.allowAgent(ctx, AgentRef{"own", "own", "b"}, []string{"linear", "bad name"}); err == nil || len(c.servicesOf(AgentRef{"own", "own", "b"})) != 0 {
		t.Fatalf("a part of the list is saved: %v", err)
	}
	c.dropAgent(a.ref())
	if a := c.AccessOf(ctx, "linear"); len(a.Agents) != 0 || len(a.Scopes) != 1 {
		t.Fatalf("%+v", a)
	}
}
