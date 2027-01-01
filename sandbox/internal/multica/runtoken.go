package multica

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/seal"
)

const (
	runTokenTTL           = 24 * time.Hour
	runTokenSweepInterval = time.Hour
	runTokenBodyMax       = 16 << 10
	sandboxesMaxFields    = 8 // adapter.Page.Check limit per card
)

// RunRecord binds one Multica task run (MULTICA_TASK_ID / external_run_id) to its
// task-scoped token and run identity so the adapter keeps the token out of sandboxes.
type RunRecord struct {
	Token       string    `json:"token"`
	WorkspaceID string    `json:"workspace_id"`
	AgentID     string    `json:"agent_id"`
	Kind        string    `json:"kind"`
	TaskID      string    `json:"task_id"`
	SavedAt     time.Time `json:"saved_at"`
}

// RunTokenStore keeps active run token records as 0600 files under Dir.
type RunTokenStore struct {
	Dir string
	Box *seal.Box // encrypts the records (nil: they are plain)
	TTL time.Duration
	now func() time.Time

	mu sync.Mutex
}

func (s *RunTokenStore) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *RunTokenStore) ttl() time.Duration {
	if s.TTL > 0 {
		return s.TTL
	}
	return runTokenTTL
}

func (s *RunTokenStore) recordPath(externalRunID string) (string, error) {
	if s == nil || s.Dir == "" {
		return "", errors.New("run token store is not configured")
	}
	if !key.ValidID(externalRunID) {
		return "", errors.New("bad run ID")
	}
	return filepath.Join(s.Dir, externalRunID+".json"), nil
}

// Put writes rec for externalRunID with mode 0600.
func (s *RunTokenStore) Put(externalRunID string, rec RunRecord) error {
	dst, err := s.recordPath(externalRunID)
	if err != nil {
		return err
	}
	rec.SavedAt = s.clock().UTC()
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.write(dst, b)
}

// write replaces the file dst of a record in one step. s.mu is held.
func (s *RunTokenStore) write(dst string, b []byte) error {
	b, err := s.Box.Close(recordName(dst), b)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.Dir, ".run-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err = f.Write(b); err == nil {
		err = f.Chmod(0o600)
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func recordName(file string) string { return "run/" + filepath.Base(file) }

// read gives the record of a file. s.mu is held.
func (s *RunTokenStore) read(file string) (rec RunRecord, err error) {
	b, err := os.ReadFile(file)
	if err == nil {
		b, err = s.Box.Open(recordName(file), b)
	}
	if err == nil {
		err = json.Unmarshal(b, &rec)
	}
	return rec, err
}

// CloseAll encrypts the records that are plain.
func (s *RunTokenStore) CloseAll() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	files, _ := filepath.Glob(filepath.Join(s.Dir, "*.json"))
	var errs []error
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err == nil && !seal.Sealed(b) {
			err = s.write(p, b)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Get returns the non-expired record for externalRunID.
func (s *RunTokenStore) Get(externalRunID string) (RunRecord, bool) {
	dst, err := s.recordPath(externalRunID)
	if err != nil {
		return RunRecord{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.read(dst)
	if err != nil || rec.Token == "" {
		return RunRecord{}, false
	}
	if !rec.SavedAt.IsZero() && s.clock().Sub(rec.SavedAt) > s.ttl() {
		_ = os.Remove(dst)
		return RunRecord{}, false
	}
	return rec, true
}

// Delete removes the record for externalRunID.
func (s *RunTokenStore) Delete(externalRunID string) error {
	dst, err := s.recordPath(externalRunID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Sweep deletes run token files older than TTL.
func (s *RunTokenStore) Sweep(now time.Time) {
	if s == nil || s.Dir == "" {
		return
	}
	ttl := s.ttl()
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(s.Dir, e.Name())
		if rec, err := s.read(p); err == nil && !rec.SavedAt.IsZero() {
			if now.Sub(rec.SavedAt) > ttl {
				_ = os.Remove(p)
			}
			continue
		}
		if st, err := os.Stat(p); err == nil && now.Sub(st.ModTime()) > ttl {
			_ = os.Remove(p)
		}
	}
}

// Run sweeps expired run token records until ctx ends.
func (s *RunTokenStore) Run(ctx context.Context) {
	if s == nil || s.Dir == "" {
		return
	}
	s.Sweep(s.clock())
	t := time.NewTicker(runTokenSweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep(s.clock())
		}
	}
}

// Routes adds the routes of the shim to the API for the daemon (:8095). on tells if
// the agents of a workspace use gc-task. broker tells if the broker has the task tool,
// and if the adapter is connected to it (decision N10).
func (s *RunTokenStore) Routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc, on func(workspaceID string) bool, broker func() (has, connected bool)) {
	mux.HandleFunc("PUT /v1/multica/runs/{task_id}", auth(func(w http.ResponseWriter, r *http.Request) {
		runID := r.PathValue("task_id")
		if !key.ValidID(runID) {
			http.Error(w, "bad run ID", http.StatusBadRequest)
			return
		}
		var in struct {
			Token       string `json:"token"`
			WorkspaceID string `json:"workspace_id"`
			AgentID     string `json:"agent_id"`
			Kind        string `json:"kind"`
			TaskID      string `json:"task_id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, runTokenBodyMax)).Decode(&in); err != nil {
			http.Error(w, "bad request body", http.StatusBadRequest)
			return
		}
		if !key.ValidID(in.WorkspaceID) || !key.ValidID(in.AgentID) || !key.ValidID(in.TaskID) {
			http.Error(w, "missing or invalid run identity", http.StatusBadRequest)
			return
		}
		has, connected := broker()
		switch {
		case !on(in.WorkspaceID):
			has = false
		case !connected:
			// The broker starts again. The shim tries again: a run that goes on
			// without an answer would have Multica in its sandbox.
			http.Error(w, "the adapter is not connected to the broker", http.StatusServiceUnavailable)
			return
		}
		if !has {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"task_tool":false}` + "\n"))
			return
		}
		if strings.TrimSpace(in.Token) == "" {
			http.Error(w, "token is required", http.StatusBadRequest)
			return
		}
		rec := RunRecord{
			Token:       strings.TrimSpace(in.Token),
			WorkspaceID: in.WorkspaceID,
			AgentID:     in.AgentID,
			Kind:        in.Kind,
			TaskID:      in.TaskID,
		}
		if err := s.Put(runID, rec); err != nil {
			log.Printf("multica: save run token %s: %v", runID, err)
			http.Error(w, "cannot save run record", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"task_tool":true}` + "\n"))
	}))
	mux.HandleFunc("DELETE /v1/multica/runs/{task_id}", auth(func(w http.ResponseWriter, r *http.Request) {
		runID := r.PathValue("task_id")
		if !key.ValidID(runID) {
			http.Error(w, "bad run ID", http.StatusBadRequest)
			return
		}
		if err := s.Delete(runID); err != nil {
			log.Printf("multica: delete run token %s: %v", runID, err)
			http.Error(w, "cannot delete run record", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

func sandboxesCard(spaces []Workspace, enabled map[string]bool, rev string) adapter.Card {
	const helpLine = "The sandbox of an agent has no Multica program and no Multica token. A change counts for the next run."
	sorted := slices.Clone(spaces)
	slices.SortFunc(sorted, func(a, b Workspace) int {
		if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	var onNames []string
	var fields []adapter.Field
	for _, w := range sorted {
		label := safetext.Line(cmp.Or(w.Name, w.ID), nameMax)
		if enabled[w.ID] {
			onNames = append(onNames, label)
		}
		if len(fields) < sandboxesMaxFields {
			fid := switchField(w.ID)
			if fid == "" {
				continue
			}
			val := ""
			if enabled[w.ID] {
				val = "true"
			}
			fields = append(fields, adapter.Field{
				ID:    fid,
				Label: label,
				Check: true,
				Value: val,
			})
		}
	}
	summary := "Off for all workspaces."
	if len(onNames) > 0 {
		summary = "On for: " + strings.Join(onNames, ", ") + "."
	}
	lines := []adapter.Line{
		{Text: summary},
		{Text: helpLine, Kind: "sub"},
	}
	if len(sorted) > sandboxesMaxFields {
		lines = append(lines, adapter.Line{
			Text: fmt.Sprintf("%d more workspaces do not show here.", len(sorted)-sandboxesMaxFields),
			Kind: "sub",
		})
	}
	return adapter.Card{
		ID:      "sandboxes",
		Title:   "Agents use gc-task",
		Who:     "person",
		State:   stepDone,
		Rev:     rev,
		Lines:   lines,
		Fields:  fields,
		Actions: []adapter.Action{{ID: "save", Text: "Save", Look: "main", Form: true}},
	}
}
