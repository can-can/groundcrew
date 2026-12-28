// Package mcpserver is a small stdio MCP server for the tools in a sandbox.
// An agent program with no MCP support runs one tool from the shell.
package mcpserver

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// Obj is a JSON object.
type Obj = map[string]any

// Server has the tools of one program.
type Server struct {
	Name  string // of the MCP server; the program is <Name>-mcp
	Tools func() any
	// Call runs one tool and returns the content parts.
	Call func(tool string, args json.RawMessage) ([]any, error)
}

// Text is a text content part.
func Text(s string) any { return Obj{"type": "text", "text": s} }

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		ProtocolVersion string          `json:"protocolVersion"`
		Name            string          `json:"name"`
		Arguments       json.RawMessage `json:"arguments"`
	} `json:"params"`
}

// Serve answers one JSON-RPC message for each line until in ends. Tool calls
// run in parallel; it returns when all are done.
func (s *Server) Serve(in io.Reader, out io.Writer) error {
	var mu sync.Mutex
	var wg sync.WaitGroup
	defer wg.Wait()
	send := func(id json.RawMessage, field string, v any) {
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(out).Encode(Obj{"jsonrpc": "2.0", "id": id, field: v})
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, 4<<20)
	for sc.Scan() {
		var rq request
		if err := json.Unmarshal(sc.Bytes(), &rq); err != nil || len(rq.ID) == 0 {
			continue // a notification, or not a request
		}
		switch rq.Method {
		case "initialize":
			send(rq.ID, "result", Obj{"protocolVersion": rq.Params.ProtocolVersion, "capabilities": Obj{"tools": Obj{}},
				"serverInfo": Obj{"name": s.Name, "version": "1"}})
		case "ping":
			send(rq.ID, "result", Obj{})
		case "tools/list":
			send(rq.ID, "result", Obj{"tools": s.Tools()})
		case "tools/call":
			wg.Go(func() {
				parts, err := s.Call(rq.Params.Name, rq.Params.Arguments)
				if err != nil {
					parts = []any{Text(err.Error())}
				}
				send(rq.ID, "result", Obj{"content": parts, "isError": err != nil})
			})
		default:
			send(rq.ID, "error", Obj{"code": -32601, "message": "method not found"})
		}
	}
	return sc.Err()
}

// Main serves stdio, or runs one tool from the shell when args has one. It
// returns the exit code.
func (s *Server) Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	prog := s.Name + "-mcp"
	if len(args) == 0 {
		if err := s.Serve(stdin, stdout); err != nil {
			fmt.Fprintln(stderr, prog+":", err)
			return 1
		}
		return 0
	}
	if len(args) != 2 {
		fmt.Fprintf(stdout, "usage: %s TOOL 'JSON ARGUMENTS'\n", prog)
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(s.Tools())
		if args[0] == "help" {
			return 0
		}
		return 2
	}
	parts, err := s.Call(args[0], json.RawMessage(args[1]))
	if err != nil {
		fmt.Fprintln(stderr, prog+":", err)
		return 1
	}
	for _, p := range parts {
		var t struct{ Type, Text, MimeType string }
		b, _ := json.Marshal(p)
		_ = json.Unmarshal(b, &t)
		if t.Type == "text" {
			fmt.Fprintln(stdout, t.Text)
		} else {
			fmt.Fprintf(stdout, "[%s %s]\n", t.Type, t.MimeType)
		}
	}
	return 0
}
