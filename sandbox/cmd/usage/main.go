// usage shows how much of the usage limit of each provider account is used.
// It runs in the Linux sandbox of a Multica agent; the broker gives the run
// GC_JOBS_URL and GC_JOBS_TOKEN. A squad leader uses it to select a member.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const help = `usage: show the usage limits of the provider accounts (claude, codex,
antigravity, grok). Read-only. The broker gives the values that its page shows.

  usage          one line for each provider
  usage --json   the answer of the broker as JSON
  usage help

One line: <provider>  <state>  <window> <used>% (resets in <time>) ...
  state ok       the provider accepts work
  state LIMITED  the provider refuses work now; wait for the reset
  state unknown  the broker has no value yet; the limit is not known
A provider can have more than one window (for example "5 hours" and "7 days").
The highest percent of a provider is the one that matters.
The last line shows the age of the oldest value.

Exit codes: 0 OK; 2 wrong arguments; 3 the broker refused or did not answer.

Only for tests: if the env USAGE_TEST_JSON is set, its value is used as the
answer of the broker, and no request is made.
`

type window struct {
	Group       string    `json:"group,omitempty"`
	Name        string    `json:"name"`
	UsedPercent float64   `json:"used_percent"`
	Resets      time.Time `json:"resets"`
}

type provider struct {
	Name    string     `json:"name"`
	Known   bool       `json:"known"`
	Limited bool       `json:"limited"`
	Windows []window   `json:"windows"`
	Checked *time.Time `json:"checked,omitempty"`
	Error   string     `json:"error,omitempty"`
}

type reply struct {
	Providers []provider `json:"providers"`
	Error     string     `json:"error,omitempty"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, time.Now(), os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, now time.Time, stdout, stderr io.Writer) int {
	asJSON := false
	switch {
	case len(args) == 0:
	case len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help"):
		fmt.Fprint(stdout, help)
		return 0
	case len(args) == 1 && args[0] == "--json":
		asJSON = true
	default:
		fmt.Fprintln(stderr, "usage: wrong arguments (see usage help)")
		return 2
	}
	b, code := fetch(getenv, stderr)
	if code != 0 {
		return code
	}
	var r reply
	if err := json.Unmarshal(b, &r); err != nil {
		fmt.Fprintln(stderr, "usage: the answer is not JSON:", err)
		return 3
	}
	if asJSON {
		fmt.Fprintln(stdout, strings.TrimSpace(string(b)))
		return 0
	}
	fmt.Fprint(stdout, text(r, now))
	return 0
}

// fetch gives the JSON answer of the broker, or of USAGE_TEST_JSON.
func fetch(getenv func(string) string, stderr io.Writer) ([]byte, int) {
	if t := getenv("USAGE_TEST_JSON"); t != "" {
		return []byte(t), 0
	}
	base, tok := strings.TrimRight(getenv("GC_JOBS_URL"), "/"), getenv("GC_JOBS_TOKEN")
	if base == "" || tok == "" {
		fmt.Fprintln(stderr, "usage: no GC_JOBS_URL/GC_JOBS_TOKEN: this agent cannot read the usage (ask the admin)")
		return nil, 3
	}
	rq, err := http.NewRequest(http.MethodGet, base+"/v1/usage", nil)
	if err != nil {
		fmt.Fprintln(stderr, "usage: broker:", err)
		return nil, 3
	}
	rq.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(rq)
	if err != nil {
		fmt.Fprintln(stderr, "usage: broker:", err)
		return nil, 3
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var r reply
		_ = json.Unmarshal(b, &r)
		if r.Error == "" {
			r.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		fmt.Fprintln(stderr, "usage: broker:", r.Error)
		return nil, 3
	}
	return b, 0
}

// text gives one line for each provider, then the age of the oldest value.
func text(r reply, now time.Time) string {
	var sb strings.Builder
	var oldest *time.Time
	for _, p := range r.Providers {
		state := "ok"
		switch {
		case !p.Known:
			state = "unknown"
		case p.Limited:
			state = "LIMITED"
		}
		fmt.Fprintf(&sb, "%-12s %-8s", p.Name, state)
		for _, w := range p.Windows {
			name := w.Name
			if w.Group != "" {
				name = w.Group + " " + w.Name
			}
			fmt.Fprintf(&sb, " %s %.0f%%", name, w.UsedPercent)
			if !w.Resets.IsZero() {
				fmt.Fprintf(&sb, " (resets in %s)", span(w.Resets.Sub(now)))
			}
			sb.WriteString(";")
		}
		if p.Error != "" {
			fmt.Fprintf(&sb, " last check failed: %s", p.Error)
		}
		sb.WriteString("\n")
		if p.Checked != nil && (oldest == nil || p.Checked.Before(*oldest)) {
			oldest = p.Checked
		}
	}
	if oldest != nil {
		fmt.Fprintf(&sb, "oldest value: %s ago\n", span(now.Sub(*oldest)))
	}
	return sb.String()
}

// span gives a short text for a time span: "now", "12m", "3h 5m", "2d 4h".
func span(d time.Duration) string {
	if d < time.Minute {
		return "now"
	}
	m := int(d.Minutes())
	switch {
	case m < 60:
		return fmt.Sprintf("%dm", m)
	case m < 24*60:
		return fmt.Sprintf("%dh %dm", m/60, m%60)
	}
	return fmt.Sprintf("%dd %dh", m/(24*60), (m%(24*60))/60)
}
