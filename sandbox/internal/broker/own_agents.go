package broker

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"maps"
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

// An own agent is a coding agent that the owner runs on their own computer, for
// example Claude Code. It has no sandbox and no run: it calls the broker at the
// address of the portal (own_api.go). The owner permits it on the page
// (own_page.go) and selects what it can use. At the start it can use nothing.

const (
	// ownLife is the time without a request after which an own agent loses its access.
	ownLife = 30 * 24 * time.Hour
	// ownSaveEvery is how often the last use of an own agent goes to the file.
	ownSaveEvery = 10 * time.Minute
	ownMax       = 50  // own agents
	ownTasksMax  = 500 // names of tasks; the oldest one goes first
	ownTokenHead = "gco_"
	ownScope     = "own"
	ownTitle     = "Your own agents"
)

// OwnRights are the things that the owner turns on for an own agent. The services of
// the connector are not here: each service has the list of its agents (Access).
type OwnRights struct {
	MacOS     bool `json:"macos"`
	Linux     bool `json:"linux"`
	Artifacts bool `json:"artifacts"`
}

// OwnAgent is one connection. The broker keeps only the SHA-256 of its token.
type OwnAgent struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"` // the agent wrote it: show it as text only
	Sum     string    `json:"sum,omitempty"`
	Created time.Time `json:"created"`
	LastUse time.Time `json:"last_use"`
	OwnRights
	saved time.Time // the last use that the file has
	scope string    // of its list ("": ownScope)
}

func (a OwnAgent) ends() time.Time { return a.LastUse.Add(ownLife) }

// ref is the agent in the list of a service.
func (a OwnAgent) ref() AgentRef {
	return AgentRef{Platform: key.PlatformOwn, Scope: cmp.Or(a.scope, ownScope), Agent: a.ID}
}

// key gives the key of a task of the agent. Two own agents with the same task name
// have the same TaskID, so the page shows one task, but each one has its own folder.
func (a OwnAgent) key(task string) key.Key {
	return key.Key{Platform: key.PlatformOwn, Scope: cmp.Or(a.scope, ownScope), Agent: a.ID, Kind: key.KindTask, TaskID: ownTaskID(task)}
}

func ownTaskID(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])[:24]
}

// ownTask is the name of a task, and the agents that used it. An agent stays here after
// its access ended: its jobs and artifacts still need a name.
type ownTask struct {
	Name   string            `json:"name"`
	Last   time.Time         `json:"last"`
	Agents map[string]string `json:"agents"` // ID and name
}

type ownState struct {
	Agents []OwnAgent         `json:"agents"`
	Tasks  map[string]ownTask `json:"tasks"`
}

// OwnAgents keeps the own agents and the names of their tasks. The remote agents
// (remote_entry.go) have a list of the same type, with a different file, scope and start
// of the token. So a token of one list is not good in the other one.
type OwnAgents struct {
	File string // "": only in the memory of the broker
	// Scope and TokenHead are of the list ("": ownScope and ownTokenHead).
	Scope     string
	TokenHead string
	Now       func() time.Time
	// Ended runs for each agent whose access ended, to take it out of the lists.
	Ended func(AgentRef)

	mu     sync.Mutex
	loaded bool
	st     ownState
}

var errNoOwnAgent = errors.New("This agent is not in the list. Its access ended already.")

func (o *OwnAgents) now() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

// load reads the file one time. With a file that is not readable, no own agent has
// access: each one connects again. o.mu is held.
func (o *OwnAgents) load() {
	if o.loaded {
		return
	}
	o.loaded = true
	if o.File != "" {
		b, err := os.ReadFile(o.File)
		if err == nil {
			if err := json.Unmarshal(b, &o.st); err != nil {
				o.st = ownState{}
				setAside(o.File, err, log.Printf)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			log.Printf("own agents: the list cannot be read, so each own agent connects again: %v", err)
		}
	}
	if o.st.Tasks == nil {
		o.st.Tasks = map[string]ownTask{}
	}
	for i := range o.st.Agents {
		o.st.Agents[i].saved, o.st.Agents[i].scope = o.st.Agents[i].LastUse, o.Scope
	}
}

// save writes the file. o.mu is held.
func (o *OwnAgents) save() error {
	if o.File == "" {
		return nil
	}
	b, err := json.Marshal(o.st)
	if err == nil {
		err = filestore.Write(o.File, b)
	}
	if err != nil {
		log.Printf("own agents: the list was not saved: %v", err)
		return err
	}
	for i := range o.st.Agents {
		o.st.Agents[i].saved = o.st.Agents[i].LastUse
	}
	return nil
}

func (o *OwnAgents) find(id string) int {
	return slices.IndexFunc(o.st.Agents, func(a OwnAgent) bool { return a.ID == id })
}

// Add makes an own agent that has no token yet.
func (o *OwnAgents) Add(name string, r OwnRights) (OwnAgent, error) {
	id := make([]byte, 6)
	_, _ = rand.Read(id) // it never gives an error
	o.mu.Lock()
	defer o.mu.Unlock()
	o.load()
	if len(o.st.Agents) >= ownMax {
		return OwnAgent{}, errBusy("Too many agents are connected. Remove the access of one first.")
	}
	now := o.now()
	a := OwnAgent{ID: hex.EncodeToString(id), Name: name, Created: now, LastUse: now, OwnRights: r, scope: o.Scope}
	o.st.Agents = append(o.st.Agents, a)
	if err := o.save(); err != nil {
		o.st.Agents = o.st.Agents[:len(o.st.Agents)-1]
		return OwnAgent{}, err
	}
	return a, nil
}

// Mint gives the agent its token. It works one time. The token is in no file and no log.
func (o *OwnAgents) Mint(id string) (string, error) { return o.mint(id, false) }

// Renew gives an agent that has a token a new one. The old one ends at once.
func (o *OwnAgents) Renew(id string) (string, error) { return o.mint(id, true) }

func (o *OwnAgents) mint(id string, again bool) (string, error) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	token := cmp.Or(o.TokenHead, ownTokenHead) + base64.RawURLEncoding.EncodeToString(b)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.load()
	i := o.find(id)
	if i < 0 || (o.st.Agents[i].Sum != "") != again {
		return "", errNoOwnAgent
	}
	old := o.st.Agents[i]
	o.st.Agents[i].Sum, o.st.Agents[i].LastUse = tokenSum(token), o.now()
	if err := o.save(); err != nil {
		o.st.Agents[i] = old
		return "", err
	}
	return token, nil
}

// Use gives the agent of a token, and records the use.
func (o *OwnAgents) Use(token string) (OwnAgent, bool) {
	if token == "" {
		return OwnAgent{}, false
	}
	sum := tokenSum(token)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.load()
	i := slices.IndexFunc(o.st.Agents, func(a OwnAgent) bool {
		return a.Sum != "" && subtle.ConstantTimeCompare([]byte(a.Sum), []byte(sum)) == 1
	})
	now := o.now()
	if i < 0 || !now.Before(o.st.Agents[i].ends()) {
		return OwnAgent{}, false
	}
	o.st.Agents[i].LastUse = now
	if now.Sub(o.st.Agents[i].saved) >= ownSaveEvery {
		_ = o.save()
	}
	return o.st.Agents[i], true
}

// Get gives an own agent that has access.
func (o *OwnAgents) Get(id string) (OwnAgent, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.load()
	if i := o.find(id); i >= 0 && o.now().Before(o.st.Agents[i].ends()) {
		return o.st.Agents[i], true
	}
	return OwnAgent{}, false
}

// SetRights changes what the agent can use, from its next request.
func (o *OwnAgents) SetRights(id string, r OwnRights) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.load()
	i := o.find(id)
	if i < 0 {
		return errNoOwnAgent
	}
	old := o.st.Agents[i].OwnRights
	o.st.Agents[i].OwnRights = r
	if err := o.save(); err != nil {
		o.st.Agents[i].OwnRights = old
		return err
	}
	return nil
}

// Remove ends the access of an agent at once. When the file cannot be written, the
// access ends also, and the error tells that a new start could bring it back.
func (o *OwnAgents) Remove(id string) error {
	o.mu.Lock()
	o.load()
	i := o.find(id)
	if i < 0 {
		o.mu.Unlock()
		return errNoOwnAgent
	}
	a := o.st.Agents[i]
	o.st.Agents = slices.Delete(o.st.Agents, i, i+1)
	err := o.save()
	o.mu.Unlock()
	if o.Ended != nil {
		o.Ended(a.ref())
	}
	return err
}

// List gives the own agents that have access, the newest first.
func (o *OwnAgents) List() []OwnAgent {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.load()
	out := []OwnAgent{}
	for _, a := range slices.Backward(o.st.Agents) {
		if a.Sum != "" && o.now().Before(a.ends()) {
			out = append(out, a)
		}
	}
	return out
}

// CleanUp removes the agents that made no request for ownLife, and those that never
// took their token.
func (o *OwnAgents) CleanUp(_ context.Context, _ time.Time) error {
	o.mu.Lock()
	o.load()
	now := o.now()
	var old []OwnAgent
	for _, a := range o.st.Agents {
		if !now.Before(a.ends()) || a.Sum == "" && now.Sub(a.Created) > 2*pairLife {
			old = append(old, a)
		}
	}
	o.mu.Unlock()
	var errs []error
	for _, a := range old {
		log.Printf("own agents: the access of %s ended: no request for a long time", a.ID)
		if err := o.Remove(a.ID); err != nil && !errors.Is(err, errNoOwnAgent) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// note keeps the name of a task of an agent.
func (o *OwnAgents) note(a OwnAgent, name string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.load()
	id, now := ownTaskID(name), o.now()
	t, had := o.st.Tasks[id]
	if had && t.Agents[a.ID] == a.Name && now.Sub(t.Last) < ownSaveEvery {
		return
	}
	agents := maps.Clone(t.Agents)
	if agents == nil {
		agents = map[string]string{}
	}
	agents[a.ID] = a.Name
	o.st.Tasks[id] = ownTask{Name: name, Last: now, Agents: agents}
	for len(o.st.Tasks) > ownTasksMax {
		oldest := ""
		for id, t := range o.st.Tasks {
			if oldest == "" || t.Last.Before(o.st.Tasks[oldest].Last) {
				oldest = id
			}
		}
		delete(o.st.Tasks, oldest)
	}
	_ = o.save()
}

func (o *OwnAgents) task(id string) (ownTask, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.load()
	t, ok := o.st.Tasks[id]
	return t, ok
}

// ownAgentName makes a name from the words of the agent.
func ownAgentName(s string) string {
	if s = strings.TrimSpace(safetext.Line(s, 40)); s != "" {
		return s
	}
	return "A coding agent"
}

// ownPlatform gives the tasks of the own agents their names and their page. It starts
// no run and wakes no agent: there is no sandbox.
type ownPlatform struct {
	noPlatform
	o        *OwnAgents
	workRoot string
}

// Platform gives the own agents to the registry of the platforms.
func (o *OwnAgents) Platform(workRoot string) Platform {
	return ownPlatform{o: o, workRoot: workRoot}
}

func (ownPlatform) Name() string  { return key.PlatformOwn }
func (ownPlatform) Title() string { return ownTitle }
func (ownPlatform) On() bool      { return true }
func (ownPlatform) Has(kind key.Kind, c adapter.Capability) bool {
	return kind == key.KindTask && c == adapter.CapTranscript // the page of a task
}

func (p ownPlatform) Label(k key.Key) Label {
	l := Label{Platform: key.PlatformOwn, Kind: string(k.Kind), Workspace: ownTitle, Issue: "Task " + k.TaskID[:min(6, len(k.TaskID))], Agent: "A coding agent"}
	if t, ok := p.o.task(k.TaskID); ok {
		l.Issue = t.Name
		if n := t.Agents[k.Agent]; n != "" {
			l.Agent = n
		} else if k.Agent == "" { // the page of the task
			l.Agent = strings.Join(slices.Compact(slices.Sorted(maps.Values(t.Agents))), ", ")
		}
	}
	return l
}

func (p ownPlatform) Task(_ context.Context, k key.Key) (PlatformTask, error) {
	t, ok := p.o.task(k.TaskID)
	if !ok || k.Scope != ownScope {
		return PlatformTask{}, errNone
	}
	l := p.Label(k)
	l.WorkspaceID, l.IssueID = k.Scope, k.TaskID
	out := PlatformTask{Label: l}
	for id := range t.Agents {
		k.Agent = id
		out.WorkDirs = append(out.WorkDirs, ownWorkdir(p.workRoot, k))
	}
	return out, nil
}

func (ownPlatform) Steps(context.Context, key.Key, string, int) ([]adapter.Step, int, error) {
	return nil, 0, errNone
}

func ownWorkdir(workRoot string, k key.Key) string {
	if workRoot == "" {
		workRoot = "/work"
	}
	return filepath.Join(workRoot, "ws", "p-"+key.PlatformOwn, k.ID())
}
