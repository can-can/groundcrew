package broker

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

type connFix struct {
	t    *testing.T
	jobs *JobService
	s    *ConnectorService
	url  string
	mu   sync.Mutex
	seen []string // "METHOD path?query auth=<Authorization>"
}

func newConnFix(t *testing.T) *connFix {
	f := &connFix{t: t, jobs: &JobService{}}
	oc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.seen = append(f.seen, r.Method+" "+r.URL.RequestURI()+" auth="+r.Header.Get("Authorization")+" body="+string(b)+" cookie="+r.Header.Get("Cookie"))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/fails") {
			w.WriteHeader(422)
		}
		_, _ = w.Write([]byte(`{"success":true,"path":"` + r.URL.Path + `"}`))
	}))
	t.Cleanup(oc.Close)
	tf := filepath.Join(t.TempDir(), "tok")
	must(t, os.WriteFile(tf, []byte("rt-secret\n"), 0o600))
	f.s = &ConnectorService{Jobs: f.jobs, Agents: []string{"ag-1"}, BaseURL: oc.URL, TokenFile: tf}
	srv := httptest.NewServer(SandboxAPI(f.jobs, nil, nil, nil, f.s))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *connFix) token(agent string) string {
	return f.jobs.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: agent, Kind: key.KindIssue, TaskID: "i"}})
}

func (f *connFix) do(method, path, tok, body string) (int, string) {
	f.t.Helper()
	rq, _ := http.NewRequest(method, f.url+path, strings.NewReader(body))
	if tok != "" {
		rq.Header.Set("Authorization", "Bearer "+tok)
	}
	rq.Header.Set("Cookie", "from=sandbox")
	if body != "" {
		rq.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(rq)
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// An agent lists, searches and runs actions; the connector gets the runtime
// token of the broker and never the token or the cookie of the sandbox.
func TestConnectorSendsAllowedCalls(t *testing.T) {
	f := newConnFix(t)
	tok := f.token("ag-1")
	for _, c := range []struct{ method, path, body, want string }{
		{"GET", "/v1/connector/v1/apps", "", "GET /v1/apps auth=Bearer rt-secret body= cookie="},
		{"GET", "/v1/connector/v1/apps/services/github", "", "GET /v1/apps/services/github auth=Bearer rt-secret body= cookie="},
		{"GET", "/v1/connector/v1/providers", "", "GET /v1/providers auth=Bearer rt-secret body= cookie="},
		{"GET", "/v1/connector/v1/actions?service=github", "", "GET /v1/actions?service=github auth=Bearer rt-secret body= cookie="},
		{"GET", "/v1/connector/v1/actions/search?q=send%20mail&limit=3", "", "GET /v1/actions/search?q=send%20mail&limit=3 auth=Bearer rt-secret body= cookie="},
		{"GET", "/v1/connector/v1/actions/gmail.send_email", "", "GET /v1/actions/gmail.send_email auth=Bearer rt-secret body= cookie="},
		{"POST", "/v1/connector/v1/actions/gmail.send_email", `{"input":{"to":"a@example.test"}}`, `POST /v1/actions/gmail.send_email auth=Bearer rt-secret body={"input":{"to":"a@example.test"}} cookie=`},
	} {
		status, body := f.do(c.method, c.path, tok, c.body)
		if status != 200 || !strings.Contains(body, `"success":true`) {
			t.Fatalf("%s %s: %d %s", c.method, c.path, status, body)
		}
		f.mu.Lock()
		got := f.seen[len(f.seen)-1]
		f.mu.Unlock()
		if got != c.want {
			t.Fatalf("%s %s: the connector got %q, want %q", c.method, c.path, got, c.want)
		}
	}
}

// The status and the body of the connector go back to the agent as they are.
func TestConnectorGivesBackTheStatus(t *testing.T) {
	f := newConnFix(t)
	status, body := f.do("POST", "/v1/connector/v1/actions/fails", f.token("ag-1"), `{}`)
	if status != 422 || !strings.Contains(body, "/v1/actions/fails") {
		t.Fatalf("got %d %s", status, body)
	}
}

// An agent cannot make, change or read connections, use the raw proxy,
// triggers, MCP or the admin API. Nothing of these gets to the connector.
func TestConnectorRefusesOtherPaths(t *testing.T) {
	f := newConnFix(t)
	tok := f.token("ag-1")
	for _, c := range [][2]string{
		{"GET", "/v1/connector/v1/connections"},
		{"POST", "/v1/connector/v1/connections/github/connect/api-key"},
		{"POST", "/v1/connector/v1/proxy/github"},
		{"POST", "/v1/connector/v1/providers/x/triggers/y/execute"},
		{"GET", "/v1/connector/v1/providers/github/setup"},
		{"POST", "/v1/connector/mcp"},
		{"GET", "/v1/connector/api/connections"},
		{"PUT", "/v1/connector/api/connections/github"},
		{"GET", "/v1/connector/openapi.json"},
		{"DELETE", "/v1/connector/v1/actions/gmail.send_email"},
		{"POST", "/v1/connector/v1/actions/search"},
		{"POST", "/v1/connector/v1/apps"},
		{"GET", "/v1/connector/v1/actions/a/b"},
		{"GET", "/v1/connector/v1/actions/%2e%2e/connections"},
	} {
		status, body := f.do(c[0], c[1], tok, "")
		if status != 403 && status != 404 && status != 301 {
			t.Errorf("%s %s: %d %s, want a refusal", c[0], c[1], status, body)
		}
	}
	if len(f.seen) != 0 {
		t.Fatalf("the connector got %q", f.seen)
	}
}

// No token, a wrong token, an agent that is not in the list, no token file.
func TestConnectorAccess(t *testing.T) {
	f := newConnFix(t)
	if status, _ := f.do("GET", "/v1/connector/v1/apps", "", ""); status != 401 {
		t.Errorf("no token: %d, want 401", status)
	}
	if status, _ := f.do("GET", "/v1/connector/v1/apps", "wrong", ""); status != 401 {
		t.Errorf("wrong token: %d, want 401", status)
	}
	if status, body := f.do("GET", "/v1/connector/v1/apps", f.token("ag-2"), ""); status != 403 || !strings.Contains(body, "GC_CONNECTOR_AGENTS") {
		t.Errorf("other agent: %d %s, want 403", status, body)
	}
	must(t, os.Remove(f.s.TokenFile))
	if status, body := f.do("GET", "/v1/connector/v1/apps", f.token("ag-1"), ""); status != 503 || strings.Contains(body, "rt-secret") {
		t.Errorf("no token file: %d %s, want 503", status, body)
	}
	if len(f.seen) != 0 {
		t.Fatalf("the connector got %q", f.seen)
	}
}

// With no URL or no agents the API is off: the path gives 404 as before.
func TestConnectorOff(t *testing.T) {
	jobs := &JobService{}
	for _, s := range []*ConnectorService{nil, {Jobs: jobs, Agents: []string{"all"}}, {Jobs: jobs, BaseURL: "http://x", TokenFile: "/x"}} {
		srv := httptest.NewServer(SandboxAPI(jobs, nil, nil, nil, s))
		resp, err := http.Get(srv.URL + "/v1/connector/v1/apps")
		must(t, err)
		resp.Body.Close()
		srv.Close()
		if resp.StatusCode == 200 || resp.StatusCode == 403 || resp.StatusCode == 503 {
			t.Errorf("%+v: %d, want the answer of an API that is off", s, resp.StatusCode)
		}
	}
}
