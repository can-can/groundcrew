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
	"github.com/can-can/groundcrew/sandbox/internal/relverify"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

const (
	programList = "https://github.com/can-can/groundcrew/releases/download/programs/programs.txt"
	releaseList = relverify.DefaultReleasesAPI

	defaultCheckInterval = 24 * time.Hour
	defaultMinCheckGap   = 30 * time.Second
	autoWaitMax          = 24 * time.Hour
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
	Version     string `json:"version"`
	Note        string `json:"note,omitempty"`
	Fixed       string `json:"fixed,omitempty"`
	Pending     string `json:"pending,omitempty"`
	Wait        string `json:"wait,omitempty"`
	ManualBelow string `json:"manual_below,omitempty"`
	DecideNote  string `json:"decide_note,omitempty"`
	Unknown     bool   `json:"unknown,omitempty"`
}
type programStatus struct {
	Version  string `json:"version"`
	State    string `json:"state,omitempty"`
	Check    string `json:"check,omitempty"`
	Cause    string `json:"cause,omitempty"`
	Returned string `json:"returned,omitempty"`
	Pending  string `json:"pending,omitempty"`
}

// checkDownload is the check of a program that the setup helper could not download. Its
// Cause tells why, and the old version stays.
const checkDownload = "download-failed"

type upgradeState struct {
	Programs         map[string]programStatus `json:"programs"`
	Offers           map[string]offer         `json:"offers"`
	Checked          time.Time                `json:"checked,omitzero"`
	Error            string                   `json:"error,omitempty"`
	Automatic        bool                     `json:"automatic"`
	AfterRelease     bool                     `json:"after_release,omitempty"`
	LastAuto         time.Time                `json:"last_auto,omitzero"`
	LastChange       time.Time                `json:"last_change,omitzero"`
	BySelf           bool                     `json:"by_self,omitempty"`
	GCAutomatic      bool                     `json:"gc_automatic"`
	GCSeenVersion    string                   `json:"gc_seen_version,omitempty"`
	GCFirstSeen      time.Time                `json:"gc_first_seen,omitzero"`
	GCLastAuto       time.Time                `json:"gc_last_auto,omitzero"`
	GCLastChange     time.Time                `json:"gc_last_change,omitzero"`
	GCBySelf         bool                     `json:"gc_by_self,omitempty"`
	GCLastRuns       int                      `json:"gc_last_runs,omitempty"`
	GCLastNote       string                   `json:"gc_last_note,omitempty"`
	GCReturned       string                   `json:"gc_returned,omitempty"`
	GCReturnedReason string                   `json:"gc_returned_reason,omitempty"`
	GCReturnedLog    string                   `json:"gc_returned_log,omitempty"`
	GCRefused        string                   `json:"gc_refused,omitempty"`
	GCRefusedReason  string                   `json:"gc_refused_reason,omitempty"`
	GCRefusedLog     string                   `json:"gc_refused_log,omitempty"`
	// GCHeld is the version for which gc-verify said that Automatic must not install it.
	// GCHeldNote tells what a person must decide ("": the signed release is not newer).
	GCHeld     string `json:"gc_held,omitempty"`
	GCHeldNote string `json:"gc_held_note,omitempty"`
}
type upgradeView struct {
	upgradeState
	Can             bool      `json:"can"`
	Command         string    `json:"command"`
	Busy            string    `json:"busy,omitempty"`
	GCBusy          string    `json:"gc_busy,omitempty"`
	Checking        bool      `json:"checking,omitempty"`
	Failure         string    `json:"failure,omitempty"`
	Log             string    `json:"log,omitempty"`
	GCNeedsDecision bool      `json:"gc_needs_decision,omitempty"`
	GCPlannedAt     time.Time `json:"gc_planned_at,omitzero"`
	GCWaitingRuns   int       `json:"gc_waiting_runs,omitempty"`
	GCActiveRuns    int       `json:"gc_active_runs,omitempty"`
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
// GitHub's REST API requires a non-empty User-Agent; the fixed string "groundcrew"
// identifies no installation, version, project, or owner.
func readPublic(ctx context.Context, client *http.Client, address string) (string, error) {
	return readPublicLimit(ctx, client, address, 131072)
}

func readPublicLimit(ctx context.Context, client *http.Client, address string, limit int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "groundcrew")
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
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &fetchError{kind: fetchNetwork, err: err}
	}
	if int64(len(b)) > limit {
		return "", &fetchError{kind: fetchInvalid}
	}
	return string(b), nil
}

func parseRelease(body string) (offer, bool) {
	var gc offer
	for _, raw := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" {
			gc.Unknown = true
			continue
		}
		switch k {
		case "GC_VERSION":
			gc.Version = strings.TrimSpace(v)
		case "GC_SETUP_IMAGE":
			// Verified by gc-verify in the setup container.
		case "GC_NOTE":
			gc.Note = safetext.Line(v, 160)
		case "GC_FIXED":
			gc.Fixed = strings.TrimSpace(v)
		case "GC_MANUAL_BELOW":
			gc.ManualBelow = strings.TrimSpace(v)
		case "GC_DECIDE_NOTE":
			gc.DecideNote = safetext.Line(v, 160)
		default:
			gc.Unknown = true
		}
	}
	return gc, validPin(gc.Version)
}

type githubReleaseEntry struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
		URL                string `json:"url"`
	} `json:"assets"`
}

// readReleaseOffer reads either the GitHub Releases API JSON list (default in
// production) or a direct release.env URL (used in tests). When reading GitHub
// Releases and skipping intermediate releases, it also checks intermediate
// release.env files for GC_MANUAL_BELOW above currentVer.
func readReleaseOffer(ctx context.Context, client *http.Client, address, currentVer string) (offer, bool, error) {
	body, err := readPublicLimit(ctx, client, address, 2*1024*1024)
	if err != nil {
		return offer{}, false, err
	}
	trimmed := strings.TrimSpace(body)
	if !strings.HasPrefix(trimmed, "[") {
		gc, ok := parseRelease(body)
		return gc, ok, nil
	}
	var all []githubReleaseEntry
	if err := json.Unmarshal([]byte(trimmed), &all); err != nil {
		return offer{}, false, &fetchError{kind: fetchInvalid, err: err}
	}
	type candidate struct {
		ver    string
		envURL string
	}
	var list []candidate
	for _, r := range all {
		if r.Draft || r.Prerelease || !strings.HasPrefix(r.TagName, "v") {
			continue
		}
		ver := strings.TrimPrefix(r.TagName, "v")
		if !relverify.ValidSemver(ver) {
			continue
		}
		var envURL string
		for _, a := range r.Assets {
			if a.Name == "release.env" {
				envURL = cmp.Or(a.BrowserDownloadURL, a.URL)
				break
			}
		}
		if envURL != "" {
			list = append(list, candidate{ver: ver, envURL: envURL})
		}
	}
	if len(list) == 0 {
		return offer{}, false, nil
	}
	slices.SortFunc(list, func(a, b candidate) int {
		c, _ := relverify.CompareSemver(b.ver, a.ver)
		return c
	})
	envBody, err := readPublic(ctx, client, list[0].envURL)
	if err != nil {
		return offer{}, false, err
	}
	gc, ok := parseRelease(envBody)
	if !ok {
		return offer{}, false, nil
	}
	// Check skipped intermediate releases for GC_MANUAL_BELOW above currentVer.
	if validPin(currentVer) && higherPin(gc.Version, currentVer) {
		for _, mid := range list[1:] {
			if !higherPin(mid.ver, currentVer) {
				break
			}
			mBody, mErr := readPublic(ctx, client, mid.envURL)
			if mErr != nil {
				continue
			}
			mOffer, mOK := parseRelease(mBody)
			if !mOK || mOffer.ManualBelow == "" || !higherPin(mOffer.ManualBelow, currentVer) {
				continue
			}
			if gc.ManualBelow == "" || higherPin(mOffer.ManualBelow, gc.ManualBelow) {
				gc.ManualBelow = mOffer.ManualBelow
				if gc.DecideNote == "" {
					gc.DecideNote = mOffer.DecideNote
				}
			}
		}
	}
	return gc, true, nil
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
	if h.verifyRetry {
		fails = max(fails, h.verifyFails, 1)
	}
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

// wakeChecks lets RunUpdates calculate its wait again. h.mu is held.
func (h *Helper) wakeChecks() {
	if h.checkWake == nil {
		return
	}
	select {
	case h.checkWake <- struct{}{}:
	default:
	}
}

// verifyEnded is for an answer of the signature check that is not a temporary failure.
// h.mu is held.
func (h *Helper) verifyEnded() {
	if h.verifyRetry && h.checkFails == 0 {
		h.upgrades.Error = ""
	}
	h.verifyFails, h.verifyRetry = 0, false
}

// tryAgain lets Automatic start again with the present version, and with the shortest wait
// after a failure: a person asked for it, or there is a newer version. h.mu is held.
func (h *Helper) tryAgain() {
	h.verifyFails = 0
	h.upgrades.GCHeld, h.upgrades.GCHeldNote = "", ""
	if h.verifyRetry {
		h.wakeChecks()
	}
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
	curVer := ""
	if h.A != nil {
		curVer = h.A.Version
	}
	client := h.httpClient
	fetchCtx := ctx
	if manual && h.Ctx != nil {
		fetchCtx = h.Ctx
	}
	h.mu.Unlock()

	finish := func() {
		var (
			catalog        string
			gc             offer
			hasGC          bool
			catErr, relErr error
			wg             sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			catalog, catErr = readPublic(fetchCtx, client, progURL)
		}()
		go func() {
			defer wg.Done()
			gc, hasGC, relErr = readReleaseOffer(fetchCtx, client, relURL, curVer)
		}()
		wg.Wait()

		var (
			progOffers map[string]offer
			parseErr   string
		)
		if catErr == nil {
			progOffers, parseErr = parsePins(catalog, runtime.GOARCH)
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
		now := h.now()
		if relErr == nil {
			if hasGC {
				u.Offers["groundcrew"] = gc
				if u.GCSeenVersion != gc.Version {
					u.GCSeenVersion = gc.Version
					u.GCFirstSeen = now.UTC()
					h.tryAgain()
					if higherPin(gc.Version, u.GCRefused) {
						u.GCRefused, u.GCRefusedReason, u.GCRefusedLog = "", "", ""
					}
					if higherPin(gc.Version, u.GCReturned) {
						u.GCReturned, u.GCReturnedReason, u.GCReturnedLog = "", "", ""
					}
				}
			} else {
				delete(u.Offers, "groundcrew")
			}
		}
		u.Error = msg
		if msg == "" {
			u.Checked = now.UTC()
			h.checkFails = 0
			// The signature check can start again now. verifyFails stays: only the
			// signature check itself tells that its fault is gone.
			h.verifyRetry = false
		} else {
			h.checkFails++
		}
		h.lastCheck = now
		if manual {
			h.lastManualCheck = now
			h.tryAgain()
			h.wakeChecks()
		}
		h.saveUpdates()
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

func (h *Helper) gcNeedsDecision(o offer) bool {
	if o.Unknown {
		return true
	}
	cur := ""
	if h.A != nil {
		cur = h.A.Version
	}
	return o.ManualBelow != "" && validPin(cur) && higherPin(o.ManualBelow, cur)
}

func (h *Helper) gcRuns() UpdateRuns {
	if h.A == nil || h.A.Update == nil || h.A.Update.Runs == nil {
		return UpdateRuns{}
	}
	return h.A.Update.Runs()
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

func (h *Helper) gcAutoEligible(o offer) bool {
	if o.Version == "" || !higherPin(o.Version, h.A.Version) {
		return false
	}
	if h.gcNeedsDecision(o) {
		return false
	}
	u := &h.upgrades
	if o.Version == u.GCReturned || o.Version == u.GCRefused || o.Version == u.GCHeld {
		return false
	}
	return true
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
	runs := h.gcRuns()
	v.GCActiveRuns = runs.Active
	if gcOffer, ok := v.Offers["groundcrew"]; ok {
		v.GCNeedsDecision = h.gcNeedsDecision(gcOffer)
		if v.GCHeld == gcOffer.Version && v.GCHeldNote != "" {
			v.GCNeedsDecision = true
			gcOffer.DecideNote = cmp.Or(gcOffer.DecideNote, v.GCHeldNote)
			v.Offers["groundcrew"] = gcOffer
		}
		if v.GCAutomatic && h.gcAutoEligible(gcOffer) && v.Error == "" {
			if runs.Ending > 0 {
				v.GCWaitingRuns = runs.Ending
			}
			firstSeen := h.upgrades.GCFirstSeen
			if firstSeen.IsZero() {
				firstSeen = h.now().UTC()
			}
			v.GCPlannedAt = firstSeen.Add(autoWaitMax)
		}
	}
	// Clear stale returned/refused badges once the installation is on or above them.
	if v.GCReturned != "" && validPin(h.A.Version) && !higherPin(v.GCReturned, h.A.Version) {
		v.GCReturned, v.GCReturnedReason, v.GCReturnedLog = "", "", ""
	}
	if v.GCRefused != "" && validPin(h.A.Version) && !higherPin(v.GCRefused, h.A.Version) {
		v.GCRefused, v.GCRefusedReason, v.GCRefusedLog = "", "", ""
	}
	if h.active() {
		busy := h.job.Text
		if busy == "" {
			busy = "Waiting for the setup helper"
		}
		v.Busy = busy
		if h.job.Action == "update" || h.job.Action == "auto-update" {
			v.GCBusy = busy
		}
	}
	if h.job.Action != "" && h.job.Action != helperAdd && h.job.Action != helperRemove && h.job.Action != helperNetwork && h.job.Action != helperTunnel && !h.active() && h.job.State != "" {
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
	origAction := action
	switch action {
	case "automatic", "manual":
		u.Automatic = action == "automatic"
		h.saveUpdates()
		return nil
	case "gc-automatic", "gc-manual":
		u.GCAutomatic = action == "gc-automatic"
		if u.GCAutomatic {
			if gcOffer, ok := u.Offers["groundcrew"]; ok && higherPin(gcOffer.Version, h.A.Version) && u.GCFirstSeen.IsZero() {
				u.GCSeenVersion = gcOffer.Version
				u.GCFirstSeen = h.now().UTC()
			}
			h.tryAgain()
			close(h.news)
			h.news = make(chan struct{})
		}
		h.saveUpdates()
		return nil
	case "groundcrew":
		if !gc {
			return errBusy("No newer Groundcrew release is available.")
		}
		action = "update"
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
	u.AfterRelease = origAction == "all" && action == "update" && n > 0
	if action == "update" {
		h.tryAgain()
		u.GCBySelf = false
	} else {
		u.BySelf = false
	}
	h.saveUpdates()
	return nil
}

// Called under the helper lock on a poll. A successful first task wins over
// failures of other tasks. Automatic Groundcrew updates run only when
// GCAutomatic is enabled, no non-resumable runs are active, the store is
// unlocked, and either no runs are active or 24h passed since discovery.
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
	if u.GCAutomatic && u.Error == "" && (h.Locked == nil || !h.Locked()) {
		if gcOffer, ok := u.Offers["groundcrew"]; ok && h.gcAutoEligible(gcOffer) {
			if u.GCSeenVersion != gcOffer.Version || u.GCFirstSeen.IsZero() {
				u.GCSeenVersion = gcOffer.Version
				u.GCFirstSeen = h.now().UTC()
				h.saveUpdates()
			}
			runs := h.gcRuns()
			if runs.Ending == 0 && (runs.Active == 0 || h.now().Sub(u.GCFirstSeen) >= autoWaitMax) {
				if h.now().Sub(u.GCLastAuto) >= time.Minute {
					if h.queueUpdate("auto-update", "") == nil {
						u.GCLastAuto = h.now().UTC()
						u.GCBySelf = true
						h.saveUpdates()
					}
					return
				}
			}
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

func (h *Helper) gcFailed(n HelperNote) error {
	u := &h.upgrades
	offered := u.Offers["groundcrew"].Version
	text := safetext.Line(safetext.Addresses(safetext.Secrets(n.Text)), hostTextMax)
	out := helperLines(n.Output)

	if reason, ok := strings.CutPrefix(text, "TEMP:"); ok {
		// RunUpdates waits for the next daily check, so it must calculate its wait again.
		h.verifyFails++
		h.verifyRetry = true
		h.wakeChecks()
		u.Error = cmp.Or(strings.TrimSpace(reason), "Cannot verify the release signature right now.")
		u.AfterRelease = false
		h.saveUpdates()
		return h.set(HelperNote{})
	}
	h.verifyEnded()

	switch {
	case strings.HasPrefix(text, "REFUSED:"):
		reason := strings.TrimSpace(strings.TrimPrefix(text, "REFUSED:"))
		u.GCRefused = cmp.Or(offered, "unknown")
		u.GCRefusedReason = cmp.Or(reason, "No valid signature for release.env.")
		u.GCRefusedLog = out
		u.AfterRelease = false
		h.saveUpdates()
		return h.set(HelperNote{})
	case strings.HasPrefix(text, "DECIDE:"), strings.HasPrefix(text, "NOUPDATE:"):
		// The broker saw this version as one for Automatic. Without a record it would
		// ask gc-verify again each minute.
		u.GCHeld, u.GCHeldNote = offered, ""
		if reason, ok := strings.CutPrefix(text, "DECIDE:"); ok {
			reason = strings.TrimPrefix(strings.TrimSpace(reason), relverify.ErrNeedsHuman.Error()+": ")
			reason = cmp.Or(reason, "this release needs your decision.")
			u.GCHeldNote = strings.ToUpper(reason[:1]) + reason[1:]
		}
		u.AfterRelease = false
		h.saveUpdates()
		return h.set(HelperNote{})
	}

	// Returned / rolled-back Groundcrew release: record version so automatic
	// updates skip it until a newer version arrives or owner clicks Try again.
	ver := offered
	reason := text
	if h.A != nil && h.A.Update != nil {
		if note := h.A.Update.View().Note; note != nil && note.Result == "returned" {
			if note.Version != "" && validPin(note.Version) {
				ver = note.Version
			}
			if note.Reason != "" {
				reason = note.Reason
			}
		}
	}
	if ver != "" {
		u.GCReturned = ver
		u.GCReturnedReason = reason
		u.GCReturnedLog = out
	}
	u.AfterRelease = false
	h.saveUpdates()
	n.Text = text
	n.Output = out
	return h.set(n)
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
		s.Check, s.Cause = "", ""
		u.Programs[n.Platform] = s
	}
	if n.Action == "programs" || n.Action == "retry" {
		for _, line := range strings.Split(n.Output, "\n") {
			f := strings.Fields(line)
			if len(f) < 2 || !slices.Contains(checkPrograms, f[0]) || len(f) > 2 && f[1] != checkDownload {
				continue
			}
			s := u.Programs[f[0]]
			s.Check = f[1]
			s.Cause = safetext.Line(safetext.Addresses(safetext.Secrets(strings.Join(f[2:], " "))), hostTextMax)
			if s.Check == "unsigned" || s.Check == "signed" || s.Check == "local" {
				s.State = "New"
				s.Returned = ""
				s.Pending = ""
			}
			u.Programs[f[0]] = s
		}
		u.LastChange = h.now().UTC()
	}
	if n.Action == "update" || n.Action == "auto-update" {
		h.verifyEnded()
		h.tryAgain()
		u.GCLastChange = h.now().UTC()
		u.GCBySelf = n.Action == "auto-update"
		u.GCLastNote = u.Offers["groundcrew"].Note
		// The new version got the programs again, so an old failure says nothing now.
		for p, s := range u.Programs {
			if s.Check == checkDownload {
				s.Check, s.Cause = "", ""
				u.Programs[p] = s
			}
		}
		u.GCLastRuns = 0
		if h.A != nil && h.A.Update != nil {
			if note := h.A.Update.View().Note; note != nil && note.Result == "done" {
				u.GCLastRuns = note.Runs
			}
		}
		u.GCReturned, u.GCReturnedReason, u.GCReturnedLog = "", "", ""
		u.GCRefused, u.GCRefusedReason, u.GCRefusedLog = "", "", ""
	}
	follow := (n.Action == "update" || n.Action == "auto-update") && u.AfterRelease
	u.AfterRelease = false
	h.saveUpdates()
	if follow {
		return h.queueUpdate("programs", "")
	}
	return h.set(HelperNote{})
}
