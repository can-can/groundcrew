package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// taskFix is the onboarding fixture with the portal and the run API. A run of
// it ends when the test ends, or when it is stopped, unless a test sets run.
type taskFix struct {
	*onboardingFix
	runURL string
}

func newTaskFix(t *testing.T) *taskFix {
	t.Helper()
	f := &taskFix{onboardingFix: newOnboardingFix(t, checkGood)}
	release := make(chan struct{})
	f.run = func(ctx context.Context, _ []byte, _ io.Writer) (int, string, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return 0, "", nil
	}
	// The routes of the services are made with the handler.
	page := httptest.NewServer(AdminHandler(f.a, pageKey))
	t.Cleanup(page.Close)
	f.url = page.URL
	server := NewServer(&fakeRuns{}, testToken)
	server.Onboarding = f.s
	api := httptest.NewServer(server.Handler())
	t.Cleanup(api.Close)
	f.runURL = api.URL
	// The end of the runs comes before the removal of the folders.
	t.Cleanup(func() {
		close(release)
		f.s.Runs.busy.Wait()
	})
	return f
}

// page sends a request of the owner to the portal.
func (f *taskFix) page(method, path, body string) (int, string) {
	f.t.Helper()
	resp, b := f.do(method, path, pageKey, body, true)
	return resp.StatusCode, b
}

// api sends a request to the run API with the token ("" for none).
func (f *taskFix) api(method, path, token, body string) (int, string) {
	f.t.Helper()
	rq, err := http.NewRequest(method, f.runURL+path, strings.NewReader(body))
	must(f.t, err)
	if token != "" {
		rq.Header.Set("X-GC-Token", token)
	}
	resp, err := http.DefaultClient.Do(rq)
	must(f.t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	must(f.t, err)
	return resp.StatusCode, string(b)
}

func taskView(t *testing.T, body string) PageRunView {
	t.Helper()
	var v PageRunView
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("%v in %q", err, body)
	}
	return v
}

// wantError checks the status and the error text of an answer.
func wantError(t *testing.T, what string, status int, body string, wantStatus int, text string) {
	t.Helper()
	var e struct {
		Error string `json:"error"`
	}
	if status != wantStatus || json.Unmarshal([]byte(body), &e) != nil || e.Error != text {
		t.Errorf("%s: %d %s; want %d %q", what, status, body, wantStatus, text)
	}
}

func TestTaskRoutesNeedTheOwnerOrTheToken(t *testing.T) {
	f := newTaskFix(t)
	for _, r := range []struct{ method, path string }{
		{"GET", "/api/tasks"}, {"GET", "/api/tasks/t1"}, {"POST", "/api/tasks"}, {"POST", "/api/tasks/t1/stop"},
	} {
		for _, k := range []string{"", "wrong", testToken} {
			if resp, _ := f.do(r.method, r.path, k, `{"program":"claude","prompt":"x"}`, true); resp.StatusCode != 401 {
				t.Errorf("%s %s with key %q: %d", r.method, r.path, k, resp.StatusCode)
			}
		}
	}
	for _, r := range []struct{ method, path string }{
		{"GET", "/v1/tasks"}, {"GET", "/v1/tasks/t1"}, {"POST", "/v1/tasks"}, {"POST", "/v1/tasks/t1/stop"}, {"POST", "/v1/client"},
	} {
		for _, tok := range []string{"", "wrong", pageKey} {
			if status, _ := f.api(r.method, r.path, tok, `{"program":"claude","prompt":"x","cli":"1"}`); status != 401 {
				t.Errorf("%s %s with token %q: %d", r.method, r.path, tok, status)
			}
		}
	}
	if list := f.s.Runs.List(); len(list) != 0 {
		t.Errorf("tasks %+v", list)
	}
}

// Without the service, the run API has no task route.
func TestRunAPIWithNoTasks(t *testing.T) {
	srv := httptest.NewServer(NewServer(&fakeRuns{}, testToken).Handler())
	defer srv.Close()
	rq, _ := http.NewRequest("GET", srv.URL+"/v1/tasks", nil)
	rq.Header.Set("X-GC-Token", testToken)
	resp, err := http.DefaultClient.Do(rq)
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestTaskStartAndList(t *testing.T) {
	f := newTaskFix(t)
	if status, b := f.page("GET", "/api/tasks", ""); status != 200 || strings.TrimSpace(b) != `{"tasks":[]}` {
		t.Fatalf("empty list: %d %s", status, b)
	}

	status, b := f.page("POST", "/api/tasks", `{"program":"claude","prompt":"do it","repo":"octo/app","ref":"main","task":"p1"}`)
	v := taskView(t, b)
	if status != 201 || v.Task != "p1" || v.From != "page" || v.State != "running" || v.Program != "claude" ||
		v.Prompt != "do it" || v.Repo != "octo/app" || v.Ref != "main" {
		t.Fatalf("portal start: %d %s", status, b)
	}
	status, b = f.api("POST", "/v1/tasks", testToken, `{"program":"claude","prompt":"do that"}`)
	c := taskView(t, b)
	if status != 201 || c.Task == "" || c.From != "command" || c.State != "running" {
		t.Fatalf("run API start: %d %s", status, b)
	}

	for _, get := range []func() (int, string){
		func() (int, string) { return f.page("GET", "/api/tasks", "") },
		func() (int, string) { return f.api("GET", "/v1/tasks", testToken, "") },
	} {
		status, b := get()
		var list struct {
			Tasks []PageRunView `json:"tasks"`
		}
		must(t, json.Unmarshal([]byte(b), &list))
		if status != 200 || len(list.Tasks) != 2 || list.Tasks[0].Task != c.Task || list.Tasks[1].Task != "p1" || len(list.Tasks[1].Output) != 0 {
			t.Errorf("list: %d %s", status, b)
		}
	}
	if status, b := f.api("GET", "/v1/tasks/p1", testToken, ""); status != 200 || taskView(t, b).From != "page" {
		t.Errorf("run API get: %d %s", status, b)
	}
}

func TestTaskBadRequests(t *testing.T) {
	f := newTaskFix(t)
	body := func(m map[string]any) string {
		b, err := json.Marshal(m)
		must(t, err)
		return string(b)
	}
	good := func(field string, value any) string {
		m := map[string]any{"program": "claude", "prompt": "do it", "repo": "octo/app"}
		m[field] = value
		return body(m)
	}
	const (
		badRepo = "The repository must have the form owner/name."
		badRef  = "The branch, tag or commit has a character that is not permitted."
		badName = "the agent and the task must be 1 to 64 characters of A-Z, a-z, 0-9, _ and -"
	)
	cases := []struct{ body, text string }{
		{"no JSON", "bad request body"},
		{good("program", "agy"), "The program must be claude or codex."},
		{good("program", ""), "The program must be claude or codex."},
		{good("prompt", " \n"), "the prompt is empty"},
		{good("prompt", strings.Repeat("é", 20001)), "The prompt has more than 20,000 characters."},
		{body(map[string]any{"program": "claude", "prompt": "x", "ref": "main"}), "A branch, tag or commit needs a repository."},
		{good("task", "../x"), badName},
		{good("task", strings.Repeat("a", 65)), badName},
	}
	for _, repo := range []string{"octo/app;x", "octo/$(id)", "octo/a pp", "octo/a'pp", "octo/app\n", "octo"} {
		cases = append(cases, struct{ body, text string }{good("repo", repo), badRepo})
	}
	for _, ref := range []string{"main;x", "$(id)", "a b", `a"b`, "main\n", "a..b"} {
		cases = append(cases, struct{ body, text string }{good("ref", ref), badRef})
	}
	for _, c := range cases {
		status, b := f.page("POST", "/api/tasks", c.body)
		wantError(t, "portal "+c.body[:min(len(c.body), 80)], status, b, 400, c.text)
		status, b = f.api("POST", "/v1/tasks", testToken, c.body)
		wantError(t, "run API "+c.body[:min(len(c.body), 80)], status, b, 400, c.text)
	}
	if n, list := f.runCount.Load(), f.s.Runs.List(); n != 0 || len(list) != 0 {
		t.Errorf("%d runs, tasks %+v", n, list)
	}

	// The limit counts characters, and a long prompt of the limit is good.
	if status, b := f.page("POST", "/api/tasks", good("prompt", strings.Repeat("é", 20000))); status != 201 {
		t.Errorf("20,000 characters: %d %s", status, b[:min(len(b), 200)])
	}
}

// A body of more than 1 MiB is not read.
func TestTaskBodyTooLarge(t *testing.T) {
	f := newTaskFix(t)
	body := `{"program":"claude","prompt":"x","more":"` + strings.Repeat("a", 1<<20) + `"}`
	status, b := f.page("POST", "/api/tasks", body)
	wantError(t, "portal", status, b, 400, "bad request body")
	status, b = f.api("POST", "/v1/tasks", testToken, body)
	wantError(t, "run API", status, b, 400, "bad request body")
	if list := f.s.Runs.List(); len(list) != 0 {
		t.Errorf("tasks %+v", list)
	}
}

func TestTaskAPIContinue(t *testing.T) {
	f := newTaskFix(t)
	status, b := f.page("POST", "/api/tasks", `{"program":"claude","prompt":"first","task":"t1"}`)
	if status != 201 {
		t.Fatalf("start: %d %s", status, b)
	}
	// Only one run of a task is active.
	for _, body := range []string{`{"prompt":"more","task":"t1","continue":true}`, `{"program":"claude","prompt":"more","task":"t1"}`} {
		status, b = f.page("POST", "/api/tasks", body)
		wantError(t, "active: "+body, status, b, 409, "This task runs now.")
		status, b = f.api("POST", "/v1/tasks", testToken, body)
		wantError(t, "active: "+body, status, b, 409, "This task runs now.")
	}
	// The refused requests did not add a run to the task.
	if v, _ := f.s.Runs.Get("t1"); v.Runs != 1 {
		t.Fatalf("%d runs of the task", v.Runs)
	}
	for _, body := range []string{`{"prompt":"more","task":"nope","continue":true}`, `{"prompt":"more","continue":true}`} {
		status, b = f.page("POST", "/api/tasks", body)
		wantError(t, body, status, b, 404, "there is no task with this ID")
	}
	status, b = f.page("POST", "/api/tasks", `{"prompt":"more","task":"t1","continue":true,"repo":"octo/app;x"}`)
	wantError(t, "bad repository", status, b, 400, "The repository must have the form owner/name.")

	if status, b = f.page("POST", "/api/tasks/t1/stop", ""); status != 204 {
		t.Fatalf("stop: %d %s", status, b)
	}
	ended(t, f.s.Runs, "t1")
	// A new task does not replace an old one.
	status, b = f.page("POST", "/api/tasks", `{"program":"claude","prompt":"other","task":"t1"}`)
	wantError(t, "used ID", status, b, 400, `There is a task with this ID. Set "continue" to continue it.`)

	status, b = f.api("POST", "/v1/tasks", testToken, `{"prompt":"more","task":"t1","continue":true}`)
	if v := taskView(t, b); status != 201 || v.Runs != 2 || v.From != "command" || v.Program != "claude" {
		t.Fatalf("continue: %d %s", status, b)
	}
}

func TestTaskWithNoSignIn(t *testing.T) {
	f := newTaskFix(t)
	f.run = func(context.Context, []byte, io.Writer) (int, string, error) { return 0, "", nil }
	status, b := f.page("POST", "/api/tasks", `{"program":"claude","prompt":"x","task":"t1"}`)
	if status != 201 {
		t.Fatalf("start: %d %s", status, b)
	}
	ended(t, f.s.Runs, "t1")
	f.signOut()
	const claude, codex = "Connect Claude Code on the Setup page first.", "Connect Codex on the Setup page first."
	status, b = f.page("POST", "/api/tasks", `{"program":"claude","prompt":"x"}`)
	wantError(t, "new, claude", status, b, 409, claude)
	status, b = f.api("POST", "/v1/tasks", testToken, `{"program":"codex","prompt":"x"}`)
	wantError(t, "new, codex", status, b, 409, codex)
	// The program of a continue is the program of the task.
	status, b = f.page("POST", "/api/tasks", `{"prompt":"x","task":"t1","continue":true}`)
	wantError(t, "continue", status, b, 409, claude)
	if n := f.runCount.Load(); n != 1 {
		t.Errorf("%d runs", n)
	}
}

func TestTaskOutputAfter(t *testing.T) {
	f := newTaskFix(t)
	f.run = func(_ context.Context, _ []byte, out io.Writer) (int, string, error) {
		_, err := io.WriteString(out, "one\ntwo\nthree\nfour\n")
		return 0, "", err
	}
	if status, b := f.page("POST", "/api/tasks", `{"program":"claude","prompt":"x","task":"t1"}`); status != 201 {
		t.Fatalf("start: %d %s", status, b)
	}
	ended(t, f.s.Runs, "t1")
	status, b := f.page("GET", "/api/tasks/t1?after=2", "")
	if v := taskView(t, b); status != 200 || !reflect.DeepEqual(v.Output, []string{"three", "four"}) || v.FirstLine != 3 || v.Lines != 4 {
		t.Errorf("after=2: %d %s", status, b)
	}
	status, b = f.api("GET", "/v1/tasks/t1", testToken, "")
	if v := taskView(t, b); status != 200 || len(v.Output) != 4 {
		t.Errorf("no after: %d %s", status, b)
	}
	for _, after := range []string{"abc", "-1", "1.5"} {
		status, b := f.page("GET", "/api/tasks/t1?after="+after, "")
		wantError(t, "after="+after, status, b, 400, "The value after must be a line number: 0 or more.")
	}
	status, b = f.page("GET", "/api/tasks/nope", "")
	wantError(t, "get nope", status, b, 404, "there is no task with this ID")
}

func TestTaskAPIStop(t *testing.T) {
	f := newTaskFix(t)
	for _, task := range []string{"p1", "c1"} {
		if status, b := f.page("POST", "/api/tasks", `{"program":"claude","prompt":"x","task":"`+task+`"}`); status != 201 {
			t.Fatalf("start: %d %s", status, b)
		}
	}
	if status, b := f.page("POST", "/api/tasks/p1/stop", ""); status != 204 || b != "" {
		t.Errorf("portal stop: %d %s", status, b)
	}
	if status, b := f.api("POST", "/v1/tasks/c1/stop", testToken, ""); status != 204 || b != "" {
		t.Errorf("run API stop: %d %s", status, b)
	}
	for _, task := range []string{"p1", "c1"} {
		if v := ended(t, f.s.Runs, task); v.State != "failed" {
			t.Errorf("%s: %+v", task, v)
		}
	}
	status, b := f.page("POST", "/api/tasks/nope/stop", "")
	wantError(t, "stop nope", status, b, 404, "there is no task with this ID")
}

func TestClientReport(t *testing.T) {
	f := newTaskFix(t)
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	f.s.Now = func() time.Time { return now }
	client := func() string {
		t.Helper()
		status, b := f.page("GET", "/api/onboarding", "")
		var v map[string]json.RawMessage
		must(t, json.Unmarshal([]byte(b), &v))
		if status != 200 {
			t.Fatalf("view: %d %s", status, b)
		}
		return string(v["client"])
	}
	if got := client(); got != "null" {
		t.Fatalf("before a report: %s", got)
	}
	long := strings.Repeat("a", 41)
	for _, body := range []string{
		`{"cli":"1 2"}`, `{"cli":"1","skill":"a;b"}`, `{"cli":"1","skill_current":"a\n"}`, `{"cli":"` + long + `"}`,
		`{"cli":"1","skill":"` + long + `"}`, `{"cli":"1","skill_current":"` + long + `"}`,
	} {
		status, b := f.api("POST", "/v1/client", testToken, body)
		wantError(t, body, status, b, 400, "Each value of the client report must be at most 40 characters of A-Z, a-z, 0-9, ., _ and -.")
	}
	status, b := f.api("POST", "/v1/client", testToken, "no JSON")
	wantError(t, "no JSON", status, b, 400, "bad request body")
	if got := client(); got != "null" {
		t.Fatalf("after bad reports: %s", got)
	}

	body := `{"cli":"0.1.0-rc_1","skill":"","skill_current":"` + long[:40] + `"}`
	if status, b := f.api("POST", "/v1/client", testToken, body); status != 204 {
		t.Fatalf("report: %d %s", status, b)
	}
	want := `{"cli":"0.1.0-rc_1","skill":"","skill_current":"` + long[:40] + `","seen":"2026-12-23T10:00:00Z"}`
	if got := client(); got != want {
		t.Errorf("client %s, want %s", got, want)
	}
	// The report stays through a broker start.
	s2 := &OnboardingService{File: f.s.File, A: f.a, Store: f.s.Store, GitHub: f.s.GitHub, Runs: f.s.Runs}
	if c := s2.View(context.Background()).Client; c == nil || c.CLI != "0.1.0-rc_1" || !c.Seen.Equal(now) {
		t.Errorf("after a start: %+v", c)
	}
}

// A page of another site, also one on another port of the same host, cannot
// start a task with the session cookie of the owner.
func TestPortalRefusesOtherSites(t *testing.T) {
	f := newTaskFix(t)
	resp, _ := f.do("POST", "/api/sign-in", "", `{"key":"`+pageKey+`"}`, true)
	if resp.StatusCode != 204 || len(resp.Cookies()) != 1 {
		t.Fatalf("sign-in: %d", resp.StatusCode)
	}
	cookie := resp.Cookies()[0]
	// send is a request of a browser with the session and the headers h.
	send := func(method, path string, h map[string]string) (int, string) {
		t.Helper()
		rq, err := http.NewRequest(method, f.url+path, strings.NewReader(`{"program":"claude","prompt":"x"}`))
		must(t, err)
		rq.AddCookie(cookie)
		// The page header alone must not be the protection.
		rq.Header.Set("X-Broker-Page", "1")
		for k, v := range h {
			rq.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		must(t, err)
		return resp.StatusCode, string(b)
	}

	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "cross-site", "Origin": "https://other.example"},
		{"Sec-Fetch-Site": "same-site", "Origin": "http://127.0.0.1:5173"},
		// A browser with no Sec-Fetch-Site.
		{"Origin": "http://127.0.0.1:5173"},
		{"Origin": "null"},
	} {
		for _, r := range []struct{ method, path string }{
			{"POST", "/api/tasks"}, {"POST", "/api/tasks/t1/stop"}, {"PUT", "/api/tasks"}, {"DELETE", "/api/onboarding/github"}, {"POST", "/api/sign-out"},
		} {
			status, b := send(r.method, r.path, h)
			wantError(t, fmt.Sprintf("%s %s %v", r.method, r.path, h), status, b, 403, "The request is not from the broker page.")
		}
	}
	if n, list := f.runCount.Load(), f.s.Runs.List(); n != 0 || len(list) != 0 {
		t.Fatalf("%d runs, tasks %+v", n, list)
	}

	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "same-origin", "Origin": f.url},
		// Behind a reverse proxy, Origin is not the host of the broker.
		{"Sec-Fetch-Site": "same-origin", "Origin": "https://portal.example"},
		{"Origin": f.url},
		{}, // not a browser
	} {
		if status, b := send("POST", "/api/tasks", h); status != 201 {
			t.Errorf("%v: %d %s", h, status, b)
		}
	}
	// A link on another site opens the portal.
	for _, path := range []string{"/", "/api/tasks"} {
		if status, _ := send("GET", path, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://other.example"}); status != 200 {
			t.Errorf("GET %s from another site: %d", path, status)
		}
	}
}
