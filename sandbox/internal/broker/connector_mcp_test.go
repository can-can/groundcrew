package broker

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeMCP is the part of the fake connector for MCP servers. The answers follow
// OpenConnector 1.12.1.
type fakeMCP struct {
	on      bool // an old connector has no MCP servers
	servers []*mcpServer
	// key is the header value that opens a server ("": each one). A server with the
	// word "down" in its address never gives tools.
	key string
}

var fakeMCPTools = []connectorAction{{Name: "list_posts", Op: "read"}, {Name: "create_post", Op: "destructive"}}

func (f *fakeMCP) providers(catalogue string) []byte {
	var all []connectorProvider
	_ = json.Unmarshal([]byte(catalogue), &all)
	for _, m := range f.servers {
		auth := map[string]string{"none": "no_auth", "headers": "custom_credential", "oauth2": "oauth2"}[m.Auth.Type]
		all = append(all, connectorProvider{Service: m.Service, DisplayName: m.Name, AuthTypes: []string{auth}, Actions: m.Actions})
	}
	b, _ := json.Marshal(all)
	return b
}

func (f *fakeConnectorAdmin) serveMCP(w http.ResponseWriter, r *http.Request, body []byte) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, mcpAPI)
	if conn, is := strings.CutPrefix(r.URL.Path, "/api/connections/"); is && f.mcp.on {
		return f.mcpConnection(w, r, conn, body)
	}
	if !ok || !f.mcp.on {
		return false
	}
	answer := func(code int, v any) bool {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
		return true
	}
	fail := func(status int, code, text string) bool {
		return answer(status, map[string]any{"error": map[string]string{"code": code, "message": text}})
	}
	service, act, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	i := slices.IndexFunc(f.mcp.servers, func(m *mcpServer) bool { return m.Service == service })
	switch {
	case rest == "" && r.Method == "GET":
		return answer(200, append([]*mcpServer{}, f.mcp.servers...))
	case rest == "" && r.Method == "POST":
		m := &mcpServer{}
		if err := json.Unmarshal(body, m); err != nil {
			f.t.Error(err)
		}
		if strings.Contains(m.Endpoint, "192.168.") {
			return fail(400, "invalid_input", "endpoint must not target private or reserved IP addresses")
		}
		if m.Auth.Type == "oauth2" && strings.Contains(m.Endpoint, "down") {
			return fail(502, "mcp_oauth_failed", "request URL could not be resolved for validation")
		}
		f.mcp.servers = append(f.mcp.servers, m)
		if m.Auth.Type == "none" {
			f.discover(m)
		}
		return answer(201, m)
	case i < 0:
		return fail(404, "unknown_service", "Unknown custom MCP service.")
	case r.Method == "GET":
		return answer(200, f.mcp.servers[i])
	case act == "sync":
		f.discover(f.mcp.servers[i])
		return answer(200, f.mcp.servers[i])
	case r.Method == "DELETE":
		if slices.ContainsFunc(f.conns, func(c map[string]any) bool { return c["service"] == service }) {
			return fail(409, "custom_mcp_in_use", "Remove the service connections first, then reload and try again.")
		}
		f.mcp.servers = slices.Delete(f.mcp.servers, i, i+1)
		return answer(200, map[string]bool{"deleted": true})
	}
	return false
}

func (f *fakeConnectorAdmin) mcpConnection(w http.ResponseWriter, r *http.Request, service string, body []byte) bool {
	i := slices.IndexFunc(f.mcp.servers, func(m *mcpServer) bool { return m.Service == service })
	if i < 0 {
		return false
	}
	f.drop(service, "default")
	if r.Method == "PUT" {
		var in struct{ Values map[string]string }
		_ = json.Unmarshal(body, &in)
		f.conns = append(f.conns, map[string]any{"service": service, "connectionName": "default", "values": in.Values})
		// OpenConnector reads the tools only when it never did.
		if f.mcp.servers[i].SyncedAt.IsZero() {
			f.discover(f.mcp.servers[i])
		}
	}
	_, _ = w.Write([]byte(`{}`))
	return true
}

func (f *fakeConnectorAdmin) discover(m *mcpServer) {
	sent := ""
	for _, c := range f.conns {
		if v, ok := c["values"].(map[string]string); ok && c["service"] == m.Service && len(m.Auth.Headers) == 1 {
			sent = m.Auth.Headers[0].Prefix + v[m.Auth.Headers[0].Name]
		}
	}
	if sent != f.mcp.key || strings.Contains(m.Endpoint, "down") {
		m.SyncError = "Tool discovery failed. Check the connection and MCP endpoint, then retry." // the old tools stay
		return
	}
	m.Actions, m.SyncError, m.SyncedAt = nil, "", time.Now()
	for _, a := range fakeMCPTools {
		a.ID = m.Service + "." + a.Name
		m.Actions = append(m.Actions, a)
	}
}

func addMCP(t *testing.T, page, body string) (code int, service, field, text string) {
	t.Helper()
	code, out := pageCall(t, "POST", page+"/api/connectors", body)
	var v struct{ Service, Field, Error string }
	must(t, json.Unmarshal([]byte(out), &v))
	return code, v.Service, v.Field, v.Error
}

func TestAddMCP(t *testing.T) {
	c, f, page := newConnectorAdmin(t)
	f.mcp.on = true
	ctx, leo := context.Background(), agentKey("multica", "app", "leo-1")

	// No key. The server is for nobody, also when a server like that needs no account.
	code, s, _, text := addMCP(t, page.URL, `{"name":" Deep Wiki ","url":"https://mcp.example.com/mcp?team=1#x","auth":"none"}`)
	if code != 200 || s != "deep_wiki" {
		t.Fatalf("%d %q %s", code, s, text)
	}
	d, err := c.Detail(ctx, s)
	must(t, err)
	if d.MCP == nil || d.MCP.URL != "https://mcp.example.com/mcp" || d.MCP.Auth != "none" || d.MCP.Fault || len(d.Items) != 2 || d.Level != ConnectorRead {
		t.Errorf("%+v %+v", d, d.MCP)
	}
	if d.Access.Has(leo) || d.Access.All {
		t.Errorf("access %+v", d.Access)
	}
	if m := f.mcp.servers[0]; m.Endpoint != "https://mcp.example.com/mcp?team=1" || m.Transport != "streamable_http" {
		t.Errorf("%+v", m)
	}
	// Its tools are in the catalogue at once: the broker does not use an old one.
	must(t, c.SetLevel(s, ConnectorWrite))
	if op, ok, _ := c.Allow(ctx, s+".list_posts"); !ok || op != "read" {
		t.Errorf("read: %q %t", op, ok)
	}
	if op, ok, _ := c.Allow(ctx, s+".create_post"); ok || op != "destructive" {
		t.Errorf("create: %q %t", op, ok)
	}

	// A key. The connector adds the text before it.
	f.mcp.key = "Bearer good-key"
	code, s, _, text = addMCP(t, page.URL, `{"name":"Posts","url":"https://mcp.example.com/sse","auth":"key","key":" Bearer good-key\n"}`)
	if code != 200 || s != "posts" {
		t.Fatalf("%d %q %s", code, s, text)
	}
	if m := f.mcp.servers[1]; m.Transport != "sse" || m.Auth.Headers[0] != (mcpHeader{"Authorization", "Bearer "}) || len(m.Actions) != 2 {
		t.Errorf("%+v", m)
	}
	f.mcp.key = "good-key"
	if code, _, _, text = addMCP(t, page.URL, `{"name":"Own header","url":"https://mcp.example.com/mcp","auth":"key","header":"X-Api-Key","key":"good-key"}`); code != 200 {
		t.Errorf("%d %s", code, text)
	}
	if d, err = c.Detail(ctx, "own_header"); err != nil || d.MCP.Header != "X-Api-Key" || d.MCP.Auth != "key" || !d.Connected {
		t.Errorf("%+v %v", d, err)
	}

	// A sign-in. The tools come after it, so the server stays with no tools.
	code, s, _, text = addMCP(t, page.URL, `{"name":"Board","url":"https://mcp.example.com/mcp","auth":"oauth"}`)
	if code != 200 || s != "board" {
		t.Fatalf("%d %s", code, text)
	}
	// The owner added it, so it is in the list of the connected services before the sign-in.
	if n, rows, err := c.List(ctx, "", "", true, 0, 0); err != nil || !slices.ContainsFunc(rows, func(r ConnectorRow) bool { return r.Service == "board" && !r.Connected }) {
		t.Errorf("%d %+v %v", n, rows, err)
	}
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/board/connect", ""); code != 200 || !strings.Contains(body, "https://accounts.example/") {
		t.Errorf("%d %s", code, body)
	}
	// An OAuth app of the owner, for a server that cannot make one.
	if code, _, _, text = addMCP(t, page.URL, `{"name":"Board 2","url":"https://mcp.example.com/mcp","auth":"oauth","client_id":"app-1","client_secret":"s"}`); code != 200 {
		t.Errorf("%d %s", code, text)
	}
	if m := f.mcp.servers[len(f.mcp.servers)-1]; m.Auth.Client == nil || *m.Auth.Client != (mcpAuthClient{"app-1", "s"}) {
		t.Errorf("%+v", m.Auth)
	}
}

func TestAddMCPRefusals(t *testing.T) {
	c, f, page := newConnectorAdmin(t)
	f.mcp.on, f.mcp.key = true, "Bearer good-key"
	must(t, c.oldServices(context.Background()))
	before := len(c.access)
	for body, want := range map[string]string{
		`{"name":"","url":"https://a.test/mcp","auth":"none"}`:                               "name",
		`{"name":"linear","url":"https://a.test/mcp","auth":"none"}`:                         "name",
		`{"name":"A","url":"http://a.test/mcp","auth":"none"}`:                               "url",
		`{"name":"A","url":"a.test/mcp","auth":"none"}`:                                      "url",
		`{"name":"A","url":"https://me:pw@a.test/mcp","auth":"none"}`:                        "url",
		`{"name":"A","url":"https://192.168.1.2/mcp","auth":"none"}`:                         "url",
		`{"name":"A","url":"https://a.test/mcp","auth":"none"}`:                              "url", // it needs a key
		`{"name":"A","url":"https://a.test/mcp","auth":"key"}`:                               "key",
		`{"name":"A","url":"https://a.test/mcp","auth":"key","key":"Bearer "}`:               "key",
		`{"name":"A","url":"https://a.test/mcp","auth":"key","key":"wrong"}`:                 "key",
		`{"name":"A","url":"https://down.test/mcp","auth":"key","key":"good-key"}`:           "key",
		`{"name":"A","url":"https://a.test/mcp","auth":"key","key":"k","header":"X: y\r\n"}`: "header",
		`{"name":"A","url":"https://down.test/mcp","auth":"oauth"}`:                          "url",
		`{"name":"A","url":"https://a.test/mcp","auth":"x"}`:                                 "auth",
	} {
		code, s, field, text := addMCP(t, page.URL, body)
		if code != 400 || s != "" || field != want || text == "" {
			t.Errorf("%s: %d %q field %q: %s", body, code, s, field, text)
		}
	}
	// Nothing stays: no server, no account, no list.
	if len(f.mcp.servers) > 0 || len(f.conns) != 1 || len(c.access) != before {
		t.Errorf("servers %+v, accounts %+v, lists %+v", f.mcp.servers, f.conns, c.access)
	}
	if strings.Contains(strings.Join(f.seen, "\n"), "http://a.test") {
		t.Error("the connector got an address with http")
	}
}

func TestMCPServiceID(t *testing.T) {
	taken := map[string]bool{"github": true, "github_mcp": true, "linear": true}
	for name, want := range map[string]string{
		"Buffer": "buffer", "  My -- Server 2! ": "my_server_2", "GitHub": "github_mcp_2", "Linear": "linear_mcp", "测试": "mcp_example_com",
		strings.Repeat("a", 59) + " b c": strings.Repeat("a", 59),
	} {
		if got := mcpService(name, "https://mcp.example.com/mcp", func(id string) bool { return taken[id] }); got != want || !validService(got) {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
}

func TestSyncAndDeleteMCP(t *testing.T) {
	c, f, page := newConnectorAdmin(t)
	f.mcp.on, f.mcp.key = true, "Bearer good-key"
	ctx := context.Background()
	if code, _, _, text := addMCP(t, page.URL, `{"name":"Posts","url":"https://a.test/mcp","auth":"key","key":"good-key"}`); code != 200 {
		t.Fatal(text)
	}
	must(t, c.SetLevel("posts", ConnectorAll))
	must(t, c.SetAccess(context.Background(), "posts", Access{All: true}, nil))

	// The key is not good now. The page tells it, and a new key repairs it.
	f.mcp.key = "Bearer new-key"
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/posts/sync", ""); code != 502 || !strings.Contains(body, "gave no tools") {
		t.Errorf("%d %s", code, body)
	}
	if d, err := c.Detail(ctx, "posts"); err != nil || !d.MCP.Fault {
		t.Errorf("%+v %v", d, err)
	}
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/posts/credential", `{"values":{"Authorization":"wrong"}}`); code != 502 || !strings.Contains(body, "gave no tools") {
		t.Errorf("a new key that is not good: %d %s", code, body)
	}
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/posts/credential", `{"values":{"Authorization":"new-key"}}`); code != 204 {
		t.Errorf("%d %s", code, body)
	}
	if d, err := c.Detail(ctx, "posts"); err != nil || d.MCP.Fault || len(d.Items) != 2 || !d.Access.All || d.Level != ConnectorAll {
		t.Errorf("after the new key: %+v %v", d, err)
	}

	// A key that stops to be good shows at once, also when the tools are there.
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/posts/credential", `{"values":{"Authorization":"old"}}`); code != 502 {
		t.Errorf("a bad key in place of a good one: %d", code)
	}
	if d, err := c.Detail(ctx, "posts"); err != nil || !d.MCP.Fault || len(d.Items) != 2 {
		t.Errorf("after a bad key: %+v %v", d, err)
	}

	// A service of the catalogue cannot go, and its account stays.
	f.conns = append(f.conns, map[string]any{"service": "linear", "connectionName": "default"})
	for _, what := range []string{"sync", "delete"} {
		if code, body := pageCall(t, "POST", page.URL+"/api/connectors/linear/"+what, ""); code != 404 || !strings.Contains(body, "not an MCP server") {
			t.Errorf("%s: %d %s", what, code, body)
		}
	}
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/posts/delete", ""); code != 204 {
		t.Fatalf("%d %s", code, body)
	}
	if len(f.mcp.servers) > 0 || len(f.conns) != 2 {
		t.Errorf("servers %+v, accounts %+v", f.mcp.servers, f.conns)
	}
	if _, err := c.Detail(ctx, "posts"); err == nil {
		t.Error("the server shows after the delete")
	}
	// A new server with the same name starts with no rights.
	if code, _, _, text := addMCP(t, page.URL, `{"name":"Posts","url":"https://b.test/mcp","auth":"key","key":"new-key"}`); code != 200 {
		t.Fatal(text)
	}
	if d, err := c.Detail(ctx, "posts"); err != nil || d.Access.All || d.Level != ConnectorRead {
		t.Errorf("after the delete and a new one: %+v %v", d, err)
	}
}

// An old connector knows no MCP servers. The page still shows its services.
func TestMCPWithAnOldConnector(t *testing.T) {
	c, f, page := newConnectorAdmin(t)
	if n, _, err := c.List(context.Background(), "", "", false, 0, 0); err != nil || n != 3 {
		t.Errorf("%d %v", n, err)
	}
	if code, _, _, text := addMCP(t, page.URL, `{"name":"A","url":"https://a.test/mcp","auth":"none"}`); code != 404 || text == "" {
		t.Errorf("%d %s", code, text)
	}
	if len(f.conns) != 1 {
		t.Errorf("%+v", f.conns)
	}
}

// The page of the calls has the address /api/connectors/log, and a key can be in the
// path of an address, so the log has only the host.
func TestMCPNamesAndLog(t *testing.T) {
	_, f, page := newConnectorAdmin(t)
	f.mcp.on = true
	var out strings.Builder
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	if code, s, _, text := addMCP(t, page.URL, `{"name":"Log","url":"https://mcp.example.com/k-secret/mcp","auth":"none"}`); code != 200 || s != "log_mcp" {
		t.Errorf("%d %q %s", code, s, text)
	}
	if text := out.String(); !strings.Contains(text, "mcp.example.com") || strings.Contains(text, "k-secret") {
		t.Errorf("the log: %s", text)
	}
	name := strings.Repeat("名", 80)
	if code, s, _, text := addMCP(t, page.URL, `{"name":"`+name+`","url":"https://mcp.example.com/mcp","auth":"none"}`); code != 200 || s != "mcp_example_com" {
		t.Errorf("80 characters: %d %q %s", code, s, text)
	}
	if code, _, field, _ := addMCP(t, page.URL, `{"name":"`+name+`1","url":"https://mcp.example.com/mcp","auth":"none"}`); code != 400 || field != "name" {
		t.Errorf("81 characters: %d %q", code, field)
	}
}
