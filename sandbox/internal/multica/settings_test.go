package multica

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/testaddr"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

const (
	mulDaemon = "mul_dddddddddddddddddddddddddddddddddddddddd"
	mulBroker = "mul_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	mulNew    = "mul_eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	mulMCP    = "mul_cccccccccccccccccccccccccccccccccccccccc"
	mulBad    = "mul_ffffffffffffffffffffffffffffffffffffffff"
)

// fixedMultica gives a client with settings that do not change.
func fixedMultica(baseURL, pat string) *Client {
	return NewClient(&Settings{Env: Env{BaseURL: baseURL, BrokerToken: pat}})
}

// multicaSrv stands in for a Multica backend. The daemon token and the broker
// token have different users with one common workspace.
type multicaSrv struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []string // "METHOD path token workspace"
	last *http.Request
}

func (m *multicaSrv) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.reqs)
}

func newMulticaSrv(t *testing.T) *multicaSrv {
	m := &multicaSrv{}
	users := map[string]string{mulDaemon: "u-daemon", mulNew: "u-daemon", mulBroker: "u-broker", mulMCP: "u-broker"}
	spaces := map[string]string{"u-daemon": `[{"id":"w1"},{"id":"w2"}]`, "u-broker": `[{"id":"w2"},{"id":"w3"},{"id":"w4"}]`}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := bearer(r)
		m.mu.Lock()
		m.reqs = append(m.reqs, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+token+" "+r.Header.Get("X-Workspace-ID")))
		m.last = r
		m.mu.Unlock()
		if r.URL.Path == "/ws" {
			c, err := (&ws.Upgrader{}).Upgrade(w, r)
			if err != nil {
				return
			}
			defer c.Close()
			mt, b, err := c.ReadMessage()
			if err == nil {
				_ = c.WriteMessage(mt, append([]byte("echo "), b...))
			}
			return
		}
		user := users[token]
		switch {
		case user == "":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"invalid token `+token+`"}`)
		case token == mulMCP:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"token scope does not allow REST API access"}`)
		case r.URL.Path == "/api/me":
			_, _ = io.WriteString(w, `{"id":"`+user+`","name":"A Person"}`)
		case r.URL.Path == "/api/workspaces":
			_, _ = io.WriteString(w, spaces[user])
		case strings.HasSuffix(r.URL.Path, "/wakeups"):
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"wake1"}`)
		case strings.HasPrefix(r.URL.Path, "/api/issues/"):
			_, _ = io.WriteString(w, `{"status":"todo","identifier":"DEMO-1"}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	}))
	t.Cleanup(m.Close)
	return m
}

func newSettings(t *testing.T) *Settings {
	dir := t.TempDir()
	return &Settings{Store: &filestore.Secrets{Dir: filepath.Join(dir, "secrets")}, File: filepath.Join(dir, "settings", "multica.json")}
}

// again gives the settings that a new broker process reads.
func again(s *Settings) *Settings {
	return &Settings{Store: s.Store, File: s.File, Env: s.Env}
}

// usePage puts page settings into s with no check of the address: a test
// server is on 127.0.0.1, which CheckAddress refuses.
func usePage(t *testing.T, s *Settings, c Config) {
	t.Helper()
	c.Source = sourcePage
	s.saving.Lock()
	defer s.saving.Unlock()
	must(t, s.commit(c))
}

func TestCheckAddress(t *testing.T) {
	const local = "Groundcrew runs in a container. localhost is the container itself. Give the address of the computer that runs Multica."
	for in, want := range map[string]string{
		"multica.example.com":             "http://multica.example.com",
		"multica.example.com:8080":        "http://multica.example.com:8080",
		"  multica.example.com:8080\n":    "http://multica.example.com:8080",
		"http://multica.example.com":      "http://multica.example.com",
		"http://multica.example.com/":     "http://multica.example.com",
		"https://multica.example.com:443": "https://multica.example.com:443",
		"HTTPS://Multica.Example.com":     "https://multica.example.com",
		"host.docker.internal:8080":       "http://host.docker.internal:8080",
		"my_backend:8080/":                "http://my_backend:8080",
		"192.0.2.7:8080":                  "http://192.0.2.7:8080",
		"[2001:db8::7]:8080":              "http://[2001:db8::7]:8080",
	} {
		if got, err := CheckAddress(in); err != nil || got != want {
			t.Errorf("%q: %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"localhost", "localhost:8080", "http://localhost:8080/", "LOCALHOST", "localhost.", "app.localhost:3000",
		"127.0.0.1", "http://127.0.0.1:8080", "127.0.0.2", "[::1]:8080", "0.0.0.0:8080", "[::ffff:127.0.0.1]:80"} {
		if got, err := CheckAddress(in); err == nil || err.Error() != local {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	const own = "This is the address of Groundcrew. Give the address of the computer that runs Multica."
	for _, in := range []string{"broker", "broker:8094", "http://Broker:8091/", "broker.:8094", "multica-relay:18080"} {
		if got, err := CheckAddress(in); err == nil || err.Error() != own {
			t.Errorf("%q: %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "   ", "ftp://multica.example.com", "ws://multica.example.com", "http://", "http://:8080", ":8080",
		"multica.example.com/api", "http://multica.example.com//", "http://multica.example.com/?", "multica.example.com?a=b", "multica.example.com#x", "multica.example.com#",
		"http://person:SECRET@multica.example.com", "SECRET@multica.example.com", "multica example.com", "multica.example.com :80",
		"multica.example.com:", "multica.example.com:0", "multica.example.com:99999", "multica.example.com:abc", "http://http://multica.example.com",
		"multica.example.com,other", "m%41.example.com", "[fe80::1%25eth0]:80", "2001:db8::7", "-a.example.com", strings.Repeat("a", 400)} {
		got, err := CheckAddress(in)
		if err == nil || got != "" {
			t.Errorf("%q: %q, %v; want an error", in, got, err)
		} else if strings.Contains(err.Error(), "SECRET") || err.Error() == local {
			t.Errorf("%q: error %q", in, err)
		}
	}
}

func TestMulticaSettingsOfThePage(t *testing.T) {
	s := newSettings(t)
	if c, on := s.Get(); on || c != (Config{}) {
		t.Fatalf("empty settings: %+v %t", c, on)
	}
	if _, on := (*Settings)(nil).Get(); on {
		t.Fatal("nil settings are on")
	}
	s.Env = Env{BaseURL: "http://old.example:8080", BrokerToken: "file-broker", DaemonToken: "file-daemon"}
	want := Config{BaseURL: "http://new.example", AppURL: "http://localhost:3000", DaemonToken: mulDaemon, BrokerToken: mulBroker, Source: "page"}
	usePage(t, s, want)
	for name, o := range map[string]*Settings{"this broker": s, "a new broker": again(s)} {
		if c, on := o.Get(); !on || c != want {
			t.Errorf("%s: %+v %t", name, c, on)
		}
	}
	if b, err := os.ReadFile(s.File); err != nil || strings.Contains(string(b), "mul_") {
		t.Fatalf("settings file %s %v", b, err)
	}
	if fi, err := os.Stat(filepath.Join(s.Store.Dir, "multica_daemon_token")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file %v %v", fi, err)
	}
	if v, err := s.Store.Get("multica_broker_token"); err != nil || v != mulBroker {
		t.Fatalf("broker token %v", err)
	}

	// The values of the files are valid again after a remove.
	remove(t, s)
	for name, o := range map[string]*Settings{"this broker": s, "a new broker": again(s)} {
		if c, on := o.Get(); !on || c.Source != "file" || c.BaseURL != "http://old.example:8080" || c.BrokerToken != "file-broker" {
			t.Errorf("%s after the remove: %+v %t", name, c, on)
		}
	}
	for _, n := range []string{"multica_daemon_token", "multica_broker_token"} {
		if _, err := s.Store.Get(n); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is there after the remove: %v", n, err)
		}
	}
	remove(t, s) // no error when there is nothing
}

// Settings that are saved but not usable are not the same as no settings: the
// file settings stay out of use, and a new save or a remove ends the fault.
func TestMulticaSettingsThatCannotBeUsed(t *testing.T) {
	good := Config{BaseURL: "http://new.example", DaemonToken: mulDaemon, BrokerToken: mulBroker, Source: "page"}
	for name, c := range map[string]struct {
		damage func(s *Settings) error
		fault  string
	}{
		"no daemon token":    {func(s *Settings) error { return s.Store.Delete("multica_daemon_token") }, "multica_daemon_token"},
		"empty broker token": {func(s *Settings) error { return s.Store.Set("multica_broker_token", "") }, "multica_broker_token"},
		"bad JSON":           {func(s *Settings) error { return os.WriteFile(s.File, []byte("{"), 0o600) }, "is not correct"},
		// The broker stopped between the tokens and the address of a save.
		"one new token": {func(s *Settings) error { return s.Store.Set("multica_daemon_token", mulNew) }, "tokens do not belong to"},
		"no token check": {func(s *Settings) error {
			return os.WriteFile(s.File, []byte(`{"address":"http://new.example"}`), 0o600)
		}, "tokens do not belong to"},
	} {
		for _, end := range []string{"save", "remove"} {
			old := newSettings(t)
			old.Env = Env{BaseURL: "http://file.example", DaemonToken: "file-daemon", BrokerToken: "file-broker"}
			usePage(t, old, good)
			must(t, c.damage(old))
			s := again(old)
			s.Relay = "http://192.0.2.1:18080"
			if got, on := s.Get(); on || got != (Config{}) {
				t.Errorf("%s: %+v %t", name, got, on)
			}
			if v := s.View(); v.Source != "page" || !strings.Contains(v.Fault, c.fault) || strings.Contains(v.Fault, "mul_") || v.DaemonToken || v.BrokerToken {
				t.Errorf("%s: view %+v", name, v)
			}
			if NewClient(s).On() {
				t.Errorf("%s: the client is on", name)
			}
			want := good
			if end == "save" {
				usePage(t, s, good)
			} else {
				remove(t, s)
				want = Config{BaseURL: "http://file.example", DaemonToken: "file-daemon", BrokerToken: "file-broker", Source: "file"}
			}
			for _, o := range []*Settings{s, again(s)} {
				if got, on := o.Get(); !on || got != want || o.View().Fault != "" {
					t.Errorf("%s, after a %s: %+v %t %+v", name, end, got, on, o.View())
				}
			}
		}
	}
}

// The file with the address makes the settings valid. After a remove that
// stopped in the middle, the tokens are there with no file: the next broker
// deletes them, and nothing else.
func TestMulticaTokensThatAreLeftOver(t *testing.T) {
	page := Config{BaseURL: "http://new.example", DaemonToken: mulDaemon, BrokerToken: mulBroker}
	s := newSettings(t)
	s.Env = Env{BaseURL: "http://file.example", DaemonToken: "file-daemon", BrokerToken: "file-broker"}
	usePage(t, s, page)
	// The names of the installation (secrets/) are not those of the page.
	others := []string{"multica_token", "bot_multica_pat", "gh_pat"}
	for _, n := range others {
		must(t, s.Store.Set(n, "keep"))
	}
	tokens := func(want bool) {
		t.Helper()
		for _, n := range []string{"multica_daemon_token", "multica_broker_token"} {
			if v, err := s.Store.Get(n); (v != "") != want || !want && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("%s: there is a value: %t, %v", n, v != "", err)
			}
		}
	}
	again(s).Get()
	tokens(true)
	// A file that cannot be read is a fault: the tokens stay.
	b, err := os.ReadFile(s.File)
	must(t, err)
	must(t, os.WriteFile(s.File, []byte("{"), 0o600))
	again(s).Get()
	tokens(true)
	must(t, os.WriteFile(s.File, b, 0o600))

	must(t, os.Remove(s.File))
	s = again(s)
	if c, on := s.Get(); !on || c.Source != "file" || c.BrokerToken != "file-broker" {
		t.Errorf("tokens with no address: %+v", s.View())
	}
	tokens(false)
	for _, n := range others {
		if v, err := s.Store.Get(n); v != "keep" {
			t.Errorf("%s: %q %v", n, v, err)
		}
	}
	// A save after that keeps its tokens.
	usePage(t, s, page)
	again(s).Get()
	tokens(true)
}

// A short fault repairs itself, and the log has one line for it.
func TestMulticaSettingsAreReadAgain(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s := newSettings(t)
	usePage(t, s, Config{BaseURL: "http://new.example", DaemonToken: mulDaemon, BrokerToken: mulBroker})
	token := filepath.Join(s.Store.Dir, "multica_daemon_token")
	must(t, os.Rename(token, token+".away"))
	s = again(s)
	base := newDaemonAPI(t, s)
	s.readAgain = time.Nanosecond
	for range 3 {
		if code, body := daemonCall(t, base, "GET", "?generation=-1", ""); code != 503 {
			t.Fatalf("the daemon route in the fault: %d %s", code, body)
		}
	}
	if n := strings.Count(out.String(), "they cannot be used"); n != 1 {
		t.Errorf("%d log lines:\n%s", n, out.String())
	}
	must(t, os.Rename(token+".away", token))
	s.readAgain = time.Hour
	if _, on := s.Get(); on {
		t.Fatal("read again too early")
	}
	s.readAgain = time.Nanosecond
	if code, body := daemonCall(t, base, "GET", "?generation=-1", ""); code != 200 || !strings.Contains(body, mulDaemon) {
		t.Fatalf("the daemon route after the fault: %d %s", code, body)
	}
	if v := s.View(); v.Fault != "" || v.Address != "http://new.example" || !v.DaemonToken {
		t.Fatalf("%+v", v)
	}
}

// A save that fails changes nothing.
func TestMulticaCommitThatFails(t *testing.T) {
	s := newSettings(t)
	old := Config{BaseURL: "http://old.example", DaemonToken: mulDaemon, BrokerToken: mulBroker}
	usePage(t, s, old)
	must(t, os.Remove(s.File))
	must(t, os.MkdirAll(filepath.Join(s.File, "x"), 0o700)) // a folder: the rename fails
	s.saving.Lock()
	err := s.commit(Config{BaseURL: "http://new.example", DaemonToken: mulNew, BrokerToken: mulNew, Source: sourcePage})
	s.saving.Unlock()
	if err == nil {
		t.Fatal("no error")
	}
	if c, _ := s.Get(); c.BaseURL != old.BaseURL || c.DaemonToken != mulDaemon {
		t.Fatalf("settings %+v", c)
	}
	if v, _ := s.Store.Get("multica_daemon_token"); v != mulDaemon {
		t.Fatal("the store has the new token")
	}

	// The same for saved settings that cannot be read now, and with no
	// settings before.
	s = again(s)
	if v := s.View(); v.Fault == "" {
		t.Fatalf("%+v", v)
	}
	s.saving.Lock()
	err = s.commit(Config{BaseURL: "http://new.example", DaemonToken: mulNew, BrokerToken: mulNew, Source: sourcePage})
	s.saving.Unlock()
	if v, _ := s.Store.Get("multica_daemon_token"); err == nil || v != mulDaemon {
		t.Fatal("the saved token is lost")
	}
	must(t, s.deleteTokens())
	s.saving.Lock()
	err = s.commit(Config{BaseURL: "http://new.example", DaemonToken: mulNew, BrokerToken: mulNew, Source: sourcePage})
	s.saving.Unlock()
	if _, gone := s.Store.Get("multica_daemon_token"); err == nil || !errors.Is(gone, os.ErrNotExist) {
		t.Fatal("a token stays with no settings")
	}
}

func TestMulticaCheckOfTheTokens(t *testing.T) {
	m := newMulticaSrv(t)
	s := newSettings(t)
	got, err := s.check(context.Background(), Config{BaseURL: m.URL, DaemonToken: mulDaemon, BrokerToken: mulBroker})
	if err != nil || got != (Check{DaemonUserSame: false, Workspaces: 1}) {
		t.Fatalf("%+v %v", got, err)
	}
	want := []string{"GET /api/me", "GET /api/me " + mulDaemon, "GET /api/workspaces " + mulDaemon, "GET /api/me " + mulBroker, "GET /api/workspaces " + mulBroker}
	if r := m.requests(); !slices.Equal(r, want) {
		t.Fatalf("requests %q", r)
	}
	got, err = s.check(context.Background(), Config{BaseURL: m.URL, DaemonToken: mulDaemon, BrokerToken: mulNew})
	if err != nil || got != (Check{DaemonUserSame: true, Workspaces: 2}) {
		t.Fatalf("same user: %+v %v", got, err)
	}

	for name, c := range map[string]struct{ daemon, broker, field string }{
		"daemon refused": {mulBad, mulBroker, "daemon_token"},
		"broker refused": {mulDaemon, mulBad, "broker_token"},
		"broker scope":   {mulDaemon, mulMCP, "broker_token"},
	} {
		_, err := s.check(context.Background(), Config{BaseURL: m.URL, DaemonToken: c.daemon, BrokerToken: c.broker})
		var fe *fieldError
		if !errors.As(err, &fe) || fe.Field != c.field || fe.Text != "Multica refused this token." {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMulticaCheckOfTheAddress(t *testing.T) {
	answer := func(status int, header, body string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if bearer(r) != "" {
				t.Errorf("a token went to a server that is not Multica")
			}
			if header != "" {
				w.Header().Set("Location", header)
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	free := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-free }))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(free) })

	for name, c := range map[string]struct{ url, cause string }{
		"no server":    {"http://" + testaddr.New(t), "connection refused."},
		"slow server":  {slow.URL, "no answer in 50ms."},
		"redirect":     {answer(301, "https://multica.example.com/api/me", ""), "it sends the request to https://multica.example.com."},
		"the web page": {answer(200, "", "<html>"), "this is not the Multica backend (HTTP 200)."},
		"other server": {answer(404, "", ""), "this is not the Multica backend (HTTP 404)."},
		"fault":        {answer(503, "", ""), "HTTP 503."},
	} {
		s := newSettings(t)
		if name == "slow server" {
			s.checkLimit = 50 * time.Millisecond
		}
		_, err := s.check(context.Background(), Config{BaseURL: c.url, DaemonToken: mulDaemon, BrokerToken: mulBroker})
		var fe *fieldError
		if !errors.As(err, &fe) || fe.Field != "address" || !strings.HasPrefix(fe.Text, "Multica does not answer at this address: ") || !strings.HasSuffix(fe.Text, c.cause) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The input is checked before a request goes out, and nothing is saved.
func TestMulticaSaveRefusesBadInput(t *testing.T) {
	good := Input{Address: "multica.example.com:8080", DaemonToken: mulDaemon, BrokerToken: mulBroker}
	const notPAT = "This is not a personal access token. It starts with mul_."
	for name, c := range map[string]struct {
		change      func(*Input)
		field, text string
	}{
		"path":              {func(i *Input) { i.Address += "/api" }, "address", ""},
		"localhost":         {func(i *Input) { i.Address = "localhost:8080" }, "address", ""},
		"the relay":         {func(i *Input) { i.Address = "https://192.0.2.1:18080/" }, "address", "This is the address of Groundcrew. Give the address of the computer that runs Multica."},
		"app path":          {func(i *Input) { i.AppURL = "http://m.example/x" }, "app_url", ""},
		"other token kind":  {func(i *Input) { i.DaemonToken = "mdt_SECRET" }, "daemon_token", notPAT},
		"only the prefix":   {func(i *Input) { i.BrokerToken = "mul_" }, "broker_token", notPAT},
		"two lines":         {func(i *Input) { i.BrokerToken = "mul_a\nSECRET" }, "broker_token", "The token must be one line with no space in it."},
		"no saved daemon":   {func(i *Input) { i.DaemonToken = "" }, "daemon_token", "Give a token. There is no saved token."},
		"no saved broker":   {func(i *Input) { i.BrokerToken = " " }, "broker_token", "Give a token. There is no saved token."},
		"token of the file": {func(i *Input) { i.BrokerToken = "" }, "broker_token", "Give a token. There is no saved token."},
	} {
		s := newSettings(t)
		s.Env = Env{BaseURL: "http://old.example", BrokerToken: "file-broker"}
		s.Relay = "http://192.0.2.1:18080"
		in := good
		c.change(&in)
		_, err := s.Save(context.Background(), in, 0)
		var fe *fieldError
		if !errors.As(err, &fe) || fe.Field != c.field || c.text != "" && fe.Text != c.text || strings.Contains(fe.Text, "SECRET") {
			t.Errorf("%s: %v", name, err)
		}
		if got, _ := s.Get(); got.Source != "file" {
			t.Errorf("%s: saved %+v", name, got)
		}
	}
}

func TestMulticaClientUsesNewSettingsAtOnce(t *testing.T) {
	a, b := newMulticaSrv(t), newMulticaSrv(t)
	s := newSettings(t)
	c := NewClient(s)
	ctx := context.Background()
	if c.On() {
		t.Fatal("on with no settings")
	}
	if _, err := c.Status(ctx, "w1", "i1"); err == nil {
		t.Fatal("a request with no settings")
	}
	usePage(t, s, Config{BaseURL: a.URL, DaemonToken: mulDaemon, BrokerToken: mulBroker})
	if st, err := c.Status(ctx, "w1", "i1"); err != nil || st != "todo" || !c.On() {
		t.Fatalf("%q %v", st, err)
	}
	usePage(t, s, Config{BaseURL: b.URL, DaemonToken: mulDaemon, BrokerToken: mulNew})
	if err := c.WakeIssue(ctx, "w1", "i1", "ag1", "go on"); err != nil {
		t.Fatal(err)
	}
	remove(t, s)
	if c.On() {
		t.Fatal("on after the remove")
	}
	if r := a.requests(); !slices.Equal(r, []string{"GET /api/issues/i1 " + mulBroker + " w1"}) {
		t.Errorf("first Multica: %q", r)
	}
	if r := b.requests(); !slices.Equal(r, []string{"POST /api/issues/i1/wakeups " + mulNew + " w1", "POST /api/issues/i1/wakeups/wake1/trigger " + mulNew + " w1"}) {
		t.Errorf("second Multica: %q", r)
	}
}

// An installation with files: the same requests as before, with the token of
// the file, which has no rule for its form.
func TestMulticaFileSettings(t *testing.T) {
	m := newMulticaSrv(t)
	s := newSettings(t)
	s.Env = Env{BaseURL: m.URL, AppURL: "https://m.example", DaemonToken: mulDaemon, BrokerToken: mulBroker}
	c := NewClient(s)
	if _, err := c.Status(context.Background(), "w1", "i1"); err != nil {
		t.Fatal(err)
	}
	if r := m.requests(); !slices.Equal(r, []string{"GET /api/issues/i1 " + mulBroker + " w1"}) {
		t.Fatalf("requests %q", r)
	}
	// With no broker token there is a Multica for the daemon, but the broker
	// makes no request.
	s = newSettings(t)
	s.Env = Env{BaseURL: m.URL}
	if cfg, on := s.Get(); !on || cfg.Source != "file" {
		t.Fatalf("%+v %t", cfg, on)
	}
	if NewClient(s).On() {
		t.Fatal("the client is on with no broker token")
	}
}

func TestNamesFollowTheSettings(t *testing.T) {
	s := newSettings(t)
	n := &Names{C: NewClient(s)}
	k := key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "ag1", Kind: key.KindIssue, TaskID: "i1"}
	if got := n.Label(k); got != (adapter.Label{}) {
		t.Fatalf("no settings: %+v", got)
	}
	named := func(want string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"identifier":"`+want+`","slug":"demo"}`)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for _, want := range []string{"ONE-1", "TWO-1"} {
		usePage(t, s, Config{BaseURL: named(want), AppURL: "https://" + strings.ToLower(want), DaemonToken: mulDaemon, BrokerToken: mulBroker})
		for end := time.Now().Add(3 * time.Second); n.Label(k).URL == "" || n.Label(k).Name == ""; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no name %s", want)
			}
		}
		if got := n.Label(k); got.Name != want || got.URL != "https://"+strings.ToLower(want)+"/demo/issues/i1" {
			t.Fatalf("%+v, want %s", got, want)
		}
	}
	remove(t, s)
	if got := n.Label(k); got != (adapter.Label{}) {
		t.Fatalf("after the remove: %+v", got)
	}
}

// Changes during requests: the race detector must find nothing, and each
// request has the address and the token of the same settings.
func TestMulticaChangesDuringRequests(t *testing.T) {
	a, b := newMulticaSrv(t), newMulticaSrv(t)
	s := newSettings(t)
	c := NewClient(s)
	names := &Names{C: c}
	proxy := httptest.NewServer(Proxy(s))
	defer proxy.Close()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		}()
	}
	loop(func() { _, _ = c.Status(context.Background(), "w1", "i1") })
	loop(func() { names.Label(testKey) })
	loop(func() { _, _ = s.daemonWait(context.Background(), -1) })
	loop(func() { s.setReport(DaemonReport{State: "running"}); s.DaemonReport() })
	loop(func() {
		if resp, err := http.Get(proxy.URL + "/x"); err == nil {
			resp.Body.Close()
		}
	})
	for range 30 {
		usePage(t, s, Config{BaseURL: a.URL, DaemonToken: mulDaemon, BrokerToken: mulBroker})
		usePage(t, s, Config{BaseURL: b.URL, DaemonToken: mulDaemon, BrokerToken: mulNew})
		remove(t, s)
	}
	close(stop)
	wg.Wait()
	for _, r := range a.requests() {
		if strings.Contains(r, mulNew) {
			t.Fatalf("the first Multica got the token of the second: %s", r)
		}
	}
	for _, r := range b.requests() {
		if strings.Contains(r, mulBroker) {
			t.Fatalf("the second Multica got the token of the first: %s", r)
		}
	}
}
