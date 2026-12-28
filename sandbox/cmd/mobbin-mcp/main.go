// mobbin-mcp is a stdio MCP server that searches Mobbin: real screens and
// flows of other products. It runs in the Linux sandbox of a Multica agent and
// sends each request to the broker, which has the owner's Mobbin login.
//
// From the shell:
//
//	mobbin-mcp help
//	mobbin-mcp search_screens '{"query":"..."}'
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/mcpserver"
)

type obj = mcpserver.Obj

func prop(desc string) obj { return obj{"type": "string", "description": desc} }

func tool(name, desc string, open bool, props obj, required ...string) obj {
	return obj{"name": name, "description": desc, "inputSchema": obj{"type": "object", "properties": props, "required": required, "additionalProperties": open}}
}

var saveImage = tool("save_image", "Save one large picture from a search result to a file, for a research page. The picture is for the Multica issue only: never put it in a repository or a product.", false,
	obj{"image_url": prop("The image_url of a search result, not changed."), "output_path": prop("Where to write the file. An existing file is replaced.")}, "image_url", "output_path")

// noList is used when the broker gives no list of tools. A call then gives the
// reason to the agent.
var noList = []any{
	tool("search_screens", "Search real app screens in Mobbin.", true, obj{"query": prop("What the screen shows.")}, "query"),
	tool("search_flows", "Search flows of more than one screen in Mobbin, for example onboarding.", true, obj{"query": prop("What the user does.")}, "query"),
	tool("search_sections", "Search parts of websites in Mobbin, for example a price table.", true, obj{"query": prop("What the part shows.")}, "query"),
}

var searches = []string{"search_screens", "search_flows", "search_sections"}

func main() {
	c := &client{base: strings.TrimRight(os.Getenv("GC_JOBS_URL"), "/"), tok: os.Getenv("GC_JOBS_TOKEN")}
	os.Exit(server(c).Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func server(c *client) *mcpserver.Server {
	return &mcpserver.Server{Name: "mobbin", Tools: c.tools, Call: c.call}
}

type client struct{ base, tok string }

func (c *client) tools() any {
	var l struct{ Tools []any }
	b, _, err := c.do(http.MethodGet, "/v1/mobbin/tools", nil, 20*time.Second)
	if err != nil || json.Unmarshal(b, &l) != nil || len(l.Tools) == 0 {
		l.Tools = slices.Clone(noList)
	}
	return append(l.Tools, saveImage)
}

func (c *client) call(name string, raw json.RawMessage) ([]any, error) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	if name == "save_image" {
		return c.save(raw)
	}
	if !slices.Contains(searches, name) {
		return nil, fmt.Errorf("unknown tool %q", name)
	}
	body, err := json.Marshal(obj{"tool": name, "arguments": raw})
	if err != nil {
		return nil, fmt.Errorf("arguments: %w", err)
	}
	b, _, err := c.do(http.MethodPost, "/v1/mobbin", body, 4*time.Minute)
	if err != nil {
		return nil, err
	}
	var r struct {
		Content    []any           `json:"content"`
		IsError    bool            `json:"isError"`
		Structured json.RawMessage `json:"structuredContent"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, errors.New("the answer of the broker is not correct")
	}
	text := ""
	for _, p := range r.Content {
		if m, ok := p.(obj); ok && m["type"] == "text" {
			text += fmt.Sprint(m["text"])
		}
	}
	if r.IsError {
		return nil, errors.New("Mobbin: " + text)
	}
	// The addresses can be only in the structured part.
	if len(r.Structured) > 2 && !strings.Contains(text, "image_url") {
		r.Content = append(r.Content, mcpserver.Text(string(r.Structured)))
	}
	if len(r.Content) == 0 {
		return []any{mcpserver.Text("No results.")}, nil
	}
	return r.Content, nil
}

func (c *client) save(raw json.RawMessage) ([]any, error) {
	var a struct {
		ImageURL   string `json:"image_url"`
		OutputPath string `json:"output_path"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("arguments: %w", err)
	}
	if a.ImageURL == "" || a.OutputPath == "" {
		return nil, errors.New("image_url and output_path are necessary")
	}
	path, err := filepath.Abs(a.OutputPath)
	if err != nil {
		return nil, err
	}
	b, typ, err := c.do(http.MethodGet, "/v1/mobbin/image?url="+url.QueryEscape(a.ImageURL), nil, 2*time.Minute)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return nil, err
	}
	return []any{mcpserver.Text(fmt.Sprintf("Wrote %s (%d bytes, %s).", path, len(b), typ))}, nil
}

// do sends one request to the broker and returns the body and its type.
func (c *client) do(method, path string, body []byte, limit time.Duration) ([]byte, string, error) {
	if c.base == "" || c.tok == "" {
		return nil, "", errors.New("no GC_JOBS_URL/GC_JOBS_TOKEN: this run cannot use Mobbin")
	}
	rq, err := http.NewRequest(method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	rq.Header.Set("Authorization", "Bearer "+c.tok)
	resp, err := (&http.Client{Timeout: limit}).Do(rq)
	if err != nil {
		return nil, "", errors.New("no answer from the broker")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return nil, "", errors.New(e.Error)
		}
		return nil, "", fmt.Errorf("the broker gave HTTP %d (404: Mobbin is off)", resp.StatusCode)
	}
	if err != nil {
		return nil, "", errors.New("the answer of the broker was cut")
	}
	return b, resp.Header.Get("Content-Type"), nil
}
