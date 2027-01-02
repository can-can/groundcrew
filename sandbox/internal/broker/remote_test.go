package broker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
)

const (
	remoteTestHost = "agents.example.com"
	remoteTestURL  = "https://" + remoteTestHost + remotePath
)

// remoteFix is a broker with the remote entry: a real portal, store, list of agents and
// listener. The internet (tunnelWay) and the setup helper are not real.
type remoteFix struct {
	*ownFix
	e    *RemoteEntry
	way  *tunnelWay
	http *http.Client // of an agent in the cloud
	stop func()       // the stop of the broker

	hmu   sync.Mutex
	jobs  []string // the jobs of the setup helper
	fault string   // the next "open" job fails with this text
}

// tunnelWay is the way from the public address to the broker: Cloudflare, cloudflared and
// the relay "door".
type tunnelWay struct {
	mu    sync.Mutex
	e     *RemoteEntry
	state string // "": it works; "dns", "530", "502", "other", "silent"
}

func (w *tunnelWay) set(state string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.state = state
}

func (w *tunnelWay) RoundTrip(r *http.Request) (*http.Response, error) {
	w.mu.Lock()
	state, e := w.state, w.e
	w.mu.Unlock()
	answer := func(code int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
	e.mu.Lock()
	open, addr := e.srv != nil, e.addr
	e.mu.Unlock()
	switch {
	case r.URL.Hostname() != remoteTestHost || state == "dns":
		return nil, &net.DNSError{Err: "no such host", Name: r.URL.Hostname(), IsNotFound: true}
	case state == "silent":
		return nil, errors.New("timeout")
	case state == "530":
		return answer(530, "error code: 1033")
	case state == "other":
		return answer(200, "<html>a different program</html>")
	case state == "502" || !open:
		return answer(502, "bad gateway")
	}
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host, out.Host = "http", addr.String(), r.URL.Host
	return http.DefaultTransport.RoundTrip(out)
}

func newRemoteFix(t *testing.T) *remoteFix {
	t.Helper()
	f := &remoteFix{ownFix: newOwnFix(t)}
	dir := t.TempDir()
	agents := &OwnAgents{File: filepath.Join(dir, "remote-agents.json"), Scope: RemoteScope, TokenHead: RemoteTokenHead, Now: f.clock}
	agents.Ended = f.o.EndedIn(nil)
	f.a.Helper = &Helper{A: f.a, File: filepath.Join(dir, "helper.json")}
	f.e = &RemoteEntry{Agents: agents, Connectors: f.a.Connectors, Store: NewSecrets(&secretstore.Memory{}, t.TempDir(), "", nil), Helper: f.a.Helper,
		File: filepath.Join(dir, "remote-entry.json"), TokenFile: filepath.Join(dir, "mem", "token"), Listen: "127.0.0.1:0", Version: "test",
		reachTime: 200 * time.Millisecond, retryTime: 5 * time.Millisecond, closeTime: 10 * time.Millisecond}
	must(t, os.MkdirAll(filepath.Dir(f.e.TokenFile), 0o700))
	f.way = &tunnelWay{e: f.e}
	f.http = &http.Client{Transport: f.way}
	f.e.Client = f.http
	f.a.Remote = f.e
	srv := httptest.NewServer(NewAdminAPI(f.a, false).Handler())
	t.Cleanup(srv.Close)
	f.page.url = srv.URL
	f.run()
	t.Cleanup(func() { f.stop() })

	// The setup helper.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			j, ok := f.a.Helper.Next(ctx)
			if !ok {
				continue
			}
			f.hmu.Lock()
			f.jobs = append(f.jobs, j.Action+" "+j.Platform)
			n := HelperNote{HelperJob: j, State: stepDone}
			if f.fault != "" && j.Platform == "open" {
				n.State, n.Text, f.fault = stepFailed, f.fault, ""
			}
			f.hmu.Unlock()
			_ = f.a.Helper.Note(n)
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	f.until("the setup helper asks for work", f.a.Helper.Here)
	return f
}

// run starts the entry, as the broker does.
func (f *remoteFix) run() {
	e := f.e
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Run(ctx); close(done) }()
	f.stop = func() { cancel(); <-done; e.Shutdown(context.Background()) }
	f.until("the entry starts", func() bool { e.mu.Lock(); defer e.mu.Unlock(); return e.ctx != nil })
}

func (f *remoteFix) until(what string, good func() bool) {
	f.t.Helper()
	for end := time.Now().Add(5 * time.Second); !good(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			f.t.Fatalf("it did not come: %s\nthe view: %+v", what, f.e.View())
		}
	}
}

func (f *remoteFix) did() []string {
	f.hmu.Lock()
	defer f.hmu.Unlock()
	return slices.Clone(f.jobs)
}

func (f *remoteFix) remote() (v RemoteView) {
	f.t.Helper()
	must(f.t, json.Unmarshal([]byte(f.owner(200, "GET", "/api/remote", "")), &v))
	return v
}

// fakeTunnelKey has the form of a key of Cloudflare.
func fakeTunnelKey(secret string) string {
	return base64.StdEncoding.EncodeToString([]byte(`{"a":"acc","t":"tun","s":"` + secret + `"}`))
}

// open turns the entry on, and waits until it works.
func (f *remoteFix) open() {
	f.t.Helper()
	f.owner(202, "POST", "/api/remote/open", `{"address":"`+remoteTestURL+`","tunnel_key":"`+fakeTunnelKey("one")+`"}`)
	f.until("the entry is open", func() bool { v := f.e.View(); return v.Open && v.Connected && !v.Opening })
}

// add makes a remote agent.
func (f *remoteFix) add(name, choices string) (k RemoteKey) {
	f.t.Helper()
	if choices != "" {
		choices = "," + choices
	}
	must(f.t, json.Unmarshal([]byte(f.owner(200, "POST", "/api/remote/agents", `{"name":"`+name+`"`+choices+`}`)), &k))
	return k
}

const listTools = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`

// raw sends one request from the internet. host is the name in the request ("": the good one).
func (f *remoteFix) raw(method, path, tok, host, body string) (int, http.Header, string) {
	f.t.Helper()
	f.e.mu.Lock()
	addr := f.e.addr
	f.e.mu.Unlock()
	rq, err := http.NewRequest(method, "http://"+addr.String()+path, strings.NewReader(body))
	must(f.t, err)
	rq.Host = remoteTestHost
	if host != "" {
		rq.Host = host
	}
	if tok != "" {
		rq.Header.Set("Authorization", "Bearer "+tok)
	}
	rq.Header.Set("Content-Type", "application/json")
	rq.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultTransport.RoundTrip(rq)
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

type withKey struct {
	token string
	next  http.RoundTripper
}

func (b withKey) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// agent connects an MCP client, as an agent in the cloud does.
func (f *remoteFix) agent(tok string) *mcp.ClientSession {
	f.t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "duet", Version: "1"}, nil)
	s, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: remoteTestURL, MaxRetries: -1,
		HTTPClient: &http.Client{Transport: withKey{tok, f.way}}}, nil)
	must(f.t, err)
	f.t.Cleanup(func() { _ = s.Close() })
	return s
}

func (f *remoteFix) canUse(s *mcp.ClientSession) (out RemoteUse) {
	f.t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "what_can_i_use"})
	must(f.t, err)
	b, err := json.Marshal(res.StructuredContent)
	must(f.t, err)
	must(f.t, json.Unmarshal(b, &out))
	if res.IsError || len(res.Content) == 0 {
		f.t.Fatalf("the answer: %+v", res)
	}
	return out
}

// Scenarios 3, 6 and 8: the agent sees only what the owner ticked for it by name.
func TestRemoteAgentSeesWhatTheOwnerTicked(t *testing.T) {
	f := newRemoteFix(t)
	f.open()
	// A service for all agents does not count for a remote agent.
	if !f.a.Connectors.AccessOf(context.Background(), "linear").All {
		t.Fatal("linear is not for all agents, so this test proves nothing")
	}
	nothing := f.add("Claude Duet", "")
	if nothing.Address != remoteTestURL || !strings.HasPrefix(nothing.Key, RemoteTokenHead) {
		t.Fatalf("the answer for the owner: %s %d", nothing.Address, len(nothing.Key))
	}
	s := f.agent(nothing.Key)
	use := f.canUse(s)
	if use.Agent != "Claude Duet" || len(use.Services) != 0 || use.Artifacts || !strings.Contains(use.Note, "has not turned on anything") || !strings.Contains(use.Note, "page Tools") {
		t.Fatalf("with nothing ticked: %+v", use)
	}
	tools, err := s.ListTools(context.Background(), nil)
	must(t, err)
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "what_can_i_use" || !tools.Tools[0].Annotations.ReadOnlyHint {
		t.Fatalf("the tools: %+v", tools.Tools)
	}
	if _, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "run_job"}); err == nil {
		t.Fatal("there is a tool for jobs")
	}

	// The level of the service itself does not count either.
	must(t, f.a.Connectors.SetLevel("linear", ConnectorAll))
	some := f.add("Second", `"artifacts":true,"services":["linear"]`)
	use = f.canUse(f.agent(some.Key))
	if use.Agent != "Second" || !slices.Equal(use.Services, []OwnService{{"linear", "Linear", ConnectorRead}}) || !use.Artifacts || use.Note != "" {
		t.Fatalf("with one service: %+v", use)
	}
	// A change of the owner counts from the next call, with the same connection.
	must(t, f.a.Connectors.allowAgent(context.Background(), f.e.Agents.List()[1].ref(), []string{"linear"}))
	if use = f.canUse(s); len(use.Services) != 1 || use.Note != "" {
		t.Fatalf("after the tick: %+v", use)
	}
	// An own agent or a run does not get a right from it.
	if f.a.Connectors.AccessOf(context.Background(), "linear").serves((OwnAgent{ID: some.ID}).key("")) {
		t.Fatal("an own agent has the right of a remote agent")
	}
}

// Scenarios 9 and 10: the internet learns nothing.
func TestRemoteEntryTellsNothing(t *testing.T) {
	f := newRemoteFix(t)
	f.open()
	good := f.add("Claude Duet", "")
	gone := f.add("Gone", "")
	f.owner(204, "POST", "/api/remote/agents/"+gone.ID+"/remove", "")

	clean := func(h http.Header) http.Header { h = h.Clone(); h.Del("Date"); return h }
	code, head, body := f.raw("POST", remotePath, "", "", listTools)
	if code != 401 || body != "" || head.Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("with no key: %d %v %q", code, head, body)
	}
	for what, tok := range map[string]string{"wrong": RemoteTokenHead + "x", "removed": gone.Key, "no head": "abc", "cut": good.Key[:20], "old check": remoteCheckHead + "x"} {
		c, h, b := f.raw("POST", remotePath, tok, "", listTools)
		if c != code || b != body || !equalHeader(clean(h), clean(head)) {
			t.Errorf("a %s key is different from no key: %d %v %q", what, c, h, b)
		}
	}
	for _, v := range head {
		if s := strings.ToLower(strings.Join(v, " ")); strings.Contains(s, "groundcrew") || strings.Contains(s, "test") {
			t.Errorf("a header has the name or the version: %v", head)
		}
	}
	code, head, body = f.raw("GET", "/", "", "", "")
	if code != 404 || body != "" {
		t.Fatalf("a different address: %d %q", code, body)
	}
	for _, q := range []struct{ path, tok, host string }{
		{"/", good.Key, ""}, {"/api/status", "", ""}, {"/api/status", good.Key, ""}, {"/v1/me", good.Key, ""}, {"/mcp/", good.Key, ""}, {"/MCP", good.Key, ""}, {"/mcp/x", "", ""},
		{"/.well-known/oauth-protected-resource", "", ""}, {"/%6dcp/..", good.Key, ""},
		{remotePath, good.Key, "localhost"}, {remotePath, "", "door:8094"}, {remotePath, good.Key, "other.example.com"},
	} {
		c, h, b := f.raw("GET", q.path, q.tok, q.host, "")
		if c != code || b != body || !equalHeader(clean(h), clean(head)) {
			t.Errorf("%+v is different: %d %v %q", q, c, h, b)
		}
	}
	if c, _, b := f.raw("POST", remotePath, good.Key, "", listTools); c != 200 || !strings.Contains(b, "what_can_i_use") {
		t.Fatalf("the good key: %d %s", c, b)
	}
	if c, _, _ := f.raw("POST", remotePath, good.Key, "", strings.Repeat(" ", remoteBody+1)+listTools); c < 400 {
		t.Errorf("a body that is too long: %d", c)
	}
}

func equalHeader(a, b http.Header) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// Scenarios 12, 13 and 14.
func TestRemoteAgentKeys(t *testing.T) {
	f := newRemoteFix(t)
	f.open()
	k := f.add("Claude Duet", `"services":["linear"]`)
	s := f.agent(k.Key)
	works := func(tok string) bool {
		t.Helper()
		c, _, _ := f.raw("POST", remotePath, tok, "", listTools)
		if c != 200 && c != 401 {
			t.Fatalf("the status %d", c)
		}
		return c == 200
	}
	f.canUse(s)

	// A new key: the old one ends at once, and the choices stay.
	var next RemoteKey
	must(t, json.Unmarshal([]byte(f.owner(200, "POST", "/api/remote/agents/"+k.ID+"/key", "")), &next))
	if works(k.Key) || !works(next.Key) || next.Key == k.Key || next.ID != k.ID {
		t.Fatal("the old key works still, or the new one does not")
	}
	if _, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "what_can_i_use"}); err == nil {
		t.Fatal("a connection with the old key works still")
	}
	if use := f.canUse(f.agent(next.Key)); len(use.Services) != 1 {
		t.Fatalf("the choices after a new key: %+v", use)
	}
	v := f.owner(200, "GET", "/api/remote", "")
	files, _ := os.ReadFile(f.e.Agents.File)
	for _, secret := range []string{k.Key, next.Key, next.Key[len(RemoteTokenHead):], fakeTunnelKey("one")} {
		if strings.Contains(v, secret) || strings.Contains(string(files), secret) {
			t.Fatal("the page or the file has a key")
		}
	}

	// The two lists are apart, also with the same scope of the platform.
	own, _ := f.connect("Claude Code", `"services":["linear"]`)
	if works(own) {
		t.Fatal("the token of an own agent opens the remote entry")
	}
	for _, path := range []string{"/v1/me", "/v1/connector/v1/apps"} {
		if resp, _ := f.send("GET", path, next.Key, nil); resp.StatusCode != 401 {
			t.Fatalf("the key of a remote agent at %s: %d", path, resp.StatusCode)
		}
	}
	if resp, _ := f.page.do("GET", "/api/remote", next.Key, "", true); resp.StatusCode != 401 {
		t.Fatalf("the key of a remote agent in the portal: %d", resp.StatusCode)
	}

	// Remove access: the next request fails, and the agent is in no list.
	f.owner(204, "POST", "/api/remote/agents/"+k.ID+"/remove", "")
	if works(next.Key) || len(f.remote().Agents) != 0 {
		t.Fatal("the agent has access still")
	}
	if a := f.a.Connectors.AccessOf(context.Background(), "linear"); len(a.Agents) != 1 || a.Agents[0].Scope != ownScope {
		t.Fatalf("the list of the service: %+v", a)
	}
	f.owner(404, "POST", "/api/remote/agents/"+k.ID+"/remove", "")
	f.owner(404, "POST", "/api/remote/agents/"+k.ID+"/key", "")

	// 30 days with no request.
	old := f.add("Old", `"services":["linear"]`)
	f.later(ownLife)
	if works(old.Key) {
		t.Fatal("a key that nobody used for 30 days works")
	}
	must(t, f.e.Agents.CleanUp(context.Background(), f.clock()))
	if got := f.a.Connectors.servicesOf(AgentRef{Platform: "own", Scope: RemoteScope, Agent: old.ID}); len(got) != 0 {
		t.Fatalf("an agent that ended is in the list of %v", got)
	}
}

func TestRemoteAgentThatCannotBeMade(t *testing.T) {
	f := newRemoteFix(t)
	f.owner(400, "POST", "/api/remote/agents", `{"name":" "}`)
	f.owner(400, "POST", "/api/remote/agents", `{"name":`)
	f.owner(400, "POST", "/api/remote/agents", `{"name":"Claude Duet","services":["bad name"]}`)
	if f.e.Agents.load(); len(f.e.Agents.st.Agents) != 0 {
		t.Fatalf("an agent stays after a fault: %+v", f.e.Agents.st.Agents)
	}
	if resp, _ := f.page.do("POST", "/api/remote/agents", "", `{"name":"Claude Duet"}`, true); resp.StatusCode != 401 {
		t.Fatalf("with no sign-in: %d", resp.StatusCode)
	}
}

// Scenarios 18, 19 and 21.
func TestRemoteEntryOffAndOnAgain(t *testing.T) {
	f := newRemoteFix(t)
	f.open()
	k := f.add("Claude Duet", "")
	own, _ := f.connect("Claude Code", `"services":["linear"]`)
	s := f.agent(k.Key)
	f.canUse(s)
	if b, _ := os.ReadFile(f.e.TokenFile); string(b) != fakeTunnelKey("one") {
		t.Fatal("cloudflared does not get its key")
	}

	// A broker with a new version: the connection of the agent is good still.
	f.stop()
	resp, err := f.http.Post(remoteTestURL, "application/json", nil)
	must(t, err)
	if resp.Body.Close(); resp.StatusCode != 502 {
		t.Fatalf("after the stop of the broker: %d", resp.StatusCode)
	}
	old := f.e
	f.e = &RemoteEntry{Agents: &OwnAgents{File: old.Agents.File, Scope: RemoteScope, TokenHead: RemoteTokenHead, Now: f.clock}, Connectors: old.Connectors,
		Store: old.Store, Helper: old.Helper, File: old.File, TokenFile: old.TokenFile, Listen: old.Listen, Client: old.Client, closeTime: old.closeTime}
	f.way.mu.Lock()
	f.way.e = f.e
	f.way.mu.Unlock()
	f.run()
	if use := f.canUse(s); use.Agent != "Claude Duet" {
		t.Fatalf("after an update: %+v", use)
	}
	if got := f.did(); !slices.Equal(got, []string{"tunnel open"}) {
		t.Fatalf("an update changes the tunnel: %v", got)
	}

	must(t, f.e.Close())
	if v := f.e.View(); v.On || v.Open || v.Connected || v.Host != remoteTestHost || !v.HasKey || v.Fault != "" {
		t.Fatalf("after the switch off: %+v", v)
	}
	if _, err := net.DialTimeout("tcp", f.e.addr.String(), time.Second); err == nil {
		t.Fatal("the port is open after the switch off")
	}
	if _, err := os.Stat(f.e.TokenFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the key of the tunnel is in memory after the switch off")
	}
	f.want(200, "linear", "GET", "/v1/me", own, "")
	f.until("the tunnel is removed", func() bool { return slices.Equal(f.did(), []string{"tunnel open", "tunnel close"}) })
	f.until("the state has no tunnel", func() bool { f.e.mu.Lock(); defer f.e.mu.Unlock(); return !f.e.st.Tunnel })

	// On again, with the address and the key of before.
	must(t, f.e.Open("", ""))
	f.until("the entry is open again", func() bool { return f.e.View().Connected })
	if use := f.canUse(s); use.Agent != "Claude Duet" {
		t.Fatalf("after the switch on: %+v", use)
	}
}

// Scenario 20.
func TestRemoteEntryLosesTheConnection(t *testing.T) {
	f := newRemoteFix(t)
	f.open()
	ctx := context.Background()
	if v := f.remote(); v.Seen == nil || v.Lost != nil {
		t.Fatalf("%+v", v)
	}
	f.way.set("silent")
	f.e.look(ctx)
	v := f.remote()
	if v.Connected || v.Lost == nil || v.Seen == nil || !v.On || !v.Open || v.Fault != "The address "+remoteTestHost+" gives no answer." {
		t.Fatalf("with no connection: %+v", v)
	}
	since := *v.Lost
	f.e.look(ctx)
	if v := f.remote(); !v.Lost.Equal(since) {
		t.Fatalf("the time since when it is lost changes: %v %v", v.Lost, since)
	}
	f.way.set("")
	f.e.look(ctx)
	if v := f.remote(); !v.Connected || v.Lost != nil || v.Fault != "" {
		t.Fatalf("after it came back: %+v", v)
	}
	if got := f.did(); len(got) != 1 {
		t.Fatalf("the setup helper worked: %v", got)
	}
}

// Scenario 22.
func TestRemoteEntryWithALockedStore(t *testing.T) {
	f := newRemoteFix(t)
	f.open()
	var mu sync.Mutex
	locked := true
	f.e.mu.Lock()
	f.e.Locked = func() bool { mu.Lock(); defer mu.Unlock(); return locked }
	f.e.mu.Unlock()
	f.e.Refresh()
	v := f.remote()
	if !v.On || v.Open || v.Connected || !v.Locked {
		t.Fatalf("locked: %+v", v)
	}
	if _, err := os.Stat(f.e.TokenFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the key of the tunnel is in memory while the store is locked")
	}
	if b := f.owner(409, "POST", "/api/remote/open", `{}`); !strings.Contains(b, "locked") {
		t.Fatalf("open while it is locked: %s", b)
	}
	mu.Lock()
	locked = false
	mu.Unlock()
	f.e.Refresh()
	f.e.look(context.Background())
	if v := f.remote(); !v.Open || !v.Connected || v.Locked {
		t.Fatalf("after the unlock: %+v", v)
	}
	// The owner emptied the store.
	must(t, f.e.Store.Delete(secretTunnelKey))
	f.e.Refresh()
	if v := f.remote(); v.Open || v.HasKey || !strings.Contains(v.Fault, "key of the tunnel is gone") {
		t.Fatalf("with no key: %+v", v)
	}
}

// Scenario 25.
func TestRemoteEntryDoesNotOpen(t *testing.T) {
	for state, text := range map[string]string{
		"dns":    "Nobody knows the address " + remoteTestHost,
		"530":    "The key is not correct",
		"502":    "must be " + RemoteTarget,
		"other":  "Something else answers",
		"silent": "gives no answer",
		"helper": "The download of the tunnel failed.",
	} {
		t.Run(state, func(t *testing.T) {
			f := newRemoteFix(t)
			if state == "helper" {
				f.hmu.Lock()
				f.fault = text
				f.hmu.Unlock()
			} else {
				f.way.set(state)
			}
			f.owner(202, "POST", "/api/remote/open", `{"address":"`+remoteTestHost+`","tunnel_key":"`+fakeTunnelKey("one")+`"}`)
			if v := f.remote(); !v.Opening && v.Fault == "" {
				t.Fatalf("at the start: %+v", v)
			}
			f.until("the fault", func() bool { return f.e.View().Fault != "" })
			v := f.remote()
			if v.On || v.Open || v.Opening || !strings.Contains(v.Fault, text) || v.Host != remoteTestHost || !v.HasKey {
				t.Fatalf("%+v", v)
			}
			f.until("the tunnel is removed", func() bool { return slices.Equal(f.did(), []string{"tunnel open", "tunnel close"}) })
			// The owner corrects it, with the address of before.
			f.way.set("")
			f.until("the entry opens", func() bool { return f.e.Open("", "") == nil })
			f.until("the connection", func() bool { return f.e.View().Connected })
		})
	}
}

func TestRemoteEntryInput(t *testing.T) {
	f := newRemoteFix(t)
	key := fakeTunnelKey("one")
	for body, text := range map[string]string{
		`{}`:                                   "Give the public address",
		`{"address":"` + remoteTestHost + `"}`: "Give the key of the tunnel",
		`{"address":"10.1.2.3","tunnel_key":"x"}`:                  "address is not correct",
		`{"address":"` + remoteTestHost + `","tunnel_key":"eyJx"}`: "tunnel key is not correct",
	} {
		if b := f.owner(400, "POST", "/api/remote/open", body); !strings.Contains(b, text) {
			t.Errorf("%s: %s", body, b)
		}
	}
	if len(f.did()) != 0 || f.remote().On {
		t.Error("a wrong input starts the tunnel")
	}
	for in, want := range map[string]string{
		"https://Agents.Example.com/mcp/": remoteTestHost, "agents.example.com": remoteTestHost, " https://agents.example.com/ ": remoteTestHost,
		"http://agents.example.com": "", "https://agents.example.com:8443": "", "https://a@agents.example.com": "", "https://agents.example.com/x": "",
		"localhost": "", "x.localhost": "", "https://[::1]": "", "a..b.com": "", "-a.example.com": "", "": "",
	} {
		if got, err := remoteHost(in); got != want || (err == nil) != (want != "") {
			t.Errorf("remoteHost(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{key, " " + key + "\n", "docker run cloudflare/cloudflared:latest tunnel --no-autoupdate run --token " + key, `cloudflared service install "` + key + `"`} {
		if got, err := tunnelToken(in); got != key || err != nil {
			t.Errorf("tunnelToken: %q, %v", got, err)
		}
	}
	for _, in := range []string{"abc", base64.StdEncoding.EncodeToString([]byte(`{"a":"x"}`)), strings.Repeat("a", 9000)} {
		if _, err := tunnelToken(in); err == nil || strings.Contains(err.Error(), in) {
			t.Errorf("tunnelToken(%.20q): %v", in, err)
		}
	}
}

// Scenario 26: an installation that never used it has no port, no file and no work.
func TestRemoteEntryThatNobodyUsed(t *testing.T) {
	f := newRemoteFix(t)
	v := f.remote()
	if v.On || v.Open || v.HasKey || v.Fault != "" || len(v.Agents) != 0 || v.Target != RemoteTarget {
		t.Fatalf("%+v", v)
	}
	f.e.Refresh()
	f.owner(204, "POST", "/api/remote/close", "")
	if f.e.addr != nil || len(f.did()) != 0 {
		t.Fatalf("a port or a job: %v %v", f.e.addr, f.did())
	}
	for _, file := range []string{f.e.File, f.e.TokenFile, f.e.Agents.File} {
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("there is a file %s", filepath.Base(file))
		}
	}
}

// A broker that stopped in the middle, or a file that is not readable: no tunnel stays.
func TestRemoteEntryRemovesAnOldTunnel(t *testing.T) {
	for _, state := range []string{`{"on":false,"host":"` + remoteTestHost + `","tunnel":true}`, `{bad`} {
		f := newRemoteFix(t)
		f.stop()
		must(t, os.WriteFile(f.e.File, []byte(state), 0o600))
		f.e = &RemoteEntry{Agents: f.e.Agents, Connectors: f.e.Connectors, Store: f.e.Store, Helper: f.e.Helper, File: f.e.File, TokenFile: f.e.TokenFile, Listen: f.e.Listen, closeTime: f.e.closeTime}
		f.run()
		f.until("the tunnel is removed", func() bool { return slices.Equal(f.did(), []string{"tunnel close"}) })
		if f.e.View().Open {
			t.Fatal("the entry is open")
		}
	}
}

// The key that the broker uses for its own address is good one time.
func TestRemoteCheckKeyIsGoodOneTime(t *testing.T) {
	f := newRemoteFix(t)
	f.open()
	f.e.mu.Lock()
	f.e.check = remoteCheck{key: remoteCheckHead + "abc", answer: "the answer"}
	f.e.mu.Unlock()
	if c, _, b := f.raw("POST", remotePath, remoteCheckHead+"abd", "", ""); c != 401 || b != "" {
		t.Fatalf("a wrong key: %d %q", c, b)
	}
	if c, _, b := f.raw("POST", remotePath, remoteCheckHead+"abc", "", ""); c != 200 || b != "the answer" {
		t.Fatalf("the key: %d %q", c, b)
	}
	if c, _, _ := f.raw("POST", remotePath, remoteCheckHead+"abc", "", ""); c != 401 {
		t.Fatalf("the key for a second time: %d", c)
	}
}
