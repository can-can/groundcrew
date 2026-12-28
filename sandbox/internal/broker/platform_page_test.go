package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

type fakePager struct {
	*fakePlatform

	mu      sync.Mutex
	pageFn  func(ctx context.Context, p adapter.PageParams) (adapter.Page, error)
	actFn   func(ctx context.Context, p adapter.ActParams) (adapter.ActResult, error)
	reads   atomic.Int32
	lastAct adapter.ActParams
}

func (f *fakePager) Page(ctx context.Context, p adapter.PageParams) (adapter.Page, error) {
	f.reads.Add(1)
	f.mu.Lock()
	fn := f.pageFn
	f.mu.Unlock()
	if fn == nil {
		return adapter.Page{}, nil
	}
	return fn(ctx, p)
}

func (f *fakePager) Act(ctx context.Context, p adapter.ActParams) (adapter.ActResult, error) {
	f.mu.Lock()
	f.lastAct = p
	fn := f.actFn
	f.mu.Unlock()
	if fn == nil {
		return adapter.ActResult{}, nil
	}
	return fn(ctx, p)
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newPlatformPageFix(t *testing.T, ps ...Platform) (*pageFix, *syncBuffer) {
	t.Helper()
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	a := &Admin{M: m, Platforms: NewPlatforms(ps...)}
	f := &pageFix{t: t, a: a, fs: fs, m: m, svc: a.Watch(m)}
	srv := httptest.NewServer(AdminHandler(a, pageKey))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	buf := &syncBuffer{}
	log.SetOutput(buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return f, buf
}

func TestPlatformsOrderAndCacheNeverWaits(t *testing.T) {
	gate := make(chan struct{})
	acme := &fakePager{
		fakePlatform: newFakePlatform("acme", allPlatformCaps(key.KindTask)),
		pageFn: func(ctx context.Context, p adapter.PageParams) (adapter.Page, error) {
			select {
			case <-gate:
			case <-ctx.Done():
				return adapter.Page{}, ctx.Err()
			}
			return adapter.Page{Cards: []adapter.Card{{
				ID: "conn", Title: "Connection", Who: "person", State: "todo",
				Fields: []adapter.Field{{ID: "tok", Label: "Token", Secret: true, Value: "leaked-secret-val"}},
			}}, Agents: []adapter.PageAgent{{ID: "bot", Name: "Bot", Scope: "Demo"}}}, nil
		},
	}
	plain := newFakePlatform("beta", allPlatformCaps(key.KindTask))
	f, _ := newPlatformPageFix(t, plain, acme)
	f.svc.(*watch).begin(acmeKey("t1"), "claude")

	// First GET must not wait for gate.
	start := time.Now()
	r, body := f.do("GET", "/api/platforms", pageKey, "", false)
	if r.StatusCode != 200 || time.Since(start) > time.Second {
		t.Fatalf("first GET: status=%d took=%s body=%s", r.StatusCode, time.Since(start), body)
	}
	var list []PlatformView
	must(t, json.Unmarshal([]byte(body), &list))
	if len(list) != 2 || list[0].Name != "acme" || list[1].Name != "beta" {
		t.Fatalf("sorted list: %+v", list)
	}
	if list[0].Runs != 1 || list[1].Runs != 0 || !list[1].Connected || list[1].Page != nil {
		t.Fatalf("initial views: %+v", list)
	}

	// Release the background read and wait for the cached page to appear.
	close(gate)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, body = f.do("GET", "/api/platforms", pageKey, "", false)
		must(t, json.Unmarshal([]byte(body), &list))
		if list[0].Page != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if list[0].Page == nil || len(list[0].Page.Cards) != 1 || list[0].Page.Cards[0].ID != "conn" {
		t.Fatalf("cached page not loaded: %+v", list[0])
	}
	if want := []AgentChoice{{Agent: "bot", Ref: "acme/bot", Name: "Bot", Scope: "Demo"}}; !slices.Equal(list[0].Agents, want) || len(list[0].Page.Agents) != 0 || list[1].Agents != nil {
		t.Fatalf("agents %+v, on the page %+v", list[0].Agents, list[0].Page.Agents)
	}
	if got := f.a.State().Platforms; len(got) != 2 || got["acme"] != acme.Title() {
		t.Fatalf("the titles in the state: %v", got)
	}
	// Secret field value was cleared by Check().
	if strings.Contains(body, "leaked-secret-val") || list[0].Page.Cards[0].Fields[0].Value != "" {
		t.Fatalf("secret value leaked in GET /api/platforms: %s", body)
	}
	// Immediate second read uses the cache (does not start a second read within 2 s).
	before := acme.reads.Load()
	_, _ = f.do("GET", "/api/platforms", pageKey, "", false)
	time.Sleep(20 * time.Millisecond)
	if acme.reads.Load() != before {
		t.Fatalf("cache did not hold: reads went from %d to %d", before, acme.reads.Load())
	}
}

func TestPlatformPageInvalidAndAway(t *testing.T) {
	var mode atomic.Int32 // 0 = invalid page, 1 = error, 2 = ok
	acme := &fakePager{
		fakePlatform: newFakePlatform("acme", allPlatformCaps(key.KindTask)),
		pageFn: func(context.Context, adapter.PageParams) (adapter.Page, error) {
			switch mode.Load() {
			case 0:
				return adapter.Page{Cards: []adapter.Card{{ID: "BAD!", Title: "X", Who: "person", State: "todo"}}}, nil
			case 1:
				return adapter.Page{}, errors.New("dial tcp 10.0.0.5:9000: refused")
			default:
				return adapter.Page{Cards: []adapter.Card{{ID: "ok", Title: "OK", Who: "person", State: "done"}}}, nil
			}
		},
	}
	f, logBuf := newPlatformPageFix(t, acme)
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}
	f.a.platformPages().now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	waitView := func(wantConn bool, minReads int32) PlatformView {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			_, body := f.do("GET", "/api/platforms", pageKey, "", false)
			var list []PlatformView
			must(t, json.Unmarshal([]byte(body), &list))
			if len(list) == 1 && acme.reads.Load() >= minReads && list[0].Connected == wantConn && (!wantConn || list[0].Page != nil) {
				return list[0]
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("did not reach connected=%t reads>=%d (got %d)", wantConn, minReads, acme.reads.Load())
		return PlatformView{}
	}

	v := waitView(false, 1)
	if v.Page != nil || v.AwaySince == nil {
		t.Fatalf("invalid page must show away with no cards: %+v", v)
	}
	if !strings.Contains(logBuf.String(), "acme") {
		t.Fatalf("invalid page not logged: %s", logBuf.String())
	}

	// Still away on error after TTL.
	readsBefore := acme.reads.Load()
	mode.Store(1)
	advance(5 * time.Second)
	v2 := waitView(false, readsBefore+1)
	if v2.Page != nil || v2.AwaySince == nil || !v2.AwaySince.Equal(*v.AwaySince) {
		t.Fatalf("away_since must stay the first fault time: %+v vs %+v", v2.AwaySince, v.AwaySince)
	}

	// Recovers when page becomes valid.
	readsBefore = acme.reads.Load()
	mode.Store(2)
	advance(5 * time.Second)
	v3 := waitView(true, readsBefore+1)
	if v3.AwaySince != nil || v3.Page == nil || len(v3.Page.Cards) != 1 {
		t.Fatalf("did not recover: %+v", v3)
	}
}

func TestPlatformActAuthErrorsAndSecretRedaction(t *testing.T) {
	var state atomic.Value
	state.Store("todo")
	var nextRes adapter.ActResult
	var nextErr error
	acme := &fakePager{
		fakePlatform: newFakePlatform("acme", allPlatformCaps(key.KindTask)),
		pageFn: func(context.Context, adapter.PageParams) (adapter.Page, error) {
			return adapter.Page{Cards: []adapter.Card{{
				ID: "conn", Title: "Connection", Who: "person", State: state.Load().(string), Rev: "r1",
				Fields:  []adapter.Field{{ID: "pin", Label: "PIN", Secret: true}},
				Actions: []adapter.Action{{ID: "save", Text: "Save", Form: true}},
			}}}, nil
		},
		actFn: func(_ context.Context, p adapter.ActParams) (adapter.ActResult, error) {
			if nextErr != nil {
				return adapter.ActResult{}, nextErr
			}
			if nextRes.Error == "" && !nextRes.Stale {
				state.Store("done")
			}
			return nextRes, nil
		},
	}
	plain := newFakePlatform("beta", allPlatformCaps(key.KindTask))
	f, logBuf := newPlatformPageFix(t, acme, plain)

	// Warm the cache so secret field "pin" is known.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, body := f.do("GET", "/api/platforms", pageKey, "", false)
		var list []PlatformView
		must(t, json.Unmarshal([]byte(body), &list))
		if list[0].Page != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 401 without session, 403 without X-Broker-Page header.
	if r, _ := f.do("POST", "/api/platforms/acme/act", "", `{}`, true); r.StatusCode != 401 {
		t.Fatalf("no session: %d", r.StatusCode)
	}
	if r, _ := f.do("POST", "/api/platforms/acme/act", pageKey, `{}`, false); r.StatusCode != 403 {
		t.Fatalf("no header: %d", r.StatusCode)
	}
	// 404 for unknown platform or non-Pager platform.
	for _, p := range []string{"/api/platforms/nope/act", "/api/platforms/beta/act"} {
		if r, _ := f.do("POST", p, pageKey, `{}`, true); r.StatusCode != 404 {
			t.Fatalf("%s: %d", p, r.StatusCode)
		}
	}

	const mySecret = "super-pin-9876"
	actBody := `{"card":"conn","action":"save","rev":"r1","fields":{"pin":"` + mySecret + `"}}`

	// 400 with field and secret redaction.
	nextRes = adapter.ActResult{Error: "rejected " + mySecret, Field: "pin"}
	r, body := f.do("POST", "/api/platforms/acme/act", pageKey, actBody, true)
	if r.StatusCode != 400 || strings.Contains(body, mySecret) || !strings.Contains(body, `"field":"pin"`) {
		t.Fatalf("400 response: %d %s", r.StatusCode, body)
	}

	// 409 for stale.
	nextRes = adapter.ActResult{Stale: true, Error: "old rev " + mySecret}
	r, body = f.do("POST", "/api/platforms/acme/act", pageKey, actBody, true)
	if r.StatusCode != 409 || strings.Contains(body, mySecret) || !strings.Contains(body, `"stale":true`) {
		t.Fatalf("409 response: %d %s", r.StatusCode, body)
	}

	// 502 for adapter error: secret redacted from log and response.
	nextRes = adapter.ActResult{}
	nextErr = errors.New("backend failed for " + mySecret + " at http://10.0.0.5")
	r, body = f.do("POST", "/api/platforms/acme/act", pageKey, actBody, true)
	if r.StatusCode != 502 || strings.Contains(body, mySecret) || strings.Contains(body, "10.0.0.5") || strings.Contains(logBuf.String(), mySecret) {
		t.Fatalf("502 response: %d %s\nlog: %s", r.StatusCode, body, logBuf.String())
	}

	// 200 success: secret redacted from text, and cache refreshed before answer goes out.
	nextErr = nil
	nextRes = adapter.ActResult{Text: "Saved " + mySecret}
	r, body = f.do("POST", "/api/platforms/acme/act", pageKey, actBody, true)
	if r.StatusCode != 200 || strings.Contains(body, mySecret) || !strings.Contains(body, "[REDACTED]") {
		t.Fatalf("200 response: %d %s", r.StatusCode, body)
	}
	_, listBody := f.do("GET", "/api/platforms", pageKey, "", false)
	var list []PlatformView
	must(t, json.Unmarshal([]byte(listBody), &list))
	if list[0].Page == nil || list[0].Page.Cards[0].State != "done" {
		t.Fatalf("cache not refreshed before action answer: %+v", list[0].Page)
	}
}
