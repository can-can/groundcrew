package broker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// usageFix is a UsageService whose official programs are a function.
type usageFix struct {
	u     *UsageService
	mu    sync.Mutex
	now   time.Time
	asked map[string]int
	err   error // the answer of each question; nil: two windows
}

func newUsageFix(t *testing.T) *usageFix {
	f := &usageFix{now: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC), asked: map[string]int{}}
	f.u = &UsageService{
		Now: func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now },
		Ask: func(ctx context.Context, prog string) (*UsageView, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.asked[prog]++
			if f.err != nil {
				return nil, f.err
			}
			return &UsageView{Windows: []UsageWindow{{Name: "5 hours", UsedPercent: 24}, {Name: "7 days", UsedPercent: 43}}}, nil
		},
	}
	return f
}

func (f *usageFix) count(prog string) int { f.mu.Lock(); defer f.mu.Unlock(); return f.asked[prog] }

func (f *usageFix) add(d time.Duration) { f.mu.Lock(); f.now = f.now.Add(d); f.mu.Unlock() }

func TestAgyUsedWithNoFraction(t *testing.T) {
	half := 0.5
	if agyUsed(nil) != 100 || agyUsed(&half) != 50 {
		t.Fatalf("agyUsed: %v %v", agyUsed(nil), agyUsed(&half))
	}
}

const sampleAgyCLIUsage = `{"conversation_id":"","status":"SUCCESS","command":{"name":"usage","data":{"groups":[
	{"name":"Gemini Models","buckets":[
		{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.3,"reset_time":"2026-12-13T23:42:53Z"},
		{"id":"gemini-5h","window":"5h","remaining_fraction":0.4,"reset_time":"2026-12-10T07:43:50Z"}
	]},
	{"name":"Claude and GPT models","buckets":[
		{"id":"3p-weekly","window":"weekly","remaining_fraction":0.5,"reset_time":"2026-12-17T06:13:50Z"},
		{"id":"3p-5h","window":"5h","remaining_fraction":0,"reset_time":"2026-12-10T11:13:50Z"}
	]}
]}}}`

// View never waits for a service. It gives what it has and gets new data in
// the background, not more often than the time between two requests.
func TestUsageViewKeepsTheResult(t *testing.T) {
	f := newUsageFix(t)
	if v := f.u.View(wire.ProgramClaude); v != nil {
		t.Fatalf("first view: %+v", v)
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("no result in 5 s: %s", what)
	}
	wait("the first result", func() bool { return f.u.View(wire.ProgramClaude) != nil })
	for range 20 {
		f.u.View(wire.ProgramClaude)
	}
	f.add(usageEvery - time.Minute)
	f.u.View(wire.ProgramClaude)
	time.Sleep(50 * time.Millisecond)
	if n := f.count(wire.ProgramClaude); n != 1 {
		t.Fatalf("%d requests in the time of one", n)
	}
	f.add(2 * time.Minute)
	f.u.View(wire.ProgramClaude)
	wait("the second request", func() bool { return f.count(wire.ProgramClaude) == 2 })
	if f.u.View("other") != nil {
		t.Fatal("a program with no usage data has a view")
	}
	var none *UsageService
	if none.View(wire.ProgramClaude) != nil {
		t.Fatal("no service: no view")
	}
}

// The page state has the usage in the login rows.
func TestPageShowsTheUsage(t *testing.T) {
	f := newUsageFix(t)
	pf := newPageFix(t)
	logins := NewLoginService(t.TempDir(), t.TempDir(), []string{wire.ProgramCodex, wire.ProgramGrok})
	pf.a.Usage, pf.a.Logins = f.u, logins
	f.u.Refresh(context.Background(), wire.ProgramCodex)
	f.u.Refresh(context.Background(), wire.ProgramClaude)
	_, st := pf.do("GET", "/api/state", pageKey, "", false)
	var got struct {
		Logins []struct {
			Program string     `json:"program"`
			Usage   *UsageView `json:"usage"`
		} `json:"logins"`
	}
	must(t, json.Unmarshal([]byte(st), &got))
	seen := map[string]bool{}
	for _, l := range got.Logins {
		seen[l.Program] = l.Usage != nil && len(l.Usage.Windows) == 2
	}
	if !seen["codex"] || !seen["claude"] {
		t.Fatalf("usage in the rows: %v; %.300s", seen, st)
	}
}

func TestUsageRecordAndLast(t *testing.T) {
	f := newUsageFix(t)
	if f.u.Last(wire.ProgramClaude) != nil {
		t.Fatal("want nil before first record/refresh")
	}
	f.u.Record(wire.ProgramClaude, &UsageView{
		Windows: []UsageWindow{
			{Name: "5 hours", UsedPercent: 30, Resets: f.now.Add(2 * time.Hour)},
			{Name: "7 days", UsedPercent: 60, Resets: f.now.Add(48 * time.Hour)},
		},
	})
	// Partial update of 5h window preserves 7d window.
	f.add(5 * time.Minute)
	f.u.Record(wire.ProgramClaude, &UsageView{
		Limited: true,
		Windows: []UsageWindow{{Name: "5 hours", UsedPercent: 100, Resets: f.now.Add(2 * time.Hour)}},
	})
	got := f.u.Last(wire.ProgramClaude)
	if got == nil || !got.Limited || len(got.Windows) != 2 {
		t.Fatalf("unexpected Last: %+v", got)
	}
	// Returned copy must not alias internal slice.
	got.Windows[0].UsedPercent = 1
	if f.u.Last(wire.ProgramClaude).Windows[0].UsedPercent == 1 {
		t.Fatal("Last aliased internal slice")
	}
}

var errAskTest = errors.New("the Codex program did not answer")

// A question that failed gives its text in the view, and the next one comes after the usual time.
func TestUsageRefreshError(t *testing.T) {
	f := newUsageFix(t)
	f.err = errAskTest
	v := f.u.Refresh(context.Background(), wire.ProgramCodex)
	if v == nil || v.Error != errAskTest.Error() || !v.Checked.Equal(f.now) || v.Windows == nil {
		t.Fatalf("view %+v", v)
	}
	if f.u.Refresh(context.Background(), "other") != nil {
		t.Fatal("a program with no usage data has a view")
	}
	f.u.View(wire.ProgramCodex)
	time.Sleep(20 * time.Millisecond)
	if n := f.count(wire.ProgramCodex); n != 1 {
		t.Fatalf("%d questions", n)
	}
	f.u.Forget(wire.ProgramCodex)
	if f.u.Last(wire.ProgramCodex) != nil {
		t.Fatal("the result is there after Forget")
	}
}

// One question with no answer does not take the values away that are still true:
// the limit service needs the reset times.
func TestAFailedQuestionKeepsTheLastValues(t *testing.T) {
	f := newUsageFix(t)
	hour, week := f.now.Add(time.Hour), f.now.Add(100*time.Hour)
	f.u.Record(wire.ProgramCodex, &UsageView{Plan: "plus", Windows: []UsageWindow{
		{Name: "5 hours", UsedPercent: 100, Resets: hour}, {Name: "7 days", UsedPercent: 43, Resets: week}, {Name: "30 days", UsedPercent: 5}}})
	f.err = errors.New("the Codex program did not answer")
	f.add(20 * time.Minute)
	v := f.u.Refresh(context.Background(), wire.ProgramCodex)
	if v.Error != "the Codex program did not answer" || !v.Checked.Equal(f.now) || v.Plan != "plus" || !v.Limited || len(v.Windows) != 2 || v.Windows[0].Resets != hour {
		t.Fatalf("after the failure: %+v", v)
	}
	if usageFree(v) {
		t.Fatal("a value that was not read says that the program can work")
	}
	// The limit of 5 hours has a new start: its old value is not true.
	f.add(time.Hour)
	if v = f.u.Refresh(context.Background(), wire.ProgramCodex); v.Limited || len(v.Windows) != 1 || v.Windows[0].Name != "7 days" {
		t.Fatalf("after the reset: %+v", v)
	}
	f.err = nil
	if v = f.u.Refresh(context.Background(), wire.ProgramCodex); v.Error != "" || len(v.Windows) != 2 || v.Windows[0].UsedPercent != 24 {
		t.Fatalf("after a good answer: %+v", v)
	}
}

// M2: A failed question keeps Limited when the preserved non-expired window
// was already at a near-full limit (e.g. 99% or 99.8%).
func TestAFailedQuestionKeepsNearFullLimit(t *testing.T) {
	f := newUsageFix(t)
	f.u.Record(wire.ProgramAgy, &UsageView{Limited: true, Windows: []UsageWindow{
		{Group: "Gemini", Name: "5 hours", UsedPercent: 99.8, Resets: f.now.Add(time.Hour)}}})
	f.err = errors.New("the Antigravity program did not answer")
	f.add(20 * time.Minute)
	v := f.u.Refresh(context.Background(), wire.ProgramAgy)
	if !v.Limited || len(v.Windows) != 1 {
		t.Fatalf("lost near-full Limited on failure: %+v", v)
	}
}

// I2: A Forget (for example after a new sign-in) discards an in-flight Refresh
// so stale pre-sign-in errors do not stay on the page for 15 minutes.
func TestUsageForgetDropsInFlightRefresh(t *testing.T) {
	f := newUsageFix(t)
	started, release := make(chan struct{}), make(chan struct{})
	f.u.Ask = func(context.Context, string) (*UsageView, error) {
		close(started)
		<-release
		return nil, errors.New("the Codex sign-in ended")
	}
	done := make(chan struct{})
	go func() {
		f.u.Refresh(context.Background(), wire.ProgramCodex)
		close(done)
	}()
	<-started
	f.u.Forget(wire.ProgramCodex)
	close(release)
	<-done
	if got := f.u.Last(wire.ProgramCodex); got != nil {
		t.Fatalf("stale refresh overwrote Forget: %+v", got)
	}
}

// The portal reads the list of the windows without a look at null.
func TestUsageWithNoWindowsIsAnEmptyList(t *testing.T) {
	f := newUsageFix(t)
	f.u.Record(wire.ProgramClaude, &UsageView{Error: "HTTP 500"})
	raw, err := json.Marshal(f.u.Last(wire.ProgramClaude))
	if err != nil || !strings.Contains(string(raw), `"windows":[]`) {
		t.Fatalf("usage with no windows: %s %v", raw, err)
	}
}
