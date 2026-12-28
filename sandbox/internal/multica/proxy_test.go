package multica

import (
	"bytes"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

func TestMulticaProxy(t *testing.T) {
	m := newMulticaSrv(t)
	s := newSettings(t)
	proxy := httptest.NewServer(Proxy(s))
	defer proxy.Close()
	do := func(method, path string, header http.Header, body string) (int, string) {
		t.Helper()
		rq, _ := http.NewRequest(method, proxy.URL+path, strings.NewReader(body))
		for k, v := range header {
			rq.Header[k] = v
		}
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if code, _ := do("GET", "/api/me", nil, ""); code != http.StatusServiceUnavailable {
		t.Fatalf("no settings: %d", code)
	}
	usePage(t, s, Config{BaseURL: m.URL, DaemonToken: mulDaemon, BrokerToken: mulBroker})

	// The token of the sandbox goes through; the proxy adds none.
	code, body := do("GET", "/api/issues/i1?a=1;b=%2F", http.Header{"Authorization": {"Bearer " + mulNew}, "X-Workspace-Id": {"w1"}}, "")
	if code != 200 || !strings.Contains(body, "DEMO-1") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := do("GET", "/api/me", nil, ""); code != 401 {
		t.Fatalf("with no token: %d", code)
	}
	reqs := m.requests()
	if len(reqs) != 2 || reqs[0] != "GET /api/issues/i1?a=1;b=%2F "+mulNew+" w1" || reqs[1] != "GET /api/me" {
		t.Fatalf("requests %q", reqs)
	}
	if want := strings.TrimPrefix(m.URL, "http://"); m.last.Host != want {
		t.Fatalf("host %q, want %q", m.last.Host, want)
	}

	// WebSocket.
	c, _, err := (&ws.Dialer{}).Dial("ws"+strings.TrimPrefix(proxy.URL, "http")+"/ws", nil)
	must(t, err)
	defer c.Close()
	must(t, c.WriteMessage(ws.TextMessage, []byte("hello")))
	if _, b, err := c.ReadMessage(); err != nil || string(b) != "echo hello" {
		t.Fatalf("%q %v", b, err)
	}

	// A new address applies to the next request; a backend that is off gives 502.
	usePage(t, s, Config{BaseURL: "http://127.0.0.1:1", DaemonToken: mulDaemon, BrokerToken: mulBroker})
	if code, body := do("GET", "/api/me", nil, ""); code != http.StatusBadGateway || strings.Contains(body, "mul_") {
		t.Fatalf("backend off: %d %s", code, body)
	}
	remove(t, s)
	if code, _ := do("GET", "/api/me", nil, ""); code != http.StatusServiceUnavailable {
		t.Fatalf("after the remove: %d", code)
	}
}

// The same fault gives one log line until Multica answers again.
func TestMulticaProxyLogsAFaultOnce(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	m := newMulticaSrv(t)
	// This backend closes each connection, so the error has a new port each time.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = c.(*net.TCPConn).SetLinger(0) // the client gets a reset
			c.Close()
		}
	}))
	defer bad.Close()
	s := newSettings(t)
	h := Proxy(s)
	ask := func(url string, times, code int) {
		t.Helper()
		usePage(t, s, Config{BaseURL: url, DaemonToken: mulDaemon, BrokerToken: mulBroker})
		for range times {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("POST", "/api/me", nil))
			if w.Code != code {
				t.Fatalf("%s: %d", url, w.Code)
			}
		}
	}
	lines := func(want int) {
		t.Helper()
		if n := strings.Count(out.String(), "multica proxy: "); n != want {
			t.Fatalf("%d log lines, want %d:\n%s", n, want, out.String())
		}
	}
	ask("http://127.0.0.1:1", 3, 502)
	lines(1)
	ask(bad.URL, 3, 502)
	lines(2)
	ask(m.URL, 1, 401)
	ask(bad.URL, 2, 502)
	lines(3)
}
