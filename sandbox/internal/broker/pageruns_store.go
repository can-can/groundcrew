package broker

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/localrun"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The history file keeps the last tasks of the page, so that they are there
// after a start of the broker.

// pageLinesSaved is how many of the last output lines of a task the history
// file keeps, and pageBytesSaved is the most bytes of them. So the output of all
// tasks in the file has a size of about 3 MB at most.
const (
	pageLinesSaved = 200
	pageBytesSaved = 64 << 10
)

// lastOutput gives v with only the output lines that the history file keeps.
func lastOutput(v PageRunView) PageRunView {
	i, size := len(v.Output), 0
	for i > 0 && len(v.Output)-i < pageLinesSaved && size+len(v.Output[i-1]) <= pageBytesSaved {
		i--
		size += len(v.Output[i])
	}
	v.Output, v.FirstLine = v.Output[i:], v.FirstLine+i
	return v
}

// taskHistory is the history file.
type taskHistory struct {
	Tasks []PageRunView `json:"tasks"` // the oldest start first
	// Lost are the IDs of the tasks that are not active and whose old sandbox
	// is not deleted yet. A task that is active in the file is lost also.
	Lost []string `json:"lost,omitempty"`
	// Active has the runs of the active tasks. The next broker can continue
	// them (see pageruns_resume.go).
	Active map[string]activeRun `json:"active,omitempty"`
}

// load reads the history file once, at the first use. p.mu is held.
func (p *PageRuns) load() {
	if p.loaded {
		return
	}
	p.loaded = true
	if p.File == "" {
		return
	}
	var h taskHistory
	b, err := os.ReadFile(p.File)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(b, &h)
	}
	if err != nil {
		setAside(p.File, err, p.logf)
		return
	}
	// The time of the last write is the best time for the end of a task that
	// was active.
	written := p.now()
	if st, err := os.Stat(p.File); err == nil {
		written = st.ModTime()
	}
	for _, v := range h.Tasks {
		lost := slices.Contains(h.Lost, v.Task)
		active, continues := h.Active[v.Task]
		continues = continues && v.State == "running" && p.Continues != nil && p.Continues(active.RunID)
		if v.State == "running" && !continues {
			v.State, v.Error, lost = "failed", "The broker stopped.", true
		}
		if v.Program == wire.ProgramClaude && !lost {
			// Without its own config folder, the task is from an older broker.
			_, config := localrun.TaskFolders(p.WorkRoot, v.Program, v.Task)
			_, err := os.Lstat(config)
			lost = errors.Is(err, fs.ErrNotExist)
		}
		if v.Ended.IsZero() && !continues {
			v.Ended = written
			if v.Ended.Before(v.Started) {
				v.Ended = v.Started
			}
		}
		v.Runs = max(v.Runs, 1)
		r := &pageRun{lost: lost}
		// Lines does not count a line that had no end at the write, so
		// FirstLine gives the numbers.
		if v.FirstLine <= 0 {
			v.FirstLine = max(v.Lines, len(v.Output)) - len(v.Output) + 1
		}
		v = lastOutput(v)
		r.out.dropped = v.FirstLine - 1
		for _, l := range v.Output {
			r.out.push(l)
		}
		v.Output, v.FirstLine, v.Lines, v.Seconds, v.Stopping = nil, 0, 0, 0, false
		r.view = v
		p.runs = append(p.runs, r)
		if continues {
			p.resume(r, active)
		}
	}
	p.drop()
}

// setAside gives a state file that cannot be read the name <file>.bad, so that
// the next write does not destroy it. It writes one line to the log.
func setAside(file string, cause error, logf func(format string, args ...any)) {
	if err := os.Rename(file, file+".bad"); err != nil {
		logf("the file %s is not used (%v), and it did not get the name %s.bad: %v", file, cause, file, err)
		return
	}
	logf("the file %s is not used (%v); it has the name %s.bad now", file, cause, file)
}

// save writes the history file. p.mu is not held: a slow disk does not stop a
// view. One write at a time takes its data, so an old state never replaces a
// newer one.
func (p *PageRuns) save() {
	if p.File == "" {
		return
	}
	p.saveMu.Lock()
	defer p.saveMu.Unlock()
	p.mu.Lock()
	h := taskHistory{Tasks: []PageRunView{}}
	h.Active = map[string]activeRun{}
	saved := map[*pageRun]activeRun{}
	for _, r := range p.runs {
		v := p.viewOf(r, 0)
		if r.active() && r.runID != "" {
			// The next broker gets the output from the end of the last
			// complete line on.
			a := activeRun{RunID: r.runID}
			v.Output, v.FirstLine, v.Lines, a.Stdout, a.Stderr = r.out.complete()
			h.Active[v.Task], saved[r] = a, a
		}
		v = lastOutput(v)
		h.Tasks = append(h.Tasks, v)
		if r.lost {
			h.Lost = append(h.Lost, v.Task)
		}
	}
	p.mu.Unlock()
	if err := writeHistory(p.File, h); err != nil {
		p.logf("tasks: the history file was not written: %v", err)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for r, a := range saved {
		if r.runID == a.RunID {
			r.saved = runclient.Position{Stdout: a.Stdout, Stderr: a.Stderr}
		}
	}
}

// writeHistory replaces the file in one step.
func writeHistory(file string, h taskHistory) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// Close writes the history file one last time, with the lines of the tasks that
// are active. The broker calls it when it stops. When Ctx ended, Close first
// waits for the end of the programs, for StopWait at most.
func (p *PageRuns) Close() {
	p.mu.Lock()
	loaded := p.loaded
	p.mu.Unlock()
	// With no use of the service, the file is as it must be.
	if !loaded {
		return
	}
	if p.Ctx != nil && p.Ctx.Err() != nil {
		ended := make(chan struct{})
		go func() { p.busy.Wait(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(p.stopWait() + time.Second): // each run has its own bound
		}
	}
	p.save()
}

// logf writes a line to the log of the service.
func (p *PageRuns) logf(format string, args ...any) {
	if p.Log != nil {
		p.Log(format, args...)
		return
	}
	log.Printf(format, args...)
}
