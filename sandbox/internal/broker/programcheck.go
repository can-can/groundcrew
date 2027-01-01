package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// The daily check: one time each day the broker makes a sandbox from the
// sandbox image and asks each program for its version. A result that is not
// good shows a broken image, a broken OpenSandbox, or a program that does not
// start, before a task finds it. The check uses no sign-in and no network.

// MetaCheck marks the sandbox of a daily check.
const MetaCheck = "gc.check"

const (
	programCheckEvery = 24 * time.Hour
	// programCheckTime bounds one check, the sandbox start included.
	programCheckTime = 5 * time.Minute
	programCheckMark = "GCCHECK"
)

// programCheckRetry is the time until the next try after the first, the second
// and each later failed check.
var programCheckRetry = []time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour}

// checkPrograms are the programs of the check, in the order of the page.
var checkPrograms = []string{wire.ProgramClaude, wire.ProgramCodex, wire.ProgramAgy, wire.ProgramGrok}

// programCheckCommand prints one line for each program:
// "GCCHECK OK <program> <first line of the version>" or
// "GCCHECK FAIL <program> <last line of the output>".
func programCheckCommand() string {
	return `for p in ` + strings.Join(checkPrograms, " ") + `; do ` +
		`if v=$(timeout 30 "$p" --version 2>&1); then ` +
		`echo "` + programCheckMark + ` OK $p $(printf '%s\n' "$v" | head -n 1)"; else ` +
		`echo "` + programCheckMark + ` FAIL $p $(printf '%s\n' "$v" | tail -n 1)"; fi; done`
}

// ProgramCheckResult is the result of one program.
type ProgramCheckResult struct {
	Program string `json:"program"`
	OK      bool   `json:"ok"`
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

// ProgramCheckView is the last daily check, for the portal.
type ProgramCheckView struct {
	// At is the time of the last check (zero: no check yet).
	At      time.Time `json:"at"`
	Running bool      `json:"running"`
	// Image is the revision of the sandbox image of the last check.
	Image string `json:"image,omitempty"`
	// Error is set when the check itself failed (no sandbox, no answer).
	Error    string               `json:"error,omitempty"`
	Programs []ProgramCheckResult `json:"programs"`
	// Missing are the programs that the install could not get. They are no fault
	// of the sandbox, and Programs does not have them.
	Missing []string `json:"missing,omitempty"`
}

// faults gives what is wrong for the programs of the first run. No entry: the
// sandbox is good for the first run.
func (v ProgramCheckView) faults() []string {
	if v.Error != "" {
		return []string{v.Error}
	}
	var out []string
	for _, p := range firstRunPrograms {
		i := slices.IndexFunc(v.Programs, func(r ProgramCheckResult) bool { return r.Program == p })
		switch {
		case i < 0 && slices.Contains(v.Missing, p):
		case i < 0:
			out = append(out, p+": no answer")
		case !v.Programs[i].OK:
			out = append(out, p+": "+v.Programs[i].Error)
		}
	}
	return out
}

// ProgramCheck does the daily check and keeps its last result.
type ProgramCheck struct {
	M    *Manager
	HTTP *http.Client
	// File keeps the last result through a broker restart ("" keeps no file).
	File string
	Now  func() time.Time
	// Locked tells that the secret store is locked: no sandbox can start (nil: it is open).
	Locked func() bool

	startPause time.Duration // test hook; default 1 second

	mu     sync.Mutex
	loaded bool
	closed bool // the broker ends; no more write of File
	view   ProgramCheckView
	// failures is the number of failed checks in a row since the start of
	// the broker.
	failures int
}

// stale tells if v is the result of a different sandbox image than the one that
// the broker has. A result with no revision is stale.
func (c *ProgramCheck) stale(v ProgramCheckView) bool {
	return !v.At.IsZero() && v.Image != c.M.imageSpec()
}

// can tells if a sandbox can start: the image is there, and the secret store is open.
func (c *ProgramCheck) can() bool {
	return c.M.ready("") == nil && (c.Locked == nil || !c.Locked())
}

// due tells if it is time for a check: there is no result for this image, the
// last check is one day old, or it failed and the time for the next try came.
func (c *ProgramCheck) due() bool {
	if !c.can() {
		return false
	}
	c.mu.Lock()
	c.load()
	v, n := c.view, c.failures
	c.mu.Unlock()
	if v.At.IsZero() || c.stale(v) {
		return true
	}
	every := programCheckEvery
	if len(v.faults()) > 0 {
		every = programCheckRetry[min(max(n, 1), len(programCheckRetry))-1]
	}
	return c.now().Sub(v.At) >= every
}

func (c *ProgramCheck) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// load reads the file once. Call it with c.mu held.
func (c *ProgramCheck) load() {
	if c.loaded {
		return
	}
	c.loaded = true
	if c.File != "" {
		if b, err := os.ReadFile(c.File); err == nil {
			_ = json.Unmarshal(b, &c.view)
		}
	}
	c.view.Running = false
	if c.view.Programs == nil {
		c.view.Programs = []ProgramCheckResult{}
	}
}

// View gives the last check.
func (c *ProgramCheck) View() ProgramCheckView {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	return c.view
}

// begin marks that a check runs. It returns false when one runs already, or when
// no sandbox can start yet.
func (c *ProgramCheck) begin() bool {
	if !c.can() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	if c.view.Running {
		return false
	}
	c.view.Running = true
	return true
}

// Start starts one check in the background. It returns false when a check
// runs already. View shows Running from the moment Start returns.
func (c *ProgramCheck) Start(ctx context.Context) bool {
	if !c.begin() {
		return false
	}
	go c.check(ctx)
	return true
}

// Check does one check now. It returns false when a check runs already.
func (c *ProgramCheck) Check(ctx context.Context) bool {
	if !c.begin() {
		return false
	}
	c.check(ctx)
	return true
}

// check does the check that begin marked.
func (c *ProgramCheck) check(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, programCheckTime)
	res, err := c.run(cctx)
	cancel()

	c.mu.Lock()
	if ctx.Err() != nil || c.closed {
		// The stop of the broker cut the check: this is not a result. The next
		// broker does the check again.
		c.view.Running = false
		c.mu.Unlock()
		return
	}
	c.view = c.result(res, err)
	v := c.view
	if len(v.faults()) > 0 {
		c.failures++
	} else {
		c.failures = 0
	}
	c.save(v) // c.mu is held, so that Close waits for the write
	c.mu.Unlock()
	var bad []string
	for _, r := range v.Programs {
		if !r.OK {
			bad = append(bad, r.Program+": "+r.Error)
		}
	}
	switch {
	case err != nil:
		log.Printf("daily check: FAIL: %v", err)
	case len(bad) > 0:
		log.Printf("daily check: %d of %d programs did not answer: %s", len(bad), len(v.Programs), strings.Join(bad, "; "))
	default:
		log.Printf("daily check: %d programs ok", len(v.Programs))
	}
}

// result gives the view of a check that ended.
func (c *ProgramCheck) result(res []ProgramCheckResult, err error) ProgramCheckView {
	v := ProgramCheckView{At: c.now().UTC(), Image: c.M.imageSpec(), Programs: []ProgramCheckResult{}}
	var missing []string
	if c.M.Missing != nil {
		missing = c.M.Missing()
	}
	for _, r := range res {
		if !r.OK && slices.Contains(missing, r.Program) {
			v.Missing = append(v.Missing, r.Program)
			continue
		}
		v.Programs = append(v.Programs, r)
	}
	if err != nil {
		v.Error = err.Error()
	}
	return v
}

func (c *ProgramCheck) save(v ProgramCheckView) {
	if c.File == "" {
		return
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(c.File), 0o700); err != nil {
		log.Printf("daily check: %v", err)
		return
	}
	tmp := c.File + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("daily check: %v", err)
		return
	}
	if err := os.Rename(tmp, c.File); err != nil {
		log.Printf("daily check: %v", err)
	}
}

// deleteOld deletes each check sandbox of this broker instance. A check
// sandbox that is there at the start of a check is from a broker that stopped.
func (c *ProgramCheck) deleteOld(ctx context.Context) {
	list, err := c.M.sb.List(ctx)
	if err != nil {
		return
	}
	for _, si := range list {
		if si.Metadata[MetaCheck] == "" || si.Metadata[MetaInstance] != c.M.cfg.Instance {
			continue
		}
		if si.State == "Terminating" || si.State == "Terminated" {
			continue
		}
		if err := c.M.deleteSandbox(ctx, si.ID); err != nil {
			log.Printf("daily check: delete the old check sandbox %s: %v", si.ID, err)
		}
	}
}

// run makes the check sandbox, runs the command, and deletes the sandbox.
func (c *ProgramCheck) run(ctx context.Context) ([]ProgramCheckResult, error) {
	c.deleteOld(ctx)
	id, err := c.M.sb.Create(ctx, CreateSpec{
		Image:         c.M.cfg.Image,
		Env:           map[string]string{},
		Metadata:      map[string]string{MetaInstance: c.M.cfg.Instance, MetaCheck: "1"},
		NetworkPolicy: &NetworkPolicy{DefaultAction: "deny", Egress: []NetworkRule{}},
		CPU:           c.M.cfg.CPU,
		Memory:        c.M.cfg.Memory,
	})
	if err != nil {
		return nil, fmt.Errorf("the check sandbox did not start: %w", err)
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := c.M.deleteSandbox(dctx, id); err != nil {
			log.Printf("daily check: delete the check sandbox %s: %v (the next check tries again)", id, err)
		}
	}()

	conn, err := c.start(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("the check command did not start: %w", err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	var out []byte
	for {
		mt, b, err := conn.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return parseProgramCheck(out), errors.New("the check did not end in time")
			}
			return parseProgramCheck(out), errors.New("the connection to the check sandbox closed")
		}
		switch mt {
		case ws.BinaryMessage:
			var chunk []byte
			switch {
			case len(b) > 1 && (b[0] == wire.Stdout || b[0] == wire.Stderr):
				chunk = b[1:]
			case len(b) > 9 && b[0] == wire.Replay:
				chunk = b[9:]
			}
			if len(out)+len(chunk) <= 64<<10 {
				out = append(out, chunk...)
			}
		case ws.TextMessage:
			var f wire.TextFrame
			if json.Unmarshal(b, &f) == nil && f.Type == "exit" {
				return parseProgramCheck(out), nil
			}
		}
	}
}

// start runs the check command. execd in a new sandbox can still be
// starting, so it tries for a short time.
func (c *ProgramCheck) start(ctx context.Context, id string) (*ws.Conn, error) {
	pause := c.startPause
	if pause <= 0 {
		pause = time.Second
	}
	var err error
	for i := range 30 {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(pause):
			}
		}
		var ep Endpoint
		if ep, err = c.M.sb.ExecdEndpoint(ctx, id); err != nil {
			continue
		}
		var conn *ws.Conn
		if conn, err = dialExecdSession(ctx, c.HTTP, ep, programCheckCommand(), false); err == nil {
			return conn, nil
		}
	}
	return nil, err
}

// parseProgramCheck reads the lines of programCheckCommand. A program with
// no line gets the result "no answer".
func parseProgramCheck(out []byte) []ProgramCheckResult {
	got := map[string]ProgramCheckResult{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.SplitN(strings.TrimSpace(line), " ", 4)
		if len(f) < 3 || f[0] != programCheckMark {
			continue
		}
		text := ""
		if len(f) == 4 {
			text = strings.TrimSpace(f[3])
		}
		if len(text) > 160 {
			text = text[:160]
		}
		r := ProgramCheckResult{Program: f[2], OK: f[1] == "OK"}
		if r.OK {
			r.Version = text
		} else {
			r.Error = text
			if r.Error == "" {
				r.Error = "the program did not start"
			}
		}
		got[r.Program] = r
	}
	res := make([]ProgramCheckResult, 0, len(checkPrograms))
	for _, p := range checkPrograms {
		r, ok := got[p]
		if !ok {
			r = ProgramCheckResult{Program: p, Error: "no answer"}
		}
		res = append(res, r)
	}
	return res
}

// Run does each check that is due, until ctx ends. The first look is one minute
// after the start of the broker. A new sandbox image gets its check at once.
func (c *ProgramCheck) Run(ctx context.Context) {
	if c.stale(c.View()) {
		c.Check(ctx)
	}
	t := time.NewTimer(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if c.due() {
			c.Check(ctx)
		}
		t.Reset(time.Minute)
	}
}

// Close is for the end of the broker: after it, no check writes the file. It does
// not wait for a check, which can need a minute to delete its sandbox.
func (c *ProgramCheck) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
}
