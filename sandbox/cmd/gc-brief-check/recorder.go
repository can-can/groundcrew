package main

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// recordsDir has one folder for each run: <program>-<task ID>.
const recordsDir = "/records"

// holdTime is the time of a run. A comment must come while the run is active.
const holdTime = 12 * time.Second

// versions are the answers to --version. The daemon refuses an old version of a program.
var versions = map[string]string{
	"claude": "2.1.354 (Claude Code)",
	"codex":  "codex-cli 0.179.0",
	"agy":    "1.6.1",
	"grok":   "grok 1.0.116",
}

type object = map[string]any

func out(v any) {
	b, _ := json.Marshal(v)
	os.Stdout.Write(append(b, '\n'))
}

// record stands in for an agent program. It asks no model: it answers the protocol of the
// daemon, and keeps what the run got: the arguments, the input and the files.
func record(program string, args []string) {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println(versions[program])
		return
	}
	task := os.Getenv("MULTICA_TASK_ID")
	if task == "" {
		answer(program, bufio.NewReader(os.Stdin), 0)
		return
	}
	dir := filepath.Join(recordsDir, program+"-"+task)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	b, _ := json.Marshal(args)
	os.WriteFile(filepath.Join(dir, "argv.json"), b, 0o600)
	cwd, _ := os.Getwd()
	copyTree(cwd, filepath.Join(dir, "work"))
	if home := os.Getenv("CODEX_HOME"); home != "" && program == "codex" {
		copyTree(home, filepath.Join(dir, "codex-home"))
	}
	in, err := os.Create(filepath.Join(dir, "stdin.ndjson"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer in.Close()
	answer(program, bufio.NewReaderSize(io.TeeReader(os.Stdin, in), 1<<20), holdTime)
}

// answer speaks the protocol of program. With no hold it answers a question of the daemon
// about the program (its models).
func answer(program string, r *bufio.Reader, hold time.Duration) {
	switch {
	case program == "claude":
		claude(r, hold)
	case program == "codex" && hold > 0:
		codex(r, hold)
	case program == "codex":
		fmt.Println(`{"models":[]}`)
	case program == "grok":
		grok(r, max(hold, time.Second))
	case hold > 0:
		time.Sleep(hold)
		fmt.Println("done by the recorder")
	default:
		fmt.Println("gemini-neon")
	}
}

func messages(r *bufio.Reader) <-chan object {
	c := make(chan object)
	go func() {
		defer close(c)
		for {
			line, err := r.ReadBytes('\n')
			var v object
			if json.Unmarshal(line, &v) == nil {
				c <- v
			}
			if err != nil {
				return
			}
		}
	}()
	return c
}

func claude(r *bufio.Reader, hold time.Duration) {
	const session = "rec-session"
	var end <-chan time.Time
	var ids []any
	in := messages(r)
	for {
		select {
		case v, ok := <-in:
			if !ok {
				if in = nil; end == nil {
					return
				}
				continue
			}
			switch v["type"] {
			case "control_request":
				out(object{"type": "control_response", "response": object{"subtype": "success", "request_id": v["request_id"], "response": object{}}})
			case "user":
				id, _ := v["uuid"].(string)
				ids = append(ids, id)
				for _, state := range []string{"queued", "started"} {
					out(object{"type": "command_lifecycle", "command_uuid": id, "state": state, "uuid": newID(), "session_id": session})
				}
				if end == nil {
					out(object{"type": "system", "subtype": "init", "session_id": session, "model": "recorder", "tools": []any{}})
					end = time.After(hold)
				}
			}
		case <-end:
			for _, id := range ids {
				out(object{"type": "command_lifecycle", "command_uuid": id, "state": "completed", "uuid": newID(), "session_id": session})
			}
			out(object{"type": "result", "subtype": "success", "is_error": false, "duration_ms": 1, "duration_api_ms": 1, "num_turns": 1,
				"result": "done by the recorder", "stop_reason": "end_turn", "session_id": session, "total_cost_usd": 0,
				"usage": object{"input_tokens": 1, "output_tokens": 1}, "modelUsage": object{}, "permission_denials": []any{},
				"terminal_reason": "completed", "user_message_uuid": ids[len(ids)-1], "user_message_uuids": ids, "uuid": newID()})
			return
		}
	}
}

func codex(r *bufio.Reader, hold time.Duration) {
	var end <-chan time.Time
	in := messages(r)
	turn := object{"id": "turn-1", "items": []any{}, "status": "inProgress"}
	for {
		select {
		case v, ok := <-in:
			if !ok {
				return
			}
			id, has := v["id"]
			if !has {
				continue
			}
			res := object{}
			switch v["method"] {
			case "initialize":
				res = object{"userAgent": "recorder"}
			case "thread/start", "thread/resume":
				res = object{"thread": object{"id": "thread-1"}, "model": "recorder"}
			case "turn/start":
				res = object{"turn": turn}
				end = time.After(hold)
			case "turn/steer":
				res = object{"turnId": "turn-1"}
			}
			out(object{"jsonrpc": "2.0", "id": id, "result": res})
			if v["method"] == "turn/start" {
				out(object{"jsonrpc": "2.0", "method": "turn/started", "params": object{"threadId": "thread-1", "turn": turn}})
			}
		case <-end:
			end = nil
			out(object{"jsonrpc": "2.0", "method": "item/completed", "params": object{"threadId": "thread-1", "turnId": "turn-1",
				"item": object{"type": "agentMessage", "id": "i1", "text": "done by the recorder", "phase": "final_answer"}}})
			out(object{"jsonrpc": "2.0", "method": "turn/completed", "params": object{"threadId": "thread-1",
				"turn": object{"id": "turn-1", "items": []any{}, "status": "completed"}}})
		}
	}
}

func grok(r *bufio.Reader, hold time.Duration) {
	var end <-chan time.Time
	var prompt any
	in := messages(r)
	for {
		select {
		case v, ok := <-in:
			if !ok {
				return
			}
			id, has := v["id"]
			if !has {
				continue
			}
			res := object{}
			switch v["method"] {
			case "initialize":
				res = object{"protocolVersion": 1, "agentCapabilities": object{"loadSession": true},
					"authMethods": []any{object{"id": "cached_token", "name": "cached"}}}
			case "session/new", "session/load":
				res = object{"sessionId": "rec-session", "models": object{"currentModelId": "recorder",
					"availableModels": []any{object{"modelId": "recorder", "name": "recorder"}}}}
			case "session/prompt":
				if prompt == nil {
					prompt, end = id, time.After(hold)
					continue
				}
				res = object{"stopReason": "end_turn"}
			}
			out(object{"jsonrpc": "2.0", "id": id, "result": res})
		case <-end:
			end = nil
			out(object{"jsonrpc": "2.0", "method": "session/update", "params": object{"sessionId": "rec-session",
				"update": object{"sessionUpdate": "agent_message_chunk", "content": object{"type": "text", "text": "done by the recorder"}}}})
			out(object{"jsonrpc": "2.0", "id": prompt, "result": object{"stopReason": "end_turn"}})
		}
	}
}

// copyTree copies the regular files below from. It follows no link.
func copyTree(from, to string) {
	filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() {
			os.MkdirAll(filepath.Join(to, rel), 0o700)
			return nil
		}
		if d.Type().IsRegular() {
			if b, err := os.ReadFile(p); err == nil {
				os.WriteFile(filepath.Join(to, rel), b, 0o600)
			}
		}
		return nil
	})
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}
