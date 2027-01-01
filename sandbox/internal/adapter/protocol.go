// Package adapter has the protocol gc-adapter.v1 between the broker and a task
// platform in a different container, and the client that an adapter in Go uses.
//
// The adapter opens each connection: it reads events and calls from one stream,
// and it sends acks and answers with a POST. So it needs no open port.
package adapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/envpolicy"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// Protocol is the version of the protocol in a manifest.
const Protocol = "gc-adapter.v1"

// FeaturesHeader carries comma-separated broker features in the response to the
// adapter stream (Decision N10).
const (
	FeaturesHeader  = "X-Groundcrew-Features"
	FeatureTaskTool = "task-tool"
)

// SealKey is the answer of GET /v1/adapters/<platform>/key: the key for the files in
// which the adapter keeps its tokens, 64 hex characters. With Seal, the adapter must
// encrypt them from now on. Without it, an older version of the adapter can come back,
// which reads plain files. The status is 423 while the secret store of the broker is
// locked, and 404 for a broker with no such key.
type SealKey struct {
	Key  string `json:"key"`
	Seal bool   `json:"seal"`
}

// ErrUnsupported tells the broker that the adapter does not support the call.
var ErrUnsupported = errors.New("unsupported")

// Capability is something that a task platform can do for the broker.
type Capability string

const (
	CapTaskState  Capability = "task_state"  // tells if a task is open
	CapWake       Capability = "async_wake"  // starts the agent of a task again
	CapHumanReply Capability = "human_reply" // tells if a person answered on a task
	CapCancel     Capability = "cancel_run"  // takes back a run that the broker refused
	CapTranscript Capability = "transcript"  // has the runs of a task and their steps
)

// Key names the sandbox of a task. It is key.Key with the names of the protocol.
type Key struct {
	Platform string   `json:"platform"`
	Scope    string   `json:"scope"`
	Agent    string   `json:"agent"`
	Kind     key.Kind `json:"kind"`
	TaskID   string   `json:"task_id"`
}

func KeyOf(k key.Key) Key   { return Key(k) }
func (k Key) Core() key.Key { return key.Key(k) }

// Manifest says what a platform can do. It is a file of the installation,
// adapters/<platform>/manifest.json, so the broker knows the platform before the
// adapter is there, and an adapter cannot give itself more.
type Manifest struct {
	Protocol string `json:"protocol"`
	Platform string `json:"platform"` // as in a key
	Title    string `json:"title"`    // for a person
	// Kinds has the capabilities for the tasks of each kind.
	Kinds map[key.Kind][]Capability `json:"kinds"`
	// Relay lets the sandboxes of the platform reach one address of the platform (nil:
	// no address).
	Relay *Relay `json:"relay,omitempty"`
	// Tools says that the adapter fills the volume groundcrew-tools-<platform>,
	// which the broker mounts read-only in each sandbox of the platform.
	Tools bool `json:"tools,omitempty"`
}

// Relay names two variables that have the address.
type Relay struct {
	From string `json:"from"` // of the broker: compose.yml of the adapter gives it the value
	To   string `json:"to"`   // of each run
}

// ReadManifest reads and checks a manifest file. A field that it does not know is
// an error: in a file that a person writes, it is a wrong name.
func ReadManifest(b []byte) (Manifest, error) {
	var m Manifest
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return m, err
	}
	if m.Protocol != Protocol {
		return m, fmt.Errorf("protocol is %q, but this broker has %s", m.Protocol, Protocol)
	}
	if n := len(m.Title); n == 0 || n > 40 || strings.ContainsFunc(m.Title, func(r rune) bool { return r < ' ' }) {
		return m, errors.New("title must have 1 to 40 characters")
	}
	if len(m.Kinds) == 0 {
		return m, errors.New("kinds is empty")
	}
	for kind, caps := range m.Kinds {
		// The rules of a key are the rules for the platform and its kinds.
		if err := (key.Key{Platform: m.Platform, Scope: "s", Agent: "a", Kind: kind, TaskID: "t"}).Validate(); err != nil {
			return m, err
		}
		for _, c := range caps {
			switch c {
			case CapTaskState, CapWake, CapHumanReply, CapCancel, CapTranscript:
			default:
				return m, fmt.Errorf("kinds.%s: unknown capability %q", kind, c)
			}
		}
	}
	if r := m.Relay; r != nil && (!strings.HasPrefix(r.From, "GC_") || !envpolicy.ValidName(r.From) || !envpolicy.ValidName(r.To)) {
		return m, errors.New("relay needs from (a variable GC_... of the broker) and to (a variable of a run)")
	}
	return m, nil
}

// The types of an event.
const (
	JobsCompleted     = "jobs.completed"     // each job of the task ended, or one failed some minutes ago
	LimitReset        = "limit.reset"        // the program of the task can run again
	ArtifactCommented = "artifact.commented" // a person wrote on a page of the task
	BrokerUnlocked    = "broker.unlocked"    // the broker is unlocked and waiting tasks can run
)

// The starts of Event.Text. A platform that keeps the text knows the cause of a run
// from them (TaskRun.From). Two versions of the broker and of an adapter must agree on
// them, so do not change them.
const (
	MacosWakeIntro = "macOS jobs finished ("
	JobsWakeIntro  = "Jobs finished (" // with a Linux job
	LimitWakeIntro = "The usage limit of "
	LockWakeIntro  = "Groundcrew is unlocked. "
	ArtifactIntro  = "The owner sent this from the page of an artifact that you made. Use the skill artifacts: change the files, then answer on the page."
)

// ArtifactWords gives the words of the person in the text of an ArtifactCommented
// event: ArtifactIntro, a head of some lines, the words, and "---" with the advice for
// the agent.
func ArtifactWords(s string) string {
	s = strings.TrimSpace(strings.TrimPrefix(s, ArtifactIntro))
	if !strings.HasPrefix(s, "[Artifact ") {
		return s
	}
	_, words, ok := strings.Cut(s, "\n\n")
	if !ok {
		return s
	}
	if i := strings.LastIndex(words, "\n---\n"); i >= 0 {
		words = words[:i]
	}
	return strings.TrimSpace(words)
}

// Event tells the adapter to start the agent of a task again. The broker sends it
// again after each connection until it gets the ack.
type Event struct {
	ID   string    `json:"id"`
	Type string    `json:"type"`
	At   time.Time `json:"at"`
	Key  Key       `json:"key"`
	Text string    `json:"text"` // the instruction for the agent
}

// Call is a question of the broker.
type Call struct {
	ID     string          `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// Answer is the answer to a Call. With an Error, there is no Result.
type Answer struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// The methods of a call, with the capability that they need.
const (
	TaskStateMethod   = "task.state"   // TaskParams to StateResult; task_state
	TaskRepliedMethod = "task.replied" // RepliedParams to RepliedResult; human_reply
	TaskLabelsMethod  = "task.labels"  // LabelsParams to LabelsResult; each adapter
	TaskRunsMethod    = "task.runs"    // TaskParams to Task; transcript
	TaskStepsMethod   = "task.steps"   // StepsParams to StepsResult; transcript
	RunCancelMethod   = "run.cancel"   // CancelParams to {}; cancel_run
	PageViewMethod    = "page.view"    // PageParams to Page; each adapter
	PageActionMethod  = "page.action"  // ActParams to ActResult; each adapter
	TaskToolMethod    = "task.tool"    // ToolParams to ToolResult; a platform whose runs have task_tool
)

// ToolParams is one task tool operation from a sandbox run.
type ToolParams struct {
	Key           Key             `json:"key"`
	ExternalRunID string          `json:"external_run_id"`
	RequestID     string          `json:"request_id"` // the same for each try of one operation
	Op            string          `json:"op"`
	Task          string          `json:"task,omitempty"` // "": the task of the key
	Args          json.RawMessage `json:"args,omitempty"`
	Files         []ToolFile      `json:"files,omitempty"`
}

// ToolFile describes one file stored at the broker for a task tool operation.
type ToolFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// ToolResult is the answer of an adapter to task.tool.
type ToolResult struct {
	Result  json.RawMessage `json:"result,omitempty"`
	Refused string          `json:"refused,omitempty"` // one sentence for the agent; nothing changed
	Files   []ToolFile      `json:"files,omitempty"`   // the adapter put them before the answer
}

// TaskState is the state of a task at its platform. There is no word for "not
// known": that is an error, and the broker then keeps the work of the task.
type TaskState string

const (
	TaskOpen   TaskState = "open"
	TaskClosed TaskState = "closed"
)

type TaskParams struct {
	Key Key `json:"key"`
}

type StateResult struct {
	State TaskState `json:"state"`
}

type RepliedParams struct {
	Key   Key       `json:"key"`
	Since time.Time `json:"since"`
}

type RepliedResult struct {
	Replied bool `json:"replied"`
}

type LabelsParams struct {
	Keys []Key `json:"keys"`
}

// LabelsResult has one label for each key, in the same order.
type LabelsResult struct {
	Labels []Label `json:"labels"`
}

// Label has the names of a task for a person. Each field is optional.
type Label struct {
	Name   string `json:"name,omitempty"` // the short name of the task: DEMO-7, #12
	Title  string `json:"title,omitempty"`
	Status string `json:"status,omitempty"`
	URL    string `json:"url,omitempty"`
	Agent  string `json:"agent,omitempty"`
	Scope  string `json:"scope,omitempty"`
}

// Task is a task with its runs.
type Task struct {
	Label Label     `json:"label"`
	Runs  []TaskRun `json:"runs"` // the newest first
	// WorkDirs are the work folders of the runs. The broker looks there for the
	// results of the jobs.
	WorkDirs []string `json:"work_dirs,omitempty"`
}

// TaskRun is one run of a task, as the platform knows it.
type TaskRun struct {
	ID     string `json:"id"`
	Agent  string `json:"agent"`
	Status string `json:"status"` // queued, dispatched, running, completed, failed, cancelled
	// From is the cause of the run: artifact, comment, macos, limit, wakeup or
	// issue. Text is what the person (artifact, comment) or the broker wrote.
	From    string     `json:"from"`
	Text    string     `json:"text"`
	Error   string     `json:"error,omitempty"`
	Queued  time.Time  `json:"queued"`
	Started *time.Time `json:"started,omitempty"`
	Ended   *time.Time `json:"ended,omitempty"`
}

type StepsParams struct {
	Key   Key    `json:"key"`
	Run   string `json:"run"`
	After int    `json:"after"` // the number of the last step that the page has
}

type StepsResult struct {
	Steps []Step `json:"steps"`
	Last  int    `json:"last"`
}

// Step is one part of the transcript of a run.
type Step struct {
	N    int       `json:"n"`
	At   time.Time `json:"at"`
	Kind string    `json:"kind"` // say, tool, error
	Tool string    `json:"tool,omitempty"`
	Text string    `json:"text"`
}

type CancelParams struct {
	Key           Key    `json:"key"`
	ExternalRunID string `json:"external_run_id"`
}

// SkillsAgentsMax is the maximum number of agents in one SkillsRequest.
const SkillsAgentsMax = 500

// SkillsRequest asks which tool skills the agents of the platform get, and for their texts.
type SkillsRequest struct {
	Agents []SkillsAgent `json:"agents"` // 500 at most
}

type SkillsAgent struct {
	Scope string `json:"scope"`
	Agent string `json:"agent"` // the ID, as in the key of a run
	Name  string `json:"name,omitempty"`
}

type SkillsAnswer struct {
	Version string               `json:"version"` // of the broker
	Skills  map[string]SkillText `json:"skills"`  // each skill that at least one of the agents gets
	Agents  [][]string           `json:"agents"`  // the names of the skills, in the order of the request
}

type SkillText struct {
	Description string `json:"description"`
	Content     string `json:"content"`
}
