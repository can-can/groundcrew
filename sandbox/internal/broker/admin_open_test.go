package broker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func openPageURL(t *testing.T, open bool) (*AdminAPI, string) {
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{M: m}
	a.Watch(m)
	api := NewAdminAPI(a, open)
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	return api, srv.URL
}

func getStatus(t *testing.T, url string) int {
	t.Helper()
	resp, err := http.Get(url + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// With --admin-open (open=true), the page answers without a sign-in.
func TestAdminOpenNeedsNoKey(t *testing.T) {
	_, url := openPageURL(t, true)
	if got := getStatus(t, url); got != http.StatusOK {
		t.Fatalf("GET /api/state with --admin-open: %d, want 200", got)
	}
}

// BDD: no key file and no --admin-open -> API always answers 401 (never open),
// including when an old Authorization: Bearer header is sent.
func TestAdminWithoutOpenAlwaysRequiresSignIn(t *testing.T) {
	_, url := openPageURL(t, false)
	if got := getStatus(t, url); got != http.StatusUnauthorized {
		t.Fatalf("GET /api/state without --admin-open: %d, want 401", got)
	}
	rq, _ := http.NewRequest("GET", url+"/api/state", nil)
	rq.Header.Set("Authorization", "Bearer "+pageKey)
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/state with Bearer on TCP: %d, want 401", resp.StatusCode)
	}
}

// With --admin-open, a web site can give its own name the address of this computer.
// Its page is then the same origin as the portal, so the broker must look at the name.
func TestAdminOpenAnswersOnlyToItsOwnNames(t *testing.T) {
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{M: m, PageURL: "http://portal.example:3200"}
	a.Watch(m)
	for open, codes := range map[bool]map[string]int{
		true: {
			"localhost:3200": 200, "127.0.0.1:3200": 200, "[::1]:3200": 200, "localhost": 200,
			"192.0.2.7:3200": 200, "portal.example:3200": 200, "Portal.Example": 200,
			"evil.example:3200": 421, "evil.example": 421, "localhost.evil.example:3200": 421, "": 421,
		},
		false: {"evil.example:3200": 401}, // no session, so there is nothing to see
	} {
		h := AdminHandler(a, open)
		for host, code := range codes {
			r := httptest.NewRequest("GET", "/api/state", nil)
			r.Host = host
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != code {
				t.Errorf("open=%v, name %q: %d, want %d", open, host, w.Code, code)
			}
		}
	}
}

// A web site can open the portal with a wrong link code again and again. This must not
// lock out any sign-in method.
func TestWrongLinkCodesDoNotLockSignIn(t *testing.T) {
	api, url := openPageURL(t, false)
	api.s.failDelay = 0
	lsrv := httptest.NewServer(api.LocalHandler())
	t.Cleanup(lsrv.Close)

	var wg sync.WaitGroup
	for range pairMaxFails + 2 {
		wg.Go(func() {
			req, _ := http.NewRequest("POST", url+"/api/sign-in/link", strings.NewReader(`{"code":"wrong"}`))
			req.Header.Set("X-Broker-Page", "1")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("a wrong code: %d, want 401", resp.StatusCode)
			}
		})
	}
	wg.Wait()
	// Local channel still issues links, and a valid link still works.
	rq, _ := http.NewRequest("POST", lsrv.URL+"/api/link", nil)
	rq.Header.Set("X-Broker-Page", "1")
	resp, err := http.DefaultClient.Do(rq)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("local /api/link after wrong link codes: %v %v", resp, err)
	}
	resp.Body.Close()
}
