package broker

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// RunService is what the HTTP server needs from the Manager.
type RunService interface {
	StartRun(ctx context.Context, req wire.RunRequest) (Run, error)
	// StartProbe starts a model probe in the probe sandbox of its program.
	StartProbe(ctx context.Context, req wire.ProbeRequest) (Run, error)
	TakeRun(id string) (Run, bool)
	EndRun(id string)
	// RunKey gives the key of a run that did not end.
	RunKey(id string) (key.Key, bool)
	// SetSession records the execd session of a run that can have more than one
	// connection. AttachRun gives such a run again, with the address of its
	// sandbox now.
	SetSession(id, session string) bool
	AttachRun(ctx context.Context, id string) (run Run, ok bool, err error)
	// SetState records the state of a run for the next broker, and Continues
	// reports if the next broker knows the run (see runlist.go).
	SetState(id, state string)
	Continues(id string) bool
}

type Server struct {
	Updates *Helper
	runs    RunService
	token   string
	// OldToken is the token of the older version (secrets/broker_token), when this
	// broker started with it. A command that runs over the update has it ("": none).
	OldToken string
	HTTP     *http.Client
	// KillWait bounds how long the relay waits for execd's exit frame after
	// it sent SIGTERM because the shim went away.
	KillWait time.Duration
	// CacheGuard configures the Claude prompt-cache thrashing circuit breaker.
	// Zero values use the defaults in NewCacheGuard.
	CacheGuard CacheGuardConfig

	// OnUsage receives live usage snapshots parsed from run stdout (optional).
	OnUsage func(prog string, v *UsageView)
	// OnStep receives one line about what the agent of a run does now (optional).
	OnStep func(runID, step string)

	// OnRunEnd gets the exit code of each streamed run at its end (optional).
	// The code is -1 when there is none (the program did not start, or the
	// stream broke), and when the program ended with 0 after the caller left or
	// the broker stopped it. It is called before RunService.EndRun.
	OnRunEnd func(k key.Key, program string, exit int)
	// OnNoExit gets the key of each streamed run whose program did not report
	// its end, before the end of the run (optional). The program can still run
	// in the sandbox.
	OnNoExit func(k key.Key)

	// OnStartFail gets the key of a run that did not start, but not when the
	// caller left before that (optional).
	OnStartFail func(k key.Key)

	// OnRunQuotaHit fires asynchronously when a run exits with a provider
	// quota or rate-limit error (optional).
	OnRunQuotaHit func(run Run, reason string, resets time.Time)

	// Limits is optional. With it, a program at its usage limit gets no new
	// run until the reset (HTTP 429), and a run that stops at the limit
	// tells its caller the reset time (a "limit" frame before "exit").
	Limits *LimitService

	// Lock is optional. When the secret store is locked after a restart, new
	// runs wait (HTTP 503 code LOCKED) and wake up after unlock.
	Lock *LockService

	// Platforms is optional. When the platform of a run has CapCancel, a
	// refused run of a task that waits for a reset is cancelled, not failed: a
	// failed run can make the platform start another refused run in a loop.
	Platforms *Platforms

	// Adapters is optional: the task platforms in different containers. Each one
	// has its own token, which is good for the runs of its keys only.
	Adapters *Adapters

	// Skills is optional. With it, POST /v1/skills/render gives the tool skills
	// of the agents of a platform.
	Skills  *SkillService
	Version string // of the broker, for POST /v1/skills/render

	// Onboarding is optional. With it, the run API has the task routes and
	// the client report.
	Onboarding *OnboardingService

	// Lease is how long a program runs with no client before the broker stops
	// it, and RestoredLease the same after a start of the broker. AdapterLease is
	// the longest time for a run of an adapter. Zero: the defaults of stream2.go.
	Lease, RestoredLease, AdapterLease time.Duration

	// Stopping closes when the broker stops (nil: never). Then no run loses its
	// program because its client is away: the next broker decides.
	Stopping <-chan struct{}

	stopAddress, away time.Duration // 0: stopAddressTime and awayTime; for tests

	mu    sync.Mutex
	conns map[string]*lockedConn // shim connections of the streamed runs with gc-run.v1
	live  map[string]*liveRun    // the runs with gc-run.v2
	ended map[string]time.Time   // the end of the last runs with gc-run.v2
	// For UpdateRuns: the runs with gc-run.v1 (no probe), and the runs from
	// before the start of the broker.
	oldRuns, restored, back, lost int
	// gone has the runs from before the start of the broker whose sandbox is not
	// there, with the time until the broker says that to their clients.
	gone map[string]time.Time
}

func NewServer(runs RunService, token string) *Server {
	return &Server{runs: runs, token: token, HTTP: &http.Client{Timeout: 30 * time.Second}, KillWait: 15 * time.Second}
}

const execdSubprotocol = "opensandbox-pty"

// killGrace bounds the wait for the exit frame after SIGKILL.
const killGrace = 5 * time.Second

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/runs", s.postRun)
	mux.HandleFunc("POST /v1/probes", s.postProbe)
	mux.HandleFunc("GET /v1/runs/{id}/stream", s.runAuth(s.stream))
	mux.HandleFunc("DELETE /v1/runs/{id}", s.runAuth(s.dropRun))
	mux.HandleFunc("POST /v1/skills/render", s.postSkillsRender)
	if s.Onboarding != nil {
		s.Onboarding.runAPIRoutes(mux, s.auth)
	}
	if s.Adapters != nil {
		s.Adapters.routes(mux)
	}
	// Liveness for the container health check (`sandbox-broker health`). It
	// needs no token and gives no data.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	return mux
}

// master tells if r has the token of the broker, which is not the one of an adapter.
func (s *Server) master(r *http.Request) bool {
	got := []byte(r.Header.Get("X-GC-Token"))
	return s.token != "" && subtle.ConstantTimeCompare(got, []byte(s.token)) == 1 ||
		s.OldToken != "" && subtle.ConstantTimeCompare(got, []byte(s.OldToken)) == 1
}

func (s *Server) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.master(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// caller gives the adapter that sent r, or nil for a caller with the token of the
// broker. With a different token, ok is false and the request has its answer.
func (s *Server) caller(w http.ResponseWriter, r *http.Request) (p *remotePlatform, ok bool) {
	if s.master(r) {
		return nil, true
	}
	if p = s.Adapters.platformOf(r.Header.Get("X-GC-Token")); p == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	return p, true
}

// runAuth is for the routes of one run. A run of a platform that is not the one of
// the token is as a run that is not there. A model probe is of no platform.
func (s *Server) runAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := s.caller(w, r)
		if !ok {
			return
		}
		if k, ok := s.runs.RunKey(r.PathValue("id")); ok && k.Kind != key.KindProbe && !owns(p, k) {
			http.Error(w, "unknown run", http.StatusNotFound)
			return
		}
		h(w, r)
	}
}

// owns tells if the runs of k are those of the caller: the adapter of p, or with
// nil a caller with the token of the broker.
func owns(p *remotePlatform, k key.Key) bool {
	if p != nil {
		return k.Platform == p.name
	}
	return k.Platform == key.PlatformLocal || k.Platform == key.PlatformMultica
}

// mayRun tells if the caller of p can start a run of k. When it is false, the
// request has its answer.
func mayRun(w http.ResponseWriter, p *remotePlatform, k key.Key) bool {
	// The check of the key refuses a bad name with its own words.
	if !owns(p, k) && (p != nil || key.ValidPlatform(k.Platform)) {
		http.Error(w, "this token is not for the platform "+k.Platform, http.StatusForbidden)
		return false
	}
	if p != nil && p.kinds[k.Kind] == nil {
		http.Error(w, "the manifest of "+p.name+" has no kind "+strconv.Quote(string(k.Kind)), http.StatusBadRequest)
		return false
	}
	return true
}

// postSkillsRender gives the tool skills of the agents of the adapter that asks.
func (s *Server) postSkillsRender(w http.ResponseWriter, r *http.Request) {
	p, ok := s.caller(w, r)
	if !ok {
		return
	}
	if p == nil {
		http.Error(w, "only an adapter can ask for the skills of its agents", http.StatusForbidden)
		return
	}
	var req adapter.SkillsRequest
	if !readAdapter(w, r, adapterRequestMax, &req) {
		return
	}
	if len(req.Agents) > adapter.SkillsAgentsMax {
		http.Error(w, fmt.Sprintf("too many agents: %d (limit is %d)", len(req.Agents), adapter.SkillsAgentsMax), http.StatusBadRequest)
		return
	}
	for i, a := range req.Agents {
		if !key.ValidID(a.Scope) {
			http.Error(w, fmt.Sprintf("agents[%d]: bad scope %q", i, a.Scope), http.StatusBadRequest)
			return
		}
		if !key.ValidID(a.Agent) {
			http.Error(w, fmt.Sprintf("agents[%d]: bad agent %q", i, a.Agent), http.StatusBadRequest)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.Skills.Render(p.name, s.Version, req))
}

func (s *Server) postRun(w http.ResponseWriter, r *http.Request) {
	from, ok := s.caller(w, r)
	if !ok {
		return
	}
	var req wire.RunRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	req.FillLegacy()
	if !mayRun(w, from, req.Key) {
		return
	}
	if req.Repo != nil {
		if prog, _ := wire.ProgramOf(req.Program); prog != wire.ProgramClaude && prog != wire.ProgramCodex {
			http.Error(w, "A repository is possible only with Claude Code or Codex.", http.StatusBadRequest)
			return
		}
		// The values go into a shell command (see repoPrep).
		if err := wire.RepoOK(req.Repo); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if s.Lock != nil && s.Lock.Locked() {
		prog, _ := wire.ProgramOf(req.Program)
		if !req.NoWait {
			if s.Lock.Wait(req.Key, prog) {
				s.cancelRefused(r.Context(), req)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "15")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":  "LOCKED",
			"error": "Groundcrew is locked. The task waits and continues after unlock.",
		})
		return
	}
	if prog, ok := wire.ProgramOf(req.Program); ok && s.Limits != nil {
		if b, blocked := s.Limits.Blocked(prog); blocked {
			until := " until "
			if b.Guess {
				until = "; Groundcrew permits runs again at "
			}
			next := "; try again then"
			if !req.NoWait {
				if s.Limits.Wait(req.Key, prog) {
					s.cancelRefused(r.Context(), req)
				}
				next = "; the task waits and can run again then"
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", strconv.Itoa(int(time.Until(b.Until).Seconds())+1))
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "LIMIT", "program": prog, "until": b.Until.UTC().Format(time.RFC3339), "reason": b.Reason, "guess": b.Guess,
				"error": prog + " is at its usage limit" + until + b.Until.UTC().Format(time.RFC3339) + next,
			})
			return
		}
	}
	run, err := s.runs.StartRun(r.Context(), req)
	if err != nil && r.Context().Err() == nil && s.OnStartFail != nil {
		s.OnStartFail(req.Key)
	}
	writeStarted(w, "start run", run, err)
}

// cancelRefused cancels the refused run of a task that waits. It ends before
// the answer, so that the platform has the cancel before the program can fail.
// With a fault, the run fails as before.
func (s *Server) cancelRefused(ctx context.Context, req wire.RunRequest) {
	id := req.ExternalRunID
	if id == "" || !s.Platforms.Can(req.Key, adapter.CapCancel) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := s.Platforms.Of(req.Key).CancelRun(ctx, req.Key, id); err != nil {
		log.Printf("limits: cancel of a refused run of key %s: %v", req.Key.ID(), err)
		return
	}
	log.Printf("limits: key %s waits already; its new run is cancelled", req.Key.ID())
}

// postProbe starts a model probe. The body is a wire.ProbeRequest.
func (s *Server) postProbe(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.caller(w, r); !ok {
		return
	}
	var req wire.ProbeRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request body: "+err.Error(), http.StatusBadRequest)
		return
	}
	// The daemon kills the shim after 10 s (agy) or 15 s (grok). A cold
	// probe sandbox (create, resume, uploads) can take longer. The start must
	// not stop half-way: a cut-off create leaves a sandbox the broker does not
	// record, and a cut-off resume leaves a running sandbox marked paused.
	// Thus the start does not use the request context, but it has a bound.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), probeStartTimeout)
	defer cancel()
	run, err := s.runs.StartProbe(ctx, req)
	writeStarted(w, "start probe", run, err)
}

// probeStartTimeout bounds the start of a model probe that the shim left.
const probeStartTimeout = 2 * time.Minute

// writeStarted writes 201 {"run_id"} for a started run, 400 for a
// BadRequestError, 409 when the program has no sign-in, and 500 for any other
// error.
func writeStarted(w http.ResponseWriter, what string, run Run, err error) {
	if err != nil {
		var bad *BadRequestError
		if errors.As(err, &bad) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var noSignIn *NoSignInError
		if errors.As(err, &noSignIn) || errors.Is(err, ErrLoginEnded) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		log.Printf("%s: %v", what, err)
		http.Error(w, what+": "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	type runStarted struct {
		RunID    string   `json:"run_id"`
		TaskTool bool     `json:"task_tool,omitempty"`
		Skills   []string `json:"skills,omitempty"`
	}
	_ = json.NewEncoder(w).Encode(runStarted{RunID: run.ID, TaskTool: run.TaskTool, Skills: run.Skills})
}

// dropRun ends a run that its caller does not want: the program does not
// start, or it stops.
func (s *Server) dropRun(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	lr := s.live[id]
	s.mu.Unlock()
	if lr != nil {
		lr.attach.Lock() // a client that connects now has its program first
		defer lr.attach.Unlock()
		s.cameBack(lr) // it is not lost
		s.terminate(lr, "its client stopped it", nil)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	run, ok := s.runs.TakeRun(id)
	if !ok {
		http.Error(w, "unknown run", http.StatusNotFound)
		return
	}
	s.runs.EndRun(run.ID)
	w.WriteHeader(http.StatusNoContent)
}

// The stream endpoint checks the broker token before the upgrade.
var (
	upgrader  = ws.Upgrader{Subprotocols: []string{wire.Subprotocol}}
	upgrader2 = ws.Upgrader{Subprotocols: []string{wire.Subprotocol2}}
)

// lockedConn is one side of a run stream. Writes from more than one
// goroutine are safe, and each write has a time limit (see ws.Conn).
type lockedConn struct {
	*ws.Conn
}

func (c *lockedConn) write(mt int, b []byte) error { return c.WriteMessage(mt, b) }

func textFrame(f wire.TextFrame) []byte {
	b, _ := json.Marshal(f)
	return b
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	if wantsV2(r) {
		s.stream2(w, r)
		return
	}
	run, ok := s.runs.TakeRun(r.PathValue("id"))
	if !ok {
		http.Error(w, "unknown run", http.StatusNotFound)
		return
	}
	s.stream1(w, r, run, "", nil)
}

// stream1 is the stream gc-run.v1: the run ends with its connection. session is
// its execd session, "" for none yet. err is the fault of the start of the
// session.
func (s *Server) stream1(w http.ResponseWriter, r *http.Request, run Run, session string, err error) {
	defer s.runs.EndRun(run.ID)
	sc, uerr := upgrader.Upgrade(w, r)
	if uerr != nil {
		return
	}
	shim := &lockedConn{Conn: sc}
	defer shim.Close()
	s.setConn(run.ID, shim)
	defer s.setConn(run.ID, nil)
	if run.Key.Kind != key.KindProbe {
		s.countOld(1)
		defer s.countOld(-1)
	}
	exit := -1
	if s.OnRunEnd != nil {
		defer func() { s.OnRunEnd(run.Key, run.Program, exit) }()
	}

	if session == "" && err == nil {
		session, _, err = newExecdSession(r.Context(), s.HTTP, run.Endpoint, run.Command, false)
	}
	var ec *ws.Conn
	if err == nil {
		ec, err = dialSession(r.Context(), run.Endpoint, session, false)
	}
	if err != nil {
		log.Printf("run %s: execd: %v", run.ID, err)
		_ = shim.write(ws.TextMessage, textFrame(wire.TextFrame{Type: "error", Code: "EXECD_START", Error: err.Error()}))
		s.noExit(run) // the fault can come after the start of the program
		return
	}
	execd := &lockedConn{Conn: ec}
	defer execd.Close()
	exit = s.relay(run, shim, execd)
}

func (s *Server) noExit(run Run) {
	if s.OnNoExit != nil {
		s.OnNoExit(run.Key)
	}
}

func (s *Server) setConn(id string, c *lockedConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil {
		s.conns = map[string]*lockedConn{}
	}
	if c == nil {
		delete(s.conns, id)
	} else {
		s.conns[id] = c
	}
}

func (s *Server) countOld(n int) {
	s.mu.Lock()
	s.oldRuns += n
	s.mu.Unlock()
}

// stopLeave is how long a shim gets to leave after the stop frame.
const stopLeave = 5 * time.Second

var ownerStopped = textFrame(wire.TextFrame{Type: "error", Code: "OWNER_STOPPED", Error: "the owner stopped this run on the broker page"})

// StopRun stops a streamed run for the owner. The shim gets an error frame and
// leaves; the relay then stops the program as for each shim that leaves.
func (s *Server) StopRun(id string) bool {
	s.mu.Lock()
	c, lr := s.conns[id], s.live[id]
	s.mu.Unlock()
	if lr != nil {
		return s.stopLive(lr)
	}
	if c == nil {
		return false
	}
	_ = c.write(ws.TextMessage, ownerStopped)
	time.AfterFunc(stopLeave, func() { c.Close() })
	return true
}

func dialExecd(ctx context.Context, hc *http.Client, run Run) (*ws.Conn, error) {
	return dialExecdSession(ctx, hc, run.Endpoint, run.Command, false)
}

// dialExecdSession starts command in an execd session at ep and opens its
// WebSocket. With tty the program gets a terminal (stdout and stderr are one
// stream); without, pipes.
func dialExecdSession(ctx context.Context, hc *http.Client, ep Endpoint, command string, tty bool) (*ws.Conn, error) {
	id, _, err := newExecdSession(ctx, hc, ep, command, false)
	if err != nil {
		return nil, err
	}
	return dialSession(ctx, ep, id, tty)
}

// dialSession opens the WebSocket of a session, which starts its command.
func dialSession(ctx context.Context, ep Endpoint, id string, tty bool) (*ws.Conn, error) {
	mode := "?pty=0"
	if tty {
		mode = ""
	}
	d := ws.Dialer{Subprotocols: []string{execdSubprotocol}, HandshakeTimeout: 30 * time.Second}
	c, _, err := d.DialContext(ctx, ep.WSURL("/pty/"+url.PathEscape(id)+"/ws"+mode), ep.Header.Clone())
	if err != nil {
		return nil, fmt.Errorf("execd ws: %w", err)
	}
	return c, nil
}

// relay passes frames both ways until execd sends exit (forwarded, then close)
// or the connections drop. A shim that leaves first gets claude a SIGTERM.
// The result is the exit code for OnRunEnd.
func (s *Server) relay(run Run, shim, execd *lockedConn) int {
	var exited sync.Once
	exitedCh := make(chan struct{})
	markExited := func() { exited.Do(func() { close(exitedCh) }) }

	var signaled atomic.Bool
	var cutShort atomic.Bool // the program got a SIGTERM before its end
	var stopOnce sync.Once
	var killWg sync.WaitGroup
	stopExecd := func(logMsg string) {
		stopOnce.Do(func() {
			killWg.Add(1)
			go func() {
				defer killWg.Done()
				select {
				case <-exitedCh:
					return
				default:
				}
				cutShort.Store(true)
				log.Printf("run %s: %s; sending SIGTERM", run.ID, logMsg)
				_ = execd.write(ws.TextMessage, textFrame(wire.TextFrame{Type: "signal", Signal: "SIGTERM"}))
				// execd does not stop the process when the WebSocket
				// closes, so a process that ignores SIGTERM gets SIGKILL
				// before the relay closes the connection.
				select {
				case <-exitedCh:
					return
				case <-time.After(s.KillWait):
				}
				log.Printf("run %s: no exit %s after SIGTERM; sending SIGKILL", run.ID, s.KillWait)
				_ = execd.write(ws.TextMessage, textFrame(wire.TextFrame{Type: "signal", Signal: "SIGKILL"}))
				select {
				case <-exitedCh:
				case <-time.After(killGrace):
					execd.Close()
					<-exitedCh
				}
			}()
		})
	}

	shimDone := make(chan struct{})
	go func() {
		defer close(shimDone)
		for {
			mt, b, err := shim.ReadMessage()
			if err != nil {
				select {
				case <-exitedCh:
				default:
					stopExecd("shim left before exit")
				}
				return
			}
			switch mt {
			case ws.BinaryMessage:
				if len(b) == 0 || b[0] != wire.Stdin {
					continue
				}
			case ws.TextMessage:
				var f wire.TextFrame
				if json.Unmarshal(b, &f) == nil && f.Type == "signal" {
					signaled.Store(true)
				}
			default:
				continue
			}
			if err := execd.write(mt, b); err != nil {
				return
			}
		}
	}()

	watch := s.newRunWatch(run, 0)
	watch.beginTrial()
	var stdout, stderr int64 // the output that the watch has
	exitCode := 0
	haveExit := false
	haveCode := false // the exit frame has a code
	tripped := false

	for {
		mt, b, err := execd.ReadMessage()
		if err != nil {
			if !tripped {
				select {
				case <-shimDone:
				default:
					_ = shim.write(ws.TextMessage, textFrame(wire.TextFrame{Type: "error", Code: "EXECD_GONE", Error: "execd connection closed without exit: " + err.Error()}))
				}
			}
			break
		}
		if mt == ws.BinaryMessage {
			if len(b) == 0 || tripped {
				continue
			}
			if b[0] == wire.Replay {
				// Output written before the attach comes as one replay
				// frame: 0x03, 8-byte offset, data. The shim gets it as stdout.
				if len(b) <= 9 {
					continue
				}
				b = append([]byte{wire.Stdout}, b[9:]...)
			}
			_ = shim.write(mt, b)
			pos := &stdout
			if b[0] == wire.Stderr {
				pos = &stderr
			}
			reason := watch.feed(b[0], *pos, b[1:])
			*pos += int64(len(b) - 1)
			if reason != "" {
				tripped = true
				_ = shim.write(ws.BinaryMessage, append([]byte{wire.Stderr}, []byte(reason+"\n")...))
				_ = shim.write(ws.TextMessage, textFrame(wire.TextFrame{Type: "error", Code: "CACHE_THRASH", Error: reason}))
				stopExecd(reason)
			}
			continue
		}
		if mt != ws.TextMessage {
			continue
		}
		var f wire.TextFrame
		if json.Unmarshal(b, &f) == nil && f.Type == "exit" {
			haveExit = true
			if f.ExitCode != nil {
				exitCode = *f.ExitCode
				haveCode = true
			}
			markExited() // before the shim can see it and hang up
			if !tripped {
				if lf := watch.limit(exitCode != 0); lf != nil {
					_ = shim.write(ws.TextMessage, lf)
				}
				_ = shim.write(mt, b)
			}
			break
		}
		if !tripped {
			_ = shim.write(mt, b)
		}
	}
	markExited()
	_ = shim.CloseNormal()
	shim.Close()
	<-shimDone
	killWg.Wait()

	watch.limit(haveExit && exitCode != 0)
	watch.endTrial(&exitCode, !haveCode || cutShort.Load() || signaled.Load())
	if !haveExit {
		s.noExit(run)
	}
	if !haveCode || exitCode == 0 && cutShort.Load() {
		return -1
	}
	return exitCode
}
