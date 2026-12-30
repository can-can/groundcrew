package broker

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/skip2/go-qrcode"
)

const (
	linkLife   = 30 * time.Minute
	qrLinkLife = 5 * time.Minute
	linkMax    = 10 // codes that are not used
)

// LinkCodes are the codes of the one-time links to the portal. A code signs a
// browser in one time.
type LinkCodes struct {
	Now func() time.Time // nil: time.Now

	mu    sync.Mutex
	codes []linkCode // the codes that are not used, the oldest first
}

type linkCode struct {
	sum    [sha256.Size]byte // the code itself is not kept
	end    time.Time
	method string
	from   string
}

func (l *LinkCodes) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// New makes a 30-minute link code. With more than linkMax codes, the oldest goes.
func (l *LinkCodes) New() string {
	return l.NewWith(linkLife, "link", "")
}

// NewWith makes a one-time code with life and metadata.
func (l *LinkCodes) NewWith(life time.Duration, method, from string) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // it never gives an error
	code := base64.RawURLEncoding.EncodeToString(b)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.codes = append(l.codes, linkCode{
		sum:    sha256.Sum256([]byte(code)),
		end:    l.now().Add(life),
		method: method,
		from:   from,
	})
	if len(l.codes) > linkMax {
		l.codes = slices.Delete(l.codes, 0, len(l.codes)-linkMax)
	}
	return code
}

// Use tells if code is good. A good code is good one time only.
func (l *LinkCodes) Use(code string) bool {
	_, _, ok := l.UseMeta(code)
	return ok
}

// UseMeta validates code one time and returns its sign-in method and origin approver.
func (l *LinkCodes) UseMeta(code string) (method, from string, ok bool) {
	sum := sha256.Sum256([]byte(code))
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, c := range l.codes {
		if subtle.ConstantTimeCompare(sum[:], c.sum[:]) == 1 {
			l.codes = slices.Delete(l.codes, i, i+1)
			if !l.now().Before(c.end) {
				return "", "", false
			}
			return c.method, c.from, true
		}
	}
	return "", "", false
}

// linkReply is the answer of POST /api/link.
type linkReply struct {
	URL       string `json:"url"`
	Address   string `json:"address,omitempty"`
	QR        string `json:"qr,omitempty"`
	QRText    string `json:"qr_text,omitempty"`
	ExpiresIn int    `json:"expires_in,omitempty"`
}

// linkRoutes adds the routes of the one-time link: the owner asks for a link or
// QR code, and a browser signs in with the code of it.
func (s *adminAPI) linkRoutes(mux *http.ServeMux) {
	links := &LinkCodes{Now: s.now}
	s.links = links
	mux.HandleFunc("POST /api/link", s.auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TTL    string `json:"ttl"`     // "5m" or "30m"
			Method string `json:"method"`  // "scan" or "link"
			QR     bool   `json:"qr"`      // browser QR code (PNG data URL)
			QROnly bool   `json:"qr_only"` // terminal QR code for a phone
		}
		if r.Body != nil {
			err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in)
			if err != nil && !errors.Is(err, io.EOF) {
				adminFail(w, http.StatusBadRequest, "bad request body")
				return
			}
		}
		from := fromOf(r)
		if in.QROnly {
			qrBase := s.qrBaseURL(r)
			if qrBase == "" {
				adminReply(w, http.StatusOK, linkReply{})
				return
			}
			life := linkLife
			if in.TTL == "5m" {
				life = qrLinkLife
			}
			fullURL := qrBase + "/"
			if !s.open {
				fullURL += "#link=" + links.NewWith(life, cmp.Or(in.Method, "scan"), from)
			}
			q, err := qrcode.New(fullURL, qrcode.Medium)
			if err != nil {
				adminFail(w, http.StatusInternalServerError, "could not make a QR code")
				return
			}
			reply := linkReply{
				URL:       fullURL,
				Address:   qrBase,
				QRText:    q.ToSmallString(false),
				ExpiresIn: int(life / time.Second),
			}
			if in.QR {
				if png, err := q.PNG(256); err == nil {
					reply.QR = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
				}
			}
			adminReply(w, http.StatusOK, reply)
			return
		}
		if in.QR {
			qrBase := s.qrBaseURL(r)
			if qrBase == "" {
				adminFail(w, http.StatusConflict, "This portal opens only on this computer.")
				return
			}
			life := qrLinkLife
			if in.TTL == "30m" {
				life = linkLife
			}
			fullURL := qrBase + "/"
			if !s.open {
				fullURL += "#link=" + links.NewWith(life, cmp.Or(in.Method, "scan"), from)
			}
			png, err := qrcode.Encode(fullURL, qrcode.Medium, 256)
			if err != nil {
				adminFail(w, http.StatusInternalServerError, "could not make a QR code")
				return
			}
			adminReply(w, http.StatusOK, linkReply{
				URL:       fullURL,
				Address:   qrBase,
				QR:        "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
				ExpiresIn: int(life / time.Second),
			})
			return
		}
		base := ""
		if !isLocalAdmin(r) {
			base = requestOrigin(r)
		}
		if base == "" && s.a != nil {
			base = strings.TrimRight(s.a.PageURL, "/")
		}
		life := linkLife
		if in.TTL == "5m" {
			life = qrLinkLife
		}
		fullURL := base + "/"
		if !s.open {
			fullURL += "#link=" + links.NewWith(life, cmp.Or(in.Method, "link"), from)
		}
		adminReply(w, http.StatusOK, map[string]string{"url": fullURL})
	}))
	// Nobody can find a code of 256 bits with tries, so this route has no lock. A web site
	// can open the portal with wrong codes: with a lock, it could keep the owner out.
	mux.HandleFunc("POST /api/sign-in/link", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Code string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil {
			log.Printf("broker page: link sign-in refused")
			time.Sleep(s.failDelay)
			adminFail(w, http.StatusUnauthorized, "This link was used, or it is too old.")
			return
		}
		method, from, ok := links.UseMeta(in.Code)
		if !ok {
			log.Printf("broker page: link sign-in refused")
			time.Sleep(s.failDelay)
			adminFail(w, http.StatusUnauthorized, "This link was used, or it is too old.")
			return
		}
		s.startSessionWith(w, r, cmp.Or(method, "link"), from)
	})
}
