package broker

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// fakeMobbin is an OAuth server, an MCP server and a picture host.
type fakeMobbin struct {
	t         *testing.T
	srv       *httptest.Server
	mu        sync.Mutex
	registers int
	refreshes int
	inits     int
	calls     []string // tool names
	challenge string
	access    string // valid token
	refresh   string
	session   string
	sse       bool
	refuse    int // status of the next refreshes (0: good)
}

func newFakeMobbin(t *testing.T) *fakeMobbin {
	f := &fakeMobbin{t: t}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"resource": f.srv.URL + "/mcp", "authorization_servers": []string{f.srv.URL + "/auth/v1"}, "scopes_supported": []string{"openid"}})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server/auth/v1", func(w http.ResponseWriter, r *http.Request) {
		u := f.srv.URL + "/auth/v1/oauth/"
		reply(w, 200, map[string]any{"issuer": f.srv.URL + "/auth/v1", "authorization_endpoint": u + "authorize", "token_endpoint": u + "token", "registration_endpoint": u + "register",
			"scopes_supported": []string{"openid", "email", "offline_access"}})
	})
	mux.HandleFunc("POST /auth/v1/oauth/register", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			RedirectURIs []string `json:"redirect_uris"`
			Auth         string   `json:"token_endpoint_auth_method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if len(in.RedirectURIs) != 1 || in.RedirectURIs[0] != "http://localhost:3200/mobbin/callback" || in.Auth != "none" {
			t.Errorf("registration %+v", in)
		}
		f.mu.Lock()
		f.registers++
		f.mu.Unlock()
		reply(w, 201, map[string]any{"client_id": "client-1"})
	})
	mux.HandleFunc("POST /auth/v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Form.Get("client_id") != "client-1" {
			t.Errorf("token request %v", r.Form)
		}
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if r.Form.Get("code") != "good-code" || base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge || r.Form.Get("redirect_uri") != "http://localhost:3200/mobbin/callback" {
				reply(w, 400, map[string]any{"error": "invalid_grant"})
				return
			}
		case "refresh_token":
			f.refreshes++
			if f.refuse != 0 {
				reply(w, f.refuse, map[string]any{"error": "invalid_grant"})
				return
			}
			if r.Form.Get("refresh_token") != f.refresh {
				reply(w, 400, map[string]any{"error": "refresh_token_already_used"})
				return
			}
		}
		n := f.refreshes
		f.access, f.refresh = fmt.Sprintf("access-%d", n), fmt.Sprintf("refresh-%d", n)
		reply(w, 200, map[string]any{"access_token": f.access, "refresh_token": f.refresh, "token_type": "bearer", "expires_in": 3600})
	})
	mux.HandleFunc("POST /mcp", f.mcp)
	mux.HandleFunc("GET /shot.webp", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the login went to the picture host")
		}
		w.Header().Set("Content-Type", "image/webp")
		_, _ = io.WriteString(w, "webp:"+r.URL.Query().Get("b"))
	})
	mux.HandleFunc("GET /page", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "<html>") })
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeMobbin) mcp(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+f.access || f.access == "" {
		w.WriteHeader(401)
		return
	}
	var rq struct {
		ID     json.RawMessage
		Method string
		Params struct {
			Name      string
			Arguments map[string]any
		}
	}
	_ = json.NewDecoder(r.Body).Decode(&rq)
	if rq.Method == "initialize" {
		f.inits++
		f.session = fmt.Sprintf("s%d", f.inits)
		w.Header().Set("Mcp-Session-Id", f.session)
	} else if r.Header.Get("Mcp-Session-Id") != f.session {
		w.WriteHeader(404)
		return
	}
	var res any
	switch rq.Method {
	case "initialize":
		res = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}}
	case "notifications/initialized":
		w.WriteHeader(202)
		return
	case "tools/list":
		tool := func(n string) map[string]any {
			return map[string]any{"name": n, "description": "d", "inputSchema": map[string]any{"type": "object"}, "outputSchema": map[string]any{"type": "object"}}
		}
		res = map[string]any{"tools": []any{tool("search_screens"), tool("search_flows"), tool("search_sections"), tool("save_content"), tool("add_comment")}}
	case "tools/call":
		f.calls = append(f.calls, rq.Params.Name)
		txt, _ := json.Marshal(map[string]any{"image_url": f.srv.URL + "/shot.webp?a=1&b=2", "page": f.srv.URL + "/page", "q": rq.Params.Arguments["query"]})
		res = map[string]any{"content": []any{map[string]any{"type": "text", "text": string(txt)}, map[string]any{"type": "image", "data": "AAAA", "mimeType": "image/webp"}}}
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": rq.ID, "result": res})
	if f.sse {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, ": hello\n\nevent: message\ndata: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\nevent: message\ndata: %s\n\n", b)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(b)
}

type mobbinFix struct {
	*pageFix
	mb   *fakeMobbin
	s    *MobbinService
	jobs *JobService
	api  string
	now  time.Time
}

func newMobbinFix(t *testing.T) *mobbinFix {
	f := &mobbinFix{pageFix: newPageFix(t), mb: newFakeMobbin(t), jobs: &JobService{}, now: time.Now()}
	f.s = f.service(filepath.Join(t.TempDir(), "mobbin.json"))
	f.a.Mobbin = f.s
	srv := httptest.NewServer(SandboxAPI(f.jobs, nil, f.s, nil))
	t.Cleanup(srv.Close)
	f.api = srv.URL
	return f
}

func (f *mobbinFix) service(file string) *MobbinService {
	return &MobbinService{Jobs: f.jobs, Agents: []string{"mia"}, File: file, PageURL: "http://localhost:3200",
		MCPURL: f.mb.srv.URL + "/mcp", AllowHTTP: true, Now: func() time.Time { return f.now }}
}

// begin starts the sign-in and returns the state value.
func (f *mobbinFix) begin() string {
	f.t.Helper()
	code, b := f.post("/api/mobbin/connect")
	var out struct{ URL string }
	if code != 200 || json.Unmarshal([]byte(b), &out) != nil {
		f.t.Fatalf("connect: %d %s", code, b)
	}
	u, err := url.Parse(out.URL)
	must(f.t, err)
	q := u.Query()
	if u.Path != "/auth/v1/oauth/authorize" || q.Get("client_id") != "client-1" || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" ||
		q.Get("redirect_uri") != "http://localhost:3200/mobbin/callback" || q.Get("resource") != f.mb.srv.URL+"/mcp" || q.Get("scope") != "openid offline_access" || len(q.Get("state")) < 32 {
		f.t.Fatalf("authorize URL %s", out.URL)
	}
	f.mb.mu.Lock()
	f.mb.challenge = q.Get("code_challenge")
	f.mb.mu.Unlock()
	return q.Get("state")
}

// back opens the callback as the browser does: no key and no cookie.
func (f *mobbinFix) back(query string) {
	f.t.Helper()
	c := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := c.Get(f.url + "/mobbin/callback?" + query)
	must(f.t, err)
	r.Body.Close()
	if r.StatusCode != http.StatusSeeOther || r.Header.Get("Location") != "/" {
		f.t.Fatalf("callback: %d %q", r.StatusCode, r.Header.Get("Location"))
	}
}

func (f *mobbinFix) connect() {
	f.t.Helper()
	f.back("code=good-code&state=" + f.begin())
	if v := f.s.view(); v.State != "ok" {
		f.t.Fatalf("after the sign-in: %+v", v)
	}
}

func (f *mobbinFix) ask(agent, method, path, body string) (int, string) {
	f.t.Helper()
	tok := f.jobs.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: agent, Kind: key.KindIssue, TaskID: "i1"}})
	rq, _ := http.NewRequest(method, f.api+path, strings.NewReader(body))
	rq.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(rq)
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

const searchBody = `{"tool":"search_screens","arguments":{"query":"piano lesson"}}`

func TestMobbinSignInAndSearch(t *testing.T) {
	for _, sse := range []bool{false, true} {
		f := newMobbinFix(t)
		f.mb.sse = sse
		if c, b := f.ask("mia", "POST", "/v1/mobbin", searchBody); c != 409 || !strings.Contains(b, "broker page") {
			t.Fatalf("not connected: %d %s", c, b)
		}
		f.connect()
		c, b := f.ask("mia", "POST", "/v1/mobbin", searchBody)
		if c != 200 || !strings.Contains(b, "piano lesson") || !strings.Contains(b, `"mimeType":"image/webp"`) {
			t.Fatalf("search: %d %s", c, b)
		}
		c, b = f.ask("mia", "GET", "/v1/mobbin/tools", "")
		if c != 200 || strings.Count(b, `"name"`) != 3 || strings.Contains(b, "save_content") || strings.Contains(b, "outputSchema") {
			t.Fatalf("tools: %d %s", c, b)
		}
		if f.mb.inits != 1 {
			t.Fatalf("%d sessions, want 1", f.mb.inits)
		}
		// The page and its state never have a token.
		_, st := f.do("GET", "/api/state", pageKey, "", false)
		if !strings.Contains(st, `"mobbin":{"state":"ok"`) || strings.Contains(st, "access-") || strings.Contains(st, "refresh-") {
			t.Fatalf("state %s", st)
		}
		if fi, err := os.Stat(f.s.File); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("login file: %v %v", fi, err)
		}
	}
}

func TestMobbinRefusesOtherAgentsAndTools(t *testing.T) {
	f := newMobbinFix(t)
	f.connect()
	for _, p := range [][2]string{{"POST", "/v1/mobbin"}, {"GET", "/v1/mobbin/tools"}, {"GET", "/v1/mobbin/image?url=x"}} {
		if c, b := f.ask("codex", p[0], p[1], searchBody); c != 403 {
			t.Errorf("%v for another agent: %d %s", p, c, b)
		}
	}
	for _, tool := range []string{"save_content", "add_comment", "create_collection", "list_collections", ""} {
		if c, b := f.ask("mia", "POST", "/v1/mobbin", `{"tool":"`+tool+`","arguments":{}}`); c != 400 {
			t.Errorf("tool %q: %d %s", tool, c, b)
		}
	}
	if len(f.mb.calls) != 0 {
		t.Fatalf("calls %v", f.mb.calls)
	}
	r, err := http.Post(f.api+"/v1/mobbin", "application/json", strings.NewReader(searchBody))
	must(t, err)
	r.Body.Close()
	if r.StatusCode != 401 {
		t.Fatalf("no token: %d", r.StatusCode)
	}
}

func TestMobbinCallbackNeedsTheState(t *testing.T) {
	f := newMobbinFix(t)
	if r, _ := f.do("POST", "/api/mobbin/connect", "", "{}", true); r.StatusCode != 401 {
		t.Fatalf("connect with no key: %d", r.StatusCode)
	}
	f.back("code=good-code&state=") // nobody started a sign-in
	st := f.begin()
	f.back("code=good-code&state=wrong")
	if v := f.s.view(); v.State != "none" {
		t.Fatalf("wrong state: %+v", v)
	}
	f.back("code=good-code&state=" + st) // a wrong state does not end the right one
	if v := f.s.view(); v.State != "ok" {
		t.Fatalf("right state: %+v", v)
	}
	must(t, f.s.Disconnect())
	f.back("code=good-code&state=" + st) // one use
	if v := f.s.view(); v.State != "none" {
		t.Fatalf("second use: %+v", v)
	}
	st = f.begin()
	f.now = f.now.Add(11 * time.Minute)
	f.back("code=good-code&state=" + st)
	if v := f.s.view(); v.State != "none" || v.Error == "" {
		t.Fatalf("late: %+v", v)
	}
	f.back("error=access_denied&state=" + f.begin())
	if v := f.s.view(); v.State != "none" || !strings.Contains(v.Error, "access_denied") {
		t.Fatalf("refused: %+v", v)
	}
	if f.mb.registers != 1 {
		t.Fatalf("%d registrations, want 1", f.mb.registers)
	}
}

func TestMobbinRefresh(t *testing.T) {
	f := newMobbinFix(t)
	f.connect()
	f.now = f.now.Add(time.Hour)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if c, b := f.ask("mia", "POST", "/v1/mobbin", searchBody); c != 200 {
				t.Errorf("after the refresh: %d %s", c, b)
			}
		})
	}
	wg.Wait()
	if f.mb.refreshes != 1 {
		t.Fatalf("%d refreshes, want 1", f.mb.refreshes)
	}
	// A new broker reads the new login.
	s2 := f.service(f.s.File)
	if _, err := s2.call(context.Background(), "search_flows", nil); err != nil {
		t.Fatal(err)
	}
	// Mobbin ends the token before its time: one refresh, then the call works.
	f.mb.mu.Lock()
	f.mb.access = "other"
	f.mb.mu.Unlock()
	if _, err := s2.call(context.Background(), "search_flows", nil); err != nil || f.mb.refreshes != 2 {
		t.Fatalf("early end: %v, %d refreshes", err, f.mb.refreshes)
	}
}

func TestMobbinRefreshFaults(t *testing.T) {
	f := newMobbinFix(t)
	f.connect()
	f.now = f.now.Add(time.Hour)
	f.mb.refuse = 503 // a short fault keeps the login
	if c, b := f.ask("mia", "POST", "/v1/mobbin", searchBody); c != 502 || f.s.view().State != "ok" {
		t.Fatalf("503: %d %s %+v", c, b, f.s.view())
	}
	f.mb.refuse = 0
	if c, b := f.ask("mia", "POST", "/v1/mobbin", searchBody); c != 200 {
		t.Fatalf("after the fault: %d %s", c, b)
	}
	f.now = f.now.Add(time.Hour)
	f.mb.refuse = 400 // the login ended
	for range 2 {
		if c, b := f.ask("mia", "POST", "/v1/mobbin", searchBody); c != 409 || !strings.Contains(b, "broker page") {
			t.Fatalf("400: %d %s", c, b)
		}
	}
	if v := f.s.view(); v.State != "ended" || f.mb.refreshes != 3 {
		t.Fatalf("%+v, %d refreshes", v, f.mb.refreshes)
	}
	f.mb.refuse = 0
	f.connect()
}

func TestMobbinKeepsTheNewLoginWhenTheDiskFails(t *testing.T) {
	f := newMobbinFix(t)
	f.connect()
	dir := filepath.Dir(f.s.File)
	good := f.s.File
	f.s.File = filepath.Join(dir, "mobbin.json", "no") // a file is not a folder
	f.now = f.now.Add(time.Hour)
	if c, b := f.ask("mia", "POST", "/v1/mobbin", searchBody); c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	f.s.File = good
	if c, b := f.ask("mia", "POST", "/v1/mobbin", searchBody); c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	if b, _ := os.ReadFile(good); !strings.Contains(string(b), "refresh-1") {
		t.Fatal("the next call did not write the login")
	}
}

func TestMobbinNewSession(t *testing.T) {
	f := newMobbinFix(t)
	f.connect()
	f.ask("mia", "POST", "/v1/mobbin", searchBody)
	f.mb.mu.Lock()
	f.mb.session = "ended"
	f.mb.mu.Unlock()
	if c, b := f.ask("mia", "POST", "/v1/mobbin", searchBody); c != 200 || f.mb.inits != 2 {
		t.Fatalf("%d %s, %d sessions", c, b, f.mb.inits)
	}
}

func TestMobbinImage(t *testing.T) {
	f := newMobbinFix(t)
	f.connect()
	img := "/v1/mobbin/image?url=" + url.QueryEscape(f.mb.srv.URL+"/shot.webp?a=1&b=2")
	if c, b := f.ask("mia", "GET", img, ""); c != 404 {
		t.Fatalf("a URL from no result: %d %s", c, b)
	}
	f.ask("mia", "POST", "/v1/mobbin", searchBody)
	if c, b := f.ask("mia", "GET", img, ""); c != 200 || b != "webp:2" {
		t.Fatalf("picture: %d %s", c, b)
	}
	if c, b := f.ask("mia", "GET", "/v1/mobbin/image?url="+url.QueryEscape(f.mb.srv.URL+"/page"), ""); c != 502 || strings.Contains(b, "<html>") {
		t.Fatalf("not a picture: %d %s", c, b)
	}
}

func TestMobbinDisconnect(t *testing.T) {
	f := newMobbinFix(t)
	f.connect()
	if c, b := f.post("/api/mobbin/disconnect"); c != 204 {
		t.Fatalf("%d %s", c, b)
	}
	if b, _ := os.ReadFile(f.s.File); strings.Contains(string(b), "refresh-") || strings.Contains(string(b), "access-") {
		t.Fatal("the login is still on disk")
	}
	if c, _ := f.ask("mia", "POST", "/v1/mobbin", searchBody); c != 409 {
		t.Fatalf("search after disconnect: %d", c)
	}
}

func TestMobbinOff(t *testing.T) {
	f := newPageFix(t)
	if c, _ := f.post("/api/mobbin/connect"); c != 404 {
		t.Fatalf("connect: %d", c)
	}
	if r, _ := f.do("GET", "/mobbin/callback?state=x", "", "", false); r.StatusCode != 404 {
		t.Fatalf("callback: %d", r.StatusCode)
	}
	if _, st := f.do("GET", "/api/state", pageKey, "", false); !strings.Contains(st, `"mobbin":{"state":"off"`) {
		t.Fatal(st)
	}
}

// The broker loads the login at its start, so the first runs see the sign-in.
func TestMobbinLoad(t *testing.T) {
	file := filepath.Join(t.TempDir(), "mobbin.json")
	must(t, os.WriteFile(file, []byte(`{"refresh_token":"r"}`), 0o600))
	s := &MobbinService{Agents: []string{"all"}, File: file}
	s.Load()
	// An other call holds the lock: OnFor cannot read the file now.
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.OnFor(key.Key{Platform: key.PlatformMultica, Agent: "dev"}) {
		t.Error("the sign-in is not loaded")
	}
}

// A change of the sign-in changes the tool skills of the agents.
func TestMobbinChangedStartsASkillsPlan(t *testing.T) {
	f := newMobbinFix(t)
	n := 0
	f.s.Changed = func() { n++ }
	want := func(what string, calls int) {
		t.Helper()
		if n != calls {
			t.Errorf("%s: %d calls, want %d", what, n, calls)
		}
	}
	f.s.Load()
	want("the first read", 0)
	f.back("error=access_denied&state=" + f.begin())
	want("a sign-in that failed", 0)
	f.connect()
	want("the sign-in", 1)
	f.connect()
	want("a second sign-in", 1)
	must(t, f.s.Disconnect())
	want("disconnect", 2)
	f.connect()
	// The login ends at a search.
	f.mb.mu.Lock()
	f.mb.refuse = 400
	f.mb.mu.Unlock()
	f.now = f.now.Add(2 * time.Hour)
	f.ask("mia", "POST", "/v1/mobbin", searchBody)
	want("the login ended", 4)
	again := f.service(f.s.File)
	again.Changed = f.s.Changed
	again.Load()
	want("a new broker", 4)

}
