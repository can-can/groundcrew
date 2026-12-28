package broker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func openPageURL(t *testing.T, key string) string {
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{M: m}
	a.Watch(m)
	srv := httptest.NewServer(AdminHandler(a, key))
	t.Cleanup(srv.Close)
	return srv.URL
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

// With no key (--admin-open), the page answers without a sign-in.
func TestAdminOpenNeedsNoKey(t *testing.T) {
	if got := getStatus(t, openPageURL(t, "")); got != http.StatusOK {
		t.Fatalf("GET /api/state with no key: %d, want 200", got)
	}
}

// With a key, the page still asks for a sign-in.
func TestAdminWithKeyStillNeedsSignIn(t *testing.T) {
	if got := getStatus(t, openPageURL(t, pageKey)); got != http.StatusUnauthorized {
		t.Fatalf("GET /api/state with key and no sign-in: %d, want 401", got)
	}
}

func signInStatus(t *testing.T, url, key string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", url+"/api/sign-in", strings.NewReader(`{"key":"`+key+`"}`))
	req.Header.Set("X-Broker-Page", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// After too many incorrect keys, the page refuses each sign-in for a time,
// the correct key also.
func TestAdminSignInRateLimit(t *testing.T) {
	url := openPageURL(t, pageKey)
	for i := 0; i < signInMaxFails; i++ {
		if got := signInStatus(t, url, "wrong"); got != http.StatusUnauthorized {
			t.Fatalf("incorrect key %d: %d, want 401", i+1, got)
		}
	}
	if got := signInStatus(t, url, "wrong"); got != http.StatusTooManyRequests {
		t.Fatalf("incorrect key after the maximum: %d, want 429", got)
	}
	if got := signInStatus(t, url, pageKey); got != http.StatusTooManyRequests {
		t.Fatalf("correct key during the block: %d, want 429", got)
	}
}

// With no key, a web site can give its own name the address of this computer. Its page is
// then the same origin as the portal, so the broker must look at the name.
func TestAdminOpenAnswersOnlyToItsOwnNames(t *testing.T) {
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{M: m, PageURL: "http://portal.example:3200"}
	a.Watch(m)
	for key, codes := range map[string]map[string]int{
		"": {
			"localhost:3200": 200, "127.0.0.1:3200": 200, "[::1]:3200": 200, "localhost": 200,
			"192.0.2.7:3200": 200, "portal.example:3200": 200, "Portal.Example": 200,
			"evil.example:3200": 421, "evil.example": 421, "localhost.evil.example:3200": 421, "": 421,
		},
		pageKey: {"evil.example:3200": 401}, // no session, so there is nothing to see
	} {
		h := AdminHandler(a, key)
		for host, code := range codes {
			r := httptest.NewRequest("GET", "/api/state", nil)
			r.Host = host
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != code {
				t.Errorf("key %q, name %q: %d, want %d", key, host, w.Code, code)
			}
		}
	}
}

// A web site can open the portal with a wrong link code again and again. This must not
// lock the owner out.
func TestWrongLinkCodesDoNotLockTheOwnerKey(t *testing.T) {
	url := openPageURL(t, pageKey)
	var wg sync.WaitGroup
	for range signInMaxFails + 2 {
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
	if got := signInStatus(t, url, pageKey); got != http.StatusNoContent {
		t.Errorf("the correct key after the wrong codes: %d, want 204", got)
	}
}
