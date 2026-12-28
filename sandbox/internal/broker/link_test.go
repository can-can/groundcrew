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

func TestLinkKeepsFiveCodes(t *testing.T) {
	l := &LinkCodes{}
	var codes []string
	for range 6 {
		codes = append(codes, l.New())
	}
	if l.Use(codes[0]) {
		t.Error("the oldest of 6 codes is accepted")
	}
	for i, c := range codes[1:] {
		if !l.Use(c) {
			t.Errorf("code %d is refused", i+2)
		}
	}
}

// newLink asks for a link with the owner key and gives the code of it.
func newLink(t *testing.T, f *pageFix) string {
	t.Helper()
	status, body := f.post("/api/link")
	var out struct {
		URL string `json:"url"`
	}
	if status != 200 || json.Unmarshal([]byte(body), &out) != nil {
		t.Fatalf("POST /api/link: %d %s", status, body)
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
		t.Fatalf("link without the key: %d", resp.StatusCode)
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
		!strings.Contains(body, `"error":"This link was used, or it is more than 30 minutes old."`) {
		t.Fatalf("the same code again: %d %s", resp.StatusCode, body)
	}
}

// Another person on the network can lock the sign-in with the owner key. The link is then
// still a way in for the owner.
func TestLinkSignsInWhileTheKeyIsLocked(t *testing.T) {
	f := newPageFix(t)
	f.a.PageURL = "http://page.test"
	code := newLink(t, f)
	for range signInMaxFails {
		signInStatus(t, f.url, "wrong")
	}
	if got := signInStatus(t, f.url, pageKey); got != 429 {
		t.Fatalf("the owner key during the lock: %d, want 429", got)
	}
	if resp, _ := linkSignIn(f, code); resp.StatusCode != 204 {
		t.Fatalf("a good link during the lock: %d, want 204", resp.StatusCode)
	}
}

// With no key (--admin-open), there is nothing to sign in to: the answer is
// the address of the page, with no code.
func TestLinkWithAdminOpen(t *testing.T) {
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{M: m, PageURL: "http://page.test"}
	a.Watch(m)
	srv := httptest.NewServer(AdminHandler(a, ""))
	t.Cleanup(srv.Close)
	f := &pageFix{t: t, a: a, url: srv.URL}
	resp, body := f.do("POST", "/api/link", "", "{}", true)
	if resp.StatusCode != 200 || body != `{"url":"http://page.test/"}`+"\n" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
}
