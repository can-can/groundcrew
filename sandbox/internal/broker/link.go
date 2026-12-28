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
	"sync"
	"time"
)

const (
	linkLife = 30 * time.Minute
	linkMax  = 5 // codes that are not used
)

// LinkCodes are the codes of the one-time links to the portal. A code signs a
// browser in one time, without the owner key.
type LinkCodes struct {
	Now func() time.Time // nil: time.Now

	mu    sync.Mutex
	codes []linkCode // the codes that are not used, the oldest first
}

type linkCode struct {
	sum [sha256.Size]byte // the code itself is not kept
	end time.Time
}

func (l *LinkCodes) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// New makes a code. With more than linkMax codes, the oldest goes.
func (l *LinkCodes) New() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // it never gives an error
	code := base64.RawURLEncoding.EncodeToString(b)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.codes = append(l.codes, linkCode{sum: sha256.Sum256([]byte(code)), end: l.now().Add(linkLife)})
	if len(l.codes) > linkMax {
		l.codes = slices.Delete(l.codes, 0, len(l.codes)-linkMax)
	}
	return code
}

// Use tells if code is good. A good code is good one time only.
func (l *LinkCodes) Use(code string) bool {
	sum := sha256.Sum256([]byte(code))
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, c := range l.codes {
		if subtle.ConstantTimeCompare(sum[:], c.sum[:]) == 1 {
			l.codes = slices.Delete(l.codes, i, i+1)
			return l.now().Before(c.end)
		}
	}
	return false
}

// linkRoutes adds the two routes of the one-time link: the owner asks for a
// link, and a browser signs in with the code of it.
func (s *adminAPI) linkRoutes(mux *http.ServeMux) {
	links := &LinkCodes{Now: s.now}
	mux.HandleFunc("POST /api/link", s.auth(func(w http.ResponseWriter, _ *http.Request) {
		url := s.a.PageURL + "/"
		if s.key != "" { // --admin-open: there is nothing to sign in to
			url += "#link=" + links.New()
		}
		adminReply(w, http.StatusOK, map[string]string{"url": url})
	}))
	// Nobody can find a code of 256 bits with tries, so this route has no lock. A web site
	// can open the portal with wrong codes: with a lock, it could keep the owner out.
	mux.HandleFunc("POST /api/sign-in/link", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil || !links.Use(in.Code) {
			log.Printf("broker page: link sign-in refused")
			time.Sleep(500 * time.Millisecond)
			adminFail(w, http.StatusUnauthorized, "This link was used, or it is more than 30 minutes old.")
			return
		}
		s.startSession(w, r)
	})
}
