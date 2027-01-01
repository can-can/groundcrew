package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// runProbe sends a model probe (agy models, grok discovery) to the broker,
// which runs it in the probe sandbox where the login is. The body has no
// daemon env, cwd or paths.
func runProbe(prog string, stdin io.Reader, stdout, stderr io.Writer, env map[string]string, args []string, sigs <-chan os.Signal) int {
	body, _ := json.Marshal(wire.ProbeRequest{Program: prog, Argv: args})
	if prog == wire.ProgramGrok {
		stdin = grokProbeStdin(stdin)
	}
	return brokerRun(stdin, stdout, stderr, env, "/v1/probes", body, nil, nil, sigs)
}

// grokProbeCwd is the cwd the probe sandbox has (no mounts).
const grokProbeCwd = "/tmp"

// grokProbeStdin sets params.cwd of a JSON-RPC session/new line to /tmp: the
// daemon sends a temp dir that does not exist in the probe sandbox. Every
// other line passes byte for byte.
func grokProbeStdin(r io.Reader) io.Reader {
	return &grokStdin{br: bufio.NewReader(r)}
}

type grokStdin struct {
	br  *bufio.Reader
	buf []byte // the rest of the current line
	err error  // read error, given after buf is empty
}

func (g *grokStdin) Read(p []byte) (int, error) {
	for len(g.buf) == 0 {
		if g.err != nil {
			return 0, g.err
		}
		line, err := g.br.ReadBytes('\n')
		g.buf, g.err = rewriteSessionNew(line), err
	}
	n := copy(p, g.buf)
	g.buf = g.buf[n:]
	return n, nil
}

// rewriteSessionNew returns line with params.cwd = /tmp if line is a
// session/new request with object params; else line itself.
func rewriteSessionNew(line []byte) []byte {
	var msg map[string]json.RawMessage
	if json.Unmarshal(line, &msg) != nil {
		return line
	}
	var method string
	if json.Unmarshal(msg["method"], &method) != nil || method != "session/new" {
		return line
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(msg["params"], &params) != nil || params == nil {
		return line
	}
	params["cwd"], _ = json.Marshal(grokProbeCwd)
	var err error
	if msg["params"], err = json.Marshal(params); err != nil {
		return line
	}
	out, err := json.Marshal(msg)
	if err != nil {
		return line
	}
	if line[len(line)-1] == '\n' {
		out = append(out, '\n')
	}
	return out
}
