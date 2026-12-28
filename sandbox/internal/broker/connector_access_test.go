package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

func agentKey(platform, scope, agent string) key.Key {
	return key.Key{Platform: platform, Scope: scope, Agent: agent, Kind: key.KindIssue, TaskID: "i"}
}

func TestAccessHas(t *testing.T) {
	leoApp, leoSite := agentKey("multica", "app", "leo-1"), agentKey("multica", "site", "leo-2")
	local, other := key.Local("claude", "t"), agentKey("acme", "repo", "leo-1")
	for _, c := range []struct {
		name string
		a    Access
		yes  []key.Key
		no   []key.Key
	}{
		{"nobody", Access{}, nil, []key.Key{leoApp, leoSite, local, other}},
		{"all", Access{All: true}, []key.Key{leoApp, leoSite, local, other}, nil},
		{"a workspace", Access{Scopes: []AgentScope{{"multica", "app"}}}, []key.Key{leoApp, agentKey("multica", "app", "new")}, []key.Key{leoSite, local, other}},
		{"one agent", Access{Agents: []AgentRef{{"multica", "site", "leo-2"}}}, []key.Key{leoSite}, []key.Key{leoApp, local, other}},
		{"a program of this computer", Access{Agents: []AgentRef{{"local", "local", "claude"}}}, []key.Key{local}, []key.Key{leoApp, key.Local("codex", "t")}},
		{"all of an adapter with no workspaces", Access{Scopes: []AgentScope{{"acme", ""}}}, []key.Key{other}, []key.Key{leoApp, local}},
		{"an agent of an adapter with no workspaces", Access{Agents: []AgentRef{{"acme", "", "leo-1"}}}, []key.Key{other}, []key.Key{leoApp, agentKey("acme", "repo", "ivy")}},
	} {
		for _, k := range c.yes {
			if !c.a.Has(k) {
				t.Errorf("%s: %+v has no access", c.name, k)
			}
		}
		for _, k := range c.no {
			if c.a.Has(k) {
				t.Errorf("%s: %+v has access", c.name, k)
			}
		}
	}
}

// A service from before this function stays for all agents, also when the connector
// answers later than the first request. A service that the owner connects now is for
// nobody. One that needs no account is for all.
func TestOldServicesStayForAll(t *testing.T) {
	c, f, page := newConnectorAdmin(t)
	ctx, leo := context.Background(), agentKey("multica", "app", "leo-1")
	f.conns = append(f.conns, map[string]any{"service": "linear", "connectionName": "default"})
	good := c.BaseURL
	c.BaseURL = "http://127.0.0.1:1"
	if !c.AccessOf(ctx, "linear").Has(leo) || !c.AccessOf(ctx, "gdrive").Has(leo) {
		t.Fatal("with a connector that does not answer, the agents lose their services")
	}
	c.BaseURL = good
	if !c.AccessOf(ctx, "linear").All || !c.AccessOf(ctx, "hackernews").All || c.AccessOf(ctx, "gdrive").Has(leo) {
		t.Fatalf("linear %+v, hackernews %+v, gdrive %+v", c.AccessOf(ctx, "linear"), c.AccessOf(ctx, "hackernews"), c.AccessOf(ctx, "gdrive"))
	}
	// A new start reads the file, and a service of after the first read is not "from before".
	f.conns = append(f.conns, map[string]any{"service": "gdrive", "connectionName": "default"})
	again := &ConnectorAdmin{BaseURL: c.BaseURL, AdminTokenFile: c.AdminTokenFile, StateFile: c.StateFile}
	if !again.AccessOf(ctx, "linear").All || again.AccessOf(ctx, "gdrive").Has(leo) {
		t.Fatalf("after a start: linear %+v, gdrive %+v", again.AccessOf(ctx, "linear"), again.AccessOf(ctx, "gdrive"))
	}
	// A disconnect and a new key do not change what the owner selected.
	must(t, c.SetAccess(context.Background(), "linear", Access{Scopes: []AgentScope{{"multica", "app"}}}, nil))
	pageCall(t, "POST", page.URL+"/api/connectors/linear/disconnect", "")
	pageCall(t, "POST", page.URL+"/api/connectors/linear/key", `{"api_key":"k"}`)
	if a := c.AccessOf(ctx, "linear"); a.All || !a.Has(leo) {
		t.Fatalf("after a new key: %+v", a)
	}
}

func TestNewServiceIsForNobody(t *testing.T) {
	c, _, page := newConnectorAdmin(t)
	leo := agentKey("multica", "app", "leo-1")
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/linear/key", `{"api_key":"k"}`); code != 204 {
		t.Fatalf("%d %s", code, body)
	}
	if c.AccessOf(context.Background(), "linear").Has(leo) {
		t.Fatal("a new service is for all agents")
	}
	_, body := pageCall(t, "GET", page.URL+"/api/connectors?q=linear", "")
	if !strings.Contains(body, `"access":{"all":false,"scopes":[],"agents":[]}`) {
		t.Fatalf("the row: %s", body)
	}
}

// With a file that is not readable, the broker does not know which services the owner
// closed: also one with no account can be one of them.
func TestAccessFileWithAFaultGivesNobody(t *testing.T) {
	for _, bad := range []string{"{no json", "null", ""} {
		c, f, page := newConnectorAdmin(t)
		ctx, leo := context.Background(), agentKey("multica", "app", "leo-1")
		f.conns = append(f.conns, map[string]any{"service": "linear", "connectionName": "default"})
		must(t, os.MkdirAll(filepath.Dir(c.StateFile), 0o700))
		must(t, os.WriteFile(c.accessFile(), []byte(bad), 0o600))
		closed := func(when string, c *ConnectorAdmin) {
			t.Helper()
			for _, s := range []string{"linear", "hackernews", "gdrive"} {
				if c.AccessOf(ctx, s).Has(leo) {
					t.Errorf("%q, %s: %s is open", bad, when, s)
				}
			}
		}
		closed("the first start", c)
		if b, err := os.ReadFile(c.accessFile() + ".bad"); err != nil || string(b) != bad {
			t.Errorf("the copy: %q %v", b, err)
		}
		again := &ConnectorAdmin{BaseURL: c.BaseURL, AdminTokenFile: c.AdminTokenFile, StateFile: c.StateFile}
		closed("the second start", again)
		// The owner opens one service on the page, and the others stay closed.
		if code, body := pageCall(t, "POST", page.URL+"/api/connectors/hackernews/access", `{"all":true,"was":{"all":false}}`); code != 204 {
			t.Fatalf("%d %s", code, body)
		}
		again = &ConnectorAdmin{BaseURL: c.BaseURL, AdminTokenFile: c.AdminTokenFile, StateFile: c.StateFile}
		if !again.AccessOf(ctx, "hackernews").All || again.AccessOf(ctx, "linear").Has(leo) {
			t.Errorf("%q, after the owner: %+v %+v", bad, again.AccessOf(ctx, "hackernews"), again.AccessOf(ctx, "linear"))
		}
	}
}

// A first key that the service refuses changes nothing: a service with no account that
// also takes a key stays for all.
func TestARefusedFirstKeyMakesNoList(t *testing.T) {
	c, _, page := newConnectorAdmin(t)
	ctx := context.Background()
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/linear/key", `{"api_key":"bad"}`); code != 400 {
		t.Fatal(code)
	}
	if _, listed := c.accessOf(ctx, "linear"); listed {
		t.Error("a refused key made a list")
	}
	if code, _ := pageCall(t, "POST", page.URL+"/api/connectors/hackernews/key", `{"api_key":"k"}`); code == 204 {
		t.Fatal(code)
	}
	if !c.AccessOf(ctx, "hackernews").All {
		t.Error("a refused key closed a service with no account")
	}
	// A list that the owner made stays.
	must(t, c.SetAccess(ctx, "linear", Access{Scopes: []AgentScope{{"multica", "app"}}}, nil))
	pageCall(t, "POST", page.URL+"/api/connectors/linear/key", `{"api_key":"bad"}`)
	if a := c.AccessOf(ctx, "linear"); len(a.Scopes) != 1 {
		t.Errorf("%+v", a)
	}
}

func TestAccessRoute(t *testing.T) {
	c, _, page := newConnectorAdmin(t)
	url := page.URL + "/api/connectors/linear/access"
	in := `{"scopes":[{"platform":"multica","scope":"app"},{"platform":"multica","scope":"app"}],"agents":[{"platform":"local","scope":"local","agent":"claude"}]}`
	if code, body := pageCall(t, "POST", url, in); code != 204 {
		t.Fatalf("%d %s", code, body)
	}
	a := c.AccessOf(context.Background(), "linear")
	if len(a.Scopes) != 1 || len(a.Agents) != 1 || !a.Has(key.Local("claude", "t")) {
		t.Fatalf("saved %+v", a)
	}
	_, body := pageCall(t, "GET", page.URL+"/api/connectors/linear", "")
	if !strings.Contains(body, `"access":{"all":false,"scopes":[{"platform":"multica","scope":"app"}],"agents":[{"platform":"local","scope":"local","agent":"claude"}]}`) {
		t.Fatalf("detail: %s", body)
	}
	many, _ := json.Marshal(Access{Agents: make([]AgentRef, accessMax+1)})
	for _, bad := range []string{`{`, `{"scopes":[{"platform":"No Platform","scope":"app"}]}`, `{"agents":[{"platform":"multica","scope":"app","agent":""}]}`,
		`{"agents":[{"platform":"multica","scope":"a b","agent":"x"}]}`, string(many)} {
		if code, _ := pageCall(t, "POST", url, bad); code != 400 {
			t.Errorf("%.80s: %d", bad, code)
		}
	}
	if len(c.AccessOf(context.Background(), "linear").Agents) != 1 {
		t.Fatal("a bad request changed the list")
	}
}

// Two windows: the one with the old list cannot give an access back.
func TestAccessRouteWithAnOldList(t *testing.T) {
	c, _, page := newConnectorAdmin(t)
	url := page.URL + "/api/connectors/linear/access"
	const nobody, app = `"all":false,"scopes":[],"agents":[]`, `"all":false,"scopes":[{"platform":"multica","scope":"app"}],"agents":[]`
	post := func(now, was string) int {
		code, _ := pageCall(t, "POST", url, `{`+now+`,"was":{`+was+`}}`)
		return code
	}
	if code, _ := pageCall(t, "POST", url, `{`+app+`}`); code != 204 {
		t.Fatalf("with no old list: %d", code)
	}
	if code := post(nobody, app); code != 204 {
		t.Fatalf("the first window: %d", code)
	}
	if code := post(`"all":true`, app); code != 409 || !c.AccessOf(context.Background(), "linear").equal(Access{Scopes: []AgentScope{}, Agents: []AgentRef{}}) {
		t.Fatalf("the window with the old list: %d %+v", code, c.AccessOf(context.Background(), "linear"))
	}
	if code := post(`"all":true`, `"all":false`); code != 204 {
		t.Fatalf("a list with no entries is an empty list: %d", code)
	}
	if code := post(nobody, `"scopes":[{"platform":"No Platform"}]`); code != 400 {
		t.Fatalf("a bad old list: %d", code)
	}
}

// A service with no list has one that the broker makes: the page shows it and sends it back.
func TestAccessWithAnOldListOfNoAccount(t *testing.T) {
	c, _, page := newConnectorAdmin(t)
	was, _ := json.Marshal(c.AccessOf(context.Background(), "hackernews"))
	if !strings.Contains(string(was), `"all":true`) {
		t.Fatalf("a service with no account: %s", was)
	}
	if code, body := pageCall(t, "POST", page.URL+"/api/connectors/hackernews/access", `{"all":false,"was":`+string(was)+`}`); code != 204 {
		t.Fatalf("%d %s", code, body)
	}
}

// accessFix is a connector with one list of agents, with real answers of OpenConnector.
func accessFix(t *testing.T) (*connFix, *ConnectorAdmin, *[]string) {
	f := newConnFix(t)
	admin, fake, _ := newConnectorAdmin(t)
	fake.conns = append(fake.conns, map[string]any{"service": "linear", "connectionName": "default"}, map[string]any{"service": "gdrive", "connectionName": "default"})
	admin.AccessOf(context.Background(), "linear") // the services from before
	must(t, admin.SetAccess(context.Background(), "linear", Access{Agents: []AgentRef{{"multica", "w", "ag-1"}}}, nil))
	var seen []string
	oc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		list := func(item string) string {
			var out []string
			for _, s := range []string{"hackernews", "linear", "gdrive", "slack"} {
				out = append(out, strings.ReplaceAll(item, "$S", s))
			}
			return `{"success":true,"message":"OK","data":[` + strings.Join(out, ",") + `],"meta":{"n":1}}`
		}
		switch p := r.URL.Path; {
		case p == "/v1/apps/services/linear":
			_, _ = io.WriteString(w, `{"success":true,"data":[{"id":"linear:default","service":"linear"}]}`)
		case p == "/v1/apps/authenticated":
			_, _ = io.WriteString(w, list(`"$S"`)) // only the names
		case p == "/v1/apps", p == "/v1/providers":
			_, _ = io.WriteString(w, list(`{"service":"$S","displayName":"The $S <b>"}`))
		case p == "/v1/actions", p == "/v1/actions/search" && r.URL.Query().Get("q") == "x":
			_, _ = io.WriteString(w, list(`{"id":"$S.do","service":"$S"}`))
		case p == "/v1/actions/search": // the services that are not for all come first
			n, err := strconv.Atoi(r.URL.Query().Get("limit"))
			if err != nil || n < 1 || n > 50 {
				w.WriteHeader(400)
				_, _ = io.WriteString(w, `{"success":false,"message":"bad limit"}`)
				return
			}
			var out []string
			for i := range n {
				service := "linear"
				if i >= 20 {
					service = "gdrive"
				}
				out = append(out, fmt.Sprintf(`{"id":"%s.a%d","service":"%s"}`, service, i, service))
			}
			_, _ = io.WriteString(w, `{"success":true,"data":[`+strings.Join(out, ",")+`]}`)
		case p == "/v1/actions/linear.list_issues":
			_, _ = io.WriteString(w, `{"success":true,"data":{"id":"linear.list_issues","service":"linear"}}`)
		case p == "/v1/health":
			_, _ = io.WriteString(w, `{"success":true,"data":{"ok":true}}`)
		case p == "/v1/actions/none.x":
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"success":false,"data":null,"errorCode":"unknown_action"}`)
		default:
			_, _ = io.WriteString(w, `not json`)
		}
	}))
	t.Cleanup(oc.Close)
	f.s.BaseURL, f.s.Admin, f.s.Agents = oc.URL, admin, []string{"all"}
	return f, admin, &seen
}

func TestRunOfAServiceThatIsNotForTheAgent(t *testing.T) {
	f, admin, seen := accessFix(t)
	code, body := f.do("POST", "/v1/connector/v1/actions/linear.list_issues", f.token("ag-2"), `{"input":{}}`)
	if code != 403 || !strings.Contains(body, "linear") || !strings.Contains(body, "Who can use it") || len(*seen) != 0 {
		t.Fatalf("%d %s, sent %v", code, body, *seen)
	}
	calls := admin.Calls(10)
	if len(calls) != 1 || !calls[0].Refused || calls[0].Agent != "ag-2" || calls[0].ErrorMsg == "the write rule of the owner" {
		t.Fatalf("log: %+v", calls)
	}
	if code, body := f.do("POST", "/v1/connector/v1/actions/linear.list_issues", f.token("ag-1"), `{"input":{}}`); code != 200 {
		t.Fatalf("the agent of the list: %d %s", code, body)
	}
}

func TestListsHideServices(t *testing.T) {
	f, admin, _ := accessFix(t)
	yes, no := f.token("ag-1"), f.token("ag-2")
	for _, path := range []string{"/v1/apps", "/v1/apps/authenticated", "/v1/providers", "/v1/actions", "/v1/actions/search?q=x"} {
		code, body := f.do("GET", "/v1/connector"+path, no, "")
		if code != 200 || strings.Contains(body, "linear") || !strings.Contains(body, "gdrive") || !strings.Contains(body, "hackernews") || !strings.Contains(body, `"meta":{"n":1}`) {
			t.Errorf("%s for the other agent: %d %s", path, code, body)
		}
		// A service with no account is in the catalogue, but not in the list of accounts.
		if strings.HasPrefix(path, "/v1/apps") == strings.Contains(body, "slack") {
			t.Errorf("%s: slack has no account: %s", path, body)
		}
		if _, body = f.do("GET", "/v1/connector"+path, yes, ""); !strings.Contains(body, "linear") {
			t.Errorf("%s for the agent of the list: %s", path, body)
		}
	}
	if code, body := f.do("GET", "/v1/connector/v1/apps/services/linear", no, ""); code != 200 || !strings.Contains(body, `"data":[]`) {
		t.Errorf("one app: %d %s", code, body)
	}
	if code, body := f.do("GET", "/v1/connector/v1/actions/linear.list_issues", no, ""); code != 403 || strings.Contains(body, "list_issues\",") {
		t.Errorf("one action: %d %s", code, body)
	}
	if code, _ := f.do("GET", "/v1/connector/v1/actions/none.x", no, ""); code != 404 {
		t.Errorf("the status of the connector is not there: %d", code)
	}
	if code, body := f.do("GET", "/v1/connector/v1/health", no, ""); code != 200 || !strings.Contains(body, `"ok":true`) {
		t.Errorf("health: %d %s", code, body)
	}
	// An answer that the broker cannot read goes to nobody: it can have a hidden service.
	if code, body := f.do("GET", "/v1/connector/v1/actions/gdrive.x", no, ""); code != 502 || strings.Contains(body, "not json") {
		t.Errorf("an answer that is not JSON: %d %s", code, body)
	}
	must(t, admin.SetAccess(context.Background(), "linear", Access{All: true}, nil))
	if _, body := f.do("GET", "/v1/connector/v1/apps", no, ""); !strings.Contains(body, "linear") {
		t.Errorf("a change is good at once: %s", body)
	}
}

// An agent that cannot use the services of the first results still gets the others.
func TestSearchGivesTheNumberThatTheAgentWants(t *testing.T) {
	f, _, seen := accessFix(t)
	yes, no := f.token("ag-1"), f.token("ag-2")
	for _, c := range []struct {
		name, tok, query string
		code, n          int
		first            string
	}{
		{"no limit", no, "q=y", 200, 10, "gdrive.a20"},
		{"a small limit", no, "q=y&limit=3", 200, 3, "gdrive.a20"},
		{"the most", no, "q=y&limit=50", 200, 30, "gdrive.a20"},
		{"an agent that can use all", yes, "q=y&limit=5", 200, 5, "linear.a0"},
		{"more than the most", no, "q=y&limit=51", 400, 0, ""},
		{"not a number", no, "q=y&limit=x", 400, 0, ""},
	} {
		code, body := f.do("GET", "/v1/connector/v1/actions/search?"+c.query, c.tok, "")
		var out struct{ Data []struct{ ID string } }
		_ = json.Unmarshal([]byte(body), &out)
		if code != c.code || len(out.Data) != c.n || c.n > 0 && out.Data[0].ID != c.first {
			t.Errorf("%s: %d %.200s", c.name, code, body)
		}
	}
	if last := (*seen)[1]; last != "GET /v1/actions/search?limit=50&q=y" {
		t.Errorf("the connector got %s", last)
	}
}
