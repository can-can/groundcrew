package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
	"github.com/can-can/groundcrew/sandbox/internal/seal"
)

// The state is one file, state.json, and the output of the runs is in runs/.

type state struct {
	// Token is plain in memory. On the disk, store.box encrypts it.
	Token string `json:"token"`
	// Rev is higher after each change of the settings.
	Rev   int              `json:"rev"`
	Repos []repo           `json:"repos"`
	Tasks map[string]*task `json:"tasks"` // by task.id
}

type repo struct {
	ID   int64  `json:"id"` // the scope of a key; it stays when the repository gets a new name
	Name string `json:"name"`
	// Since is the time of the newest change that the adapter knows. Zero: it read
	// nothing of the repository.
	Since time.Time `json:"since,omitzero"`
}

// task is an issue with the label of an agent.
type task struct {
	Repo   int64  `json:"repo"`
	Number int    `json:"number"`
	Agent  string `json:"agent"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	Open   bool   `json:"open"`

	// Updated and Comments are from the issue at the last read. Comment is the ID of the
	// last comment that was read.
	Updated  time.Time `json:"updated,omitzero"`
	Comments int       `json:"comments"`
	Comment  int64     `json:"comment"`

	Pending []message `json:"pending,omitempty"` // for the next run
	Hold    time.Time `json:"hold,omitzero"`     // no run before it: the program is at its limit
	Stuck   bool      `json:"stuck,omitempty"`   // no run before the next message: a run could not start
	Outbox  []string  `json:"outbox,omitempty"`  // comments that GitHub does not have yet
	Runs    []run     `json:"runs,omitempty"`    // the oldest first
}

// message is something new for the agent.
type message struct {
	From    string    `json:"from"` // as in adapter.TaskRun
	Text    string    `json:"text"`
	At      time.Time `json:"at"`
	Comment int64     `json:"comment,omitempty"`
}

type run struct {
	N        int       `json:"n"`
	ID       string    `json:"id"` // of the broker
	Status   string    `json:"status"`
	Stopping bool      `json:"stopping,omitempty"` // closed before the run ended
	From     string    `json:"from"`
	Text     string    `json:"text"`
	Error    string    `json:"error,omitempty"`
	Queued   time.Time `json:"queued"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended,omitzero"`
}

const (
	running   = "running"
	completed = "completed"
	failed    = "failed"
	cancelled = "cancelled"

	runsKept = 20
)

func taskID(repo int64, number int, agent string) string {
	return fmt.Sprintf("%d-%d-%s", repo, number, agent)
}

func (t *task) id() string { return taskID(t.Repo, t.Number, t.Agent) }

func (t *task) key() adapter.Key {
	return adapter.Key{Platform: platform, Scope: strconv.FormatInt(t.Repo, 10), Agent: t.Agent, Kind: key.KindTask, TaskID: strconv.Itoa(t.Number)}
}

func idOf(k adapter.Key) string { return k.Scope + "-" + k.TaskID + "-" + k.Agent }

// active is the run that the broker has, or nil.
func (t *task) active() *run {
	if n := len(t.Runs); n > 0 && t.Runs[n-1].Status == running {
		return &t.Runs[n-1]
	}
	return nil
}

func (t *task) add(m message) {
	m.At = time.Now().UTC()
	t.Pending, t.Stuck = append(t.Pending, m), false
}

type store struct {
	dir string
	box *seal.Box

	mu sync.Mutex
	st state
}

// tokenName is the name of the GitHub token for the box.
const tokenName = "github-token"

func openStore(dir string, box *seal.Box) (*store, error) {
	s := &store{dir: dir, box: box, st: state{Tasks: map[string]*task{}}}
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return s, os.MkdirAll(filepath.Join(dir, "runs"), 0o700)
	}
	if err == nil {
		err = json.Unmarshal(b, &s.st)
	}
	if err != nil {
		return s, err
	}
	token, err := box.Open(tokenName, []byte(s.st.Token))
	if errors.Is(err, seal.ErrOtherKey) {
		// The owner emptied the secret store. The page asks for a new token.
		log.Printf("the GitHub token: %v", err)
		token, err = nil, nil
	}
	s.st.Token = string(token)
	return s, err
}

// read calls f with the state. f must not keep a pointer into it.
func (s *store) read(f func(*state)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.st)
}

// change calls f and puts the state on the disk. With an error, the caller must not
// tell the broker or GitHub that the change is done.
func (s *store) change(f func(*state)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.st)
	token, err := s.box.Close(tokenName, []byte(s.st.Token))
	if err != nil {
		return err
	}
	disk := s.st
	disk.Token = string(token)
	b, err := json.Marshal(disk)
	if err != nil {
		return err
	}
	file := filepath.Join(s.dir, "state.json")
	if err := os.WriteFile(file+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// changeTask calls f with the task, if it is there.
func (s *store) changeTask(id string, f func(*task)) error {
	return s.change(func(st *state) {
		if t := st.Tasks[id]; t != nil {
			f(t)
		}
	})
}

func (s *store) repo(id int64) (found repo, ok bool) {
	s.read(func(st *state) {
		for _, r := range st.Repos {
			if r.ID == id {
				found, ok = r, true
			}
		}
	})
	return found, ok
}

func (s *store) github(api string) (g github) {
	s.read(func(st *state) { g = github{api: api, token: st.Token} })
	return g
}

func (s *store) output(id string, n int, kind string) string {
	return filepath.Join(s.dir, "runs", fmt.Sprintf("%s-%d.%s", id, n, kind))
}

// openOutput opens the two files of a run to add to them. The position is their size:
// what is there is what the adapter has of the output.
func (s *store) openOutput(id string, n int) (out, errs *os.File, pos runclient.Position, err error) {
	open := func(kind string) (*os.File, int64, error) {
		f, err := os.OpenFile(s.output(id, n, kind), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, 0, err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, 0, err
		}
		return f, st.Size(), nil
	}
	if out, pos.Stdout, err = open("out"); err != nil {
		return nil, nil, pos, err
	}
	if errs, pos.Stderr, err = open("err"); err != nil {
		out.Close()
		return nil, nil, pos, err
	}
	return out, errs, pos, nil
}

// tail gives the end of an output, max bytes at most.
func (s *store) tail(id string, n int, kind string, limit int) string {
	b, _ := os.ReadFile(s.output(id, n, kind))
	if len(b) > limit {
		b = b[len(b)-limit:]
	}
	return string(b)
}

func (s *store) deleteOutput(id string, n int) {
	_ = os.Remove(s.output(id, n, "out"))
	_ = os.Remove(s.output(id, n, "err"))
}
