package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// The update of Groundcrew (scripts/onboard.sh update). The script asks the old
// broker which runs would end, and the new one if all runs came back. It leaves
// a note about the result for the page.

// UpdateRuns are the numbers of the runs for the update script.
type UpdateRuns struct {
	// Active is the number of the runs that a client follows now or can come
	// back to. Ending is the part of them that a new start of the broker ends:
	// their sandbox has the control program of an old version, or the list of
	// the runs cannot be written.
	Active int `json:"active"`
	Ending int `json:"ending"`
	// Restored is the number of the runs from before the start of this broker
	// that had a client then.
	// Each one is back (its client is or was connected again), lost (its
	// program is gone, or its client did not come) or still waits.
	Restored int `json:"restored"`
	Back     int `json:"back"`
	Lost     int `json:"lost"`
}

// UpdateRuns counts the runs. A probe does not count: it is short and runs
// again.
func (s *Server) UpdateRuns() UpdateRuns {
	s.mu.Lock()
	u := UpdateRuns{Active: len(s.live) + s.oldRuns, Ending: s.oldRuns, Restored: s.restored, Back: s.back, Lost: s.lost}
	live := slices.Collect(maps.Values(s.live))
	s.mu.Unlock()
	for _, lr := range live {
		lr.mu.Lock()
		// With no session, no program runs: the client starts the run again.
		id, there := lr.run.ID, lr.run.Session != "" && !lr.ending
		lr.mu.Unlock()
		if there && !s.runs.Continues(id) {
			u.Ending++
		}
	}
	return u
}

// UpdateNote tells the page about the last update.
type UpdateNote struct {
	// Result is "done", or "returned" when the old version runs again.
	Result string    `json:"result,omitempty"`
	At     time.Time `json:"at,omitzero"`
	// Runs is the number of runs that continued. With "returned", Missing is
	// the number of runs that did not come back to the new version.
	Runs    int    `json:"runs"`
	Missing int    `json:"missing,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Version string `json:"version,omitempty"` // the new version
	// Agent is "waiting" while the new container of an adapter with tasks inside
	// waits for a moment with no task, since AgentAt. Then it is "done".
	Agent   string    `json:"agent,omitempty"`
	AgentAt time.Time `json:"agent_at,omitzero"`
}

// UpdateView is the answer of GET /api/update.
type UpdateView struct {
	Runs UpdateRuns  `json:"runs"`
	Note *UpdateNote `json:"note"` // nil: no update yet
}

// UpdateService keeps the note.
type UpdateService struct {
	File string
	Runs func() UpdateRuns

	mu sync.Mutex
}

func (u *UpdateService) read() *UpdateNote {
	b, err := os.ReadFile(u.File)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var n UpdateNote
	if err == nil {
		err = json.Unmarshal(b, &n)
	}
	if err != nil {
		setAside(u.File, err, log.Printf)
		return nil
	}
	return &n
}

// View gives the numbers and the note.
func (u *UpdateService) View() UpdateView {
	u.mu.Lock()
	defer u.mu.Unlock()
	return UpdateView{Runs: u.Runs(), Note: u.read()}
}

// Set takes the parts of n that the script sent: the result of an update, or
// the state of that container. The time is the time of the
// broker.
func (u *UpdateService) Set(n UpdateNote) error {
	if n.Result == "" && n.Agent == "" || n.Result != "" && !slices.Contains([]string{"done", "returned"}, n.Result) ||
		n.Agent != "" && !slices.Contains([]string{"waiting", "done"}, n.Agent) || n.Runs < 0 || n.Missing < 0 {
		return errBadInput("The note about the update is not correct.")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	old := u.read()
	if old == nil {
		old = &UpdateNote{}
	}
	now := time.Now().UTC().Truncate(time.Second)
	if n.Result != "" {
		old.Result, old.At, old.Runs, old.Missing = n.Result, now, n.Runs, n.Missing
		old.Reason, old.Version = safetext.Cut(safetext.Secrets(n.Reason), hostTextMax), safetext.Cut(n.Version, 80)
	}
	if n.Agent != "" && n.Agent != old.Agent {
		old.Agent, old.AgentAt = n.Agent, now
	}
	b, err := json.MarshalIndent(old, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(u.File), 0o700); err != nil {
		return err
	}
	return filestore.Write(u.File, b)
}

func (u *UpdateService) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/update", auth(func(w http.ResponseWriter, _ *http.Request) {
		adminReply(w, http.StatusOK, u.View())
	}))
	mux.HandleFunc("POST /api/update", auth(func(w http.ResponseWriter, r *http.Request) {
		var in UpdateNote
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in) != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return
		}
		if err := u.Set(in); err != nil {
			apiFail(w, r, err)
			return
		}
		adminReply(w, http.StatusOK, u.View())
	}))
}

// StateFiles are the files that the next version of the broker reads.
type StateFiles struct {
	Runs, Settings, Limits, Tasks, Onboarding, Macs, Jobs, Helper, Sessions, Passkeys, UnlockAttempts string
}

// RunCount is the number of the runs that the next broker looks for.
func (f StateFiles) RunCount() (n int) {
	var s savedRuns
	if b, err := os.ReadFile(f.Runs); err != nil || json.Unmarshal(b, &s) != nil {
		return 0
	}
	for _, r := range s.Runs {
		if r.ID != "" && r.Session != "" && r.State != runGone {
			n++
		}
	}
	return n
}

// Check reads the files as the broker does at its start, and changes nothing.
// The error names each file that this version cannot read. A file that is not
// there is correct.
func (f StateFiles) Check() error {
	var errs []error
	for _, c := range []struct {
		file string
		into any
	}{
		{f.Runs, &savedRuns{}}, {f.Settings, &settingsFile{}}, {f.Limits, &limitState{}},
		{f.Tasks, &taskHistory{}}, {f.Onboarding, &onboardingState{}}, {f.Macs, &macsFile{}}, {f.Jobs, &savedState{}},
		{f.Helper, &helperState{}}, {f.Sessions, &sessionsState{}}, {f.Passkeys, &passkeyFile{}}, {f.UnlockAttempts, &unlockAttempts{}},
	} {
		if c.file == "" {
			continue
		}
		b, err := os.ReadFile(c.file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = json.Unmarshal(b, c.into)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.file, err))
		}
	}
	return errors.Join(errs...)
}
