package multica

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// The states of the cards. The adapter asks Multica in the background, so a view
// never waits for it.

// stepTokens is the step of the card tokens on the page of the broker.
const stepTokens = "multica_tokens"

const (
	// lookOpen is the time between two checks while the connection does not
	// work, lookDone the same after that.
	lookOpen = 15 * time.Second
	lookDone = 5 * time.Minute
	// lookLimit is the time for one full check.
	lookLimit = time.Minute
	// startLimit is the time that the daemon gets until its runtime is
	// online.
	startLimit = 3 * time.Minute

	nameMax = 60  // characters of a name from Multica
	textMax = 300 // characters of a cause
)

const (
	noRuntime      = "The broker token cannot see the runtime. Use a token of the same user, or of an admin."
	errOtherUser   = "This runtime belongs to another Multica user."
	errNoWorkspace = "The user of the daemon token is in no workspace."
	// errDaemonToken is a text of multica-supervisor.
	errDaemonToken = "There is no token for the daemon."
)

// setupState is what the adapter knows about one Multica. It is the content of
// Setup.File.
type setupState struct {
	// Address is the Multica of the results below ("": there are no settings).
	Address string `json:"address"`
	// DaemonID is the last ID that the daemon reported. A daemon that fails
	// reports none.
	DaemonID string `json:"daemon_id,omitempty"`
}

// Setup looks if the connection to Multica works.
type Setup struct {
	Set  *Settings
	C    *Client
	File string // keeps setupState ("": no file)

	tick, rest, limit time.Duration // 0: the defaults; for tests

	mu         sync.Mutex
	began      time.Time   // the start of this adapter
	down       time.Time   // the first check with no runtime online (zero: it was online)
	last       *lookResult // the last check
	workspaces []Workspace // workspaces visible to the broker token
	loaded     bool        // state has the value of File
	state      setupState
}

// lookResult is the result of one check.
type lookResult struct {
	// generation is that of the settings of the check. The result is good only
	// for these.
	generation int64
	cfg        Config
	// daemonID is the daemon that the check looked for, and running tells if
	// it was running at the start of the check.
	daemonID string
	running  bool

	daemonCode, brokerCode int         // the HTTP status of a refused token (0: good)
	noAnswer               string      // why there is no answer of Multica
	noWorkspace            bool        // the user of the daemon token is in no workspace
	seen                   bool        // the broker token sees a runtime of the daemon
	other                  bool        // these runtimes belong to a different user than the daemon token
	spaces                 int         // the workspaces with a runtime that is online
	workspaces             []Workspace // workspaces returned by ListWorkspaces
	device                 string      // the name of the device, for a text
}

func orTime(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// Run asks Multica until ctx ends: at once after each change of the settings,
// often while the connection does not work, and seldom after that.
func (m *Setup) Run(ctx context.Context) {
	var asked time.Time
	told := false
	for ctx.Err() == nil {
		_, changed, _ := m.Set.daemonNow()
		m.sync()
		if !told && m.C.On() { // it can be off from "onboard.sh platform remove"
			told = m.Set.setOff(ctx, false) == nil
		}
		tokens, runtime := m.connection()
		if tokens.State != stepDone || runtime.State != stepDone || time.Since(asked) >= orTime(m.rest, lookDone) {
			lctx, cancel := context.WithCancel(ctx)
			go func() { // a check with old settings has no use
				select {
				case <-changed:
					cancel()
				case <-lctx.Done():
				}
			}()
			m.look(lctx)
			cancel()
			asked = time.Now()
		}
		select {
		case <-ctx.Done():
		case <-changed:
		case <-time.After(orTime(m.tick, lookOpen)):
		}
	}
}

// start gives the time of the first use, which is the start of the adapter.
func (m *Setup) start() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.began.IsZero() {
		m.began = m.Set.clock()
	}
	return m.began
}

// change changes the kept results (nil: only reads them).
func (m *Setup) change(f func(st *setupState)) setupState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.loaded {
		m.loaded = true
		b, err := os.ReadFile(m.File)
		if err == nil {
			err = json.Unmarshal(b, &m.state)
		}
		if m.File != "" && err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("multica: the results of the setup are not there: %v", err) // the next checks find them again
		}
	}
	if f == nil {
		return m.state
	}
	next := m.state
	if f(&next); next != m.state {
		m.state = next
		if m.File != "" {
			b, _ := json.Marshal(next) // only strings: no error
			if err := filestore.Write(m.File, b); err != nil {
				log.Printf("multica: the results of the setup are not saved: %v", err)
			}
		}
	}
	return m.state
}

// kept gives the kept results of the Multica that is valid now. Results of a
// different Multica do not count. In a fault of the settings, nobody knows the
// address, so the last results stay.
func (m *Setup) kept() setupState {
	v := m.Set.View()
	if st := m.change(nil); v.Fault != "" || st.Address == strings.ToLower(v.Address) {
		return st
	}
	return setupState{}
}

// sync makes the kept results agree with the settings: those of a different
// Multica go away.
func (m *Setup) sync() {
	m.start()
	v := m.Set.View()
	if v.Fault != "" {
		return
	}
	address := strings.ToLower(v.Address)
	m.change(func(st *setupState) {
		if st.Address != address {
			*st = setupState{Address: address, DaemonID: st.DaemonID} // the ID belongs to the daemon
		}
	})
}

// look asks Multica one time and keeps the result.
func (m *Setup) look(ctx context.Context) {
	m.start()
	generation := m.generation()
	cfg, on := m.C.settings()
	if !on {
		m.mu.Lock()
		m.last = nil
		m.workspaces = nil
		m.mu.Unlock()
		return
	}
	r, _ := m.Set.DaemonReport()
	l := &lookResult{generation: generation, cfg: cfg, daemonID: r.DaemonID, running: r.State == "running"}
	if l.daemonID == "" {
		l.daemonID = m.kept().DaemonID
	}
	ctx, cancel := context.WithTimeout(ctx, lookLimit)
	defer cancel()
	m.ask(ctx, l)
	if m.generation() != generation || errors.Is(ctx.Err(), context.Canceled) {
		return // the answers can be from two Multicas
	}
	m.mu.Lock()
	m.last = l
	if l.workspaces != nil {
		m.workspaces = l.workspaces
	}
	switch {
	case l.spaces > 0:
		m.down = time.Time{}
	case m.down.IsZero():
		m.down = m.Set.clock()
	}
	m.mu.Unlock()
	m.change(func(st *setupState) {
		if st.Address == strings.ToLower(cfg.BaseURL) {
			st.DaemonID = l.daemonID
		}
	})
}

// Workspaces returns the workspaces seen in the last Multica check.
func (m *Setup) Workspaces() []Workspace {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.workspaces) == 0 {
		return nil
	}
	out := make([]Workspace, len(m.workspaces))
	copy(out, m.workspaces)
	return out
}

// generation gives the number of the settings that are valid now.
func (m *Setup) generation() int64 {
	v, _, _ := m.Set.daemonNow()
	return v.Generation
}

// ask fills l with the answers of Multica.
func (m *Setup) ask(ctx context.Context, l *lookResult) {
	limit := orTime(m.limit, checkTime)
	// call runs one request of the broker token. status is for a refusal.
	call := func(f func(ctx context.Context) error) (status int, cause string) {
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		err := f(ctx)
		if err == nil {
			return 0, ""
		}
		var no *statusError
		if errors.As(err, &no) {
			status = no.Status
		}
		return status, requestCause(err, limit)
	}
	no := func(status int) bool { return status == http.StatusUnauthorized || status == http.StatusForbidden }

	var spaces []Workspace
	status, cause := call(func(ctx context.Context) (err error) { spaces, err = m.C.ListWorkspaces(ctx); return })
	switch {
	case no(status):
		l.brokerCode = status
	case cause != "":
		l.noAnswer = cause
		return
	default:
		l.workspaces = spaces
	}
	// The daemon token. A fault that is not a refusal does not count here: the
	// supervisor reports what the daemon cannot do.
	user := ""
	if l.cfg.DaemonToken != "" {
		var me struct {
			ID string `json:"id"`
		}
		status, cause := m.daemonAsk(ctx, limit, l.cfg, "/api/me", &me)
		switch {
		case cause == "" && no(status):
			l.daemonCode = status
		case cause == "" && status == http.StatusOK:
			user = me.ID
		}
	}
	if l.brokerCode != 0 {
		return
	}
	mine, fault := false, ""
	for _, w := range spaces {
		if l.daemonID == "" {
			break
		}
		var list []Runtime
		status, cause := call(func(ctx context.Context) (err error) { list, err = m.C.ListRuntimes(ctx, w.ID); return })
		switch {
		case status == http.StatusUnauthorized:
			l.brokerCode = status
			return
		case status == http.StatusForbidden, status == http.StatusNotFound:
			continue // the token does not see this workspace
		case cause != "":
			fault = cause
			continue
		}
		online := false
		for _, r := range list {
			if r.DaemonID != l.daemonID {
				continue
			}
			l.seen = true
			mine = mine || user == "" || r.OwnerID == "" || r.OwnerID == user
			if r.Status != "online" {
				continue
			}
			online = true
			if l.device == "" {
				// "<device name> · <version>"
				name, _, _ := strings.Cut(r.DeviceInfo, " · ")
				l.device = safetext.Line(name, nameMax)
			}
		}
		if online {
			l.spaces++
		}
	}
	if l.spaces > 0 {
		return
	}
	l.noAnswer, l.other = fault, l.seen && !mine
	if user != "" {
		var list []Workspace
		status, cause := m.daemonAsk(ctx, limit, l.cfg, "/api/workspaces", &list)
		l.noWorkspace = cause == "" && status == http.StatusOK && len(list) == 0
	}
}

// daemonAsk sends one request with the token of the daemon.
func (m *Setup) daemonAsk(ctx context.Context, limit time.Duration, cfg Config, path string, out any) (status int, cause string) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return m.Set.ask(ctx, cfg.BaseURL, path, cfg.DaemonToken, out)
}

const (
	sayOpen  = "Open the portal. The page Setup shows your step: "
	sayAgain = "Read the status again after some seconds."

	triesAgain = " Groundcrew tries it again."
)

// tokensStep gives the state of the settings, with no answer of Multica.
func tokensStep(view View, cfg Config) step {
	tokens := step{Who: "person", State: stepDone}
	const give = sayOpen + "give the address of your Multica and two tokens."
	switch {
	case view.Fault != "":
		tokens.State, tokens.Say = stepFailed, give
		tokens.Detail = "The saved Multica settings cannot be used: " + stepText(view.Fault, cfg)
	case cfg.BaseURL == "":
		tokens.State, tokens.Say = stepTodo, give
	case cfg.BrokerToken == "":
		tokens.State, tokens.Say, tokens.Detail = stepTodo, give, "There is no token for the broker."
	}
	return tokens
}

// connection gives the states of the cards tokens and runtime. It uses no network.
func (m *Setup) connection() (tokens, runtime step) {
	view := m.Set.View()
	cfg, _ := m.Set.Get()
	const give = sayOpen + "give the address of your Multica and two tokens."
	tokens = tokensStep(view, cfg)
	runtime = step{Who: "groundcrew", State: stepTodo}
	if tokens.State != stepDone {
		runtime.Detail, runtime.Say = "Groundcrew waits for the Multica settings.", "The step "+stepTokens+" comes first."
		return tokens, runtime
	}

	facts := knownFacts{now: m.Set.clock(), began: m.start(), changed: m.Set.daemonChanged(), file: cfg.Source != sourcePage}
	generation := m.generation()
	report, reported := m.Set.DaemonReport()
	if reported {
		facts.report = &report
	}
	m.mu.Lock()
	facts.down = m.down
	if m.last != nil && m.last.generation == generation {
		facts.look = *m.last
	}
	m.mu.Unlock()
	v, l := facts.judge(), facts.look
	late, runs, fault := v.late, report.State == "running", stepText(v.fault, cfg)

	var bad []string
	if v.refused {
		bad = append(bad, fmt.Sprintf("Multica refused the token for the daemon (HTTP %d). Give a new token", l.daemonCode))
	}
	if l.brokerCode != 0 {
		bad = append(bad, fmt.Sprintf("Multica refused the token for the broker (HTTP %d). Give a new token", l.brokerCode))
	}
	const first = "The person must give a new token first, in the step " + stepTokens + "."
	fail := func(detail, say string) {
		runtime.State, runtime.Detail, runtime.Say = stepFailed, detail, say
	}
	wait := func(detail string) {
		runtime.State, runtime.Detail, runtime.Say = stepRunning, detail, sayAgain
	}
	const (
		cannot = "Groundcrew cannot bring the Multica runtime online. "
		cause  = cannot + "The page Setup shows the cause."
		logs   = cannot + "To see the cause, read the log on the Docker host: docker compose logs multica-agent."
	)
	switch {
	case len(bad) > 0:
		// The daemon can have a different token, so its error is not always
		// the refusal.
		also := ""
		if fault != "" {
			also = " The error of the daemon: " + fault
		}
		tokens.State, tokens.Detail = stepFailed, strings.Join(bad, ". ")+"."+also
		tokens.Say = sayOpen + "Multica refused a token. Give a new token."
		fail(strings.Join(bad, " in the step above. ")+" in the step above."+also, first)
	case v.online:
		where := fmt.Sprintf("in %d workspaces.", l.spaces)
		if l.spaces == 1 {
			where = "in 1 workspace."
		}
		runtime.State, runtime.Detail = stepDone, strings.Join(strings.Fields("Multica shows the runtime "+l.device+" "+where), " ")
	case fault == errDaemonToken:
		tokens.State, tokens.Detail, tokens.Say = stepTodo, fault, give
		fail(fault, first)
	case l.noAnswer != "" && (fault != "" || late):
		fail(noAnswerText(l.noAnswer), cannot+"Multica does not answer. Make sure that Multica runs. Groundcrew tries it again.")
	case l.noAnswer != "":
		wait(noAnswerText(l.noAnswer) + triesAgain)
	case l.other && (fault != "" || late), strings.Contains(fault, "registered to another user"):
		fail(errOtherUser, cannot+"The runtime belongs to another Multica user. "+sayOpen+"give the token of that user, or delete the old runtime in Multica.")
	case l.noWorkspace && (!facts.file || fault != "" || late):
		fail(errNoWorkspace, cannot+"In Multica, add the user of the daemon token to a workspace.")
	case fault != "":
		fail(fault, logs)
	case runs && l.running && l.daemonID == report.DaemonID && !l.seen:
		fail(noRuntime, cause)
	case !late && runs:
		wait("The Multica daemon runs. Groundcrew waits for the runtime in Multica.")
	case !late:
		wait("The Multica daemon starts.")
	case !reported:
		fail("The Multica daemon did not report in 3 minutes.", logs)
	case !runs:
		fail("The Multica daemon did not start in 3 minutes.", logs)
	case l.seen:
		fail("Multica shows the runtime as offline.", logs)
	default:
		wait("The Multica daemon runs. Groundcrew waits for the runtime in Multica.") // the next check tells it
	}
	return tokens, runtime
}

// issueStep gives the state of the card first_issue. The broker knows the runs.
func issueStep(ft adapter.FirstTask) step {
	v := step{Who: "person", State: stepTodo,
		Say: "Open Multica. Select the runtime of Groundcrew for one agent, and give an issue to this agent. The page Setup shows the result."}
	switch ft.State {
	case "passed":
		v.State, v.Detail, v.Say = stepDone, "The first issue passed.", ""
	case "running":
		v.State, v.Detail, v.Say = stepRunning, "A run of an issue is active.", sayAgain
	case "failed":
		v.State, v.Detail = stepFailed, fmt.Sprintf("The run ended with exit code %d.", ft.Exit)
		if ft.Exit < 0 {
			v.Detail = "The run ended with no exit code."
		}
		v.Detail += " Open the issue in Multica to see the cause."
		v.Say = "The run of the first issue failed. Open the issue in Multica to see the cause, then let the agent try the issue again."
	case "not_started":
		v.State, v.Detail = stepFailed, `The run did not start. Look at "Needs you" on the page Now.`
		v.Say = `The run of the first issue did not start. Open the portal and look at "Needs you" on the page Now, then let the agent in Multica try the issue again.`
	}
	return v
}
