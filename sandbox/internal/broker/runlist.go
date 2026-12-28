package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// The list of runs. The program of a run is in its sandbox and does not end
// with the broker. The list tells the next broker which runs are active, so
// that it does not pause or delete their sandboxes, and connects each one again
// when its client comes back (stream2.go). The list has no token, only the
// SHA-256 of a token.

// tokenHash is the form of a run token that the broker keeps.
func tokenHash(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

type runList struct {
	saveMu sync.Mutex // one write at a time
	once   sync.Once
	loaded []savedRun // the list at the start of the broker

	// For these, Manager.mu is held. gone has the runs of the list whose sandbox
	// is not there. They stay in the list until the next start of a broker: when
	// this version has a fault and the old one starts again, it finds them.
	gone    []savedRun
	written map[string]bool // the runs in the last good write
}

// The states of a run in the list, for the next broker. A normal run has none.
const (
	runAway     = "away"     // it had no client for some time
	runStopping = "stopping" // the broker stops its program
	runGone     = "gone"     // this broker did not find its sandbox
)

// savedRun is a run in the list. A new version of the broker can add fields.
// It must not change the meaning of one: the old version reads the list after a
// return to it.
type savedRun struct {
	ID            string    `json:"id"`
	Key           key.Key   `json:"key"`
	SandboxID     string    `json:"sandbox"`
	Session       string    `json:"session"`
	Program       string    `json:"program"`
	NoWait        bool      `json:"no_wait,omitempty"`
	Started       time.Time `json:"started"`
	AgentName     string    `json:"agent_name,omitempty"`
	ExternalRunID string    `json:"external_run_id,omitempty"`
	TaskTool      bool      `json:"task_tool,omitempty"`
	Workdir       string    `json:"workdir,omitempty"`
	NoMacOS       bool      `json:"no_macos,omitempty"`
	Linux         bool      `json:"linux,omitempty"`
	JobSHA256     string    `json:"job_token_sha256,omitempty"`
	GHSHA256      string    `json:"github_token_sha256,omitempty"`
	State         string    `json:"state,omitempty"`
	GoneAt        time.Time `json:"gone_at,omitzero"` // the start of the broker with the state "gone"
}

// goneTime is the time in which an old version can come back and find a run that
// the new version did not find. After it, the update does not wait for the run.
const goneTime = 10 * time.Minute

type savedRuns struct {
	Runs []savedRun `json:"runs"`
}

// loadRuns reads the list one time. A list that cannot be read gets the name
// <file>.bad, and the broker starts with no run.
func (m *Manager) loadRuns() []savedRun {
	m.list.once.Do(func() {
		if m.cfg.RunsFile == "" {
			return
		}
		b, err := os.ReadFile(m.cfg.RunsFile)
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		var s savedRuns
		if err == nil {
			err = json.Unmarshal(b, &s)
		}
		if err != nil {
			setAside(m.cfg.RunsFile, err, log.Printf)
			return
		}
		m.list.loaded = s.Runs
	})
	return m.list.loaded
}

// saveRuns writes the list. With a fault, the runs continue. Only a broker stop
// before the next good write loses the change (see Continues).
func (m *Manager) saveRuns() {
	if m.cfg.RunsFile == "" {
		return
	}
	m.list.saveMu.Lock()
	defer m.list.saveMu.Unlock()
	s := savedRuns{Runs: []savedRun{}}
	m.mu.Lock()
	for _, rs := range m.runs {
		r := rs.run
		if r.Session == "" {
			continue
		}
		s.Runs = append(s.Runs, savedRun{ID: r.ID, Key: r.Key, SandboxID: r.SandboxID, Session: r.Session, Program: r.Program,
			NoWait: r.NoWait, Started: r.Started, AgentName: rs.agent, ExternalRunID: r.ExternalRunID, TaskTool: r.TaskTool,
			Workdir: rs.grant.Workdir, NoMacOS: rs.grant.NoMacOS, Linux: rs.grant.Linux,
			JobSHA256: rs.jobHash, GHSHA256: rs.ghHash, State: r.State})
	}
	s.Runs = append(s.Runs, m.list.gone...)
	m.mu.Unlock()
	slices.SortFunc(s.Runs, func(a, b savedRun) int { return strings.Compare(a.ID, b.ID) })
	b, _ := json.MarshalIndent(s, "", " ")
	err := os.MkdirAll(filepath.Dir(m.cfg.RunsFile), 0o700)
	if err == nil {
		err = os.WriteFile(m.cfg.RunsFile+".tmp", b, 0o600)
	}
	if err == nil {
		err = os.Rename(m.cfg.RunsFile+".tmp", m.cfg.RunsFile)
	}
	if err != nil {
		log.Printf("runs: the list was not written: %v", err)
		return
	}
	written := map[string]bool{}
	for _, r := range s.Runs {
		written[r.ID] = true
	}
	m.mu.Lock()
	m.list.written = written
	m.mu.Unlock()
}

// SetSession records the execd session of a run, before its program starts.
// From now on the run is in the list, and AttachRun gives it. It gives false
// when the run ended, or when it cannot come back after a broker start (no
// RunsFile).
func (m *Manager) SetSession(id, session string) bool {
	m.mu.Lock()
	rs := m.runs[id]
	if rs != nil && !rs.closed {
		rs.run.Session = session
	}
	m.mu.Unlock()
	if rs == nil || m.cfg.RunsFile == "" {
		return false
	}
	m.saveRuns()
	return true
}

// SetState records the state of a run for the next broker.
func (m *Manager) SetState(id, state string) {
	m.mu.Lock()
	rs := m.runs[id]
	same := rs == nil || rs.closed || rs.run.State == state
	if !same {
		rs.run.State = state
	}
	m.mu.Unlock()
	if !same {
		m.saveRuns()
	}
}

// AttachRun gives a run with a session, with the address of its sandbox as it
// is now. ok is false for a run that the broker does not know.
func (m *Manager) AttachRun(ctx context.Context, id string) (run Run, ok bool, err error) {
	m.mu.Lock()
	rs := m.runs[id]
	if rs == nil || rs.closed || rs.run.Session == "" {
		m.mu.Unlock()
		return Run{}, false, nil
	}
	run = rs.run
	m.mu.Unlock()
	run.Endpoint, err = m.sb.ExecdEndpoint(ctx, run.SandboxID)
	return run, true, err
}

// Continues reports if the run continues after a stop of the broker: it is in
// the list on the disk. When the last write failed, it writes the list again.
func (m *Manager) Continues(id string) bool {
	look := func() (written, there bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		rs := m.runs[id]
		there = rs != nil && !rs.closed && rs.run.Session != "" ||
			slices.ContainsFunc(m.list.gone, func(r savedRun) bool { return r.ID == id })
		return m.list.written[id], there
	}
	if m.cfg.RunsFile == "" {
		return false
	}
	written, there := look()
	if there && !written {
		m.saveRuns()
		written, there = look()
	}
	return there && written
}

// caUploadTime bounds the upload of the CA of the GitHub proxy at the start.
const caUploadTime = 10 * time.Second

// RestoreRuns makes the runs of the list active again and gives them. Call it
// one time, after Rebuild, when Jobs and GitHub are set, and before the first
// request. gone has the IDs of the normal runs whose sandbox is gone.
func (m *Manager) RestoreRuns(ctx context.Context) (runs []Run, gone []string) {
	var out []Run
	needCA := map[string]bool{}
	keepTaskFiles := map[string]string{}
	for _, r := range m.loadRuns() {
		rs := &runState{run: Run{ID: r.ID, KeyID: r.Key.ID(), Key: r.Key, SandboxID: r.SandboxID, Program: r.Program, NoWait: r.NoWait,
			ExternalRunID: r.ExternalRunID, TaskTool: r.TaskTool,
			Session: r.Session, Started: r.Started}, keyID: r.Key.ID(), agent: r.AgentName, taken: true}
		switch {
		case r.State != runGone:
			rs.run.State = r.State
		case time.Since(r.GoneAt) > goneTime:
			rs.run.State = runAway
		}
		if r.ID == "" || r.Session == "" || !m.adopt(rs) {
			log.Printf("run %s of key %s: its sandbox is gone", r.ID, r.Key.ID())
			if r.ID != "" && r.State == "" {
				gone = append(gone, r.ID)
				r.State, r.GoneAt = runGone, time.Now()
				m.mu.Lock()
				m.list.gone = append(m.list.gone, r)
				m.mu.Unlock()
				if r.JobSHA256 != "" && r.TaskTool && m.Jobs != nil {
					m.Jobs.MarkGone(r.JobSHA256, r.GoneAt.Add(goneTime))
					keepTaskFiles[r.ID] = r.Key.Platform
				}
			} else if r.ID != "" && r.State == runGone && time.Since(r.GoneAt) <= goneTime && r.JobSHA256 != "" && r.TaskTool && m.Jobs != nil {
				m.Jobs.MarkGone(r.JobSHA256, r.GoneAt.Add(goneTime))
				keepTaskFiles[r.ID] = r.Key.Platform
			}
			continue
		}
		if r.TaskTool {
			keepTaskFiles[r.ID] = r.Key.Platform
		}
		gh, err := m.ghToken(r.Key, r.AgentName)
		if err != nil {
			log.Printf("run %s: %v", r.ID, err)
		}
		if r.JobSHA256 != "" && m.Jobs != nil {
			rs.jobHash = r.JobSHA256
			rs.grant = JobGrant{
				RunID: r.ID, ExternalRunID: r.ExternalRunID, TaskTool: r.TaskTool,
				Key: r.Key, Workdir: r.Workdir, GHToken: gh, AgentName: r.AgentName,
				UID: m.cfg.SandboxUID, GID: m.cfg.SandboxGID, NoMacOS: r.NoMacOS, Linux: r.Linux,
			}
			m.Jobs.Regrant(r.JobSHA256, rs.grant)
		}
		if r.GHSHA256 != "" && m.GitHub != nil && gh != "" {
			rs.ghHash = r.GHSHA256
			m.GitHub.Regrant(r.GHSHA256, r.Key, gh)
			needCA[r.SandboxID] = true
		}
		out = append(out, rs.run)
	}
	m.TaskTool.Restore(keepTaskFiles)
	// The GitHub proxy can have a new CA (see NewGitHubProxy).
	cctx, cancel := context.WithTimeout(ctx, caUploadTime)
	defer cancel()
	var wg sync.WaitGroup
	for id := range needCA {
		wg.Go(func() {
			if err := m.sb.UploadFile(cctx, id, githubCAPath, 0o600, m.GitHub.CAPEM()); err != nil {
				log.Printf("sandbox %s: the CA of the GitHub proxy was not updated, so gh and git fail there until the next run: %v", id, err)
			}
		})
	}
	wg.Wait()
	if m.cfg.RunsFile != "" && len(m.loadRuns()) > 0 {
		m.saveRuns()
		log.Printf("runs: %d of %d run(s) from before the start continue", len(out), len(m.loadRuns()))
	}
	return out, gone
}

// adopt puts a run of the list into the table, with its sandbox.
func (m *Manager) adopt(rs *runState) bool {
	m.mu.Lock()
	ks := m.keys[rs.keyID]
	m.mu.Unlock()
	if ks == nil {
		return false
	}
	ks.mu.Lock()
	defer ks.mu.Unlock()
	for _, sb := range append([]*sandbox{ks.primary}, ks.extras...) {
		if sb != nil && sb.id == rs.run.SandboxID && !sb.paused {
			rs.sb = sb
			sb.active++
			ks.active++
			m.mu.Lock()
			m.runs[rs.run.ID] = rs
			m.mu.Unlock()
			return true
		}
	}
	return false
}
