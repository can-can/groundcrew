package multica

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// throughName sends the requests for multica.test to srv: the page refuses
// the address 127.0.0.1 of a test server.
func throughName(t *testing.T, srv *multicaSrv) *http.Client {
	u, err := url.Parse(srv.URL)
	must(t, err)
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}
}

// multicaPage uses the platform as the page of the broker does.
type multicaPage struct {
	t    *testing.T
	s    *Settings
	mp   *Platform
	srv  *multicaSrv
	log  *syncBuffer
	off  []bool // the calls of SetOff
	runs int    // the active runs of Multica tasks
}

func newMulticaPage(t *testing.T) *multicaPage {
	f := &multicaPage{t: t, s: newSettings(t), srv: newMulticaSrv(t), log: &syncBuffer{}}
	f.s.HTTP = throughName(t, f.srv)
	f.s.SetOff = func(_ context.Context, off bool) error { f.off = append(f.off, off); return nil }
	f.mp = New(f.s, "", "")
	log.SetOutput(f.log)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return f
}

// start makes the platform again with the saved settings, as a new process does.
func (f *multicaPage) start() {
	f.s = again(f.s)
	f.s.HTTP = throughName(f.t, f.srv)
	f.mp = New(f.s, "", "")
}

func (f *multicaPage) noToken(v any) {
	f.t.Helper()
	b, err := json.Marshal(v)
	must(f.t, err)
	for _, token := range []string{mulDaemon, mulBroker, mulNew, mulBad} {
		if strings.Contains(string(b), token) {
			f.t.Errorf("a token in the answer %s", b)
		}
	}
}

// act does an action of the card tokens and checks that no token comes back.
func (f *multicaPage) act(action string, fields map[string]string, rev string, force bool) adapter.ActResult {
	f.t.Helper()
	res, err := f.mp.Act(context.Background(), adapter.ActParams{Card: "tokens", Action: action, Fields: fields, Rev: rev, Force: force, Runs: f.runs})
	must(f.t, err)
	f.noToken(res)
	return res
}

// card gives the card tokens.
func (f *multicaPage) card() adapter.Card {
	f.t.Helper()
	page, err := f.mp.Page(context.Background(), adapter.PageParams{})
	must(f.t, err)
	must(f.t, page.Check())
	f.noToken(page)
	for _, c := range page.Cards {
		if c.ID == "tokens" {
			return c
		}
	}
	f.t.Fatalf("no tokens card in %+v", page.Cards)
	return adapter.Card{}
}

func cardHasText(c adapter.Card, want string) bool {
	for _, ln := range c.Lines {
		if strings.Contains(ln.Text, want) {
			return true
		}
	}
	return false
}

func cardHasAction(c adapter.Card, id string) bool {
	for _, a := range c.Actions {
		if a.ID == id {
			return true
		}
	}
	return false
}

func fieldValue(c adapter.Card, id string) string {
	for _, fld := range c.Fields {
		if fld.ID == id {
			return fld.Value
		}
	}
	return ""
}

func TestMulticaSaveOnThePage(t *testing.T) {
	f := newMulticaPage(t)
	good := map[string]string{"address": "multica.test:8080/", "app_url": "localhost:3000", "daemon_token": " " + mulDaemon + "\n", "broker_token": mulBroker}
	if out := f.act("save", good, "", false); out != (adapter.ActResult{Text: "The Multica settings are saved."}) {
		t.Fatalf("%+v", out)
	}
	want := Config{BaseURL: "http://multica.test:8080", AppURL: "http://localhost:3000", DaemonToken: mulDaemon, BrokerToken: mulBroker, Source: "page"}
	if c, on := f.s.Get(); !on || c != want {
		t.Fatalf("%+v %t", c, on)
	}
	// The tokens card shows the check note from the save.
	tc := f.card()
	if !cardHasText(tc, "The two tokens belong to different users of Multica. They have 1 workspace in common.") {
		t.Errorf("check note missing in card lines: %+v", tc.Lines)
	}
	if out := f.act("save", good, "stale-rev", false); !out.Stale || out.Error == "" {
		t.Errorf("an old revision: %+v", out)
	}
	if out := f.act("save", good, tc.Rev, false); out.Error != "" {
		t.Errorf("the revision of the card: %+v", out)
	}

	// An error names its field, and the settings stay.
	for field, in := range map[string]map[string]string{
		"address":      {"address": "multica.test/x", "daemon_token": mulNew, "broker_token": mulNew},
		"app_url":      {"address": "multica.test", "app_url": "ftp://x"},
		"daemon_token": {"address": "multica.test:8080", "daemon_token": mulBad},
		"broker_token": {"address": "multica.test:8080", "broker_token": mulBad},
	} {
		if out := f.act("save", in, "", false); out.Stale || out.Field != field || out.Error == "" {
			t.Errorf("%s: %+v", field, out)
		}
	}
	for _, in := range []adapter.ActParams{{Card: "tokens", Action: "x"}, {Card: "x", Action: "save"}, {Card: "runtime", Action: "remove"}} {
		if out, err := f.mp.Act(context.Background(), in); err != nil || out.Error == "" {
			t.Errorf("%+v: %+v %v", in, out, err)
		}
	}
	if c, _ := f.s.Get(); c != want {
		t.Fatalf("changed: %+v", c)
	}

	// Empty tokens keep the saved ones.
	if out := f.act("save", map[string]string{"address": "multica.test:8080"}, "", false); out.Error != "" {
		t.Fatalf("%+v", out)
	}
	want.AppURL = ""
	if c, _ := f.s.Get(); c != want {
		t.Fatalf("%+v", c)
	}
	if out := f.act("remove", nil, "", false); out != (adapter.ActResult{Text: "The Multica settings are removed."}) {
		t.Fatalf("remove: %+v", out)
	}
	if _, on := f.s.Get(); on {
		t.Fatal("on after the remove")
	}
	if strings.Contains(f.log.String(), "mul_") {
		t.Fatalf("a token in the log:\n%s", f.log.String())
	}
}

// The broker may delete the sandboxes of issues only after the person took the
// connection away, and no more as soon as there is one.
func TestMulticaTellsTheBrokerWhenItIsOff(t *testing.T) {
	good := map[string]string{"address": "multica.test", "daemon_token": mulDaemon, "broker_token": mulBroker}
	f := newMulticaPage(t)
	check := func(what string, want ...bool) {
		t.Helper()
		if !slices.Equal(f.off, want) {
			t.Errorf("%s: off %t, want %t", what, f.off, want)
		}
		f.off = nil
	}
	f.act("save", map[string]string{"address": "multica.test"}, "", false)
	check("a save that is refused")
	f.act("save", good, "", false)
	check("a save", false)
	f.act("remove", nil, "", false)
	check("a remove", true)

	// The settings of the files are valid after the remove.
	f.s.Env = Env{BaseURL: "http://file.example", BrokerToken: "file-broker"}
	f.act("save", good, "", false)
	f.act("remove", nil, "", false)
	check("a remove with file settings", false)

	// The broker does not answer: nothing is saved, because it could delete the
	// sandboxes of the connection that is new.
	f.s.Env = Env{}
	f.s.SetOff = func(context.Context, bool) error { return errors.New("no broker") }
	if _, err := f.mp.Act(context.Background(), adapter.ActParams{Card: "tokens", Action: "save", Fields: good}); err == nil {
		t.Error("a save that the broker does not know")
	}
	if c, on := f.s.Get(); on {
		t.Errorf("saved %+v", c)
	}
}

// A saved token goes only to the server that it was saved for.
func TestMulticaSavedTokensAreForOneServer(t *testing.T) {
	f := newMulticaPage(t)
	usePage(t, f.s, Config{BaseURL: "http://multica.test", DaemonToken: mulDaemon, BrokerToken: mulBroker})
	const text = "This is a different server. Type the two tokens again."
	for name, c := range map[string]struct {
		in    map[string]string
		force bool
		field string
	}{
		"host":              {map[string]string{"address": "other.test"}, false, "daemon_token"},
		"subdomain":         {map[string]string{"address": "a.multica.test"}, false, "daemon_token"},
		"port":              {map[string]string{"address": "multica.test:8080"}, false, "daemon_token"},
		"scheme":            {map[string]string{"address": "https://multica.test"}, false, "daemon_token"},
		"scheme, same port": {map[string]string{"address": "https://multica.test:80"}, false, "daemon_token"},
		"force":             {map[string]string{"address": "other.test"}, true, "daemon_token"},
		"only the daemon":   {map[string]string{"address": "other.test", "daemon_token": mulNew}, false, "broker_token"},
		"only the broker":   {map[string]string{"address": "other.test", "broker_token": mulNew}, false, "daemon_token"},
	} {
		if out := f.act("save", c.in, "", c.force); out.Error != text || out.Field != c.field {
			t.Errorf("%s: %+v", name, out)
		}
	}
	if r := f.srv.requests(); len(r) != 0 {
		t.Fatalf("requests to the new address: %q", r)
	}
	if c, _ := f.s.Get(); c.BaseURL != "http://multica.test" || c.DaemonToken != mulDaemon {
		t.Fatalf("changed: %+v", c)
	}
	// The same server in a different form, and a different server with two tokens.
	for _, in := range []map[string]string{{"address": "multica.test:80"}, {"address": "HTTP://Multica.test/"}, {"address": "multica.test", "broker_token": mulBroker},
		{"address": "other.test", "daemon_token": mulDaemon, "broker_token": mulBroker}} {
		if out := f.act("save", in, "", false); out.Error != "" {
			t.Errorf("%v: %+v", in["address"], out)
		}
	}
	if c, _ := f.s.Get(); c.BaseURL != "http://other.test" || c.DaemonToken != mulDaemon || c.BrokerToken != mulBroker {
		t.Fatalf("%+v", c)
	}
}

func TestMulticaViewOnThePage(t *testing.T) {
	f := newMulticaPage(t)

	// No settings.
	c := f.card()
	if c.State != "todo" || c.Tag != "Not connected" || fieldValue(c, "address") != "" || cardHasAction(c, "remove") {
		t.Errorf("no settings: %+v", c)
	}

	// Files.
	f.s.Env = Env{BaseURL: "http://file.example:8080/", BrokerToken: mulBroker}
	c = f.card()
	if c.State != "done" || c.Tag != "From files" || fieldValue(c, "address") != "http://file.example:8080" || cardHasAction(c, "remove") || !cardHasText(c, "The files of this installation") {
		t.Errorf("files: %+v", c)
	}

	// Page.
	usePage(t, f.s, Config{BaseURL: "http://m.example", AppURL: "https://a.example", DaemonToken: mulDaemon, BrokerToken: mulBroker})
	c = f.card()
	if c.State != "done" || c.Tag != "Connected" || fieldValue(c, "address") != "http://m.example" || fieldValue(c, "app_url") != "https://a.example" || !cardHasAction(c, "remove") || !cardHasText(c, "Web address: https://a.example") {
		t.Errorf("page: %+v", c)
	}

	// Fault.
	must(t, os.WriteFile(f.s.File, []byte("{"), 0o600))
	f.start()
	c = f.card()
	if c.State != "failed" || c.Tag != "Not usable" || !cardHasAction(c, "remove") || !cardHasText(c, "The saved Multica settings cannot be used:") {
		t.Errorf("fault: %+v", c)
	}
}

// With settings that cannot be read, a daemon can still have a run with them.
func TestMulticaChangeInAFaultWhileARunIsActive(t *testing.T) {
	f := newMulticaPage(t)
	must(t, os.MkdirAll(filepath.Dir(f.s.File), 0o700))
	must(t, os.WriteFile(f.s.File, []byte("{"), 0o600))
	f.start()
	f.runs = 1
	in := map[string]string{"address": "multica.test", "daemon_token": mulDaemon, "broker_token": mulBroker}
	if out := f.act("remove", nil, "", false); !out.Stale {
		t.Errorf("remove: %+v", out)
	}
	if out := f.act("save", in, "", false); !out.Stale {
		t.Errorf("save: %+v", out)
	}
	if out := f.act("save", in, "", true); out.Error != "" {
		t.Errorf("save with force: %+v", out)
	}
	if v := f.s.View(); v.Fault != "" || v.Address != "http://multica.test" {
		t.Errorf("%+v", v)
	}
}

func TestMulticaChangeWhileARunIsActive(t *testing.T) {
	f := newMulticaPage(t)
	page := func(change map[string]string) map[string]string {
		in := map[string]string{"address": "multica.test", "daemon_token": mulDaemon, "broker_token": mulBroker}
		for k, v := range change {
			in[k] = v
		}
		return in
	}
	f.runs = 1
	// The first settings end no run.
	if out := f.act("save", page(nil), "", false); out.Error != "" {
		t.Fatalf("first save: %+v", out)
	}
	for name, c := range map[string]struct {
		change map[string]string
		busy   bool
	}{
		"no change":        {nil, false},
		"new broker token": {map[string]string{"broker_token": mulNew}, false},
		"new address":      {map[string]string{"address": "other.test"}, true},
		"new daemon token": {map[string]string{"daemon_token": mulNew}, true},
		// The daemon starts again for a new web address too.
		"new web address": {map[string]string{"app_url": "m.example"}, true},
	} {
		out := f.act("save", page(c.change), "", false)
		if out.Stale != c.busy || c.busy && out.Error != "1 run of a Multica task is active. This change ends it." {
			t.Errorf("%s: %+v", name, out)
		}
	}
	f.runs = 2
	if out := f.act("remove", nil, "", false); !out.Stale || out.Error != "2 runs of Multica tasks are active. This change ends them." {
		t.Errorf("remove: %+v", out)
	}
	if c, on := f.s.Get(); !on || c.BaseURL != "http://multica.test" || c.DaemonToken != mulDaemon {
		t.Fatalf("changed: %+v", c)
	}
	if out := f.act("save", page(map[string]string{"address": "other.test"}), "", true); out.Error != "" {
		t.Errorf("force: %+v", out)
	}
	if out := f.act("remove", nil, "", true); out.Error != "" {
		t.Errorf("remove with force: %+v", out)
	}
}

// daemonCall sends a request of the daemon container.
func daemonCall(t *testing.T, base, method, query, body string) (int, string) {
	t.Helper()
	rq, _ := http.NewRequest(method, base+"/v1/multica/daemon"+query, strings.NewReader(body))
	rq.Header.Set("X-GC-Token", "tok")
	resp, err := http.DefaultClient.Do(rq)
	must(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func newDaemonAPI(t *testing.T, s *Settings) string {
	mux := http.NewServeMux()
	s.DaemonRoutes(mux, func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-GC-Token") != "tok" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestMulticaSettingsForTheDaemon(t *testing.T) {
	s := newSettings(t)
	base := newDaemonAPI(t, s)
	if resp, err := http.Get(base + "/v1/multica/daemon"); err != nil || resp.StatusCode != 401 {
		t.Fatalf("no token: %v %v", resp, err)
	}
	get := func(have int) map[string]any {
		t.Helper()
		code, body := daemonCall(t, base, "GET", fmt.Sprintf("?generation=%d", have), "")
		out := map[string]any{}
		if code != 200 || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("%d %s", code, body)
		}
		return out
	}
	check := func(got map[string]any, want string) int {
		t.Helper()
		g, ok := got["generation"].(float64)
		if !ok || g < 0 {
			t.Fatalf("generation %v", got["generation"])
		}
		delete(got, "generation")
		b, _ := json.Marshal(got)
		if string(b) != want {
			t.Fatalf("got  %s\nwant %s", b, want)
		}
		return int(g)
	}
	const off = `{"app_url":"","on":false,"source":"","token":"","url":""}`
	n := check(get(-1), off)

	// A request with the known generation waits for the change.
	type answer struct {
		v  map[string]any
		at time.Time
	}
	got := make(chan answer, 1)
	go func() { v := get(n); got <- answer{v, time.Now()} }()
	select {
	case a := <-got:
		t.Fatalf("an answer with no change: %v", a.v)
	case <-time.After(100 * time.Millisecond):
	}
	changed := time.Now()
	usePage(t, s, Config{BaseURL: "http://m.example", AppURL: "http://a.example", DaemonToken: mulDaemon, BrokerToken: mulBroker})
	select {
	case a := <-got:
		if d := a.at.Sub(changed); d > time.Second {
			t.Errorf("the answer came after %s", d)
		}
		if n2 := check(a.v, `{"app_url":"http://a.example","on":true,"source":"page","token":"`+mulDaemon+`","url":"http://m.example"}`); n2 == n {
			t.Error("the same generation after a change")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no answer after the change")
	}
	remove(t, s)
	check(get(-1), off)

	// With no change, the answer comes after the limit.
	s.daemonLimit = 50 * time.Millisecond
	n = check(get(-1), off)
	if n2 := check(get(n), off); n2 != n {
		t.Fatalf("generation %d, was %d", n2, n)
	}
	if code, _ := daemonCall(t, base, "GET", "?generation=x", ""); code != 400 {
		t.Fatalf("bad generation: %d", code)
	}

	// File settings are on with no broker token, and with no daemon token.
	s = newSettings(t)
	s.Env = Env{BaseURL: "http://backend:8080", AppURL: "https://m.example"}
	base = newDaemonAPI(t, s)
	check(get(-1), `{"app_url":"https://m.example","on":true,"source":"file","token":"","url":"http://backend:8080"}`)
}

func TestMulticaDaemonReport(t *testing.T) {
	s := newSettings(t)
	usePage(t, s, Config{BaseURL: "http://m.example", DaemonToken: mulDaemon, BrokerToken: mulBroker})
	base := newDaemonAPI(t, s)
	if _, ok := s.DaemonReport(); ok {
		t.Fatal("a report before the first one")
	}
	const id = "0123456789abcdef0123456789abcdef" // a daemon ID can have this form
	before := time.Now()
	if code, _ := daemonCall(t, base, "POST", "", `{"state":"running","daemon_id":"`+id+`","error":""}`); code/100 != 2 {
		t.Fatal(code)
	}
	r, ok := s.DaemonReport()
	if !ok || r.State != "running" || r.DaemonID != id || r.Error != "" || r.At.Before(before) {
		t.Fatalf("%+v %t", r, ok)
	}

	b, _ := json.Marshal(map[string]string{"state": "failed", "daemon_id": mulNew, "error": "Bearer " + mulDaemon + " and " + mulNew + " " + strings.Repeat("é", 400)})
	if code, _ := daemonCall(t, base, "POST", "", string(b)); code/100 != 2 {
		t.Fatal(code)
	}
	r, _ = s.DaemonReport()
	if r.State != "failed" || strings.Contains(r.Error+r.DaemonID, "mul_") || len([]rune(r.Error)) != 300 {
		t.Fatalf("%+v", r)
	}
	for _, body := range []string{"{", `{"state":"other"}`, `{}`} {
		if code, _ := daemonCall(t, base, "POST", "", body); code != 400 {
			t.Errorf("%s: %d", body, code)
		}
	}
	if now, _ := s.DaemonReport(); now != r {
		t.Fatalf("a bad report changed %+v", now)
	}

	// A new broker token does not touch the daemon. A new address does: the
	// last report is about the old one.
	usePage(t, s, Config{BaseURL: "http://m.example", DaemonToken: mulDaemon, BrokerToken: mulNew})
	if _, ok := s.DaemonReport(); !ok {
		t.Fatal("no report after a new broker token")
	}
	usePage(t, s, Config{BaseURL: "http://other.example", DaemonToken: mulDaemon, BrokerToken: mulNew})
	if r, ok := s.DaemonReport(); ok {
		t.Fatalf("the report about the old settings: %+v", r)
	}
}

// The log of the page and the errors show no Multica token.
func TestRedactMulticaTokens(t *testing.T) {
	for _, tok := range []string{mulDaemon, "mat_0123456789abcdef0123456789abcdef01234567", "mdt_0123456789abcdef0123456789abcdef01234567", "moa_0123456789abcdef0123456789abcdef01234567"} {
		for _, text := range []string{"token " + tok, `{"a":"x\n` + tok + `"}`} {
			if got := safetext.Secrets(text); strings.Contains(got, tok[4:]) {
				t.Errorf("%s", got)
			}
		}
	}
	if got := safetext.Secrets("format_abcdefghijklmnopqrstuvwxyz"); got != "format_abcdefghijklmnopqrstuvwxyz" {
		t.Error(got)
	}
}
