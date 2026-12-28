package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

type webFix struct {
	t    *testing.T
	jobs *JobService
	s    *WebFetchService
	url  string // the sandbox API
	site *httptest.Server
	mu   sync.Mutex
	seen []*http.Request // requests that the site got
}

// newWebFix makes a broker with the web fetch on and one web site. The site
// is on 127.0.0.1, so the test allows that one address; each other address
// has the rule of production.
func newWebFix(t *testing.T, site http.Handler) *webFix {
	f := &webFix{t: t, jobs: &JobService{}}
	f.site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.Clone(context.Background()))
		f.mu.Unlock()
		site.ServeHTTP(w, r)
	}))
	t.Cleanup(f.site.Close)
	local := netip.MustParseAddr("127.0.0.1")
	f.s = &WebFetchService{Jobs: f.jobs, Agents: []string{"all"}, anyPort: true,
		allowIP: func(ip netip.Addr) error {
			if ip == local {
				return nil
			}
			return publicAddr(ip)
		},
		lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			switch host {
			case "public.test":
				return []netip.Addr{local}, nil
			case "rebind.test": // a public name that points to a private address
				return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
			case "mixed.test":
				return []netip.Addr{local, netip.MustParseAddr("192.168.1.9")}, nil
			}
			return nil, fmt.Errorf("no such host %s", host)
		}}
	srv := httptest.NewServer(SandboxAPI(f.jobs, nil, nil, f.s))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *webFix) token(agent, issue string) string {
	return f.jobs.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: agent, Kind: key.KindIssue, TaskID: issue}})
}

// siteURL is the URL of path on the site, with the name host in place of 127.0.0.1.
func (f *webFix) siteURL(host, path string) string {
	return "http://" + host + ":" + f.site.URL[strings.LastIndex(f.site.URL, ":")+1:] + path
}

// post sends rq to the broker and returns the status, the answer, and the error text.
func (f *webFix) post(tok string, rq any) (int, WebFetchResponse, string) {
	f.t.Helper()
	b, _ := json.Marshal(rq)
	hrq, _ := http.NewRequest("POST", f.url+"/v1/webfetch", bytes.NewReader(b))
	hrq.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(hrq)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out WebFetchResponse
	var e struct{ Error string }
	_ = json.Unmarshal(raw, &out)
	_ = json.Unmarshal(raw, &e)
	return resp.StatusCode, out, e.Error
}

func (f *webFix) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.seen)
}

const samplePage = `<!doctype html><html><head><title>Error-Message  Guidelines</title>
<style>body{color:red}</style><script>var secret = "tracker";</script></head>
<body><nav><a href="/x">Home</a></nav><h1>Guidelines</h1>
<p>Say what went &amp; wrong.<br>Use plain   words.</p>
<!-- a comment --><noscript>enable js</noscript><svg><text>icon</text></svg>
<ul><li>First</li><li>Second</li></ul><div data-x="a>b">5 &lt; 6</div></body></html>`

func TestWebFetchHTMLToCleanText(t *testing.T) {
	f := newWebFix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, samplePage)
	}))
	st, out, e := f.post(f.token("mia", "i1"), WebFetchRequest{URL: f.siteURL("public.test", "/articles/a?utm=1#part")})
	if st != 200 {
		t.Fatalf("status %d: %s", st, e)
	}
	if out.Status != 200 || out.Title != "Error-Message Guidelines" || out.ContentType != "text/html; charset=utf-8" {
		t.Fatalf("answer: %+v", out)
	}
	for _, bad := range []string{"Home", "tracker", "color:red", "enable js", "icon", "a comment", "<", "data-x"} {
		if bad != "<" && strings.Contains(out.Text, bad) {
			t.Errorf("text has %q:\n%s", bad, out.Text)
		}
	}
	want := "# Guidelines\n\nSay what went & wrong.\nUse plain words.\n\n- First\n- Second\n5 < 6"
	if out.Text != want {
		t.Errorf("text:\n%q\nwant:\n%q", out.Text, want)
	}
	if out.Remaining != WebFetchLimit-1 || out.Truncated {
		t.Errorf("remaining %d, truncated %t", out.Remaining, out.Truncated)
	}
	if strings.Contains(out.URL, "#") || !strings.HasSuffix(out.FinalURL, "/articles/a?utm=1") {
		t.Errorf("urls: %q %q", out.URL, out.FinalURL)
	}
}

func TestWebFetchSendsNoSecret(t *testing.T) {
	f := newWebFix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "1"})
		if r.URL.Path == "/a" {
			http.Redirect(w, r, "/b", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	tok := f.token("mia", "i1")
	if st, _, e := f.post(tok, WebFetchRequest{URL: f.siteURL("public.test", "/a")}); st != 200 {
		t.Fatalf("status %d: %s", st, e)
	}
	if f.calls() != 2 {
		t.Fatalf("site calls: %d", f.calls())
	}
	for _, r := range f.seen {
		if r.Method != "GET" {
			t.Errorf("method %s", r.Method)
		}
		for h := range r.Header {
			switch h {
			case "User-Agent", "Accept", "Accept-Language", "Accept-Encoding", "Referer":
			default:
				t.Errorf("the site got the header %s: %q", h, r.Header[h])
			}
		}
		if strings.Contains(fmt.Sprint(r.Header), tok) {
			t.Error("the site got the job token")
		}
	}
}

func TestWebFetchRawAndJSON(t *testing.T) {
	f := newWebFix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/t.json" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"a": "<b>1</b>",  "n": 2}`)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<p>hi</p>")
	}))
	tok := f.token("mia", "i1")
	if _, out, _ := f.post(tok, WebFetchRequest{URL: f.siteURL("public.test", "/t.json")}); out.Text != `{"a": "<b>1</b>",  "n": 2}` {
		t.Errorf("JSON is not as it was: %q", out.Text)
	}
	if _, out, _ := f.post(tok, WebFetchRequest{URL: f.siteURL("public.test", "/p"), Raw: true}); out.Text != "<p>hi</p>" || out.Title != "" {
		t.Errorf("raw HTML: %+v", out)
	}
}

func TestWebFetchUpstreamErrorStatusIsInTheAnswer(t *testing.T) {
	f := newWebFix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(404)
		_, _ = io.WriteString(w, "<h1>Not here</h1>")
	}))
	st, out, _ := f.post(f.token("mia", "i1"), WebFetchRequest{URL: f.siteURL("public.test", "/x")})
	if st != 200 || out.Status != 404 || out.Text != "# Not here" {
		t.Errorf("status %d, answer %+v", st, out)
	}
}

func TestWebFetchRefusesAddressesThatAreNotPublic(t *testing.T) {
	f := newWebFix(t, http.NotFoundHandler())
	tok := f.token("mia", "i1")
	for _, u := range []string{
		"http://127.0.0.2:8080/", "http://localhost.invalid.test/", // the second: no such host
		"http://[::1]/", "http://10.1.2.3/", "http://172.16.0.1/", "http://172.31.255.1/",
		"http://192.168.215.1:18080/", "http://169.254.169.254/latest/meta-data/", "http://[fe80::1]/",
		"http://100.64.0.1/", "http://100.127.3.4/", "http://[fd00::1]/", "http://[fc00::1]/",
		"http://[::ffff:127.0.0.1]/", "http://[::ffff:10.0.0.1]/", "http://0.0.0.0/", "http://[::]/",
		"http://224.0.0.1/", "http://255.255.255.255/", "http://[64:ff9b::7f00:1]/", "http://[2002:7f00:1::]/",
		"http://rebind.test/", "http://mixed.test/",
	} {
		st, _, e := f.post(tok, WebFetchRequest{URL: u})
		if strings.Contains(u, "invalid.test") {
			if st != 502 {
				t.Errorf("%s: status %d (%s), want 502", u, st, e)
			}
			continue
		}
		if st != 400 || !strings.Contains(e, "not allowed") {
			t.Errorf("%s: status %d (%s), want 400 not allowed", u, st, e)
		}
	}
	if f.calls() != 0 {
		t.Errorf("the site got %d calls", f.calls())
	}
}

func TestPublicAddr(t *testing.T) {
	for _, ok := range []string{"8.8.8.8", "1.1.1.1", "172.15.0.1", "172.32.0.1", "100.63.255.255", "100.128.0.1", "2606:4700::1111", "::ffff:8.8.8.8"} {
		if err := publicAddr(netip.MustParseAddr(ok)); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"127.0.0.1", "10.0.0.1", "192.168.0.1", "169.254.1.1", "100.100.100.100", "::1", "fd12::1", "fe80::1%eth0", "ff02::1", "198.18.0.1"} {
		if err := publicAddr(netip.MustParseAddr(bad)); err == nil {
			t.Errorf("%s is allowed", bad)
		}
	}
}

func TestWebFetchRefusesRedirectToPrivateAddress(t *testing.T) {
	for _, target := range []string{"http://10.0.0.5/admin", "http://127.0.0.2/", "http://rebind.test/", "file:///etc/passwd", "http://user:pw@public.test/"} {
		f := newWebFix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target, http.StatusFound)
		}))
		st, _, e := f.post(f.token("mia", "i1"), WebFetchRequest{URL: f.siteURL("public.test", "/go")})
		if st != 400 || !strings.Contains(e, "not allowed") {
			t.Errorf("redirect to %s: status %d (%s)", target, st, e)
		}
		if f.calls() != 1 {
			t.Errorf("redirect to %s: the site got %d calls", target, f.calls())
		}
	}
}

func TestWebFetchStopsAfterFiveRedirects(t *testing.T) {
	f := newWebFix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n int
		_, _ = fmt.Sscanf(r.URL.Path, "/%d", &n)
		if n < 5 || r.URL.Query().Get("more") != "" {
			http.Redirect(w, r, fmt.Sprintf("/%d?%s", n+1, r.URL.RawQuery), http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "end")
	}))
	tok := f.token("mia", "i1")
	if st, out, e := f.post(tok, WebFetchRequest{URL: f.siteURL("public.test", "/0")}); st != 200 || out.Text != "end" {
		t.Errorf("5 redirects: status %d (%s)", st, e)
	}
	if st, _, e := f.post(tok, WebFetchRequest{URL: f.siteURL("public.test", "/0?more=1")}); st != 400 || !strings.Contains(e, "redirects") {
		t.Errorf("6 redirects: status %d (%s)", st, e)
	}
}

func TestWebFetchRefusesBadURLs(t *testing.T) {
	f := newWebFix(t, http.NotFoundHandler())
	f.s.anyPort = false
	tok := f.token("mia", "i1")
	for _, u := range []string{"file:///etc/passwd", "gopher://public.test/", "ftp://public.test/", "public.test/a", "",
		"http://user:pw@public.test/", "http://user@public.test/", "http://public.test:22/", "http://public.test:8091/", "http:///nohost", "http://%zz/"} {
		if st, _, e := f.post(tok, WebFetchRequest{URL: u}); st != 400 {
			t.Errorf("%q: status %d (%s)", u, st, e)
		}
	}
	if st, _, _ := f.post(tok, map[string]any{"url": "http://public.test/", "method": "POST"}); st != 400 {
		t.Errorf("unknown field: status %d", st)
	}
	if st, _, _ := f.post(tok, WebFetchRequest{URL: "http://public.test/", MaxChars: -1}); st != 400 {
		t.Errorf("negative max_chars: status %d", st)
	}
	if f.calls() != 0 {
		t.Errorf("the site got %d calls", f.calls())
	}
}

func TestWebFetchRefusesBinary(t *testing.T) {
	ctype := ""
	f := newWebFix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header()["Content-Type"] = []string{ctype}
		if ctype == "" {
			w.Header()["Content-Type"] = nil
		}
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"))
	}))
	tok := f.token("mia", "i1")
	for _, c := range []string{"image/png", "video/mp4", "audio/mpeg", "application/octet-stream", "application/pdf", "application/zip", ""} {
		ctype = c
		if st, _, e := f.post(tok, WebFetchRequest{URL: f.siteURL("public.test", "/f")}); st != 415 {
			t.Errorf("%q: status %d (%s)", c, st, e)
		}
	}
}

func TestWebFetchTruncatesAtACharacter(t *testing.T) {
	f := newWebFix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if r.URL.Path == "/big" {
			_, _ = io.WriteString(w, strings.Repeat("a", webFetchMaxBody+100))
			return
		}
		_, _ = io.WriteString(w, "aé世界")
	}))
	tok := f.token("mia", "i1")
	for limit, want := range map[int]string{1: "a", 2: "a", 3: "aé", 4: "aé", 5: "aé", 6: "aé世", 9: "aé世界", 0: "aé世界"} {
		_, out, _ := f.post(tok, WebFetchRequest{URL: f.siteURL("public.test", "/s"), MaxChars: limit})
		if out.Text != want || !utf8.ValidString(out.Text) || out.Truncated != (want != "aé世界") {
			t.Errorf("max_chars %d: %q truncated %t, want %q", limit, out.Text, out.Truncated, want)
		}
	}
	_, out, _ := f.post(tok, WebFetchRequest{URL: f.siteURL("public.test", "/big"), MaxChars: 1 << 30})
	if len(out.Text) != webFetchMaxChars || !out.Truncated {
		t.Errorf("big page: %d bytes, truncated %t", len(out.Text), out.Truncated)
	}
}

func TestWebFetchLimitForEachIssue(t *testing.T) {
	defer func(n int) { WebFetchLimit = n }(WebFetchLimit)
	WebFetchLimit = 2
	f := newWebFix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") }))
	mia, codex, other := f.token("mia", "i1"), f.token("codex", "i1"), f.token("mia", "i2")
	u := WebFetchRequest{URL: f.siteURL("public.test", "/")}
	if st, out, _ := f.post(mia, u); st != 200 || out.Remaining != 1 {
		t.Fatalf("first: %d, remaining %d", st, out.Remaining)
	}
	if st, out, _ := f.post(codex, u); st != 200 || out.Remaining != 0 { // the same issue
		t.Fatalf("second: %d, remaining %d", st, out.Remaining)
	}
	if st, _, e := f.post(mia, u); st != 429 || !strings.Contains(e, "limit") {
		t.Fatalf("third: %d (%s)", st, e)
	}
	if st, out, _ := f.post(other, u); st != 200 || out.Remaining != 1 {
		t.Fatalf("other issue: %d, remaining %d", st, out.Remaining)
	}
	if f.calls() != 3 {
		t.Errorf("site calls: %d", f.calls())
	}
}

func TestWebFetchAuth(t *testing.T) {
	f := newWebFix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "ok") }))
	u := WebFetchRequest{URL: f.siteURL("public.test", "/")}
	for _, tok := range []string{"", "wrong"} {
		if st, _, _ := f.post(tok, u); st != 401 {
			t.Errorf("token %q: status %d", tok, st)
		}
	}
	f.s.Agents = []string{"mia"}
	if st, _, e := f.post(f.token("codex", "i1"), u); st != 403 || !strings.Contains(e, "GC_WEBFETCH_AGENTS") {
		t.Errorf("agent not in the list: %d (%s)", st, e)
	}
	if st, _, _ := f.post(f.token("mia", "i1"), u); st != 200 {
		t.Errorf("agent in the list: %d", st)
	}
	if f.calls() != 1 {
		t.Errorf("site calls: %d", f.calls())
	}
}

func TestWebFetchOffHasNoRoute(t *testing.T) {
	jobs := &JobService{}
	for _, s := range []*WebFetchService{nil, {Jobs: jobs}} {
		srv := httptest.NewServer(SandboxAPI(jobs, nil, nil, s))
		resp, err := http.Post(srv.URL+"/v1/webfetch", "application/json", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		srv.Close()
		if resp.StatusCode != 404 {
			t.Errorf("status %d, want 404", resp.StatusCode)
		}
	}
}

func TestHTMLToText(t *testing.T) {
	for in, want := range map[string]string{
		"plain":                               "plain",
		"a < b and c > d":                     "a < b and c > d",
		"<SCRIPT>x</SCRIPT>y<Style>z</style>": "y",
		"<script>never closed":                "",
		"<p>one</p><p>two</p>":                "one\n\ntwo",
		"<table><tr><td>a</td><td>b</td></tr><tr><td>c</td></tr></table>": "a\tb\nc",
		"x<!-- <p>no</p> -->y":                "xy",
		"<a href='x>y'>link</a>":              "link",
		"caf&eacute;&nbsp;&#x4e16;":           "café 世",
		"<h2>T</h2>text<br/>more":             "## T\n\ntext\nmore",
		"<p>broken <b":                        "broken",
		"one\ntwo\n  three":                   "one two three",
		"<pre>a\n  b\n</pre>after":            "a\nb\n\nafter",
		"<div><div>a</div></div><div>b</div>": "a\nb",
	} {
		if _, got := htmlToText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if title, _ := htmlToText("<title> A &amp;\n B </title><title>second</title>"); title != "A & B" {
		t.Errorf("title %q", title)
	}
}
