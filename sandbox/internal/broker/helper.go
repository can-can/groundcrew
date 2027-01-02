package broker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

// The setup helper adds and removes the adapter of a task platform when the owner
// clicks (scripts/lib-helper.sh). It is a container with the Docker socket, which the
// broker does not have. It has no network and no port: it asks for its work with the
// commands helper-wait and helper-note of this program. A job is only an action and the
// name of a platform; the helper has its own list of both.

// The actions of the helper.
const (
	helperAdd     = "add"
	helperRemove  = "remove"
	helperNetwork = "network"
	helperTunnel  = "tunnel"
)

const (
	// helperWait is how long one question for work stays open.
	helperWait = 25 * time.Second
	// helperGone is the time with no question for work after which there is no helper.
	helperGone = 15 * time.Second
	// helperSilent is the time with no note after which a job has no end.
	helperSilent = time.Minute

	helperStopped = "The setup helper stopped before the end."
	// helperOutput bounds the last lines of a job that failed.
	helperOutput = 4096
)

// HelperJob is the work of the helper.
type HelperJob struct {
	Action   string `json:"action"` // add, remove
	Platform string `json:"platform"`
}

// HelperNote is what the helper tells about its job.
type HelperNote struct {
	HelperJob
	// State is running, done or failed. With waiting, the helper did not start the job,
	// and a later question for work gives it again.
	State string `json:"state"`
	// Text is the present step, or the cause of a fault. Output has the last lines
	// of a job that failed.
	Text   string `json:"text"`
	Output string `json:"output"`
	// Done and Total are the bytes of a download. 0: there is none.
	Done  int64 `json:"done"`
	Total int64 `json:"total"`
}

// AdapterWork is a job of the helper for the page.
type AdapterWork struct {
	Action string `json:"action"`
	State  string `json:"state"` // running, failed
	Text   string `json:"text"`
	Output string `json:"output,omitempty"`
	Done   int64  `json:"done,omitempty"`
	Total  int64  `json:"total,omitempty"`
}

// Helper gives the jobs to the setup helper. It keeps the last job in a file: the add of
// an adapter can start the broker again.
type Helper struct {
	File string // "" keeps no file
	A    *Admin
	Ctx  context.Context  // the end of the broker (nil: never)
	Now  func() time.Time // nil: time.Now

	upgrades       upgradeState
	trials         map[string]*trialCount
	Locked         func() bool     // nil: unlocked; true defers automatic updates (GC-8)
	waitTime       time.Duration   // 0: helperWait; for tests
	programListURL string          // "": programList; for tests
	releaseListURL string          // "": releaseList; for tests
	httpClient     *http.Client    // nil: 20s default client; for tests
	checkInterval  time.Duration   // 0: defaultCheckInterval; for tests
	retryDelays    []time.Duration // nil: defaultRetryDelays; for tests
	minCheckGap    time.Duration   // 0: defaultMinCheckGap; for tests

	mu              sync.Mutex
	loaded          bool
	started         time.Time     // when this broker read the file
	job             helperState   // zero: none
	waits           int           // the open questions for work
	seen            time.Time     // the last sign of the helper
	news            chan struct{} // closes when there is a new job
	updatesClosed   bool
	checking        bool
	checkDone       chan struct{}
	checkWake       chan struct{}
	lastCheck       time.Time
	lastManualCheck time.Time
	checkFails      int  // the failed reads of the lists, one after the other
	verifyFails     int  // the temporary failures of the signature check, one after the other
	verifyRetry     bool // the last signature check failed, and no list was read after it
}

// helperState is the state file. State is asked (no helper told about the job), running or
// failed.
type helperState struct {
	HelperNote
	At time.Time `json:"at,omitzero"` // the last change
}

const (
	helperAsked   = "asked"
	helperWaiting = "waiting" // only in a note
)

func (h *Helper) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// load reads the file once. h.mu is held.
func (h *Helper) load() {
	if h.loaded {
		return
	}
	h.loadUpdates()
	h.loaded, h.started, h.news = true, h.now(), make(chan struct{})
	if h.File == "" {
		return
	}
	b, err := os.ReadFile(h.File)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var st helperState
	if err == nil {
		err = json.Unmarshal(b, &st)
	}
	if err != nil {
		setAside(h.File, err, log.Printf)
		return
	}
	h.job = st
}

// set keeps the job. h.mu is held.
func (h *Helper) set(n HelperNote) error {
	h.job = helperState{HelperNote: n, At: h.now().UTC()}
	if h.File == "" {
		return nil
	}
	b, err := json.MarshalIndent(h.job, "", " ")
	if err != nil {
		return err
	}
	return filestore.Write(h.File, b)
}

// silent tells if the job has no end: nobody took it, or nobody tells about it. The time
// when the broker did not run does not count. h.mu is held.
func (h *Helper) silent() bool {
	last := h.job.At
	if h.started.After(last) {
		last = h.started
	}
	return h.now().Sub(last) > helperSilent
}

// active tells if a job waits or runs. h.mu is held.
func (h *Helper) active() bool {
	return (h.job.State == helperAsked || h.job.State == stepRunning) && !h.silent()
}

// Here tells if there is a helper: it asks for work now, it did so a moment ago, or it
// works.
func (h *Helper) Here() bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.load()
	return h.here()
}

func (h *Helper) here() bool {
	return h.waits > 0 || !h.seen.IsZero() && h.now().Sub(h.seen) < helperGone
}

// Work gives the job for a platform (nil: none).
func (h *Helper) Work(platform string) *AdapterWork {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	h.load()
	j, active := h.job, h.active()
	h.mu.Unlock()
	if j.Action != helperAdd && j.Action != helperRemove || j.Platform != platform || j.State == "" {
		return nil
	}
	w := &AdapterWork{Action: j.Action, State: stepRunning, Text: j.Text, Done: j.Done, Total: j.Total}
	switch {
	case active && j.State == helperAsked:
		w.Text = cmp.Or(j.Text, "Waiting for the setup helper")
	case active:
	case j.State != stepFailed:
		*w = AdapterWork{Action: j.Action, State: stepFailed, Text: helperStopped}
	default:
		// A person can do the same in a terminal after a fault.
		if installed, away, _ := h.adapter(platform); j.Action == helperAdd && installed && !away || j.Action == helperRemove && !installed {
			return nil
		}
		w.State, w.Output, w.Done, w.Total = stepFailed, j.Output, 0, 0
	}
	return w
}

// NetworkWork gives the network-toggle job of the helper (nil: none).
func (h *Helper) NetworkWork() *AdapterWork {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	h.load()
	j, active := h.job, h.active()
	h.mu.Unlock()
	if j.Action != helperNetwork || j.State == "" {
		return nil
	}
	w := &AdapterWork{Action: j.Platform, State: stepRunning, Text: j.Text, Done: j.Done, Total: j.Total}
	switch {
	case active && j.State == helperAsked:
		w.Text = cmp.Or(j.Text, "Waiting for the setup helper")
	case active:
	case j.State != stepFailed:
		*w = AdapterWork{Action: j.Platform, State: stepFailed, Text: helperStopped}
	default:
		if j.Platform == "open" && h.A.networkOpen() || j.Platform == "close" && !h.A.networkOpen() {
			return nil
		}
		w.State, w.Output, w.Done, w.Total = stepFailed, j.Output, 0, 0
	}
	return w
}

// AskNetwork asks the setup helper to open or close the portal on the home network.
func (h *Helper) AskNetwork(open bool) error {
	if h.A.isOneContainer() {
		return errBadInput("This container sets its ports in \"docker run\".")
	}
	target := "close"
	if open {
		target = "open"
	}
	h.mu.Lock()
	h.load()
	job, active, here := h.job, h.active(), h.here()
	h.mu.Unlock()
	switch {
	case active:
		return errBusy(h.busyText(job.HelperJob))
	case open && h.A.networkOpen():
		return errPartDone("Your home network can open the portal already.")
	case !open && !h.A.networkOpen():
		return errPartDone("This portal already opens only on this computer.")
	case !here:
		return errBusy("The setup helper does not answer. Use this command in a terminal: " + h.A.Commands.Network(open))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active() {
		return errBusy(h.busyText(h.job.HelperJob))
	}
	if err := h.set(HelperNote{HelperJob: HelperJob{Action: helperNetwork, Platform: target}, State: helperAsked}); err != nil {
		h.job = job
		return err
	}
	close(h.news)
	h.news = make(chan struct{})
	return nil
}

// AskTunnel asks the setup helper to start the two containers of the tunnel, or to remove
// them.
func (h *Helper) AskTunnel(open bool) error {
	if h == nil {
		return errBusy("The setup helper does not run.")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.load()
	if h.active() {
		return errBusy(h.busyText(h.job.HelperJob))
	}
	if !h.here() {
		return errBusy("The setup helper does not answer. Start it again with this command in a terminal: " + h.A.Commands.Install())
	}
	job := HelperJob{Action: helperTunnel, Platform: "close"}
	if open {
		job.Platform = "open"
	}
	old := h.job
	if err := h.set(HelperNote{HelperJob: job, State: helperAsked}); err != nil {
		h.job = old
		return err
	}
	close(h.news)
	h.news = make(chan struct{})
	return nil
}

// tunnelEnd tells if the job of the tunnel ended, and its fault.
func (h *Helper) tunnelEnd() (ended bool, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.load()
	switch {
	case h.job.Action != helperTunnel:
		return true, nil
	case h.active():
		return false, nil
	case h.job.State == stepFailed:
		return true, errBusy(cmp.Or(h.job.Text, helperStopped))
	}
	return true, errBusy(helperStopped)
}

// adapter gives the state of the adapter of a platform. ok is false when no adapter of
// a folder has this name.
func (h *Helper) adapter(platform string) (installed, away, ok bool) {
	pl, _ := h.A.Platforms.get(platform)
	r, ok := pl.(*remotePlatform)
	if !ok {
		return false, false, false
	}
	_, away = r.Away()
	return r.a.added(platform), away, true
}

// Ask gives the helper a job. The error says why it cannot start.
func (h *Helper) Ask(action, platform string) error {
	if action != helperAdd && action != helperRemove {
		return errBadInput("The action must be add or remove.")
	}
	installed, away, ok := h.adapter(platform)
	if !ok {
		return errNone
	}
	pl, _ := h.A.Platforms.get(platform)
	name := "the adapter of " + pl.Title()
	h.mu.Lock()
	h.load()
	job, active, here := h.job, h.active(), h.here()
	h.mu.Unlock()
	command := h.A.Commands.PlatformAdd(platform)
	if action == helperRemove {
		command = h.A.Commands.PlatformRemove(platform)
	}
	switch {
	case active:
		return errBusy(h.busyText(job.HelperJob))
	case action == helperAdd && installed && !away:
		return errPartDone("T" + name[1:] + " is installed.")
	case action == helperRemove && !installed:
		return errBusy("T" + name[1:] + " is not installed.")
	case !here:
		return errBusy("The setup helper does not answer. Use this command in a terminal: " + command)
	}
	if text := h.runsText(HelperJob{Action: action, Platform: platform}); text != "" {
		return errBusy(text)
	}
	if action == helperAdd && h.A.Onboarding != nil {
		if err := h.A.Onboarding.SetPart(platform, choiceYes); err != nil {
			return err
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.active() { // a second click came at the same time
		return errBusy(h.busyText(h.job.HelperJob))
	}
	if err := h.set(HelperNote{HelperJob: HelperJob{Action: action, Platform: platform}, State: helperAsked}); err != nil {
		h.job = job
		return err
	}
	close(h.news)
	h.news = make(chan struct{})
	return nil
}

// runsText tells why the runs of the platform stop the job ("": they do not). An adapter
// must not go while a run needs it.
func (h *Helper) runsText(j HelperJob) string {
	if j.Action != helperRemove {
		return ""
	}
	n := h.A.PlatformRuns(j.Platform)
	if n == 0 {
		return ""
	}
	runs := "runs"
	if n == 1 {
		runs = "run"
	}
	return fmt.Sprintf("%d %s of %s must end first.", n, runs, cmp.Or(h.A.Platforms.titles()[j.Platform], j.Platform))
}

func (h *Helper) busyText(j HelperJob) string {
	if j.Action == helperNetwork {
		return "The setup helper changes the network setting of the portal now."
	}
	if j.Action == helperTunnel {
		return "The setup helper opens or closes the tunnel now."
	}
	if j.Action != helperAdd && j.Action != helperRemove {
		return "The setup helper is updating Groundcrew."
	}
	verb := map[string]string{helperAdd: "adds", helperRemove: "removes"}[j.Action]
	return "The setup helper " + verb + " the adapter of " + cmp.Or(h.A.Platforms.titles()[j.Platform], j.Platform) + " now."
}

// Next waits for a job and gives it to the helper (false: none now). The job stays asked
// until the first note about it: a question of a helper that is gone can get it too.
func (h *Helper) Next(ctx context.Context) (HelperJob, bool) {
	ctx, cancel := context.WithTimeout(ctx, orTime(h.waitTime, helperWait))
	defer cancel()
	if h.Ctx != nil {
		defer context.AfterFunc(h.Ctx, cancel)()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.load()
	h.waits++
	defer func() { h.waits, h.seen = h.waits-1, h.now() }()
	if h.job.State == stepRunning {
		// The helper does one job and then asks again, so it started again.
		h.keep(HelperNote{HelperJob: h.job.HelperJob, State: stepFailed, Text: helperStopped})
	}
	for {
		h.scheduleUpdate()
		if h.job.State == helperAsked && ctx.Err() == nil {
			cause := h.runsText(h.job.HelperJob)
			if h.silent() {
				cause = helperStopped
			}
			if cause == "" {
				return h.job.HelperJob, true
			}
			h.keep(HelperNote{HelperJob: h.job.HelperJob, State: stepFailed, Text: cause})
		}
		news := h.news
		h.mu.Unlock()
		select {
		case <-news:
		case <-ctx.Done():
		}
		h.mu.Lock()
		if ctx.Err() != nil {
			return HelperJob{}, false
		}
	}
}

// keep is set for a caller that continues without the file. h.mu is held.
func (h *Helper) keep(n HelperNote) {
	if err := h.set(n); err != nil {
		log.Printf("setup helper: %v", err)
	}
}

// Note takes what the helper tells about its job.
func (h *Helper) Note(n HelperNote) error {
	if !slices.Contains([]string{helperWaiting, stepRunning, stepDone, stepFailed}, n.State) || n.Done < 0 || n.Total < 0 {
		return errBadInput("The note of the setup helper is not correct.")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.load()
	if n.Action == "inventory" && n.State == stepDone {
		h.inventory(n.Text)
		h.saveUpdates()
		return nil
	}
	if h.job.HelperJob != n.HelperJob || h.job.State != helperAsked && h.job.State != stepRunning {
		return errBusy("This is not the job of the setup helper.")
	}
	h.seen = h.now()
	switch n.State {
	case stepDone:
		if n.Action != helperAdd && n.Action != helperRemove && n.Action != helperNetwork && n.Action != helperTunnel {
			return h.completed(n)
		}
		return h.set(HelperNote{})
	case stepFailed:
		if n.Action == "update" || n.Action == "auto-update" {
			return h.gcFailed(n)
		}
	case helperWaiting:
		n.State = helperAsked
	}
	n.Text = safetext.Line(safetext.Addresses(safetext.Secrets(n.Text)), hostTextMax)
	if n.State == stepFailed {
		n.Output = helperLines(n.Output)
	} else {
		n.Output = ""
	}
	return h.set(n)
}

// helperLines cleans the last lines of a job. The cause of a fault is at the end of a line
// and of the output. So a long line loses its middle, and a long output its first lines.
func helperLines(text string) string {
	text = safetext.Addresses(safetext.Secrets(text))
	lines := strings.Split(strings.TrimSpace(text), "\n")
	size := 0
	for i, line := range slices.Backward(lines) {
		line = safetext.Line(line, len(line))
		if c := []rune(line); len(c) > hostTextMax {
			line = string(c[:hostTextMax/2]) + " … " + string(c[len(c)-hostTextMax/2:])
		}
		if size += len(line) + 1; size > helperOutput {
			lines = lines[i+1:]
			break
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// Forget takes the fault of a platform away (the person said "Not now").
func (h *Helper) Forget(platform string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.load()
	if h.job.Platform == platform && !h.active() {
		h.keep(HelperNote{})
	}
}

func (h *Helper) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("POST /api/updates/{action}", auth(func(w http.ResponseWriter, r *http.Request) {
		action := r.PathValue("action")
		if action == "check" {
			if err := h.CheckUpdates(r.Context()); err != nil {
				apiFail(w, r, err)
				return
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if err := h.requestUpdate(action, r.URL.Query().Get("program")); err != nil {
			apiFail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	for method, action := range map[string]string{"POST": helperAdd, "DELETE": helperRemove} {
		mux.HandleFunc(method+" /api/platforms/{platform}/adapter", auth(func(w http.ResponseWriter, r *http.Request) {
			err := h.Ask(action, r.PathValue("platform"))
			if errors.Is(err, errNone) {
				adminFail(w, http.StatusNotFound, "There is no adapter with this name.")
				return
			}
			if err != nil {
				apiFail(w, r, err)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		}))
	}
	mux.HandleFunc("GET /api/helper", auth(func(w http.ResponseWriter, r *http.Request) {
		if j, ok := h.Next(r.Context()); ok {
			adminReply(w, http.StatusOK, j)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /api/helper", auth(func(w http.ResponseWriter, r *http.Request) {
		var in HelperNote
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in) != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return
		}
		if in.Action == "probe" || in.Action == "startup" {
			h.mu.Lock()
			h.load()
			allowed := h.active() && h.job.State == stepRunning && (h.job.Action == "programs" || h.job.Action == "retry" || in.Action == "startup" && (h.job.Action == "return" || h.job.Action == "update" || h.job.Action == "auto-update"))
			h.mu.Unlock()
			if !allowed {
				adminFail(w, http.StatusConflict, "No update runs.")
				return
			}
			result := h.A.M.checkCandidate(r.Context(), in.Platform, in.Action == "startup")
			if in.Action == "startup" && result != "started" {
				adminFail(w, http.StatusConflict, "The program did not start.")
				return
			}
			_, _ = w.Write([]byte(result))
			return
		}
		if err := h.Note(in); err != nil {
			apiFail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}
