package broker

import (
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
)

// A Linux machine with no TPM has its token only in memory. After a restart it asks
// for a new one, and a person permits that in the portal. The key that it shows was
// made at the join; it is on the disk of the machine and gives no access.

const (
	// askSeen is how long a question is open after the machine sent it the last time.
	askSeen = 20 * time.Second
	// askLife is how long the machine can get its token after the permission.
	askLife = 10 * time.Minute
	// askMax is the most open questions of one machine. More than one is not normal:
	// a copy of its disk asks too.
	askMax = 4
)

var askIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// MacAsk is a question of a machine that waits for the person.
type MacAsk struct {
	ID string `json:"id"`
	// Code is in the log of the machine too.
	Code  string    `json:"code"`
	Since time.Time `json:"since"`
}

type openAsk struct {
	MacAsk
	seen    time.Time
	allowed time.Time // the end of the permission (zero: there is none)
}

// macAsks has the questions, only in memory.
type macAsks struct {
	now func() time.Time // nil: time.Now

	mu    sync.Mutex
	open  map[string][]openAsk // by the name of the machine
	quiet time.Time            // no log line about a bad question before this time
}

func (a *macAsks) time() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// drop removes the questions that ended. a.mu is held.
func (a *macAsks) drop(name string) []openAsk {
	now := a.time()
	left := slices.DeleteFunc(a.open[name], func(q openAsk) bool {
		return now.After(q.seen.Add(askSeen)) && now.After(q.allowed)
	})
	if len(left) == 0 {
		delete(a.open, name)
		return nil
	}
	a.open[name] = left
	return left
}

// ask notes a question. allowed tells that the person permitted it, and full that the
// machine has too many questions.
func (a *macAsks) ask(name, id string) (allowed, full bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now, l := a.time(), a.drop(name)
	if i := slices.IndexFunc(l, func(q openAsk) bool { return q.ID == id }); i >= 0 {
		l[i].seen = now
		return now.Before(l[i].allowed), false
	}
	if len(l) >= askMax {
		return false, true
	}
	if a.open == nil {
		a.open = map[string][]openAsk{}
	}
	a.open[name] = append(l, openAsk{MacAsk: MacAsk{ID: id, Code: hostlink.AskCode(id), Since: now.UTC()}, seen: now})
	log.Printf("%s: it started again with no token, and asks for permission (code %s)", name, hostlink.AskCode(id))
	return false, false
}

// of gives the questions of a machine that wait for the person.
func (a *macAsks) of(name string) (out []MacAsk) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, q := range a.drop(name) {
		if q.allowed.IsZero() {
			out = append(out, q.MacAsk)
		}
	}
	return out
}

func (a *macAsks) allow(name, id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := a.drop(name)
	i := slices.IndexFunc(l, func(q openAsk) bool { return q.ID == id })
	if i < 0 {
		return false
	}
	l[i].allowed = a.time().Add(askLife)
	return true
}

func (a *macAsks) end(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.open, name)
}

// refused writes a log line, not more than one in joinFailWindow.
func (a *macAsks) refused(from string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if now := a.time(); !now.Before(a.quiet) {
		a.quiet = now.Add(joinFailWindow)
		log.Printf("host agents: a question for a new token was refused (%s): no machine has this name and key. The log has only the first one in %s", from, joinFailWindow)
	}
}

// Allow lets the machine name have a new token for its question id.
func (j *MacJoin) Allow(name, id string) error {
	if _, ok := j.Macs.Store.get(name); !ok {
		return errNoMac(name)
	}
	if !j.asks.allow(name, id) {
		return errBusy(name + " does not ask now. Look at the page again.")
	}
	log.Printf("%s: permitted in the portal (code %s)", name, hostlink.AskCode(id))
	return nil
}

// setAsk saves the hash of the key with which the Linux machine name can ask.
func (s *MacService) setAsk(name, hash string) error {
	_, err := s.Store.update(name, func(m *MacSettings) { m.AskSHA256 = hash })
	return err
}

// serveAsk answers a machine that has no token. It gives a new one after the
// permission. When the answer is lost, the machine asks again and gets a different one:
// the first host agent that connects makes its token the only one (MacService.Join).
func (j *MacJoin) serveAsk(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in hostlink.AskRequest
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) // a bad body has no good key
	m, _ := j.Macs.Store.get(in.Name)
	sum := hostlink.TokenHash(in.Key)
	want, err := hex.DecodeString(m.AskSHA256)
	if err != nil || subtle.ConstantTimeCompare(sum[:], want) != 1 || in.Key == "" || !askIDRe.MatchString(in.ID) {
		j.asks.refused(r.RemoteAddr)
		adminFail(w, http.StatusForbidden, "The broker does not know this machine. Make a new join command for it in the portal.")
		return
	}
	allowed, full := j.asks.ask(in.Name, in.ID)
	switch {
	case full:
		adminFail(w, http.StatusTooManyRequests, "Too many questions of this machine are open.")
	case !allowed:
		adminReply(w, http.StatusAccepted, hostlink.AskAnswer{})
	default:
		token, err := j.Macs.Join(in.Name)
		if err != nil {
			log.Printf("%s: no new token: %v", in.Name, err)
			adminFail(w, http.StatusInternalServerError, "The broker could not save the machine. Look at its log.")
			return
		}
		adminReply(w, http.StatusOK, hostlink.AskAnswer{Token: token})
	}
}
