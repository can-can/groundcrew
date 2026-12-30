package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/agentstep"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// The stream gc-run.v2. The program of the run is in the sandbox, and execd
// keeps its output until the client has it. The broker is only the link: when a
// connection breaks, or the broker starts again, the client connects again and
// gets the rest. A client that does not come back in time (the lease) loses the
// run: the broker stops the program.

const (
	// leaseTime is how long the program of a run runs with no client. A client
	// that is alive tries each second.
	leaseTime = 30 * time.Second
	// restoredLeaseTime is the same after a start of the broker. The start of
	// the other containers can take longer.
	restoredLeaseTime = 2 * time.Minute
	// adapterLeaseTime is the same for a run of an adapter. An adapter that has a
	// fault comes back for its runs, a claude-shim that is dead does not.
	adapterLeaseTime = time.Hour
	// endedMemory is how long the broker knows the ID of a run that ended.
	endedMemory = 15 * time.Minute
	// exitLook is how long the broker looks for an exit that is there already,
	// before it stops a program.
	exitLook = 500 * time.Millisecond
	// stepMax is the most characters of the step of a run on the page, and
	// stepLineMax the most bytes of a line of output that can have a step.
	stepMax     = 120
	stepLineMax = 256 << 10
	// awayTime is how long a client is away before the list of the runs says it.
	// The next broker does not expect such a client. A break of some seconds
	// (a new start of the relay) must not count.
	awayTime = 10 * time.Second
	// stopAddressTime is how long a stop waits for the address of the sandbox.
	// An update can start OpenSandbox again.
	stopAddressTime = time.Minute
)

// errSessionGone says that execd does not know the session: it started again.
var errSessionGone = errors.New("the program is gone: execd does not know its session")

// liveRun is a run with a stream that a client can connect to again.
type liveRun struct {
	watch *runWatch
	// attach is held while a connection is made, so that there is one at a time.
	attach sync.Mutex

	mu       sync.Mutex
	run      Run // Session is empty before the first connection
	gen      int // the number of the newest connection
	shim     *lockedConn
	lease    *time.Timer
	dialed   bool // the program can run: there was a connection to its session
	ending   bool // the broker stops the program, or the run ended
	expected bool // from before the start of the broker, with a client then
	back     bool // its client came back after a start of the broker
	signaled bool // a client sent a signal
}

// wantsV2 reports if the client can use gc-run.v2.
func wantsV2(r *http.Request) bool {
	for _, h := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(h, ",") {
			if strings.TrimSpace(p) == wire.Subprotocol2 {
				return true
			}
		}
	}
	return false
}

// takeLive gives the run for a new connection. The first connection takes it
// from the RunService. status is the HTTP status when there is no run: 410 says
// that its program ran and ended.
func (s *Server) takeLive(id string) (lr *liveRun, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if lr := s.live[id]; lr != nil {
		return lr, 0
	}
	if at, ok := s.ended[id]; ok && time.Since(at) < endedMemory {
		return nil, http.StatusGone
	}
	if until, ok := s.gone[id]; ok && time.Now().Before(until) {
		return nil, http.StatusBadGateway // the client tries again
	}
	run, ok := s.runs.TakeRun(id)
	if !ok {
		return nil, http.StatusNotFound
	}
	return s.addLive(run, 0), 0
}

// addLive records a run. seen is the position of its watch. s.mu is held.
func (s *Server) addLive(run Run, seen int64) *liveRun {
	lr := &liveRun{run: run, watch: s.newRunWatch(run, seen)}
	if s.live == nil {
		s.live, s.ended = map[string]*liveRun{}, map[string]time.Time{}
	}
	s.live[run.ID] = lr
	return lr
}

// Restored takes the runs that were active before the start of the broker (see
// Manager.RestoreRuns), and the IDs of the runs whose sandbox is gone. The
// clients connect again. Call it before the first request.
func (s *Server) Restored(runs []Run, gone []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lease := orTime(s.RestoredLease, restoredLeaseTime)
	s.restored, s.lost = len(gone), len(gone)
	// The clients of these runs wait. An update that sees a lost run starts the
	// old version again, which can find the sandbox.
	s.gone = map[string]time.Time{}
	for _, id := range gone {
		s.gone[id] = time.Now().Add(lease)
	}
	for _, run := range runs {
		lr := s.addLive(run, -1)
		lr.dialed = true
		if run.State == runStopping {
			s.terminate(lr, "the last broker did not complete its stop", nil)
			continue
		}
		if run.State == "" {
			lr.expected = true
			s.restored++
		}
		s.startLease(lr, lease)
	}
}

// stopping reports if the broker stops.
func (s *Server) stopping() bool {
	select {
	case <-s.Stopping:
		return true
	default:
		return false
	}
}

// startLease stops the program when no client comes in d. lr.attach is held, or
// the run is not known to a client yet: a client that connects at the same time
// must not get the lease of the connection before it.
func (s *Server) startLease(lr *liveRun, d time.Duration) {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	if lr.ending || lr.shim != nil || s.stopping() {
		return
	}
	if lr.lease != nil {
		lr.lease.Stop()
	}
	gen := lr.gen
	// after calls f with lr.attach held, when no client came until then.
	after := func(d time.Duration, f func()) *time.Timer {
		return time.AfterFunc(d, func() {
			// A client that connects now has the lock, and then the run.
			lr.attach.Lock()
			defer lr.attach.Unlock()
			lr.mu.Lock()
			again := lr.gen != gen || lr.ending
			lr.mu.Unlock()
			if !again && !s.stopping() {
				f()
			}
		})
	}
	began := time.Now()
	var end func()
	end = func() {
		if s.adapterReturns(lr.run.Key, began) {
			lr.mu.Lock()
			defer lr.mu.Unlock()
			lr.lease = after(d, end)
			return
		}
		s.terminate(lr, fmt.Sprintf("no client for %s", time.Since(began).Round(time.Second)), nil)
	}
	away := orTime(s.away, awayTime)
	if d <= away {
		lr.lease = after(d, end)
		return
	}
	lr.lease = after(away, func() {
		s.mu.Lock()
		waits := lr.expected && !lr.back
		s.mu.Unlock()
		// The client did not come to this version. The old version must expect it,
		// when the update goes back.
		if !waits {
			s.runs.SetState(lr.run.ID, runAway)
		}
		lr.mu.Lock()
		defer lr.mu.Unlock()
		lr.lease = after(d-away, end)
	})
}

// adapterReturns tells if the client of a run, which left at the time left, is an
// adapter that can come back. With no connection to its platform (off), nobody
// waits for the run.
func (s *Server) adapterReturns(k key.Key, left time.Time) bool {
	if k.Platform == key.PlatformLocal || k.Platform == key.PlatformMultica {
		return false
	}
	_, off := s.Platforms.Of(k).OffSince()
	return !off && time.Since(left) < orTime(s.AdapterLease, adapterLeaseTime)
}

// stream2 connects a client to its run, for the first time or again. The
// client gives the number of output bytes that it has (?stdout=N&stderr=M).
func (s *Server) stream2(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	lr, status := s.takeLive(id)
	if lr == nil {
		http.Error(w, map[int]string{http.StatusNotFound: "unknown run", http.StatusGone: "the run ended", http.StatusBadGateway: "the sandbox of the run is not there"}[status], status)
		return
	}
	lr.mu.Lock()
	ending := lr.ending
	lr.mu.Unlock()
	if ending { // a stop can hold lr.attach for some time
		http.Error(w, "the run ended", http.StatusGone)
		return
	}
	lr.attach.Lock()
	attached := false
	defer func() {
		if !attached {
			lr.attach.Unlock()
		}
	}()
	lr.mu.Lock()
	run := lr.run
	ending = lr.ending
	lr.mu.Unlock()
	if ending {
		http.Error(w, "the run ended", http.StatusGone)
		return
	}
	if run.Session == "" {
		sid, resumable, err := "", false, error(nil)
		if run.Key.Kind != key.KindProbe { // a probe is short: it runs again
			// A client that leaves now comes back to the same run.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), streamDialTime)
			defer cancel()
			sid, resumable, err = newExecdSession(ctx, s.HTTP, run.Endpoint, run.Command, true)
		}
		if err != nil || !resumable {
			// The execd of an old sandbox: the run works, but it ends with its
			// connection.
			s.mu.Lock()
			delete(s.live, id)
			s.mu.Unlock()
			s.stream1(w, r, run, sid, err)
			return
		}
		run.Session = sid
		lr.mu.Lock()
		lr.run.Session = sid
		lr.mu.Unlock()
		// Before the start of the program: the next broker must know the run.
		s.runs.SetSession(id, sid)
		if r.Context().Err() != nil {
			s.keepWaiting(lr) // no program starts for a client that is gone
			return
		}
	} else {
		known, ok, err := s.runs.AttachRun(r.Context(), id)
		if err != nil || !ok {
			log.Printf("run %s: its sandbox has no address: %v", id, err)
			http.Error(w, "the sandbox of the run does not answer", http.StatusBadGateway)
			return
		}
		run.Endpoint = known.Endpoint
	}

	lr.mu.Lock()
	lr.dialed = true
	lr.run.Endpoint = run.Endpoint // for a stop while OpenSandbox does not answer
	lr.mu.Unlock()
	execd, hello, err := dialStream(run, r.URL.Query().Get("stdout"), r.URL.Query().Get("stderr"))
	if errors.Is(err, errSessionGone) {
		s.terminate(lr, err.Error(), err)
		http.Error(w, err.Error(), http.StatusGone)
		return
	}
	if err != nil {
		log.Printf("run %s: execd: %v", id, err)
		s.keepWaiting(lr)
		http.Error(w, "execd: "+err.Error(), http.StatusBadGateway)
		return
	}
	sc, err := upgrader2.Upgrade(w, r)
	if err != nil {
		execd.Close()
		s.keepWaiting(lr)
		return
	}
	shim := &lockedConn{Conn: sc}
	lr.mu.Lock()
	if lr.gen == 0 {
		lr.watch.beginTrial()
	}
	lr.gen++
	gen := lr.gen
	oldShim := lr.shim
	lr.shim = shim
	if lr.lease != nil {
		lr.lease.Stop()
		lr.lease = nil
	}
	lr.mu.Unlock()
	if oldShim != nil {
		oldShim.Close()
	}
	attached = true
	s.runs.SetState(id, "")
	lr.attach.Unlock()
	if gen > 1 || lr.watch.restored {
		s.cameBack(lr)
		log.Printf("run %s: its client is back (stdout %d, stderr %d)", id, hello.Stdout, hello.Stderr)
	}
	s.relay2(lr, gen, shim, execd, hello)
}

// cameBack counts a run from before the start of the broker, one time.
func (s *Server) cameBack(lr *liveRun) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if lr.expected && !lr.back {
		lr.back = true
		s.back++
	}
}

// keepWaiting starts the lease of a run that has no client and no lease.
func (s *Server) keepWaiting(lr *liveRun) {
	lr.mu.Lock()
	need := lr.shim == nil && lr.lease == nil
	lr.mu.Unlock()
	if need {
		s.startLease(lr, orTime(s.Lease, leaseTime))
	}
}

// relay2 passes the frames of one connection. The run continues after it,
// except when the client confirmed the exit.
func (s *Server) relay2(lr *liveRun, gen int, shim, execd *lockedConn, hello wire.StreamFrame) {
	defer shim.Close()
	defer execd.Close()
	b, _ := json.Marshal(hello)
	_ = shim.write(ws.TextMessage, b)

	exited := make(chan struct{}) // the client can have the exit
	acked := make(chan struct{})  // the client has it
	shimDone := make(chan struct{})
	go func() {
		defer close(shimDone)
		for {
			mt, b, err := shim.ReadMessage()
			if err != nil {
				select {
				case <-acked: // execd closes the connection
				default:
					execd.Close()
				}
				return
			}
			var f wire.TextFrame
			isText := mt == ws.TextMessage && json.Unmarshal(b, &f) == nil
			isAck := isText && f.Type == "exit_ack"
			if isText && f.Type == "signal" {
				lr.mu.Lock()
				lr.signaled = true
				lr.mu.Unlock()
			}
			if err := execd.write(mt, b); err != nil {
				return
			}
			if isAck {
				select {
				case <-exited:
					close(acked)
					time.AfterFunc(killGrace, func() { execd.Close() })
					_, _, _ = shim.ReadMessage() // until the client leaves
					return
				default:
				}
			}
		}
	}()

	code := (*int)(nil)
	stdout, stderr := hello.Stdout, hello.Stderr
	lr.watch.start(stdout, stderr)
	for {
		mt, b, err := execd.ReadMessage()
		if err != nil {
			break
		}
		if mt == ws.BinaryMessage && len(b) > 0 {
			_ = shim.write(mt, b)
			pos := &stdout
			if b[0] == wire.Stderr {
				pos = &stderr
			}
			reason := lr.watch.feed(b[0], *pos, b[1:])
			*pos += int64(len(b) - 1)
			if reason != "" {
				_ = shim.write(ws.BinaryMessage, append([]byte{wire.Stderr}, []byte(reason+"\n")...))
				_ = shim.write(ws.TextMessage, textFrame(wire.TextFrame{Type: "error", Code: "CACHE_THRASH", Error: reason}))
				s.terminate(lr, reason, nil)
			}
			continue
		}
		var f wire.TextFrame
		if json.Unmarshal(b, &f) == nil && f.Type == "exit" {
			c := 0
			if f.ExitCode != nil {
				c = *f.ExitCode
			}
			if code == nil {
				close(exited)
			}
			code = &c
			if lf := lr.watch.limit(c != 0); lf != nil {
				_ = shim.write(ws.TextMessage, lf)
			}
		}
		_ = shim.write(mt, b)
	}

	lr.mu.Lock()
	ending := lr.ending
	lr.mu.Unlock()
	if ending {
		// The client got an error frame. It leaves.
		select {
		case <-shimDone:
		case <-time.After(stopLeave):
		}
		return
	}
	_ = shim.Close()
	<-shimDone
	// A client that connects again at this time has the run.
	lr.attach.Lock()
	defer lr.attach.Unlock()
	lr.mu.Lock()
	newest, signaled := lr.gen == gen, lr.signaled
	if newest {
		lr.shim = nil
	}
	lr.mu.Unlock()
	if !newest {
		return
	}
	select {
	case <-acked:
		s.finish(lr, code, false)
	default:
		if signaled {
			// Multica kills a shim some seconds after its signal. Nobody comes back
			// for the run.
			s.terminate(lr, "its client sent a signal and left", nil)
			return
		}
		log.Printf("run %s: its client is not connected", lr.run.ID)
		s.startLease(lr, orTime(s.Lease, leaseTime))
	}
}

// terminate stops the program of a run and ends the run, in the background. It
// gives false when that happens already. gone says that there is no program.
func (s *Server) terminate(lr *liveRun, reason string, gone error) bool {
	lr.mu.Lock()
	if lr.ending {
		lr.mu.Unlock()
		return false
	}
	lr.ending = true
	if lr.lease != nil {
		lr.lease.Stop()
	}
	lr.mu.Unlock()
	go func() {
		// A client that connects now has its connection to the program first.
		lr.attach.Lock()
		defer lr.attach.Unlock()
		lr.mu.Lock()
		run := lr.run
		if !lr.dialed {
			gone = errors.New("the program did not start")
		}
		lr.mu.Unlock()
		s.runs.SetState(run.ID, runStopping)
		if gone != nil {
			log.Printf("run %s: %s", run.ID, reason)
			s.finish(lr, nil, true)
			return
		}
		code, cut, err := s.stopProgram(run, reason)
		if err != nil {
			log.Printf("run %s: the program did not report its end: %v", run.ID, err)
		}
		s.finish(lr, code, cut)
	}()
	return true
}

// stopProgram takes the session of a run, and stops its program as v1 does:
// SIGTERM, then SIGKILL. cut says that the program did not end alone.
func (s *Server) stopProgram(run Run, reason string) (code *int, cut bool, err error) {
	execd, hello, err := s.dialToStop(run)
	if err != nil {
		return nil, true, err
	}
	defer execd.Close()
	exit := make(chan *int, 1)
	go func() {
		defer close(exit)
		// The program must not wait for room for its output.
		ack := func() {
			b, _ := json.Marshal(wire.StreamFrame{Type: "ack", Stdout: hello.Stdout, Stderr: hello.Stderr})
			_ = execd.write(ws.TextMessage, b)
		}
		ack()
		for {
			mt, b, err := execd.ReadMessage()
			if err != nil {
				return
			}
			if mt == ws.BinaryMessage && len(b) > 0 {
				if b[0] == wire.Stderr {
					hello.Stderr += int64(len(b) - 1)
				} else {
					hello.Stdout += int64(len(b) - 1)
				}
				ack()
				continue
			}
			var f wire.TextFrame
			if json.Unmarshal(b, &f) == nil && f.Type == "exit" {
				_ = execd.write(ws.TextMessage, []byte(`{"type":"exit_ack"}`))
				_ = execd.SetReadDeadline(time.Now().Add(exitLook))
				_, _, _ = execd.ReadMessage() // execd closes the connection
				if f.ExitCode == nil {
					f.ExitCode = new(int)
				}
				exit <- f.ExitCode
				return
			}
		}
	}()
	for _, step := range []struct {
		signal string
		wait   time.Duration
	}{{"", exitLook}, {"SIGTERM", s.KillWait}, {"SIGKILL", killGrace}} {
		if step.signal != "" {
			cut = true
			log.Printf("run %s: %s; sending %s", run.ID, reason, step.signal)
			_ = execd.write(ws.TextMessage, textFrame(wire.TextFrame{Type: "signal", Signal: step.signal}))
		}
		select {
		case c, ok := <-exit:
			if !ok {
				return nil, cut, errors.New("execd closed the connection")
			}
			return c, cut, nil
		case <-time.After(step.wait):
		}
	}
	return nil, true, errors.New("no exit after SIGKILL")
}

// dialToStop connects to the program of a run. OpenSandbox can be away for some
// seconds: then the last address is used, and it tries again.
func (s *Server) dialToStop(run Run) (*lockedConn, wire.StreamFrame, error) {
	ctx, cancel := context.WithTimeout(context.Background(), orTime(s.stopAddress, stopAddressTime))
	defer cancel()
	for {
		known, ok, err := s.runs.AttachRun(ctx, run.ID)
		var api *apiError
		switch {
		case err == nil && !ok:
			return nil, wire.StreamFrame{}, errors.New("the run ended")
		case errors.As(err, &api) && api.Status == http.StatusNotFound:
			return nil, wire.StreamFrame{}, fmt.Errorf("its sandbox is gone: %w", err)
		case err == nil:
			run.Endpoint = known.Endpoint
		}
		if run.Endpoint.Addr != "" {
			var execd *lockedConn
			var hello wire.StreamFrame
			if execd, hello, err = dialStream(run, "-1", "-1"); err == nil || errors.Is(err, errSessionGone) {
				return execd, hello, err
			}
		}
		select {
		case <-ctx.Done():
			return nil, wire.StreamFrame{}, fmt.Errorf("its sandbox does not answer: %w", err)
		case <-time.After(time.Second):
		}
	}
}

// finish ends a run, one time.
func (s *Server) finish(lr *liveRun, code *int, cut bool) {
	lr.mu.Lock()
	cancelled := lr.signaled || lr.ending || cut
	lr.ending = true
	run := lr.run
	lr.mu.Unlock()
	s.mu.Lock()
	if s.live[run.ID] != lr {
		s.mu.Unlock()
		return
	}
	delete(s.live, run.ID)
	if lr.expected && !lr.back {
		s.lost++
	}
	for id, at := range s.ended {
		if time.Since(at) > endedMemory {
			delete(s.ended, id)
		}
	}
	s.ended[run.ID] = time.Now()
	s.mu.Unlock()

	lr.watch.limit(code != nil && *code != 0)
	lr.watch.endTrial(code, cancelled)
	if code == nil {
		s.noExit(run)
	}
	if s.OnRunEnd != nil {
		c := -1
		if code != nil && (*code != 0 || !cut) {
			c = *code
		}
		s.OnRunEnd(run.Key, run.Program, c)
	}
	s.runs.EndRun(run.ID)
}

// stopLive is StopRun for a run with a v2 stream.
func (s *Server) stopLive(lr *liveRun) bool {
	lr.mu.Lock()
	shim := lr.shim
	started := lr.run.Session != ""
	lr.mu.Unlock()
	if started {
		s.cameBack(lr) // the owner stops it: it is not lost
	}
	if !started || !s.terminate(lr, "the owner stopped the run", nil) {
		return false
	}
	if shim != nil {
		_ = shim.write(ws.TextMessage, ownerStopped)
	}
	return true
}

// newExecdSession makes a session for command. Nothing runs before a client
// connects to it. With resumable, an execd that can do it gives a session for
// dialStream; an old execd gives a normal one.
func newExecdSession(ctx context.Context, hc *http.Client, ep Endpoint, command string, resumable bool) (id string, canResume bool, err error) {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	rb := map[string]any{"cwd": sandboxHome, "command": command}
	if resumable {
		rb["resumable"] = true
	}
	body, _ := json.Marshal(rb)
	rq, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.HTTPURL("/pty"), bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	for k, v := range ep.Header {
		rq.Header[k] = v
	}
	rq.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(rq)
	if err != nil {
		return "", false, err
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", false, fmt.Errorf("POST /pty: HTTP %d: %s", resp.StatusCode, safetext.Body(b))
	}
	var sr struct {
		SessionID string `json:"session_id"`
		Resumable bool   `json:"resumable"`
	}
	if err := json.Unmarshal(b, &sr); err != nil || sr.SessionID == "" {
		return "", false, fmt.Errorf("POST /pty: no session_id in %q", safetext.Body(b))
	}
	return sr.SessionID, sr.Resumable, nil
}

// streamDialTime bounds the connection to a session and its first frame.
const streamDialTime = 30 * time.Second

// dialStream connects to the session of a run, from an output position. The
// first connection starts the program. hello is the first frame of execd.
func dialStream(run Run, stdout, stderr string) (c *lockedConn, hello wire.StreamFrame, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), streamDialTime)
	defer cancel()
	q := url.Values{}
	for name, v := range map[string]string{"stdout": stdout, "stderr": stderr} {
		n, _ := strconv.ParseInt(v, 10, 64)
		q.Set(name, strconv.FormatInt(n, 10))
	}
	d := ws.Dialer{Subprotocols: []string{execdSubprotocol}, HandshakeTimeout: streamDialTime}
	ec, resp, err := d.DialContext(ctx, run.Endpoint.WSURL("/pty/"+url.PathEscape(run.Session)+"/stream?"+q.Encode()), run.Endpoint.Header.Clone())
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return nil, hello, errSessionGone
		}
		return nil, hello, fmt.Errorf("execd stream: %w", err)
	}
	_ = ec.SetReadDeadline(time.Now().Add(streamDialTime))
	_, b, err := ec.ReadMessage()
	if err == nil {
		err = json.Unmarshal(b, &hello)
	}
	if err == nil && hello.Type != "connected" {
		var f wire.TextFrame
		_ = json.Unmarshal(b, &f)
		err = fmt.Errorf("%s: %s", f.Code, f.Error)
		if f.Code == "START_FAILED" {
			err = fmt.Errorf("%w (%s)", errSessionGone, f.Error)
		}
	}
	if err != nil {
		ec.Close()
		return nil, hello, fmt.Errorf("execd stream: %w", err)
	}
	_ = ec.SetReadDeadline(time.Time{})
	return &lockedConn{Conn: ec}, hello, nil
}

// runWatch reads the output of a run for its usage, its limit and the cache
// guard. A position lets it skip output that it has already.
type runWatch struct {
	s        *Server
	run      Run
	restored bool // it does not have the output from before the broker start

	mu                           sync.Mutex
	usage                        *RateLimitWatcher
	guard                        *CacheGuard
	lines                        lineScanner // for the steps
	step                         string      // the last one
	seen                         [2]int64    // stdout and stderr; -1: from the first connection
	tripped                      bool
	limitDone                    bool
	limitFrame                   []byte
	trial                        *trialCount
	output, structured, answered bool
}

func (s *Server) newRunWatch(run Run, seen int64) *runWatch {
	w := &runWatch{s: s, run: run, restored: seen < 0, seen: [2]int64{seen, seen}, lines: lineScanner{maxLineBytes: stepLineMax}}
	w.lines.overflow = w.restored // the first bytes can be the end of a line
	if run.Program == "" || run.Program == wire.ProgramClaude {
		w.guard = NewCacheGuard(s.CacheGuard)
	}
	w.usage = NewRateLimitWatcher(run.Program, func(v *UsageView) {
		if s.OnUsage != nil {
			prog, ok := wire.ProgramOf(run.Program)
			if !ok {
				prog = run.Program
			}
			s.OnUsage(prog, v)
		}
	})
	return w
}

// start gives the position of a connection to a watch that has none.
func (w *runWatch) start(stdout, stderr int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, pos := range []int64{stdout, stderr} {
		if w.seen[i] < 0 {
			w.seen[i] = pos
		}
	}
}

// feed takes output that starts at pos. The result is the reason of the cache
// guard to stop the run, one time.
func (w *runWatch) feed(kind byte, pos int64, b []byte) (stop string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := &w.seen[0]
	if kind == wire.Stderr {
		seen = &w.seen[1]
	}
	if end := pos + int64(len(b)); end <= *seen || w.tripped {
		return ""
	} else if pos < *seen {
		b = b[*seen-pos:]
	}
	*seen = pos + int64(len(b))
	if kind == wire.Stderr {
		w.usage.FeedStderr(b)
		return ""
	}
	w.usage.FeedStdout(b)
	w.output = w.output || len(b) > 0
	if w.s.OnStep != nil || w.trial != nil {
		w.lines.feed(b, w.stepOf)
	}
	if w.guard == nil {
		return ""
	}
	reason := w.guard.Feed(b)
	if reason != "" {
		w.tripped = true
		log.Printf("run %s of key %s: %s", w.run.ID, w.run.KeyID, reason)
	}
	return reason
}

// stepOf tells the page what the agent does now. w.mu is held.
func (w *runWatch) stepOf(line []byte) {
	w.answerLine(line)
	if w.s.OnStep == nil {
		return
	}
	if step := agentstep.Of(line, stepMax); step != "" && step != w.step {
		w.step = step
		w.s.OnStep(w.run.ID, step)
	}
}

// limit records a run that stopped at a usage limit, one time. It gives the
// "limit" frame for the caller, or nil. failed: the exit code is not 0.
func (w *runWatch) limit(failed bool) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.limitDone || w.tripped {
		return w.limitFrame
	}
	w.usage.Flush()
	hit, reason, resets, resultIsErr := w.usage.QuotaHit()
	if !hit || !(resultIsErr || failed) {
		return nil
	}
	w.limitDone = true
	if w.s.OnRunQuotaHit != nil {
		go w.s.OnRunQuotaHit(w.run, reason, resets)
	}
	if w.s.Limits == nil {
		return nil
	}
	prog, _ := wire.ProgramOf(w.run.Program)
	hitLimit := w.s.Limits.Hit
	if w.run.NoWait {
		hitLimit = w.s.Limits.HitNoWait
	}
	b := hitLimit(w.run.Key, prog, reason, resets)
	w.limitFrame = textFrame(wire.TextFrame{Type: "limit", Data: b.Until.UTC().Format(time.RFC3339), Error: b.Reason, Guess: b.Guess})
	return w.limitFrame
}
