package multica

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

func TestMulticaStatus(t *testing.T) {
	cases := []struct {
		name, body, want string
		code             int
		wantErr          bool
	}{
		{"builtin done", `{"status":"done","status_category":"done"}`, "done", 200, false},
		{"builtin todo", `{"status":"todo","status_category":"todo"}`, "todo", 200, false},
		{"custom closed", `{"status":"wontfix","status_category":"cancelled"}`, "cancelled", 200, false},
		{"no category", `{"status":"done"}`, "done", 200, false},
		{"empty status", `{}`, "", 200, true},
		{"not found", `{"error":"x"}`, "", 404, true},
		{"bad json", `nope`, "", 200, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/issues/is-1" || r.Header.Get("Authorization") != "Bearer mul_secret" || r.Header.Get("X-Workspace-ID") != "ws-1" {
					t.Errorf("request %s %v", r.URL.Path, r.Header)
				}
				w.WriteHeader(c.code)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			cl := fixedMultica(srv.URL, "mul_secret")
			got, err := cl.Status(context.Background(), "ws-1", "is-1")
			if (err != nil) != c.wantErr || got != c.want {
				t.Fatalf("got %q err %v", got, err)
			}
			if err != nil && strings.Contains(err.Error(), "mul_secret") {
				t.Fatal("error leaks the token")
			}
		})
	}
}

func TestMulticaWakeIssue(t *testing.T) {
	t.Run("creates and triggers without deleting", func(t *testing.T) {
		var calls []string
		var gotCreate map[string]any
		var gotTrigger string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, r.Method+" "+r.URL.Path)
			if r.Header.Get("Authorization") != "Bearer mul_secret" || r.Header.Get("X-Workspace-ID") != "ws-1" || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("headers %v", r.Header)
			}
			body, _ := io.ReadAll(r.Body)
			switch r.URL.Path {
			case "/api/issues/is-1/wakeups":
				if err := json.Unmarshal(body, &gotCreate); err != nil {
					t.Errorf("create json: %v", err)
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"wk-42"}`))
			case "/api/issues/is-1/wakeups/wk-42/trigger":
				gotTrigger = strings.TrimSpace(string(body))
				w.WriteHeader(http.StatusNoContent)
			default:
				t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		cl := fixedMultica(srv.URL, "mul_secret")
		if err := cl.WakeIssue(context.Background(), "ws-1", "is-1", "ag-9", "jobs done"); err != nil {
			t.Fatalf("WakeIssue: %v", err)
		}
		wantCalls := []string{"POST /api/issues/is-1/wakeups", "POST /api/issues/is-1/wakeups/wk-42/trigger"}
		if !reflect.DeepEqual(calls, wantCalls) {
			t.Fatalf("calls %v, want %v", calls, wantCalls)
		}
		wantBody := map[string]any{
			"agent_id":           "ag-9",
			"event_types":        []any{"issue.metadata_changed"},
			"expires_in_seconds": float64(300),
			"instruction":        "jobs done",
			"kind":               "event",
			"mode":               "once",
			"timezone":           "UTC",
		}
		if !reflect.DeepEqual(gotCreate, wantBody) {
			t.Fatalf("create body %#v, want %#v", gotCreate, wantBody)
		}
		if gotTrigger != "{}" {
			t.Fatalf("trigger body %q, want {}", gotTrigger)
		}
	})

	cases := []struct {
		name        string
		createCode  int
		createBody  string
		triggerCode int
	}{
		{"create HTTP error", 500, `{"error":"mul_secret boom"}`, 200},
		{"create bad json", 201, `not-json`, 200},
		{"create empty id", 201, `{}`, 200},
		{"trigger HTTP error", 201, `{"id":"wk-1"}`, 502},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/wakeups") {
					w.WriteHeader(c.createCode)
					_, _ = w.Write([]byte(c.createBody))
					return
				}
				w.WriteHeader(c.triggerCode)
			}))
			defer srv.Close()
			cl := fixedMultica(srv.URL, "mul_secret")
			err := cl.WakeIssue(context.Background(), "ws-1", "is-1", "ag-1", "hi")
			if err == nil {
				t.Fatal("want error")
			}
			if strings.Contains(err.Error(), "mul_secret") {
				t.Fatalf("error leaks PAT: %v", err)
			}
		})
	}
}

// fakeWakeupServer refuses what the create-wakeup handler of multica v0.14.1
// refuses (server/internal/handler/issue_wakeup.go:209-213 and
// server/internal/service/issue_wakeup.go:121-123) with the same HTTP 400.
func fakeWakeupServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/wakeups") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var in struct {
			AgentID          string   `json:"agent_id"`
			EventTypes       []string `json:"event_types"`
			ExpiresInSeconds int      `json:"expires_in_seconds"`
			Instruction      string   `json:"instruction"`
			Kind             string   `json:"kind"`
			Mode             string   `json:"mode"`
			Timezone         string   `json:"timezone"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid wakeup body"}`))
			return
		}
		if n := len(strings.TrimSpace(in.Instruction)); n == 0 || n > 12000 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid wakeup input: instruction must contain 1–12000 bytes"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"wk-1"}`))
	}))
}

// An instruction of the largest size (12000 bytes, from the broker) must be
// accepted, also when each byte is one that JSON writes as more than one byte.
func TestMulticaWakeIssueLargestInstruction(t *testing.T) {
	for _, ch := range []string{"a", "<", "&", `"`, `\`, "\n", "é"} {
		t.Run(ch, func(t *testing.T) {
			srv := fakeWakeupServer()
			defer srv.Close()
			inst := "x" + strings.Repeat(ch, (12000-2)/len(ch)) + "x"
			if err := fixedMultica(srv.URL, "mul_secret").WakeIssue(context.Background(), "ws-1", "is-1", "ag-1", inst); err != nil {
				t.Fatalf("WakeIssue with %d bytes of %q: %v", len(inst), ch, err)
			}
		})
	}
}

// The error of a refused request shows the start of the response body, on one
// line, and never the PAT.
func TestMulticaPostErrorShowsBody(t *testing.T) {
	cases := []struct {
		name, body string
		code       int
		want       string
	}{
		{"reason of a 400", `{"error":"invalid wakeup input: instruction must contain 1–12000 bytes"}`, 400, `multica: create wakeup: HTTP 400: {"error":"invalid wakeup input: instruction must contain 1–12000 bytes"}`},
		{"empty body", "", 400, "multica: create wakeup: HTTP 400"},
		{"body with the PAT", "bad token mul_secret", 401, "multica: create wakeup: HTTP 401: bad token [REDACTED]"},
		{"body of more than one line", "line 1\r\n\tline 2\x00\n", 500, "multica: create wakeup: HTTP 500: line 1 line 2"},
		{"long body", strings.Repeat("é", 5000), 502, "multica: create wakeup: HTTP 502: " + strings.Repeat("é", 100) + "…"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.code)
				_, _ = w.Write([]byte(c.body))
			}))
			defer srv.Close()
			err := fixedMultica(srv.URL, "mul_secret").WakeIssue(context.Background(), "ws-1", "is-1", "ag-1", "hi")
			if err == nil || err.Error() != c.want {
				t.Fatalf("error %q, want %q", err, c.want)
			}
		})
	}
}

func TestMulticaAgentsAndRuntimes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mul_secret" {
			t.Errorf("auth header: %q", r.Header.Get("Authorization"))
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/workspaces":
			if r.Header.Get("X-Workspace-ID") != "" {
				t.Errorf("unexpected workspace header on ListWorkspaces: %q", r.Header.Get("X-Workspace-ID"))
			}
			_, _ = w.Write([]byte(`[{"id":"ws-1","slug":"test","name":"Test"}]`))
		case "GET /api/runtimes":
			if r.Header.Get("X-Workspace-ID") != "ws-1" {
				t.Errorf("workspace header: %q", r.Header.Get("X-Workspace-ID"))
			}
			_, _ = w.Write([]byte(`[{"id":"rt-1","provider":"claude","status":"online","visibility":"private"}]`))
		case "GET /api/agents":
			_, _ = w.Write([]byte(`[{"id":"ag-1","workspace_id":"ws-1","name":"Mia","runtime_id":"rt-1","model":"claude-opus-5-5","thinking_level":"high","service_tier":""}]`))
		case "GET /api/agents/ag-1":
			_, _ = w.Write([]byte(`{"id":"ag-1","workspace_id":"ws-1","name":"Mia","runtime_id":"rt-1","model":"claude-opus-5-5","thinking_level":"high","service_tier":""}`))
		case "PUT /api/agents/ag-1":
			body, _ := io.ReadAll(r.Body)
			var raw map[string]any
			if err := json.Unmarshal(body, &raw); err != nil {
				t.Fatalf("bad body: %v", err)
			}
			for _, k := range []string{"runtime_id", "model", "thinking_level", "service_tier"} {
				if _, ok := raw[k]; !ok {
					t.Errorf("missing explicit key %q in PUT body: %s", k, body)
				}
			}
			if raw["thinking_level"] != "" || raw["model"] != "gemini-4-neon-high" || raw["runtime_id"] != "rt-2" {
				t.Errorf("unexpected PUT body: %s", body)
			}
			_, _ = w.Write([]byte(`{"id":"ag-1","workspace_id":"ws-1","name":"Mia","runtime_id":"rt-2","model":"gemini-4-neon-high","thinking_level":"","service_tier":""}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cl := fixedMultica(srv.URL, "mul_secret")
	ctx := context.Background()

	wss, err := cl.ListWorkspaces(ctx)
	if err != nil || len(wss) != 1 || wss[0].Slug != "test" {
		t.Fatalf("ListWorkspaces: %+v err=%v", wss, err)
	}
	rts, err := cl.ListRuntimes(ctx, "ws-1")
	if err != nil || len(rts) != 1 || rts[0].Provider != "claude" {
		t.Fatalf("ListRuntimes: %+v err=%v", rts, err)
	}
	ags, err := cl.ListAgents(ctx, "ws-1")
	if err != nil || len(ags) != 1 || ags[0].Name != "Mia" {
		t.Fatalf("ListAgents: %+v err=%v", ags, err)
	}
	ag, err := cl.GetAgent(ctx, "ws-1", "ag-1")
	if err != nil || ag.Model != "claude-opus-5-5" {
		t.Fatalf("GetAgent: %+v err=%v", ag, err)
	}
	upd, err := cl.UpdateAgentRuntime(ctx, "ws-1", "ag-1", AgentRuntimeUpdate{
		RuntimeID:     "rt-2",
		Model:         "gemini-4-neon-high",
		ThinkingLevel: "",
		ServiceTier:   "",
	})
	if err != nil || upd.RuntimeID != "rt-2" || upd.ThinkingLevel != "" {
		t.Fatalf("UpdateAgentRuntime: %+v err=%v", upd, err)
	}
}

// A redirect turns a write into a GET (301), or sends it with its body and the
// token to a different place (307). The client refuses both.
func TestMulticaWriteRefusesRedirects(t *testing.T) {
	for _, code := range []int{301, 302, 303, 307, 308} {
		var reqs []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqs = append(reqs, r.Method+" "+r.URL.Path)
			http.Redirect(w, r, "/moved", code)
		}))
		c := fixedMultica(srv.URL, "mul_secret")
		ctx := context.Background()
		for name, write := range map[string]func() error{
			"remove skill":  func() error { return c.RemoveAgentSkill(ctx, "w1", "ada", "k1") },
			"create wakeup": func() error { return c.WakeIssue(ctx, "w1", "i1", "ada", "go on") },
		} {
			reqs = nil
			if err := write(); err == nil || !strings.HasPrefix(err.Error(), fmt.Sprintf("multica: %s: HTTP %d", name, code)) {
				t.Errorf("%d, %s: %v", code, name, err)
			}
			if len(reqs) != 1 || strings.Contains(reqs[0], "moved") {
				t.Errorf("%d, %s: requests %q", code, name, reqs)
			}
		}
		srv.Close()
	}
}

// A read follows a redirect only to the same host name, and never from https
// to http.
func TestMulticaReadRedirects(t *testing.T) {
	var got []string // the tokens that came to the end of the redirect
	end := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, bearer(r))
		_, _ = io.WriteString(w, `{"status":"todo"}`)
	})
	plain, secure := httptest.NewServer(end), httptest.NewTLSServer(end)
	defer plain.Close()
	defer secure.Close()
	to := ""
	from := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to == "" { // a circle
			http.Redirect(w, r, r.URL.Path, http.StatusFound)
			return
		}
		http.Redirect(w, r, to+r.URL.Path, http.StatusFound)
	})
	http1, https1 := httptest.NewServer(from), httptest.NewTLSServer(from)
	defer http1.Close()
	defer https1.Close()
	other := strings.Replace(plain.URL, "127.0.0.1", "localhost", 1)
	for name, c := range map[string]struct {
		start, to string
		ok        bool
	}{
		"same host":      {http1.URL, plain.URL, true},
		"http to https":  {http1.URL, secure.URL, true},
		"https to https": {https1.URL, secure.URL, true},
		"different host": {http1.URL, other, false},
		"https to http":  {https1.URL, plain.URL, false},
		"circle":         {http1.URL, "", false},
	} {
		got, to = nil, c.to
		m := fixedMultica(c.start, "mul_secret")
		m.HTTP.Transport = secure.Client().Transport // it knows the certificate of the test servers
		st, err := m.Status(context.Background(), "w1", "i1")
		if c.ok && (err != nil || st != "todo" || len(got) != 1 || got[0] != "mul_secret") {
			t.Errorf("%s: %q %v, requests %q", name, st, err, got)
		}
		if !c.ok && (err == nil || err.Error() != "multica: issue status: HTTP 302" || len(got) != 0) {
			t.Errorf("%s: %q %v, requests %q", name, st, err, got)
		}
	}
}

func TestMulticaCancelTask(t *testing.T) {
	status, got := http.StatusOK, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.EscapedPath() + " " + r.Header.Get("X-Workspace-ID") + " " + r.Header.Get("Authorization")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"id":"t/1","status":"cancelled"}`))
	}))
	defer srv.Close()
	c := fixedMultica(srv.URL, "mul_secret")
	if err := c.CancelTask(context.Background(), "ws-1", "t/1"); err != nil {
		t.Fatal(err)
	}
	if want := "POST /api/tasks/t%2F1/cancel ws-1 Bearer mul_secret"; got != want {
		t.Fatalf("request %q, want %q", got, want)
	}
	status = http.StatusNotFound
	if err := c.CancelTask(context.Background(), "ws-1", "t1"); err == nil || strings.Contains(err.Error(), "mul_secret") {
		t.Fatalf("error %v", err)
	}
}

func TestMulticaPersonReplied(t *testing.T) {
	since := time.Date(2026, 12, 24, 1, 2, 3, 4000, time.UTC)
	body, got := "[]", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.EscapedPath() + " " + r.URL.Query().Get("since") + " " + r.Header.Get("X-Workspace-ID")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := fixedMultica(srv.URL, "mul_secret")
	one := func(author, typ, at, more string) string {
		return `[{"author_type":"` + author + `","type":"` + typ + `","created_at":"` + at + `"` + more + `}]`
	}
	const later, before = "2026-12-24T01:03:00.5Z", "2026-12-24T01:00:00Z"
	for _, x := range []struct {
		body string
		want bool
	}{
		{"[]", false},
		{one("member", "comment", later, ""), true},
		{one("agent", "comment", later, ""), false},
		{one("system", "comment", later, ""), false},
		{one("member", "system", later, ""), false},
		{one("member", "comment", before, ""), false},
		{one("member", "comment", later, `,"deleted_at":"2026-12-24T02:00:00Z"`), false},
	} {
		body = x.body
		ok, err := c.PersonReplied(context.Background(), "ws-1", "i/1", since)
		if err != nil || ok != x.want {
			t.Errorf("%s: got %v %v", x.body, ok, err)
		}
	}
	if want := "GET /api/issues/i%2F1/comments 2026-12-24T01:02:03.000004Z ws-1"; got != want {
		t.Errorf("request %q, want %q", got, want)
	}
	body = "x"
	if _, err := c.PersonReplied(context.Background(), "ws-1", "i1", since); err == nil {
		t.Error("bad JSON: want an error")
	}
}
