package broker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLinkCodeWorksOneTime(t *testing.T) {
	l := &LinkCodes{}
	code := l.New()
	if len(code) != 43 || strings.ContainsAny(code, "+/=") { // 32 bytes, base64 URL, no padding
		t.Fatalf("code of %d characters", len(code))
	}
	if l.Use("") || l.Use(code+"x") {
		t.Fatal("a bad code is accepted")
	}
	if !l.Use(code) {
		t.Fatal("a new code is refused")
	}
	if l.Use(code) {
		t.Fatal("the code works two times")
	}
}

func TestLinkCodeEndsAfter30Minutes(t *testing.T) {
	now := time.Unix(1000000, 0)
	l := &LinkCodes{Now: func() time.Time { return now }}
	young, old := l.New(), l.New()
	now = now.Add(29 * time.Minute)
	if !l.Use(young) {
		t.Fatal("refused after 29 minutes")
	}
	now = now.Add(time.Minute + time.Second)
	if l.Use(old) {
		t.Fatal("accepted after 30 minutes and 1 second")
	}
}

func TestQRLinkCodeEndsAfter5Minutes(t *testing.T) {
	now := time.Unix(1000000, 0)
	l := &LinkCodes{Now: func() time.Time { return now }}
	young := l.NewWith(qrLinkLife, "scan", "Chrome on macOS")
	old := l.NewWith(qrLinkLife, "scan", "Chrome on macOS")
	now = now.Add(4 * time.Minute)
	method, from, ok := l.UseMeta(young)
	if !ok || method != "scan" || from != "Chrome on macOS" {
		t.Fatalf("refused after 4 minutes: %q %q %v", method, from, ok)
	}
	now = now.Add(time.Minute + time.Second)
	if l.Use(old) {
		t.Fatal("QR code accepted after 5 minutes and 1 second")
	}
}

func TestLinkKeepsMaxCodes(t *testing.T) {
	l := &LinkCodes{}
	var codes []string
	for range linkMax + 1 {
		codes = append(codes, l.New())
	}
	if l.Use(codes[0]) {
		t.Error("the oldest code beyond linkMax is accepted")
	}
	for i, c := range codes[1:] {
		if !l.Use(c) {
			t.Errorf("code %d is refused", i+2)
		}
	}
}

// newLink asks for a link via the local channel and gives the code of it.
func newLink(t *testing.T, f *pageFix) string {
	t.Helper()
	resp, body := f.localDo("POST", "/api/link", "", true)
	var out struct {
		URL string `json:"url"`
	}
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &out) != nil {
		t.Fatalf("POST /api/link: %d %s", resp.StatusCode, body)
	}
	code, ok := strings.CutPrefix(out.URL, "http://page.test/#link=")
	if !ok || code == "" {
		t.Fatalf("url %q", out.URL)
	}
	return code
}

func linkSignIn(f *pageFix, code string) (*http.Response, string) {
	f.t.Helper()
	return f.do("POST", "/api/sign-in/link", "", `{"code":"`+code+`"}`, true)
}

func TestLinkSignIn(t *testing.T) {
	f := newPageFix(t)
	f.a.PageURL = "http://page.test"
	if resp, _ := f.do("POST", "/api/link", "", "{}", true); resp.StatusCode != 401 {
		t.Fatalf("link without sign-in: %d", resp.StatusCode)
	}
	code := newLink(t, f)
	resp, _ := linkSignIn(f, code)
	if resp.StatusCode != 204 || len(resp.Cookies()) != 1 {
		t.Fatalf("sign-in with the link: %d", resp.StatusCode)
	}
	rq, _ := http.NewRequest("GET", f.url+"/api/state", nil)
	rq.AddCookie(resp.Cookies()[0])
	state, err := http.DefaultClient.Do(rq)
	must(t, err)
	state.Body.Close()
	if state.StatusCode != 200 {
		t.Fatalf("state with the cookie: %d", state.StatusCode)
	}
	resp, body := linkSignIn(f, code)
	if resp.StatusCode != 401 || len(resp.Cookies()) != 0 ||
		!strings.Contains(body, `"error":"This link was used, or it is too old."`) {
		t.Fatalf("the same code again: %d %s", resp.StatusCode, body)
	}
}

// With --admin-open, there is nothing to sign in to: the answer is the address
// of the page, with no code.
func TestLinkWithAdminOpen(t *testing.T) {
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{M: m, PageURL: "http://page.test"}
	a.Watch(m)
	api := NewAdminAPI(a, true)
	srv := httptest.NewServer(api.LocalHandler())
	t.Cleanup(srv.Close)
	rq, _ := http.NewRequest("POST", srv.URL+"/api/link", strings.NewReader("{}"))
	rq.Header.Set("X-Broker-Page", "1")
	resp, err := http.DefaultClient.Do(rq)
	must(t, err)
	defer resp.Body.Close()
	var out struct {
		URL string `json:"url"`
	}
	must(t, json.NewDecoder(resp.Body).Decode(&out))
	if resp.StatusCode != 200 || out.URL != "http://page.test/" {
		t.Fatalf("%d %+v", resp.StatusCode, out)
	}
}
