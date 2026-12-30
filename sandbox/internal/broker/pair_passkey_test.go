package broker

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// BDD 2 & 4: 6-character device pairing (request, check, permit, poll, single-use,
// refuse, expire).
func TestPairCodeFlowPermitRefuseExpire(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{M: m, Portal: testPortal(), PageURL: "http://localhost:3200"}
	a.Watch(m)
	api := NewAdminAPI(a, false)
	api.s.now = func() time.Time { return now }
	api.s.pairs.Now = func() time.Time { return now }
	api.s.links.Now = func() time.Time { return now }
	api.s.sessions().Now = func() time.Time { return now }
	api.s.failDelay = 0

	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	ownerCookie := &http.Cookie{Name: "broker_session_3200", Value: a.Sessions.NewWith("Chrome on macOS", "link", "terminal", "http://localhost:3200", adminSession)}

	do := func(c *http.Cookie, ua, method, path, body string) (*http.Response, string) {
		t.Helper()
		rq, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		rq.Header.Set("X-Broker-Page", "1")
		if ua != "" {
			rq.Header.Set("User-Agent", ua)
		}
		if c != nil {
			rq.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		defer resp.Body.Close()
		return resp, string(mustReadAll(t, resp))
	}

	// 1. New device requests a 6-character code.
	resp, body := do(nil, "Mozilla/5.0 (Windows NT 10.0) Edg/131.0", "POST", "/api/sign-in/request", "")
	if resp.StatusCode != 200 {
		t.Fatalf("request: %d %s", resp.StatusCode, body)
	}
	var req struct {
		Code      string `json:"code"`
		Secret    string `json:"secret"`
		ExpiresIn int    `json:"expires_in"`
	}
	must(t, json.Unmarshal([]byte(body), &req))
	if len(req.Code) != 7 || req.Code[3] != ' ' || len(req.Secret) < 40 || req.ExpiresIn != 300 {
		t.Fatalf("bad pair request: %+v", req)
	}

	// Poll while waiting -> waiting, no cookie.
	resp, body = do(nil, "", "POST", "/api/sign-in/poll", `{"secret":"`+req.Secret+`"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"state":"waiting"`) || len(resp.Cookies()) != 0 {
		t.Fatalf("poll waiting: %d %s cookies=%v", resp.StatusCode, body, resp.Cookies())
	}

	// Owner checks code (case-insensitive, hyphen tolerated).
	noisy := strings.ToLower(strings.ReplaceAll(req.Code, " ", "-"))
	resp, body = do(ownerCookie, uaChromeMac, "POST", "/api/sign-in/requests/check", `{"code":"`+noisy+`"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"browser":"Edge on Windows"`) {
		t.Fatalf("check: %d %s", resp.StatusCode, body)
	}

	// Owner permits it.
	resp, body = do(ownerCookie, uaChromeMac, "POST", "/api/sign-in/requests/permit", `{"code":"`+noisy+`"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"browser":"Edge on Windows"`) {
		t.Fatalf("permit: %d %s", resp.StatusCode, body)
	}

	// New device polls -> signed_in + 90-day session cookie!
	resp, body = do(nil, "Mozilla/5.0 (Windows NT 10.0) Edg/131.0", "POST", "/api/sign-in/poll", `{"secret":"`+req.Secret+`"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"state":"signed_in"`) || len(resp.Cookies()) != 1 {
		t.Fatalf("poll signed_in: %d %s cookies=%v", resp.StatusCode, body, resp.Cookies())
	}
	devCookie := resp.Cookies()[0]
	if devCookie.MaxAge != 90*24*3600 {
		t.Fatalf("cookie max-age %d, want 90d", devCookie.MaxAge)
	}
	// Second poll is consumed -> expired, no cookie.
	resp, body = do(nil, "", "POST", "/api/sign-in/poll", `{"secret":"`+req.Secret+`"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"state":"expired"`) || len(resp.Cookies()) != 0 {
		t.Fatalf("second poll: %d %s", resp.StatusCode, body)
	}
	// New device can now read /api/sessions and sees method="code", from="Chrome on macOS".
	resp, body = do(devCookie, "", "GET", "/api/sessions", "")
	if resp.StatusCode != 200 || !strings.Contains(body, `"method":"code"`) || !strings.Contains(body, `"from":"Chrome on macOS"`) {
		t.Fatalf("sessions after pair: %d %s", resp.StatusCode, body)
	}

	// 2. Refuse flow.
	_, body = do(nil, uaSafariIPhone, "POST", "/api/sign-in/request", "")
	var req2 struct {
		Code, Secret string
	}
	must(t, json.Unmarshal([]byte(body), &req2))
	resp, _ = do(ownerCookie, uaChromeMac, "POST", "/api/sign-in/requests/refuse", `{"code":"`+req2.Code+`"}`)
	if resp.StatusCode != 204 {
		t.Fatalf("refuse: %d", resp.StatusCode)
	}
	resp, body = do(nil, "", "POST", "/api/sign-in/poll", `{"secret":"`+req2.Secret+`"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"state":"refused"`) || len(resp.Cookies()) != 0 {
		t.Fatalf("poll refused: %d %s", resp.StatusCode, body)
	}

	// 3. Expire after 5 minutes.
	_, body = do(nil, uaSafariIPhone, "POST", "/api/sign-in/request", "")
	var req3 struct {
		Code, Secret string
	}
	must(t, json.Unmarshal([]byte(body), &req3))
	now = now.Add(pairLife + time.Second)
	resp, body = do(nil, "", "POST", "/api/sign-in/poll", `{"secret":"`+req3.Secret+`"}`)
	if resp.StatusCode != 200 || !strings.Contains(body, `"state":"expired"`) {
		t.Fatalf("poll expired: %d %s", resp.StatusCode, body)
	}
	resp, _ = do(ownerCookie, uaChromeMac, "POST", "/api/sign-in/requests/check", `{"code":"`+req3.Code+`"}`)
	if resp.StatusCode != 404 {
		t.Fatalf("check expired: %d", resp.StatusCode)
	}
}

// BDD: 20 waiting devices cap -> 21st gets 429 while other methods still work;
// 10 wrong codes in 1 minute -> 429 for 1 minute while other methods still work.
func TestPairQueueCapAndWrongCodeRateLimit(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{M: m, Portal: testPortal(), PageURL: "http://localhost:3200"}
	a.Watch(m)
	api := NewAdminAPI(a, false)
	api.s.now = func() time.Time { return now }
	api.s.pairs.Now = func() time.Time { return now }
	api.s.links.Now = func() time.Time { return now }
	api.s.sessions().Now = func() time.Time { return now }
	api.s.failDelay = 0

	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	lsrv := httptest.NewServer(api.LocalHandler())
	t.Cleanup(lsrv.Close)

	ownerCookie := &http.Cookie{Name: "broker_session_3200", Value: a.Sessions.New("Chrome on macOS", adminSession)}
	post := func(base string, c *http.Cookie, path, body string) (*http.Response, string) {
		rq, _ := http.NewRequest("POST", base+path, strings.NewReader(body))
		rq.Header.Set("X-Broker-Page", "1")
		if c != nil {
			rq.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		defer resp.Body.Close()
		return resp, string(mustReadAll(t, resp))
	}

	// Fill all 20 waiting slots.
	var firstCode string
	for i := range pairMaxWaiting {
		resp, body := post(srv.URL, nil, "/api/sign-in/request", "")
		if resp.StatusCode != 200 {
			t.Fatalf("slot %d: %d %s", i, resp.StatusCode, body)
		}
		if i == 0 {
			var r struct{ Code string }
			must(t, json.Unmarshal([]byte(body), &r))
			firstCode = r.Code
		}
	}
	// 21st gets 429.
	resp, body := post(srv.URL, nil, "/api/sign-in/request", "")
	if resp.StatusCode != 429 || !strings.Contains(body, "Too many devices wait for a sign-in") {
		t.Fatalf("21st request: %d %s", resp.StatusCode, body)
	}
	// Local channel link and signed-in session still work while queue is full.
	resp, linkBody := post(lsrv.URL, nil, "/api/link", "")
	if resp.StatusCode != 200 {
		t.Fatalf("local /api/link while pair queue full: %d", resp.StatusCode)
	}
	var link struct{ URL string }
	must(t, json.Unmarshal([]byte(linkBody), &link))
	_, code, _ := strings.Cut(link.URL, "#link=")
	if resp, _ := post(srv.URL, nil, "/api/sign-in/link", `{"code":"`+code+`"}`); resp.StatusCode != 204 {
		t.Fatalf("link sign-in while pair queue full: %d", resp.StatusCode)
	}

	// 10 wrong codes lock check/permit/refuse for 1 minute.
	for i := range pairMaxFails {
		if resp, _ := post(srv.URL, ownerCookie, "/api/sign-in/requests/check", `{"code":"222 222"}`); resp.StatusCode != 404 {
			t.Fatalf("wrong code %d: %d", i+1, resp.StatusCode)
		}
	}
	// 11th (even valid code!) gets 429 + Retry-After: 60.
	resp, body = post(srv.URL, ownerCookie, "/api/sign-in/requests/check", `{"code":"`+firstCode+`"}`)
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") != "60" {
		t.Fatalf("during lock: %d Retry-After=%q %s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	// One-time links still work during the 6-char wrong-code lock.
	_, linkBody2 := post(lsrv.URL, nil, "/api/link", "")
	must(t, json.Unmarshal([]byte(linkBody2), &link))
	_, code2, _ := strings.Cut(link.URL, "#link=")
	if resp, _ := post(srv.URL, nil, "/api/sign-in/link", `{"code":"`+code2+`"}`); resp.StatusCode != 204 {
		t.Fatalf("link sign-in during 6-char lock: %d", resp.StatusCode)
	}
	// After 61 seconds the lock clears and the valid code is accepted.
	now = now.Add(61 * time.Second)
	if resp, _ := post(srv.URL, ownerCookie, "/api/sign-in/requests/check", `{"code":"`+firstCode+`"}`); resp.StatusCode != 200 {
		t.Fatalf("after lock expired: %d", resp.StatusCode)
	}
}

// BDD: QR address trust rules, local-only vs home network vs verified https origin
// vs one-container mode.
func TestQRAddressTrustRules(t *testing.T) {
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{
		M:          m,
		Portal:     testPortal(),
		PageURL:    "http://localhost:3200",
		PortalBind: "127.0.0.1",
		PortalPort: 3200,
	}
	a.Onboarding = &OnboardingService{A: a}
	must(t, a.Onboarding.SetHost(HostChecks{
		Steps:     []StepView{{ID: stepEngine, State: stepDone}},
		Addresses: []string{"192.0.2.10"},
	}))
	a.Watch(m)
	api := NewAdminAPI(a, false)

	tok := a.Sessions.New("Chrome on macOS", adminSession)
	cookie := &http.Cookie{Name: "broker_session_3200", Value: tok}

	req := func(h http.Handler, method, host, proto, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
		r.Host = host
		if proto != "" {
			r.Header.Set("X-Forwarded-Proto", proto)
		}
		r.Header.Set("X-Broker-Page", "1")
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// Unauthenticated request with forged Host must NEVER pollute qrBaseURL.
	_ = req(api.Handler(), "POST", "evil.example", "https", "/api/sign-in/request", "", nil)
	if w := req(api.Handler(), "POST", "localhost:3200", "", "/api/link", `{"qr":true}`, cookie); w.Code != 409 {
		t.Fatalf("local-only QR should return 409, got %d %s", w.Code, w.Body.String())
	}

	// Open home network -> QR from localhost uses LAN address 192.0.2.10:3200.
	a.PortalBind = "0.0.0.0"
	w := req(api.Handler(), "POST", "localhost:3200", "", "/api/link", `{"qr":true}`, cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"address":"http://192.0.2.10:3200"`) || !strings.Contains(w.Body.String(), `"qr":"data:image/png;base64,`) {
		t.Fatalf("LAN QR: %d %s", w.Code, w.Body.String())
	}
	// Terminal QR over local channel also uses LAN address.
	w = req(api.LocalHandler(), "POST", "broker", "", "/api/link", `{"qr_only":true}`, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"address":"http://192.0.2.10:3200"`) || !strings.Contains(w.Body.String(), `"qr_text":"`) {
		t.Fatalf("terminal QR: %d %s", w.Code, w.Body.String())
	}

	// Close home network, sign in via verified https origin -> QR uses https origin
	// even when requested from localhost later.
	a.PortalBind = "127.0.0.1"
	w = req(api.Handler(), "GET", "crew.example.com", "https", "/api/sessions", "", cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"qr_url_base":"https://crew.example.com"`) {
		t.Fatalf("verified https origin: %d %s", w.Code, w.Body.String())
	}
	w = req(api.Handler(), "POST", "localhost:3200", "", "/api/link", `{"qr":true}`, cookie)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"address":"https://crew.example.com"`) {
		t.Fatalf("localhost QR after verified https: %d %s", w.Code, w.Body.String())
	}

	// One-container mode: even with PortalBind=0.0.0.0 inside container, network.open
	// is false and docker_run command is reported.
	a.OneContainer = true
	a.PortalBind = "0.0.0.0"
	a.Commands = Commands{Prefix: "docker exec gc2 groundcrew"}
	w = req(api.Handler(), "GET", "localhost:3200", "", "/api/sessions", "", cookie)
	var sess struct {
		Network NetworkView `json:"network"`
	}
	must(t, json.Unmarshal(w.Body.Bytes(), &sess))
	if sess.Network.Open || !sess.Network.OneContainer || !strings.Contains(sess.Network.DockerRun, "-p 3200:3200") {
		t.Fatalf("one-container network view: %+v", sess.Network)
	}
}

// BDD 3 & 6: Passkeys full WebAuthn registration + discoverable login + RP ID
// and origin checks + sign-count update + delete + Sign out of all removes passkeys.
func TestPasskeyFullCeremonyAndSecurity(t *testing.T) {
	pkFile := filepath.Join(t.TempDir(), "settings", "passkeys.json")
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{
		M:        m,
		Portal:   testPortal(),
		PageURL:  "http://localhost:3200",
		Passkeys: &PasskeyStore{File: pkFile},
	}
	a.Watch(m)
	api := NewAdminAPI(a, false)
	h := api.Handler()

	tok := a.Sessions.New("Chrome on macOS", adminSession)
	ownerCookie := &http.Cookie{Name: "broker_session_3200", Value: tok}

	send := func(host, proto, method, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
		r.Host = host
		if proto != "" {
			r.Header.Set("X-Forwarded-Proto", proto)
		}
		r.Header.Set("X-Broker-Page", "1")
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// 1. Check eligibility matrix: localhost (http/https) & https://<domain> allowed;
	// IP addresses and http://<domain> refused.
	for _, tc := range []struct {
		host, proto string
		eligible    bool
	}{
		{"localhost:3200", "http", true},
		{"localhost:3200", "https", true},
		{"crew.example.com", "https", true},
		{"192.0.2.10:3200", "http", false},
		{"192.0.2.10", "https", false},
		{"127.0.0.1:3200", "http", false},
		{"crew.example.com", "http", false},
	} {
		w := send(tc.host, tc.proto, "GET", "/api/sign-in/options", "", nil)
		var opt struct {
			Passkey         bool `json:"passkey"`
			PasskeyEligible bool `json:"passkey_eligible"`
		}
		must(t, json.Unmarshal(w.Body.Bytes(), &opt))
		if opt.PasskeyEligible != tc.eligible || opt.Passkey {
			t.Errorf("%s://%s: got %+v, want eligible=%v", tc.proto, tc.host, opt, tc.eligible)
		}
		if !tc.eligible {
			if w2 := send(tc.host, tc.proto, "POST", "/api/passkeys/register/begin", "", ownerCookie); w2.Code != 400 {
				t.Errorf("register/begin on ineligible %s://%s: %d, want 400", tc.proto, tc.host, w2.Code)
			}
		}
	}

	// 2. Register a real ECDSA P-256 passkey on https://crew.example.com.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(t, err)
	credID := []byte("0123456789abcdef")

	registerOn := func(host, proto, name string) (pkID string, userHandle []byte) {
		t.Helper()
		w := send(host, proto, "POST", "/api/passkeys/register/begin", "", ownerCookie)
		if w.Code != 200 {
			t.Fatalf("register/begin: %d %s", w.Code, w.Body.String())
		}
		var begin struct {
			CeremonyID string `json:"ceremony_id"`
			PublicKey  struct {
				Challenge string `json:"challenge"`
				RP        struct {
					ID string `json:"id"`
				} `json:"rp"`
				User struct {
					ID string `json:"id"`
				} `json:"user"`
			} `json:"publicKey"`
		}
		must(t, json.Unmarshal(w.Body.Bytes(), &begin))
		userHandle, err = base64.RawURLEncoding.DecodeString(begin.PublicKey.User.ID)
		must(t, err)
		origin := proto + "://" + host
		clientData, _ := json.Marshal(map[string]any{
			"type":        "webauthn.create",
			"challenge":   begin.PublicKey.Challenge,
			"origin":      origin,
			"crossOrigin": false,
		})
		attObj := buildNoneAttestation(begin.PublicKey.RP.ID, credID, &priv.PublicKey, 1)
		respPayload, _ := json.Marshal(map[string]any{
			"ceremony_id": begin.CeremonyID,
			"name":        name,
			"response": map[string]any{
				"id":    base64.RawURLEncoding.EncodeToString(credID),
				"rawId": base64.RawURLEncoding.EncodeToString(credID),
				"type":  "public-key",
				"response": map[string]any{
					"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
					"attestationObject": base64.RawURLEncoding.EncodeToString(attObj),
				},
			},
		})
		w2 := send(host, proto, "POST", "/api/passkeys/register/finish", string(respPayload), ownerCookie)
		if w2.Code != 200 {
			t.Fatalf("register/finish: %d %s", w2.Code, w2.Body.String())
		}
		var fin struct {
			Passkey PasskeyView `json:"passkey"`
		}
		must(t, json.Unmarshal(w2.Body.Bytes(), &fin))
		return fin.Passkey.ID, userHandle
	}

	pkID, userHandle := registerOn("crew.example.com", "https", "Face ID on iPhone")

	// Check passkeys.json permissions and content.
	rawPK, err := os.ReadFile(pkFile)
	must(t, err)
	if fi, _ := os.Stat(pkFile); fi.Mode().Perm() != 0o600 {
		t.Fatalf("passkeys.json mode: %v", fi.Mode())
	}
	if !strings.Contains(string(rawPK), "Face ID on iPhone") {
		t.Fatalf("passkeys.json missing name: %s", rawPK)
	}

	// Sign-in options: true on https://crew.example.com, false on localhost.
	w := send("crew.example.com", "https", "GET", "/api/sign-in/options", "", nil)
	if !strings.Contains(w.Body.String(), `"passkey":true`) {
		t.Fatalf("options on crew.example.com: %s", w.Body.String())
	}
	w = send("localhost:3200", "http", "GET", "/api/sign-in/options", "", nil)
	if !strings.Contains(w.Body.String(), `"passkey":false`) {
		t.Fatalf("options on localhost should be false: %s", w.Body.String())
	}

	// 3. Discoverable passkey login on https://crew.example.com.
	w = send("crew.example.com", "https", "POST", "/api/sign-in/passkey/begin", "", nil)
	if w.Code != 200 {
		t.Fatalf("passkey/begin: %d %s", w.Code, w.Body.String())
	}
	var lbegin struct {
		CeremonyID string `json:"ceremony_id"`
		PublicKey  struct {
			Challenge string `json:"challenge"`
			RPID      string `json:"rpId"`
		} `json:"publicKey"`
	}
	must(t, json.Unmarshal(w.Body.Bytes(), &lbegin))
	clientData, _ := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   lbegin.PublicKey.Challenge,
		"origin":      "https://crew.example.com",
		"crossOrigin": false,
	})
	authData, sig := buildAssertion(lbegin.PublicKey.RPID, clientData, priv, 2)
	finishBody, _ := json.Marshal(map[string]any{
		"ceremony_id": lbegin.CeremonyID,
		"response": map[string]any{
			"id":    base64.RawURLEncoding.EncodeToString(credID),
			"rawId": base64.RawURLEncoding.EncodeToString(credID),
			"type":  "public-key",
			"response": map[string]any{
				"clientDataJSON":    base64.RawURLEncoding.EncodeToString(clientData),
				"authenticatorData": base64.RawURLEncoding.EncodeToString(authData),
				"signature":         base64.RawURLEncoding.EncodeToString(sig),
				"userHandle":        base64.RawURLEncoding.EncodeToString(userHandle),
			},
		},
	})
	w = send("crew.example.com", "https", "POST", "/api/sign-in/passkey/finish", string(finishBody), nil)
	if w.Code != 204 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("passkey/finish: %d %s cookies=%v", w.Code, w.Body.String(), w.Result().Cookies())
	}
	pkCookie := w.Result().Cookies()[0]
	if !pkCookie.Secure || pkCookie.MaxAge != 90*24*3600 {
		t.Fatalf("passkey cookie: %+v", pkCookie)
	}
	// Verify signCount persisted as 2 and LastUse updated.
	reloaded := &PasskeyStore{File: pkFile}
	reloaded.load()
	if len(reloaded.st.Passkeys) != 1 || reloaded.st.Passkeys[0].Credential.Authenticator.SignCount != 2 || reloaded.st.Passkeys[0].LastUse.IsZero() {
		t.Fatalf("persisted passkey after login: %+v", reloaded.st.Passkeys)
	}

	// 4. Delete one passkey.
	if w := send("crew.example.com", "https", "DELETE", "/api/passkeys/"+pkID, "", ownerCookie); w.Code != 204 {
		t.Fatalf("delete passkey: %d %s", w.Code, w.Body.String())
	}
	if w := send("crew.example.com", "https", "DELETE", "/api/passkeys/"+pkID, "", ownerCookie); w.Code != 404 {
		t.Fatalf("second delete passkey: %d", w.Code)
	}

	// 5. BDD 6: Sign out of all removes ALL sessions AND ALL passkeys.
	registerOn("crew.example.com", "https", "Touch ID on Mac")
	if !a.Passkeys.HasForRP("crew.example.com") {
		t.Fatal("expected passkey before sign-out-all")
	}
	if w := send("crew.example.com", "https", "POST", "/api/sessions/sign-out-all", "", pkCookie); w.Code != 204 {
		t.Fatalf("sign-out-all: %d %s", w.Code, w.Body.String())
	}
	if a.Passkeys.HasForRP("crew.example.com") || len(a.Passkeys.List()) != 0 {
		t.Fatalf("passkeys left after sign-out-all: %+v", a.Passkeys.List())
	}
	if w := send("crew.example.com", "https", "GET", "/api/state", "", ownerCookie); w.Code != 401 {
		t.Fatalf("old session after sign-out-all: %d", w.Code)
	}
}

// BDD 2: Setup helper network open/close job dispatch (does not block on active runs).
func TestHelperNetworkToggle(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.a.PortalBind = "127.0.0.1"
	f.a.PortalPort = 3200
	f.a.Helper = &Helper{A: f.a, File: filepath.Join(t.TempDir(), "helper.json"), waitTime: 200 * time.Millisecond}
	api := NewAdminAPI(f.a, false)
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)
	f.url = srv.URL

	// Start helper polling in background so helper.Here() is true.
	jobCh := make(chan HelperJob, 1)
	go func() {
		if j, ok := f.a.Helper.Next(t.Context()); ok {
			jobCh <- j
		}
	}()
	waitUntil(t, "helper connects", func() bool { return f.a.Helper.Here() })

	// Request opening home network.
	resp, body := f.do("POST", "/api/network", pageKey, `{"open":true}`, true)
	if resp.StatusCode != 202 {
		t.Fatalf("POST /api/network open: %d %s", resp.StatusCode, body)
	}
	select {
	case j := <-jobCh:
		if j.Action != "network" || j.Platform != "open" {
			t.Fatalf("helper job: %+v", j)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("helper did not receive network job")
	}
	if w := f.a.Helper.NetworkWork(); w == nil || w.Action != "open" || w.State != stepRunning {
		t.Fatalf("NetworkWork: %+v", w)
	}
	must(t, f.a.Helper.Note(HelperNote{HelperJob: HelperJob{Action: "network", Platform: "open"}, State: stepDone}))
	f.a.PortalBind = "0.0.0.0"
	// Already open -> 409.
	if resp, _ := f.do("POST", "/api/network", pageKey, `{"open":true}`, true); resp.StatusCode != 409 {
		t.Fatalf("open when already open: %d", resp.StatusCode)
	}
}

func mustReadAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	var buf []byte
	tmp := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return buf
}

// buildNoneAttestation constructs a minimal CBOR "none" attestation object for
// an ECDSA P-256 (ES256) WebAuthn credential with UP+UV+AT flags set.
func buildNoneAttestation(rpID string, credID []byte, pub *ecdsa.PublicKey, signCount uint32) []byte {
	rawPub, err := pub.Bytes()
	if err != nil || len(rawPub) != 65 || rawPub[0] != 0x04 {
		panic("unexpected P-256 public key bytes")
	}
	x, y := rawPub[1:33], rawPub[33:65]
	// COSE_Key CBOR map: {1: 2, 3: -7, -1: 1, -2: x, -3: y}
	var cose []byte
	cose = append(cose, 0xa5)
	cose = append(cose, 0x01, 0x02) // kty: EC2
	cose = append(cose, 0x03, 0x26) // alg: ES256 (-7)
	cose = append(cose, 0x20, 0x01) // crv: P-256 (1)
	cose = append(cose, 0x21, 0x58, 0x20)
	cose = append(cose, x...)
	cose = append(cose, 0x22, 0x58, 0x20)
	cose = append(cose, y...)

	rpHash := sha256.Sum256([]byte(rpID))
	var authData []byte
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x01|0x04|0x40) // UP | UV | AT
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], signCount)
	authData = append(authData, sc[:]...)
	authData = append(authData, make([]byte, 16)...) // zero AAGUID
	var cl [2]byte
	binary.BigEndian.PutUint16(cl[:], uint16(len(credID)))
	authData = append(authData, cl[:]...)
	authData = append(authData, credID...)
	authData = append(authData, cose...)

	// CBOR map: {"fmt":"none","attStmt":{},"authData":authData}
	var att []byte
	att = append(att, 0xa3)
	att = append(att, 0x63)
	att = append(att, "fmt"...)
	att = append(att, 0x64)
	att = append(att, "none"...)
	att = append(att, 0x67)
	att = append(att, "attStmt"...)
	att = append(att, 0xa0)
	att = append(att, 0x68)
	att = append(att, "authData"...)
	if len(authData) < 256 {
		att = append(att, 0x58, byte(len(authData)))
	} else {
		att = append(att, 0x59, byte(len(authData)>>8), byte(len(authData)))
	}
	att = append(att, authData...)
	return att
}

// buildAssertion constructs WebAuthn authenticatorData (UP+UV) and an ASN.1
// ECDSA-SHA256 signature over authData || sha256(clientDataJSON).
func buildAssertion(rpID string, clientData []byte, priv *ecdsa.PrivateKey, signCount uint32) (authData, sig []byte) {
	rpHash := sha256.Sum256([]byte(rpID))
	authData = append(authData, rpHash[:]...)
	authData = append(authData, 0x01|0x04) // UP | UV
	var sc [4]byte
	binary.BigEndian.PutUint32(sc[:], signCount)
	authData = append(authData, sc[:]...)

	cdHash := sha256.Sum256(clientData)
	msg := append(append([]byte{}, authData...), cdHash[:]...)
	digest := sha256.Sum256(msg)
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		panic(err)
	}
	return authData, sig
}
