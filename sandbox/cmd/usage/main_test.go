package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)

const sample = `{"providers":[
 {"name":"claude","known":true,"limited":false,"windows":[{"name":"5 hours","used_percent":26.4,"resets":"2026-12-19T11:05:00Z"},{"name":"7 days","used_percent":21,"resets":"2026-12-22T06:00:00Z"}],"checked":"2026-12-19T07:48:00Z"},
 {"name":"codex","known":true,"limited":true,"windows":[{"name":"5 hours","used_percent":100,"resets":"0001-01-01T00:00:00Z"}],"checked":"2026-12-19T07:58:00Z"},
 {"name":"antigravity","known":true,"limited":false,"windows":[{"group":"neon","name":"day","used_percent":12,"resets":"0001-01-01T00:00:00Z"}],"checked":"2026-12-19T07:59:00Z","error":"HTTP 500"},
 {"name":"grok","known":false,"limited":false,"windows":[]}]}`

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestTextLines(t *testing.T) {
	var out, errb bytes.Buffer
	if c := run(nil, env(map[string]string{"USAGE_TEST_JSON": sample}), now, &out, &errb); c != 0 {
		t.Fatalf("exit %d: %s", c, errb.String())
	}
	want := []string{
		"claude       ok       5 hours 26% (resets in 3h 5m); 7 days 21% (resets in 2d 22h);",
		"codex        LIMITED  5 hours 100%;",
		"antigravity  ok       neon day 12%; last check failed: HTTP 500",
		"grok         unknown ",
		"oldest value: 12m ago",
	}
	got := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(got) != len(want) {
		t.Fatalf("lines: %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d:\n got %q\nwant %q", i, got[i], want[i])
		}
	}
}

func TestTestJSONMakesNoRequest(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer srv.Close()
	var out, errb bytes.Buffer
	c := run([]string{"--json"}, env(map[string]string{"USAGE_TEST_JSON": `{"providers":[]}`, "GC_JOBS_URL": srv.URL, "GC_JOBS_TOKEN": "t"}), now, &out, &errb)
	if c != 0 || hit || strings.TrimSpace(out.String()) != `{"providers":[]}` {
		t.Fatalf("exit %d, request %v, out %q", c, hit, out.String())
	}
}

func TestBrokerRequestAndRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/usage" || r.Header.Get("Authorization") != "Bearer good" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"no such token"}`))
			return
		}
		_, _ = w.Write([]byte(sample))
	}))
	defer srv.Close()
	var out, errb bytes.Buffer
	if c := run(nil, env(map[string]string{"GC_JOBS_URL": srv.URL + "/", "GC_JOBS_TOKEN": "good"}), now, &out, &errb); c != 0 || !strings.Contains(out.String(), "claude       ok") {
		t.Fatalf("exit %d, out %q, err %q", c, out.String(), errb.String())
	}
	out.Reset()
	if c := run(nil, env(map[string]string{"GC_JOBS_URL": srv.URL, "GC_JOBS_TOKEN": "bad"}), now, &out, &errb); c != 3 || out.Len() != 0 || !strings.Contains(errb.String(), "no such token") {
		t.Fatalf("exit %d, out %q, err %q", c, out.String(), errb.String())
	}
}

func TestArgumentsAndNoEnv(t *testing.T) {
	var out, errb bytes.Buffer
	if c := run([]string{"--bad"}, env(nil), now, &out, &errb); c != 2 {
		t.Fatalf("wrong argument: exit %d", c)
	}
	if c := run(nil, env(nil), now, &out, &errb); c != 3 {
		t.Fatalf("no env: exit %d", c)
	}
	out.Reset()
	if c := run([]string{"help"}, env(nil), now, &out, &errb); c != 0 || !strings.Contains(out.String(), "LIMITED") {
		t.Fatalf("help: exit %d", c)
	}
	if c := run(nil, env(map[string]string{"USAGE_TEST_JSON": "not json"}), now, &out, &errb); c != 3 {
		t.Fatalf("bad JSON: exit %d", c)
	}
}
