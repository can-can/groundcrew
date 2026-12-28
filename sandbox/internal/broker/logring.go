package broker

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

// LogLine is one line of the broker log.
type LogLine struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

const (
	logRingLines = 200
	logLineMax   = 400
)

var logDateRe = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d `)

// LogRing keeps the last lines of the log (the log package writes one line
// in each call).
type LogRing struct {
	mu    sync.Mutex
	lines []LogLine
}

func (r *LogRing) Write(p []byte) (int, error) {
	s := strings.TrimSpace(logDateRe.ReplaceAllString(string(p), ""))
	if len(s) > logLineMax {
		s = strings.ToValidUTF8(s[:logLineMax], "") + "…"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, LogLine{time.Now().UTC(), s})
	if n := len(r.lines) - logRingLines; n > 0 {
		r.lines = append([]LogLine(nil), r.lines[n:]...)
	}
	return len(p), nil
}

// Last returns the last n lines, newest first.
func (r *LogRing) Last(n int) []LogLine {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []LogLine{}
	for i := len(r.lines) - 1; i >= 0 && len(out) < n; i-- {
		out = append(out, r.lines[i])
	}
	return out
}
