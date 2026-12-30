package broker

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

const (
	// pairAlphabet has 32 unambiguous symbols (no 0/O, 1/I/L). 6 symbols are a
	// short display name, not a secret: the new device holds a 256-bit secret.
	pairAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	pairCodeLen  = 6
	pairLife     = 5 * time.Minute
	// pairMaxWaiting caps unauthenticated pending sign-in requests.
	pairMaxWaiting = 20
	// pairMaxDecided caps decided requests waiting to be picked up by poll.
	pairMaxDecided = 40
	// pairMaxFails in pairFailWindow locks 6-character code checks for 1 minute.
	pairMaxFails   = 10
	pairFailWindow = time.Minute
)

const (
	pairWaiting   = "waiting"
	pairPermitted = "permitted"
	pairRefused   = "refused"
	pairExpired   = "expired"
	pairSignedIn  = "signed_in"
)

// PairCodes tracks pending 6-character device sign-in requests and the wrong-code
// rate limit.
type PairCodes struct {
	Now func() time.Time // nil: time.Now

	mu    sync.Mutex
	reqs  []*pairRequest
	fails []time.Time
}

type pairRequest struct {
	code      string            // normalized 6 chars
	secretSum [sha256.Size]byte // SHA-256 of the new device's 256-bit secret
	browser   string
	address   string // display-only origin from the request, never used for QR
	state     string
	from      string
	expires   time.Time
	decidedAt time.Time
}

// PairView describes a pending request to the owner before permitting or refusing.
type PairView struct {
	Code    string `json:"code"`
	Browser string `json:"browser"`
	Address string `json:"address"`
}

func (p *PairCodes) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func formatPairCode(norm string) string {
	if len(norm) == pairCodeLen {
		return norm[:3] + " " + norm[3:]
	}
	return norm
}

func normalizePairCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if r == ' ' || r == '-' || r == '\t' {
			continue
		}
		if !strings.ContainsRune(pairAlphabet, r) {
			return ""
		}
		b.WriteRune(r)
	}
	if b.Len() != pairCodeLen {
		return ""
	}
	return b.String()
}

// prune drops expired requests. p.mu is held.
func (p *PairCodes) prune(now time.Time) {
	p.reqs = slices.DeleteFunc(p.reqs, func(r *pairRequest) bool {
		if r.state == pairWaiting {
			return !now.Before(r.expires)
		}
		// Keep a decided request briefly so the polling browser observes it.
		end := r.expires
		if d := r.decidedAt.Add(2 * time.Minute); d.Before(end) {
			end = d
		}
		return !now.Before(end)
	})
}

func (p *PairCodes) lockedLocked(now time.Time) bool {
	cut := now.Add(-pairFailWindow)
	kept := p.fails[:0]
	for _, t := range p.fails {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	p.fails = kept
	return len(p.fails) >= pairMaxFails
}

// Locked tells if 6-character code checks are temporarily blocked.
func (p *PairCodes) Locked() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lockedLocked(p.now())
}

// RecordFail notes one wrong 6-character code attempt.
func (p *PairCodes) RecordFail() {
	p.mu.Lock()
	p.fails = append(p.fails, p.now())
	p.mu.Unlock()
}

// Request starts a new pending sign-in request. ok is false when pairMaxWaiting
// devices are already waiting.
func (p *PairCodes) Request(browser, address string) (code, secret string, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.prune(now)
	waiting := 0
	for _, r := range p.reqs {
		if r.state == pairWaiting {
			waiting++
		}
	}
	if waiting >= pairMaxWaiting {
		return "", "", false
	}
	// Generate a unique 6-char code among active requests.
	var norm string
	for range 16 {
		var buf [pairCodeLen]byte
		_, _ = rand.Read(buf[:])
		var sb strings.Builder
		for _, v := range buf {
			sb.WriteByte(pairAlphabet[v&31])
		}
		cand := sb.String()
		if !slices.ContainsFunc(p.reqs, func(r *pairRequest) bool { return r.code == cand }) {
			norm = cand
			break
		}
	}
	if norm == "" {
		return "", "", false
	}
	sec := make([]byte, 32)
	_, _ = rand.Read(sec)
	secret = base64.RawURLEncoding.EncodeToString(sec)
	p.reqs = append(p.reqs, &pairRequest{
		code:      norm,
		secretSum: sha256.Sum256([]byte(secret)),
		browser:   safetext.Line(browser, 80),
		address:   safetext.Line(address, 200),
		state:     pairWaiting,
		expires:   now.Add(pairLife),
	})
	return formatPairCode(norm), secret, true
}

// Poll checks the status of a pending request using the new device's secret.
// A permitted or refused request is consumed on read.
func (p *PairCodes) Poll(secret string) (state, from string) {
	if secret == "" {
		return pairExpired, ""
	}
	sum := sha256.Sum256([]byte(secret))
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.prune(now)
	for i, r := range p.reqs {
		if subtle.ConstantTimeCompare(sum[:], r.secretSum[:]) == 1 {
			switch r.state {
			case pairWaiting:
				return pairWaiting, ""
			case pairPermitted:
				from = r.from
				p.reqs = slices.Delete(p.reqs, i, i+1)
				return pairSignedIn, from
			case pairRefused:
				p.reqs = slices.Delete(p.reqs, i, i+1)
				return pairRefused, ""
			}
		}
	}
	return pairExpired, ""
}

// Check looks up a waiting request by its 6-character code without changing it.
func (p *PairCodes) Check(raw string) (PairView, bool) {
	norm := normalizePairCode(raw)
	if norm == "" {
		return PairView{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(p.now())
	for _, r := range p.reqs {
		if r.state == pairWaiting && r.code == norm {
			return PairView{Code: formatPairCode(r.code), Browser: r.browser, Address: r.address}, true
		}
	}
	return PairView{}, false
}

// Decide permits or refuses a waiting request by its 6-character code.
func (p *PairCodes) Decide(raw string, permit bool, from string) (PairView, bool) {
	norm := normalizePairCode(raw)
	if norm == "" {
		return PairView{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.prune(now)
	for _, r := range p.reqs {
		if r.state == pairWaiting && r.code == norm {
			if permit {
				r.state = pairPermitted
				r.from = from
			} else {
				r.state = pairRefused
			}
			r.decidedAt = now
			p.capDecided()
			return PairView{Code: formatPairCode(r.code), Browser: r.browser, Address: r.address}, true
		}
	}
	return PairView{}, false
}

// capDecided bounds memory if decided requests are never polled. p.mu is held.
func (p *PairCodes) capDecided() {
	decided := 0
	for _, r := range p.reqs {
		if r.state != pairWaiting {
			decided++
		}
	}
	for decided > pairMaxDecided {
		oldest := -1
		for i, r := range p.reqs {
			if r.state != pairWaiting && (oldest < 0 || r.decidedAt.Before(p.reqs[oldest].decidedAt)) {
				oldest = i
			}
		}
		if oldest < 0 {
			break
		}
		p.reqs = slices.Delete(p.reqs, oldest, oldest+1)
		decided--
	}
}

func (s *adminAPI) pairRoutes(mux *http.ServeMux) {
	pairs := &PairCodes{Now: s.now}
	s.pairs = pairs

	const (
		errNoCode  = "There is no device with this code. Look at its page again: a code is good for 5 minutes."
		errTooMany = "Too many devices wait for a sign-in. Try again in 5 minutes."
		errLocked  = "Too many incorrect codes. Wait 1 minute, then try again."
	)

	mux.HandleFunc("POST /api/sign-in/request", func(w http.ResponseWriter, r *http.Request) {
		if s.open {
			adminFail(w, http.StatusConflict, "This portal needs no sign-in.")
			return
		}
		code, secret, ok := pairs.Request(browserName(r.UserAgent()), requestOrigin(r))
		if !ok {
			w.Header().Set("Retry-After", "300")
			adminFail(w, http.StatusTooManyRequests, errTooMany)
			return
		}
		adminReply(w, http.StatusOK, map[string]any{
			"code":       code,
			"secret":     secret,
			"expires_in": int(pairLife / time.Second),
		})
	})

	mux.HandleFunc("POST /api/sign-in/poll", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Secret string `json:"secret"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return
		}
		state, from := pairs.Poll(in.Secret)
		if state == pairSignedIn {
			s.issueSession(w, r, "code", from)
		}
		adminReply(w, http.StatusOK, map[string]string{"state": state})
	})

	refuseLocked := func(w http.ResponseWriter) bool {
		if !pairs.Locked() {
			return false
		}
		w.Header().Set("Retry-After", "60")
		adminFail(w, http.StatusTooManyRequests, errLocked)
		return true
	}

	mux.HandleFunc("POST /api/sign-in/requests/check", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if refuseLocked(w) {
			return
		}
		var in struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil {
			pairs.RecordFail()
			adminFail(w, http.StatusNotFound, errNoCode)
			return
		}
		v, ok := pairs.Check(in.Code)
		if !ok {
			pairs.RecordFail()
			adminFail(w, http.StatusNotFound, errNoCode)
			return
		}
		adminReply(w, http.StatusOK, v)
	}))

	mux.HandleFunc("POST /api/sign-in/requests/permit", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if refuseLocked(w) {
			return
		}
		var in struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil {
			pairs.RecordFail()
			adminFail(w, http.StatusNotFound, errNoCode)
			return
		}
		v, ok := pairs.Decide(in.Code, true, fromOf(r))
		if !ok {
			pairs.RecordFail()
			adminFail(w, http.StatusNotFound, errNoCode)
			return
		}
		log.Printf("broker page: permitted %s with a 6-character code", v.Browser)
		adminReply(w, http.StatusOK, v)
	}))

	mux.HandleFunc("POST /api/sign-in/requests/refuse", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if refuseLocked(w) {
			return
		}
		var in struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil {
			pairs.RecordFail()
			adminFail(w, http.StatusNotFound, errNoCode)
			return
		}
		v, ok := pairs.Decide(in.Code, false, fromOf(r))
		if !ok {
			pairs.RecordFail()
			adminFail(w, http.StatusNotFound, errNoCode)
			return
		}
		log.Printf("broker page: refused %s with a 6-character code", v.Browser)
		w.WriteHeader(http.StatusNoContent)
	}))
}
