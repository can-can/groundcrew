package broker

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// The job service keeps its work in StateDir, so a broker stop does not lose
// it: state.json has the queue, the jobs that run and the wake-ups that are
// not sent, and <id>.patch has the patch of each job that is not done. The
// files have no token: the GitHub token and the test token of a saved job
// are read again after the start (JobService.GHToken, TestAccounts).

type savedJob struct {
	Job       Job     `json:"job"`
	Spec      JobSpec `json:"spec"`
	Key       key.Key `json:"key"`
	Workdir   string  `json:"workdir"`
	UID       int     `json:"uid"`
	GID       int     `json:"gid"`
	AgentName string  `json:"agent_name,omitempty"`
	Slot      int     `json:"slot,omitempty"`
	Attempt   int     `json:"attempt"`
	OnlyMac   string  `json:"only_mac,omitempty"`
}

// savedWake is a wake-up that the platform does not have yet. With Sent, it is on its
// way: the next broker sends it again with the same jobs, and so with the same ID.
type savedWake struct {
	Key  key.Key `json:"key"`
	Jobs []Job   `json:"jobs"`
	Sent bool    `json:"sent,omitempty"`
}

type savedState struct {
	Queue     []savedJob           `json:"queue"`
	Running   []savedJob           `json:"running"`
	Wakes     []savedWake          `json:"wakes,omitempty"`
	LastStart map[string]time.Time `json:"last_start,omitempty"`
	FailWoke  map[string]time.Time `json:"fail_woke,omitempty"` // JobService.failWoke
	Tries     []savedTry           `json:"tries,omitempty"`     // see jobs_tries.go
}

func (s *JobService) statePath() string { return filepath.Join(s.StateDir, "state.json") }

func (s *JobService) patchPath(id string) string { return filepath.Join(s.StateDir, id+".patch") }

// savePatch keeps the patch of a new job in StateDir.
func (s *JobService) savePatch(id string, patch []byte) error {
	if s.StateDir == "" || len(patch) == 0 {
		return nil
	}
	if err := os.MkdirAll(s.StateDir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(s.patchPath(id), patch, 0o600)
}

func (s *JobService) dropPatch(id string) {
	if s.StateDir != "" {
		_ = os.Remove(s.patchPath(id))
	}
}

func saved(jr *jobRun) savedJob {
	return savedJob{Job: jr.job, Spec: jr.spec, Key: jr.grant.Key, Workdir: jr.grant.Workdir, UID: jr.grant.UID, GID: jr.grant.GID,
		AgentName: jr.grant.AgentName, Slot: jr.slot, Attempt: jr.attempt, OnlyMac: jr.only}
}

// save writes state.json. Holds s.mu. An error is only logged: the jobs
// continue, and only a broker stop before the next good save loses work.
func (s *JobService) save() {
	if s.StateDir == "" {
		return
	}
	st := savedState{LastStart: s.lastStart, FailWoke: s.failWoke, Tries: s.savedTries()}
	for _, jr := range s.queue {
		st.Queue = append(st.Queue, saved(jr))
	}
	for _, jr := range s.jobs {
		if jr.job.State == JobRunning {
			st.Running = append(st.Running, saved(jr))
		}
	}
	wake := func(owner string, batch []pendingJob, sent bool) {
		w := savedWake{Key: s.wakeKeys[owner], Sent: sent}
		for _, pj := range batch {
			w.Jobs = append(w.Jobs, pj.job)
		}
		st.Wakes = append(st.Wakes, w)
	}
	for owner, batches := range s.unsent {
		for _, b := range batches {
			wake(owner, b, true)
		}
	}
	for owner, b := range s.pending {
		wake(owner, b, false)
	}
	b, _ := json.MarshalIndent(st, "", " ")
	err := os.MkdirAll(s.StateDir, 0o700)
	if err == nil {
		err = os.WriteFile(s.statePath()+".tmp", b, 0o600)
	}
	if err == nil {
		err = os.Rename(s.statePath()+".tmp", s.statePath())
	}
	if err != nil {
		log.Printf("macOS jobs: save the state: %v", err)
	}
}

// load makes the jobRun of a saved job. The tokens are read again.
func (s *JobService) load(sj savedJob) (*jobRun, error) {
	g := JobGrant{Key: sj.Key, Workdir: sj.Workdir, UID: sj.UID, GID: sj.GID, AgentName: sj.AgentName}
	jr := &jobRun{
		job: sj.Job, spec: sj.Spec, grant: g, owner: sj.Key.ID(), doneCh: make(chan struct{}), slot: sj.Slot, attempt: max(sj.Attempt, 1),
		buildKey: key.BuildVM(),
		dir:      sj.Job.Dir,
		workRoot: s.WorkRoot,
		only:     sj.OnlyMac,
		askToken: true,
	}
	if !jobIDRe.MatchString(sj.Job.ID) || jr.dir != filepath.Join(sj.Workdir, jobsDirName, sj.Job.ID) {
		return nil, errors.New("the saved job has a bad ID or folder")
	}
	if b, err := os.ReadFile(s.patchPath(sj.Job.ID)); err == nil {
		jr.patch = b
	} else if !errors.Is(err, os.ErrNotExist) {
		return jr, err
	}
	if sj.Spec.TestAccount != "" {
		tok, err := s.TestAccounts.token(sj.Key, sj.Spec.TestAccount)
		if err != nil {
			return jr, err
		}
		jr.testToken = tok
	}
	return jr, nil
}

// Restore reads state.json after a broker start: the queue is there again,
// each job that ran is followed again, and each wake-up that was not sent is
// sent. Call it one time, before Run and before the first Submit, with the
// context of Run.
func (s *JobService) Restore(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	if s.StateDir == "" {
		return
	}
	b, err := os.ReadFile(s.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var st savedState
	if err == nil {
		err = json.Unmarshal(b, &st)
	}
	if err != nil {
		log.Printf("macOS jobs: the saved state is not readable (%v); the service starts with no job", err)
		return
	}
	for owner, t := range st.LastStart {
		s.lastStart[owner] = t
	}
	for owner, t := range st.FailWoke {
		s.failWoke[owner] = t
	}
	s.loadTries(st.Tries)
	for _, w := range st.Wakes {
		owner := w.Key.ID()
		s.wakeKeys[owner] = w.Key
		var batch []pendingJob
		for _, j := range w.Jobs {
			batch = append(batch, pendingJob{job: j, dir: j.Dir})
		}
		if w.Sent && s.wakesUp(w.Key) {
			s.send(w.Key, batch)
		} else {
			s.pending[owner] = append(s.pending[owner], batch...)
		}
	}
	queued, running := 0, 0
	for _, sj := range st.Queue {
		jr, err := s.load(sj)
		if jr == nil {
			log.Printf("macOS jobs: a saved job was not restored: %v", err)
			continue
		}
		s.jobs[jr.job.ID] = jr
		s.wakeKeys[jr.owner] = jr.grant.Key
		if err == nil && jr.only != "" && s.Pool.byName(jr.only).M == nil {
			err = errors.New("its Mac is not there")
		}
		if err != nil {
			s.finish(jr, JobFailed, nil, "the broker started again and could not restore the job ("+err.Error()+"); send the job again")
			continue
		}
		jr.job.State = JobQueued
		s.queue = append(s.queue, jr)
		queued++
	}
	for _, sj := range st.Running {
		jr, err := s.load(sj)
		if jr == nil {
			log.Printf("macOS jobs: a saved job was not restored: %v", err)
			continue
		}
		s.jobs[jr.job.ID] = jr
		s.wakeKeys[jr.owner] = jr.grant.Key
		m := (*TartManager)(nil)
		if err == nil {
			m = s.Pool.reclaim(sj.Job.Host, jr.buildKey.ID(), jr.folder(), jr.isPlan(), jr.slot)
		}
		if m == nil {
			msg := "the broker started again and the Mac of the job is not there; send the job again"
			if err != nil {
				msg = "the broker started again and could not restore the job (" + err.Error() + "); send the job again"
			} else {
				log.Printf("macOS job %s ran on the Mac %s, which the broker does not know now: the broker does not follow the job, and the job ends as failed", jr.job.ID, sj.Job.Host)
			}
			s.finish(jr, JobFailed, nil, says(jr.spec.OS, msg))
			continue
		}
		jr.resumed = true
		s.start(ctx, m, jr)
		running++
	}
	for owner := range s.pending {
		s.wakeIfDone(s.wakeKeys[owner])
	}
	if queued+running+len(st.Wakes) > 0 {
		log.Printf("macOS jobs: after the broker start: %d job(s) in the queue again, %d job(s) that ran are followed again, %d wake-up(s) to send", queued, running, len(st.Wakes))
	}
	s.save()
}
