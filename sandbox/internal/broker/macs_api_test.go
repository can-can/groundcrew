package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// macPage is the page with the routes for the settings of the Macs.
type macPage struct {
	t       *testing.T
	url     string
	cookie  *http.Cookie
	changes int // how often the list changed
}

func newMacPage(t *testing.T, s *MacService, c *MacCheck) *macPage {
	t.Helper()
	p := &macPage{t: t}
	before := s.Changed
	s.Changed = func() {
		p.changes++
		if before != nil {
			before()
		}
	}
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{M: m, Pool: s.Pool, MacJoin: &MacJoin{Macs: s}, MacCheck: c}
	srv := httptest.NewServer(AdminHandler(a, false))
	t.Cleanup(srv.Close)
	p.url = srv.URL
	p.cookie = &http.Cookie{Name: adminCookie, Value: a.Sessions.New("Test browser", adminSession)}
	return p
}

func (p *macPage) send(method, path, body string, header ...string) (int, string) {
	p.t.Helper()
	rq, _ := http.NewRequest(method, p.url+path, strings.NewReader(body))
	if len(header) == 0 {
		rq.AddCookie(p.cookie)
		header = []string{"X-Broker-Page", "1"}
	}
	for i := 0; i < len(header); i += 2 {
		if header[i] == "Authorization" && header[i+1] == "Bearer "+pageKey {
			rq.AddCookie(p.cookie)
			continue
		}
		rq.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(rq)
	must(p.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// list gives the answer of GET /api/macs.
func (p *macPage) list() (v MacListView, text string) {
	p.t.Helper()
	status, text := p.send("GET", "/api/macs", "")
	if status != 200 {
		p.t.Fatalf("%d %s", status, text)
	}
	must(p.t, json.Unmarshal([]byte(text), &v))
	return v, text
}

func (p *macPage) mac(name string) MacEntryView {
	p.t.Helper()
	v, text := p.list()
	i := slices.IndexFunc(v.Macs, func(m MacEntryView) bool { return m.Name == name })
	if i < 0 {
		p.t.Fatalf("no Mac %s: %s", name, text)
	}
	return v.Macs[i]
}

// A person changes the agents and the limits of a Mac. The change is good at
// once and after a broker start, and it keeps the token and the address.
func TestThePageChangesAMac(t *testing.T) {
	file := filepath.Join(t.TempDir(), "macs.json")
	f := newMacFix(t, nil, file)
	p := newMacPage(t, f.s, nil)
	must(t, f.s.Add(MacSettings{Name: "air", Agents: []string{"Leo"}, Address: "192.0.2.20", TokenSHA256: hashOf("page")}))
	startHostAgent(t, f.s.Link, f.ts, "air", "page")
	want := MacEntryView{Name: "air", Saved: true, Address: "192.0.2.20", Agents: []string{"Leo"}, Base: MacLimits{CPU: 4, MemoryMB: 8192}}
	if got := p.mac("air"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("\n got %+v\nwant %+v", got, want)
	}

	p.changes = 0
	status, body := p.send("POST", "/api/macs/air", `{"agents":[" Max ","Leo"],"cpu":6,"memory_mb":12288,"disk_gb":200,"jobs":2,"plans":3,"lanes":2}`)
	if status != 204 || body != "" || p.changes != 1 {
		t.Fatalf("%d %s, %d changes", status, body, p.changes)
	}
	f.wantPool(t, "air 2/3/2 tart/air")
	want.Agents, want.Limits = []string{"Max", "Leo"}, MacLimits{6, 12288, 200, 2, 3, 2}
	if got := p.mac("air"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("\n got %+v\nwant %+v", got, want)
	}
	if !f.s.CanSendJobs(agentReq("Max")) || !f.s.Link.Connected("air") {
		t.Fatal("the new agent cannot send jobs, or the Mac lost its connection")
	}
	next := newMacFix(t, nil, file)
	if m, _ := next.s.Store.get("air"); m.TokenSHA256 != hashOf("page") || m.Address != "192.0.2.20" || m.MemoryMB != 12288 || !slices.Equal(m.Agents, []string{"Max", "Leo"}) {
		t.Fatalf("after a broker start: %+v", m)
	}

	// A value that is not in the body is not set.
	if status, body := p.send("POST", "/api/macs/air", `{"agents":["Leo"],"jobs":2}`); status != 204 {
		t.Fatalf("%d %s", status, body)
	}
	f.wantPool(t, "air 2/0/0 tart/air")
	if got := p.mac("air").Limits; got != (MacLimits{Jobs: 2}) {
		t.Fatalf("%+v", got)
	}
}

// A change stops no job that runs, and a job that runs does not stop a change.
func TestThePageChangesAMacWithAJob(t *testing.T) {
	f := newMacFix(t, nil, "")
	p := newMacPage(t, f.s, nil)
	must(t, f.s.Add(MacSettings{Name: "air", Agents: []string{"Leo"}}))
	f.s.Pool.Hosts[0].Online = nil // online
	m, slot := f.s.Pool.claim("", "k1", "f1", false, "", nil)
	if m == nil {
		t.Fatal("no place on the Mac")
	}
	if status, body := p.send("POST", "/api/macs/air", `{"agents":["Leo"],"jobs":2}`); status != 204 {
		t.Fatalf("%d %s", status, body)
	}
	if f.s.Pool.Macs()[0].M != m || !f.s.Pool.busy("air") {
		t.Fatal("the job lost its place")
	}
	if status, body := p.send("DELETE", "/api/macs/air", ""); status != 409 {
		t.Fatalf("a remove with a job: %d %s", status, body)
	}
	f.s.Pool.unclaim(m, slot)
}

// The values of the page have priority for a Mac of .env. Without them, the
// values of .env are good again.
func TestThePageChangesAMacOfTheEnvironment(t *testing.T) {
	f := newMacFix(t, envMacs, "")
	p := newMacPage(t, f.s, nil)
	v, _ := p.list()
	if len(v.Macs) != 2 || !slices.Equal(v.EnvAgents, []string{"Env Agent"}) {
		t.Fatalf("%+v", v)
	}
	base := MacLimits{4, 12288, 200, 2, 3, 2}
	if m := v.Macs[1]; m.Name != "studio" || !m.Env || m.Saved || m.Limits != (MacLimits{}) || m.Base != base || m.Agents == nil {
		t.Fatalf("%+v", m)
	}
	// The agents of .env can use it, so it needs no agent of its own.
	if status, body := p.send("POST", "/api/macs/studio", `{"agents":[],"plans":1,"memory_mb":10240}`); status != 204 {
		t.Fatalf("%d %s", status, body)
	}
	f.wantPool(t, "mini 0/0/0 tart", "studio 2/1/2 tart/studio")
	if m := p.mac("studio"); !m.Env || !m.Saved || m.Limits != (MacLimits{Plans: 1, MemoryMB: 10240}) || m.Base != base {
		t.Fatalf("%+v", m)
	}
	must(t, f.s.Remove("studio"))
	f.wantPool(t, "mini 0/0/0 tart", "studio 2/3/2 tart/studio")
	if m := p.mac("studio"); m.Saved || m.Limits != (MacLimits{}) {
		t.Fatalf("%+v", m)
	}
}

func TestThePageRefusesABadChange(t *testing.T) {
	f := newMacFix(t, envMacs, "")
	p := newMacPage(t, f.s, nil)
	must(t, f.s.Add(MacSettings{Name: "air", Agents: []string{"Leo"}, Jobs: 2, TokenSHA256: hashOf("page"), NextTokenSHA256: hashOf("next"), NextTokenEnd: time.Now().Add(time.Hour)}))
	before, text := p.list()
	if strings.Contains(text, hashOf("page")) || strings.Contains(text, hashOf("next")) || strings.Contains(text, "token") {
		t.Fatalf("the answer has a token: %s", text)
	}
	for body, want := range map[string]string{
		``:                              "bad request body",
		`{`:                             "bad request body",
		`[]`:                            "bad request body",
		`null`:                          "Give the agents",
		`{}`:                            "Give the agents",
		`{"jobs":1}`:                    "Give the agents",
		`{"agents":["Leo"]} {}`:         "bad request body",
		`{"agents":["Leo"],"x":1}`:      "bad request body",
		`{"agents":["Leo"],"name":"b"}`: "bad request body",
		`{"agents":["Leo"],"token_sha256":"` + hashOf("x") + `"}`: "bad request body",
		`{"agents":["Leo"],"jobs":"2"}`:                           "bad request body",
		`{"agents":["Leo"],"jobs":1.5}`:                           "bad request body",
		`{"agents":[]}`:                                           "Select at least one agent",
		`{"agents":[" "]}`:                                        "Select at least one agent",
		`{"agents":["!!"]}`:                                       "bad agent name",
		`{"agents":["Leo"],"jobs":5}`:                             "5 is not from 1 to 4",
		`{"agents":["Leo"],"lanes":-1}`:                           "-1 is not from 1 to 2",
		`{"agents":["Leo"],"memory_mb":12}`:                       "12 is not from 1024",
	} {
		if status, got := p.send("POST", "/api/macs/air", body); status != 400 || !strings.Contains(got, want) {
			t.Errorf("%s: %d %s", body, status, got)
		}
	}
	good := `{"agents":["Leo"]}`
	for _, name := range []string{"none", "AIR", "%2e%2e", "air%2fx"} {
		if status, got := p.send("POST", "/api/macs/"+name, good); status != 404 {
			t.Errorf("%s: %d %s", name, status, got)
		}
	}
	if status, _ := p.send("POST", "/api/macs/air", good, "X-Broker-Page", "1"); status != 401 {
		t.Errorf("no session: %d", status)
	}
	if status, _ := p.send("GET", "/api/macs", "", "X-Broker-Page", "1"); status != 401 {
		t.Errorf("read with no session: %d", status)
	}
	if status, _ := p.send("POST", "/api/macs/air", good, "Authorization", "Bearer "+pageKey); status != 403 {
		t.Errorf("not from the page: %d", status)
	}
	if after, _ := p.list(); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("\n got %+v\nwant %+v", after, before)
	}
	// A Mac that somebody removed does not come back with a late change.
	must(t, f.s.Remove("air"))
	var none errNoMac
	if err := f.s.Change(MacSettings{Name: "air", Agents: []string{"Leo"}}); !errors.As(err, &none) {
		t.Fatalf("%v", err)
	}
	f.wantPool(t, "mini 0/0/0 tart", "studio 2/3/2 tart/studio")
}

// The list has the steps of each Mac, the time of its film, and if its host
// agent is too old.
func TestTheListOfTheMacsHasTheCheck(t *testing.T) {
	f := newCheckFix(t, MacSettings{Name: "mini"})
	p := newMacPage(t, f.svc, f.c)
	f.add("air")
	if m := p.mac("air"); len(m.Steps) != 6 || m.Steps[1].ID != stepMacAgent || m.Steps[1].State != stepRunning || m.Film != nil || m.OldAgent {
		t.Fatalf("%+v", m)
	}
	if m := p.mac("mini"); len(m.Steps) != 6 || m.Steps[5].Detail != noMacCheck {
		t.Fatalf("%+v", m)
	}
	f.macs.set(func() { f.macs.old["air"] = true })
	f.online("air", true)
	f.wait("air", stepMacImage, stepFailed, "too old")
	if m := p.mac("air"); !m.OldAgent {
		t.Fatalf("%+v", m)
	}
	at := time.Now().UTC().Truncate(time.Second)
	f.c.keep("mini", func(st *macState) { st.Test = macCheckState{State: stepDone, Ended: at, Film: true} })
	if m := p.mac("mini"); m.Film == nil || !m.Film.Equal(at) {
		t.Fatalf("%+v", m)
	}
}

// The list tells when the open join code of a Mac ends, so the page knows if its
// command is still good. A code that was used, that ended, or that a new code
// replaced is not open. The list never has the code.
func TestTheListOfTheMacsHasTheEndOfTheJoinCode(t *testing.T) {
	f := newJoinFix(t, nil, "")
	code := f.code("air", "")
	// open gives the value of the list as text.
	open := func() string {
		t.Helper()
		b, err := json.Marshal((&Admin{MacJoin: f.j}).macList().Macs[0])
		must(t, err)
		var v struct {
			Until json.RawMessage `json:"code_until"`
		}
		must(t, json.Unmarshal(b, &v))
		if strings.Contains(string(b), code) {
			t.Fatalf("the list has the code: %s", b)
		}
		return strings.Trim(string(v.Until), `"`)
	}
	first := open()
	f.c.add(time.Minute)
	_, v := f.api("POST", "/api/macs/air/code", "")
	code = commandRe.FindStringSubmatch(v["command"])[3]
	if got := open(); got != v["until"] || got == first {
		t.Fatalf("after a new code: %s, the command has %s, the code before had %s", got, v["until"], first)
	}
	f.join(code)
	if got := open(); got != "null" {
		t.Fatalf("after the join: %s", got)
	}
	f.code("air", "")
	f.c.add(30 * time.Minute)
	if got := open(); got != "null" {
		t.Fatalf("after the end: %s", got)
	}
}
