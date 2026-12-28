package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/tasktool"
)

var hex32Re = regexp.MustCompile(`^[0-9a-f]{32}$`)

func testOpts(url, tok, cwd string) runOptions {
	return runOptions{
		baseURL:    url,
		token:      tok,
		cwd:        cwd,
		backoff:    []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond},
		retryLimit: 200 * time.Millisecond,
	}
}

func TestHelpAndParseErrors(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(500)
	}))
	defer srv.Close()

	for _, args := range [][]string{nil, {"help"}, {"--help"}, {"-h"}} {
		var out, errb bytes.Buffer
		code := run(context.Background(), args, testOpts(srv.URL, "tok", t.TempDir()), &out, &errb)
		if code != 0 || out.String() != tasktool.Help() || errb.Len() != 0 {
			t.Errorf("args %v: code=%d out=%q err=%q", args, code, out.String(), errb.String())
		}
	}
	for _, args := range [][]string{
		{"comment", "--help"},
		{"comment", "-h"},
		{"help", "comment"},
		{"wake", "create", "--help"},
		{"ask", "--help"},
	} {
		var out, errb bytes.Buffer
		code := run(context.Background(), args, testOpts(srv.URL, "tok", t.TempDir()), &out, &errb)
		op := tasktool.Op(args[0])
		if args[0] == "help" {
			op = tasktool.Op(args[1])
		}
		if code != 0 || strings.TrimSpace(out.String()) != strings.TrimSpace(tasktool.OpHelp(op)) || errb.Len() != 0 {
			t.Errorf("args %v: code=%d out=%q err=%q", args, code, out.String(), errb.String())
		}
	}

	// Wrong commands give Parse's sentence on stderr, exit code 2, and make no HTTP call.
	for _, args := range [][]string{
		{"bogus"},
		{"bogus", "--help"},
		{"help", "bogus"},
		{"comment"},
		{"comment", "--content", "inline"},
	} {
		var out, errb bytes.Buffer
		code := run(context.Background(), args, testOpts(srv.URL, "tok", t.TempDir()), &out, &errb)
		if code != 2 || out.Len() != 0 || strings.TrimSpace(errb.String()) == "" {
			t.Errorf("wrong args %v: code=%d out=%q err=%q", args, code, out.String(), errb.String())
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("help/parse errors made %d HTTP requests, want 0", hits.Load())
	}

	// Missing env gives exit 1.
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"show"}, testOpts("", "", t.TempDir()), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "GC_JOBS_URL") {
		t.Fatalf("missing env: code=%d err=%q", code, errb.String())
	}
}

func TestAllOperationsAndLegacyComment(t *testing.T) {
	work := t.TempDir()
	mustWrite := func(rel, data string) {
		t.Helper()
		p := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("reply.md", "Looks good.")
	mustWrite("sub/desc.md", "Details here.")
	mustWrite("q.json", `{"questions":[{"id":"q1","type":"single","title":"Pick","options":[{"id":"a","label":"A"},{"id":"b","label":"B"}]}]}`)
	mustWrite("wake.md", "Check CI again.")
	mustWrite("old.md", "It costs\n5 USD.")
	mustWrite("new.md", "It costs\n6 USD.")
	mustWrite("shots/a.png", "PNG-A")
	mustWrite("shots/b.png", "PNG-B")

	var mu sync.Mutex
	uploaded := map[string][]byte{}
	type callRec struct {
		op   string
		body map[string]any
	}
	var calls []callRec
	const dlID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer run-tok" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == "PUT" && strings.HasPrefix(r.URL.Path, "/v1/task/files/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/task/files/")
			if !hex32Re.MatchString(id) {
				http.Error(w, `{"error":"bad id"}`, 400)
				return
			}
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			uploaded[id] = b
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "GET" && r.URL.Path == "/v1/task/files/"+dlID:
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("downloaded-image"))
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/v1/task/"):
			op := strings.TrimPrefix(r.URL.Path, "/v1/task/")
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, `{"error":"bad json"}`, 400)
				return
			}
			mu.Lock()
			calls = append(calls, callRec{op: op, body: body})
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if op == "file" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"result": map[string]any{"name": "cap.png"},
					"files":  []map[string]any{{"id": dlID, "name": "cap.png", "size": 16}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{"ok": true, "op": op},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cases := []struct {
		name  string
		args  []string
		op    string
		check func(t *testing.T, body map[string]any, stdout string)
	}{
		{"show", []string{"show", "DEMO-1", "--children"}, "show", func(t *testing.T, body map[string]any, _ string) {
			if body["task"] != "DEMO-1" {
				t.Errorf("task = %v", body["task"])
			}
		}},
		{"comments", []string{"comments", "--threads"}, "comments", nil},
		{"comment with legacy aliases", []string{"comment", "--content-file", "reply.md", "--parent", "c-1", "--output", "table"}, "comment", func(t *testing.T, body map[string]any, _ string) {
			args := body["args"].(map[string]any)
			if args["text"] != "Looks good." || args["reply_to"] != "c-1" {
				t.Errorf("legacy comment args = %#v", args)
			}
			if _, hasFile := args["file"]; hasFile {
				t.Errorf("file key should be replaced with text: %#v", args)
			}
		}},
		{"comment with two attachments", []string{"comment", "--file", "reply.md", "--attach", "shots/a.png", "--attach", "shots/b.png"}, "comment", func(t *testing.T, body map[string]any, _ string) {
			files := body["files"].([]any)
			if len(files) != 2 {
				t.Fatalf("files = %#v", files)
			}
			names := []string{files[0].(map[string]any)["name"].(string), files[1].(map[string]any)["name"].(string)}
			if !slices.Equal(names, []string{"a.png", "b.png"}) {
				t.Errorf("base names = %v, want [a.png b.png]", names)
			}
			args := body["args"].(map[string]any)
			if _, hasAttach := args["attach"]; hasAttach {
				t.Errorf("attach should not stay in args: %#v", args)
			}
		}},
		{"outcome", []string{"outcome", "action", "--reason", "delegated"}, "outcome", nil},
		{"history", []string{"history", "--active"}, "history", nil},
		{"status", []string{"status", "in_review"}, "status", nil},
		{"wake list", []string{"wake", "list"}, "wake", nil},
		{"wake create", []string{"wake", "create", "--instruction-file", "wake.md", "--after", "10m"}, "wake", func(t *testing.T, body map[string]any, _ string) {
			args := body["args"].(map[string]any)
			if args["instruction"] != "Check CI again." {
				t.Errorf("wake args = %#v", args)
			}
		}},
		{"file", []string{"file", "att-1", "--to", "dl"}, "file", func(t *testing.T, _ map[string]any, stdout string) {
			var res struct {
				Path string `json:"path"`
			}
			if err := json.Unmarshal([]byte(stdout), &res); err != nil || res.Path != filepath.Join("dl", "cap.png") {
				t.Fatalf("file stdout = %q (err=%v)", stdout, err)
			}
			got, err := os.ReadFile(filepath.Join(work, "dl", "cap.png"))
			if err != nil || string(got) != "downloaded-image" {
				t.Fatalf("downloaded file = %q, err=%v", got, err)
			}
		}},
		{"attach", []string{"attach", "shots/a.png"}, "attach", func(t *testing.T, body map[string]any, _ string) {
			files := body["files"].([]any)
			if len(files) != 1 || files[0].(map[string]any)["name"] != "a.png" {
				t.Errorf("attach files = %#v", files)
			}
		}},
		{"find", []string{"find", "bug", "--closed"}, "find", nil},
		{"find projects", []string{"find", "--projects"}, "find", nil},
		{"ask", []string{"ask", "--questions", "q.json", "--file", "reply.md"}, "ask", func(t *testing.T, body map[string]any, _ string) {
			args := body["args"].(map[string]any)
			if args["text"] != "Looks good." {
				t.Errorf("ask text = %v", args["text"])
			}
			if _, ok := args["questions"].(map[string]any); !ok {
				t.Errorf("ask questions should be decoded JSON object, got %T", args["questions"])
			}
		}},
		{"people", []string{"people"}, "people", nil},
		{"create", []string{"create", "--title", "Sub", "--file", "sub/desc.md", "--attach", "shots/a.png"}, "create", func(t *testing.T, body map[string]any, _ string) {
			args := body["args"].(map[string]any)
			if args["text"] != "Details here." || args["title"] != "Sub" {
				t.Errorf("create args = %#v", args)
			}
		}},
		{"doc create", []string{"doc", "create", "--title", "Plan", "--file", "sub/desc.md"}, "doc", func(t *testing.T, body map[string]any, _ string) {
			if args := body["args"].(map[string]any); !maps.Equal(args, map[string]any{"action": "create", "title": "Plan", "text": "Details here."}) {
				t.Errorf("doc create args = %#v", args)
			}
		}},
		{"doc edit with files", []string{"doc", "edit", "d-1", "--old-file", "old.md", "--new-file", "new.md"}, "doc", func(t *testing.T, body map[string]any, _ string) {
			if args := body["args"].(map[string]any); !maps.Equal(args, map[string]any{"action": "edit", "id": "d-1", "old": "It costs\n5 USD.", "new": "It costs\n6 USD."}) {
				t.Errorf("doc edit args = %#v", args)
			}
		}},
		{"doc edit deletes", []string{"doc", "edit", "d-1", "--old", "5 USD", "--new", ""}, "doc", func(t *testing.T, body map[string]any, _ string) {
			if args := body["args"].(map[string]any); !maps.Equal(args, map[string]any{"action": "edit", "id": "d-1", "old": "5 USD", "new": ""}) {
				t.Errorf("doc edit args = %#v", args)
			}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			code := run(context.Background(), tc.args, testOpts(srv.URL, "run-tok", work), &out, &errb)
			if code != 0 || errb.Len() != 0 {
				t.Fatalf("code=%d stderr=%q stdout=%q", code, errb.String(), out.String())
			}
			if !strings.Contains(out.String(), "\n  ") {
				t.Errorf("stdout not 2-space indented JSON:\n%s", out.String())
			}
			mu.Lock()
			last := calls[len(calls)-1]
			mu.Unlock()
			if last.op != tc.op {
				t.Fatalf("op = %q, want %q", last.op, tc.op)
			}
			if rid, _ := last.body["request_id"].(string); !hex32Re.MatchString(rid) {
				t.Errorf("request_id %q is not 32 lowercase hex", rid)
			}
			if tc.check != nil {
				tc.check(t, last.body, out.String())
			}
		})
	}
}

func TestTextFileValidation(t *testing.T) {
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.md")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "empty.md"), []byte("   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "big.md"), bytes.Repeat([]byte("a"), 200*1024+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "bad.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "ok.md"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "badutf8.md"), []byte{0xff, 0xfe, 0x00}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(work, "escape.md")); err != nil {
		t.Fatal(err)
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(500)
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"empty file", []string{"comment", "--file", "empty.md"}, "The file empty.md is empty."},
		{"too large", []string{"comment", "--file", "big.md"}, "200 KB"},
		{"outside absolute", []string{"comment", "--file", outsideFile}, "work folder"},
		{"symlink escape", []string{"comment", "--file", "escape.md"}, "work folder"},
		{"invalid utf-8", []string{"comment", "--file", "badutf8.md"}, "UTF-8"},
		{"bad questions json", []string{"ask", "--questions", "bad.json", "--file", "ok.md"}, "JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			code := run(context.Background(), tc.args, testOpts(srv.URL, "tok", work), &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), tc.want) {
				t.Fatalf("code=%d stderr=%q, want %q", code, errb.String(), tc.want)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("validation failures made %d HTTP requests", hits.Load())
	}
}

func TestRetriesStatusesCancelAndTimeout(t *testing.T) {
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "reply.md"), []byte("Hey [@Bob](mention://agent/ag-1)"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "shot.png"), []byte("img"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Sequence: broken conn -> 503 -> 429 -> 410 (re-uploads same file ID) -> 410 (backs off) -> 502 -> 200.
	var puts []string
	var reqIDs []string
	var step int
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if r.Method == "PUT" {
			id := strings.TrimPrefix(r.URL.Path, "/v1/task/files/")
			puts = append(puts, id)
			mu.Unlock()
			w.WriteHeader(204)
			return
		}
		var body struct {
			RequestID string `json:"request_id"`
			Files     []struct {
				ID string `json:"id"`
			} `json:"files"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		reqIDs = append(reqIDs, body.RequestID)
		step++
		cur := step
		mu.Unlock()
		if cur == 1 {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
					return
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch cur {
		case 2:
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":"away"}`))
		case 3:
			w.WriteHeader(429)
			_, _ = w.Write([]byte(`{"error":"Wait for the operation that runs."}`))
		case 4, 5:
			// Two 410s in a row: first re-uploads once, second backs off without a second re-upload in the same try.
			w.WriteHeader(410)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "missing", "missing": []string{body.Files[0].ID}})
		case 6:
			w.WriteHeader(502)
			_, _ = w.Write([]byte(`{"error":"bad gateway"}`))
		default:
			_, _ = w.Write([]byte(`{"result":{"id":"c-42"}}`))
		}
	}))
	defer srv.Close()

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"comment", "--file", "reply.md", "--attach", "shot.png"}, testOpts(srv.URL, "tok", work), &out, &errb)
	if code != 0 || !strings.Contains(out.String(), `"c-42"`) {
		t.Fatalf("retry sequence: code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	if len(puts) != 2 || puts[0] != puts[1] {
		t.Fatalf("puts = %v, want 2 puts with same file ID", puts)
	}
	if len(reqIDs) != 7 {
		t.Fatalf("got %d POST attempts, want 7", len(reqIDs))
	}
	for _, id := range reqIDs {
		if id != reqIDs[0] {
			t.Fatalf("request_id changed across retries: %v", reqIDs)
		}
	}

	// 2. 409 and 413 end at once with broker's sentence as-is.
	for _, tc := range []struct {
		status int
		msg    string
	}{
		{409, "Use gc-task comment --attach PATH."},
		{413, "run file limit exceeded"},
		{404, "This task has no task platform tool."},
	} {
		var attempts atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": tc.msg})
		}))
		var o, e bytes.Buffer
		c := run(context.Background(), []string{"show"}, testOpts(s.URL, "tok", work), &o, &e)
		s.Close()
		if c != 1 || attempts.Load() != 1 || strings.TrimSpace(e.String()) != tc.msg {
			t.Errorf("status %d: code=%d attempts=%d stderr=%q", tc.status, c, attempts.Load(), e.String())
		}
	}

	// 3. Context cancel ends immediately.
	ctx, cancel := context.WithCancel(context.Background())
	sCancel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"error":"away"}`))
	}))
	defer sCancel.Close()
	opts := testOpts(sCancel.URL, "tok", work)
	opts.backoff = []time.Duration{10 * time.Second}
	opts.retryLimit = time.Minute
	start := time.Now()
	var o, e bytes.Buffer
	code = run(ctx, []string{"show"}, opts, &o, &e)
	if code != 1 || time.Since(start) > time.Second {
		t.Fatalf("cancel: code=%d took=%s", code, time.Since(start))
	}

	// 4. Timeout after retryLimit names handover and attachment.
	sDown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			w.WriteHeader(204)
			return
		}
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"error":"away"}`))
	}))
	defer sDown.Close()
	o.Reset()
	e.Reset()
	optsDown := testOpts(sDown.URL, "tok", work)
	optsDown.retryLimit = 15 * time.Millisecond
	code = run(context.Background(), []string{"comment", "--file", "reply.md", "--attach", "shot.png"}, optsDown, &o, &e)
	if code != 1 {
		t.Fatalf("timeout code=%d, want 1", code)
	}
	for _, want := range []string{
		"The task platform does not answer.",
		"Write the text in your last answer: it becomes a comment.",
		"the handover",
		"the attachment",
	} {
		if !strings.Contains(e.String(), want) {
			t.Errorf("timeout stderr missing %q:\n%s", want, e.String())
		}
	}

	// The time starts with the command, not with the first fault: a server that hangs
	// must not hold the command longer than Claude Code waits.
	sHang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer sHang.Close()
	o.Reset()
	e.Reset()
	optsHang := testOpts(sHang.URL, "tok", work)
	optsHang.client = nil
	optsHang.retryLimit = 100 * time.Millisecond
	optsHang.lastTry = 100 * time.Millisecond
	start = time.Now()
	code = run(context.Background(), []string{"show"}, optsHang, &o, &e)
	if took := time.Since(start); code != 1 || took > 2*time.Second || !strings.Contains(e.String(), "The task platform does not answer.") {
		t.Fatalf("hang: code=%d took=%s stderr=%q", code, took, e.String())
	}

	// 5. Timeout for status names the status.
	o.Reset()
	e.Reset()
	code = run(context.Background(), []string{"status", "done"}, optsDown, &o, &e)
	if code != 1 || !strings.Contains(e.String(), "the status") {
		t.Errorf("status timeout: code=%d stderr=%q", code, e.String())
	}

	// 6. Timeout for a document tells what is not done, and not for a read.
	for _, c := range []struct {
		argv    []string
		changes bool
	}{
		{[]string{"doc", "find"}, false},
		{[]string{"doc", "get", "d-1"}, false},
		{[]string{"doc", "edit", "d-1", "--old", "a", "--new", "b"}, true},
		{[]string{"doc", "create", "--title", "T", "--file", "reply.md"}, true},
	} {
		o.Reset()
		e.Reset()
		code = run(context.Background(), c.argv, optsDown, &o, &e)
		if code != 1 || strings.Contains(e.String(), "the document") != c.changes || !strings.Contains(e.String(), "does not answer") {
			t.Errorf("%v timeout: code=%d stderr=%q", c.argv, code, e.String())
		}
	}
}

// A document has no files of its own, so gc-task must not tell the agent to use --attach.
func TestDeadLinkInADocument(t *testing.T) {
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "shot.png"), []byte("PNG"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	argv := []string{"doc", "edit", "d-1", "--old", "a", "--new", "![a](./shot.png)"}
	code := run(context.Background(), argv, testOpts("http://127.0.0.1:1", "tok", work), &out, &errb)
	if code != 1 || !strings.Contains(errb.String(), "has a link to ./shot.png") || strings.Contains(errb.String(), "--attach") {
		t.Fatalf("code=%d stderr=%q", code, errb.String())
	}
}

func TestFileDownloadNoOverwriteNoSymlink(t *testing.T) {
	work := t.TempDir()
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	dlDir := filepath.Join(work, "out")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-populate shot.png as a symlink to victim, and shot-2.png as an existing file.
	if err := os.Symlink(victim, filepath.Join(dlDir, "shot.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dlDir, "shot-2.png"), []byte("old-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Also test symlinked --to directory is refused.
	linkDir := filepath.Join(work, "link-dir")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatal(err)
	}

	const fid = "11111111111111111111111111111111"
	var getAttempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{"name": "shot.png"},
				"files":  []map[string]any{{"id": fid, "name": "shot.png", "size": 5}},
			})
			return
		}
		// Break the connection mid-body on the first download attempt to verify retry and cleanup.
		if getAttempts.Add(1) == 1 {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(200)
			_, _ = w.Write([]byte("part"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					conn.Close()
				}
			}
			return
		}
		_, _ = w.Write([]byte("new-3"))
	}))
	defer srv.Close()

	// Downloading into out/ skips symlink shot.png and existing shot-2.png -> writes shot-3.png.
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"file", "att-1", "--to", "out"}, testOpts(srv.URL, "tok", work), &out, &errb)
	if code != 0 {
		t.Fatalf("download: code=%d stderr=%q", code, errb.String())
	}
	var res struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Path != filepath.Join("out", "shot-3.png") {
		t.Fatalf("path = %q (raw %q), want out/shot-3.png", res.Path, out.String())
	}
	if got, _ := os.ReadFile(filepath.Join(dlDir, "shot-3.png")); string(got) != "new-3" {
		t.Errorf("shot-3.png = %q", got)
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Errorf("symlink target was modified: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dlDir, "shot-2.png")); string(got) != "old-2" {
		t.Errorf("existing shot-2.png was modified: %q", got)
	}

	// Downloading into symlinked --to directory (direct, nested, or absolute) fails without writing to outside.
	for _, to := range []string{"link-dir", filepath.Join("link-dir", "sub"), filepath.Join(linkDir, "sub")} {
		out.Reset()
		errb.Reset()
		code = run(context.Background(), []string{"file", "att-1", "--to", to}, testOpts(srv.URL, "tok", work), &out, &errb)
		if code != 1 {
			t.Fatalf("symlink --to %q should fail: code=%d out=%q err=%q", to, code, out.String(), errb.String())
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "shot.png")); !os.IsNotExist(err) {
		t.Fatalf("file written through symlinked --to dir")
	}
}

func TestDeadLinks(t *testing.T) {
	work := t.TempDir()
	other := filepath.Join(t.TempDir(), "log.txt")
	for _, p := range []string{filepath.Join(work, "shot.png"), other} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	shot := []uploadFile{{name: "shot.png"}}
	for _, c := range []struct {
		text  string
		files []uploadFile
		dead  bool
	}{
		{"![s](./shot.png)", nil, true},
		{"![s](./shot.png)", shot, false},
		{"[t](issues/7) [d](./)", nil, false}, // no file: it can be a page of the platform
		{"[t](/acme/issues/7) [a](/api/attachments/1/download) [w](https://x.test/" + other + ")", nil, false},
		{"see `[s](file:///x)` and `" + work + "/shot.png`", nil, false},
		{"![s](" + work + "/shot.png)", shot, false},
		{"![s](file://" + work + "/shot.png)", shot, false},
		{"![s](" + work + "/shot.png)", nil, true},
		{"![s](" + work + "/no-file.png)", nil, true},
		{"[log](" + other + ")", shot, true},
		{"[log](file:///no/file)", nil, true},
	} {
		if err := checkLinks(tasktool.Comment, c.text, work, c.files); (err != nil) != c.dead {
			t.Errorf("%s: %v", c.text, err)
		}
	}
	if err := os.WriteFile(filepath.Join(work, "r.md"), []byte("[s](file:///x)"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"comment", "--file", "r.md"}, testOpts("http://127.0.0.1:1", "tok", work), &out, &errb); code != 1 || !strings.Contains(errb.String(), "--attach PATH") {
		t.Fatalf("code %d, %s", code, errb.String())
	}
}

// Groundcrew went back to a version with no gc-task during the run: its broker does not
// have the route. The agent gets a sentence that saves its answer.
func TestBrokerWithNoTaskTool(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "r.md"), []byte("Done."), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ line, want string }{
		{"comment --file r.md", "Write the text in your last answer: it becomes a comment."},
		{"status done", "NOT done and your last answer cannot do them: the status."},
		{"show", "report what you could not read in your last answer."},
	} {
		hits.Store(0)
		var out, errb bytes.Buffer
		if code := run(context.Background(), strings.Fields(c.line), testOpts(srv.URL, "tok", work), &out, &errb); code != 1 || !strings.Contains(errb.String(), c.want) || hits.Load() != 1 {
			t.Errorf("%s: code %d, %d requests, %s", c.line, code, hits.Load(), errb.String())
		}
	}
}
