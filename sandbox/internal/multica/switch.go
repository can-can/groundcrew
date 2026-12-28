package multica

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// TaskToolSwitch says for which workspaces the agents use gc-task. It has its own
// file and no field in the file of Settings: after a return, the old version of the
// adapter does not take a file with only this field, and Multica is then away.
type TaskToolSwitch struct {
	File string // "": the switch is only in memory (tests)

	mu   sync.Mutex
	read bool
	on   map[string]bool
	rev  int64
}

// switchFile is the form of File.
type switchFile struct {
	Workspaces []string `json:"task_tool"`
}

// load reads File one time. A file that is not correct means off, because a run
// with no switch is as before. s.mu is held.
func (s *TaskToolSwitch) load() {
	if s.read {
		return
	}
	s.read, s.on, s.rev = true, map[string]bool{}, 1
	if s.File == "" {
		return
	}
	b, err := os.ReadFile(s.File)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var f switchFile
	if err == nil {
		err = json.Unmarshal(b, &f)
	}
	if err != nil {
		log.Printf("multica: the file %s cannot be used, so no agent uses gc-task: %v", s.File, err)
		return
	}
	for _, id := range f.Workspaces {
		s.on[id] = true
	}
}

// On tells if the agents of the workspace use gc-task.
func (s *TaskToolSwitch) On(workspaceID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return s.on[workspaceID]
}

// state gives the workspaces that are on, and the rev of the card.
func (s *TaskToolSwitch) state() (on map[string]bool, rev string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return maps.Clone(s.on), strconv.FormatInt(s.rev, 10)
}

// save changes the switch of the given workspaces. The others stay. It gives false
// when rev is not the last one.
func (s *TaskToolSwitch) save(rev string, change map[string]bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	if rev != "" && rev != strconv.FormatInt(s.rev, 10) {
		return false, nil
	}
	next := maps.Clone(s.on)
	for id, on := range change {
		if on {
			next[id] = true
		} else {
			delete(next, id)
		}
	}
	if s.File != "" {
		b, err := json.MarshalIndent(switchFile{Workspaces: slices.Sorted(maps.Keys(next))}, "", "  ")
		if err != nil {
			return true, err
		}
		if err := filestore.Write(s.File, b); err != nil {
			return true, err
		}
	}
	s.on = next
	s.rev++
	return true, nil
}

// switchField is the field of a workspace on the card: a UUID has 36 characters,
// and the ID of a field has 32 at most.
func switchField(workspaceID string) string {
	id := strings.ReplaceAll(strings.ToLower(workspaceID), "-", "")
	if len(id) > 32 || !key.ValidID(workspaceID) {
		return ""
	}
	return id
}
