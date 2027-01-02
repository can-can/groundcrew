package broker

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// adminCookie starts the name of the session cookie (cookieName). Alone it is the
	// name of the versions before 0.1.
	adminCookie = "broker_session"
	// adminSession is how long an idle browser stays signed in (sliding on each use).
	adminSession = 90 * 24 * time.Hour
)

type localAdminCtxKey struct{}

// isLocalAdmin tells if the request arrived on the broker's local Unix socket
// (inside the broker container, never over TCP).
func isLocalAdmin(r *http.Request) bool {
	v, _ := r.Context().Value(localAdminCtxKey{}).(bool)
	return v
}

// NetworkView tells the portal whether devices in the home network can reach it
// and what address to put in a QR code.
type NetworkView struct {
	Open         bool         `json:"open"`
	OneContainer bool         `json:"one_container"`
	Helper       bool         `json:"helper"`
	Port         int          `json:"port"`
	Addresses    []string     `json:"addresses"`
	QRURLBase    string       `json:"qr_url_base"`
	Command      string       `json:"command"`
	DockerRun    string       `json:"docker_run,omitempty"`
	Work         *AdapterWork `json:"work,omitempty"`
}

// AdminAPI serves the portal over TCP (Handler) and over the local Unix socket
// inside the broker container (LocalHandler). Both share sessions, links,
// pairing requests, passkeys and rate limits.
type AdminAPI struct {
	s     *adminAPI
	tcp   http.Handler
	local http.Handler
}

// Handler serves requests from browsers over TCP. Requests are never treated as
// local owner commands.
func (api *AdminAPI) Handler() http.Handler { return api.tcp }

// LocalHandler serves requests from sandbox-broker CLI commands over the local
// Unix domain socket inside the broker container.
func (api *AdminAPI) LocalHandler() http.Handler { return api.local }

type adminAPI struct {
	a         *Admin
	open      bool // --admin-open: every request is signed in
	now       func() time.Time
	failDelay time.Duration

	mu    sync.Mutex
	own   *PageSessions // the sessions when a is nil
	ownPK *PasskeyStore // the passkeys when a is nil
	links *LinkCodes
	pairs *PairCodes
}

// sessions gives the sessions of the portal. With no Admin (tests), they are
// only in this adminAPI.
func (s *adminAPI) sessions() *PageSessions {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.a != nil {
		s.a.sessionsOnce.Do(func() {
			if s.a.Sessions == nil {
				s.a.Sessions = &PageSessions{}
			}
			if s.a.Sessions.Now == nil {
				s.a.Sessions.Now = s.now
			}
		})
		return s.a.Sessions
	}
	if s.own == nil {
		s.own = &PageSessions{Now: s.now}
	}
	return s.own
}

// passkeys gives the passkeys of the portal.
func (s *adminAPI) passkeys() *PasskeyStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.a != nil {
		s.a.passkeysOnce.Do(func() {
			if s.a.Passkeys == nil {
				s.a.Passkeys = &PasskeyStore{}
			}
			if s.a.Passkeys.Now == nil {
				s.a.Passkeys.Now = s.now
			}
		})
		return s.a.Passkeys
	}
	if s.ownPK == nil {
		s.ownPK = &PasskeyStore{Now: s.now}
	}
	return s.ownPK
}

// signedIn tells if the request is authenticated without refreshing a cookie.
func (s *adminAPI) signedIn(r *http.Request) bool {
	if s.open || isLocalAdmin(r) {
		return true
	}
	return s.sessions().Use(s.cookieOf(r))
}

// useSession checks authentication, extends the sliding 90-day session,
// refreshes the cookie at most once per day, and remembers verified non-loopback
// origins for QR links.
func (s *adminAPI) useSession(w http.ResponseWriter, r *http.Request) bool {
	if s.open || isLocalAdmin(r) {
		return true
	}
	token := s.cookieOf(r)
	ok, refresh := s.sessions().UseRefresh(token, adminSession)
	if !ok {
		return false
	}
	if refresh && w != nil {
		s.setCookie(w, r, s.cookieName(), token, int(adminSession/time.Second))
	}
	if orig := requestOrigin(r); orig != "" && !isLoopbackOrigin(orig) {
		s.sessions().NoteAddress(token, orig)
	}
	return true
}

// cookieName gives the name of the session cookie. A browser has the same cookies for
// all ports of a computer, so the name has the port of this installation.
func (s *adminAPI) cookieName() string {
	if s.a != nil {
		if u, err := url.Parse(s.a.PageURL); err == nil && u.Port() != "" {
			return adminCookie + "_" + u.Port()
		}
		if s.a.PortalPort > 0 {
			return adminCookie + "_" + strconv.Itoa(s.a.PortalPort)
		}
	}
	return adminCookie
}

// cookieOf gives the token of the session cookie of r, or "". The cookie with the old
// name is good too, so a browser stays signed in after the update to this version.
func (s *adminAPI) cookieOf(r *http.Request) string {
	for _, name := range []string{s.cookieName(), adminCookie} {
		if c, err := r.Cookie(name); err == nil && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

// dropCookie takes the session cookie out of the browser of the request.
func (s *adminAPI) dropCookie(w http.ResponseWriter, r *http.Request) {
	s.setCookie(w, r, s.cookieName(), "", -1)
	if s.cookieName() != adminCookie {
		s.setCookie(w, r, adminCookie, "", -1)
	}
}

func (s *adminAPI) setCookie(w http.ResponseWriter, r *http.Request, name, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: age, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: isHTTPS(r)})
}

// issueSession creates a 90-day session for the browser and writes Set-Cookie
// without writing a response status code.
func (s *adminAPI) issueSession(w http.ResponseWriter, r *http.Request, method, from string) {
	token := s.sessions().NewWith(browserName(r.UserAgent()), method, from, requestOrigin(r), adminSession)
	s.setCookie(w, r, s.cookieName(), token, int(adminSession/time.Second))
}

// startSessionWith creates a session and replies 204 No Content.
func (s *adminAPI) startSessionWith(w http.ResponseWriter, r *http.Request, method, from string) {
	s.issueSession(w, r, method, from)
	w.WriteHeader(http.StatusNoContent)
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// requestOrigin builds the canonical scheme://host[:port] from r.Host and TLS /
// X-Forwarded-Proto. Empty if r.Host is missing or malformed.
func requestOrigin(r *http.Request) string {
	raw := strings.TrimSpace(r.Host)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n/@\\?#") {
		return ""
	}
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil {
		// No port; strip brackets if IPv6 literal.
		host = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
		port = ""
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return ""
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		if _, err := strconv.Atoi(port); err != nil {
			return ""
		}
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return scheme + "://[" + host + "]"
	}
	return scheme + "://" + host
}

// isLoopbackOrigin tells if raw is empty, invalid, localhost, *.localhost,
// 127.0.0.0/8, ::1, or an unspecified address (0.0.0.0 / ::).
func isLoopbackOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return true
	}
	h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if h == "" || h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return true
	}
	return false
}

func (a *Admin) isOneContainer() bool {
	if a == nil {
		return false
	}
	return a.OneContainer || strings.HasPrefix(a.Commands.Prefix, "docker exec ")
}

func (a *Admin) networkOpen() bool {
	if a == nil || a.isOneContainer() {
		return false
	}
	b := strings.ToLower(strings.TrimSpace(a.PortalBind))
	if b == "" || b == "127.0.0.1" || b == "::1" || b == "localhost" {
		return false
	}
	return true
}

func (a *Admin) portalPort() int {
	if a != nil {
		if a.PortalPort > 0 {
			return a.PortalPort
		}
		if u, err := url.Parse(a.PageURL); err == nil && u.Port() != "" {
			if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 {
				return p
			}
		}
	}
	return 3200
}

func (a *Admin) oneContainerCommand() string {
	name := "groundcrew"
	if a != nil {
		if f := strings.Fields(a.Commands.Prefix); len(f) >= 3 && f[0] == "docker" && f[1] == "exec" {
			name = f[2]
		}
	}
	port := a.portalPort()
	extra := ""
	if port != 3200 {
		extra = fmt.Sprintf(" -e GC_PAGE_PORT=%d", port)
	}
	return fmt.Sprintf("docker rm -f %s && docker run -d --name %s --privileged --restart unless-stopped -p %d:%d%s -v %s:/data ghcr.io/can-can/groundcrew", name, name, port, port, extra, name)
}

// qrBaseURL returns the trusted non-loopback base URL for QR links, or "" if
// the portal is only reachable locally. It never uses an unauthenticated Host
// header: only a signed-in browser's non-loopback origin, non-loopback
// GC_PAGE_URL, a previously signed-in non-loopback origin, or a host LAN
// address when home-network access is open.
func (s *adminAPI) qrBaseURL(r *http.Request) string {
	if r != nil && !isLocalAdmin(r) {
		if orig := requestOrigin(r); orig != "" && !isLoopbackOrigin(orig) {
			return orig
		}
	}
	if s.a != nil {
		if p := strings.TrimRight(s.a.PageURL, "/"); p != "" && !isLoopbackOrigin(p) {
			return p
		}
	}
	if known := s.sessions().KnownOrigin(); known != "" {
		return known
	}
	if s.a != nil && s.a.networkOpen() && s.a.Onboarding != nil {
		if addrs := s.a.Onboarding.HostAddresses(); len(addrs) > 0 {
			return fmt.Sprintf("http://%s:%d", addrs[0], s.a.portalPort())
		}
	}
	return ""
}

func (s *adminAPI) networkView(r *http.Request) NetworkView {
	var addrs []string
	if s.a != nil && s.a.Onboarding != nil {
		addrs = s.a.Onboarding.HostAddresses()
	}
	if addrs == nil {
		addrs = []string{}
	}
	open := s.a.networkOpen()
	one := s.a.isOneContainer()
	v := NetworkView{
		Open:         open,
		OneContainer: one,
		Helper:       s.a != nil && s.a.Helper.Here(),
		Port:         s.a.portalPort(),
		Addresses:    addrs,
		QRURLBase:    s.qrBaseURL(r),
		Command:      s.a.Commands.Network(!open),
		Work:         s.a.Helper.NetworkWork(),
	}
	if one {
		v.DockerRun = s.a.oneContainerCommand()
	}
	return v
}

func fromOf(r *http.Request) string {
	if isLocalAdmin(r) {
		return "terminal"
	}
	return browserName(r.UserAgent())
}

func adminReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func adminFail(w http.ResponseWriter, status int, msg string) {
	adminReply(w, status, map[string]string{"error": msg})
}

// AdminHandler serves the broker page over TCP. With open=false (the default),
// every API request requires a valid session cookie. With open=true
// (--admin-open), every request is signed in.
func AdminHandler(a *Admin, open bool) http.Handler {
	return NewAdminAPI(a, open).Handler()
}

// NewAdminAPI builds the shared TCP and local Unix socket handlers for the
// broker page.
func NewAdminAPI(a *Admin, open bool) *AdminAPI {
	s := &adminAPI{a: a, open: open, now: time.Now, failDelay: 500 * time.Millisecond}
	s.sessions()
	s.passkeys()
	mux := http.NewServeMux()
	files := a.Portal
	if files == nil {
		files = builtPortal()
	}
	portalRoutes(mux, files, a.Commands.Open())
	s.linkRoutes(mux)
	s.pairRoutes(mux)
	s.passkeyRoutes(mux)
	mux.HandleFunc("POST /api/sign-out", func(w http.ResponseWriter, r *http.Request) {
		if !s.open {
			s.sessions().End(s.cookieOf(r))
		}
		s.dropCookie(w, r)
		w.WriteHeader(http.StatusNoContent)
	})
	s.sessionRoutes(mux)
	mux.HandleFunc("POST /api/network", s.auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Open bool `json:"open"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return
		}
		if a.Helper == nil {
			adminFail(w, http.StatusConflict, "The setup helper is not running. Use this command in a terminal: "+a.Commands.Network(in.Open))
			return
		}
		if err := a.Helper.AskNetwork(in.Open); err != nil {
			apiFail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	a.keyRoutes(mux, s.auth)
	a.lockRoutes(mux, s.auth)
	if a.M != nil {
		a.M.Code.routes(mux, s.auth, a.PageURL)
	}
	if a.Connectors.On() {
		a.Connectors.routes(mux, s.auth)
	}
	a.artifactRoutes(mux, s.auth)
	a.taskViewRoutes(mux, s.auth)
	a.platformPageRoutes(mux, s.auth)
	a.agentRoutes(mux, s.auth)
	if a.Own != nil {
		a.Own.routes(mux, s.auth)
	}
	if a.Remote != nil {
		a.Remote.routes(mux, s.auth)
	}
	if a.Settings != nil {
		a.Settings.routes(mux, s.auth)
	}
	if a.Skills != nil {
		a.Skills.routes(mux, s.auth, a.Settings, a.Version)
	}
	if a.MacJoin != nil {
		a.MacJoin.routes(mux, s.auth)
		a.macRoutes(mux, s.auth)
	}
	if a.MacCheck != nil {
		a.MacCheck.routes(mux, s.auth)
	}
	if a.Onboarding != nil {
		a.Onboarding.routes(mux, s.auth)
		a.Onboarding.taskRoutes(mux, s.auth, "/api", fromPage)
	}
	if a.Update != nil {
		a.Update.routes(mux, s.auth)
	}
	if a.Helper != nil {
		a.Helper.routes(mux, s.auth)
	}
	mux.HandleFunc("GET /api/state", s.auth(func(w http.ResponseWriter, r *http.Request) {
		adminReply(w, http.StatusOK, a.StateFor(r))
	}))
	act := func(pattern string, f func(ctx context.Context, id string) error) {
		mux.HandleFunc(pattern, s.auth(func(w http.ResponseWriter, r *http.Request) {
			// A browser that leaves must not stop a delete half-way.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
			defer cancel()
			err := f(ctx, r.PathValue("id"))
			var busy errBusy
			switch {
			case err == nil:
				w.WriteHeader(http.StatusNoContent)
			case errors.Is(err, errNone):
				adminFail(w, http.StatusNotFound, err.Error())
			case errors.As(err, &busy):
				adminFail(w, http.StatusConflict, err.Error())
			default:
				log.Printf("broker page: %s: %v", r.URL.Path, err)
				adminFail(w, http.StatusInternalServerError, err.Error())
			}
		}))
	}
	act("POST /api/runs/{id}/stop", func(_ context.Context, id string) error { return a.StopRun(id) })
	act("POST /api/sandboxes/{id}/delete", a.M.DeleteIdleSandbox)
	act("POST /api/jobs/{id}/cancel", func(_ context.Context, id string) error {
		if a.Jobs == nil {
			return errNone
		}
		return a.Jobs.CancelAny(id)
	})
	act("POST /api/faults/{id}/hide", func(_ context.Context, id string) error { return a.HideFault(id) })
	act("POST /api/mobbin/disconnect", func(context.Context, string) error {
		if !a.Mobbin.On() {
			return errNone
		}
		return a.Mobbin.Disconnect()
	})
	mux.HandleFunc("POST /api/mobbin/connect", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if !a.Mobbin.On() {
			adminFail(w, http.StatusNotFound, errNone.Error())
			return
		}
		u, err := a.Mobbin.Begin(r.Context())
		if err != nil {
			log.Printf("mobbin: start the sign-in: %v", err)
			adminFail(w, http.StatusBadGateway, err.Error())
			return
		}
		adminReply(w, http.StatusOK, map[string]string{"url": u})
	}))
	// Mobbin sends the browser here. The session cookie does not come with it
	// (SameSite=Strict); the state value is the proof.
	mux.HandleFunc("GET /mobbin/callback", func(w http.ResponseWriter, r *http.Request) {
		if !a.Mobbin.On() {
			http.NotFound(w, r)
			return
		}
		a.Mobbin.Finish(r.Context(), r.URL.Query())
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	// The sign-in of an agent program: the broker runs the sign-in command
	// of the program in a sign-in sandbox (signin.go). The link and the code
	// come with the state.
	act("POST /api/logins/{id}/cancel", func(ctx context.Context, prog string) error {
		if !a.SignIn.Can(prog) {
			return errNone
		}
		a.SignIn.Cancel(ctx, prog)
		return nil
	})
	act("POST /api/logins/{id}/connect", func(_ context.Context, prog string) error { return a.SignIn.Begin(prog) })
	// The owner gives the code from the service (Claude); the broker types
	// it into the program. The code is not logged.
	mux.HandleFunc("POST /api/logins/{prog}/code", s.auth(func(w http.ResponseWriter, r *http.Request) {
		prog := r.PathValue("prog")
		if !a.SignIn.Can(prog) {
			adminFail(w, http.StatusNotFound, errNone.Error())
			return
		}
		var in struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&in) != nil {
			adminFail(w, http.StatusBadRequest, errBadCode.Error())
			return
		}
		switch err := a.SignIn.SendCode(prog, in.Code); {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, errBadCode):
			adminFail(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, errNoCodeWanted):
			adminFail(w, http.StatusConflict, err.Error())
		default:
			adminFail(w, http.StatusBadGateway, err.Error())
		}
	}))
	act("POST /api/clean-up", func(context.Context, string) error { return a.StartCleanUp() })

	// "Run now": the owner ends the wait of a program that is at its limit.
	act("POST /api/limits/{id}/release", func(ctx context.Context, id string) error {
		if a.Limits == nil {
			return errNone
		}
		if _, ok := a.Limits.Blocked(id); !ok {
			return errNone
		}
		return a.Limits.Release(ctx, id)
	})

	// It refuses a request with a method that changes data when the browser says
	// that it is from another origin. A caller that is not a browser sends no
	// such header.
	origin := http.NewCrossOriginProtection()
	page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.open && !isLocalAdmin(r) && !ownName(r.Host, a.PageURL) {
			http.Error(w, "The portal has --admin-open, so it answers only to its own names: localhost, an IP address, and the name in GC_PAGE_URL.", http.StatusMisdirectedRequest)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; font-src 'self'; img-src data:; media-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		// Also: another site cannot send this header without a CORS answer,
		// which the broker never gives.
		post := r.Method == http.MethodPost || r.Method == http.MethodDelete || r.Method == http.MethodPut
		if post && s.open && !isLocalAdmin(r) && strings.HasPrefix(r.URL.Path, "/api/updates/") {
			adminFail(w, http.StatusForbidden, "Updates require an owner sign-in.")
			return
		}
		if post && r.Header.Get("X-Broker-Page") == "" || origin.Check(r) != nil {
			adminFail(w, http.StatusForbidden, "The request is not from the broker page.")
			return
		}
		mux.ServeHTTP(w, r)
	})
	var tcp http.Handler = page
	if a.Artifacts.On() {
		tcp = s.artifactGate(page)
	}
	if a.Own != nil {
		tcp = a.Own.gate(tcp)
	}
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), localAdminCtxKey{}, true)))
	})
	return &AdminAPI{s: s, tcp: tcp, local: local}
}

// ownName tells if host, from the header of a request, is a name of this portal. A web site
// can give its own name the address of the portal (DNS rebinding). For the browser, its page
// and the portal are then one origin, and only the name shows the difference. Without
// --admin-open this page gets nothing: it has no cookie of the portal.
func ownName(host, pageURL string) bool {
	name := func(hostport string) string {
		h, _, err := net.SplitHostPort(hostport)
		if err != nil {
			h = strings.Trim(hostport, "[]")
		}
		return strings.ToLower(strings.TrimSuffix(h, "."))
	}
	h := name(host)
	if h == "localhost" || net.ParseIP(h) != nil {
		return true
	}
	u, err := url.Parse(pageURL)
	return err == nil && h != "" && h == name(u.Host)
}

func same(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (s *adminAPI) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.useSession(w, r) {
			adminFail(w, http.StatusUnauthorized, "Sign in first.")
			return
		}
		h(w, r)
	}
}
