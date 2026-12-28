package broker

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// lineScanner splits incoming byte chunks into newline-delimited lines up to
// maxLineBytes, ignoring oversized lines without erroring.
type lineScanner struct {
	maxLineBytes int
	buf          []byte
	overflow     bool
}

func (s *lineScanner) feed(chunk []byte, onLine func([]byte)) {
	if len(chunk) == 0 {
		return
	}
	maxLen := s.maxLineBytes
	if maxLen <= 0 {
		maxLen = defaultMaxGuardLineBytes
	}
	for len(chunk) > 0 {
		nl := bytes.IndexByte(chunk, '\n')
		if nl < 0 {
			if !s.overflow {
				if len(s.buf)+len(chunk) > maxLen {
					s.overflow = true
					s.buf = nil
				} else {
					s.buf = append(s.buf, chunk...)
				}
			}
			return
		}
		part := chunk[:nl]
		chunk = chunk[nl+1:]
		if s.overflow {
			s.overflow = false
			s.buf = nil
			continue
		}
		if len(s.buf) == 0 {
			if len(part) <= maxLen {
				onLine(part)
			}
		} else {
			if len(s.buf)+len(part) <= maxLen {
				s.buf = append(s.buf, part...)
				onLine(s.buf)
			}
			if cap(s.buf) > maxRetainedLineCap {
				s.buf = nil
			} else {
				s.buf = s.buf[:0]
			}
		}
	}
}

func (s *lineScanner) flush(onLine func([]byte)) {
	if !s.overflow && len(s.buf) > 0 {
		onLine(s.buf)
	}
	s.buf = nil
	s.overflow = false
}

// RateLimitWatcher passively scans stdout/stderr of a sandbox run for live
// usage updates (Claude rate_limit_event, Codex account/rateLimits/updated)
// and provider quota/rate-limit failure messages. It never alters stream bytes.
type RateLimitWatcher struct {
	prog    string
	onUsage func(*UsageView)
	now     func() time.Time

	mu            sync.Mutex
	outScan       lineScanner
	errScan       lineScanner
	quotaHit      bool
	reason        string
	resets        time.Time
	resultIsError bool
}

// NewRateLimitWatcher creates a watcher for a sandbox run program.
func NewRateLimitWatcher(prog string, onUsage func(*UsageView)) *RateLimitWatcher {
	p, ok := wire.ProgramOf(prog)
	if !ok {
		p = prog
	}
	return &RateLimitWatcher{
		prog:    p,
		onUsage: onUsage,
		now:     time.Now,
		outScan: lineScanner{maxLineBytes: defaultMaxGuardLineBytes},
		errScan: lineScanner{maxLineBytes: 64 << 10},
	}
}

// FeedStdout inspects one raw stdout chunk without mutating it.
func (w *RateLimitWatcher) FeedStdout(chunk []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.outScan.feed(chunk, w.scanStdoutLine)
}

// FeedStderr inspects one raw stderr chunk without mutating it.
func (w *RateLimitWatcher) FeedStderr(chunk []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.errScan.feed(chunk, w.scanTextLine)
}

// Flush processes any trailing partial line when the stream ends.
func (w *RateLimitWatcher) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.outScan.flush(w.scanStdoutLine)
	w.errScan.flush(w.scanTextLine)
}

// QuotaHit reports whether a quota or rate-limit error was observed during the
// run, along with the clipped reason and reset timestamp if known.
func (w *RateLimitWatcher) QuotaHit() (hit bool, reason string, resets time.Time, resultIsError bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.quotaHit, w.reason, w.resets, w.resultIsError
}

func (w *RateLimitWatcher) recordHit(reason string) {
	w.quotaHit = true
	if w.reason == "" {
		w.reason = clip(strings.TrimSpace(reason), 240)
	}
	if d := resetInText(reason); w.resets.IsZero() && d > 0 {
		w.resets = w.currentTime().Add(d + resetTextMargin)
	}
}

// resetTextMargin is added to a time in a text: the text cuts parts of a second, and a
// run that starts too early only gets the same refusal.
const resetTextMargin = time.Minute

// The words of Antigravity, for example "Resets in 21h38m49s.".
var resetText = regexp.MustCompile(`(?i)\bresets in ((?:\d{1,3} ?[dhms] ?)+)`)

// resetInText gives the time until the reset that an error text names, or 0. A time of
// more than 31 days is not a reset of a subscription.
func resetInText(s string) time.Duration {
	m := resetText.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	units := map[byte]time.Duration{'d': 24 * time.Hour, 'h': time.Hour, 'm': time.Minute, 's': time.Second}
	var sum time.Duration
	n := 0
	for _, c := range []byte(strings.ToLower(m[1])) {
		switch {
		case c >= '0' && c <= '9':
			n = n*10 + int(c-'0')
		case c != ' ':
			sum += time.Duration(n) * units[c]
			n = 0
		}
	}
	if sum > 31*24*time.Hour {
		return 0
	}
	return sum
}

func (w *RateLimitWatcher) currentTime() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

func (w *RateLimitWatcher) scanStdoutLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return
	}
	if trimmed[0] == '{' {
		switch w.prog {
		case wire.ProgramClaude:
			if w.scanClaudeJSON(trimmed) {
				return
			}
		case wire.ProgramCodex:
			if w.scanCodexJSON(trimmed) {
				return
			}
		}
		if w.scanJSONError(trimmed) {
			return
		}
	}
	w.scanTextLine(trimmed)
}

// scanJSONError looks at one JSON object line of an agent protocol. It gives
// true when the line is a JSON object, and then the line is not read as text:
// such a line can carry the text of the user, of a tool or of the model, and
// quota words in that text are not an error of the provider. Only the "error"
// member of the object can be a quota hit.
func (w *RateLimitWatcher) scanJSONError(line []byte) bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(line, &obj) != nil {
		return false
	}
	if e := bytes.TrimSpace(obj["error"]); len(e) > 0 && !bytes.Equal(e, []byte("null")) {
		if isQuotaText(w.prog, string(e)) {
			w.recordHit(string(e))
		}
	}
	return true
}

func (w *RateLimitWatcher) scanClaudeJSON(line []byte) bool {
	var env struct {
		Type          string          `json:"type"`
		RateLimitInfo json.RawMessage `json:"rate_limit_info"`
		IsError       bool            `json:"is_error"`
		Result        string          `json:"result"`
		Errors        []string        `json:"errors"`
	}
	if json.Unmarshal(line, &env) != nil {
		return false
	}
	switch env.Type {
	case "rate_limit_event":
		if v, reset := parseClaudeRateLimitJSON(env.RateLimitInfo, w.currentTime()); v != nil {
			// The time of a window that is not full is not the end of a limit.
			if v.Limited && reset.After(w.resets) {
				w.resets = reset
			}
			if v.Limited {
				w.recordHit("claude rate_limit_event rejected")
			}
			if w.onUsage != nil {
				w.onUsage(v)
			}
		}
		return true
	case "result":
		if env.IsError {
			w.resultIsError = true
			msg := env.Result
			if msg == "" && len(env.Errors) > 0 {
				msg = strings.Join(env.Errors, "; ")
			}
			if isQuotaText(wire.ProgramClaude, msg) {
				w.recordHit(msg)
			}
		}
		return true
	}
	return false
}

func (w *RateLimitWatcher) scanCodexJSON(line []byte) bool {
	var env struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(line, &env) != nil {
		return false
	}
	if env.Method == "account/rateLimits/updated" {
		if v, reset := parseCodexRateLimitParams(env.Params, w.currentTime()); v != nil {
			if !reset.IsZero() && (w.resets.IsZero() || reset.After(w.resets)) {
				w.resets = reset
			}
			if w.onUsage != nil {
				w.onUsage(v)
			}
		}
		return true
	}
	if env.Error != nil && isQuotaText(wire.ProgramCodex, env.Error.Message) {
		w.recordHit(env.Error.Message)
		return true
	}
	if env.Method == "error" || env.Method == "turn/failed" {
		if isQuotaText(wire.ProgramCodex, string(env.Params)) {
			w.recordHit(string(env.Params))
		}
		return true
	}
	return false
}

func (w *RateLimitWatcher) scanTextLine(line []byte) {
	s := strings.TrimSpace(string(line))
	if s == "" {
		return
	}
	if isQuotaText(w.prog, s) {
		w.recordHit(s)
	}
}

func isQuotaText(prog, s string) bool {
	if s == "" {
		return false
	}
	l := strings.ToLower(s)
	switch prog {
	case wire.ProgramClaude:
		return containsAnyStr(l,
			"hit your session limit",
			"hit your weekly limit",
			"hit your 5-hour limit",
			"you've hit your limit",
			"you\u2019ve hit your limit",
			"monthly usage limit",
			"usage limit",
			"rate_limit_error",
			"http 429",
			"status 429",
		)
	case wire.ProgramCodex:
		return containsAnyStr(l,
			"usage limit",
			"you've hit your usage limit",
			"rate limit",
			"rate_limit_exceeded",
			"insufficient_quota",
			"http 429",
			"status 429",
		)
	case wire.ProgramAgy:
		return containsAnyStr(l,
			"resource_exhausted",
			"quota",
			"rate limit",
			"rate_limit",
			"usage limit",
			"http 429",
			"status 429",
		)
	case wire.ProgramGrok:
		return containsAnyStr(l,
			"resource_exhausted",
			"insufficient_balance",
			"credits",
			"quota",
			"usage limit",
			"rate limit",
			"http 429",
			"status 429",
		)
	default:
		return containsAnyStr(l, "usage limit", "quota", "rate limit", "http 429")
	}
}

func containsAnyStr(s string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(s, n) {
			return true
		}
	}
	return false
}

type claudeRLWin struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *int64   `json:"resetsAt"`
	Status      string   `json:"status"`
}

// parseClaudeRateLimitJSON reads one rate_limit_info. The time is the end of the
// limit: the latest of the time that Claude gives for it and the resets of the
// full windows. With none of them, a refusal gives the latest reset.
func parseClaudeRateLimitJSON(raw json.RawMessage, now time.Time) (*UsageView, time.Time) {
	if len(raw) == 0 {
		return nil, time.Time{}
	}
	var info struct {
		Status         string                 `json:"status"`
		ResetsAt       *int64                 `json:"resetsAt"`
		RateLimitType  string                 `json:"rateLimitType"`
		Utilization    *float64               `json:"utilization"`
		UnifiedWindows map[string]claudeRLWin `json:"unifiedWindows"`
	}
	if json.Unmarshal(raw, &info) != nil {
		return nil, time.Time{}
	}
	windowNames := map[string]string{
		"five_hour": "5 hours",
		"5h":        "5 hours",
		"seven_day": "7 days",
		"7d":        "7 days",
	}
	byName := map[string]UsageWindow{}
	addWin := func(key string, util *float64, resetsAt *int64) {
		name, ok := windowNames[key]
		if !ok {
			return
		}
		var uw UsageWindow
		uw.Name = name
		if util != nil {
			pct := *util
			if pct <= 1.0 && pct >= 0 {
				pct *= 100
			}
			uw.UsedPercent = float64(int(pct*10+0.5)) / 10
		}
		if resetsAt != nil && *resetsAt > 0 {
			uw.Resets = time.Unix(*resetsAt, 0).UTC()
		}
		if uw.UsedPercent > 0 || !uw.Resets.IsZero() {
			byName[name] = uw
		}
	}
	if info.RateLimitType != "" {
		addWin(info.RateLimitType, info.Utilization, info.ResetsAt)
	}
	for k, win := range info.UnifiedWindows {
		addWin(k, win.Utilization, win.ResetsAt)
	}
	var reset time.Time
	if info.ResetsAt != nil && *info.ResetsAt > 0 {
		reset = time.Unix(*info.ResetsAt, 0).UTC()
	}
	limited := info.Status != "" && info.Status != "allowed" && info.Status != "allowed_warning"
	if len(byName) == 0 && !limited {
		return nil, reset
	}
	v := &UsageView{
		Limited: limited,
		Checked: now.UTC(),
		Windows: make([]UsageWindow, 0, len(byName)),
	}
	var latest time.Time
	for _, n := range []string{"5 hours", "7 days"} {
		if uw, ok := byName[n]; ok {
			v.Windows = append(v.Windows, uw)
			if uw.Resets.After(latest) {
				latest = uw.Resets
			}
			if uw.UsedPercent >= 100 && uw.Resets.After(reset) {
				reset = uw.Resets
			}
		}
	}
	if limited && reset.IsZero() {
		reset = latest
	}
	return v, reset
}

func parseCodexRateLimitParams(raw json.RawMessage, now time.Time) (*UsageView, time.Time) {
	if len(raw) == 0 {
		return nil, time.Time{}
	}
	var params struct {
		RateLimits *struct {
			LimitID  *string `json:"limitId"`
			PlanType *string `json:"planType"`
			Reached  *string `json:"rateLimitReachedType"`
			Primary  *struct {
				UsedPercent        *float64 `json:"usedPercent"`
				WindowDurationMins *int64   `json:"windowDurationMins"`
				ResetsAt           *int64   `json:"resetsAt"`
			} `json:"primary"`
			Secondary *struct {
				UsedPercent        *float64 `json:"usedPercent"`
				WindowDurationMins *int64   `json:"windowDurationMins"`
				ResetsAt           *int64   `json:"resetsAt"`
			} `json:"secondary"`
		} `json:"rateLimits"`
	}
	if json.Unmarshal(raw, &params) != nil || params.RateLimits == nil {
		return nil, time.Time{}
	}
	rl := params.RateLimits
	if rl.LimitID != nil && *rl.LimitID != "" && *rl.LimitID != "codex" {
		return nil, time.Time{}
	}
	v := &UsageView{Checked: now.UTC(), Windows: []UsageWindow{}, Limited: rl.Reached != nil && *rl.Reached != ""}
	if rl.PlanType != nil {
		v.Plan = *rl.PlanType
	}
	var reset time.Time
	add := func(used *float64, mins, resetsAt *int64, fallback string) {
		if used == nil {
			return
		}
		name := fallback
		if mins != nil && *mins > 0 {
			name = windowName(*mins * 60)
		}
		uw := UsageWindow{Name: name, UsedPercent: *used}
		if resetsAt != nil && *resetsAt > 0 {
			uw.Resets = time.Unix(*resetsAt, 0).UTC()
		}
		if uw.UsedPercent >= 100 {
			v.Limited = true
			if !uw.Resets.IsZero() && (reset.IsZero() || uw.Resets.After(reset)) {
				reset = uw.Resets
			}
		}
		v.Windows = append(v.Windows, uw)
	}
	if rl.Primary != nil {
		add(rl.Primary.UsedPercent, rl.Primary.WindowDurationMins, rl.Primary.ResetsAt, "5 hours")
	}
	if rl.Secondary != nil {
		add(rl.Secondary.UsedPercent, rl.Secondary.WindowDurationMins, rl.Secondary.ResetsAt, "7 days")
	}
	if len(v.Windows) == 0 {
		return nil, time.Time{}
	}
	return v, reset
}
