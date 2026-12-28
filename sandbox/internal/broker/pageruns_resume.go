package broker

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/runclient"
)

// The program of a task continues in its sandbox when the broker stops. The
// history file has the ID of its run and the position of the last output line
// that is in the file. The next broker follows the run from there, so the output
// has no gap. A run that cannot continue (a sandbox with an old execd) ends with
// the broker, as before.

// activeRun is the run of an active task in the history file.
type activeRun struct {
	RunID  string `json:"run_id"`
	Stdout int64  `json:"stdout"`
	Stderr int64  `json:"stderr"`
}

// pageUnsavedMax is how much output of a run waits for the next write of the
// history file. The program waits at 8 MB (see runclient.Client.Keep).
const pageUnsavedMax = 2 << 20

// continues reports if the active run of r continues after a stop of the
// broker.
func (p *PageRuns) continues(r *pageRun) bool {
	p.mu.Lock()
	id := r.runID
	p.mu.Unlock()
	return id != "" && p.File != "" && p.Continues != nil && p.Continues(id)
}

// client gives the client for the run of r. It leaves the run at a broker stop
// when the run continues. Else it sends SIGTERM at the end of ctx.
func (p *PageRuns) client(parent, ctx context.Context, r *pageRun) (c runclient.Client, sigs chan os.Signal, stop func() bool) {
	sigs = make(chan os.Signal, 1)
	leave := make(chan struct{})
	stop = context.AfterFunc(ctx, func() {
		if parent.Err() != nil && p.continues(r) {
			close(leave)
			return
		}
		sigs <- syscall.SIGTERM
	})
	c = runclient.Client{
		URL: p.BrokerURL, Token: p.Token, Leave: leave,
		Unwanted: func() bool { return ctx.Err() != nil },
		OnStart: func(id string) {
			p.mu.Lock()
			r.runID = id
			p.mu.Unlock()
			p.save()
		},
	}
	if p.File != "" {
		c.Keep = func(pos runclient.Position) runclient.Position {
			p.mu.Lock()
			saved := r.saved
			p.mu.Unlock()
			if pos.Stdout-saved.Stdout < pageUnsavedMax && pos.Stderr-saved.Stderr < pageUnsavedMax {
				return saved
			}
			p.save()
			p.mu.Lock()
			defer p.mu.Unlock()
			return r.saved
		}
	}
	return c, sigs, stop
}

// leaves waits for the first of these: the run ended, the owner stopped it, or
// the broker stops. It gives true when the broker stops and the run continues.
func (p *PageRuns) leaves(parent, ctx context.Context, r *pageRun, done chan runResult) bool {
	select {
	case res := <-done:
		done <- res // for the caller
		return errors.Is(res.err, runclient.ErrLeft)
	case <-ctx.Done():
	}
	if parent.Err() == nil || !p.continues(r) {
		return false
	}
	select {
	case res := <-done:
		done <- res
		return errors.Is(res.err, runclient.ErrLeft)
	case <-time.After(p.stopWait()):
		return true
	}
}

// resume follows a run from before the start of the broker. p.mu is held.
func (p *PageRuns) resume(r *pageRun, a activeRun) {
	parent := p.Ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	pos := runclient.Position{Stdout: a.Stdout, Stderr: a.Stderr}
	r.cancel, r.runID, r.saved = cancel, a.RunID, pos
	out := r.out.begin()
	r.out.got = [2]int64{a.Stdout, a.Stderr}
	r.out.whole = r.out.got
	p.busy.Add(1)
	go p.do(parent, ctx, r, taskKey(r.view), nil, out, func(ctx context.Context, _ []byte, out io.Writer) (int, string, error) {
		client, sigs, stop := p.client(parent, ctx, r)
		defer stop()
		stdout, stderr := streamsOf(out)
		return pageResult(client.Resume(strings.NewReader(""), stdout, stderr, a.RunID, pos, sigs))
	})
	p.logf("tasks: the task %s continues", r.view.Task)
}

// streamsOf gives the writers for stdout and stderr. The lines of the two go to
// the same output.
func streamsOf(out io.Writer) (stdout, stderr io.Writer) {
	o, ok := out.(runOutput)
	if !ok {
		return out, out
	}
	e := o
	e.stream = 1
	return o, e
}

// complete gives the complete lines, with the numbers of the first and of the
// last one, and the output bytes that these lines have.
func (t *lineTail) complete() (out []string, first, last int, stdout, stderr int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.lines), t.dropped + 1, t.dropped + len(t.lines), t.whole[0], t.whole[1]
}
