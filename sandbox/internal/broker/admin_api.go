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
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// adminCookie starts the name of the session cookie (cookieName). Alone it is the
	// name of the versions before 0.1.
	adminCookie  = "broker_session"
	adminSession = 30 * 24 * time.Hour
	minAdminKey  = 24
)

// ReadAdminKey reads the owner key of the broker page.
func ReadAdminKey(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	k := strings.TrimSpace(string(b))
	if len(k) < minAdminKey {
		return "", fmt.Errorf("the key in %s is shorter than %d characters", path, minAdminKey)
	}
	return k, nil
}

type adminAPI struct {
	a   *Admin
	key string
	now func() time.Time

	mu    sync.Mutex
	fails []time.Time   // the refused sign-ins of the last signInWindow
	own   *PageSessions // the sessions when a is nil
}

// After signInMaxFails refused sign-ins in signInWindow, the page refuses each
// sign-in until the oldest of them is out of the window. This makes a search
// for the key too slow.
const (
	signInMaxFails = 10
	signInWindow   = time.Minute
)

// signInLocked tells if the page refuses sign-ins now.
func (s *adminAPI) signInLocked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cut := s.now().Add(-signInWindow)
	kept := s.fails[:0]
	for _, t := range s.fails {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	s.fails = kept
	return len(s.fails) >= signInMaxFails
}

func (s *adminAPI) signInFailed() {
	s.mu.Lock()
	s.fails = append(s.fails, s.now())
	s.mu.Unlock()
}

// refuseLocked refuses a sign-in while the page is locked.
func (s *adminAPI) refuseLocked(w http.ResponseWriter) bool {
	if !s.signInLocked() {
		return false
	}
	w.Header().Set("Retry-After", "60")
	adminFail(w, http.StatusTooManyRequests, "Too many incorrect keys. Wait 1 minute, then try again.")
	return true
}

func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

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
			s.a.Sessions.Key, s.a.Sessions.Now = s.key, s.now
		})
		return s.a.Sessions
	}
	if s.own == nil {
		s.own = &PageSessions{Key: s.key, Now: s.now}
	}
	return s.own
}

// signedIn tells if the request is from the owner: it has the owner key as a
// bearer (the commands on the host), or the cookie of a session. Each browser
// has a session of its own, and the owner can end it. A cookie of a broker
// before the sessions is not good: that browser signs in one more time.
func (s *adminAPI) signedIn(r *http.Request) bool {
	if s.key == "" {
		return true // --admin-open: the page has no owner key
	}
	if b := bearer(r); b != "" {
		return same(b, s.key)
	}
	return s.sessions().Use(s.cookieOf(r))
}

// cookieName gives the name of the session cookie. A browser has the same cookies for
// all ports of a computer, so the name has the port of this installation.
func (s *adminAPI) cookieName() string {
	if s.a != nil {
		if u, err := url.Parse(s.a.PageURL); err == nil && u.Port() != "" {
			return adminCookie + "_" + u.Port()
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
		SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"})
}

// startSession makes a session for the browser of the request and gives it
// the cookie of the session.
func (s *adminAPI) startSession(w http.ResponseWriter, r *http.Request) {
	token := s.sessions().New(browserName(r.UserAgent()), adminSession)
	s.setCookie(w, r, s.cookieName(), token, int(adminSession/time.Second))
	w.WriteHeader(http.StatusNoContent)
}

func adminReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func adminFail(w http.ResponseWriter, status int, msg string) {
	adminReply(w, status, map[string]string{"error": msg})
}

// AdminHandler serves the broker page. Only a person with key can use it.
// An empty key turns the key check off: every request is signed in.
func AdminHandler(a *Admin, key string) http.Handler {
	s := &adminAPI{a: a, key: key, now: time.Now}
	mux := http.NewServeMux()
	files := a.Portal
	if files == nil {
		files = builtPortal()
	}
	portalRoutes(mux, files, a.Commands.Open())
	mux.HandleFunc("POST /api/sign-in", func(w http.ResponseWriter, r *http.Request) {
		if s.refuseLocked(w) {
			return
		}
		var in struct {
			Key string `json:"key"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil || !same(strings.TrimSpace(in.Key), s.key) {
			s.signInFailed()
			log.Printf("broker page: sign-in refused")
			time.Sleep(500 * time.Millisecond)
			adminFail(w, http.StatusUnauthorized, "This key is not correct.")
			return
		}
		s.startSession(w, r)
	})
	s.linkRoutes(mux)
	mux.HandleFunc("POST /api/sign-out", func(w http.ResponseWriter, r *http.Request) {
		if s.key != "" {
			s.sessions().End(s.cookieOf(r))
		}
		s.dropCookie(w, r)
		w.WriteHeader(http.StatusNoContent)
	})
	s.sessionRoutes(mux)
	a.keyRoutes(mux, s.auth)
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
	mux.HandleFunc("GET /api/state", s.auth(func(w http.ResponseWriter, _ *http.Request) {
		adminReply(w, http.StatusOK, a.State())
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
		if s.key == "" && !ownName(r.Host, a.PageURL) {
			http.Error(w, "The portal has no owner key, so it answers only to its own names: localhost, an IP address, and the name in GC_PAGE_URL.", http.StatusMisdirectedRequest)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; font-src 'self'; img-src data:; media-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		// Also: another site cannot send this header without a CORS answer,
		// which the broker never gives.
		post := r.Method == http.MethodPost || r.Method == http.MethodDelete
		if post && r.Header.Get("X-Broker-Page") == "" || origin.Check(r) != nil {
			adminFail(w, http.StatusForbidden, "The request is not from the broker page.")
			return
		}
		mux.ServeHTTP(w, r)
	})
	if a.Artifacts.On() {
		return s.artifactGate(page)
	}
	return page
}

// ownName tells if host, from the header of a request, is a name of this portal. A web site
// can give its own name the address of the portal (DNS rebinding). For the browser, its page
// and the portal are then one origin, and only the name shows the difference. With an owner
// key this page gets nothing: it has no cookie of the portal.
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

func (s *adminAPI) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.signedIn(r) {
			adminFail(w, http.StatusUnauthorized, "Sign in first.")
			return
		}
		h(w, r)
	}
}
