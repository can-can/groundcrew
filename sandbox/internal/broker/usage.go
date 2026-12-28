package broker

// How much of the limits of the owner accounts is used, for the broker page. The
// values come from two places, and both are the official programs: the output
// of the runs (ratelimit_watch.go) and a question to the program when somebody
// reads the page and the last value is old (AskUsage in official.go).

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

const (
	// usageEvery is the shortest time between two questions to one program.
	// Each question starts the program, and Claude uses some tokens for it.
	usageEvery = 15 * time.Minute
	// usageAskTime is how long a question can take. The first one can make the
	// probe sandbox.
	usageAskTime = 90 * time.Second
)

// UsageWindow is one limit of an account.
type UsageWindow struct {
	Group       string    `json:"group,omitempty"` // Antigravity: the models that share the limit
	Name        string    `json:"name"`            // "5 hours", "7 days"
	UsedPercent float64   `json:"used_percent"`    // can be more than 100
	Resets      time.Time `json:"resets"`          // zero: the service does not say
}

// UsageView is the usage of one account, for the page. It has no token and
// no account name.
type UsageView struct {
	Plan    string        `json:"plan,omitempty"`
	Windows []UsageWindow `json:"windows"`
	Limited bool          `json:"limited,omitempty"` // the service refuses work now
	Checked time.Time     `json:"checked"`
	Error   string        `json:"error,omitempty"`
}

// UsageService reads and keeps the usage of the accounts.
type UsageService struct {
	// Ask asks the official program of prog (Manager.AskUsage). nil: the
	// values come only from the runs.
	Ask func(ctx context.Context, prog string) (*UsageView, error)
	Now func() time.Time

	mu   sync.Mutex
	got  map[string]*UsageView
	busy map[string]bool
	gen  map[string]int // incremented by Forget so in-flight Refresh cannot overwrite a new sign-in
}

func (u *UsageService) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}

// hasUsage tells if a program has usage data.
func hasUsage(prog string) bool {
	switch prog {
	case wire.ProgramClaude, wire.ProgramCodex, wire.ProgramGrok, wire.ProgramAgy:
		return true
	}
	return false
}

// View gives the last usage of prog, or nil when there is none yet or the
// program has no usage data. It does not wait: when the result is old, it
// starts one question in the background.
func (u *UsageService) View(prog string) *UsageView {
	if u == nil || !hasUsage(prog) {
		return nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	v := u.got[prog]
	if (v == nil || u.now().Sub(v.Checked) >= usageEvery) && u.Ask != nil && !u.busy[prog] {
		if u.busy == nil {
			u.busy = map[string]bool{}
		}
		u.busy[prog] = true
		go func() {
			u.Refresh(context.Background(), prog)
			u.mu.Lock()
			u.busy[prog] = false
			u.mu.Unlock()
		}()
	}
	return v
}

// Forget drops the kept result of prog, so the next read of the page asks the
// program again. A new sign-in makes an old result (for example "no token")
// wrong.
func (u *UsageService) Forget(prog string) {
	if u == nil {
		return
	}
	u.mu.Lock()
	if u.gen == nil {
		u.gen = map[string]int{}
	}
	u.gen[prog]++
	delete(u.got, prog)
	u.mu.Unlock()
}

// Last returns a copy of the latest cached UsageView for prog without starting
// a background refresh.
func (u *UsageService) Last(prog string) *UsageView {
	if u == nil {
		return nil
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return cloneUsageView(u.got[prog])
}

// Record stores an observed usage update (for example from a live run stdout
// rate-limit event) so the page and the limit service see it without a
// question to the program.
func (u *UsageService) Record(prog string, v *UsageView) {
	if u == nil || v == nil || !hasUsage(prog) {
		return
	}
	if len(v.Windows) == 0 && !v.Limited && v.Error == "" {
		return
	}
	now := u.now().UTC()
	next := cloneUsageView(v)
	if next.Checked.IsZero() {
		next.Checked = now
	}
	u.mu.Lock()
	if u.got == nil {
		u.got = map[string]*UsageView{}
	}
	if prev := u.got[prog]; prev != nil && prev.Error == "" && now.Sub(prev.Checked) < 30*time.Minute && next.Error == "" {
		seen := map[string]bool{}
		for _, w := range next.Windows {
			seen[w.Group+"|"+w.Name] = true
		}
		for _, pw := range prev.Windows {
			if seen[pw.Group+"|"+pw.Name] {
				continue
			}
			if pw.Resets.IsZero() || pw.Resets.After(now) {
				next.Windows = append(next.Windows, pw)
			}
		}
		if next.Plan == "" {
			next.Plan = prev.Plan
		}
	}
	if !next.Limited {
		for _, w := range next.Windows {
			if w.UsedPercent >= 100 {
				next.Limited = true
				break
			}
		}
	}
	u.got[prog] = next
	u.mu.Unlock()
}

func cloneUsageView(v *UsageView) *UsageView {
	if v == nil {
		return nil
	}
	out := *v
	out.Windows = append([]UsageWindow{}, v.Windows...) // JSON "[]", never "null"
	return &out
}

// Refresh asks the program of prog now and keeps the result. It gives nil for a
// program with no usage data or when Forget ran during the question.
func (u *UsageService) Refresh(ctx context.Context, prog string) *UsageView {
	if !hasUsage(prog) {
		return nil
	}
	u.mu.Lock()
	gen := u.gen[prog]
	u.mu.Unlock()
	err := errors.New("there is no official program to ask")
	var v *UsageView
	if u.Ask != nil {
		actx, cancel := context.WithTimeout(ctx, usageAskTime)
		v, err = u.Ask(actx, prog)
		cancel()
	}
	now := u.now().UTC()
	u.mu.Lock()
	if u.gen[prog] != gen {
		u.mu.Unlock()
		return nil
	}
	if u.got == nil {
		u.got = map[string]*UsageView{}
	}
	if err != nil {
		v = &UsageView{Windows: []UsageWindow{}, Error: err.Error()}
		if prev := u.got[prog]; prev != nil {
			v.Plan = prev.Plan
			for _, w := range prev.Windows {
				if w.Resets.After(now) {
					v.Windows = append(v.Windows, w)
					if w.UsedPercent >= 100 || (prev.Limited && w.UsedPercent >= usageNearlyFull) {
						v.Limited = true
					}
				}
			}
		}
	}
	v.Checked = now
	u.got[prog] = v
	u.mu.Unlock()
	return v
}

// windowName gives "5 hours" or "7 days" for the length of a limit.
func windowName(seconds int64) string {
	switch {
	case seconds <= 0:
		return "Limit"
	case seconds%86400 == 0:
		return strconv.FormatInt(seconds/86400, 10) + " days"
	case seconds%3600 == 0:
		return strconv.FormatInt(seconds/3600, 10) + " hours"
	}
	return strconv.FormatInt(seconds/60, 10) + " minutes"
}

// clip limits a text from a service to n characters.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
