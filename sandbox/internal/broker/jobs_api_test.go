package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

func TestNetworkPolicyAllowsJobPort(t *testing.T) {
	p := NetworkPolicyFor("http://192.168.215.1:18080", "claude", "http://192.168.215.1:18081")
	if p.Egress[0].Target != "192.168.215.1" || !reflect.DeepEqual(p.Egress[0].Ports, []int{18080, 18081}) {
		t.Fatalf("first rule %+v", p.Egress[0])
	}
	p = NetworkPolicyFor("http://192.168.215.1:18080", "claude", "")
	if !reflect.DeepEqual(p.Egress[0].Ports, []int{18080}) {
		t.Fatalf("no jobs URL: %+v", p.Egress[0])
	}
}

func TestJobAgentRunGetsTokenUntilEndRun(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	m.cfg.JobsURL = "http://192.168.215.1:18081"
	m.Jobs = &JobService{}
	m.JobAgents = AgentSet([]string{"My Agent"})

	// A run of an agent that is not a job agent gets a token for the sandbox
	// API, but that token cannot send a macOS job.
	env := runEnv(t, m, fs, "Other")
	other := regexp.MustCompile(`GC_JOBS_TOKEN='([0-9a-f]+)'`).FindStringSubmatch(env)
	if other == nil {
		t.Fatalf("no sandbox API token:\n%s", env)
	}
	if g, err := m.Jobs.GrantOf(other[1]); err != nil || !g.NoMacOS {
		t.Fatalf("grant of an agent that is not a job agent: %+v %v", g, err)
	}
	// The answer names the two places where the owner can add the agent.
	var je *JobError
	if _, err := m.Jobs.Submit(other[1], testSpec, nil); !errors.As(err, &je) || je.Status != 403 ||
		!strings.Contains(err.Error(), "a Mac on the page Machines of the portal") || !strings.Contains(err.Error(), "GC_MACOS_JOB_AGENTS in .env") {
		t.Fatalf("a job of an agent that cannot send jobs: %v", err)
	}
	r := req("/work/ws/a/b/workdir")
	r.AgentName = "My Agent"
	run, err := m.StartRun(context.Background(), r)
	must(t, err)
	env = fs.uploads[len(fs.uploads)-1].data
	if !strings.Contains(env, "GC_JOBS_URL='http://192.168.215.1:18081'") {
		t.Fatalf("no GC_JOBS_URL:\n%s", env)
	}
	tok := regexp.MustCompile(`GC_JOBS_TOKEN='([0-9a-f]+)'`).FindStringSubmatch(env)
	if tok == nil {
		t.Fatalf("no GC_JOBS_TOKEN:\n%s", env)
	}
	// The env file is valid sh with the token in it.
	out, err := exec.Command("sh", "-c", `set -a; . "$0"; printf %s "$GC_JOBS_TOKEN"`, writeTemp(t, env)).CombinedOutput()
	if err != nil || string(out) != tok[1] {
		t.Fatalf("sourced token %q err %v", out, err)
	}
	if _, err := m.Jobs.List(tok[1]); err != nil {
		t.Fatalf("token not valid while the run is active: %v", err)
	}
	if g, _ := m.Jobs.GrantOf(tok[1]); g.NoMacOS {
		t.Fatal("the job agent cannot send macOS jobs")
	}
	m.EndRun(run.ID)
	if _, err := m.Jobs.List(tok[1]); err == nil {
		t.Fatal("token still valid after EndRun")
	}
}

func TestJobsAPI(t *testing.T) {
	s, be, _, grant := jobFixture(t)
	s.Platforms = NewPlatforms(newFakeWaker()) // an issue run with a wake-up: the poll guard is on
	tok := s.Grant(grant("i1"))
	srv := httptest.NewServer(JobsHandler(s))
	defer srv.Close()

	submit := func(token string, sp JobSpec, patch []byte) (*http.Response, map[string]any) {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		js, _ := json.Marshal(sp)
		_ = mw.WriteField("spec", string(js))
		if patch != nil {
			fw, _ := mw.CreateFormFile("patch", "p.diff")
			_, _ = fw.Write(patch)
		}
		mw.Close()
		rq, _ := http.NewRequest("POST", srv.URL+"/v1/jobs", &b)
		rq.Header.Set("Content-Type", mw.FormDataContentType())
		rq.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		defer resp.Body.Close()
		var v map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&v)
		return resp, v
	}
	get := func(token, path string) (*http.Response, map[string]any) {
		rq, _ := http.NewRequest("GET", srv.URL+path, nil)
		rq.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		defer resp.Body.Close()
		var v map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&v)
		return resp, v
	}

	if resp, _ := submit("bad", testSpec, nil); resp.StatusCode != 401 {
		t.Fatalf("bad token: %d", resp.StatusCode)
	}
	bad := testSpec
	bad.Artifacts = []string{"../x"}
	if resp, v := submit(tok, bad, nil); resp.StatusCode != 400 || !strings.Contains(v["error"].(string), "artifact") {
		t.Fatalf("bad artifact: %d %v", resp.StatusCode, v)
	}
	resp, v := submit(tok, testSpec, []byte("diff"))
	if resp.StatusCode != 201 || v["state"] != JobQueued && v["state"] != JobRunning {
		t.Fatalf("submit: %d %v", resp.StatusCode, v)
	}
	id := v["id"].(string)
	waitStarted(t, be)

	// ?wait=N (N > 0) is rejected with HTTP 400 (async-only).
	resp, v = get(tok, "/v1/jobs/"+id+"?wait=1")
	if resp.StatusCode != 400 || !strings.Contains(v["error"].(string), "async-only") {
		t.Fatalf("wait=1: want 400 async-only, got %d %v", resp.StatusCode, v)
	}

	// Anti-polling guard: allow up to 5 status/list calls per run token while active, 6th+ returns 429.
	for i := range 3 {
		resp, v = get(tok, "/v1/jobs/"+id)
		if resp.StatusCode != 200 || v["state"] != JobRunning {
			t.Fatalf("status poll %d: %d %v", i+1, resp.StatusCode, v)
		}
	}
	for i := range 2 {
		rq, _ := http.NewRequest("GET", srv.URL+"/v1/jobs", nil)
		rq.Header.Set("Authorization", "Bearer "+tok)
		lr, err := http.DefaultClient.Do(rq)
		must(t, err)
		lr.Body.Close()
		if lr.StatusCode != 200 {
			t.Fatalf("list poll %d: %d", i+4, lr.StatusCode)
		}
	}
	// 6th call (status) -> 429
	resp, v = get(tok, "/v1/jobs/"+id)
	if resp.StatusCode != 429 || !strings.Contains(v["error"].(string), "async-only") {
		t.Fatalf("6th poll (status): want 429 async-only, got %d %v", resp.StatusCode, v)
	}
	// 7th call (list) -> 429
	resp, v = get(tok, "/v1/jobs")
	if resp.StatusCode != 429 || !strings.Contains(v["error"].(string), "async-only") {
		t.Fatalf("7th poll (list): want 429 async-only, got %d %v", resp.StatusCode, v)
	}
	// ?wait=0 still counts as status and returns 429 once limit reached.
	resp, v = get(tok, "/v1/jobs/"+id+"?wait=0")
	if resp.StatusCode != 429 {
		t.Fatalf("wait=0 after limit: want 429, got %d %v", resp.StatusCode, v)
	}
	// A fresh run token starts with its own counter.
	tokFresh := s.Grant(grant("i1"))
	if resp, v = get(tokFresh, "/v1/jobs/"+id); resp.StatusCode != 200 || v["state"] != JobRunning {
		t.Fatalf("fresh token status: %d %v", resp.StatusCode, v)
	}

	// Finish the job: once 0 active jobs remain, status/list succeed even on the previously throttled token.
	be.ch(id) <- 0
	_, err := s.Wait(context.Background(), tok, id, 2*time.Second)
	must(t, err)
	resp, v = get(tok, "/v1/jobs/"+id)
	if resp.StatusCode != 200 || v["state"] != JobPassed {
		t.Fatalf("after end: %d %v", resp.StatusCode, v)
	}
	if resp, _ := get(tok, "/v1/jobs/ffffffffffffffff"); resp.StatusCode != 404 {
		t.Fatalf("unknown job: %d", resp.StatusCode)
	}
	rq, _ := http.NewRequest("GET", srv.URL+"/v1/jobs", nil)
	rq.Header.Set("Authorization", "Bearer "+tok)
	lr, err := http.DefaultClient.Do(rq)
	must(t, err)
	var list []Job
	must(t, json.NewDecoder(lr.Body).Decode(&list))
	lr.Body.Close()
	if len(list) != 1 || list[0].ID != id {
		t.Fatalf("list %+v", list)
	}
	_ = wire.ProgramClaude
}

// A caller with no good token cannot make the broker read a large request, or wait for one.
func TestTheJobAPILooksAtTheTokenFirst(t *testing.T) {
	s, _, _, _ := jobFixture(t)
	srv := httptest.NewServer(JobsHandler(s))
	defer srv.Close()
	body, end := io.Pipe() // the request never ends by itself
	defer end.Close()
	rq, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/jobs", body)
	must(t, err)
	rq.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	rq.Header.Set("Authorization", "Bearer wrong")
	go func() { _, _ = io.WriteString(end, "--x\r\nContent-Disposition: form-data; name=\"spec\"\r\n\r\n") }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	resp, err := http.DefaultClient.Do(rq.WithContext(ctx))
	if err != nil {
		t.Fatalf("no answer before the end of the request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", resp.StatusCode)
	}
}
