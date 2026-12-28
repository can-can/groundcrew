package broker

import (
	"context"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// The program of a task runs in its sandbox, not in the broker. It can continue
// there after a hard stop of the broker, after the connection to the sandbox
// broke, and when a stop did not end it. A new run of the task would then start a
// second program in the same folder. So the broker (after a hard stop, the next
// one) deletes the sandbox of each such task before the task can continue. It
// does the same for a Claude task from before each task had its own config
// folder: that sandbox has the folder of all tasks.

// pageCleanPause is the time between two tries to delete a sandbox, and
// pageCleanTry bounds one try. They are variables for the tests.
var (
	pageCleanPause = 5 * time.Second
	pageCleanTry   = time.Minute
)

// lostTasks gives the keys of the tasks that are lost.
func (p *PageRuns) lostTasks() []key.Key {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	var out []key.Key
	for _, r := range p.runs {
		if r.lost {
			out = append(out, taskKey(r.view))
		}
	}
	return out
}

// CleanUp deletes the old sandbox of each task that was lost before the start of
// the broker. It tries again until all are gone or ctx ends. The broker calls it
// in the background after it knows its sandboxes.
func (p *PageRuns) CleanUp(ctx context.Context) {
	var wg sync.WaitGroup
	for _, k := range p.lostTasks() {
		wg.Go(func() { p.cleanUpTask(ctx, k) })
	}
	wg.Wait()
}

func (p *PageRuns) cleanUpTask(ctx context.Context, k key.Key) {
	for said := false; ; said = true {
		tctx, cancel := context.WithTimeout(ctx, pageCleanTry)
		err := p.DropSandboxes(tctx, k)
		cancel()
		if err == nil {
			break
		}
		if !said {
			p.logf("tasks: the old sandbox of the task %s is not deleted (%v); the broker tries again", k.TaskID, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pageCleanPause):
		}
	}
	p.mu.Lock()
	if i := p.find(k.TaskID); i >= 0 {
		p.runs[i].lost = false
	}
	p.mu.Unlock()
	p.save()
	p.logf("tasks: the old sandbox of the task %s is gone; the task can continue", k.TaskID)
}

// NoExit is for Server.OnNoExit: the active run of the task with the key k ends,
// and nobody knows if its program ended.
func (p *PageRuns) NoExit(k key.Key) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.runs {
		if r.active() && taskKey(r.view) == k {
			r.noExit = true
		}
	}
}
