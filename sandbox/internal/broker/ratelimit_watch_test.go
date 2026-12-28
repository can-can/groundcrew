package broker

import (
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

func TestRateLimitWatcherClaude(t *testing.T) {
	var views []*UsageView
	w := NewRateLimitWatcher(wire.ProgramClaude, func(v *UsageView) {
		views = append(views, v)
	})
	w.now = func() time.Time { return time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC) }

	// Split across chunks to verify line buffering.
	ev := `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"seven_day","utilization":1.0,"resetsAt":1797314400,"unifiedWindows":{"five_hour":{"utilization":0.52,"resetsAt":1796868000},"seven_day":{"utilization":1.0,"resetsAt":1797314400}}}}` + "\n"
	w.FeedStdout([]byte(ev[:40]))
	w.FeedStdout([]byte(ev[40:]))
	w.FeedStdout([]byte(`{"type":"result","is_error":true,"result":"You've hit your weekly limit · resets Dec 15"}` + "\n"))

	if len(views) != 1 {
		t.Fatalf("got %d views, want 1", len(views))
	}
	v := views[0]
	if !v.Limited || len(v.Windows) != 2 {
		t.Fatalf("view: %+v", v)
	}
	if v.Windows[0].Name != "5 hours" || v.Windows[0].UsedPercent != 52 || v.Windows[1].Name != "7 days" || v.Windows[1].UsedPercent != 100 {
		t.Fatalf("windows: %+v", v.Windows)
	}
	hit, reason, resets, isErr := w.QuotaHit()
	if !hit || !isErr || reason == "" || !resets.Equal(time.Unix(1797314400, 0).UTC()) {
		t.Fatalf("QuotaHit: hit=%v isErr=%v reason=%q resets=%v", hit, isErr, reason, resets)
	}
}

// The 5-hour limit ends before the 7-day window: the reset is the time of the
// window that is full, not the latest time of all windows (seen on 23 Dec 2026:
// "resets 12:30am", but the block was 5 days).
func TestRateLimitWatcherClaudeResetIsOfTheFullWindow(t *testing.T) {
	const five, week = 1796868000, 1797314400
	allowedWeek := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","rateLimitType":"seven_day","utilization":0.8,"resetsAt":1797314400}}`
	hit := `{"type":"result","is_error":true,"result":"You've hit your 5-hour limit"}`
	cases := []struct {
		name  string
		lines []string
		want  int64
	}{
		{"5 hours full", []string{`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","utilization":1.0,"resetsAt":1796868000,"unifiedWindows":{"five_hour":{"utilization":1.0,"resetsAt":1796868000},"seven_day":{"utilization":0.8,"resetsAt":1797314400}}}}`, hit}, five},
		{"a warning of the week came before", []string{allowedWeek, `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":1796868000}}`, hit}, five},
		{"both full", []string{`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":1796868000,"unifiedWindows":{"five_hour":{"utilization":1.0,"resetsAt":1796868000},"seven_day":{"utilization":1.0,"resetsAt":1797314400}}}}`, hit}, week},
		{"no time of the limit, one full window", []string{`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","unifiedWindows":{"five_hour":{"utilization":1.0,"resetsAt":1796868000},"seven_day":{"utilization":0.8,"resetsAt":1797314400}}}}`, hit}, five},
		{"no time of the limit, no full window", []string{`{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","unifiedWindows":{"five_hour":{"utilization":0.9,"resetsAt":1796868000},"seven_day":{"utilization":0.8,"resetsAt":1797314400}}}}`, hit}, week},
		{"only a warning, then the text", []string{allowedWeek, hit}, 0},
	}
	for _, c := range cases {
		w := NewRateLimitWatcher(wire.ProgramClaude, nil)
		w.now = func() time.Time { return time.Unix(five-3600, 0) }
		for _, l := range c.lines {
			w.FeedStdout([]byte(l + "\n"))
		}
		got, _, resets, _ := w.QuotaHit()
		want := time.Time{}
		if c.want != 0 {
			want = time.Unix(c.want, 0)
		}
		if !got || !resets.Equal(want) {
			t.Errorf("%s: hit %v, resets %v, want %v", c.name, got, resets, want)
		}
	}
}

func TestRateLimitWatcherCodex(t *testing.T) {
	var views []*UsageView
	w := NewRateLimitWatcher(wire.ProgramCodex, func(v *UsageView) {
		views = append(views, v)
	})
	// Model-specific bucket should be ignored.
	w.FeedStdout([]byte(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"codex_bengalfox","primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1796866274}}}}` + "\n"))
	if len(views) != 0 {
		t.Fatalf("expected model-specific bucket ignored, got %+v", views)
	}
	w.FeedStdout([]byte(`{"method":"account/rateLimits/updated","params":{"rateLimits":{"limitId":"codex","planType":"plus","primary":{"usedPercent":47,"windowDurationMins":300,"resetsAt":1796866274},"secondary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":1796889884}}}}` + "\n"))
	if len(views) != 1 {
		t.Fatalf("got %d views, want 1", len(views))
	}
	if !views[0].Limited || views[0].Plan != "plus" || len(views[0].Windows) != 2 {
		t.Fatalf("codex view: %+v", views[0])
	}
	w.FeedStderr([]byte("Error: usage limit reached for your plan"))
	w.Flush()
	hit, _, resets, _ := w.QuotaHit()
	if !hit || !resets.Equal(time.Unix(1796889884, 0).UTC()) {
		t.Fatalf("codex QuotaHit: hit=%v resets=%v", hit, resets)
	}
}

func TestRateLimitWatcherAgyAndGrok(t *testing.T) {
	agy := NewRateLimitWatcher(wire.ProgramAgy, nil)
	agy.FeedStderr([]byte("HTTP 429 RESOURCE_EXHAUSTED: model quota exceeded\n"))
	if hit, _, _, _ := agy.QuotaHit(); !hit {
		t.Fatal("expected agy quota hit")
	}

	grok := NewRateLimitWatcher(wire.ProgramGrok, nil)
	grok.FeedStdout([]byte("api error: status 429 rate limit exceeded\n"))
	if hit, _, _, _ := grok.QuotaHit(); !hit {
		t.Fatal("expected grok quota hit")
	}

	normal := NewRateLimitWatcher(wire.ProgramClaude, nil)
	normal.FeedStdout([]byte(`{"type":"result","is_error":false,"result":"All tests passed."}` + "\n"))
	if hit, _, _, _ := normal.QuotaHit(); hit {
		t.Fatal("unexpected quota hit on clean run")
	}
}

// A line of the agent protocol that carries the text of a user, a tool or the
// model is not an error of the provider, also when the text has quota words.
func TestRateLimitWatcherIgnoresQuotaWordsInMessages(t *testing.T) {
	cases := []struct{ prog, line string }{
		{wire.ProgramGrok, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"Fix the usage limit page. It shows the wrong quota and credits."}}}}`},
		{wire.ProgramGrok, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"tool_call","toolCallId":"call-1","rawInput":{"command":"grep -rn 'rate limit' ."}}}}`},
		{wire.ProgramAgy, `{"event":"step_update","step":{"text":"The test for RESOURCE_EXHAUSTED and quota passes."}}`},
		{wire.ProgramClaude, `{"type":"assistant","message":{"content":[{"type":"text","text":"The broker shows a usage limit and HTTP 429."}]}}`},
		{wire.ProgramCodex, `{"method":"item/completed","params":{"item":{"text":"rate limit and usage limit are in the README"}}}`},
	}
	for _, c := range cases {
		w := NewRateLimitWatcher(c.prog, nil)
		w.FeedStdout([]byte(c.line + "\n"))
		w.Flush()
		if hit, reason, _, _ := w.QuotaHit(); hit {
			t.Errorf("%s: quota hit on a message line: %q", c.prog, reason)
		}
	}
}

// An error object of the protocol with a quota text is a quota hit.
func TestRateLimitWatcherSeesProtocolErrors(t *testing.T) {
	cases := []struct{ prog, line string }{
		{wire.ProgramGrok, `{"jsonrpc":"2.0","id":4,"error":{"code":-32603,"message":"Internal error","data":{"details":"status 429: rate limit exceeded"}}}`},
		{wire.ProgramGrok, `{"jsonrpc":"2.0","id":4,"error":{"code":429,"message":"You have run out of credits"}}`},
		{wire.ProgramAgy, `{"jsonrpc":"2.0","id":2,"error":{"code":429,"message":"RESOURCE_EXHAUSTED: Individual quota reached."}}`},
		{wire.ProgramAgy, `AGY_ERROR: {"short_error":"RESOURCE_EXHAUSTED (code 429): Individual quota reached.","error_code":429}`},
		{wire.ProgramCodex, `{"id":3,"error":{"message":"You've hit your usage limit."}}`},
	}
	for _, c := range cases {
		w := NewRateLimitWatcher(c.prog, nil)
		w.FeedStdout([]byte(c.line + "\n"))
		w.Flush()
		if hit, _, _, _ := w.QuotaHit(); !hit {
			t.Errorf("%s: no quota hit on %s", c.prog, c.line)
		}
	}
}

// Antigravity gives the end of its limit only in the text of the error.
func TestRateLimitWatcherReadsTheResetInTheText(t *testing.T) {
	now := time.Date(2026, 12, 27, 2, 4, 0, 0, time.UTC)
	for _, c := range []struct {
		prog, text string
		want       time.Duration // 0: no time
	}{
		{wire.ProgramAgy, "error: Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 21h38m49s.", 21*time.Hour + 38*time.Minute + 49*time.Second},
		{wire.ProgramAgy, `AGY_ERROR: {"short_error":"RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 11m28s.","error_code":429}`, 11*time.Minute + 28*time.Second},
		{wire.ProgramAgy, "Individual quota reached. Resets in 6d 23h.", 167 * time.Hour},
		{wire.ProgramAgy, "Individual quota reached.", 0},
		{wire.ProgramAgy, "Individual quota reached. Resets in the evening.", 0},
		{wire.ProgramAgy, "Individual quota reached. Resets in 999d.", 0},
	} {
		w := NewRateLimitWatcher(c.prog, nil)
		w.now = func() time.Time { return now }
		w.FeedStderr([]byte(c.text + "\n"))
		w.Flush()
		want := time.Time{}
		if c.want > 0 {
			want = now.Add(c.want + resetTextMargin)
		}
		if hit, _, resets, _ := w.QuotaHit(); !hit || !resets.Equal(want) {
			t.Errorf("%s: hit %v, resets %v, want %v", c.text, hit, resets, want)
		}
	}
}
