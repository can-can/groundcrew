package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeBroker answers POST /v1/webfetch with status and answer, and keeps the
// last request.
type fakeBroker struct {
	status int
	answer any
	got    request
	auth   string
	calls  int
}

func newBroker(t *testing.T, status int, answer any) *fakeBroker {
	f := &fakeBroker{status: status, answer: answer}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls++
		if r.Method != "POST" || r.URL.Path != "/v1/webfetch" {
			t.Errorf("call: %s %s", r.Method, r.URL.Path)
		}
		f.auth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		f.got = request{}
		_ = json.Unmarshal(b, &f.got)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		if s, ok := f.answer.(string); ok {
			_, _ = io.WriteString(w, s)
			return
		}
		_ = json.NewEncoder(w).Encode(f.answer)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("GC_JOBS_URL", srv.URL+"/")
	t.Setenv("GC_JOBS_TOKEN", "tok-1")
	return f
}

func call(args ...string) (code int, stdout, stderr string) {
	var o, e bytes.Buffer
	code = run(args, &o, &e)
	return code, o.String(), e.String()
}

var page = response{URL: "https://a.test/x", FinalURL: "https://a.test/y", Status: 200,
	ContentType: "text/html", Title: "The Title", Text: "Line one\nLine two", Remaining: 59}

func TestFetchPrintsTextAndHeader(t *testing.T) {
	f := newBroker(t, 200, page)
	code, out, errs := call("https://a.test/x")
	if code != 0 || out != "Line one\nLine two\n" {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errs)
	}
	for _, want := range []string{"status: 200", "url: https://a.test/y", "title: The Title", "remaining: 59"} {
		if !strings.Contains(errs, want) {
			t.Errorf("stderr has no %q:\n%s", want, errs)
		}
	}
	if strings.Contains(errs, "truncated") {
		t.Errorf("stderr: %s", errs)
	}
	if f.auth != "Bearer tok-1" || f.got != (request{URL: "https://a.test/x"}) {
		t.Errorf("request: %q %+v", f.auth, f.got)
	}
}

func TestFlagsBeforeAndAfterTheURL(t *testing.T) {
	for _, args := range [][]string{
		{"--raw", "--max-chars", "100", "https://a.test/x"},
		{"https://a.test/x", "--raw", "--max-chars=100"},
		{"-raw", "https://a.test/x", "-max-chars", "100"},
	} {
		f := newBroker(t, 200, page)
		if code, _, errs := call(args...); code != 0 {
			t.Fatalf("%v: code %d: %s", args, code, errs)
		}
		if f.got != (request{URL: "https://a.test/x", Raw: true, MaxChars: 100}) {
			t.Errorf("%v: request %+v", args, f.got)
		}
	}
}

func TestOutWritesTheFile(t *testing.T) {
	newBroker(t, 200, page)
	file := filepath.Join(t.TempDir(), "page.txt")
	code, out, errs := call("--out", file, "https://a.test/x")
	b, _ := os.ReadFile(file)
	if code != 0 || out != "" || string(b) != "Line one\nLine two" || !strings.Contains(errs, "wrote: "+file) {
		t.Errorf("code %d, stdout %q, file %q, stderr %q", code, out, b, errs)
	}
	if code, _, _ := call("--out", filepath.Join(t.TempDir(), "no", "dir", "f"), "https://a.test/x"); code != 2 {
		t.Errorf("a file that cannot be written: code %d", code)
	}
}

func TestTruncatedIsInTheHeader(t *testing.T) {
	p := page
	p.Truncated = true
	newBroker(t, 200, p)
	if _, _, errs := call("https://a.test/x"); !strings.Contains(errs, "truncated: yes") {
		t.Errorf("stderr: %s", errs)
	}
}

func TestSiteErrorStatusGivesCode1WithTheText(t *testing.T) {
	p := page
	p.Status, p.Text = 404, "Not found"
	newBroker(t, 200, p)
	code, out, errs := call("https://a.test/x")
	if code != 1 || out != "Not found\n" || !strings.Contains(errs, "status 404") {
		t.Errorf("code %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestBrokerErrors(t *testing.T) {
	for status, want := range map[int]int{400: 1, 415: 1, 502: 1, 504: 1, 401: 3, 403: 3, 429: 3, 500: 3, 404: 3} {
		newBroker(t, status, map[string]string{"error": "the reason"})
		code, out, errs := call("https://a.test/x")
		if code != want || out != "" || errs != "web-fetch: the reason\n" {
			t.Errorf("HTTP %d: code %d (want %d), stdout %q, stderr %q", status, code, want, out, errs)
		}
	}
	newBroker(t, 502, "<html>bad gateway</html>")
	if code, _, errs := call("https://a.test/x"); code != 1 || !strings.Contains(errs, "HTTP 502") {
		t.Errorf("an error that is not JSON: code %d, stderr %q", code, errs)
	}
	newBroker(t, 200, "not json")
	if code, _, errs := call("https://a.test/x"); code != 3 || !strings.Contains(errs, "not JSON") {
		t.Errorf("an answer that is not JSON: code %d, stderr %q", code, errs)
	}
}

func TestUsageErrors(t *testing.T) {
	f := newBroker(t, 200, page)
	for _, args := range [][]string{
		{"--raw"}, {"https://a.test/x", "https://b.test/"}, {"--nope", "https://a.test/x"},
		{"--max-chars", "x", "https://a.test/x"}, {"--max-chars", "-5", "https://a.test/x"},
		{"a.test/x"}, {"file:///etc/passwd"}, {"--out"},
	} {
		if code, out, errs := call(args...); code != 2 || out != "" || !strings.HasPrefix(errs, "web-fetch: ") {
			t.Errorf("%v: code %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}
	if f.calls != 0 {
		t.Errorf("the broker got %d calls", f.calls)
	}
}

func TestHelpAndNoEnv(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"--help"}, {"-h"}} {
		if code, out, _ := call(args...); code != 0 || !strings.Contains(out, "web-fetch [--raw]") {
			t.Errorf("%v: code %d, stdout %q", args, code, out)
		}
	}
	t.Setenv("GC_JOBS_URL", "")
	t.Setenv("GC_JOBS_TOKEN", "")
	if code, _, errs := call("https://a.test/x"); code != 3 || !strings.Contains(errs, "GC_JOBS_URL") {
		t.Errorf("no env: code %d, stderr %q", code, errs)
	}
	t.Setenv("GC_JOBS_URL", "http://127.0.0.1:1")
	t.Setenv("GC_JOBS_TOKEN", "t")
	if code, _, errs := call("https://a.test/x"); code != 3 || !strings.Contains(errs, "broker:") {
		t.Errorf("no broker: code %d, stderr %q", code, errs)
	}
}
