package broker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeConnectorAdmin is the admin API of the connector, as far as the broker uses it.
type fakeConnectorAdmin struct {
	t     *testing.T
	seen  []string // "METHOD path body"
	conns []map[string]any
	mcp   fakeMCP
}

const fakeProviders = `[
 {"service":"hackernews","displayName":"Hacker News","categories":["News"],"authTypes":["no_auth"],"auth":[{"type":"no_auth"}],
  "actions":[{"id":"hackernews.top","name":"top","description":"Top stories","operationType":"read"}]},
 {"service":"linear","displayName":"Linear","categories":["Productivity"],"authTypes":["api_key","oauth2"],"auth":[{"type":"api_key","label":"API key"}],
  "actions":[{"id":"linear.list_issues","name":"list_issues","description":"List","operationType":"read"},
             {"id":"linear.create_issue","name":"create_issue","description":"Create","operationType":"write"},
             {"id":"linear.delete_issue","name":"delete_issue","description":"Delete","operationType":"destructive"}]},
 {"service":"gdrive","displayName":"Google Drive","categories":["Files"],"authTypes":["oauth2"],"auth":[{"type":"oauth2"}],"actions":[]}
]`

func (f *fakeConnectorAdmin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The OAuth return comes from a browser: it has no admin token.
	if r.URL.Path != "/oauth/callback" && r.Header.Get("Authorization") != "Bearer admin-tok" {
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"error":{"message":"unauthorized"}}`))
		return
	}
	b, _ := io.ReadAll(r.Body)
	f.seen = append(f.seen, r.Method+" "+r.URL.Path+" "+string(b))
	w.Header().Set("Content-Type", "application/json")
	switch r.Method + " " + r.URL.Path {
	case "GET /api/providers":
		_, _ = w.Write(f.mcp.providers(fakeProviders))
	case "GET /api/connections":
		_ = json.NewEncoder(w).Encode(f.conns)
	case "GET /api/oauth/configs":
		_, _ = w.Write([]byte(`[{"service":"gdrive","configured":false,"clientId":null,"expectedRedirectUri":"http://localhost:3200/oauth/callback","missingFields":["clientId","clientSecret"],"effectiveScopes":["drive.readonly"],"extra":{"tenant":"t1"},"auth":{"tokenEndpointAuthMethod":"none","clientConfigFields":[{"key":"tenant","label":"Tenant","required":true}],"clientSetup":{"docsUrl":"https://docs.example","steps":["Make an app."]}}}]`))
	case "PUT /api/connections/linear":
		if strings.Contains(string(b), "bad") {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"code":"credential_verification_failed","message":"Access token is invalid."}}`))
			return
		}
		f.drop("linear", "default")
		f.conns = append(f.conns, map[string]any{"service": "linear", "connectionName": "default", "profile": map[string]any{"displayName": "Team A"}})
		_, _ = w.Write([]byte(`{}`))
	case "PUT /api/oauth/configs/gdrive":
		_, _ = w.Write([]byte(`{}`))
	case "POST /api/oauth/connection-requests":
		_, _ = w.Write([]byte(`{"authorizationUrl":"https://accounts.example/authorize?x=1","status":"initiated"}`))
	case "DELETE /api/connections/linear":
		f.drop("linear", r.URL.Query().Get("connectionName"))
		_, _ = w.Write([]byte(`{}`))
	case "GET /oauth/callback":
		_, _ = w.Write([]byte("callback " + r.URL.RawQuery + " cookie=" + r.Header.Get("Cookie")))
	default:
		if !f.serveMCP(w, r, b) {
			w.WriteHeader(404)
		}
	}
}

func (f *fakeConnectorAdmin) drop(service, name string) {
	f.conns = slices.DeleteFunc(f.conns, func(c map[string]any) bool { return c["service"] == service && c["connectionName"] == name })
}

func newConnectorAdmin(t *testing.T) (*ConnectorAdmin, *fakeConnectorAdmin, *httptest.Server) {
	f := &fakeConnectorAdmin{t: t, conns: []map[string]any{{"service": "hackernews", "connectionName": "default", "virtual": true, "profile": map[string]any{"displayName": "Public"}}}}
	up := httptest.NewServer(f)
	t.Cleanup(up.Close)
	dir := t.TempDir()
	tokFile := filepath.Join(dir, "admin")
	must(t, os.WriteFile(tokFile, []byte("admin-tok\n"), 0o600))
	c := &ConnectorAdmin{BaseURL: up.URL, AdminTokenFile: tokFile, PageURL: "http://localhost:3200", StateFile: filepath.Join(dir, "state", "c.json")}
	mux := http.NewServeMux()
	c.routes(mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	page := httptest.NewServer(mux)
	t.Cleanup(page.Close)
	return c, f, page
}

func pageCall(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	rq, _ := http.NewRequest(method, url, strings.NewReader(body))
	rq.Header.Set("Cookie", "page=secret")
	resp, err := http.DefaultClient.Do(rq)
	must(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestConnectorListAndTheThreeWays(t *testing.T) {
	_, _, page := newConnectorAdmin(t)
	code, body := pageCall(t, "GET", page.URL+"/api/connectors", "")
	var out struct {
		Total int            `json:"total"`
		Items []ConnectorRow `json:"items"`
	}
	must(t, json.Unmarshal([]byte(body), &out))
	if code != 200 || out.Total != 3 {
		t.Fatalf("%d %s", code, body)
	}
	// Connected services are first; each service has its way to connect.
	got := map[string]string{}
	for _, r := range out.Items {
		got[r.Service] = r.Way
	}
	if out.Items[0].Service != "hackernews" || !out.Items[0].Connected || got["hackernews"] != "ready" || got["linear"] != "key" || got["gdrive"] != "oauth_app" {
		t.Fatalf("rows %+v", out.Items)
	}
	if out.Items[1].Level != ConnectorRead {
		t.Fatalf("the default level is not read: %+v", out.Items[1])
	}
	_, body = pageCall(t, "GET", page.URL+"/api/connectors?q=drive", "")
	if !strings.Contains(body, `"total":1`) || !strings.Contains(body, "gdrive") {
		t.Fatalf("filter: %s", body)
	}
	_, body = pageCall(t, "GET", page.URL+"/api/connectors?way=key&connected=1", "")
	if !strings.Contains(body, `"total":0`) {
		t.Fatalf("filter connected: %s", body)
	}
}

func TestConnectorKeyOAuthAppAndDisconnect(t *testing.T) {
	_, f, page := newConnectorAdmin(t)
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/linear/key", `{"api_key":"bad"}`); code != 400 || !strings.Contains(body, "Access token is invalid") {
		t.Fatalf("bad key: %d %s", code, body)
	}
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/linear/key", `{"api_key":" lin_key "}`); code != 204 {
		t.Fatalf("key: %d %s", code, body)
	}
	if !slices.Contains(f.seen, `PUT /api/connections/linear {"authType":"api_key","connectionName":"default","values":{"apiKey":"lin_key"}}`) {
		t.Fatalf("the connector got %q", f.seen)
	}
	_, body := pageCall(t, "GET", page.URL+"/api/connectors/linear", "")
	if !strings.Contains(body, `"connected":true`) || !strings.Contains(body, `"account":"Team A"`) || !strings.Contains(body, "linear.create_issue") {
		t.Fatalf("detail: %s", body)
	}
	// Account data in named fields: empty fields are not sent.
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/linear/credential", `{"values":{"appId":" ","key":""}}`); code != 400 {
		t.Fatalf("empty fields: %d %s", code, body)
	}
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/linear/credential", `{"values":{"appId":"bad"}}`); code != 400 || !strings.Contains(body, "Access token is invalid") {
		t.Fatalf("refused fields: %d %s", code, body)
	}
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/linear/credential", `{"values":{"appId":" 12 ","note":""}}`); code != 204 {
		t.Fatalf("fields: %d %s", code, body)
	}
	if !slices.Contains(f.seen, `PUT /api/connections/linear {"authType":"custom_credential","connectionName":"default","values":{"appId":"12"}}`) {
		t.Fatalf("the connector got %q", f.seen)
	}
	// The owner's own OAuth app: the detail gives the callback address to copy.
	_, body = pageCall(t, "GET", page.URL+"/api/connectors/gdrive", "")
	if !strings.Contains(body, `"redirect_uri":"http://localhost:3200/oauth/callback"`) || !strings.Contains(body, `"configured":false`) {
		t.Fatalf("oauth detail: %s", body)
	}
	if !strings.Contains(body, `"needs_secret":false`) || !strings.Contains(body, `"fields":[{"key":"tenant"`) || !strings.Contains(body, `"extra":{"tenant":"t1"}`) || !strings.Contains(body, `"docsUrl"`) {
		t.Fatalf("oauth detail, the fields of the app: %s", body)
	}
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/gdrive/oauth-app", `{"client_id":"cid","client_secret":"sec"}`); code != 204 {
		t.Fatal(code)
	}
	if last := f.seen[len(f.seen)-1]; last != `PUT /api/oauth/configs/gdrive {"clientId":"cid","clientSecret":"sec"}` {
		t.Fatalf("the connector got %q", last)
	}
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/gdrive/oauth-app", `{"client_id":"cid","extra":{"tenant":" t2 ","empty":""},"secret_extra":{"appSecret":"s3"}}`); code != 204 {
		t.Fatal(code)
	}
	if last := f.seen[len(f.seen)-1]; last != `PUT /api/oauth/configs/gdrive {"clientId":"cid","extra":{"tenant":"t2"},"secretExtra":{"appSecret":"s3"}}` {
		t.Fatalf("the connector got %q", last)
	}
	code, body := pageCall(t, "POST", page.URL+"/api/connectors/gdrive/connect", `{}`)
	if code != 200 || !strings.Contains(body, `"url":"https://accounts.example/authorize?x=1"`) {
		t.Fatalf("connect: %d %s", code, body)
	}
	if last := f.seen[len(f.seen)-1]; !strings.Contains(last, `"returnUri":"http://localhost:3200/#tools/gdrive"`) {
		t.Fatalf("connection request: %q", last)
	} // The onboarding gets the browser back at the screen of the service.
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/gdrive/connect", `{"from":"onboarding"}`); code != 200 {
		t.Fatal(code)
	}
	if last := f.seen[len(f.seen)-1]; !strings.Contains(last, `"returnUri":"http://localhost:3200/#onboarding/tools/gdrive"`) {
		t.Fatalf("the connector got %q", last)
	}
	asked := len(f.seen)
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/gdrive/connect", `{"from":"https://evil.example"}`); code != 400 || len(f.seen) != asked {
		t.Fatalf("an address from the request: %d", code)
	}
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/gdrive/connect", ""); code != 200 {
		t.Fatalf("no body: %d", code)
	}

	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/linear/disconnect", `{}`); code != 204 {
		t.Fatal(code)
	}
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/..%2Fx/disconnect", `{}`); code == 204 {
		t.Fatal("a bad service name was accepted")
	}
	// The OAuth return goes to the connector with no cookie of the portal.
	code, body = pageCall(t, "GET", page.URL+"/oauth/callback?code=c&state=s", "")
	if code != 200 || body != "callback code=c&state=s cookie=" {
		t.Fatalf("callback: %d %q", code, body)
	}
}

func TestConnectorWriteRuleAndCallLog(t *testing.T) {
	c, _, page := newConnectorAdmin(t)
	ctx := context.Background()
	allow := func(id string) bool { _, ok, _ := c.Allow(ctx, id); return ok }
	if !allow("linear.list_issues") || allow("linear.create_issue") || allow("linear.delete_issue") || allow("linear.not_in_catalog") {
		t.Fatal("the default is not read-only")
	}
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/linear/level", `{"level":"write"}`); code != 204 {
		t.Fatal(code)
	}
	if !allow("linear.create_issue") || allow("linear.delete_issue") || allow("linear.not_in_catalog") {
		t.Fatal("level write")
	}
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/linear/level", `{"level":"everything"}`); code != 400 {
		t.Fatal("a bad level was accepted")
	}
	must(t, c.SetLevel("linear", ConnectorAll))
	if !allow("linear.delete_issue") || !allow("linear.not_in_catalog") {
		t.Fatal("level all")
	}
	// The rule of one service does not open a different service.
	if allow("gdrive.delete_file") {
		t.Fatal("gdrive is open")
	}
	c.Record(ConnectorCall{KeyID: "k1", Agent: "a1", Action: "linear.create_issue", Op: "write", Status: 200})
	c.Record(ConnectorCall{KeyID: "k1", Agent: "a1", Action: "gdrive.delete_file", Status: 403, Refused: true})
	// The rules and the log stay through a restart.
	c2 := &ConnectorAdmin{BaseURL: c.BaseURL, AdminTokenFile: c.AdminTokenFile, StateFile: c.StateFile}
	if c2.Level("linear") != ConnectorAll || c2.Level("gdrive") != ConnectorRead {
		t.Fatal("rules after the restart")
	}
	calls := c2.Calls(10)
	if len(calls) != 2 || calls[0].Action != "gdrive.delete_file" || !calls[0].Refused {
		t.Fatalf("calls %+v", calls)
	}
	_, body := pageCall(t, "GET", page.URL+"/api/connectors/log", "")
	if !strings.Contains(body, "gdrive.delete_file") {
		t.Fatalf("log: %s", body)
	}
}

func TestConnectorProxyUsesTheWriteRule(t *testing.T) {
	c, f, _ := newConnectorAdmin(t)
	f.conns = append(f.conns, map[string]any{"service": "linear", "connectionName": "default"})
	ran := 0
	rt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ran++
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer rt.Close()
	tokFile := filepath.Join(t.TempDir(), "rt")
	must(t, os.WriteFile(tokFile, []byte("rt-tok"), 0o600))
	jobs := &JobService{}
	tok := jobs.Grant(JobGrant{Key: limIssueKey})
	s := &ConnectorService{Jobs: jobs, Agents: []string{"all"}, BaseURL: rt.URL, TokenFile: tokFile, Admin: c}
	mux := http.NewServeMux()
	s.routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	run := func(action string) (int, string) {
		rq, _ := http.NewRequest("POST", srv.URL+"/v1/connector/v1/actions/"+action, strings.NewReader(`{}`))
		rq.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := run("linear.list_issues"); code != 200 || ran != 1 {
		t.Fatalf("read action: %d ran %d", code, ran)
	}
	if code, body := run("linear.create_issue"); code != 403 || ran != 1 || !strings.Contains(body, "page Tools") {
		t.Fatalf("write action with the default rule: %d ran %d %s", code, ran, body)
	}
	must(t, c.SetLevel("linear", ConnectorWrite))
	if code, _ := run("linear.create_issue"); code != 200 || ran != 2 {
		t.Fatalf("write action after the owner turned it on: %d ran %d", code, ran)
	}
	calls := c.Calls(10)
	if len(calls) != 3 || calls[0].Op != "write" || calls[0].Refused || !calls[1].Refused || calls[2].Op != "read" {
		t.Fatalf("calls %+v", calls)
	}
}

// An agent names no connection, so it can use only the connection "default".
// Older versions of the broker saved a key with a random name: no agent could
// use it, and Disconnect did not remove it.
func TestConnectorKeyIsForTheAgents(t *testing.T) {
	_, f, page := newConnectorAdmin(t)
	old := map[string]any{"service": "linear", "connectionName": "00000000-0000-4000-8000-000000000001", "profile": map[string]any{"displayName": "Old"}}
	own := map[string]any{"service": "linear", "connectionName": "second-team", "profile": map[string]any{"displayName": "Team B"}}
	f.conns = append(f.conns, old, own)
	names := func() string {
		var out []string
		for _, c := range f.conns {
			if c["service"] == "linear" {
				out = append(out, c["connectionName"].(string))
			}
		}
		return strings.Join(out, ",")
	}
	if _, body := pageCall(t, "GET", page.URL+"/api/connectors/linear", ""); !strings.Contains(body, `"connected":false`) {
		t.Fatalf("a key that no agent can use shows as connected: %s", body)
	}
	// A new key replaces the old one. A connection that the owner named stays.
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/linear/key", `{"api_key":"k"}`); code != 204 {
		t.Fatalf("key: %d %s", code, body)
	}
	if got := names(); got != "second-team,default" {
		t.Fatalf("after a new key: %s", got)
	}
	if _, body := pageCall(t, "GET", page.URL+"/api/connectors/linear", ""); !strings.Contains(body, `"account":"Team A"`) {
		t.Fatalf("detail: %s", body)
	}
	f.conns = append(f.conns, old)
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/linear/disconnect", `{}`); code != 204 {
		t.Fatalf("disconnect: %d %s", code, body)
	}
	if got := names(); got != "" {
		t.Fatalf("after Disconnect, the connector still has %s", got)
	}
}
