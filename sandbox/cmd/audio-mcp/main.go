// audio-mcp is a stdio MCP server that makes voice lines, sounds and music.
// It runs in the Linux sandbox of a Multica agent and sends each
// request to the broker, which has the ElevenLabs key and the limits.
//
// An agent program with no MCP support runs one tool from the shell:
//
//	audio-mcp make_voice '{"text":"Jump!","output_path":"jump.mp3"}'
//	audio-mcp help
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/mcpserver"
)

type obj = mcpserver.Obj

func prop(typ, desc string) obj { return obj{"type": typ, "description": desc} }

var outProp = prop("string", "Where to write the file. Must end in .mp3. An existing file is replaced.")

func tool(name, desc string, required []string, props obj) obj {
	props["output_path"] = outProp
	return obj{"name": name, "description": desc,
		"inputSchema": obj{"type": "object", "properties": props, "required": append(required, "output_path"), "additionalProperties": false}}
}

var tools = []obj{
	tool("make_voice", "Make one spoken line (MP3). The owner sets the voice; you cannot change it. Each issue has a limit of 10,000 characters, so send each line once and listen to the length before you make it again. At most 4 calls run at the same time.",
		[]string{"text"}, obj{
			"text":     prop("string", "The exact words, at most 1,000 characters."),
			"language": obj{"type": "string", "enum": []string{"en", "zh", "es"}, "description": "Language of the words. Default en."},
		}),
	tool("make_sound", "Make one short sound effect (MP3). Each issue has a limit of 20 sounds.",
		[]string{"description", "seconds"}, obj{
			"description": prop("string", "What the sound is, for example: short paper pop, no voice, no music, no reverb tail."),
			"seconds":     prop("number", "Length, 0.5 to 30."),
		}),
	tool("make_music", "Make one instrumental music track (MP3). It can take a minute. Each issue has a limit of 3 tracks.",
		[]string{"description", "seconds"}, obj{
			"description": prop("string", "Style, instruments, mood and ending."),
			"seconds":     prop("number", "Length, 3 to 120. For a game: the length of the round plus 2."),
		}),
}

func main() {
	c := &client{base: strings.TrimRight(os.Getenv("GC_JOBS_URL"), "/"), tok: os.Getenv("GC_JOBS_TOKEN")}
	os.Exit(server(c).Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func server(c *client) *mcpserver.Server {
	return &mcpserver.Server{Name: "audio", Tools: func() any { return tools }, Call: func(name string, args json.RawMessage) ([]any, error) {
		txt, err := c.call(name, args)
		return []any{mcpserver.Text(txt)}, err
	}}
}

type client struct{ base, tok string }

func (c *client) call(name string, raw json.RawMessage) (string, error) {
	var a struct {
		Text        string  `json:"text"`
		Description string  `json:"description"`
		Language    string  `json:"language"`
		Seconds     float64 `json:"seconds"`
		OutputPath  string  `json:"output_path"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", fmt.Errorf("arguments: %w", err)
	}
	kind, ok := strings.CutPrefix(name, "make_")
	body := obj{"kind": kind, "text": a.Description}
	switch {
	case ok && kind == "voice":
		body["text"] = a.Text
		if a.Language != "" {
			body["language"] = a.Language
		}
	case ok && (kind == "sound" || kind == "music"):
		body["seconds"] = a.Seconds
	default:
		return "", fmt.Errorf("unknown tool %q", name)
	}
	if c.base == "" || c.tok == "" {
		return "", errors.New("no GC_JOBS_URL/GC_JOBS_TOKEN: this run cannot make audio")
	}
	if !strings.HasSuffix(a.OutputPath, ".mp3") {
		return "", errors.New("output_path must end in .mp3")
	}
	// Open the file first: a bad path must not cost a paid call.
	path, err := filepath.Abs(a.OutputPath)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".audio-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	mp3, left, err := c.post(body)
	if err != nil {
		return "", err
	}
	if _, err := tmp.Write(mp3); err != nil {
		return "", err
	}
	if err := tmp.Chmod(0o644); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return fmt.Sprintf("Wrote %s (%d bytes, MP3 44.1 kHz). Left for this issue: %s.", path, len(mp3), left), nil
}

func (c *client) post(body obj) ([]byte, string, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, "", err
	}
	rq, err := http.NewRequest("POST", c.base+"/v1/audio", bytes.NewReader(b))
	if err != nil {
		return nil, "", err
	}
	rq.Header.Set("Authorization", "Bearer "+c.tok)
	rq.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 9 * time.Minute}).Do(rq)
	if err != nil {
		return nil, "", fmt.Errorf("audio service: %w", err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		if json.Unmarshal(out, &e) == nil && e.Error != "" {
			return nil, "", errors.New(e.Error)
		}
		return nil, "", fmt.Errorf("audio service: HTTP %d", resp.StatusCode)
	}
	if err != nil {
		return nil, "", fmt.Errorf("audio service: %w", err)
	}
	var l struct {
		Voice  int `json:"voice_chars"`
		Sounds int `json:"sounds"`
		Music  int `json:"music"`
	}
	_ = json.Unmarshal([]byte(resp.Header.Get("X-Audio-Left")), &l)
	return out, fmt.Sprintf("%d voice characters, %d sounds, %d music tracks", l.Voice, l.Sounds, l.Music), nil
}
