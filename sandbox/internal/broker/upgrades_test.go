package broker

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

// One program did not come: the others changed, and the portal has the cause.
func TestProgramDownloadFails(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "1.0.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	h := f.h
	f.there(h)
	h.inventory("claude 1.0.0\ncodex 1.0.0")
	h.upgrades.Offers = map[string]offer{"claude": {Version: "2.0.0"}, "codex": {Version: "2.0.0"}}
	run := func(output string) {
		t.Helper()
		must(t, h.requestUpdate("programs", ""))
		job, ok := nextJob(t, h)
		if !ok || job.Action != "programs" {
			t.Fatal(job)
		}
		must(t, h.Note(HelperNote{HelperJob: job, State: stepRunning}))
		must(t, h.Note(HelperNote{HelperJob: job, State: stepDone, Text: "claude 2.0.0\ncodex 1.0.0", Output: output}))
	}
	run("codex download-failed curl: (28) Connection timed out\nclaude local\ngrok local extra words")
	h = f.again()
	v := h.viewUpdates()
	if p := v.Programs["claude"]; p.State != "New" || p.Version != "2.0.0" || p.Cause != "" {
		t.Fatalf("claude: %+v", p)
	}
	if p := v.Programs["codex"]; p.Check != checkDownload || p.Cause != "curl: (28) Connection timed out" || p.Version != "1.0.0" || p.State == "New" {
		t.Fatalf("codex: %+v", p)
	}
	if p := v.Programs["grok"]; p.Check != "" {
		t.Fatalf("grok: %+v", p)
	}
	if _, ok := v.Offers["codex"]; !ok || v.Failure != "" {
		t.Fatalf("the owner cannot try again: %+v", v)
	}
	f.there(h)
	run("codex signed")
	if p := h.viewUpdates().Programs["codex"]; p.Check != "signed" || p.Cause != "" {
		t.Fatalf("codex after the next try: %+v", p)
	}
	// An update of Groundcrew gets the programs again.
	h.upgrades.Programs["codex"] = programStatus{Version: "1.0.0", Check: checkDownload, Cause: "x"}
	h.upgrades.Offers["groundcrew"] = offer{Version: "1.1.0"}
	must(t, h.requestUpdate("groundcrew", ""))
	job, _ := nextJob(t, h)
	must(t, h.Note(HelperNote{HelperJob: job, State: stepDone}))
	if p := h.viewUpdates().Programs["codex"]; p.Check != "" || p.Cause != "" {
		t.Fatalf("codex after the update of Groundcrew: %+v", p)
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
	for _, path := range []string{"/api/updates/all", "/api/updates/automatic", "/api/updates/retry?program=grok", "/api/updates/check"} {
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/programs.txt" {
			_, _ = w.Write([]byte("groundcrew-programs 1\n"))
			return
		}
		_, _ = w.Write([]byte("GC_VERSION=1.0.0\n"))
	}))
	t.Cleanup(srv.Close)
	f.h.programListURL = srv.URL + "/programs.txt"
	f.h.releaseListURL = srv.URL + "/release.env"
	if r, _ := f.do("POST", "/api/updates/check", pageKey, "{}", true); r.StatusCode != 202 {
		t.Fatalf("signed-in check returned %d, want 202", r.StatusCode)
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

func sampleCatalog(claudeVer string) string {
	return fmt.Sprintf("groundcrew-programs 1\nprogram claude %s %s 100 %s\n", runtime.GOARCH, claudeVer, strings.Repeat("a", 64))
}

// Scenario 1: Given available updates are shown, when the next check fails,
// the updates stay shown and clickable, and the error explains the real cause.
func TestUpdateCheckPreservesOffersOnFailure(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "1.0.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	h := f.h
	f.there(h)
	h.inventory("claude 1.0.0")
	h.minCheckGap = time.Second

	var mode atomic.Int32 // 0=ok, 1=prog404, 2=rel503, 3=both500
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			if r.URL.Path == "/programs.txt" {
				_, _ = w.Write([]byte(sampleCatalog("2.0.0")))
				return
			}
			_, _ = w.Write([]byte("GC_VERSION=1.1.0\nGC_NOTE=New release\n"))
		case 1:
			if r.URL.Path == "/programs.txt" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte("GC_VERSION=1.2.0\nGC_NOTE=Updated release\n"))
		case 2:
			if r.URL.Path == "/programs.txt" {
				_, _ = w.Write([]byte(sampleCatalog("2.1.0")))
				return
			}
			http.Error(w, "busy", http.StatusServiceUnavailable)
		case 3:
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	h.programListURL = srv.URL + "/programs.txt"
	h.releaseListURL = srv.URL + "/release.env"

	must(t, h.CheckUpdates(t.Context()))
	v := h.viewUpdates()
	if v.Error != "" || v.Offers["claude"].Version != "2.0.0" || v.Offers["groundcrew"].Version != "1.1.0" {
		t.Fatalf("initial check: %+v", v)
	}
	firstChecked := v.Checked

	// Program list returns 404: claude offer stays, groundcrew updates to 1.2.0,
	// error explains 404 without blaming the internet.
	f.at = f.at.Add(time.Minute)
	mode.Store(1)
	must(t, h.CheckUpdates(t.Context()))
	v = h.viewUpdates()
	if v.Offers["claude"].Version != "2.0.0" || v.Offers["groundcrew"].Version != "1.2.0" {
		t.Fatalf("offers after 404: %+v", v.Offers)
	}
	if !v.Checked.Equal(firstChecked) {
		t.Fatalf("checked changed on failed check: got %v, want %v", v.Checked, firstChecked)
	}
	if !strings.Contains(v.Error, "404") || strings.Contains(strings.ToLower(v.Error), "internet") {
		t.Fatalf("404 error message: %q", v.Error)
	}

	// Release list returns 503: groundcrew stays 1.2.0, claude updates to 2.1.0.
	f.at = f.at.Add(time.Minute)
	mode.Store(2)
	must(t, h.CheckUpdates(t.Context()))
	v = h.viewUpdates()
	if v.Offers["claude"].Version != "2.1.0" || v.Offers["groundcrew"].Version != "1.2.0" {
		t.Fatalf("offers after 503: %+v", v.Offers)
	}
	if !strings.Contains(v.Error, "503") {
		t.Fatalf("503 error message: %q", v.Error)
	}

	// Both fail with 500: all offers stay, and the owner can still trigger Update all.
	f.at = f.at.Add(time.Minute)
	mode.Store(3)
	must(t, h.CheckUpdates(t.Context()))
	v = h.viewUpdates()
	if v.Offers["claude"].Version != "2.1.0" || v.Offers["groundcrew"].Version != "1.2.0" {
		t.Fatalf("offers after 500: %+v", v.Offers)
	}
	if !strings.Contains(v.Error, "GitHub returned HTTP 500") {
		t.Fatalf("500 error message: %q", v.Error)
	}
	f.there(h)
	must(t, h.requestUpdate("all", ""))
	if job, ok := nextJob(t, h); !ok || job.Action != "update" {
		t.Fatalf("owner click after failed check: %+v %v", job, ok)
	}
}

// Scenario 3: Accurate error messages for network failure, 404, GitHub HTTP
// errors, and malformed program lists.
func TestUpdateCheckErrorReasons(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	deadURL := closed.URL
	closed.Close()

	for _, tc := range []struct {
		name     string
		progCode int
		progBody string
		progDead bool
		relCode  int
		relBody  string
		relDead  bool
		want     string
		forbid   string
	}{
		{
			name:     "program list 404",
			progCode: http.StatusNotFound,
			relCode:  http.StatusOK,
			relBody:  "GC_VERSION=1.0.0\n",
			want:     "The program list was not found on GitHub (HTTP 404).",
			forbid:   "internet",
		},
		{
			name:     "both 404",
			progCode: http.StatusNotFound,
			relCode:  http.StatusNotFound,
			want:     "The update lists were not found (HTTP 404).",
			forbid:   "internet",
		},
		{
			name:     "github 503",
			progCode: http.StatusServiceUnavailable,
			relCode:  http.StatusOK,
			relBody:  "GC_VERSION=1.0.0\n",
			want:     "GitHub returned HTTP 503 for the program list.",
			forbid:   "internet",
		},
		{
			name:     "both unreachable (offline)",
			progDead: true,
			relDead:  true,
			want:     "Groundcrew cannot look for updates. Check the internet connection.",
		},
		{
			name:     "bad program list format",
			progCode: http.StatusOK,
			progBody: "not-a-catalog\n",
			relCode:  http.StatusOK,
			relBody:  "GC_VERSION=1.0.0\n",
			want:     "Unknown program list format.",
			forbid:   "internet",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHelperFix(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/programs.txt" {
					w.WriteHeader(tc.progCode)
					_, _ = w.Write([]byte(tc.progBody))
					return
				}
				w.WriteHeader(tc.relCode)
				_, _ = w.Write([]byte(tc.relBody))
			}))
			t.Cleanup(srv.Close)
			if tc.progDead {
				f.h.programListURL = deadURL + "/programs.txt"
			} else {
				f.h.programListURL = srv.URL + "/programs.txt"
			}
			if tc.relDead {
				f.h.releaseListURL = deadURL + "/release.env"
			} else {
				f.h.releaseListURL = srv.URL + "/release.env"
			}
			must(t, f.h.CheckUpdates(t.Context()))
			got := f.h.viewUpdates().Error
			if got != tc.want {
				t.Fatalf("error = %q, want %q", got, tc.want)
			}
			if tc.forbid != "" && strings.Contains(strings.ToLower(got), tc.forbid) {
				t.Fatalf("error %q must not mention %q", got, tc.forbid)
			}
		})
	}
}

// Scenario 2: When a check fails, RunUpdates retries quickly with growing
// intervals and recovers without waiting 24 hours or restarting.
func TestUpdateCheckRetriesWithBackoff(t *testing.T) {
	// Verify default backoff intervals grow monotonically and cap at 24h.
	h0 := &Helper{A: &Admin{}}
	if got := h0.nextCheckDelay(); got != 24*time.Hour {
		t.Fatalf("healthy delay = %s, want 24h", got)
	}
	var prev time.Duration
	for fails := 1; fails <= len(defaultRetryDelays); fails++ {
		h0.checkFails = fails
		d := h0.nextCheckDelay()
		if d <= prev {
			t.Fatalf("backoff at %d fails (%s) did not grow past %s", fails, d, prev)
		}
		prev = d
	}
	h0.checkFails = len(defaultRetryDelays) + 5
	if got := h0.nextCheckDelay(); got != 24*time.Hour {
		t.Fatalf("capped backoff = %s, want 24h", got)
	}

	f := newHelperFix(t)
	f.a.Version = "1.0.0"
	h := f.h
	h.inventory("claude 1.0.0")
	h.checkInterval = 24 * time.Hour
	h.retryDelays = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond, 40 * time.Millisecond}

	var calls atomic.Int32
	recovered := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/programs.txt" {
			if calls.Add(1) < 3 {
				http.Error(w, "down", http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(sampleCatalog("2.0.0")))
			return
		}
		_, _ = w.Write([]byte("GC_VERSION=1.1.0\n"))
	}))
	t.Cleanup(srv.Close)
	h.programListURL = srv.URL + "/programs.txt"
	h.releaseListURL = srv.URL + "/release.env"

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.RunUpdates(ctx)
	}()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}
			v := h.viewUpdates()
			if v.Error == "" && v.Offers["claude"].Version == "2.0.0" {
				close(recovered)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	select {
	case <-recovered:
	case <-time.After(10 * time.Second):
		cancel()
		h.CloseUpdates()
		<-done
		t.Fatalf("did not recover via backoff retry; view=%+v", h.viewUpdates())
	}
	if got := h.nextCheckDelay(); got != 24*time.Hour {
		t.Fatalf("delay after recovery = %s, want 24h", got)
	}
	cancel()
	h.CloseUpdates()
	<-done
	if got := calls.Load(); got != 3 {
		t.Fatalf("expected 3 attempts (2 fails + 1 recovery), got %d", got)
	}
}

// Scenario 4: Owner clicks "Check again": Checked updates on completion, and
// concurrent or rapid repeated clicks do not send many requests.
func TestUpdateManualCheckAndDeduplication(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "1.0.0"
	// Even on a repository installation without a setup helper, manual check works.
	f.a.Commands = NewCommands("", f.a.Version)
	h := f.h
	h.inventory("claude 1.0.0")
	h.minCheckGap = 30 * time.Second

	var progHits atomic.Int32
	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/programs.txt" {
			if progHits.Add(1) == 1 {
				entered <- struct{}{}
				<-gate
			}
			_, _ = w.Write([]byte(sampleCatalog("2.0.0")))
			return
		}
		_, _ = w.Write([]byte("GC_VERSION=1.1.0\n"))
	}))
	t.Cleanup(srv.Close)
	h.programListURL = srv.URL + "/programs.txt"
	h.releaseListURL = srv.URL + "/release.env"

	// Initialize the test session cookie before firing concurrent requests.
	if r, b := f.do("GET", "/api/state", pageKey, "", true); r.StatusCode != 200 {
		t.Fatalf("pre-auth state: %d %s", r.StatusCode, b)
	}

	// Fire 4 concurrent POST /api/updates/check calls while the first is in flight.
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, b := f.do("POST", "/api/updates/check", pageKey, "{}", true)
			if r.StatusCode != 202 {
				errs <- fmt.Errorf("status %d: %s", r.StatusCode, b)
			}
		}()
	}
	<-entered
	if !h.viewUpdates().Checking {
		t.Fatal("expected viewUpdates().Checking to be true while check is in flight")
	}
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := progHits.Load(); got != 1 {
		t.Fatalf("concurrent clicks sent %d requests, want 1", got)
	}
	firstChecked := h.viewUpdates().Checked
	if firstChecked.IsZero() {
		t.Fatal("Checked was not set")
	}

	// Rapid sequential clicks within minCheckGap send zero additional requests.
	for range 5 {
		f.at = f.at.Add(2 * time.Second)
		r, b := f.do("POST", "/api/updates/check", pageKey, "{}", true)
		if r.StatusCode != 202 {
			t.Fatalf("repeat click: %d %s", r.StatusCode, b)
		}
	}
	if got := progHits.Load(); got != 1 {
		t.Fatalf("rapid clicks within cooldown sent %d requests, want 1", got)
	}

	// After minCheckGap passes, clicking again sends a fresh request and updates Checked.
	f.at = f.at.Add(time.Minute)
	r, b := f.do("POST", "/api/updates/check", pageKey, "{}", true)
	if r.StatusCode != 202 {
		t.Fatalf("click after cooldown: %d %s", r.StatusCode, b)
	}
	if got := progHits.Load(); got != 2 {
		t.Fatalf("click after cooldown sent %d requests, want 2", got)
	}
	if !h.viewUpdates().Checked.After(firstChecked) {
		t.Fatalf("Checked did not advance: first=%v now=%v", firstChecked, h.viewUpdates().Checked)
	}

	// First manual click right after an automatic failure runs immediately
	// (no cooldown blocking recovery), while a second immediate click is coalesced.
	f2 := newHelperFix(t)
	f2.a.Version = "1.0.0"
	h2 := f2.h
	h2.minCheckGap = 30 * time.Second
	var failFirst atomic.Bool
	failFirst.Store(true)
	var hits2 atomic.Int32
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/programs.txt" {
			hits2.Add(1)
			if failFirst.Load() {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(sampleCatalog("2.0.0")))
			return
		}
		_, _ = w.Write([]byte("GC_VERSION=1.1.0\n"))
	}))
	t.Cleanup(srv2.Close)
	h2.programListURL = srv2.URL + "/programs.txt"
	h2.releaseListURL = srv2.URL + "/release.env"
	_, _ = h2.runOneCheck(t.Context(), false)
	if h2.viewUpdates().Error == "" {
		t.Fatal("expected initial auto check to fail")
	}
	failFirst.Store(false)
	f2.at = f2.at.Add(2 * time.Second)
	must(t, h2.CheckUpdates(t.Context()))
	if h2.viewUpdates().Error != "" || hits2.Load() != 2 {
		t.Fatalf("manual click after auto fail: err=%q hits=%d", h2.viewUpdates().Error, hits2.Load())
	}
	f2.at = f2.at.Add(2 * time.Second)
	must(t, h2.CheckUpdates(t.Context()))
	if hits2.Load() != 2 {
		t.Fatalf("second rapid manual click should be skipped: hits=%d", hits2.Load())
	}
}

// Scenario 5: Stopping the broker during an in-flight update check writes no
// fake error and writes no file after CloseUpdates returns.
func TestUpdateCheckNoFakeErrorOnStop(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "1.0.0"
	h := f.h
	h.inventory("claude 1.0.0")
	h.minCheckGap = time.Second

	var block atomic.Bool
	entered := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if block.Load() {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/programs.txt" {
			_, _ = w.Write([]byte(sampleCatalog("2.0.0")))
			return
		}
		_, _ = w.Write([]byte("GC_VERSION=1.1.0\n"))
	}))
	t.Cleanup(srv.Close)
	h.programListURL = srv.URL + "/programs.txt"
	h.releaseListURL = srv.URL + "/release.env"

	// First check succeeds and saves offers.
	must(t, h.CheckUpdates(t.Context()))
	wantChecked := h.viewUpdates().Checked

	// Second check starts and blocks; broker stops while it is in flight.
	f.at = f.at.Add(time.Minute)
	block.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	h.Ctx = ctx
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.RunUpdates(ctx)
	}()
	<-entered
	cancel()
	h.CloseUpdates()
	<-done

	// Restarting the broker reads helper.json.updates: no fake error, prior offers intact.
	restarted := f.again()
	v := restarted.viewUpdates()
	if v.Error != "" {
		t.Fatalf("fake error after stop/restart: %q", v.Error)
	}
	if v.Offers["claude"].Version != "2.0.0" || !v.Checked.Equal(wantChecked) {
		t.Fatalf("state lost across stop/restart: %+v", v)
	}

	// Also verify no file is created at all when stopped during the very first check.
	fresh := &Helper{File: f.t.TempDir() + "/helper.json", A: f.a, programListURL: srv.URL + "/programs.txt", releaseListURL: srv.URL + "/release.env"}
	ctx2, cancel2 := context.WithCancel(t.Context())
	fresh.Ctx = ctx2
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		fresh.RunUpdates(ctx2)
	}()
	<-entered
	cancel2()
	fresh.CloseUpdates()
	<-done2
	if _, err := os.Stat(fresh.File + ".updates"); !os.IsNotExist(err) {
		t.Fatalf("unexpected updates file written on stop: %v", err)
	}
}

func TestGCAutomaticDefaultOffAndIndependent(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "0.2.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	h := f.h
	f.there(h)
	h.upgrades.Offers = map[string]offer{"groundcrew": {Version: "0.2.1", Note: "Updates Go."}}
	h.upgrades.GCSeenVersion = "0.2.1"
	h.upgrades.GCFirstSeen = f.at

	// Scenario 28: Groundcrew Automatic defaults to off even if Agent programs Automatic is on.
	if h.viewUpdates().GCAutomatic {
		t.Fatal("GCAutomatic must default to false")
	}
	must(t, h.requestUpdate("automatic", ""))
	if h.viewUpdates().GCAutomatic {
		t.Fatal("enabling programs automatic must not enable GCAutomatic")
	}
	h.waitTime = 50 * time.Millisecond
	if job, ok := nextJob(t, h); ok {
		t.Fatalf("unexpected job with GCAutomatic off: %+v", job)
	}

	// Enabling gc-automatic queues fixed word auto-update with empty platform when idle.
	must(t, h.requestUpdate("gc-automatic", ""))
	if !h.viewUpdates().GCAutomatic {
		t.Fatal("GCAutomatic should be true")
	}
	job, ok := nextJob(t, h)
	if !ok || job.Action != "auto-update" || job.Platform != "" {
		t.Fatalf("got job %+v ok=%v, want auto-update with no args", job, ok)
	}
	must(t, h.Note(HelperNote{HelperJob: job, State: stepRunning, Text: "Checking the signature"}))
	if got := h.viewUpdates().GCBusy; got != "Checking the signature" {
		t.Fatalf("GCBusy = %q, want Checking the signature", got)
	}
	must(t, h.Note(HelperNote{HelperJob: job, State: stepDone}))
	v := h.viewUpdates()
	if !v.GCBySelf || v.GCLastChange.IsZero() {
		t.Fatalf("expected GCBySelf and GCLastChange after auto-update: %+v", v)
	}
}

func TestGCAutomaticWaitsFor24HoursAndNonResumableRuns(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "0.2.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	runs := UpdateRuns{Active: 2, Ending: 0}
	f.a.Update = &UpdateService{Runs: func() UpdateRuns { return runs }}
	h := f.h
	h.waitTime = 50 * time.Millisecond
	f.there(h)
	h.upgrades.Offers = map[string]offer{"groundcrew": {Version: "0.2.1"}}
	h.upgrades.GCSeenVersion = "0.2.1"
	h.upgrades.GCFirstSeen = f.at
	must(t, h.requestUpdate("gc-automatic", ""))

	// Scenario 21: active resumable runs wait up to 24h, showing planned deadline.
	f.at = f.at.Add(2 * time.Hour)
	v := h.viewUpdates()
	if v.GCPlannedAt.IsZero() || v.GCWaitingRuns != 0 {
		t.Fatalf("planned view: %+v", v)
	}
	if job, ok := nextJob(t, h); ok {
		t.Fatalf("auto-update started before 24h with active runs: %+v", job)
	}

	// Scenario 22: non-resumable run (Ending > 0) delays even after 24h.
	f.at = f.at.Add(24 * time.Hour)
	runs = UpdateRuns{Active: 1, Ending: 1}
	v = h.viewUpdates()
	if v.GCWaitingRuns != 1 {
		t.Fatalf("GCWaitingRuns = %d, want 1", v.GCWaitingRuns)
	}
	if job, ok := nextJob(t, h); ok {
		t.Fatalf("auto-update started while Ending > 0: %+v", job)
	}

	// Once Ending == 0 and >= 24h elapsed, auto-update runs while resumable runs continue.
	runs = UpdateRuns{Active: 2, Ending: 0}
	job, ok := nextJob(t, h)
	if !ok || job.Action != "auto-update" {
		t.Fatalf("expected auto-update after 24h with Ending=0, got %+v ok=%v", job, ok)
	}
}

func TestGCReturnedSkipsBadVersionUntilNewerOrManualRetry(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "0.2.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	h := f.h
	h.waitTime = 50 * time.Millisecond
	f.there(h)
	h.upgrades.Offers = map[string]offer{"groundcrew": {Version: "0.2.1"}}
	h.upgrades.GCSeenVersion = "0.2.1"
	h.upgrades.GCFirstSeen = f.at
	must(t, h.requestUpdate("gc-automatic", ""))

	job, ok := nextJob(t, h)
	if !ok || job.Action != "auto-update" {
		t.Fatalf("expected initial auto-update, got %+v", job)
	}
	must(t, h.Note(HelperNote{HelperJob: job, State: stepRunning}))
	must(t, h.Note(HelperNote{HelperJob: job, State: stepFailed, Text: "1 of 3 runs did not come back.", Output: "return ok"}))

	// Scenario 24: returned version 0.2.1 is skipped automatically even days later.
	v := h.viewUpdates()
	if v.GCReturned != "0.2.1" {
		t.Fatalf("GCReturned = %q, want 0.2.1", v.GCReturned)
	}
	f.at = f.at.Add(48 * time.Hour)
	if job2, ok2 := nextJob(t, h); ok2 {
		t.Fatalf("auto-update retried bad version 0.2.1: %+v", job2)
	}

	// Owner clicking "Try 0.2.1 again" (POST /api/updates/groundcrew) starts manual update.
	must(t, h.requestUpdate("groundcrew", ""))
	job3, ok3 := nextJob(t, h)
	if !ok3 || job3.Action != "update" {
		t.Fatalf("manual retry got %+v ok=%v, want update", job3, ok3)
	}
	must(t, h.Note(HelperNote{HelperJob: job3, State: stepRunning}))
	must(t, h.Note(HelperNote{HelperJob: job3, State: stepFailed, Text: "still bad"}))

	// A newer version 0.2.2 becomes eligible automatically.
	h.upgrades.Offers["groundcrew"] = offer{Version: "0.2.2"}
	h.upgrades.GCSeenVersion = "0.2.2"
	h.upgrades.GCFirstSeen = f.at
	f.at = f.at.Add(2 * time.Minute)
	job4, ok4 := nextJob(t, h)
	if !ok4 || job4.Action != "auto-update" {
		t.Fatalf("newer version 0.2.2 did not auto-update: %+v ok=%v", job4, ok4)
	}
}

func TestGCRefusedVsTemporarySignatureError(t *testing.T) {
	f := newHelperFix(t)
	f.a.Version = "0.2.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	h := f.h
	h.waitTime = 50 * time.Millisecond
	f.there(h)
	h.upgrades.Offers = map[string]offer{"groundcrew": {Version: "0.2.1"}}

	// Scenario 27: temporary check failure does NOT set GCRefused.
	must(t, h.requestUpdate("groundcrew", ""))
	job, ok := nextJob(t, h)
	if !ok || job.Action != "update" {
		t.Fatal(job)
	}
	must(t, h.Note(HelperNote{HelperJob: job, State: stepRunning}))
	must(t, h.Note(HelperNote{HelperJob: job, State: stepFailed, Text: "TEMP: cannot reach Sigstore"}))
	v := h.viewUpdates()
	if v.GCRefused != "" || !strings.Contains(v.Error, "cannot reach Sigstore") {
		t.Fatalf("TEMP error mishandled: refused=%q err=%q", v.GCRefused, v.Error)
	}

	// Scenario 25 & 31: signature refusal sets GCRefused and stops auto retries.
	must(t, h.requestUpdate("groundcrew", ""))
	job2, ok2 := nextJob(t, h)
	if !ok2 || job2.Action != "update" {
		t.Fatal(job2)
	}
	must(t, h.Note(HelperNote{HelperJob: job2, State: stepRunning}))
	must(t, h.Note(HelperNote{HelperJob: job2, State: stepFailed, Text: "REFUSED: no valid signature for release.env", Output: "expected can-can/groundcrew"}))
	v = h.viewUpdates()
	if v.GCRefused != "0.2.1" || !strings.Contains(v.GCRefusedReason, "no valid signature") {
		t.Fatalf("REFUSED mishandled: %+v", v)
	}
}

func TestGCManualBelowSkippedVersionsUnknownLinesAndLocked(t *testing.T) {
	// Scenario 29: GitHub Releases JSON skipping v0.3.0 (GC_MANUAL_BELOW=0.3.0) to v0.3.1.
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/programs.txt":
			_, _ = w.Write([]byte("groundcrew-programs 1\n"))
		case "/releases":
			fmt.Fprintf(w, `[
				{"tag_name":"v0.3.1","assets":[{"name":"release.env","browser_download_url":"%s/0.3.1.env"}]},
				{"tag_name":"v0.3.0","assets":[{"name":"release.env","browser_download_url":"%s/0.3.0.env"}]}
			]`, srv.URL, srv.URL)
		case "/0.3.1.env":
			_, _ = w.Write([]byte("GC_VERSION=0.3.1\nGC_NOTE=Patch.\n"))
		case "/0.3.0.env":
			_, _ = w.Write([]byte("GC_VERSION=0.3.0\nGC_MANUAL_BELOW=0.3.0\nGC_DECIDE_NOTE=Back up volumes first.\n"))
		case "/unknown.env":
			_, _ = w.Write([]byte("GC_VERSION=0.2.5\nGC_NEW_SETTING=1\n"))
		}
	}))
	t.Cleanup(srv.Close)

	f := newHelperFix(t)
	f.a.Version = "0.2.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	h := f.h
	h.waitTime = 50 * time.Millisecond
	h.programListURL = srv.URL + "/programs.txt"
	h.releaseListURL = srv.URL + "/releases"
	f.there(h)

	must(t, h.CheckUpdates(t.Context()))
	must(t, h.requestUpdate("gc-automatic", ""))
	v := h.viewUpdates()
	if !v.GCNeedsDecision || v.Offers["groundcrew"].ManualBelow != "0.3.0" || v.Offers["groundcrew"].DecideNote != "Back up volumes first." {
		t.Fatalf("skipped GC_MANUAL_BELOW not detected: %+v", v)
	}
	if job, ok := nextJob(t, h); ok {
		t.Fatalf("auto-update ran across GC_MANUAL_BELOW: %+v", job)
	}

	// Scenario 30: unknown field in release.env blocks automatic update.
	h.releaseListURL = srv.URL + "/unknown.env"
	f.at = f.at.Add(time.Minute)
	must(t, h.CheckUpdates(t.Context()))
	v = h.viewUpdates()
	if !v.GCNeedsDecision || !v.Offers["groundcrew"].Unknown {
		t.Fatalf("unknown release.env field not detected: %+v", v)
	}
	if job, ok := nextJob(t, h); ok {
		t.Fatalf("auto-update ran with unknown field: %+v", job)
	}

	// Scenario 34: locked store defers automatic update until unlocked.
	locked := true
	h.Locked = func() bool { return locked }
	h.upgrades.Offers["groundcrew"] = offer{Version: "0.2.6"}
	h.upgrades.GCSeenVersion = "0.2.6"
	h.upgrades.GCFirstSeen = f.at
	if job, ok := nextJob(t, h); ok {
		t.Fatalf("auto-update ran while locked: %+v", job)
	}
	locked = false
	if job, ok := nextJob(t, h); !ok || job.Action != "auto-update" {
		t.Fatalf("auto-update did not run after unlock: %+v ok=%v", job, ok)
	}
}

// autoRelease is a helper with Automatic on for Groundcrew 0.2.0, and a server that offers
// the releases of a map (path to body; no entry: 503). The clock of the helper is separate:
// an automatic update starts at most one time in a minute.
func autoRelease(t *testing.T, files map[string]string) (f *helperFix, srv *httptest.Server, clock *atomic.Int64, mu *sync.Mutex) {
	t.Helper()
	mu = &sync.Mutex{}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/programs.txt" {
			_, _ = w.Write([]byte("groundcrew-programs 1\n"))
			return
		}
		mu.Lock()
		body, ok := files[r.URL.Path]
		mu.Unlock()
		if !ok {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(strings.ReplaceAll(body, "SERVER", "http://"+r.Host)))
	}))
	t.Cleanup(srv.Close)
	f = newHelperFix(t)
	f.a.Version = "0.2.0"
	f.a.Commands = NewCommands("groundcrew", f.a.Version)
	clock = &atomic.Int64{}
	clock.Store(f.at.UnixNano())
	f.h.Now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	f.h.waitTime = 20 * time.Millisecond
	f.h.programListURL = srv.URL + "/programs.txt"
	f.h.releaseListURL = srv.URL + "/releases"
	f.there(f.h)
	must(t, f.h.requestUpdate("gc-automatic", ""))
	return f, srv, clock, mu
}

const oneRelease = `[{"tag_name":"v0.2.1","assets":[{"name":"release.env","browser_download_url":"SERVER/0.2.1.env"}]}]`

// A temporary failure of the signature check starts again by itself, soon and then less
// often, although each read of the release list in between succeeds. A signature that is
// wrong stops at once.
func TestSignatureCheckRetriesByItself(t *testing.T) {
	f, _, clock, _ := autoRelease(t, map[string]string{"/releases": oneRelease, "/0.2.1.env": "GC_VERSION=0.2.1\n"})
	h := f.h
	h.checkInterval = 24 * time.Hour
	h.retryDelays = []time.Duration{30 * time.Millisecond, 120 * time.Millisecond, 480 * time.Millisecond}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	loop := make(chan struct{})
	go func() {
		defer close(loop)
		h.RunUpdates(ctx)
	}()
	defer func() { cancel(); <-loop }()

	var failed time.Time
	for try := 0; try <= len(h.retryDelays); try++ {
		var job HelperJob
		for ok := false; !ok; {
			if ctx.Err() != nil {
				t.Fatalf("the signature check did not start again after %d temporary failures: %+v", try, h.viewUpdates())
			}
			job, ok = h.Next(ctx)
		}
		if job.Action != "auto-update" {
			t.Fatalf("try %d: job %+v", try, job)
		}
		// A timer is never early. So a delay that started again from the first one shows here.
		if try > 0 {
			if gap := time.Since(failed); gap < h.retryDelays[try-1] {
				t.Fatalf("try %d came after %s, want at least %s", try, gap, h.retryDelays[try-1])
			}
		}
		clock.Add(int64(2 * time.Minute))
		must(t, h.Note(HelperNote{HelperJob: job, State: stepRunning, Text: "Checking the signature"}))
		failed = time.Now()
		if try < len(h.retryDelays) {
			must(t, h.Note(HelperNote{HelperJob: job, State: stepFailed, Text: "TEMP: temporary check failure: cannot reach Sigstore"}))
			if v := h.viewUpdates(); v.GCRefused != "" || v.GCReturned != "" {
				t.Fatalf("a temporary failure is not a refusal: %+v", v)
			}
			continue
		}
		must(t, h.Note(HelperNote{HelperJob: job, State: stepFailed, Text: "REFUSED: signature refused: another workflow"}))
	}

	if v := h.viewUpdates(); v.GCRefused != "0.2.1" || v.Error != "" {
		t.Fatalf("after a wrong signature: %+v", v)
	}
	if d := h.nextCheckDelay(); d != 24*time.Hour {
		t.Fatalf("a wrong signature must not start a quick retry: next check in %s", d)
	}
	clock.Add(int64(48 * time.Hour))
	if job, ok := h.Next(noWait()); ok {
		t.Fatalf("a wrong signature was tried again: %+v", job)
	}
}

// The broker can offer a release that gc-verify does not install by itself. Here the broker
// cannot read a skipped release that needs a person, or the signed release is not newer.
// Automatic must not ask again each minute.
func TestVerifierAnswerStopsAutomaticForThisVersion(t *testing.T) {
	for _, tt := range []struct {
		answer string
		decide bool
	}{
		{"DECIDE: requires owner decision: version 0.3.1 requires your decision before updating from 0.2.0: Make a backup first.", true},
		{"NOUPDATE: version is not newer: 0.2.0 is not newer than 0.2.0", false},
	} {
		t.Run(strings.Split(tt.answer, ":")[0], func(t *testing.T) {
			files := map[string]string{
				"/releases": `[{"tag_name":"v0.3.1","assets":[{"name":"release.env","browser_download_url":"SERVER/0.3.1.env"}]},
					{"tag_name":"v0.3.0","assets":[{"name":"release.env","browser_download_url":"SERVER/0.3.0.env"}]}]`,
				"/0.3.1.env": "GC_VERSION=0.3.1\n", // and 0.3.0.env gives 503
			}
			f, _, clock, mu := autoRelease(t, files)
			h := f.h
			must(t, h.CheckUpdates(t.Context()))
			none := func(when string) {
				t.Helper()
				clock.Add(int64(2 * time.Minute))
				if job, ok := h.Next(noWait()); ok {
					t.Fatalf("%s: started again by itself: %+v", when, job)
				}
			}
			answer := func(when, action string) {
				t.Helper()
				if action == "auto-update" { // the job of a click is lost after a minute
					clock.Add(int64(2 * time.Minute))
				}
				job, ok := nextJob(t, h)
				if !ok || job.Action != action {
					t.Fatalf("%s: job %+v, want %s", when, job, action)
				}
				must(t, h.Note(HelperNote{HelperJob: job, State: stepRunning}))
				must(t, h.Note(HelperNote{HelperJob: job, State: stepFailed, Text: tt.answer}))
			}

			answer("the first time", "auto-update")
			none("two minutes later")
			clock.Add(int64(48 * time.Hour))
			_, err := h.runOneCheck(t.Context(), false)
			must(t, err)
			none("after a daily check with the same version")

			v := h.viewUpdates()
			if v.GCNeedsDecision != tt.decide || !v.GCPlannedAt.IsZero() || v.GCRefused != "" || v.GCReturned != "" || v.Error != "" {
				t.Fatalf("the page: %+v", v)
			}
			if tt.decide && !strings.Contains(v.Offers["groundcrew"].DecideNote, "Make a backup first.") {
				t.Fatalf("the page does not say what to do: %+v", v.Offers["groundcrew"])
			}

			now := h.Now
			h = f.again()
			h.Now, h.waitTime = now, 20*time.Millisecond
			h.programListURL, h.releaseListURL = f.h.programListURL, f.h.releaseListURL
			none("after a new start of the broker")

			must(t, h.CheckUpdates(t.Context()))
			answer("after Check again", "auto-update")
			none("after Check again and the same answer")

			must(t, h.requestUpdate("groundcrew", ""))
			answer("after Update Groundcrew", "update")
			none("after Update Groundcrew and the same answer")

			mu.Lock()
			files["/releases"] = `[{"tag_name":"v0.3.2","assets":[{"name":"release.env","browser_download_url":"SERVER/0.3.2.env"}]}]`
			files["/0.3.2.env"] = "GC_VERSION=0.3.2\n"
			mu.Unlock()
			_, err = h.runOneCheck(t.Context(), false)
			must(t, err)
			answer("with a newer version", "auto-update")
		})
	}
}

// A click and a newer version start the waits after a failed signature check again. A good
// read of the release list alone does not.
func TestSignatureCheckWaitStartsAgain(t *testing.T) {
	files := map[string]string{"/releases": oneRelease, "/0.2.1.env": "GC_VERSION=0.2.1\n"}
	f, _, clock, mu := autoRelease(t, files)
	h := f.h
	read := func(manual bool) {
		t.Helper()
		clock.Add(int64(2 * time.Minute))
		if _, err := h.runOneCheck(t.Context(), manual); err != nil {
			t.Fatal(err)
		}
	}
	fail := func(want time.Duration) {
		t.Helper()
		clock.Add(int64(2 * time.Minute))
		job, ok := nextJob(t, h)
		if !ok {
			t.Fatal("no automatic update")
		}
		must(t, h.Note(HelperNote{HelperJob: job, State: stepFailed, Text: "TEMP: no network"}))
		if got := h.nextCheckDelay(); got != want {
			t.Fatalf("the next check comes in %s, want %s", got, want)
		}
	}
	read(false)
	fail(time.Minute)
	read(false)
	fail(5 * time.Minute)
	read(false)
	if got := h.nextCheckDelay(); got != 24*time.Hour {
		t.Fatalf("after a good read the next one comes in %s", got)
	}
	fail(15 * time.Minute)
	read(true) // Check again
	fail(time.Minute)
	read(false)
	fail(5 * time.Minute)
	must(t, h.requestUpdate("gc-automatic", ""))
	if got := h.nextCheckDelay(); got != time.Minute {
		t.Fatalf("after a click the next check comes in %s", got)
	}
	read(false)
	fail(time.Minute)
	read(false)
	fail(5 * time.Minute)
	mu.Lock()
	files["/releases"] = strings.ReplaceAll(oneRelease, "0.2.1", "0.2.2")
	files["/0.2.2.env"] = "GC_VERSION=0.2.2\n"
	mu.Unlock()
	read(false)
	fail(time.Minute)
}
