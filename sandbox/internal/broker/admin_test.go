package broker

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

const pageKey = "0123456789abcdef0123456789abcdef"

type pageFix struct {
	t        *testing.T
	a        *Admin
	fs       *fakeSandboxes
	m        *Manager
	svc      RunService
	url      string
	localURL string
	cookie   *http.Cookie
}

func newPageFix(t *testing.T) *pageFix {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	a := &Admin{M: m, Portal: testPortal()}
	f := &pageFix{t: t, a: a, fs: fs, m: m, svc: a.Watch(m)}
	api := NewAdminAPI(a, false)
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	lsrv := httptest.NewServer(api.LocalHandler())
	t.Cleanup(lsrv.Close)
	f.url, f.localURL = srv.URL, lsrv.URL
	return f
}

// do sends a request. auth == pageKey sends an authenticated session cookie;
// any other non-empty auth sends Authorization: Bearer (which must be refused).
func (f *pageFix) do(method, path, auth, body string, page bool) (*http.Response, string) {
	f.t.Helper()
	rq, _ := http.NewRequest(method, f.url+path, strings.NewReader(body))
	if auth == pageKey {
		if f.cookie == nil && f.a != nil && f.a.Sessions != nil {
			tok := f.a.Sessions.New("Test browser", adminSession)
			name := adminCookie
			if f.a.PageURL != "" {
				if api := (&adminAPI{a: f.a}); api.cookieName() != "" {
					name = api.cookieName()
				}
			}
			f.cookie = &http.Cookie{Name: name, Value: tok}
		}
		if f.cookie != nil {
			rq.AddCookie(f.cookie)
		}
	} else if auth != "" {
		rq.Header.Set("Authorization", "Bearer "+auth)
	}
	if page {
		rq.Header.Set("X-Broker-Page", "1")
	}
	resp, err := http.DefaultClient.Do(rq)
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (f *pageFix) localDo(method, path, body string, page bool) (*http.Response, string) {
	f.t.Helper()
	rq, _ := http.NewRequest(method, f.localURL+path, strings.NewReader(body))
	if page {
		rq.Header.Set("X-Broker-Page", "1")
	}
	resp, err := http.DefaultClient.Do(rq)
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (f *pageFix) post(path string) (int, string) {
	f.t.Helper()
	r, b := f.do("POST", path, pageKey, "{}", true)
	return r.StatusCode, b
}

func TestPageNeedsTheOwnerKey(t *testing.T) {
	f := newPageFix(t)
	r, err := f.svc.StartRun(context.Background(), req(staleDir))
	must(t, err)
	f.svc.EndRun(r.ID)
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/state"}, {"POST", "/api/sandboxes/" + testKey.ID() + "/delete"}, {"POST", "/api/runs/x/stop"},
		{"POST", "/api/jobs/x/cancel"}, {"POST", "/api/clean-up"}, {"POST", "/api/faults/x/hide"},
	} {
		for _, k := range []string{"", "wrong", testToken} {
			if resp, _ := f.do(c.method, c.path, k, "{}", true); resp.StatusCode != 401 {
				t.Errorf("%s %s with key %q: %d", c.method, c.path, k, resp.StatusCode)
			}
		}
	}
	if len(f.fs.deletes) != 0 {
		t.Fatalf("deletes %v", f.fs.deletes)
	}
	// Another site can make the browser send a POST, but not this header.
	if resp, _ := f.do("POST", "/api/sandboxes/"+testKey.ID()+"/delete", pageKey, "{}", false); resp.StatusCode != 403 {
		t.Fatalf("POST without the page header: %d", resp.StatusCode)
	}
	for _, p := range []string{"/", "/assets/index-a1.js", "/assets/index-a1.css"} {
		resp, b := f.do("GET", p, "", "", false)
		if resp.StatusCode != 200 || b == "" || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'none'") {
			t.Errorf("%s: %d, %d bytes", p, resp.StatusCode, len(b))
		}
	}
}

func TestPageSession(t *testing.T) {
	f := newPageFix(t)
	// Old POST /api/sign-in and Bearer tokens on TCP must not work.
	if resp, _ := f.do("POST", "/api/sign-in", "", `{"key":"`+pageKey+`"}`, true); resp.StatusCode != 404 && resp.StatusCode != 405 {
		t.Fatalf("removed /api/sign-in: %d", resp.StatusCode)
	}
	rq, _ := http.NewRequest("GET", f.url+"/api/state", nil)
	rq.Header.Set("Authorization", "Bearer "+pageKey)
	resp, err := http.DefaultClient.Do(rq)
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("Bearer on TCP: %d, want 401", resp.StatusCode)
	}
	c := f.cookieFor(uaChromeMac)
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.MaxAge != 90*24*3600 {
		t.Fatalf("cookie %+v", c)
	}
	api := &adminAPI{a: f.a, open: false, now: time.Now}
	with := func(v string) *http.Request {
		r := httptest.NewRequest("GET", "/api/state", nil)
		r.AddCookie(&http.Cookie{Name: c.Name, Value: v})
		return r
	}
	if !api.signedIn(with(c.Value)) {
		t.Fatal("a good session is refused")
	}
	// The cookie of a broker before the sessions: an end time and a signature
	// with an old owner key. It is not a session.
	m := hmac.New(sha256.New, []byte(pageKey))
	m.Write([]byte("broker-page-session|99999999999"))
	old := "99999999999." + hex.EncodeToString(m.Sum(nil))
	for name, v := range map[string]string{"a cookie of an older broker": old, "a different token": c.Value + "x", "empty": "", "an old owner key": pageKey} {
		if api.signedIn(with(v)) {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A browser has the same cookies for all ports of a computer. So each installation
// has a name of its own for its cookie, and a sign-in to one does not end the session
// of a different one.
func TestCookieOfEachInstallation(t *testing.T) {
	jar := map[string]string{}
	in := func(pageURL string) *pageFix {
		f := newPageFix(t)
		f.a.PageURL = pageURL
		c := f.cookieFor("A browser")
		jar[c.Name] = c.Value
		return f
	}
	signedIn := func(f *pageFix, names ...string) bool {
		r := httptest.NewRequest("GET", "/api/state", nil)
		for _, n := range names {
			r.AddCookie(&http.Cookie{Name: n, Value: jar[n]})
		}
		return (&adminAPI{a: f.a, open: false, now: time.Now}).signedIn(r)
	}
	one, two := in("http://localhost:3200"), in("http://localhost:3300")
	const c1, c2 = "broker_session_3200", "broker_session_3300"
	if len(jar) != 2 || jar[c1] == "" || jar[c2] == "" {
		t.Fatalf("the cookies %v", slices.Collect(maps.Keys(jar)))
	}
	if !signedIn(one, c2, c1) || !signedIn(two, c1, c2) {
		t.Error("a browser is not signed in to both")
	}
	if signedIn(one, c2) || signedIn(two, c1) {
		t.Error("the cookie of a different installation signs in")
	}

	// The browsers from before this name stay signed in, and a sign-out ends them.
	jar["broker_session"] = jar[c1]
	if !signedIn(one, "broker_session") || signedIn(two, "broker_session") {
		t.Error("the cookie with the old name")
	}
	rq, _ := http.NewRequest("POST", one.url+"/api/sign-out", nil)
	rq.Header.Set("X-Broker-Page", "1")
	rq.AddCookie(&http.Cookie{Name: "broker_session", Value: jar[c1]})
	resp, err := http.DefaultClient.Do(rq)
	must(t, err)
	resp.Body.Close()
	var gone []string
	for _, c := range resp.Cookies() {
		if c.MaxAge < 0 {
			gone = append(gone, c.Name)
		}
	}
	if slices.Sort(gone); !slices.Equal(gone, []string{"broker_session", c1}) || signedIn(one, "broker_session") {
		t.Errorf("after the sign-out: %v", gone)
	}
}

// cookieFor signs a browser in with a one-time link from the local channel and
// gives its session cookie.
func (f *pageFix) cookieFor(userAgent string) *http.Cookie {
	f.t.Helper()
	resp, body := f.localDo("POST", "/api/link", "", true)
	var out struct {
		URL string `json:"url"`
	}
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &out) != nil {
		f.t.Fatalf("local POST /api/link: %d %s", resp.StatusCode, body)
	}
	_, code, ok := strings.Cut(out.URL, "#link=")
	if !ok || code == "" {
		f.t.Fatalf("link URL %q has no code", out.URL)
	}
	rq, _ := http.NewRequest("POST", f.url+"/api/sign-in/link", strings.NewReader(`{"code":"`+code+`"}`))
	rq.Header.Set("X-Broker-Page", "1")
	rq.Header.Set("User-Agent", userAgent)
	resp2, err := http.DefaultClient.Do(rq)
	must(f.t, err)
	resp2.Body.Close()
	if resp2.StatusCode != 204 || len(resp2.Cookies()) != 1 {
		f.t.Fatalf("link sign-in: %d", resp2.StatusCode)
	}
	return resp2.Cookies()[0]
}

// as sends a request with the session cookie c.
func (f *pageFix) as(c *http.Cookie, method, path string) (int, string) {
	f.t.Helper()
	rq, _ := http.NewRequest(method, f.url+path, nil)
	rq.Header.Set("X-Broker-Page", "1")
	if c != nil {
		rq.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(rq)
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

const (
	uaChromeMac    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	uaSafariIPhone = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1"
)

// Given two browsers that are signed in. When the owner looks at the list.
// Then the list has the two browsers, and this browser is the first one. When
// the owner signs the other browser out, that browser is not signed in any
// more, and this browser is.
func TestOwnerSeesTheBrowsersAndSignsOneOut(t *testing.T) {
	f := newPageFix(t)
	mac, phone := f.cookieFor(uaChromeMac), f.cookieFor(uaSafariIPhone)
	if mac.Value == phone.Value {
		t.Fatal("two browsers have the same session")
	}
	list := func(c *http.Cookie) (out struct {
		Open     bool
		Sessions []SessionView
	}) {
		t.Helper()
		code, body := f.as(c, "GET", "/api/sessions")
		if code != 200 || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatalf("GET /api/sessions: %d %s", code, body)
		}
		if strings.Contains(body, mac.Value) || strings.Contains(body, phone.Value) || strings.Contains(body, "sum") {
			t.Fatalf("the list has a session token or its SHA-256: %s", body)
		}
		return out
	}
	l := list(mac)
	if l.Open || len(l.Sessions) != 2 || l.Sessions[0].Browser != "Chrome on macOS" || !l.Sessions[0].Current ||
		l.Sessions[1].Browser != "Safari on iPhone" || l.Sessions[1].Current || l.Sessions[1].SignedIn.IsZero() {
		t.Fatalf("the list for the Mac: %+v", l)
	}
	if l := list(phone); !l.Sessions[0].Current || l.Sessions[0].Browser != "Safari on iPhone" {
		t.Fatalf("the list for the phone: %+v", l)
	}
	// No list without a sign-in, and no sign-out from a different site.
	if code, _ := f.as(nil, "GET", "/api/sessions"); code != 401 {
		t.Fatalf("the list with no session: %d", code)
	}
	rqNoHdr, _ := http.NewRequest("POST", f.url+"/api/sessions/"+l.Sessions[1].ID+"/sign-out", nil)
	rqNoHdr.AddCookie(mac)
	respNoHdr, err := http.DefaultClient.Do(rqNoHdr)
	must(t, err)
	respNoHdr.Body.Close()
	if respNoHdr.StatusCode != 403 {
		t.Fatalf("sign-out with no page header: %d", respNoHdr.StatusCode)
	}
	if code, _ := f.as(mac, "POST", "/api/sessions/"+l.Sessions[1].ID+"/sign-out"); code != 204 {
		t.Fatalf("sign the phone out: %d", code)
	}
	if code, _ := f.as(phone, "GET", "/api/state"); code != 401 {
		t.Fatalf("the phone after its sign-out: %d", code)
	}
	if code, _ := f.as(mac, "GET", "/api/state"); code != 200 {
		t.Fatalf("the Mac after the sign-out of the phone: %d", code)
	}
	if code, _ := f.as(mac, "POST", "/api/sessions/"+l.Sessions[1].ID+"/sign-out"); code != 404 {
		t.Fatalf("a second sign-out of the same browser: %d", code)
	}
	if l := list(mac); len(l.Sessions) != 1 {
		t.Fatalf("the list after the sign-out: %+v", l)
	}
	// "Sign out" in a browser ends its session in the broker, not only its cookie.
	if code, _ := f.as(mac, "POST", "/api/sign-out"); code != 204 {
		t.Fatalf("sign-out: %d", code)
	}
	if code, _ := f.as(mac, "GET", "/api/state"); code != 401 {
		t.Fatalf("the Mac with its old cookie after Sign out: %d", code)
	}
}

// "Sign out of all" ends each session. The local channel still works for the
// commands on the host, and a new link signs a browser in again.
func TestOwnerSignsAllBrowsersOut(t *testing.T) {
	f := newPageFix(t)
	mac, phone := f.cookieFor(uaChromeMac), f.cookieFor(uaSafariIPhone)
	if code, _ := f.as(mac, "POST", "/api/sessions/sign-out-all"); code != 204 {
		t.Fatalf("sign out of all: %d", code)
	}
	for name, c := range map[string]*http.Cookie{"the Mac": mac, "the phone": phone} {
		if code, _ := f.as(c, "GET", "/api/state"); code != 401 {
			t.Errorf("%s after Sign out of all: %d", name, code)
		}
	}
	if resp, _ := f.localDo("GET", "/api/state", "", false); resp.StatusCode != 200 {
		t.Fatalf("the local channel after Sign out of all: %d", resp.StatusCode)
	}
	resp, body := f.localDo("POST", "/api/link", "", true)
	var link struct{ URL string }
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &link) != nil {
		t.Fatalf("a new link: %d %s", resp.StatusCode, body)
	}
	_, code, _ := strings.Cut(link.URL, "#link=")
	resp, _ = f.do("POST", "/api/sign-in/link", "", `{"code":"`+code+`"}`, true)
	if resp.StatusCode != 204 || len(resp.Cookies()) != 1 {
		t.Fatalf("sign-in with the link: %d", resp.StatusCode)
	}
	if code, _ := f.as(resp.Cookies()[0], "GET", "/api/state"); code != 200 {
		t.Fatalf("the browser of the link: %d", code)
	}
}

// Given sessions in the file of the broker. When the broker starts again.
// Then the browsers are signed in. The file has no value that signs in, preserves
// key_sum from an older version (for rollback), extends 90 days on use, and ends
// after 90 idle days.
func TestSessionsStayOverAStartOfTheBroker(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings", "sessions.json")
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	// Seed an older v0.1.0 sessions.json with key_sum to verify preservation.
	oldTok := "old-session-token-from-v010"
	oldState := sessionsState{
		KeySum: "old-key-sum-preserved-for-rollback",
		Sessions: []pageSession{{
			ID: "old1", Sum: tokenSum(oldTok), Browser: "Chrome on macOS",
			SignedIn: now, LastUse: now, Ends: now.Add(30 * 24 * time.Hour),
		}},
	}
	must(t, os.MkdirAll(filepath.Dir(file), 0o700))
	b, _ := json.Marshal(oldState)
	must(t, os.WriteFile(file, b, 0o600))

	first := &PageSessions{File: file, Now: clock}
	if !first.Use(oldTok) {
		t.Fatal("upgraded session from v0.1.0 was dropped")
	}
	token := first.New("Chrome on macOS", adminSession)
	raw, err := os.ReadFile(file)
	must(t, err)
	if strings.Contains(string(raw), token) || strings.Contains(string(raw), oldTok) {
		t.Fatalf("the file has a session token: %s", raw)
	}
	if !strings.Contains(string(raw), `"key_sum":"old-key-sum-preserved-for-rollback"`) {
		t.Fatalf("key_sum was not preserved for rollback: %s", raw)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode of the file: %v", fi.Mode())
	}
	next := &PageSessions{File: file, Now: clock}
	if !next.Use(token) || next.Use(token+"x") || next.Use("") {
		t.Fatal("the next broker does not know the session, or knows a wrong one")
	}
	// BDD 5: come back after 42 days -> still signed in, end time slides to +90d,
	// cookie refreshes (at most once per day).
	now = now.Add(42 * 24 * time.Hour)
	ok, refresh := next.UseRefresh(token, adminSession)
	if !ok || !refresh {
		t.Fatalf("after 42 days: ok=%v refresh=%v, want true/true", ok, refresh)
	}
	// Immediate second use on same day does not refresh cookie again.
	now = now.Add(time.Hour)
	ok, refresh = next.UseRefresh(token, adminSession)
	if !ok || refresh {
		t.Fatalf("1h later: ok=%v refresh=%v, want true/false", ok, refresh)
	}
	if l := (&PageSessions{File: file, Now: clock}).List(token); len(l) != 2 {
		t.Fatalf("expected 2 sessions after 42d slide: %+v", l)
	}
	// Another 89 days after last use -> still valid! (42 + 89 = 131 days total > 90)
	now = now.Add(89 * 24 * time.Hour)
	if !next.Use(token) {
		t.Fatal("session expired before 90 idle days after last use")
	}
	// BDD 5: 91 idle days after last use -> expired and removed from list.
	now = now.Add(91 * 24 * time.Hour)
	if next.Use(token) || len(next.List("")) != 0 {
		t.Fatal("a session is good after 91 idle days")
	}
	// A file that cannot be read signs each browser out, and does not stop the broker.
	must(t, os.WriteFile(file, []byte("{broken"), 0o600))
	bad := &PageSessions{File: file, Now: clock}
	if bad.Use(token) {
		t.Fatal("a session from a damaged file")
	}
	if tok := bad.New("Firefox on Linux", adminSession); !bad.Use(tok) {
		t.Fatal("no new session after a damaged file")
	}
}

// One more sign-in than the limit ends the session with the oldest last use.
func TestSessionLimit(t *testing.T) {
	now := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	p := &PageSessions{Now: func() time.Time { return now }}
	var tokens []string
	for range sessionMax {
		tokens = append(tokens, p.New("A browser", adminSession))
		now = now.Add(time.Minute)
	}
	p.Use(tokens[0]) // the first browser is in use
	now = now.Add(time.Minute)
	extra := p.New("A browser", adminSession)
	if len(p.List("")) != sessionMax || !p.Use(extra) || !p.Use(tokens[0]) || p.Use(tokens[1]) {
		t.Fatalf("%d sessions; the oldest last use must go", len(p.List("")))
	}
}

func TestBrowserName(t *testing.T) {
	for ua, want := range map[string]string{
		uaChromeMac:    "Chrome on macOS",
		uaSafariIPhone: "Safari on iPhone",
		"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0":                                                        "Firefox on Linux",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0": "Edge on Windows",
		"curl/8.5.0":                        "curl",
		"":                                  "A browser",
		"<script>alert(1)</script> Windows": "A browser on Windows",
	} {
		if got := browserName(ua); got != want {
			t.Errorf("browserName(%q) = %q, want %q", ua, got, want)
		}
	}
}

func TestPageShowsRunsAndSandboxes(t *testing.T) {
	f := newPageFix(t)
	f.a.Version = "abc1234"
	if _, body := f.do("GET", "/api/state", pageKey, "", false); !strings.Contains(body, `"version":"abc1234"`) {
		t.Fatalf("no build version in the state: %.200s", body)
	}
	r, err := f.svc.StartRun(context.Background(), req(staleDir))
	must(t, err)
	st := f.a.State()
	if len(st.Sandboxes) != 1 || st.Sandboxes[0].State != "starting" || st.Sandboxes[0].CanDelete || st.Sandboxes[0].Runs[0].CanStop {
		t.Fatalf("starting: %+v", st.Sandboxes)
	}
	if _, ok := f.svc.TakeRun(r.ID); !ok {
		t.Fatal("take")
	}
	if s := f.a.State().Sandboxes[0]; s.State != "running" || !s.Runs[0].CanStop || s.Runs[0].Program != "claude" || s.Old {
		t.Fatalf("running: %+v", s)
	}
	f.svc.EndRun(r.ID)
	if s := f.a.State().Sandboxes[0]; s.State != "idle" || !s.CanDelete || len(s.Runs) != 0 || s.Last == nil {
		t.Fatalf("idle: %+v", s)
	}
	f.m.cfg.Image = "img:2"
	if !f.a.State().Sandboxes[0].Old {
		t.Fatal("the sandbox has an old image")
	}
}

// A sandbox create holds the key for minutes. The page must still answer.
func TestPageDoesNotWaitForASandbox(t *testing.T) {
	f := newPageFix(t)
	r, err := f.svc.StartRun(context.Background(), req(staleDir))
	must(t, err)
	f.svc.EndRun(r.ID)
	f.a.State()
	ks := f.m.keyState(testKey.ID())
	ks.mu.Lock()
	defer ks.mu.Unlock()
	done := make(chan AdminState, 1)
	go func() { done <- f.a.State() }()
	select {
	case st := <-done:
		if len(st.Sandboxes) != 1 || st.Sandboxes[0].State != "busy" || st.Sandboxes[0].CanDelete {
			t.Fatalf("%+v", st.Sandboxes)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the page waits for the sandbox")
	}
	if code, _ := f.post("/api/sandboxes/" + testKey.ID() + "/delete"); code != 409 {
		t.Fatalf("delete of a busy key: %d", code)
	}
}

func TestPageDeletesOnlyAnIdleSandbox(t *testing.T) {
	f := newPageFix(t)
	ctx := context.Background()
	path := "/api/sandboxes/" + testKey.ID() + "/delete"
	r, err := f.svc.StartRun(ctx, req(staleDir, "/work/ws/a/c/workdir"))
	must(t, err)
	if code, b := f.post(path); code != 409 || len(f.fs.deletes) != 0 {
		t.Fatalf("delete during a run: %d %s, deletes %v", code, b, f.fs.deletes)
	}
	f.svc.EndRun(r.ID)
	home := f.m.cfg.HomeRoot + "/" + testKey.ID()
	if code, b := f.post(path); code != 204 {
		t.Fatalf("delete: %d %s", code, b)
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatalf("the home must stay: %v", err)
	}
	if st := f.a.State(); len(st.Sandboxes) != 0 {
		t.Fatalf("still on the page: %+v", st.Sandboxes)
	}
	if code, _ := f.post(path); code != 404 {
		t.Fatalf("second delete: %d", code)
	}
	// GC must not pause the deleted sandbox.
	must(t, newGC(f.m, &fakeStatus{status: "in_progress"}).Tick(ctx, time.Now().Add(time.Hour)))
	if len(f.fs.pauses) != 0 {
		t.Fatalf("pauses %v", f.fs.pauses)
	}
	// The next run needs fewer folders, but the new sandbox has them all.
	r, err = f.svc.StartRun(ctx, req(staleDir))
	must(t, err)
	if r.SandboxID != "sb-2" || len(f.fs.resumes) != 0 || !reflect.DeepEqual(f.fs.deletes, []string{"sb-1"}) {
		t.Fatalf("run in %s, resumes %v, deletes %v", r.SandboxID, f.fs.resumes, f.fs.deletes)
	}
	if a, b := volumeMounts(f.fs.creates[0]), volumeMounts(f.fs.creates[1]); !reflect.DeepEqual(a, b) {
		t.Fatalf("mounts changed: %v, want %v", b, a)
	}
}

func TestPageKeepsTheSandboxWhenTheDeleteFails(t *testing.T) {
	f := newPageFix(t)
	r, err := f.svc.StartRun(context.Background(), req(staleDir))
	must(t, err)
	f.svc.EndRun(r.ID)
	f.fs.deleteErr = errors.New("server is down")
	if code, b := f.post("/api/sandboxes/" + testKey.ID() + "/delete"); code != 500 || !strings.Contains(b, "server is down") {
		t.Fatalf("%d %s", code, b)
	}
	if len(f.a.State().Sandboxes) != 1 {
		t.Fatal("the sandbox left the page")
	}
}

type failRuns struct {
	RunService
	err error
}

func (f *failRuns) StartRun(ctx context.Context, r wire.RunRequest) (Run, error) {
	if f.err != nil {
		return Run{}, f.err
	}
	return f.RunService.StartRun(ctx, r)
}

// DEMO-7: a review did not start and nobody saw it.
func TestPageShowsARunThatDidNotStart(t *testing.T) {
	f := newPageFix(t)
	fr := &failRuns{f.m, errors.New("create sandbox: HTTP 500")}
	svc := f.a.Watch(fr)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = svc.StartRun(gone, req(staleDir)) // Multica cancelled the run
	if n := len(f.a.State().Faults); n != 0 {
		t.Fatalf("%d faults for a cancelled run", n)
	}
	_, _ = svc.StartRun(context.Background(), req(staleDir))
	_, _ = svc.StartRun(context.Background(), req(staleDir))
	st := f.a.State()
	if len(st.Faults) != 2 || !strings.Contains(st.Faults[0].Text, "HTTP 500") || len(st.Sandboxes) != 0 {
		t.Fatalf("%+v %+v", st.Faults, st.Sandboxes)
	}
	if code, _ := f.post("/api/faults/" + st.Faults[0].ID + "/hide"); code != 204 || len(f.a.State().Faults) != 1 {
		t.Fatalf("hide: %d", code)
	}
	fr.err = nil
	_, err := svc.StartRun(context.Background(), req(staleDir))
	must(t, err)
	if n := len(f.a.State().Faults); n != 0 {
		t.Fatalf("a good start must remove the fault, %d left", n)
	}
}

func TestPageDropsARunThatNoShimStreamed(t *testing.T) {
	f := newPageFix(t)
	r, err := f.svc.StartRun(context.Background(), req(staleDir))
	must(t, err)
	f.m.EndRun(r.ID) // as the take timeout does
	f.a.mu.Lock()
	f.a.runs[r.ID].ready = time.Now().Add(-f.m.cfg.TakeTimeout - time.Minute)
	f.a.mu.Unlock()
	if s := f.a.State().Sandboxes; len(s) != 1 || len(s[0].Runs) != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestStopRun(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 8)}
	execd := fakeExecd(t, seen, func(c *ws.Conn) {
		_, b, err := c.ReadMessage()
		if err != nil {
			return
		}
		seen.add(string(b))
		_ = c.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":143}`))
	})
	fr := &fakeRuns{run: Run{ID: "r1", Endpoint: Endpoint{Addr: strings.TrimPrefix(execd.URL, "http://") + "/proxy/44772"}}, ended: make(chan string, 1)}
	s := NewServer(fr, testToken)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	if s.StopRun("r1") {
		t.Fatal("a run with no stream cannot stop")
	}
	d := ws.Dialer{Subprotocols: []string{wire.Subprotocol}}
	c, _, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/runs/r1/stream", http.Header{"X-Gc-Token": {testToken}})
	must(t, err)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, b, err := c.ReadMessage(); err != nil || !strings.Contains(string(b), "connected") {
		t.Fatalf("first frame %s: %v", b, err)
	}
	if !s.StopRun("r1") {
		t.Fatal("StopRun")
	}
	_, b, err := c.ReadMessage()
	var fm wire.TextFrame
	if err != nil || json.Unmarshal(b, &fm) != nil || fm.Type != "error" || fm.Code != "OWNER_STOPPED" {
		t.Fatalf("frame %s: %v", b, err)
	}
	c.Close() // the shim leaves
	select {
	case got := <-seen.gotFrame:
		if !strings.Contains(got, "SIGTERM") {
			t.Fatalf("execd got %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the program got no SIGTERM")
	}
	select {
	case <-fr.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not end")
	}
}

func TestPageJobs(t *testing.T) {
	s, be, _, grant := jobFixture(t)
	s.TestAccounts = &TestAccounts{Tokens: map[string]string{"cloudflare": "cf-secret"}}
	f := newPageFix(t)
	f.a.Jobs, f.a.Pool = s, s.Pool
	sp := JobSpec{Repo: "own/rep", Base: strings.Repeat("a", 40), Cmd: "swift test"}
	var ids []string
	for _, is := range []string{"i1", "i2", "i3"} {
		j, err := s.Submit(s.Grant(grant(is)), sp, nil)
		must(t, err)
		ids = append(ids, j.ID)
	}
	waitStarted(t, be)
	waitStarted(t, be)
	st := f.a.State()
	if len(st.Macs) != 2 || len(st.Macs[0].Jobs) != 1 || len(st.Macs[1].Jobs) != 1 || st.Macs[0].Places != 1 || !st.Macs[0].Busy || len(st.Queue) != 1 || st.Queue[0].ID != ids[2] {
		t.Fatalf("macs %+v queue %+v", st.Macs, st.Queue)
	}
	for _, id := range ids[1:] { // one runs, one waits
		if code, b := f.post("/api/jobs/" + id + "/cancel"); code != 204 {
			t.Fatalf("cancel: %d %s", code, b)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for st = f.a.State(); len(st.LastJobs) != 2 && time.Now().Before(deadline); st = f.a.State() {
		time.Sleep(10 * time.Millisecond)
	}
	if len(st.LastJobs) != 2 || st.LastJobs[0].State != JobCancelled || len(st.Queue) != 0 {
		t.Fatalf("last %+v", st.LastJobs)
	}
	if code, _ := f.post("/api/jobs/" + ids[1] + "/cancel"); code != 404 {
		t.Fatalf("second cancel: %d", code)
	}
	_, body := f.do("GET", "/api/state", pageKey, "", false)
	if !strings.Contains(body, `"test_accounts":["cloudflare"]`) || strings.Contains(body, "cf-secret") || strings.Contains(body, "ghtok") {
		t.Fatalf("test accounts or a token in the state: %s", body)
	}
	be.ch(ids[0]) <- 0
}

func TestPageCleanUpRunsOnce(t *testing.T) {
	f := newPageFix(t)
	free, n := make(chan struct{}), make(chan struct{}, 4)
	f.a.CleanUp = func(context.Context) error { n <- struct{}{}; <-free; return nil }
	if code, _ := f.post("/api/clean-up"); code != 204 {
		t.Fatal(code)
	}
	<-n
	if code, _ := f.post("/api/clean-up"); code != 409 || !f.a.State().CleanUp {
		t.Fatalf("second clean-up: %d", code)
	}
	close(free)
}

func TestNamesInTheLog(t *testing.T) {
	const issue = "01a00000-0000-7000-8000-000000000001"
	k := key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: issue}
	pl := newFakePlatform(key.PlatformMultica, allPlatformCaps(key.KindIssue))
	pl.labels[issue] = Label{Platform: key.PlatformMultica, Issue: "DEMO-7", Agent: "Mia", Kind: "issue", IssueID: issue}
	m, _ := newTestManager(t, &fakeSandboxes{})
	ring := &LogRing{}
	a := &Admin{M: m, Platforms: NewPlatforms(pl), Log: ring}
	a.Watch(m).(*watch).begin(k, "claude")
	l := log.New(ring, "", log.LstdFlags)
	l.Printf("gc: key %s: x", k.ID())
	l.Printf("audio: voice for issue %s: 3 bytes", issue)
	l.Printf("tart gc: stopped idle VM gc-%s", key.BuildVM().ID())
	got := a.State().Log
	if len(got) != 3 || got[0].Text != "tart gc: stopped idle VM the build VM" {
		t.Fatalf("%+v", got)
	}
	got = got[1:]
	if got[1].Text != "gc: DEMO-7 (Mia): x" || got[0].Text != "audio: voice for DEMO-7: 3 bytes" {
		t.Fatalf("%+v", got)
	}
}

// The page also works before the first run: the broker knows no key then.
func TestTheLogBeforeTheFirstRun(t *testing.T) {
	ring := &LogRing{}
	a := &Admin{Log: ring}
	log.New(ring, "", log.LstdFlags).Printf("tart gc: deleted VM gc-%s", key.BuildVM().ID())
	if got := a.logView(); len(got) != 1 || got[0].Text != "tart gc: deleted VM the build VM" {
		t.Fatalf("%+v", got)
	}
}

func TestLogRingLimits(t *testing.T) {
	r := &LogRing{}
	for range logRingLines + 50 {
		_, _ = r.Write([]byte("2026/12/08 06:16:43 " + strings.Repeat("é", logLineMax) + "\n"))
	}
	got := r.Last(1000)
	if len(got) != logRingLines || !strings.HasPrefix(got[0].Text, "é") || len(got[0].Text) > logLineMax+3 {
		t.Fatalf("%d lines, %d bytes", len(got), len(got[0].Text))
	}
}

// The page shows the Claude token and the agy login, which the broker does
// not refresh, from the file time only. It never shows a token.
func TestPageShowsTheOwnerLogins(t *testing.T) {
	f := newPageFix(t)
	dir := t.TempDir()
	f.m.cfg.SecretsDir = dir
	f.m.Store = NewSecrets(&secretstore.Memory{}, dir, "", nil)
	now := time.Now().UTC()
	write := func(name, data string, age time.Duration) {
		p := dir + "/" + name
		must(t, os.WriteFile(p, []byte(data), 0o600))
		must(t, os.Chtimes(p, now.Add(-age), now.Add(-age)))
	}
	find := func(prog string) LoginView {
		for _, l := range f.a.State().Logins {
			if l.Program == prog {
				return l
			}
		}
		t.Fatalf("no row for %s", prog)
		return LoginView{}
	}
	day := 24 * time.Hour

	if c, a := find("claude"), find("agy"); c.State != "missing" || a.State != "missing" {
		t.Fatalf("no files: claude %+v, agy %+v", c, a)
	}
	write("claude_oauth_token", "sk-ant-oat01-secret-value\n", 100*day)
	write("agy_auth.json", `{"token":{"access_token":"secret-access","refresh_token":"secret-refresh"}}`, 5*day)
	c, a := find("claude"), find("agy")
	if c.State != "ok" || c.Kind != "token" || c.Since == nil || c.Ends == nil || c.Help != "2.2" {
		t.Fatalf("claude: %+v", c)
	}
	if got := c.Ends.Sub(*c.Since); got != claudeTokenLife {
		t.Fatalf("claude ends after %v", got)
	}
	if a.State != "ok" || a.Kind != "agent" || a.Since == nil || a.Help != "9.1" {
		t.Fatalf("agy: %+v", a)
	}
	b, _ := json.Marshal(f.a.State())
	if strings.Contains(string(b), "secret") {
		t.Fatalf("the state has a token: %s", b)
	}
	if progs := func() (p []string) {
		for _, l := range f.a.State().Logins {
			p = append(p, l.Program)
		}
		return
	}(); !reflect.DeepEqual(progs, []string{"agy", "claude"}) {
		t.Fatalf("order: %v", progs)
	}

	write("claude_oauth_token", "sk-ant-oat01-x\n", 340*day)
	if c := find("claude"); c.State != "ending" {
		t.Fatalf("claude after 340 days: %+v", c)
	}
	write("claude_oauth_token", "sk-ant-oat01-y\n", 400*day)
	if c := find("claude"); c.State != "ended" {
		t.Fatalf("claude after 400 days: %+v", c)
	}
	// An empty file is no new token: the secret store keeps what it has.
	write("claude_oauth_token", "\n", 0)
	if c := find("claude"); c.State != "ended" {
		t.Fatalf("empty claude token file: %+v", c)
	}
	write("agy_auth.json", `{"token":{"access_token":"secret-access"}}`, 0)
	if a := find("agy"); a.State != "missing" || a.Error == "" || strings.Contains(a.Error, "secret") {
		t.Fatalf("agy with no refresh token: %+v", a)
	}
	write("agy_auth.json", `not json`, 0)
	if a := find("agy"); a.State != "missing" || a.Error == "" {
		t.Fatalf("agy with bad JSON: %+v", a)
	}
}

// A task of the task service has no name in Multica: its label has the ID. A
// task of Multica does not.
func TestLabelOfATaskOfTheTaskService(t *testing.T) {
	var p *Platforms
	k := key.Local("claude", "3f9a1c22")
	if got, want := p.Label(k), (Label{Platform: key.PlatformLocal, Kind: "task", Task: "3f9a1c22"}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	k.Platform, k.Scope = key.PlatformMultica, "ws1"
	if got := p.Label(k); got.Task != "" {
		t.Errorf("a task of Multica: %+v", got)
	}
}
