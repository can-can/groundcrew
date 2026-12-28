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

// fake is a broker. It gives answer for a search.
func fake(t *testing.T, status int, answer string) (*client, *[]string) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization")+" "+string(b))
		if status == 200 && strings.HasPrefix(r.URL.Path, "/v1/mobbin/image") {
			w.Header().Set("Content-Type", "image/webp")
			_, _ = io.WriteString(w, "pic")
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return &client{srv.URL, "tok"}, &got
}

func names(v any) string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(obj)["name"].(string))
	}
	return strings.Join(out, " ")
}

func TestTools(t *testing.T) {
	c, _ := fake(t, 200, `{"tools":[{"name":"search_screens"}]}`)
	if n := names(c.tools()); n != "search_screens save_image" {
		t.Fatal(n)
	}
	c, _ = fake(t, 409, `{"error":"not connected"}`)
	for range 2 {
		if n := names(c.tools()); n != "search_screens search_flows search_sections save_image" {
			t.Fatal(n)
		}
	}
}

func TestSearchOverStdio(t *testing.T) {
	c, got := fake(t, 200, `{"content":[{"type":"text","text":"1 screen"},{"type":"image","data":"AAAA","mimeType":"image/webp"}],"isError":false,"structuredContent":{"image_url":"https://x/1"}}`)
	var out bytes.Buffer
	in := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_screens","arguments":{"query":"pay","mode":"deep"}}}` + "\n"
	if code := server(c).Main(nil, strings.NewReader(in), &out, io.Discard); code != 0 {
		t.Fatal(code)
	}
	var a struct {
		Result struct {
			Content []struct{ Type, Text, Data, MimeType string }
			IsError bool
		}
	}
	if err := json.Unmarshal(out.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	p := a.Result.Content
	if a.Result.IsError || len(p) != 3 || p[1].Data != "AAAA" || p[1].MimeType != "image/webp" || !strings.Contains(p[2].Text, "https://x/1") {
		t.Fatalf("%s", out.String())
	}
	if (*got)[0] != `POST /v1/mobbin Bearer tok {"arguments":{"query":"pay","mode":"deep"},"tool":"search_screens"}` {
		t.Fatal(*got)
	}
}

func TestErrorsReachTheAgent(t *testing.T) {
	for _, x := range []struct {
		status       int
		answer, want string
	}{{409, `{"error":"Mobbin is not connected"}`, "not connected"}, {404, "404 page not found", "Mobbin is off"}, {200, `{"isError":true,"content":[{"type":"text","text":"bad query"}]}`, "bad query"}} {
		c, _ := fake(t, x.status, x.answer)
		var errOut bytes.Buffer
		if code := server(c).Main([]string{"search_flows", `{"query":"a"}`}, nil, io.Discard, &errOut); code != 1 || !strings.Contains(errOut.String(), x.want) {
			t.Errorf("%d: %d %s", x.status, code, errOut.String())
		}
	}
	c, got := fake(t, 200, "{}")
	if _, err := c.call("save_content", nil); err == nil || len(*got) != 0 {
		t.Fatal("a tool that writes to the account went to the broker")
	}
	if _, err := (&client{}).call("search_flows", nil); err == nil {
		t.Fatal("no token, but no error")
	}
}

func TestSaveImage(t *testing.T) {
	c, got := fake(t, 200, "")
	path := filepath.Join(t.TempDir(), "a", "b.webp")
	raw, _ := json.Marshal(obj{"image_url": "https://x/1?a=1&b=2", "output_path": path})
	if _, err := c.call("save_image", raw); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "pic" || !strings.Contains((*got)[0], "url=https%3A%2F%2Fx%2F1%3Fa%3D1%26b%3D2 ") {
		t.Fatalf("%q %v", b, *got)
	}
	if _, err := c.call("save_image", json.RawMessage(`{"image_url":"x"}`)); err == nil {
		t.Fatal("no output_path, but no error")
	}
}
