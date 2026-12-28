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

type answer struct {
	ID     json.RawMessage
	Result struct {
		ProtocolVersion string
		Tools           []struct {
			Name        string
			InputSchema struct{ Required []string }
		}
		Content []struct{ Type, Text string }
		IsError bool
	}
	Error *struct{ Code int }
}

func talk(t *testing.T, c *client, lines ...string) []answer {
	t.Helper()
	var out bytes.Buffer
	if err := server(c).Serve(strings.NewReader(strings.Join(lines, "\n")+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var as []answer
	for d := json.NewDecoder(&out); ; {
		var a answer
		if err := d.Decode(&a); err == io.EOF {
			return as
		} else if err != nil {
			t.Fatal(err)
		}
		as = append(as, a)
	}
}

func call(name string, args map[string]any) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	return string(b)
}

func TestHandshakeAndTools(t *testing.T) {
	as := talk(t, &client{},
		`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"a","method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"resources/list"}`)
	if len(as) != 4 || string(as[0].ID) != "0" || as[0].Result.ProtocolVersion != "2025-11-25" {
		t.Fatalf("%+v", as)
	}
	var names []string
	for _, x := range as[1].Result.Tools {
		names = append(names, x.Name+":"+strings.Join(x.InputSchema.Required, "+"))
	}
	if string(as[1].ID) != `"a"` || strings.Join(names, " ") != "make_voice:text+output_path make_sound:description+seconds+output_path make_music:description+seconds+output_path" {
		t.Fatalf("tools %v", names)
	}
	if as[2].Error != nil || as[3].Error == nil || as[3].Error.Code != -32601 {
		t.Fatalf("ping %+v, unknown method %+v", as[2], as[3])
	}
}

func TestToolsWriteTheFile(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
		w.Header().Set("X-Audio-Left", `{"voice_chars":9995,"sounds":19,"music":2}`)
		_, _ = io.WriteString(w, "mp3!")
	}))
	defer srv.Close()
	c := &client{base: srv.URL, tok: "t"}
	p := filepath.Join(t.TempDir(), "new", "jump.mp3")
	// One at a time: calls in one session run in parallel.
	as := talk(t, c, call("make_voice", map[string]any{"text": "Jump!", "language": "es", "output_path": p}))
	talk(t, c, call("make_sound", map[string]any{"description": "pop", "seconds": 0.5, "output_path": p}))
	talk(t, c, call("make_music", map[string]any{"description": "ukulele", "seconds": 62, "output_path": p}))
	want := []string{
		`POST /v1/audio Bearer t {"kind":"voice","language":"es","text":"Jump!"}`,
		`POST /v1/audio Bearer t {"kind":"sound","seconds":0.5,"text":"pop"}`,
		`POST /v1/audio Bearer t {"kind":"music","seconds":62,"text":"ukulele"}`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", strings.Join(got, "\n"))
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "mp3!" {
		t.Fatalf("%q %v", b, err)
	}
	txt := as[0].Result.Content[0].Text
	if as[0].Result.IsError || !strings.Contains(txt, p) || !strings.Contains(txt, "9995 voice characters, 19 sounds, 2 music tracks") {
		t.Fatalf("%+v", as[0])
	}
}

func TestToolErrorsAreForTheAgent(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(429)
		_, _ = io.WriteString(w, `{"error":"the audio limit"}`)
	}))
	defer srv.Close()
	c := &client{base: srv.URL, tok: "t"}
	dir := t.TempDir()
	p := filepath.Join(dir, "a.mp3")
	for _, x := range []struct {
		c    *client
		line string
		want string
	}{
		{c, call("make_voice", map[string]any{"text": "x", "output_path": p}), "the audio limit"},
		// These must fail before the paid call.
		{c, call("make_voice", map[string]any{"text": "x", "output_path": filepath.Join(dir, "a.wav")}), ".mp3"},
		{c, call("make_voice", map[string]any{"text": "x"}), ".mp3"},
		{c, call("make_voice", map[string]any{"text": "x", "output_path": "/proc/no/a.mp3"}), "/proc/no"},
		{c, call("make_video", map[string]any{"text": "x", "output_path": p}), "unknown tool"},
		{&client{}, call("make_voice", map[string]any{"text": "x", "output_path": p}), "GC_JOBS_URL"},
	} {
		as := talk(t, x.c, x.line)
		if len(as) != 1 || !as[0].Result.IsError || !strings.Contains(as[0].Result.Content[0].Text, x.want) {
			t.Errorf("%s: %+v", x.line, as)
		}
	}
	if calls != 1 {
		t.Errorf("%d paid calls, want 1", calls)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("a failed call left files: %v", ents)
	}
}

// An old clip must stay when the new one fails.
func TestFailedCallKeepsTheOldFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(502) }))
	defer srv.Close()
	p := filepath.Join(t.TempDir(), "a.mp3")
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	talk(t, &client{base: srv.URL, tok: "t"}, call("make_voice", map[string]any{"text": "x", "output_path": p}))
	if b, _ := os.ReadFile(p); string(b) != "old" {
		t.Fatalf("%q", b)
	}
}

func TestRunOnceFromTheShell(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "mp3!") }))
	defer srv.Close()
	c := &client{base: srv.URL, tok: "t"}
	p := filepath.Join(t.TempDir(), "a.mp3")
	for _, x := range []struct {
		args []string
		code int
	}{
		{[]string{"help"}, 0},
		{[]string{"make_voice"}, 2},
		{[]string{"make_voice", "not json"}, 1},
		{[]string{"make_voice", `{"text":"x","output_path":"` + p + `"}`}, 0},
	} {
		var out, errb bytes.Buffer
		if code := server(c).Main(x.args, nil, &out, &errb); code != x.code || out.Len()+errb.Len() == 0 {
			t.Errorf("%v: code %d, out %q, err %q", x.args, code, out.String(), errb.String())
		}
	}
	if b, _ := os.ReadFile(p); string(b) != "mp3!" {
		t.Fatalf("%q", b)
	}
}
