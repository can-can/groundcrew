package multica

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The part of the Multica settings for the container multica-agent: its
// supervisor reads the settings of the daemon here and reports the state of
// the daemon (sandbox/cmd/multica-supervisor).

// daemonSettings is the answer of GET /v1/multica/daemon.
type daemonSettings struct {
	Generation int64  `json:"generation"`
	Source     string `json:"source"`
	On         bool   `json:"on"`
	URL        string `json:"url"`
	AppURL     string `json:"app_url"`
	Token      string `json:"token"`
	// Memory tells the supervisor to keep the token out of the disk. SealKey is for a
	// token that the person gave the daemon by hand.
	Memory  bool   `json:"memory,omitempty"`
	SealKey string `json:"seal_key,omitempty"`
}

// DaemonReport is the last report about the daemon. It is also the body
// of POST /v1/multica/daemon, with no time.
type DaemonReport struct {
	State    string    `json:"state"` // waiting, starting, running or failed
	DaemonID string    `json:"daemon_id"`
	Error    string    `json:"error"`
	At       time.Time `json:"at"` // when the report came
	// LastError is the error of the last failure. It stays while the
	// supervisor starts the daemon again, until the daemon runs.
	LastError string `json:"-"`
	// Since is the start of this phase: the daemon waits for settings, starts, or runs.
	// A failure and the next tries are one phase with the start.
	Since time.Time `json:"-"`
}

var daemonStates = []string{"waiting", "starting", "running", "failed"}

// maxDaemonText is the most characters of one text of a report.
const maxDaemonText = 300

// tokenRe finds each token of Multica, also a short part of one.
var tokenRe = regexp.MustCompile(`\b` + wire.MulticaTokenKinds + `_[A-Za-z0-9]+`)

// daemonNow gives the settings for the daemon, and a channel that is closed
// at the next change. The error is the fault of the saved settings.
func (s *Settings) daemonNow() (daemonSettings, <-chan struct{}, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, on := s.current()
	v := daemonSettings{Generation: s.generation, Source: c.Source, On: on, URL: c.BaseURL, AppURL: c.AppURL, Token: c.DaemonToken}
	if s.Box.On() {
		v.Memory, v.SealKey = true, s.Box.Key("multica-daemon")
	}
	return v, s.changed, s.fault
}

// Sealed encrypts the saved tokens and tells the daemon container that the tokens must
// not be on a disk any more.
func (s *Settings) Sealed() error {
	s.saving.Lock()
	defer s.saving.Unlock()
	if err := s.Store.CloseAll(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	s.generation++
	close(s.changed)
	s.changed = make(chan struct{})
	return nil
}

// daemonWait gives the settings for the daemon when their generation is not
// have. If it is, it waits for a change until its time limit or the end of ctx.
func (s *Settings) daemonWait(ctx context.Context, have int64) (daemonSettings, error) {
	limit := s.daemonLimit
	if limit == 0 {
		limit = daemonWaitLimit
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		v, changed, err := s.daemonNow()
		if err != nil || v.Generation != have {
			return v, err
		}
		select {
		case <-changed:
		case <-s.Stopping:
			return v, nil
		case <-ctx.Done():
			return v, nil
		}
	}
}

// setReport keeps a report about the daemon. It gives false for a state that
// is not known.
func (s *Settings) setReport(r DaemonReport) bool {
	if !slices.Contains(daemonStates, r.State) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, _ := s.current()
	hide := func(text string) string {
		if c.DaemonToken != "" {
			text = strings.ReplaceAll(text, c.DaemonToken, "[REDACTED]")
		}
		return tokenRe.ReplaceAllString(text, "[REDACTED]")
	}
	// The other rules of safetext.Secrets are not for the ID: 32 hexadecimal
	// characters are a good daemon ID.
	r.DaemonID = firstRunes(hide(r.DaemonID), maxDaemonText)
	r.Error = firstRunes(safetext.Secrets(hide(r.Error)), maxDaemonText)
	r.At = time.Now().UTC()
	switch {
	case r.State == "failed":
		r.LastError = r.Error
	case r.State == "starting" && s.report != nil:
		r.LastError = s.report.LastError
	}
	r.Since = s.clock()
	if s.report != nil && daemonPhase(s.report.State) == daemonPhase(r.State) {
		r.Since = s.report.Since
	}
	s.report = &r
	return true
}

// daemonPhase gives one value for the states "starting" and "failed": the
// supervisor goes from one to the other until the daemon runs.
func daemonPhase(state string) string {
	if state == "failed" {
		return "starting"
	}
	return state
}

// DaemonReport gives the last report about the Multica daemon. ok is false
// when there is none since the start of the adapter, or since the last change
// of the settings that the daemon uses.
func (s *Settings) DaemonReport() (r DaemonReport, ok bool) {
	if s == nil {
		return DaemonReport{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.report == nil {
		return DaemonReport{}, false
	}
	return *s.report, true
}

func firstRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// DaemonRoutes adds the API of the container multica-agent.
func (s *Settings) DaemonRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /v1/multica/daemon", auth(func(w http.ResponseWriter, r *http.Request) {
		have, err := strconv.ParseInt(r.URL.Query().Get("generation"), 10, 64)
		if err != nil {
			http.Error(w, "bad generation", http.StatusBadRequest)
			return
		}
		v, err := s.daemonWait(r.Context(), have)
		if err != nil {
			// The supervisor keeps its settings and its daemon, and asks again.
			http.Error(w, "the saved Multica settings cannot be used now", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(v)
	}))
	mux.HandleFunc("POST /v1/multica/daemon", auth(func(w http.ResponseWriter, r *http.Request) {
		var in DaemonReport
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in) != nil || !s.setReport(in) {
			http.Error(w, "bad report", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}
