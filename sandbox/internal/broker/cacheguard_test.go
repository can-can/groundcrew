package broker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

func assistantEvent(id string, cacheWrite, ephemeral5m int) string {
	return fmt.Sprintf(
		`{"type":"assistant","message":{"id":%q,"usage":{"cache_creation_input_tokens":%d,"cache_creation":{"ephemeral_5m_input_tokens":%d}}}}`+"\n",
		id, cacheWrite, ephemeral5m,
	)
}

func TestCacheGuardDeduplicatesAndSplits(t *testing.T) {
	g := NewCacheGuard(CacheGuardConfig{})
	if g.cfg.MaxCacheWrite != DefaultMaxCacheWrite || g.cfg.MaxCold5mRewrites != DefaultMaxCold5mRewrites || g.cfg.Cold5mThreshold != DefaultCold5mThreshold {
		t.Fatalf("defaults: %+v", g.cfg)
	}

	// Same message.id emitted 5 times (multi-chunk streaming) counts only once.
	var stream strings.Builder
	stream.WriteString("not json at all\n")
	stream.WriteString(`{"type":"user","message":{"id":"u1","usage":{"cache_creation_input_tokens":9999999,"cache_creation":{"ephemeral_5m_input_tokens":9999999}}}}` + "\n")
	for range 5 {
		stream.WriteString(assistantEvent("msg_1", 150_000, 150_000))
	}
	// Below Cold5mThreshold (99_999 < 100_000): adds to totalCacheWrite, not cold5mCount.
	stream.WriteString(assistantEvent("msg_2", 99_999, 99_999))
	// CRLF line ending and distinct message ID.
	stream.WriteString(strings.TrimSuffix(assistantEvent("msg_3", 120_000, 100_000), "\n") + "\r\n")

	// Feed 7 bytes at a time to test arbitrary chunk splits.
	raw := []byte(stream.String())
	orig := append([]byte(nil), raw...)
	for i := 0; i < len(raw); i += 7 {
		end := min(i+7, len(raw))
		if reason := g.Feed(raw[i:end]); reason != "" {
			t.Fatalf("unexpected trip: %s", reason)
		}
	}
	if string(raw) != string(orig) {
		t.Fatal("Feed mutated input slice")
	}
	if g.TotalCacheWrite() != 369_999 {
		t.Fatalf("totalCacheWrite=%d, want 369999", g.TotalCacheWrite())
	}
	if g.Cold5mCount() != 2 {
		t.Fatalf("cold5mCount=%d, want 2", g.Cold5mCount())
	}
}

func TestCacheGuardTripsOnTotalCacheWrite(t *testing.T) {
	g := NewCacheGuard(CacheGuardConfig{MaxCacheWrite: 300_000, MaxCold5mRewrites: 10, Cold5mThreshold: 100_000})
	if r := g.Feed([]byte(assistantEvent("m1", 150_000, 0))); r != "" {
		t.Fatalf("m1 tripped early: %s", r)
	}
	// Duplicate m1 does not trip.
	if r := g.Feed([]byte(assistantEvent("m1", 150_000, 0))); r != "" {
		t.Fatalf("duplicate m1 tripped: %s", r)
	}
	r := g.Feed([]byte(assistantEvent("m2", 160_000, 0)))
	if !strings.Contains(r, "stopped by broker: prompt-cache thrashing detected") || !strings.Contains(r, "cache_write=310000") {
		t.Fatalf("trip reason %q", r)
	}
	// Further feeds after trip return "" (only trips once).
	if r2 := g.Feed([]byte(assistantEvent("m3", 500_000, 500_000))); r2 != "" {
		t.Fatalf("second trip %q", r2)
	}
}

func TestCacheGuardTripsOnCold5mRewrites(t *testing.T) {
	g := NewCacheGuard(CacheGuardConfig{MaxCacheWrite: 10_000_000, MaxCold5mRewrites: 4, Cold5mThreshold: 100_000})
	for i := 1; i <= 3; i++ {
		if r := g.Feed([]byte(assistantEvent(fmt.Sprintf("m%d", i), 105_000, 105_000))); r != "" {
			t.Fatalf("message %d tripped early: %s", i, r)
		}
	}
	// Below threshold does not trip.
	if r := g.Feed([]byte(assistantEvent("m_small", 99_999, 99_999))); r != "" {
		t.Fatalf("small 5m tripped: %s", r)
	}
	// 4th unique cold 5m rewrite trips.
	r := g.Feed([]byte(assistantEvent("m4", 100_000, 100_000)))
	if !strings.Contains(r, "stopped by broker: prompt-cache thrashing detected") || !strings.Contains(r, "cold_5m_rewrites=4") {
		t.Fatalf("trip reason %q", r)
	}
}

func TestCacheGuardHandlesOversizedLinesGracefully(t *testing.T) {
	g := NewCacheGuard(CacheGuardConfig{
		MaxCacheWrite:     200_000,
		MaxCold5mRewrites: 4,
		Cold5mThreshold:   100_000,
		MaxLineBytes:      256,
	})
	// Huge line split across multiple chunks (no newline until the end).
	bigChunk := []byte(strings.Repeat("x", 200))
	for range 5 {
		if r := g.Feed(bigChunk); r != "" {
			t.Fatalf("oversized chunk tripped: %s", r)
		}
	}
	if r := g.Feed([]byte("tail\n")); r != "" {
		t.Fatalf("oversized end tripped: %s", r)
	}
	// Single-chunk oversized line followed by normal event.
	singleBig := strings.Repeat("y", 400) + "\n" + assistantEvent("m1", 120_000, 0)
	if r := g.Feed([]byte(singleBig)); r != "" {
		t.Fatalf("unexpected trip: %s", r)
	}
	if g.TotalCacheWrite() != 120_000 {
		t.Fatalf("after oversized lines, totalCacheWrite=%d, want 120000", g.TotalCacheWrite())
	}
	// Subsequent line still trips properly.
	if r := g.Feed([]byte(assistantEvent("m2", 100_000, 0))); !strings.Contains(r, "prompt-cache thrashing") {
		t.Fatalf("want trip after oversized lines, got %q", r)
	}
}

func TestRelayCacheGuardStopsClaudeRun(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 16)}
	ex := fakeExecd(t, seen, func(ec *ws.Conn) {
		go func() {
			for {
				mt, b, err := ec.ReadMessage()
				if err != nil {
					return
				}
				if mt == ws.TextMessage {
					seen.add("text:" + string(b))
					if strings.Contains(string(b), "SIGTERM") {
						_ = ec.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":143}`))
						return
					}
				}
			}
		}()
		ev1 := assistantEvent("msg_1", 120_000, 120_000)
		ev2 := assistantEvent("msg_2", 120_000, 120_000)
		// Send ev1 split across two stdout frames, then ev2.
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, ev1[:20]...))
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, ev1[20:]...))
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, ev2...))
		// Keep connection open until SIGTERM triggers exit.
		time.Sleep(3 * time.Second)
	})
	ep := Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772", Header: http.Header{"X-Execd-Access-Token": {"etok"}}}
	fr := &fakeRuns{
		run:   Run{ID: "r1", KeyID: "0123456789abcdef", SandboxID: "sb-1", Program: wire.ProgramClaude, Command: "exec claude", Endpoint: ep},
		ended: make(chan string, 1),
	}
	s := NewServer(fr, testToken)
	s.CacheGuard = CacheGuardConfig{MaxCacheWrite: 200_000, MaxCold5mRewrites: 4, Cold5mThreshold: 100_000}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	d := ws.Dialer{Subprotocols: []string{wire.Subprotocol}}
	c, _, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/runs/r1/stream", http.Header{"X-GC-Token": {testToken}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	var stdoutBuf, stderrBuf strings.Builder
	var errFrame wire.TextFrame
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			break
		}
		if mt == ws.BinaryMessage && len(b) > 0 {
			switch b[0] {
			case wire.Stdout:
				stdoutBuf.Write(b[1:])
			case wire.Stderr:
				stderrBuf.Write(b[1:])
			}
		} else if mt == ws.TextMessage {
			var f wire.TextFrame
			if json.Unmarshal(b, &f) == nil && f.Type == "error" {
				errFrame = f
			}
		}
	}

	wantStdout := assistantEvent("msg_1", 120_000, 120_000) + assistantEvent("msg_2", 120_000, 120_000)
	if stdoutBuf.String() != wantStdout {
		t.Fatalf("stdout altered:\n got %q\nwant %q", stdoutBuf.String(), wantStdout)
	}
	if !strings.Contains(stderrBuf.String(), "stopped by broker: prompt-cache thrashing detected") {
		t.Fatalf("stderr missing reason: %q", stderrBuf.String())
	}
	if errFrame.Code != "CACHE_THRASH" || !strings.Contains(errFrame.Error, "stopped by broker: prompt-cache thrashing detected") {
		t.Fatalf("error frame: %+v", errFrame)
	}
	waitFrame(t, seen, `text:{"type":"signal","signal":"SIGTERM"}`)
	select {
	case id := <-fr.ended:
		if id != "r1" {
			t.Fatalf("ended %q", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("EndRun not called")
	}
}

func TestRelayCacheGuardIgnoresNonClaudeProgram(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 16)}
	ex := fakeExecd(t, seen, func(ec *ws.Conn) {
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, assistantEvent("m1", 500_000, 500_000)...))
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, assistantEvent("m2", 500_000, 500_000)...))
		_ = ec.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":0}`))
		time.Sleep(100 * time.Millisecond)
	})
	ep := Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772", Header: http.Header{"X-Execd-Access-Token": {"etok"}}}
	fr := &fakeRuns{
		run:   Run{ID: "r1", SandboxID: "sb-1", Program: wire.ProgramCodex, Command: "exec codex", Endpoint: ep},
		ended: make(chan string, 1),
	}
	s := NewServer(fr, testToken)
	s.CacheGuard = CacheGuardConfig{MaxCacheWrite: 100_000, MaxCold5mRewrites: 1, Cold5mThreshold: 100_000}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	d := ws.Dialer{Subprotocols: []string{wire.Subprotocol}}
	c, _, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/runs/r1/stream", http.Header{"X-GC-Token": {testToken}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	gotExit := false
	for {
		mt, b, err := c.ReadMessage()
		if err != nil {
			break
		}
		if mt == ws.TextMessage {
			var f wire.TextFrame
			if json.Unmarshal(b, &f) == nil {
				if f.Type == "error" {
					t.Fatalf("unexpected error frame for codex run: %+v", f)
				}
				if f.Type == "exit" && f.ExitCode != nil && *f.ExitCode == 0 {
					gotExit = true
				}
			}
		}
	}
	if !gotExit {
		t.Fatal("codex run did not exit 0")
	}
}

func TestRelayCacheGuardEscalatesToSIGKILL(t *testing.T) {
	seen := &execdSeen{gotFrame: make(chan string, 16)}
	ex := fakeExecd(t, seen, func(ec *ws.Conn) {
		go func() {
			for {
				mt, b, err := ec.ReadMessage()
				if err != nil {
					return
				}
				if mt == ws.TextMessage {
					seen.add("text:" + string(b))
					if strings.Contains(string(b), "SIGKILL") {
						_ = ec.WriteMessage(ws.TextMessage, []byte(`{"type":"exit","exit_code":137}`))
						return
					}
				}
			}
		}()
		_ = ec.WriteMessage(ws.BinaryMessage, append([]byte{wire.Stdout}, assistantEvent("m1", 250_000, 0)...))
		time.Sleep(3 * time.Second)
	})
	ep := Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772", Header: http.Header{"X-Execd-Access-Token": {"etok"}}}
	fr := &fakeRuns{
		run:   Run{ID: "r1", SandboxID: "sb-1", Program: wire.ProgramClaude, Command: "exec claude", Endpoint: ep},
		ended: make(chan string, 1),
	}
	s := NewServer(fr, testToken)
	s.KillWait = 100 * time.Millisecond
	s.CacheGuard = CacheGuardConfig{MaxCacheWrite: 200_000, MaxCold5mRewrites: 4, Cold5mThreshold: 100_000}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	d := ws.Dialer{Subprotocols: []string{wire.Subprotocol}}
	c, _, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/runs/r1/stream", http.Header{"X-GC-Token": {testToken}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	for {
		if _, _, err := c.ReadMessage(); err != nil {
			break
		}
	}
	waitFrame(t, seen, `text:{"type":"signal","signal":"SIGTERM"}`)
	waitFrame(t, seen, `text:{"type":"signal","signal":"SIGKILL"}`)
	select {
	case <-fr.ended:
	case <-time.After(5 * time.Second):
		t.Fatal("EndRun not called")
	}
}
