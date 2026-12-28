package broker

// What the broker asks the official programs. The broker sends no request to a
// model provider: each request with the sign-in of the owner comes from the
// official program, which runs in a sandbox. The broker starts the program and
// reads its output. renew.go has the renewal of the sign-ins.
//
// Here the questions are how much of the limits of each account is used
// (checked with the real programs on 2026-12-28):
//
//   - Claude (2.1.354): the program prints the limits in each run with
//     --output-format stream-json. The question is a run with a very short
//     prompt, no tools and the smallest model. It uses about 460 tokens.
//   - Codex (0.179.0): `codex app-server`, request account/rateLimits/read.
//   - Grok (1.0.116): `grok agent stdio`, request _x.ai/billing.
//   - Antigravity (1.6.1): `agy usage --json`. The program also refreshes its
//     sign-in in the probe key home.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// rpcCall is one JSON-RPC request over the input and output of a program.
type rpcCall struct {
	Needs  string // a text of the answer before; when it is not there, the dialog ends
	Notify string // a notification that goes directly before the request; "": none
	Method string
	Params string // JSON
}

// rpcAnswer is the answer to one rpcCall. One of the two is there.
type rpcAnswer struct {
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// rpcDialog sends calls one after the other: a call goes when the answer to
// the one before is there. An error answer ends the dialog.
type rpcDialog struct {
	calls   []rpcCall
	answers []rpcAnswer
}

// next gives the lines of the next call, or nil at the end of the dialog.
func (d *rpcDialog) next() []byte {
	n := len(d.answers)
	if n >= len(d.calls) || (n > 0 && d.answers[n-1].Result == nil) {
		return nil
	}
	c := d.calls[n]
	if c.Needs != "" && !bytes.Contains(d.answers[n-1].Result, []byte(c.Needs)) {
		return nil
	}
	var b strings.Builder
	if c.Notify != "" {
		fmt.Fprintf(&b, `{"jsonrpc":"2.0","method":%q}`+"\n", c.Notify)
	}
	params := c.Params
	if params == "" {
		params = "{}"
	}
	fmt.Fprintf(&b, `{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`+"\n", n+1, c.Method, params)
	return []byte(b.String())
}

// line takes one line of the output. It gives true when the line is the answer
// to the open call.
func (d *rpcDialog) line(line []byte) bool {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		rpcAnswer
	}
	if json.Unmarshal(line, &m) != nil || m.Method != "" || string(m.ID) != fmt.Sprint(len(d.answers)+1) {
		return false
	}
	if string(m.Result) == "null" {
		m.Result = nil
	}
	d.answers = append(d.answers, m.rpcAnswer)
	return true
}

// last is the result of the last call, or nil when it has no good answer.
func (d *rpcDialog) last() json.RawMessage {
	if len(d.answers) < len(d.calls) {
		return nil
	}
	return d.answers[len(d.answers)-1].Result
}

// problem is the number of an error answer, with no text of the provider, for
// the log.
func (d *rpcDialog) problem() string {
	if n := len(d.answers); n > 0 && d.answers[n-1].Result == nil {
		raw := bytes.TrimSpace(d.answers[n-1].Error)
		if len(raw) == 0 || string(raw) == "null" {
			return ""
		}
		var e struct {
			Code *int `json:"code"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Code != nil {
			return fmt.Sprintf("error %d", *e.Code)
		}
		return "error"
	}
	return ""
}

// endWait is how long a program has to end after the broker closed its input,
// and between SIGTERM and SIGKILL.
var endWait = 3 * time.Second

// talkTo reads the output of the program at conn until the program ends. With
// a dialog, it sends the calls and closes the input of the program after the
// last answer. When ctx ends or the program does not stop after its input
// closes, it gets SIGTERM and then SIGKILL before the connection closes. exited
// is true when execd sent an exit frame. out is the standard output, at most
// maxProbeOutput bytes.
func talkTo(ctx context.Context, conn *lockedConn, d *rpcDialog) (out []byte, code int, exited bool, err error) {
	var timerMu sync.Mutex
	var timers []*time.Timer
	done, killing := false, false
	defer func() {
		timerMu.Lock()
		done = true
		for _, tm := range timers {
			tm.Stop()
		}
		timerMu.Unlock()
	}()
	after := func(wait time.Duration, fn func()) {
		timerMu.Lock()
		defer timerMu.Unlock()
		if done {
			return
		}
		timers = append(timers, time.AfterFunc(wait, func() {
			timerMu.Lock()
			if done {
				timerMu.Unlock()
				return
			}
			timerMu.Unlock()
			fn()
		}))
	}
	kill := func() {
		timerMu.Lock()
		if done || killing {
			timerMu.Unlock()
			return
		}
		killing = true
		timerMu.Unlock()
		_ = conn.write(ws.TextMessage, textFrame(wire.TextFrame{Type: "signal", Signal: "SIGTERM"}))
		after(endWait, func() {
			_ = conn.write(ws.TextMessage, textFrame(wire.TextFrame{Type: "signal", Signal: "SIGKILL"}))
			after(min(endWait, time.Second), func() { conn.Close() })
		})
	}
	stop := context.AfterFunc(ctx, kill)
	defer stop()
	closed := false
	closeInput := func() {
		if closed {
			return
		}
		closed = true
		_ = conn.write(ws.TextMessage, textFrame(wire.TextFrame{Type: "stdin_close"}))
		if d != nil {
			// The answers are there: do not wait long for the end.
			after(endWait, kill)
		}
	}
	send := func() {
		if b := d.next(); b != nil {
			_ = conn.write(ws.BinaryMessage, append([]byte{wire.Stdin}, b...))
			return
		}
		closeInput()
	}
	if d == nil {
		closeInput()
	} else {
		send()
	}
	lines := lineScanner{maxLineBytes: maxProbeOutput}
	for {
		mt, b, err := conn.ReadMessage()
		if err != nil {
			switch {
			case ctx.Err() != nil:
				return out, -1, false, ctx.Err()
			case d != nil && closed:
				return out, 0, false, nil
			}
			return out, -1, false, fmt.Errorf("the connection to the program closed: %w", err)
		}
		if mt == ws.BinaryMessage {
			var chunk []byte
			switch {
			case len(b) > 1 && b[0] == wire.Stdout:
				chunk = b[1:]
			case len(b) > 9 && b[0] == wire.Replay:
				chunk = b[9:]
			}
			out = append(out, chunk[:min(len(chunk), maxProbeOutput-len(out))]...)
			if d != nil {
				lines.feed(chunk, func(l []byte) {
					if d.line(l) {
						send()
					}
				})
			}
			continue
		}
		var f wire.TextFrame
		if mt != ws.TextMessage || json.Unmarshal(b, &f) != nil || f.Type != "exit" {
			continue
		}
		if ctx.Err() != nil {
			return out, -1, true, ctx.Err()
		}
		if f.ExitCode == nil {
			return out, -1, true, errors.New("the program ended with no exit code")
		}
		return out, *f.ExitCode, true, nil
	}
}

// ask runs argv of prog in the probe sandbox of the program and reads its
// output to the end. The run has the sign-in of the program and no other token.
func (m *Manager) ask(ctx context.Context, prog string, argv []string, d *rpcDialog) (out []byte, code int, err error) {
	if prog == wire.ProgramClaude && m.claudeToken() == "" {
		return nil, 0, &NoSignInError{Program: prog}
	}
	// Do not cut off the create or resume of a sandbox half-way if ctx is
	// short; bound the start as postProbe does.
	startCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeStartTimeout)
	defer cancel()
	rr := wire.RunRequest{Key: key.ProbeKey(prog), Argv: argv, Cwd: probeCwd, Program: prog}
	run, err := m.startRun(startCtx, rr, nil, m.probeEnvFile(prog), false)
	if err != nil {
		return nil, 0, err
	}
	defer m.EndRun(run.ID)
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	run, ok := m.TakeRun(run.ID)
	if !ok {
		return nil, 0, errors.New("the run ended before its start")
	}
	c, err := dialExecd(ctx, &http.Client{Timeout: 30 * time.Second}, run)
	if err != nil {
		return nil, 0, err
	}
	conn := &lockedConn{Conn: c}
	defer conn.Close()
	out, code, _, err = talkTo(ctx, conn, d)
	return out, code, err
}

// The first request of a dialog. The programs tell the provider this name.
const (
	codexHello = `{"clientInfo":{"name":"groundcrew","title":"Groundcrew","version":"1"}}`
	grokHello  = `{"protocolVersion":1,"clientCapabilities":{},"clientInfo":{"name":"groundcrew","version":"1"}}`
	grokCached = `{"methodId":"cached_token"}`
)

// grokHasLogin is in the first answer of Grok when its login file is good.
const grokHasLogin = `"cached_token"`

// usageQuestion is how one program tells the usage of its account.
type usageQuestion struct {
	Name  string // of the program, for the owner
	Argv  []string
	Calls []rpcCall // empty: the program gets no input and ends by itself
	// Read gives nil when there is no usage data. last is the result of the
	// last call.
	Read func(out []byte, last json.RawMessage) *UsageView
}

var usageQuestions = map[string]usageQuestion{
	wire.ProgramClaude: {Name: "Claude", Argv: []string{"-p", "--model", "haiku", "--tools", "", "--system-prompt", "Answer with OK.",
		"--setting-sources", "", "--strict-mcp-config", "--no-session-persistence", "--output-format", "stream-json", "--verbose", "OK?"}, Read: readClaudeUsage},
	wire.ProgramCodex: {Name: "Codex", Argv: []string{"app-server"}, Calls: []rpcCall{
		{Method: "initialize", Params: codexHello},
		{Notify: "initialized", Method: "account/rateLimits/read"},
	}, Read: func(_ []byte, last json.RawMessage) *UsageView {
		v, _ := parseCodexRateLimitParams(last, time.Now())
		return v
	}},
	wire.ProgramGrok: {Name: "Grok", Argv: []string{"--no-auto-update", "agent", "stdio"}, Calls: []rpcCall{
		{Method: "initialize", Params: grokHello},
		// With no good sign-in, Grok gives no answer to this: it waits for a browser.
		{Needs: grokHasLogin, Method: "authenticate", Params: grokCached},
		{Method: "_x.ai/billing"},
	}, Read: func(_ []byte, last json.RawMessage) *UsageView { return parseGrokBilling(last) }},
	wire.ProgramAgy: {Name: "Antigravity", Argv: []string{"usage", "--json"}, Read: func(out []byte, _ json.RawMessage) *UsageView {
		v, _ := parseAgyCLIUsage(out)
		return v
	}},
}

// AskUsage asks the official program of prog how much of the limits of its
// account is used. No error text has a part of the output of the program.
func (m *Manager) AskUsage(ctx context.Context, prog string) (*UsageView, error) {
	q, ok := usageQuestions[prog]
	if !ok {
		return nil, fmt.Errorf("%s has no usage data", prog)
	}
	var d *rpcDialog
	if len(q.Calls) > 0 {
		d = &rpcDialog{calls: q.Calls}
	}
	out, code, err := m.ask(ctx, prog, q.Argv, d)
	var none *NoSignInError
	switch {
	case errors.As(err, &none):
		return nil, fmt.Errorf("there is no %s sign-in to ask with", q.Name)
	case errors.Is(err, ErrLoginEnded):
		return nil, fmt.Errorf("the %s sign-in ended", q.Name)
	case err != nil:
		log.Printf("usage: %s: %v", prog, err)
		return nil, fmt.Errorf("the %s program did not answer", q.Name)
	}
	var last json.RawMessage
	if d != nil {
		last = d.last()
	}
	if v := q.Read(out, last); v != nil {
		return v, nil
	}
	why := fmt.Sprintf("exit code %d", code)
	if d != nil && d.problem() != "" {
		why = d.problem()
	}
	log.Printf("usage: %s: no usage data (%s)", prog, why)
	return nil, fmt.Errorf("%s gave no usage data", q.Name)
}

// readClaudeUsage finds the limits in the output of a Claude run. At the limit
// the run fails, and the output still has them.
func readClaudeUsage(out []byte, _ json.RawMessage) *UsageView {
	var v *UsageView
	w := NewRateLimitWatcher(wire.ProgramClaude, func(got *UsageView) { v = got })
	w.FeedStdout(out)
	w.Flush()
	if hit, _, _, _ := w.QuotaHit(); hit {
		if v == nil {
			v = &UsageView{Windows: []UsageWindow{}}
		}
		v.Limited = true
	}
	return v
}

// parseGrokBilling reads the answer of Grok to _x.ai/billing.
func parseGrokBilling(raw json.RawMessage) *UsageView {
	var a struct {
		Config *struct {
			Period struct {
				Type string    `json:"type"`
				End  time.Time `json:"end"`
			} `json:"currentPeriod"`
			Used *float64 `json:"creditUsagePercent"`
		} `json:"config"`
	}
	if json.Unmarshal(raw, &a) != nil || a.Config == nil {
		return nil
	}
	// xAI can leave creditUsagePercent out when nothing is used (after the
	// reset of the period). An answer with a period is then 0% used. An
	// answer with no period and no percent has no usage data.
	used := 0.0
	if a.Config.Used != nil {
		used = *a.Config.Used
	} else if a.Config.Period.End.IsZero() {
		return nil
	}
	name := "Period"
	switch a.Config.Period.Type {
	case "USAGE_PERIOD_TYPE_WEEKLY":
		name = "7 days"
	case "USAGE_PERIOD_TYPE_MONTHLY":
		name = "Month"
	}
	return &UsageView{Limited: used >= 100, Windows: []UsageWindow{{Name: name, UsedPercent: used, Resets: a.Config.Period.End.UTC()}}}
}

// parseAgyCLIUsage parses the JSON stdout of `agy usage --json`.
func parseAgyCLIUsage(out []byte) (*UsageView, bool) {
	type cliUsage struct {
		Command struct {
			Data struct {
				Groups []struct {
					Name    string `json:"name"`
					Buckets []struct {
						Window string   `json:"window"`
						Left   *float64 `json:"remaining_fraction"`
						Reset  string   `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	var env cliUsage
	trimmed := bytes.TrimSpace(out)
	if json.Unmarshal(trimmed, &env) != nil {
		// If anything was printed before the JSON line, try the last JSON object line.
		parsed := false
		for _, line := range bytes.Split(trimmed, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 || line[0] != '{' {
				continue
			}
			var cand cliUsage
			if json.Unmarshal(line, &cand) == nil && len(cand.Command.Data.Groups) > 0 {
				env = cand
				parsed = true
			}
		}
		if !parsed {
			return nil, false
		}
	}
	v := &UsageView{Windows: []UsageWindow{}}
	names := map[string]string{"5h": "5 hours", "weekly": "7 days"}
	for _, g := range env.Command.Data.Groups {
		for _, want := range []string{"5h", "weekly"} {
			for _, bk := range g.Buckets {
				if bk.Window != want {
					continue
				}
				used := agyUsed(bk.Left)
				v.Limited = v.Limited || used >= 100
				v.Windows = append(v.Windows, UsageWindow{Group: clip(g.Name, 60), Name: names[want], UsedPercent: used, Resets: agyTime(bk.Reset)})
			}
		}
	}
	agyGeminiOnly(v)
	if len(v.Windows) == 0 {
		return nil, false
	}
	return v, true
}

// agyGeminiOnly keeps only the limits of the Gemini models. The agents use
// Antigravity only with Gemini models, so the limit of its Claude and GPT
// models must not show the row as "limit reached" or as free.
func agyGeminiOnly(v *UsageView) {
	keep := v.Windows[:0]
	v.Limited = false
	for _, w := range v.Windows {
		if strings.Contains(strings.ToLower(w.Group), "gemini") {
			keep = append(keep, w)
			v.Limited = v.Limited || w.UsedPercent >= 100
		}
	}
	v.Windows = keep
}

// agyUsed is the used percent of a bucket. A bucket with no remainingFraction
// is at 0: Google leaves a 0 out of the JSON.
func agyUsed(left *float64) float64 {
	if left == nil {
		return 100
	}
	return float64(int((1-*left)*1000+0.5)) / 10
}

func agyTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}
