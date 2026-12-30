package broker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func nextJob(t *testing.T, h *Helper) (HelperJob, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return h.Next(ctx)
}

func TestUpdateCatalog(t *testing.T) {
	good := "groundcrew-programs 1\nprogram claude amd64 2.10.0 100 " + strings.Repeat("a", 64)
	if !higherPin("2.10.0", "2.9.0") || higherPin("2.9.0", "2.10.0") || higherPin("2.1/evil", "1.0.0") {
		t.Fatal("version comparison")
	}
	if v, err := parsePins(good, "amd64"); err != "" || v["claude"].Version != "2.10.0" {
		t.Fatal(v, err)
	}
	for _, bad := range []string{strings.Replace(good, "programs 1", "programs 2", 1), good + " https://bad.example", strings.Replace(good, "2.10.0", "2.10/0", 1)} {
		if _, err := parsePins(bad, "amd64"); err == "" {
			t.Fatal("accepted invalid list")
		}
	}
}
func TestProgramAnswers(t *testing.T) {
	for _, tt := range []struct {
		p, line string
		want    bool
	}{
		{"claude", `{"type":"assistant"}`, true}, {"claude", `{"type":"result","is_error":true}`, false},
		{"codex", `{"type":"turn.completed"}`, true}, {"codex", `{"method":"turn/completed","params":{"turn":{"status":"failed"}}}`, false},
		{"claude", `{"type":"system"}`, false}} {
		if modelAnswer(tt.p, []byte(tt.line)) != tt.want {
			t.Fatal(tt.line)
		}
	}
}

func TestProgramsFollowSuccessfulReleaseOnly(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "1.0.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	h := f.h
	f.there(h)
	h.inventory("claude 1.0.0")
	h.upgrades.Offers = map[string]offer{"groundcrew": {Version: "1.1.0"}, "claude": {Version: "2.0.0"}}
	for _, a := range []string{"works", "return", "update", "retry"} {
		if h.requestUpdate(a, "claude") == nil {
			t.Fatal("owner requested", a)
		}
	}
	must(t, h.requestUpdate("all", ""))
	job, ok := nextJob(t, h)
	if !ok || job.Action != "update" {
		t.Fatal(job)
	}
	must(t, h.Note(HelperNote{HelperJob: job, State: stepRunning}))
	h = f.again()
	must(t, h.Note(HelperNote{HelperJob: job, State: stepDone}))
	job, ok = nextJob(t, h)
	if !ok || job.Action != "programs" {
		t.Fatal(job)
	}
	must(t, h.Note(HelperNote{HelperJob: job, State: stepDone, Text: "claude 2.0.0", Output: "claude local"}))
	if h.viewUpdates().Programs["claude"].State != "New" {
		t.Fatal("no trial")
	}
}
func TestProgramTrial(t *testing.T) {
	for _, what := range []string{"cancel", "success", "failure", "restored", "old", "quota"} {
		t.Run(what, func(t *testing.T) {
			h := &Helper{A: &Admin{}}
			h.load()
			h.upgrades.Programs["claude"] = programStatus{State: "New", Version: "2.0.0"}
			s := &Server{Updates: h}
			run := Run{Program: "claude", Command: "claude --output-format stream-json", currentProgram: what != "old"}
			w := s.newRunWatch(run, 0)
			w.restored = what == "restored"
			w.beginTrial()
			if what == "quota" {
				w.usage.quotaHit = true
			}
			second := s.newRunWatch(run, 0)
			if what == "success" {
				second.beginTrial()
			}
			code := 1
			w.endTrial(&code, what == "cancel")
			want := ""
			switch what {
			case "success":
				if h.upgrades.Programs["claude"].Pending != "" {
					t.Fatal("did not wait")
				}
				second.answerLine([]byte(`{"type":"assistant"}`))
				second.endTrial(&code, false)
				want = "works"
			case "failure":
				want = "return"
			}
			if got := h.upgrades.Programs["claude"].Pending; got != want {
				t.Fatal(got, want)
			}
		})
	}
}

func TestUpdateAccess(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "1.0.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	f.there(f.h)
	openSrv := httptest.NewServer(AdminHandler(f.a, true))
	t.Cleanup(openSrv.Close)
	for _, path := range []string{"/api/updates/all", "/api/updates/automatic", "/api/updates/retry?program=grok"} {
		if r, _ := f.do("POST", path, "", "{}", true); r.StatusCode != 401 && r.StatusCode != 403 {
			t.Fatalf("%s returned %d", path, r.StatusCode)
		}
		if r, _ := f.do("POST", path, "old-bearer-token", "{}", true); r.StatusCode != 401 {
			t.Fatalf("%s with bearer returned %d", path, r.StatusCode)
		}
		if r, _ := f.do("POST", path, pageKey, "{}", false); r.StatusCode != 403 {
			t.Fatalf("%s without page header returned %d", path, r.StatusCode)
		}
		rq, _ := http.NewRequest("POST", openSrv.URL+path, strings.NewReader("{}"))
		rq.Header.Set("X-Broker-Page", "1")
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		resp.Body.Close()
		if resp.StatusCode != 403 {
			t.Fatalf("%s with --admin-open returned %d, want 403", path, resp.StatusCode)
		}
	}
	if r, _ := f.do("POST", "/api/updates/automatic", pageKey, "{}", true); r.StatusCode != 202 {
		t.Fatalf("signed-in automatic returned %d, want 202", r.StatusCode)
	}
	// A failed network job does not appear as an update failure.
	must(t, f.h.AskNetwork(true))
	job, ok := nextJob(t, f.h)
	if !ok || job.Action != helperNetwork {
		t.Fatalf("network job: %+v %v", job, ok)
	}
	must(t, f.h.Note(HelperNote{HelperJob: job, State: stepFailed, Text: "network failed"}))
	if got := f.h.viewUpdates().Failure; got != "" {
		t.Fatalf("network failure leaked into upgrades: %q", got)
	}
}

func TestAutomaticOnlyPrograms(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "1.0.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	h := f.h
	f.there(h)
	h.inventory("grok 1.0.0")
	h.upgrades.Offers = map[string]offer{"groundcrew": {Version: "1.1.0"}, "grok": {Version: "1.0.0", Pending: "2.0.0", Wait: "2027-01-01"}}
	must(t, h.requestUpdate("automatic", ""))
	f.there(h)
	if h.viewUpdates().Offers["grok"].Wait == "" {
		t.Fatal("no waiting date")
	}
	h.upgrades.Offers["grok"] = offer{Version: "2.0.0"}
	if j, ok := nextJob(t, h); !ok || j.Action != "programs" {
		t.Fatal(j)
	}
}
