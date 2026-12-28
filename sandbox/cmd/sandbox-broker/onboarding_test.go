package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCountRuns(t *testing.T) {
	var out strings.Builder
	state := `{"sandboxes":[{"runs":[{"id":"a"}]},{"runs":[{"id":"b"},{"id":"c"}]}],"macs":[{"jobs":[{"id":"j"}]}]}`
	if err := countRuns(strings.NewReader(state), &out); err != nil || out.String() != "3\n" {
		t.Fatalf("output %q, %v", out.String(), err)
	}
	out.Reset()
	if err := countRuns(strings.NewReader(`{"sandboxes":[]}`), &out); err != nil || out.String() != "0\n" {
		t.Fatalf("no sandbox: output %q, %v", out.String(), err)
	}
	for _, in := range []string{"", "no JSON", `{}`, `{"sandboxes":null}`, `{"sandboxes":[{}]}`, `{"error":"x"}`} {
		out.Reset()
		if err := countRuns(strings.NewReader(in), &out); err == nil || out.Len() != 0 {
			t.Errorf("%q: output %q, %v", in, out.String(), err)
		}
	}
}

// onboarding asks for the status, or sends the host checks and prints the
// status that the broker answers.
func TestOnboardingCommand(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	const checks = `{"steps":[]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if a := r.Header.Get("Authorization"); a != "Bearer "+key && a != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/onboarding":
			_, _ = w.Write([]byte(`{"from":"get"}`))
		case r.Method == "POST" && r.URL.Path == "/api/onboarding/host" && r.Header.Get("X-Broker-Page") == "1" && string(b) == checks:
			_, _ = w.Write([]byte(`{"from":"post"}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	file := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	keyFile, checksFile := file("key", key), file("checks", checks)
	for _, c := range []struct {
		name string
		args []string
		in   string
		want string
	}{
		{"status", []string{"--key-file", keyFile}, "", `{"from":"get"}`},
		{"no key file", []string{"--key-file", filepath.Join(dir, "none")}, "", `{"from":"get"}`},
		{"stdin", []string{"--key-file", keyFile, "--host-json", "-"}, checks, `{"from":"post"}`},
		{"file", []string{"--key-file", keyFile, "--host-json", checksFile}, "", `{"from":"post"}`},
	} {
		var out strings.Builder
		if err := onboarding(context.Background(), append([]string{"--url", srv.URL}, c.args...), strings.NewReader(c.in), &out); err != nil || out.String() != c.want {
			t.Errorf("%s: output %q, %v", c.name, out.String(), err)
		}
	}
	for _, args := range [][]string{
		{"--key-file", file("other", strings.Repeat("x", 32))},
		{"--key-file", keyFile, "--host-json", filepath.Join(dir, "none")},
		{"--key-file", keyFile, "--host-json", keyFile},
	} {
		var out strings.Builder
		if err := onboarding(context.Background(), append([]string{"--url", srv.URL}, args...), strings.NewReader(""), &out); err == nil || out.Len() != 0 || strings.Contains(err.Error(), "xxx") {
			t.Errorf("%v: output %q, %v", args, out.String(), err)
		}
	}
}

// The error of an answer that is not good shows the text of the broker, at most
// 4 KiB of the answer.
func TestOnboardingCommandShowsTheError(t *testing.T) {
	answer := `{"error":"The host checks have no step."}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(answer))
	}))
	defer srv.Close()
	for _, c := range []struct{ answer, want string }{
		{answer, "onboarding: HTTP 400: The host checks have no step."},
		{"no JSON", "onboarding: HTTP 400"},
		{`{"error":"` + strings.Repeat("x", 5000) + `"}`, "onboarding: HTTP 400"},
	} {
		answer = c.answer
		var out strings.Builder
		err := onboarding(context.Background(), []string{"--url", srv.URL, "--key-file", filepath.Join(t.TempDir(), "none")}, strings.NewReader(""), &out)
		if err == nil || err.Error() != c.want || out.Len() != 0 {
			t.Errorf("error %v, output %q, want %q", err, out.String(), c.want)
		}
	}
}
