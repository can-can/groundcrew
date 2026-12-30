package broker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

const (
	programList = "https://github.com/can-can/groundcrew/releases/download/programs/programs.txt"
	releaseList = "https://ez2.dev/groundcrew/release.env"

	defaultCheckInterval = 24 * time.Hour
	defaultMinCheckGap   = 30 * time.Second
)

var defaultRetryDelays = []time.Duration{
	time.Minute,
	5 * time.Minute,
	15 * time.Minute,
	time.Hour,
	6 * time.Hour,
	24 * time.Hour,
}

var pinPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)+(-[0-9]+)?$`)
var digestPattern = regexp.MustCompile(`^([a-f0-9]{64}|[a-f0-9]{128})$`)

type offer struct {
	Version string `json:"version"`
	Note    string `json:"note,omitempty"`
	Fixed   string `json:"fixed,omitempty"`
	Pending string `json:"pending,omitempty"`
	Wait    string `json:"wait,omitempty"`
}
type programStatus struct {
	Version  string `json:"version"`
	State    string `json:"state,omitempty"`
	Check    string `json:"check,omitempty"`
	Returned string `json:"returned,omitempty"`
	Pending  string `json:"pending,omitempty"`
}
type upgradeState struct {
	Programs     map[string]programStatus `json:"programs"`
	Offers       map[string]offer         `json:"offers"`
	Checked      time.Time                `json:"checked,omitzero"`
	Error        string                   `json:"error,omitempty"`
	Automatic    bool                     `json:"automatic"`
	AfterRelease bool                     `json:"after_release,omitempty"`
	LastAuto     time.Time                `json:"last_auto,omitzero"`
	LastChange   time.Time                `json:"last_change,omitzero"`
	BySelf       bool                     `json:"by_self,omitempty"`
}
type upgradeView struct {
	upgradeState
	Can      bool   `json:"can"`
	Command  string `json:"command"`
	Busy     string `json:"busy,omitempty"`
	Checking bool   `json:"checking,omitempty"`
	Failure  string `json:"failure,omitempty"`
	Log      string `json:"log,omitempty"`
}

func validPin(s string) bool { return len(s) <= 40 && pinPattern.MatchString(s) }
func higherPin(a, b string) bool {
	if !validPin(a) || !validPin(b) {
		return false
	}
	parts := func(v string) []string { return strings.Split(strings.ReplaceAll(v, "-", "."), ".") }
	x, y := parts(a), parts(b)
	for i := 0; i < max(len(x), len(y)); i++ {
		var l, r uint64
		var err error
		if i < len(x) {
			l, err = strconv.ParseUint(x[i], 10, 64)
			if err != nil {
				return false
			}
		}
		if i < len(y) {
			r, err = strconv.ParseUint(y[i], 10, 64)
			if err != nil {
				return false
			}
		}
		if l != r {
			return l > r
		}
	}
	return false
}

func parsePins(body, arch string) (map[string]offer, string) {
	lines := strings.Split(body, "\n")
	if lines[0] != "groundcrew-programs 1" {
		return nil, "Unknown program list format."
	}
	out := map[string]offer{}
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) < 3 || !slices.Contains(checkPrograms, f[1]) || f[2] != arch {
			continue
		}
		p := f[1]
		switch f[0] {
		case "program":
			if len(f) != 6 || !validPin(f[3]) || !digestPattern.MatchString(f[5]) || out[p].Version != "" {
				return nil, "Invalid program entry for " + p + "."
			}
			if n, e := strconv.ParseUint(f[4], 10, 34); e != nil || n == 0 {
				return nil, "Invalid download size for " + p + "."
			}
			out[p] = offer{Version: f[3], Pending: out[p].Pending, Wait: out[p].Wait}
		case "pending":
			if len(f) >= 5 && validPin(f[3]) {
				v := out[p]
				v.Pending = f[3]
				v.Wait = safetext.Cut(f[4], 10)
				out[p] = v
			}
		case "note":
			v := out[p]
			if len(f) >= 6 && v.Version == f[3] {
				v.Note = safetext.Line(strings.Join(f[5:], " "), 160)
				if validPin(f[4]) {
					v.Fixed = f[4]
				}
				out[p] = v
			}
		}
	}
	return out, ""
}

type fetchKind int

const (
	fetchNetwork fetchKind = iota
	fetchNotFound
	fetchHTTP
	fetchInvalid
)

type fetchError struct {
	kind   fetchKind
	status int
	err    error
}

func (e *fetchError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	if e.status != 0 {
		return fmt.Sprintf("HTTP %d", e.status)
	}
	return "cannot read update file"
}

func (e *fetchError) Unwrap() error { return e.err }

func fetchErrorKind(err error) (fetchKind, int, bool) {
	var fe *fetchError
	if errors.As(err, &fe) {
		return fe.kind, fe.status, true
	}
	return fetchNetwork, 0, false
}

// Fetch only public static files. No query, cookie, identity or version headers.
func readPublic(ctx context.Context, client *http.Client, address string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "")
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &fetchError{kind: fetchNetwork, err: err}
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return "", &fetchError{kind: fetchNotFound, status: res.StatusCode}
	}
	if res.StatusCode != http.StatusOK {
		return "", &fetchError{kind: fetchHTTP, status: res.StatusCode}
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 131073))
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &fetchError{kind: fetchNetwork, err: err}
	}
	if len(b) > 131072 {
		return "", &fetchError{kind: fetchInvalid}
	}
	return string(b), nil
}

func parseRelease(body string) (offer, bool) {
	var gc offer
	for _, line := range strings.Split(body, "\n") {
		k, v, _ := strings.Cut(line, "=")
		switch k {
		case "GC_VERSION":
			gc.Version = strings.TrimSpace(v)
		case "GC_NOTE":
			gc.Note = safetext.Line(v, 160)
		case "GC_FIXED":
			gc.Fixed = strings.TrimSpace(v)
		}
	}
	return gc, validPin(gc.Version)
}

func formatUpdateError(catErr error, parseErr string, relErr error) string {
	if catErr == nil && parseErr == "" && relErr == nil {
		return ""
	}
	catKind, catStatus, catOK := fetchErrorKind(catErr)
	relKind, relStatus, relOK := fetchErrorKind(relErr)
	if catOK && relOK {
		if catKind == fetchNetwork && relKind == fetchNetwork {
			return "Groundcrew cannot look for updates. Check the internet connection."
		}
		if catKind == fetchNotFound && relKind == fetchNotFound {
			return "The update lists were not found (HTTP 404)."
		}
	}
	var parts []string
	if catErr != nil {
		switch catKind {
		case fetchNotFound:
			parts = append(parts, "The program list was not found on GitHub (HTTP 404).")
		case fetchHTTP:
			parts = append(parts, fmt.Sprintf("GitHub returned HTTP %d for the program list.", catStatus))
		case fetchInvalid:
			parts = append(parts, "The program list from GitHub is too large.")
		default:
			parts = append(parts, "Groundcrew cannot reach GitHub to look for updates. Check the internet connection.")
		}
	} else if parseErr != "" {
		parts = append(parts, parseErr)
	}
	if relErr != nil {
		switch relKind {
		case fetchNotFound:
			parts = append(parts, "The Groundcrew release list was not found (HTTP 404).")
		case fetchHTTP:
			parts = append(parts, fmt.Sprintf("The release server returned HTTP %d for the Groundcrew release list.", relStatus))
		case fetchInvalid:
			parts = append(parts, "The Groundcrew release list is too large.")
		default:
			parts = append(parts, "Groundcrew cannot reach the release server. Check the internet connection.")
		}
	}
	return strings.Join(parts, " ")
}

func (h *Helper) nextCheckDelay() time.Duration {
	h.mu.Lock()
	fails := h.checkFails
	interval := orTime(h.checkInterval, defaultCheckInterval)
	delays := h.retryDelays
	h.mu.Unlock()
	if fails <= 0 {
		return interval
	}
	if len(delays) == 0 {
		delays = defaultRetryDelays
	}
	return delays[min(fails-1, len(delays)-1)]
}

// CheckUpdates runs one immediate check for available updates (POST /api/updates/check).
// Concurrent calls share the same in-flight check, and repeated clicks within
// minCheckGap reuse the recent result without sending extra requests.
func (h *Helper) CheckUpdates(ctx context.Context) error {
	_, err := h.runOneCheck(ctx, true)
	return err
}

// CloseUpdates marks the broker as stopping so no in-flight or later update
// check writes helper.json.updates.
func (h *Helper) CloseUpdates() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.updatesClosed = true
}

func (h *Helper) runOneCheck(ctx context.Context, manual bool) (bool, error) {
	h.mu.Lock()
	h.load()
	if h.updatesClosed {
		h.mu.Unlock()
		if manual {
			return false, errBusy("The broker is stopping.")
		}
		return false, nil
	}
	if ctx.Err() != nil {
		h.mu.Unlock()
		return false, ctx.Err()
	}
	if h.checking {
		done := h.checkDone
		h.mu.Unlock()
		select {
		case <-done:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	if manual {
		gap := orTime(h.minCheckGap, defaultMinCheckGap)
		now := h.now()
		if !h.lastManualCheck.IsZero() && now.Sub(h.lastManualCheck) < gap {
			h.mu.Unlock()
			return false, nil
		}
		if h.upgrades.Error == "" && !h.lastCheck.IsZero() && now.Sub(h.lastCheck) < gap {
			h.mu.Unlock()
			return false, nil
		}
	}
	h.checking = true
	done := make(chan struct{})
	h.checkDone = done
	progURL := cmp.Or(h.programListURL, programList)
	relURL := cmp.Or(h.releaseListURL, releaseList)
	client := h.httpClient
	fetchCtx := ctx
	if manual && h.Ctx != nil {
		fetchCtx = h.Ctx
	}
	h.mu.Unlock()

	finish := func() {
		var (
			catalog, release string
			catErr, relErr   error
			wg               sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			catalog, catErr = readPublic(fetchCtx, client, progURL)
		}()
		go func() {
			defer wg.Done()
			release, relErr = readPublic(fetchCtx, client, relURL)
		}()
		wg.Wait()

		var (
			progOffers map[string]offer
			parseErr   string
		)
		if catErr == nil {
			progOffers, parseErr = parsePins(catalog, runtime.GOARCH)
		}
		var (
			gc    offer
			hasGC bool
		)
		if relErr == nil {
			gc, hasGC = parseRelease(release)
		}
		msg := formatUpdateError(catErr, parseErr, relErr)

		h.mu.Lock()
		defer func() {
			h.checking = false
			close(done)
			h.mu.Unlock()
		}()
		if fetchCtx.Err() != nil || h.updatesClosed {
			return
		}
		u := &h.upgrades
		if u.Offers == nil {
			u.Offers = map[string]offer{}
		}
		if catErr == nil && parseErr == "" {
			next := maps.Clone(progOffers)
			if next == nil {
				next = map[string]offer{}
			}
			if prevGC, ok := u.Offers["groundcrew"]; ok {
				next["groundcrew"] = prevGC
			}
			u.Offers = next
		}
		if relErr == nil {
			if hasGC {
				u.Offers["groundcrew"] = gc
			} else {
				delete(u.Offers, "groundcrew")
			}
		}
		u.Error = msg
		now := h.now()
		if msg == "" {
			u.Checked = now.UTC()
			h.checkFails = 0
		} else {
			h.checkFails++
		}
		h.lastCheck = now
		if manual {
			h.lastManualCheck = now
		}
		h.saveUpdates()
		if manual && h.checkWake != nil {
			select {
			case h.checkWake <- struct{}{}:
			default:
			}
		}
	}

	if manual {
		go finish()
		select {
		case <-done:
			return true, nil
		case <-ctx.Done():
			return true, ctx.Err()
		}
	}
	finish()
	return true, nil
}

func (h *Helper) RunUpdates(ctx context.Context) {
	h.mu.Lock()
	if h.checkWake == nil {
		h.checkWake = make(chan struct{}, 1)
	}
	wake := h.checkWake
	h.mu.Unlock()

	_, _ = h.runOneCheck(ctx, false)
	for {
		if ctx.Err() != nil {
			return
		}
		timer := time.NewTimer(h.nextCheckDelay())
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
			_, _ = h.runOneCheck(ctx, false)
		}
	}
}

func (h *Helper) loadUpdates() {
	u := &h.upgrades
	if h.File != "" {
		if b, e := os.ReadFile(h.File + ".updates"); e == nil {
			if json.Unmarshal(b, u) != nil {
				*u = upgradeState{}
			}
		}
	}
	if u.Programs == nil {
		u.Programs = map[string]programStatus{}
	}
}
func (h *Helper) saveUpdates() {
	if h.File == "" {
		return
	}
	b, err := json.Marshal(h.upgrades)
	if err == nil {
		err = filestore.Write(h.File+".updates", b)
	}
	if err != nil {
		log.Printf("save program updates: %v", err)
	}
}
func (h *Helper) available() (gc bool, programs int) {
	for p, v := range h.upgrades.Offers {
		if v.Version == "" {
			continue
		}
		if p == "groundcrew" {
			gc = higherPin(v.Version, h.A.Version)
			continue
		}
		s := h.upgrades.Programs[p]
		if higherPin(v.Version, s.Version) && v.Version != s.Returned {
			programs++
		}
	}
	return
}
func (h *Helper) viewUpdates() *upgradeView {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.load()
	v := &upgradeView{upgradeState: h.upgrades, Can: !h.A.Commands.Repository && h.here(), Command: h.A.Commands.Update(), Checking: h.checking}
	v.Programs = maps.Clone(v.Programs)
	v.Offers = maps.Clone(v.Offers)
	for p, o := range v.Offers {
		cur := v.Programs[p].Version
		if p == "groundcrew" {
			cur = h.A.Version
		}
		if higherPin(o.Pending, cur) && !higherPin(o.Version, cur) {
			v.Offers[p] = offer{Version: o.Pending, Wait: o.Wait}
			continue
		}
		o.Wait = ""
		v.Offers[p] = o
		if validPin(cur) && !higherPin(o.Version, cur) {
			delete(v.Offers, p)
			continue
		}
		if !higherPin(o.Fixed, cur) {
			o.Fixed = ""
			v.Offers[p] = o
		}
	}
	if h.active() {
		v.Busy = h.job.Text
		if v.Busy == "" {
			v.Busy = "Waiting for the setup helper"
		}
	}
	if h.job.Action != "" && h.job.Action != helperAdd && h.job.Action != helperRemove && h.job.Action != helperNetwork && !h.active() && h.job.State != "" {
		v.Failure = h.job.Text
		v.Log = h.job.Output
		if h.job.State != stepFailed {
			v.Failure = helperStopped
		}
	}
	return v
}

func (h *Helper) queueUpdate(action, p string) error {
	old := h.job
	if err := h.set(HelperNote{HelperJob: HelperJob{action, p}, State: helperAsked}); err != nil {
		h.job = old
		return err
	}
	close(h.news)
	h.news = make(chan struct{})
	return nil
}
func (h *Helper) requestUpdate(action, p string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.load()
	if h.A.Commands.Repository || !h.here() {
		return errBusy("Use " + h.A.Commands.Update() + " on the Docker host.")
	}
	if h.active() {
		return errBusy("The setup helper is busy.")
	}
	gc, n := h.available()
	u := &h.upgrades
	switch action {
	case "automatic", "manual":
		u.Automatic = action == "automatic"
		h.saveUpdates()
		return nil
	case "all":
		if gc {
			action = "update"
		} else {
			action = "programs"
		}
	case "programs":
	case "retry":
		if !slices.Contains(checkPrograms, p) || u.Programs[p].Returned == "" {
			return errBadInput("No returned program.")
		}
	default:
		return errBadInput("Unknown update action.")
	}
	if action == "programs" && n == 0 {
		return errBusy("No new program is ready.")
	}
	if action != "retry" {
		p = ""
	}
	if err := h.queueUpdate(action, p); err != nil {
		return err
	}
	u.AfterRelease = action == "update" && n > 0
	u.BySelf = false
	h.saveUpdates()
	return nil
}

// Called under the helper lock on a poll. A successful first task wins over
// failures of other tasks. Only the owner can queue a release or a retry.
func (h *Helper) scheduleUpdate() {
	if h.A == nil || h.A.Commands.Repository || h.active() {
		return
	}
	u := &h.upgrades
	for p, s := range u.Programs {
		if s.Pending != "" && slices.Contains(checkPrograms, p) && (s.Pending == "works" || s.Pending == "return") {
			if h.queueUpdate(s.Pending, p) == nil {
				s.Pending = ""
				u.Programs[p] = s
				h.saveUpdates()
			}
			return
		}
	}
	_, n := h.available()
	if u.Automatic && n > 0 && h.now().Sub(u.LastAuto) >= 24*time.Hour && u.Error == "" {
		if h.queueUpdate("programs", "") == nil {
			u.LastAuto = h.now().UTC()
			u.BySelf = true
			h.saveUpdates()
		}
	}
}

func (h *Helper) inventory(text string) {
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || !slices.Contains(checkPrograms, f[0]) || !validPin(f[1]) {
			continue
		}
		s := h.upgrades.Programs[f[0]]
		s.Version = f[1]
		h.upgrades.Programs[f[0]] = s
	}
}
func (h *Helper) completed(n HelperNote) error {
	u := &h.upgrades
	prev := u.Programs[n.Platform]
	h.inventory(n.Text)
	if n.Action == "return" {
		s := u.Programs[n.Platform]
		s.Returned = prev.Version
		s.State = "Returned"
		s.Check = ""
		u.Programs[n.Platform] = s
	}
	if n.Action == "programs" || n.Action == "retry" {
		for _, line := range strings.Split(n.Output, "\n") {
			f := strings.Fields(line)
			if len(f) != 2 || !slices.Contains(checkPrograms, f[0]) {
				continue
			}
			s := u.Programs[f[0]]
			s.Check = f[1]
			if s.Check == "unsigned" || s.Check == "signed" || s.Check == "local" {
				s.State = "New"
				s.Returned = ""
				s.Pending = ""
			}
			u.Programs[f[0]] = s
		}
		u.LastChange = h.now().UTC()
	}
	follow := n.Action == "update" && u.AfterRelease
	u.AfterRelease = false
	h.saveUpdates()
	if follow {
		return h.queueUpdate("programs", "")
	}
	return h.set(HelperNote{})
}
