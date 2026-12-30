package broker

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

const (
	// sessionMax is the number of browsers that can be signed in. One more
	// sign-in ends the session with the oldest last use.
	sessionMax = 20
	// sessionSaveEvery is how often the last use of a session goes to the file.
	sessionSaveEvery = 10 * time.Minute
	// cookieRefreshEvery is how often a browser gets a refreshed session cookie.
	cookieRefreshEvery = 24 * time.Hour
)

// PageSessions are the sessions of the portal: one for each browser that is
// signed in. The broker keeps only the SHA-256 of the token of a session, so
// the file has no value that signs a browser in. The owner sees the list and
// can end one session, or all.
type PageSessions struct {
	File string // "": the sessions are only in the memory of the broker
	Now  func() time.Time

	mu     sync.Mutex
	loaded bool
	st     sessionsState
}

type pageSession struct {
	ID       string    `json:"id"`  // the name of the session in the API (not a secret)
	Sum      string    `json:"sum"` // SHA-256 of the token, hex
	Browser  string    `json:"browser"`
	Method   string    `json:"method,omitempty"`  // scan, code, link, passkey
	From     string    `json:"from,omitempty"`    // the browser, passkey or terminal that permitted it
	Address  string    `json:"address,omitempty"` // origin where the browser signed in
	SignedIn time.Time `json:"signed_in"`
	LastUse  time.Time `json:"last_use"`
	Ends     time.Time `json:"ends"`
	CookieAt time.Time `json:"cookie_at,omitzero"` // last time a refreshed cookie was sent
	saved    time.Time // the last use that the file has
}

type sessionsState struct {
	// KeySum is kept unchanged if it came from an older version, so a rollback
	// to that version keeps existing sessions signed in.
	KeySum   string        `json:"key_sum,omitempty"`
	Sessions []pageSession `json:"sessions"`
}

// SessionView is one session in the list of the portal.
type SessionView struct {
	ID       string    `json:"id"`
	Browser  string    `json:"browser"`
	Method   string    `json:"method,omitempty"`
	From     string    `json:"from,omitempty"`
	Address  string    `json:"address,omitempty"`
	SignedIn time.Time `json:"signed_in"`
	LastUse  time.Time `json:"last_use"`
	Current  bool      `json:"current"` // the session of the request
}

func (p *PageSessions) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func tokenSum(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// load reads the file one time, and removes the sessions that ended. p.mu is
// held.
func (p *PageSessions) load() {
	if !p.loaded {
		p.loaded = true
		if p.File != "" {
			b, err := os.ReadFile(p.File)
			switch {
			case err == nil:
				if err := json.Unmarshal(b, &p.st); err != nil {
					p.st = sessionsState{}
					setAside(p.File, err, log.Printf)
				}
			case !errors.Is(err, os.ErrNotExist):
				log.Printf("broker page: the sessions cannot be read, so each browser signs in again: %v", err)
			}
		}
		for i := range p.st.Sessions {
			p.st.Sessions[i].saved = p.st.Sessions[i].LastUse
		}
	}
	now := p.now()
	p.st.Sessions = slices.DeleteFunc(p.st.Sessions, func(s pageSession) bool { return !now.Before(s.Ends) })
}

// save writes the file. p.mu is held.
func (p *PageSessions) save() {
	if p.File == "" {
		return
	}
	if p.st.Sessions == nil {
		p.st.Sessions = []pageSession{}
	}
	b, err := json.Marshal(p.st)
	if err == nil {
		err = filestore.Write(p.File, b)
	}
	if err != nil {
		log.Printf("broker page: the sessions were not saved, so a new start of the broker signs each browser out: %v", err)
		return
	}
	for i := range p.st.Sessions {
		p.st.Sessions[i].saved = p.st.Sessions[i].LastUse
	}
}

// New makes a session for a browser and gives its token. The token is in no
// file and in no log.
func (p *PageSessions) New(browser string, life time.Duration) string {
	return p.NewWith(browser, "", "", "", life)
}

// NewWith makes a session with the sign-in method, approver and origin.
func (p *PageSessions) NewWith(browser, method, from, address string, life time.Duration) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // it never gives an error
	token := base64.RawURLEncoding.EncodeToString(b)
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	now := p.now().UTC()
	p.st.Sessions = append(p.st.Sessions, pageSession{
		ID: hex.EncodeToString(id), Sum: tokenSum(token),
		Browser: safetext.Line(browser, 80), Method: safetext.Line(method, 32),
		From: safetext.Line(from, 80), Address: safetext.Line(address, 200),
		SignedIn: now, LastUse: now, Ends: now.Add(life), CookieAt: now,
	})
	for len(p.st.Sessions) > sessionMax {
		oldest := 0
		for i, s := range p.st.Sessions {
			if s.LastUse.Before(p.st.Sessions[oldest].LastUse) {
				oldest = i
			}
		}
		p.st.Sessions = slices.Delete(p.st.Sessions, oldest, oldest+1)
	}
	p.save()
	return token
}

// find gives the index of the session of token, or -1. p.mu is held.
func (p *PageSessions) find(token string) int {
	if token == "" {
		return -1
	}
	sum := tokenSum(token)
	return slices.IndexFunc(p.st.Sessions, func(s pageSession) bool {
		return subtle.ConstantTimeCompare([]byte(s.Sum), []byte(sum)) == 1
	})
}

// Use tells if token is the token of a session, and records the use.
func (p *PageSessions) Use(token string) bool {
	ok, _ := p.UseRefresh(token, adminSession)
	return ok
}

// UseRefresh checks token, extends its end time by life from now, and tells if
// the browser should get a refreshed session cookie (at most once per day).
func (p *PageSessions) UseRefresh(token string, life time.Duration) (ok, refreshCookie bool) {
	if p == nil {
		return false, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	i := p.find(token)
	if i < 0 {
		return false, false
	}
	now := p.now().UTC()
	s := &p.st.Sessions[i]
	s.LastUse = now
	s.Ends = now.Add(life)
	if s.CookieAt.IsZero() || now.Sub(s.CookieAt) >= cookieRefreshEvery {
		s.CookieAt = now
		refreshCookie = true
		p.save()
	} else if s.LastUse.Sub(s.saved) >= sessionSaveEvery {
		p.save()
	}
	return true, refreshCookie
}

// NoteAddress records the verified non-loopback origin of an authenticated
// session when it had none yet (for example a session kept across an update).
func (p *PageSessions) NoteAddress(token, address string) {
	if p == nil || token == "" || address == "" || isLoopbackOrigin(address) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	i := p.find(token)
	if i < 0 {
		return
	}
	if p.st.Sessions[i].Address == "" {
		p.st.Sessions[i].Address = safetext.Line(address, 200)
		p.save()
	}
}

// KnownOrigin gives the most recently used non-loopback origin from active
// sessions, preferring https over http.
func (p *PageSessions) KnownOrigin() string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	var bestHTTPS, bestHTTP pageSession
	for _, s := range p.st.Sessions {
		if s.Address == "" || isLoopbackOrigin(s.Address) {
			continue
		}
		if strings.HasPrefix(s.Address, "https://") {
			if bestHTTPS.Address == "" || s.LastUse.After(bestHTTPS.LastUse) {
				bestHTTPS = s
			}
		} else if bestHTTP.Address == "" || s.LastUse.After(bestHTTP.LastUse) {
			bestHTTP = s
		}
	}
	if bestHTTPS.Address != "" {
		return bestHTTPS.Address
	}
	return bestHTTP.Address
}

// End ends the session of token (a browser signs out).
func (p *PageSessions) End(token string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	if i := p.find(token); i >= 0 {
		p.st.Sessions = slices.Delete(p.st.Sessions, i, i+1)
		p.save()
	}
}

// EndID ends the session with the ID id. It tells if there was one.
func (p *PageSessions) EndID(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	i := slices.IndexFunc(p.st.Sessions, func(s pageSession) bool { return s.ID == id })
	if i < 0 {
		return false
	}
	p.st.Sessions = slices.Delete(p.st.Sessions, i, i+1)
	p.save()
	return true
}

// EndAll ends all sessions. It gives their number.
func (p *PageSessions) EndAll() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	n := len(p.st.Sessions)
	p.st.Sessions = nil
	p.save()
	return n
}

// List gives the sessions, the newest last use first. current is the token of
// the request ("": none).
func (p *PageSessions) List(current string) []SessionView {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	cur := p.find(current)
	out := make([]SessionView, 0, len(p.st.Sessions))
	for i, s := range p.st.Sessions {
		out = append(out, SessionView{
			ID: s.ID, Browser: s.Browser, Method: s.Method, From: s.From, Address: s.Address,
			SignedIn: s.SignedIn, LastUse: s.LastUse, Current: i == cur,
		})
	}
	slices.SortStableFunc(out, func(a, b SessionView) int {
		if a.Current != b.Current {
			if a.Current {
				return -1
			}
			return 1
		}
		return b.LastUse.Compare(a.LastUse)
	})
	return out
}

// browserName gives a name for the browser of a request from its User-Agent:
// one of a small list of words. The header is text that the caller wrote, so
// no part of it goes to the portal.
func browserName(ua string) string {
	has := func(s string) bool { return strings.Contains(ua, s) }
	browser := ""
	switch {
	case has("Edg/") || has("EdgA/") || has("EdgiOS/"):
		browser = "Edge"
	case has("OPR/"):
		browser = "Opera"
	case has("Firefox/") || has("FxiOS/"):
		browser = "Firefox"
	case has("Chrome/") || has("CriOS/") || has("Chromium/"):
		browser = "Chrome"
	case has("Safari/") && has("Version/"):
		browser = "Safari"
	case has("curl/"):
		browser = "curl"
	}
	system := ""
	switch {
	case has("iPhone"):
		system = "iPhone"
	case has("iPad"):
		system = "iPad"
	case has("Android"):
		system = "Android"
	case has("Mac OS X") || has("Macintosh"):
		system = "macOS"
	case has("Windows"):
		system = "Windows"
	case has("CrOS"):
		system = "ChromeOS"
	case has("Linux") || has("X11"):
		system = "Linux"
	}
	switch {
	case browser != "" && system != "":
		return browser + " on " + system
	case browser != "":
		return browser
	case system != "":
		return "A browser on " + system
	}
	return "A browser"
}

// sessionRoutes adds the routes of the list "Browsers that are signed in".
func (s *adminAPI) sessionRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/sessions", s.auth(func(w http.ResponseWriter, r *http.Request) {
		rpID, _, eligible := passkeyOrigin(r)
		out := struct {
			// Open: the portal has --admin-open, so it has no sessions or passkeys.
			Open            bool          `json:"open"`
			Sessions        []SessionView `json:"sessions"`
			Passkeys        []PasskeyView `json:"passkeys"`
			PasskeyEligible bool          `json:"passkey_eligible"`
			PasskeyRPID     string        `json:"passkey_rpid,omitempty"`
			Network         NetworkView   `json:"network"`
		}{
			Open:            s.open,
			Sessions:        []SessionView{},
			Passkeys:        []PasskeyView{},
			PasskeyEligible: eligible,
			PasskeyRPID:     rpID,
			Network:         s.networkView(r),
		}
		if !s.open {
			out.Sessions = s.sessions().List(s.cookieOf(r))
			out.Passkeys = s.passkeys().List()
		}
		adminReply(w, http.StatusOK, out)
	}))
	mux.HandleFunc("POST /api/sessions/{id}/sign-out", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if s.open || !s.sessions().EndID(r.PathValue("id")) {
			adminFail(w, http.StatusNotFound, "This browser is not in the list. It signed out already, or its session ended.")
			return
		}
		log.Printf("broker page: the owner signed a browser out")
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /api/sessions/sign-out-all", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if !s.open {
			n := s.sessions().EndAll()
			pk := s.passkeys().RemoveAll()
			log.Printf("broker page: the owner signed all browsers out (%d session(s), %d passkey(s))", n, pk)
			s.dropCookie(w, r)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}
