package broker

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// newUsageAPIFix gives a sandbox API with the usage API on, and a run token.
func newUsageAPIFix(t *testing.T, u *UsageService) (url, token string) {
	t.Helper()
	jobs := &JobService{}
	srv := httptest.NewServer(SandboxAPI(jobs, nil, nil, nil, &UsageAPI{Jobs: jobs, Usage: u}))
	t.Cleanup(srv.Close)
	return srv.URL, jobs.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w", Agent: "a", Kind: key.KindIssue, TaskID: "i"}})
}

func getUsage(t *testing.T, url, token string) (int, string) {
	t.Helper()
	rq, _ := http.NewRequest(http.MethodGet, url+"/v1/usage", nil)
	if token != "" {
		rq.Header.Set("Authorization", "Bearer "+token)
	}
	rs, err := http.DefaultClient.Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Body.Close()
	b, _ := io.ReadAll(rs.Body)
	return rs.StatusCode, string(b)
}

func usageAPIService(now time.Time) *UsageService {
	return &UsageService{Now: func() time.Time { return now }}
}

func TestUsageAPINoToken(t *testing.T) {
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	u := usageAPIService(now)
	u.Record(wire.ProgramClaude, &UsageView{Checked: now, Windows: []UsageWindow{{Name: "5 hours", UsedPercent: 26}}})
	url, _ := newUsageAPIFix(t, u)
	for _, tok := range []string{"", "wrong"} {
		code, body := getUsage(t, url, tok)
		if code != http.StatusUnauthorized && code != http.StatusForbidden {
			t.Fatalf("token %q: status %d, want 401 or 403", tok, code)
		}
		if strings.Contains(body, "5 hours") {
			t.Fatalf("token %q: the answer has usage data: %s", tok, body)
		}
	}
}

func TestUsageAPIGivesWindowsWithoutPlan(t *testing.T) {
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	resets := now.Add(3 * time.Hour)
	u := usageAPIService(now)
	u.Record(wire.ProgramClaude, &UsageView{Plan: "secret-plan-name", Limited: true, Checked: now,
		Windows: []UsageWindow{{Name: "5 hours", UsedPercent: 99.5, Resets: resets}, {Name: "7 days", UsedPercent: 21}}})
	url, tok := newUsageAPIFix(t, u)
	code, body := getUsage(t, url, tok)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	if strings.Contains(body, "secret-plan-name") || strings.Contains(body, "plan") {
		t.Fatalf("the answer has the plan: %s", body)
	}
	var got UsageReply
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Providers) != 4 || got.Providers[0].Name != "claude" || got.Providers[1].Name != "codex" ||
		got.Providers[2].Name != "antigravity" || got.Providers[3].Name != "grok" {
		t.Fatalf("providers: %+v", got.Providers)
	}
	c := got.Providers[0]
	if !c.Known || !c.Limited || len(c.Windows) != 2 || c.Windows[0].Name != "5 hours" || c.Windows[0].UsedPercent != 99.5 ||
		!c.Windows[0].Resets.Equal(resets) || c.Checked == nil || !c.Checked.Equal(now) {
		t.Fatalf("claude: %+v", c)
	}
}

func TestUsageAPIUnknownProvider(t *testing.T) {
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	url, tok := newUsageAPIFix(t, usageAPIService(now))
	code, body := getUsage(t, url, tok)
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	var got UsageReply
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	for _, p := range got.Providers {
		if p.Known || p.Limited || p.Windows == nil || len(p.Windows) != 0 || p.Checked != nil {
			t.Fatalf("%s must be unknown with an empty list: %+v", p.Name, p)
		}
	}
}
