package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/ws"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

var grokProbeArgv = []string{"--no-auto-update", "agent", "--always-approve", "stdio"}

func probeEnv(t *testing.T, url string) map[string]string {
	e := env(t, url)
	for _, k := range []string{"MULTICA_AGENT_ID", "MULTICA_TASK_ID", "MULTICA_TOKEN", "MULTICA_WORKSPACE_ID", "CLAUDE_CONFIG_DIR"} {
		delete(e, k)
	}
	e["HOME"] = "/home/node"
	return e
}

func noExec(t *testing.T) {
	old := execLocal
	execLocal = func(string, []string, []string) error { t.Fatal("execLocal called"); return nil }
	t.Cleanup(func() { execLocal = old })
}

func TestAgyModelsProbeGoesToBroker(t *testing.T) {
	noExec(t)
	fb := newBroker(t, func(c *ws.Conn) {
		c.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, "m1\tModel 1\n"...))
		c.WriteMessage(ws.TextMessage, exitFrame(0))
		time.Sleep(50 * time.Millisecond)
	})
	var out, errb bytes.Buffer
	code := RunProgram(wire.ProgramAgy, strings.NewReader(""), &out, &errb, probeEnv(t, fb.srv.URL), []string{"models"}, "/tmp/probe", make(chan os.Signal))
	if code != 0 || out.String() != "m1\tModel 1\n" {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.probes != 1 || fb.posts != 0 || fb.token != "secret" {
		t.Fatalf("probes=%d posts=%d tok=%q", fb.probes, fb.posts, fb.token)
	}
	if string(fb.probeBody) != `{"program":"agy","argv":["models"]}` {
		t.Fatalf("body %s", fb.probeBody)
	}
}

func TestGrokDiscoveryProbeGoesToBroker(t *testing.T) {
	noExec(t)
	init := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}` + "\n"
	sn := `{"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp/multica-grok-discovery-9","mcpServers":[]}}` + "\n"
	var mu sync.Mutex
	var got []byte
	fb := newBroker(t, func(c *ws.Conn) {
		for {
			mt, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			if mt == ws.BinaryMessage && len(b) > 0 && b[0] == wire.Stdin {
				mu.Lock()
				got = append(got, b[1:]...)
				mu.Unlock()
				continue
			}
			if mt == ws.TextMessage && strings.Contains(string(b), "stdin_close") {
				break
			}
		}
		c.WriteMessage(ws.TextMessage, exitFrame(0))
		time.Sleep(50 * time.Millisecond)
	})
	var out, errb bytes.Buffer
	code := RunProgram(wire.ProgramGrok, strings.NewReader(init+sn), &out, &errb, probeEnv(t, fb.srv.URL), grokProbeArgv, "/tmp/probe", make(chan os.Signal))
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
	fb.mu.Lock()
	body := string(fb.probeBody)
	n := fb.probes
	fb.mu.Unlock()
	if n != 1 {
		t.Fatalf("probes=%d", n)
	}
	want, _ := json.Marshal(wire.ProbeRequest{Program: "grok", Argv: grokProbeArgv})
	if body != string(want) {
		t.Fatalf("body %s", body)
	}
	mu.Lock()
	defer mu.Unlock()
	lines := strings.SplitAfter(string(got), "\n")
	if len(lines) < 2 || lines[0] != init {
		t.Fatalf("stdin %q", got)
	}
	var m struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Params  map[string]any
	}
	if err := json.Unmarshal([]byte(lines[1]), &m); err != nil || m.Params["cwd"] != "/tmp" {
		t.Fatalf("session/new %q", lines[1])
	}
	if m.JSONRPC != "2.0" || string(m.ID) != "2" {
		t.Fatalf("session/new lost jsonrpc or id: %q", lines[1])
	}
}

func TestGrokProbeStdinPassThrough(t *testing.T) {
	big := `{"method":"x","params":{"blob":"` + strings.Repeat("a", 100*1024) + `"}}` + "\n"
	sn := `{"method":"session/new","params":{"cwd":"/tmp/multica-grok-discovery-1","mcpServers":[]}}` + "\n"
	lines := []string{"not json\n", `{"method":"initialize","params":{}}` + "\n", sn, big, `{"method":"last"}`}
	out, err := io.ReadAll(grokProbeStdin(strings.NewReader(strings.Join(lines, ""))))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.SplitAfter(string(out), "\n")
	if len(got) != len(lines) {
		t.Fatalf("got %d lines", len(got))
	}
	for i, l := range lines {
		if i == 2 {
			continue
		}
		if got[i] != l {
			t.Fatalf("line %d changed: %.60q", i, got[i])
		}
	}
	if !strings.HasSuffix(got[2], "\n") {
		t.Fatal("newline lost")
	}
	var m struct {
		Method string
		Params map[string]any
	}
	if err := json.Unmarshal([]byte(got[2]), &m); err != nil || m.Method != "session/new" {
		t.Fatalf("session/new %q", got[2])
	}
	b, _ := json.Marshal(m.Params)
	if string(b) != `{"cwd":"/tmp","mcpServers":[]}` {
		t.Fatalf("params %s", b)
	}
}

func TestGrokProbeStdinKeepsNonObjectParams(t *testing.T) {
	in := `{"method":"session/new","params":[1]}` + "\n" + `{"method":"session/new"}` + "\n"
	out, _ := io.ReadAll(grokProbeStdin(strings.NewReader(in)))
	if string(out) != in {
		t.Fatalf("%q", out)
	}
}

func TestOtherProbesStayLocal(t *testing.T) {
	fb := newBroker(t, func(c *ws.Conn) {})
	var calls int
	old := execLocal
	execLocal = func(string, []string, []string) error { calls++; return nil }
	defer func() { execLocal = old }()
	cases := []struct {
		prog string
		args []string
	}{
		{wire.ProgramAgy, []string{"--version"}},
		{wire.ProgramAgy, []string{"-p", "/some-skill"}},
		{wire.ProgramGrok, []string{"--version"}},
	}
	for _, c := range cases {
		var out, errb bytes.Buffer
		if code := RunProgram(c.prog, strings.NewReader(""), &out, &errb, probeEnv(t, fb.srv.URL), c.args, "/tmp/probe", make(chan os.Signal)); code != 0 {
			t.Fatalf("%v: code=%d err=%q", c.args, code, errb.String())
		}
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if calls != len(cases) || fb.probes != 0 || fb.posts != 0 {
		t.Fatalf("calls=%d probes=%d posts=%d", calls, fb.probes, fb.posts)
	}
}

func TestProbeTaskEnvStillRefused(t *testing.T) {
	noExec(t)
	fb := newBroker(t, func(c *ws.Conn) {})
	e := probeEnv(t, fb.srv.URL)
	e["MULTICA_TASK_ID"] = "t1"
	var out, errb bytes.Buffer
	if code := RunProgram(wire.ProgramAgy, strings.NewReader(""), &out, &errb, e, []string{"models"}, "/tmp/probe", make(chan os.Signal)); code != 1 {
		t.Fatalf("code=%d", code)
	}
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.probes != 0 || fb.posts != 0 {
		t.Fatal("broker was called")
	}
}

func TestProbeBrokerNotFound(t *testing.T) {
	noExec(t)
	fb := newBroker(t, func(c *ws.Conn) {})
	fb.probeStatus = 404
	var out, errb bytes.Buffer
	code := RunProgram(wire.ProgramAgy, strings.NewReader(""), &out, &errb, probeEnv(t, fb.srv.URL), []string{"models"}, "/tmp/probe", make(chan os.Signal))
	if code != 1 || !strings.Contains(errb.String(), "404") {
		t.Fatalf("code=%d err=%q", code, errb.String())
	}
}
