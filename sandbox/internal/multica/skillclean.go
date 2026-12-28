package multica

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/toolskills"
)

// An older version of Groundcrew wrote the skills of its tools into Multica. Now the
// broker puts them into each sandbox, so Groundcrew takes them out of Multica, one time
// for each installation. It touches only a skill with its mark, and only the agents on
// the runtimes of its own daemon. In each case of doubt a skill stays: it does no harm,
// because the broker writes the text of today over it at each run.

const (
	// skillCleanWait is the time after the first start of this version. An owner who
	// goes back to the older version in this time finds the skills in Multica.
	skillCleanWait = 24 * time.Hour
	// skillCleanGap is the longest time with no try. After a longer one the 24 hours
	// start again: the older version was there, and the owner can go back again. The
	// night of a computer that sleeps is shorter.
	skillCleanGap   = 12 * time.Hour
	skillCleanEvery = 10 * time.Minute
	skillCleanLimit = 10 * time.Minute // for one try
)

// SkillCleanUp takes the skills of Groundcrew out of Multica.
type SkillCleanUp struct {
	List *AgentList
	File string           // keeps the time and the end ("" keeps no file)
	Now  func() time.Time // nil: time.Now

	mu sync.Mutex // one try at a time
}

// skillCleanFile is the form of File.
type skillCleanFile struct {
	Since time.Time `json:"since"` // the first start of a version that has this
	Seen  time.Time `json:"seen"`  // the last try
	Done  bool      `json:"done"`
}

func (u *SkillCleanUp) now() time.Time {
	if u.Now != nil {
		return u.Now()
	}
	return time.Now()
}

// Run tries each 10 minutes, until the clean-up is done or ctx ends.
func (u *SkillCleanUp) Run(ctx context.Context) {
	for {
		done, err := u.Try(ctx)
		if err != nil && ctx.Err() == nil {
			log.Printf("skills: the clean-up in Multica is not complete, and Groundcrew tries it again: %v", err)
		}
		if done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(skillCleanEvery):
		}
	}
}

// Try does the clean-up when it is time. done tells that there is nothing left to do.
func (u *SkillCleanUp) Try(ctx context.Context) (done bool, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	var st skillCleanFile
	if u.File != "" {
		b, err := os.ReadFile(u.File)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		_ = json.Unmarshal(b, &st) // a file of an older version has other values
	}
	if st.Done {
		return true, nil
	}
	save := func() error {
		if u.File == "" {
			return nil
		}
		b, _ := json.Marshal(st) // two times and a bool: no error
		return filestore.Write(u.File, b)
	}
	now := u.now().UTC()
	if st.Since.IsZero() || now.Sub(st.Seen) > skillCleanGap {
		st.Since = now
	}
	st.Seen = now
	if now.Sub(st.Since) < skillCleanWait || !u.List.C.On() {
		return false, save()
	}
	ctx, cancel := context.WithTimeout(ctx, skillCleanLimit)
	defer cancel()
	if err := u.clean(ctx); err != nil {
		return false, errors.Join(err, save())
	}
	st.Done = true
	return true, save()
}

func (u *SkillCleanUp) clean(ctx context.Context) error {
	daemon := u.List.daemonID()
	if daemon == "" {
		return errNoDaemon
	}
	workspaces, err := u.List.C.ListWorkspaces(ctx)
	if err != nil {
		return err
	}
	var faults []error
	for _, w := range workspaces {
		if err := u.space(ctx, w, daemon); err != nil {
			faults = append(faults, fmt.Errorf("the workspace %s: %w", cleanName(w), err))
		}
	}
	return errors.Join(faults...)
}

// space cleans one workspace.
func (u *SkillCleanUp) space(ctx context.Context, w Workspace, daemon string) error {
	c := u.List.C
	runtimes, err := u.List.ourRuntimes(ctx, w.ID, daemon)
	if err != nil || len(runtimes) == 0 {
		return err
	}
	me, admin, err := c.hasRight(ctx, w.ID)
	if err != nil {
		return err
	}
	list, err := c.ListSkills(ctx, w.ID)
	if err != nil {
		return err
	}
	gone := func(err error) bool { return refused(err, http.StatusNotFound) }
	marked := map[string]Skill{} // by ID
	for _, k := range list {
		if !slices.Contains(toolskills.Names, k.Name) {
			continue
		}
		full, err := c.GetSkill(ctx, w.ID, k.ID)
		if err != nil && !gone(err) {
			return err
		}
		if err == nil && toolskills.Marked(full.Content) {
			marked[k.ID] = full
		}
	}
	if len(marked) == 0 {
		return nil
	}
	agents, err := c.ListAllAgents(ctx, w.ID)
	if err != nil {
		return err
	}
	var faults []error
	left := map[string]bool{} // the skills that an agent has after this
	other := false            // a second installation uses these skills
	for _, a := range agents {
		ours := a.ArchivedAt == nil && runtimes[a.RuntimeID]
		for _, k := range a.Skills {
			if _, ok := marked[k.ID]; !ok {
				continue
			}
			if !ours || !admin && a.OwnerID != me {
				left[k.ID] = true
				other = other || !ours && a.ArchivedAt == nil
				continue
			}
			switch err := c.RemoveAgentSkill(ctx, w.ID, a.ID, k.ID); {
			case err == nil:
				log.Printf("skills: Groundcrew took its skill %s from the agent %s in Multica", k.Name, a.ID)
			case !gone(err):
				left[k.ID] = true
				faults = append(faults, err)
			}
		}
	}
	for id, k := range marked {
		// A person can have put work into the skill, and a delete has no way back.
		if other || left[id] || !admin || k.CreatedBy != me || len(k.Files) > 0 || !toolskills.Intact(k.Name, k.Content) {
			continue
		}
		// Multica checks no revision at a delete, so read it again now.
		now, err := c.GetSkill(ctx, w.ID, id)
		if err == nil && now.Revision == k.Revision {
			if err = c.DeleteSkill(ctx, w.ID, id); err == nil {
				log.Printf("skills: Groundcrew deleted its skill %s in the workspace %s of Multica", k.Name, cleanName(w))
			}
		}
		if err != nil && !gone(err) {
			faults = append(faults, err)
		}
	}
	return errors.Join(faults...)
}
