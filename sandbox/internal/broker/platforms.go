package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// WakeEvent says why the agent of a task must start again.
type WakeEvent struct {
	// ID is the same for the same cause, also after a new start of the broker. So a
	// platform can see that it has the event already.
	ID   string
	Type string // adapter.JobsCompleted, adapter.LimitReset or adapter.ArtifactCommented
	Text string // the instruction for the agent
	// Done (nil: none) runs one time when the platform has the wake-up. Until then
	// the core keeps the cause in its own state.
	Done func()
}

// Label is what a person calls a run key.
type Label struct {
	Platform  string `json:"platform,omitempty"`
	Issue     string `json:"issue,omitempty"` // DEMO-7
	Title     string `json:"title,omitempty"`
	Status    string `json:"status,omitempty"`
	URL       string `json:"url,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	// Task is the ID of a task of the task service.
	Task string `json:"task,omitempty"`
	Kind string `json:"kind"`
	// WorkspaceID and IssueID are the address of the task page when the
	// platform has CapTranscript for the kind.
	WorkspaceID string `json:"workspace_id,omitempty"`
	IssueID     string `json:"issue_id,omitempty"`
}

// Platform is a task platform: it has the tasks, and it starts the runs.
type Platform interface {
	Name() string  // as in a key
	Title() string // for a person
	// Has tells if the platform has c for the tasks of a kind. The answer is the
	// same while the platform does not answer.
	Has(kind key.Kind, c adapter.Capability) bool
	// On is false while there is no connection to the platform by choice of the person.
	On() bool
	// OffSince gives the time when the platform went off (zero: it was not on).
	// ok is false while it is on, or when nobody knows if its tasks are open.
	OffSince() (at time.Time, ok bool)
	// Relay gives the address of the platform that its sandboxes can use, and the
	// variable of a run that has it ("": none, or the platform is off).
	Relay() (url, env string)
	// ToolsVolume gives the PVC claimName of the platform's read-only tools
	// volume ("": none).
	ToolsVolume() string

	TaskState(ctx context.Context, k key.Key) (adapter.TaskState, error)
	PersonReplied(ctx context.Context, k key.Key, since time.Time) (bool, error)
	Wake(ctx context.Context, k key.Key, e WakeEvent) error
	// CancelRun takes back the run with the ID of the platform.
	CancelRun(ctx context.Context, k key.Key, externalRunID string) error
	// Label gives the names of k. It never waits.
	Label(k key.Key) Label
	// Task gives the runs of a task, and Steps the steps of a run after the number after.
	Task(ctx context.Context, k key.Key) (PlatformTask, error)
	Steps(ctx context.Context, k key.Key, run string, after int) (steps []adapter.Step, last int, err error)
}

// PlatformTask is a task with its runs, as the platform knows them.
type PlatformTask struct {
	Label    Label
	Runs     []adapter.TaskRun // the newest first
	WorkDirs []string          // where the results of the jobs are
}

var (
	// errPlatformAway is the answer of a platform whose adapter does not answer.
	// That is not "off": the core must not delete the sandboxes of open tasks
	// because an adapter is broken.
	errPlatformAway = errors.New("platform is away")
	errNoPlatform   = errors.New("no platform")
)

// taskFaultError is a fault message that is safe to show on the task page (no
// address or secret).
type taskFaultError string

func (e taskFaultError) Error() string { return string(e) }

// Platforms finds the platform of a key.
type Platforms struct {
	// Adapters has the platforms that nobody gave to NewPlatforms (nil: none).
	Adapters *Adapters

	byName map[string]Platform
}

// NewPlatforms makes a registry with ps.
func NewPlatforms(ps ...Platform) *Platforms {
	p := &Platforms{byName: map[string]Platform{}}
	for _, pl := range ps {
		p.byName[pl.Name()] = pl
	}
	return p
}

// get gives a platform that this broker knows (false: not there).
func (p *Platforms) get(name string) (Platform, bool) {
	if p == nil {
		return nil, false
	}
	pl, ok := p.byName[name]
	return pl, ok
}

// All gives the platforms of this installation, in the order of their names.
func (p *Platforms) All() []Platform {
	installed, _ := p.split()
	return installed
}

// Addable gives the platforms whose adapter is only a folder of the repository:
// it has a manifest, but no token.
func (p *Platforms) Addable() []Platform {
	_, addable := p.split()
	return addable
}

func (p *Platforms) split() (installed, addable []Platform) {
	if p == nil {
		return nil, nil
	}
	for _, name := range slices.Sorted(maps.Keys(p.byName)) {
		if name == key.PlatformOwn {
			continue // not a thing that a person installs
		}
		pl := p.byName[name]
		if r, ok := pl.(*remotePlatform); ok && r.a.token(name) == "" {
			addable = append(addable, pl)
		} else {
			installed = append(installed, pl)
		}
	}
	return installed, addable
}

// titles gives the title of each platform by its name, also when it has no token:
// its old tasks can be on the page.
func (p *Platforms) titles() map[string]string {
	out := map[string]string{}
	if p != nil {
		for name, pl := range p.byName {
			out[name] = pl.Title()
		}
	}
	return out
}

// Of gives the platform of k, never nil. A platform that the broker does not
// know can have tasks from before: it is away.
func (p *Platforms) Of(k key.Key) Platform {
	if pl, ok := p.get(k.Platform); ok {
		return pl
	}
	if p == nil || p.Adapters == nil || k.Platform == key.PlatformLocal || k.Platform == key.PlatformCore || !key.ValidPlatform(k.Platform) {
		return noPlatform{}
	}
	return p.Adapters.Of(k.Platform)
}

// Can tells if the platform of k is on and has c for the kind of k.
func (p *Platforms) Can(k key.Key, c adapter.Capability) bool {
	pl := p.Of(k)
	return pl.On() && pl.Has(k.Kind, c)
}

// Relay is for Config.Relay.
func (p *Platforms) Relay(k key.Key) (url, env string) { return p.Of(k).Relay() }

// ToolsVolume is for Config.ToolsVolume.
func (p *Platforms) ToolsVolume(k key.Key) string { return p.Of(k).ToolsVolume() }

// Label gives the names of k. Local and broker keys are named here; all others
// ask their platform.
func (p *Platforms) Label(k key.Key) Label {
	l := Label{Platform: k.Platform, Kind: string(k.Kind)}
	if k.Platform == key.PlatformLocal && k.Kind == key.KindTask {
		l.Task = k.TaskID
		return l
	}
	if k.Platform == key.PlatformCore || k.Kind == key.KindProbe || k.Kind == key.KindMacCheck || k.Scope == "" {
		l.Agent = k.TaskID
		return l
	}
	pl := p.Of(k)
	l = pl.Label(k)
	l.Platform = k.Platform
	l.Kind = string(k.Kind)
	if _, known := p.get(k.Platform); known && pl.Has(k.Kind, adapter.CapTranscript) {
		l.WorkspaceID, l.IssueID = k.Scope, k.TaskID
	}
	return l
}

// transcriptKind gives the task kind for which pl has CapTranscript.
func transcriptKind(pl Platform) (key.Kind, bool) {
	for _, kind := range []key.Kind{key.KindIssue, key.KindTask, key.KindSession, key.KindJob, key.KindChat, key.KindAutopilot} {
		if pl.Has(kind, adapter.CapTranscript) {
			return kind, true
		}
	}
	return "", false
}

// wakeEventID hashes the event type, key ID and cause parts into a stable 32-hex ID.
func wakeEventID(typ, keyID string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(typ))
	h.Write([]byte{0})
	h.Write([]byte(keyID))
	for _, s := range parts {
		h.Write([]byte{0})
		h.Write([]byte(s))
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// noPlatform is for the keys of the broker itself and for local tasks.
type noPlatform struct{}

func (noPlatform) Name() string                          { return "" }
func (noPlatform) Title() string                         { return "" }
func (noPlatform) Has(key.Kind, adapter.Capability) bool { return false }
func (noPlatform) On() bool                              { return false }
func (noPlatform) OffSince() (time.Time, bool)           { return time.Time{}, false }
func (noPlatform) Relay() (string, string)               { return "", "" }
func (noPlatform) ToolsVolume() string                   { return "" }
func (noPlatform) TaskState(context.Context, key.Key) (adapter.TaskState, error) {
	return "", errNoPlatform
}
func (noPlatform) PersonReplied(context.Context, key.Key, time.Time) (bool, error) {
	return false, errNoPlatform
}
func (noPlatform) Wake(context.Context, key.Key, WakeEvent) error   { return errNoPlatform }
func (noPlatform) CancelRun(context.Context, key.Key, string) error { return errNoPlatform }
func (noPlatform) Label(k key.Key) Label                            { return Label{Platform: k.Platform, Kind: string(k.Kind)} }
func (noPlatform) Task(context.Context, key.Key) (PlatformTask, error) {
	return PlatformTask{}, errNoPlatform
}
func (noPlatform) Steps(_ context.Context, _ key.Key, _ string, after int) ([]adapter.Step, int, error) {
	return nil, after, errNoPlatform
}
