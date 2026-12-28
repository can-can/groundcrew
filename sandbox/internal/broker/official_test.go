package broker

import (
	"context"
	"encoding/json"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// askFix is a Manager whose sandboxes answer with one program script.
type askFix struct {
	fs   *fakeSandboxes
	m    *Manager
	seen *execdSeen
}

func newAskFix(t *testing.T, script func(c *ws.Conn)) *askFix {
	t.Helper()
	f := &askFix{fs: &fakeSandboxes{}, seen: &execdSeen{gotFrame: make(chan string, 64)}}
	f.m = newProbeManager(t, f.fs)
	must(t, os.WriteFile(filepath.Join(f.m.cfg.SecretsDir, "codex_auth.json"), []byte(testGrokAuth), 0o600))
	must(t, os.WriteFile(filepath.Join(f.m.cfg.SecretsDir, "gh_pat"), []byte("gh-shared\n"), 0o600))
	ex := fakeExecd(t, f.seen, script)
	f.fs.endpoint = Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772"}
	return f
}

// command is the shell command that the sandbox got.
func (f *askFix) command() string {
	f.seen.mu.Lock()
	defer f.seen.mu.Unlock()
	return f.seen.ptyBody["command"]
}

// idle fails when the probe run is not at its end.
func (f *askFix) idle(t *testing.T, prog string) {
	t.Helper()
	ks := f.m.keyState(key.ProbeKey(prog).ID())
	if ks.active != 0 || len(f.fs.creates) != 1 {
		t.Fatalf("after the question: active=%d creates=%d", ks.active, len(f.fs.creates))
	}
}

// rpcLine reads one JSON line that the broker writes to the program.
func rpcLine(c *ws.Conn) (m struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}) {
	var got []byte
	for !strings.HasSuffix(string(got), "\n") {
		mt, b, err := c.ReadMessage()
		if err != nil {
			return m
		}
		if mt == ws.TextMessage && strings.Contains(string(b), "stdin_close") {
			siExit(c, 0)
			return m
		}
		if mt == ws.BinaryMessage && len(b) > 0 && b[0] == wire.Stdin {
			got = append(got, b[1:]...)
		}
	}
	lines := strings.Split(strings.TrimSpace(string(got)), "\n")
	_ = json.Unmarshal([]byte(lines[len(lines)-1]), &m) // the notifications come before the request
	return m
}

// untilInputEnd reads until the broker closes the input of the program, then
// ends the program. It reports if the input was closed.
func untilInputEnd(c *ws.Conn) bool {
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			return false
		}
		if mt == ws.TextMessage && strings.Contains(string(b), "stdin_close") {
			siExit(c, 0)
			return true
		}
	}
}

// The line that claude 2.1.354 printed on 2026-12-28.
const claudeLimitLine = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1798491000,"rateLimitType":"five_hour","overageStatus":"rejected","isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":0.15,"resetsAt":1798491000,"status":"allowed"},"seven_day":{"utilization":0.68,"resetsAt":1798524000,"status":"allowed"}}}}` + "\n"

// The official Claude program tells the limits in the output of each run.
func TestAskUsageClaude(t *testing.T) {
	f := newAskFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, `{"type":"system","subtype":"init"}`+"\n"+claudeLimitLine[:50])
		siOut(c, wire.Stdout, claudeLimitLine[50:]+`{"type":"result","is_error":false,"result":"OK"}`+"\n")
		siExit(c, 0)
	})
	v, err := f.m.AskUsage(context.Background(), wire.ProgramClaude)
	if err != nil {
		t.Fatal(err)
	}
	if v.Limited || len(v.Windows) != 2 || v.Windows[0].Name != "5 hours" || v.Windows[0].UsedPercent != 15 || v.Windows[1].Name != "7 days" || v.Windows[1].UsedPercent != 68 || v.Windows[1].Resets.Unix() != 1798524000 {
		t.Fatalf("usage %+v", v)
	}
	cmd := f.command()
	for _, want := range []string{"cd '/tmp' && exec claude '-p'", "'--tools' ''", "'--strict-mcp-config'", "'--no-session-persistence'", "'stream-json'"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("the command has no %s: %s", want, cmd)
		}
	}
	env := ""
	for _, u := range f.fs.uploads {
		if strings.HasPrefix(u.path, envDir+"/") {
			env += u.data
		}
	}
	if !strings.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN='cc-tok'\n") || strings.Contains(env, "GH_TOKEN") || strings.Contains(env, "GC_JOBS") {
		t.Fatalf("env of the question:\n%s", env)
	}
	f.idle(t, wire.ProgramClaude)
}

// At the limit the program ends with an error, and its output still has the values.
func TestAskUsageClaudeAtTheLimit(t *testing.T) {
	f := newAskFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"seven_day","utilization":1.0,"resetsAt":1798524000,"unifiedWindows":{"five_hour":{"utilization":0.52,"resetsAt":1798491000},"seven_day":{"utilization":1.0,"resetsAt":1798524000}}}}`+"\n")
		siExit(c, 1)
	})
	v, err := f.m.AskUsage(context.Background(), wire.ProgramClaude)
	if err != nil || !v.Limited || len(v.Windows) != 2 {
		t.Fatalf("usage %+v, error %v", v, err)
	}
	f = newAskFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, `{"type":"result","is_error":true,"result":"You've hit your limit · resets 3pm"}`+"\n")
		siExit(c, 1)
	})
	if v, err = f.m.AskUsage(context.Background(), wire.ProgramClaude); err != nil || !v.Limited {
		t.Fatalf("with no event: usage %+v, error %v", v, err)
	}
}

// M2: Claude prints an allowed rate_limit_event and then hits the quota in its
// result error: the view still reports Limited.
func TestAskUsageClaudeAllowedThenQuotaHit(t *testing.T) {
	f := newAskFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, claudeLimitLine+`{"type":"result","is_error":true,"result":"You've hit your 5-hour limit · resets 5pm"}`+"\n")
		siExit(c, 1)
	})
	v, err := f.m.AskUsage(context.Background(), wire.ProgramClaude)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Limited || len(v.Windows) != 2 {
		t.Fatalf("usage %+v", v)
	}
}

// The answers of codex-cli 0.179.0 on 2026-12-28 (cut).
func TestAskUsageCodex(t *testing.T) {
	closed := make(chan bool, 1)
	var methods []string
	f := newAskFix(t, func(c *ws.Conn) {
		m := rpcLine(c)
		methods = append(methods, m.Method)
		siOut(c, wire.Stdout, `{"id":1,"result":{"userAgent":"groundcrew/0.179.0"}}`+"\n"+`{"method":"configWarning","params":{}}`+"\n")
		m = rpcLine(c)
		methods = append(methods, m.Method)
		siOut(c, wire.Stdout, `{"id":2,"result":{"ordinaryUsageAllowed":true,"rateLimits":{"limitId":"codex","primary":{"usedPercent":47,"windowDurationMins":300,"resetsAt":1798482652},"secondary":{"usedPercent":84,"windowDurationMins":10080,"resetsAt":1799047039},"planType":"plus","rateLimitReachedType":null},"accountId":"acct-7"}}`+"\n")
		closed <- untilInputEnd(c)
	})
	v, err := f.m.AskUsage(context.Background(), wire.ProgramCodex)
	if err != nil {
		t.Fatal(err)
	}
	if v.Plan != "plus" || v.Limited || len(v.Windows) != 2 || v.Windows[0] != (UsageWindow{Name: "5 hours", UsedPercent: 47, Resets: time.Unix(1798482652, 0).UTC()}) || v.Windows[1].Name != "7 days" || v.Windows[1].UsedPercent != 84 {
		t.Fatalf("usage %+v", v)
	}
	if !<-closed {
		t.Fatal("the broker did not close the input of the program")
	}
	if got := strings.Join(methods, " "); got != "initialize account/rateLimits/read" {
		t.Fatalf("methods %q", got)
	}
	if cmd := f.command(); !strings.HasSuffix(cmd, "exec codex 'app-server'") {
		t.Fatalf("command %q", cmd)
	}
	f.idle(t, wire.ProgramCodex)
}

func TestAskUsageCodexAtTheLimit(t *testing.T) {
	v, _ := parseCodexRateLimitParams(json.RawMessage(`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":99,"windowDurationMins":300,"resetsAt":1798482652},"rateLimitReachedType":"rate_limit_reached"}}`), time.Now())
	if v == nil || !v.Limited {
		t.Fatalf("usage %+v", v)
	}
}

// grokScript answers the dialog of Grok: the start with the sign-in methods,
// the sign-in, and the billing data.
func grokScript(methods, billing string, got *[]string) func(c *ws.Conn) {
	return func(c *ws.Conn) {
		answers := []string{`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"authMethods":` + methods + `}}`, `{"jsonrpc":"2.0","id":2,"result":{"_meta":{"email":"owner@example.com"}}}`, `{"jsonrpc":"2.0","id":3,` + billing + `}`}
		for _, a := range answers {
			m := rpcLine(c)
			if m.Method == "" {
				return
			}
			*got = append(*got, m.Method)
			siOut(c, wire.Stdout, `{"jsonrpc":"2.0","method":"_x.ai/models/update","params":{}}`+"\n"+a+"\n")
		}
		untilInputEnd(c)
	}
}

func TestAskUsageGrok(t *testing.T) {
	const cached = `[{"id":"cached_token"},{"id":"grok.com"}]`
	week := time.Date(2026, 12, 30, 22, 52, 33, 109000000, time.UTC)
	for _, tc := range []struct {
		name, billing string
		want          UsageWindow
		limited       bool
	}{
		{"week", `"result":{"config":{"creditUsagePercent":68.0,"currentPeriod":{"type":"USAGE_PERIOD_TYPE_WEEKLY","end":"2026-12-30T22:52:33.109+00:00"}},"subscription_tier":"SuperGrok"}`, UsageWindow{Name: "7 days", UsedPercent: 68, Resets: week}, false},
		{"nothing used", `"result":{"config":{"currentPeriod":{"type":"USAGE_PERIOD_TYPE_WEEKLY","end":"2026-12-30T22:52:33.109+00:00"}}}`, UsageWindow{Name: "7 days", Resets: week}, false},
		{"month, full", `"result":{"config":{"creditUsagePercent":100,"currentPeriod":{"type":"USAGE_PERIOD_TYPE_MONTHLY","end":"2026-12-30T22:52:33.109+00:00"}}}`, UsageWindow{Name: "Month", UsedPercent: 100, Resets: week}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			f := newAskFix(t, grokScript(cached, tc.billing, &got))
			v, err := f.m.AskUsage(context.Background(), wire.ProgramGrok)
			if err != nil {
				t.Fatal(err)
			}
			if len(v.Windows) != 1 || v.Windows[0] != tc.want || v.Limited != tc.limited {
				t.Fatalf("usage %+v", v)
			}
			if s := strings.Join(got, " "); s != "initialize authenticate _x.ai/billing" {
				t.Fatalf("methods %q", s)
			}
			f.idle(t, wire.ProgramGrok)
		})
	}
	for name, billing := range map[string]string{
		"an error answer":    `"error":{"code":-32000,"message":"Authentication required","data":"secret-detail"}`,
		"no usage data":      `"result":{"config":{}}`,
		"no config":          `"result":{}`,
		"not the right type": `"result":[]`,
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			f := newAskFix(t, grokScript(cached, billing, &got))
			if v, err := f.m.AskUsage(context.Background(), wire.ProgramGrok); err == nil || err.Error() != "Grok gave no usage data" {
				t.Fatalf("usage %+v, error %v", v, err)
			}
			f.idle(t, wire.ProgramGrok)
		})
	}
}

// Grok 1.0.116 gives no answer to an authenticate request when it has no good
// sign-in (it waits for a browser). The broker does not ask then.
func TestAskUsageGrokWithNoGoodSignIn(t *testing.T) {
	var got []string
	f := newAskFix(t, grokScript(`[{"id":"grok.com"}]`, `"result":{}`, &got))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if v, err := f.m.AskUsage(ctx, wire.ProgramGrok); err == nil || err.Error() != "Grok gave no usage data" {
		t.Fatalf("usage %+v, error %v", v, err)
	}
	if s := strings.Join(got, " "); s != "initialize" {
		t.Fatalf("methods %q", s)
	}
	f.idle(t, wire.ProgramGrok)
}

func TestAskUsageAgy(t *testing.T) {
	// A program from outside cannot ask this through POST /v1/probes.
	f := newAskFix(t, func(c *ws.Conn) {
		_ = c.WriteMessage(ws.BinaryMessage, append([]byte{wire.Replay, 0, 0, 0, 0, 0, 0, 0, 0}, sampleAgyCLIUsage[:40]...))
		siOut(c, wire.Stderr, "ignored log\n")
		siOut(c, wire.Stdout, sampleAgyCLIUsage[40:])
		siExit(c, 0)
	})
	if _, err := f.m.StartProbe(context.Background(), wire.ProbeRequest{Program: wire.ProgramAgy, Argv: []string{"usage", "--json"}}); err == nil {
		t.Fatal("StartProbe accepted usage --json")
	}
	v, err := f.m.AskUsage(context.Background(), wire.ProgramAgy)
	if err != nil {
		t.Fatal(err)
	}
	// Only the Gemini models stay: the Claude and GPT group at 100% does not make the row "limit reached".
	w := v.Windows
	if v.Limited || len(w) != 2 || w[0].Group != "Gemini Models" || w[0].Name != "5 hours" || w[0].UsedPercent != 60 || !w[0].Resets.Equal(time.Date(2026, 12, 10, 7, 43, 50, 0, time.UTC)) ||
		w[1].Name != "7 days" || w[1].UsedPercent != 70 || !w[1].Resets.Equal(time.Date(2026, 12, 13, 23, 42, 53, 0, time.UTC)) {
		t.Fatalf("usage %+v", v)
	}
	if cmd := f.command(); !strings.HasSuffix(cmd, "cd '/tmp' && exec agy 'usage' '--json'") {
		t.Fatalf("command %q", cmd)
	}
	f.idle(t, wire.ProgramAgy)
}

// With no sign-in there is no sandbox and a clear text.
func TestAskUsageWithNoSignIn(t *testing.T) {
	f := newAskFix(t, func(c *ws.Conn) {})
	for _, s := range []string{"claude_oauth_token", "codex_auth.json", "grok_auth.json", "agy_auth.json"} {
		must(t, os.Remove(filepath.Join(f.m.cfg.SecretsDir, s)))
	}
	for prog, name := range map[string]string{wire.ProgramClaude: "Claude", wire.ProgramCodex: "Codex", wire.ProgramGrok: "Grok", wire.ProgramAgy: "Antigravity"} {
		if _, err := f.m.AskUsage(context.Background(), prog); err == nil || err.Error() != "there is no "+name+" sign-in to ask with" {
			t.Errorf("%s: %v", prog, err)
		}
	}
	if len(f.fs.creates) != 0 {
		t.Fatalf("%d sandboxes", len(f.fs.creates))
	}
	if _, err := f.m.AskUsage(context.Background(), "other"); err == nil {
		t.Fatal("a program with no usage data gave an answer")
	}
}

// A program that fails or hangs gives a text with no detail of its output, and
// no run stays open.
func TestAskUsageProgramFails(t *testing.T) {
	f := newAskFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, "token agy-secret-xyz refused\n")
		siExit(c, 1)
	})
	if _, err := f.m.AskUsage(context.Background(), wire.ProgramAgy); err == nil || err.Error() != "Antigravity gave no usage data" {
		t.Fatalf("exit 1: %v", err)
	}
	f.idle(t, wire.ProgramAgy)

	f = newAskFix(t, func(c *ws.Conn) { siExit(c, 1) }) // the program ends before the first answer
	if _, err := f.m.AskUsage(context.Background(), wire.ProgramCodex); err == nil || err.Error() != "Codex gave no usage data" {
		t.Fatalf("early end: %v", err)
	}
	f.idle(t, wire.ProgramCodex)

	stopped := make(chan string, 8)
	f = newAskFix(t, func(c *ws.Conn) { // the program never answers
		for {
			mt, b, err := c.ReadMessage()
			if err != nil {
				return
			}
			if mt == ws.TextMessage && strings.Contains(string(b), "SIGTERM") {
				stopped <- string(b)
				siExit(c, 143)
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := f.m.AskUsage(ctx, wire.ProgramCodex); err == nil || err.Error() != "the Codex program did not answer" {
		t.Fatalf("hang: %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the program got no SIGTERM")
	}
	f.idle(t, wire.ProgramCodex)
}

// The text of an error answer comes from the provider and can name the account.
// The log has only its number.
func TestTheLogHasNoTextOfTheProvider(t *testing.T) {
	logs := &lockedBuf{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	var got []string
	f := newAskFix(t, grokScript(`[{"id":"cached_token"}]`, `"error":{"code":-32000,"message":"owner@example.com has no plan","data":"team-7"}`, &got))
	if _, err := f.m.AskUsage(context.Background(), wire.ProgramGrok); err == nil {
		t.Fatal("no error")
	}
	if s := logs.String(); !strings.Contains(s, "usage: grok: no usage data (error -32000)") || strings.Contains(s, "owner@") || strings.Contains(s, "team-7") {
		t.Fatalf("log:\n%s", s)
	}
}

// A program that does not end by itself, and not at a SIGTERM, gets a SIGKILL. In
// other cases it stays in the sandbox, because execd does not end it.
func TestAProgramThatDoesNotEndIsKilled(t *testing.T) {
	was := endWait
	endWait = 20 * time.Millisecond
	t.Cleanup(func() { endWait = was })
	for name, answers := range map[string]bool{"after its answers": true, "at the time limit": false} {
		t.Run(name, func(t *testing.T) {
			signals := make(chan string, 1)
			f := newAskFix(t, func(c *ws.Conn) {
				if answers {
					rpcLine(c)
					siOut(c, wire.Stdout, `{"id":1,"result":{}}`+"\n")
					rpcLine(c)
					siOut(c, wire.Stdout, `{"id":2,"result":{"rateLimits":{"primary":{"usedPercent":47,"windowDurationMins":300,"resetsAt":1798482652}}}}`+"\n")
				}
				seen := ""
				for {
					mt, b, err := c.ReadMessage()
					if err != nil {
						signals <- seen
						return
					}
					for _, s := range []string{"SIGTERM", "SIGKILL"} {
						if mt == ws.TextMessage && strings.Contains(string(b), s) {
							seen += s + " "
						}
					}
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if v, err := f.m.AskUsage(ctx, wire.ProgramCodex); (err == nil) != answers {
				t.Fatalf("usage %+v, error %v", v, err)
			}
			if got := <-signals; got != "SIGTERM SIGKILL " {
				t.Fatalf("the program got %q", got)
			}
			f.idle(t, wire.ProgramCodex)
		})
	}
}

// The rule of the product: only the official programs talk to a model provider. The code of
// the broker, the adapters and the tools has no address of an API of one.
func TestNoDirectRequestToAModelProvider(t *testing.T) {
	bad := regexp.MustCompile(`https?://[^"\x60\s]*(anthropic\.com|claude\.ai|openai\.com|chatgpt\.com|x\.ai|grok\.com|googleapis\.com)`)
	files := 0
	err := filepath.WalkDir(filepath.Join("..", ".."), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "node_modules" || d.Name() == "dist") {
			return filepath.SkipDir
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		files++
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if bad.MatchString(line) {
				t.Errorf("%s:%d has the address of a model provider: %s", p, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil || files < 50 {
		t.Fatalf("read the sources: %d files, %v", files, err)
	}
}
