package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// remotePlatform is a Platform whose program is an adapter. It is there before
// its adapter, and it stays when the adapter does not answer.
type remotePlatform struct {
	a      *Adapters
	name   string
	events eventQueue

	// From the manifest, before the first request. kinds is nil with no manifest:
	// nobody knows what the platform has, so each question is an error.
	title       string
	kinds       map[key.Kind][]adapter.Capability
	relay       [2]string // for Relay
	toolsVolume string    // for ToolsVolume ("": none)

	mu     sync.Mutex
	off    time.Time // zero: on
	conn   *adapterConn
	away   time.Time // when conn went away
	labels map[key.Key]*adapterLabel
	asking bool // for labels
}

// adapterConn is the stream of an adapter.
type adapterConn struct {
	closed chan struct{}
	news   chan struct{}
	skills chan struct{}
	calls  chan adapter.Call
	waits  map[string]*adapterWait // by the ID of the call; remotePlatform.mu is held
}

// adapterWait is a call that has no answer yet.
type adapterWait struct {
	answer chan adapter.Answer
	max    int64 // bytes of the answer
}

type adapterLabel struct {
	val    adapter.Label
	at     time.Time
	wanted bool // the page asked, and val is old
}

func (p *remotePlatform) Name() string  { return p.name }
func (p *remotePlatform) Title() string { return p.title }

func (p *remotePlatform) Has(kind key.Kind, c adapter.Capability) bool {
	return p.kinds == nil || slices.Contains(p.kinds[kind], c)
}

// On is true also while the adapter does not answer: only the adapter knows that
// the person took the platform away, and it says that with setOff.
func (p *remotePlatform) On() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.off.IsZero()
}

func (p *remotePlatform) OffSince() (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.off, !p.off.IsZero()
}

// Away tells if the adapter has no stream now, and since when.
func (p *remotePlatform) Away() (since time.Time, away bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.away, p.conn == nil
}

func (p *remotePlatform) Relay() (url, env string) {
	if !p.On() {
		return "", p.relay[1]
	}
	return p.relay[0], p.relay[1]
}

func (p *remotePlatform) ToolsVolume() string { return p.toolsVolume }

func (p *remotePlatform) offFile() string { return filepath.Join(p.a.Dir, p.name, "off") }

func (p *remotePlatform) readOff() time.Time {
	b, err := os.ReadFile(p.offFile())
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}
	}
	var at time.Time
	if err == nil {
		at, err = time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
	}
	if err != nil { // on: then nothing is deleted
		log.Printf("adapters: %s: the file off is not used: %v", p.name, err)
		return time.Time{}
	}
	return at
}

func (p *remotePlatform) setOff(off bool, now time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if off != p.off.IsZero() { // no change
		return nil
	}
	if !off {
		if err := os.Remove(p.offFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		p.off = time.Time{}
		log.Printf("adapters: %s is on", p.name)
		return nil
	}
	now = now.UTC().Truncate(time.Second)
	if err := filestore.Write(p.offFile(), []byte(now.Format(time.RFC3339)+"\n")); err != nil {
		return err
	}
	p.off = now
	log.Printf("adapters: %s is off: its sandboxes with no run for 24 hours go away", p.name)
	return nil
}

// connect makes the stream the only one of the platform: an adapter that starts
// again can come before its old connection breaks.
func (p *remotePlatform) connect() *adapterConn {
	c := &adapterConn{closed: make(chan struct{}), news: make(chan struct{}, 1), skills: make(chan struct{}, 1), calls: make(chan adapter.Call), waits: map[string]*adapterWait{}}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != nil {
		close(p.conn.closed)
	}
	p.conn = c
	p.events.mu.Lock()
	defer p.events.mu.Unlock()
	p.events.news = func() {
		select {
		case c.news <- struct{}{}:
		default: // the stream did not read the last one yet
		}
	}
	return c
}

// disconnect is false when a newer stream took the place of c.
func (p *remotePlatform) disconnect(c *adapterConn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn != c {
		return false
	}
	close(c.closed)
	p.conn, p.away = nil, time.Now().UTC()
	return true
}

func (p *remotePlatform) waiting(id string) *adapterWait {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conn == nil {
		return nil
	}
	return p.conn.waits[id]
}

// call asks the adapter. With no stream, it is errPlatformAway at once.
func (p *remotePlatform) call(ctx context.Context, method string, params, result any) error {
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	limit, w := adapterCallTime, &adapterWait{answer: make(chan adapter.Answer, 1), max: adapterAnswerMax}
	switch method {
	case adapter.TaskRunsMethod, adapter.TaskStepsMethod:
		limit, w.max = adapterReadTime, adapterReadMax
	case adapter.PageActionMethod:
		limit = adapterActTime
	case adapter.TaskToolMethod:
		limit = adapterToolTime
	}
	limit = orTime(p.a.callTime, limit)
	q := adapter.Call{ID: randomID(), Method: method, Params: b}
	p.mu.Lock()
	c := p.conn
	if c == nil {
		p.mu.Unlock()
		return errPlatformAway
	}
	c.waits[q.ID] = w
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(c.waits, q.ID)
		p.mu.Unlock()
	}()
	late := time.NewTimer(limit)
	defer late.Stop()
	select {
	case c.calls <- q:
	case <-c.closed:
		return errPlatformAway
	case <-ctx.Done():
		return ctx.Err()
	case <-late.C:
		return errPlatformAway
	}
	var a adapter.Answer
	select {
	case a = <-w.answer:
	case <-c.closed:
		return errPlatformAway
	case <-ctx.Done():
		return ctx.Err()
	case <-late.C:
		return errPlatformAway
	}
	if a.Error != "" {
		if method == adapter.TaskToolMethod && (a.Error == adapter.ErrUnsupported.Error() || a.Error == "unknown method "+adapter.TaskToolMethod) {
			return errToolUnsupported
		}
		return &adapterFault{p.title, clip(oneLine(safetext.Secrets(a.Error)), 300)}
	}
	if err := json.Unmarshal(a.Result, result); err != nil {
		return fmt.Errorf("%s: the answer to %s is not good: %w", p.title, method, err)
	}
	return nil
}

// adapterFault is an answer of an adapter that has an error.
type adapterFault struct{ title, text string }

func (e *adapterFault) Error() string { return e.title + ": " + e.text }

// forPage gives the text of the adapter to the page of a task: it can say more than
// "does not answer".
func forPage(err error) error {
	var fault *adapterFault
	if errors.As(err, &fault) {
		return taskFaultError(fault.text)
	}
	return err
}

func (p *remotePlatform) TaskState(ctx context.Context, k key.Key) (adapter.TaskState, error) {
	var res adapter.StateResult
	if err := p.call(ctx, adapter.TaskStateMethod, adapter.TaskParams{Key: adapter.KeyOf(k)}, &res); err != nil {
		return "", err
	}
	if res.State != adapter.TaskOpen && res.State != adapter.TaskClosed {
		return "", fmt.Errorf("%s: unknown task state %q", p.title, clip(oneLine(string(res.State)), 40))
	}
	return res.State, nil
}

func (p *remotePlatform) PersonReplied(ctx context.Context, k key.Key, since time.Time) (bool, error) {
	var res adapter.RepliedResult
	err := p.call(ctx, adapter.TaskRepliedMethod, adapter.RepliedParams{Key: adapter.KeyOf(k), Since: since}, &res)
	return res.Replied, err
}

func (p *remotePlatform) CancelRun(ctx context.Context, k key.Key, externalRunID string) error {
	return p.call(ctx, adapter.RunCancelMethod, adapter.CancelParams{Key: adapter.KeyOf(k), ExternalRunID: externalRunID}, &struct{}{})
}

// Wake keeps the event on the disk. The adapter can be away.
func (p *remotePlatform) Wake(_ context.Context, k key.Key, e WakeEvent) error {
	return p.events.add(adapter.Event{ID: e.ID, Type: e.Type, At: time.Now().UTC(), Key: adapter.KeyOf(k), Text: safetext.Cut(e.Text, eventTextMax)}, e.Done)
}

// Page and Act make it a Pager.
func (p *remotePlatform) Page(ctx context.Context, params adapter.PageParams) (res adapter.Page, err error) {
	err = p.call(ctx, adapter.PageViewMethod, params, &res)
	return res, err
}

func (p *remotePlatform) Act(ctx context.Context, params adapter.ActParams) (res adapter.ActResult, err error) {
	err = p.call(ctx, adapter.PageActionMethod, params, &res)
	return res, err
}

func (p *remotePlatform) ToolCall(ctx context.Context, params adapter.ToolParams) (res adapter.ToolResult, err error) {
	err = p.call(ctx, adapter.TaskToolMethod, params, &res)
	return res, err
}

func (p *remotePlatform) Task(ctx context.Context, k key.Key) (PlatformTask, error) {
	var res adapter.Task
	if err := p.call(ctx, adapter.TaskRunsMethod, adapter.TaskParams{Key: adapter.KeyOf(k)}, &res); err != nil {
		return PlatformTask{Label: p.Label(k)}, forPage(err)
	}
	// The page shows the results of the jobs in these folders.
	res.WorkDirs = slices.DeleteFunc(res.WorkDirs, func(d string) bool { return !p.ownFolder(d) })
	return PlatformTask{Label: p.pageLabel(k, res.Label), Runs: res.Runs, WorkDirs: res.WorkDirs}, nil
}

// ownFolder tells if dir is a work folder of a task of the platform (see envRoot).
// Each agent of a task has a different one.
func (p *remotePlatform) ownFolder(dir string) bool {
	parts := strings.Split(filepath.Clean(dir), "/") // "", work, ws, p-<platform>, <key ID>
	switch {
	case len(parts) < 5 || parts[1] != "work" || parts[2] != "ws":
		return false
	case shortNames(p.name):
		return parts[3] != key.PlatformLocal && !strings.HasPrefix(parts[3], "p-")
	}
	return parts[3] == "p-"+p.name
}

func (p *remotePlatform) Steps(ctx context.Context, k key.Key, run string, after int) ([]adapter.Step, int, error) {
	var res adapter.StepsResult
	err := p.call(ctx, adapter.TaskStepsMethod, adapter.StepsParams{Key: adapter.KeyOf(k), Run: run, After: after}, &res)
	return res.Steps, res.Last, forPage(err)
}

// Label gives the last known names. When they are old, it asks for new ones in
// the background.
func (p *remotePlatform) Label(k key.Key) Label {
	p.mu.Lock()
	defer p.mu.Unlock()
	l := p.labels[k]
	if l == nil {
		l = &adapterLabel{}
		p.labels[k] = l
	}
	if p.conn != nil && time.Since(l.at) >= orTime(p.a.labelTime, adapterLabelTime) {
		l.wanted = true
		if !p.asking {
			p.asking = true
			go p.readLabels()
		}
	}
	return p.pageLabel(k, l.val)
}

// readLabels reads the wanted names until there are no more.
func (p *remotePlatform) readLabels() {
	for {
		var ask adapter.LabelsParams
		var into []*adapterLabel
		p.mu.Lock()
		for k, l := range p.labels {
			if l.wanted && len(into) < adapterLabelsMax {
				l.wanted, into = false, append(into, l)
				ask.Keys = append(ask.Keys, adapter.KeyOf(k))
			}
		}
		p.asking = len(into) > 0
		p.mu.Unlock()
		if len(into) == 0 {
			return
		}
		var res adapter.LabelsResult
		err := p.call(context.Background(), adapter.TaskLabelsMethod, ask, &res)
		if err == nil && len(res.Labels) != len(into) {
			err = fmt.Errorf("%d names for %d tasks", len(res.Labels), len(into))
		}
		if err != nil && !errors.Is(err, errPlatformAway) {
			log.Printf("adapters: %s: no names of tasks: %v", p.name, err)
		}
		p.mu.Lock()
		for i, l := range into {
			l.at = time.Now() // also after a fault: the next question is after a minute
			if err == nil {
				l.val = res.Labels[i]
			}
		}
		p.mu.Unlock()
	}
}

func (p *remotePlatform) pageLabel(k key.Key, l adapter.Label) Label {
	out := Label{Platform: p.name, Issue: l.Name, Title: l.Title, Status: l.Status, URL: l.URL, Agent: l.Agent, Workspace: l.Scope, Kind: string(k.Kind)}
	if !strings.HasPrefix(l.URL, "https://") && !strings.HasPrefix(l.URL, "http://") {
		out.URL = "" // the page makes a link of it
	}
	return out
}
