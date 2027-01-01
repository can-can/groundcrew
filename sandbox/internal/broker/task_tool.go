package broker

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/tasktool"
)

const (
	taskToolBodyMax       = 1 << 20
	taskToolMaxOutFiles   = 5
	taskToolMaxConcurrent = 4
	taskToolMaxStaged     = 20
	taskToolFileTTL       = 10 * time.Minute
	taskToolSweepInterval = time.Minute
)

var (
	errToolUnsupported = errors.New("task tool unsupported")
	errTooManyFiles    = errors.New("Nothing was sent. One command can have " + tasktool.LimitText() + ". Use fewer or smaller files and run the command again now.")
	errFilesBusy       = errors.New("Wait for the operation that runs.")

	taskOpRe = regexp.MustCompile(`^[a-z]{1,20}$`)
	hex32Re  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	reqIDRe  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// TaskToolService passes gc-task operations and files between a sandbox run
// (port 8091) and the adapter of its task platform (port 8090).
type TaskToolService struct {
	Jobs     *JobService
	Adapters *Adapters
	Dir      string // <state volume>/task-files

	// Test hooks. Zero/nil uses the production defaults above.
	maxFileBytes int64
	maxRunBytes  int64
	fileTTL      time.Duration
	now          func() time.Time
	onJoin       func()

	mu      sync.Mutex
	runs    map[string]*taskRunState
	inOwner map[string]inFileOwner // file ID -> run and platform
}

type taskRunState struct {
	ctx      context.Context
	cancel   context.CancelFunc
	ended    bool
	inflight map[string]*inflightOp // by request_id
	wg       sync.WaitGroup
}

type inflightOp struct {
	done   chan struct{}
	files  []adapter.ToolFile // in use until done
	status int
	body   []byte
	kind   string
}

type inFileOwner struct {
	runID    string
	platform string
	request  string // the request_id of its command; "" from an older gc-task and after a restart
}

type taskToolReq struct {
	RequestID string           `json:"request_id"`
	Task      string           `json:"task,omitempty"`
	Args      json.RawMessage  `json:"args,omitempty"`
	Files     []taskToolInFile `json:"files,omitempty"`
}

type taskToolInFile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// On reports whether the task tool routes are mounted on the sandbox API.
func (s *TaskToolService) On() bool { return s != nil && s.Jobs != nil && s.Adapters != nil }

func (s *TaskToolService) routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/task/{op}", s.postOp)
	mux.HandleFunc("PUT /v1/task/files/{id}", s.putInFile)
	mux.HandleFunc("GET /v1/task/files/{id}", s.getOutFile)
}

func (s *TaskToolService) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *TaskToolService) ttl() time.Duration {
	if s.fileTTL > 0 {
		return s.fileTTL
	}
	return taskToolFileTTL
}

func (s *TaskToolService) maxFile() int64 {
	if s.maxFileBytes > 0 {
		return s.maxFileBytes
	}
	return tasktool.MaxFileBytes
}

func (s *TaskToolService) maxRun() int64 {
	if s.maxRunBytes > 0 {
		return s.maxRunBytes
	}
	return tasktool.MaxTotalBytes
}

func (s *TaskToolService) initLocked() {
	if s.runs == nil {
		s.runs = map[string]*taskRunState{}
		s.inOwner = map[string]inFileOwner{}
	}
}

// enterRun acquires a usage reference on runID if it has not ended.
func (s *TaskToolService) enterRun(runID string) (*taskRunState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	rs := s.runs[runID]
	if rs == nil {
		ctx, cancel := context.WithCancel(context.Background())
		rs = &taskRunState{ctx: ctx, cancel: cancel, inflight: map[string]*inflightOp{}}
		s.runs[runID] = rs
	}
	if rs.ended {
		return nil, false
	}
	rs.wg.Add(1)
	return rs, true
}

// EndRun cancels active operations of runID, waits for them to stop, and
// deletes its file folder.
func (s *TaskToolService) EndRun(runID string) {
	if s == nil || runID == "" {
		return
	}
	s.mu.Lock()
	s.initLocked()
	rs := s.runs[runID]
	if rs == nil {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rs = &taskRunState{ctx: ctx, cancel: cancel, ended: true, inflight: map[string]*inflightOp{}}
		s.runs[runID] = rs
	} else {
		rs.ended = true
		rs.cancel()
	}
	s.mu.Unlock()

	rs.wg.Wait()

	s.mu.Lock()
	for id, own := range s.inOwner {
		if own.runID == runID {
			delete(s.inOwner, id)
		}
	}
	delete(s.runs, runID)
	s.mu.Unlock()

	if s.Dir != "" && safeRunDir(runID) {
		if err := os.RemoveAll(filepath.Join(s.Dir, runID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("task-tool: remove files of run %s: %v", runID, err)
		}
	}
}

// Restore keeps file folders of runs that continue (runID -> platform),
// re-indexes their uploaded input files, and removes all other folders.
func (s *TaskToolService) Restore(keep map[string]string) {
	if s == nil || s.Dir == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	_ = os.RemoveAll(filepath.Join(s.Dir, "_staged"))
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		runID := e.Name()
		platform, ok := keep[runID]
		if !ok {
			_ = os.RemoveAll(filepath.Join(s.Dir, runID))
			continue
		}
		inEntries, err := os.ReadDir(filepath.Join(s.Dir, runID, "in"))
		if err != nil {
			continue
		}
		for _, fe := range inEntries {
			if hex32Re.MatchString(fe.Name()) && !fe.IsDir() {
				s.inOwner[fe.Name()] = inFileOwner{runID: runID, platform: platform}
			}
		}
	}
}

// Run periodically deletes files that were not used for fileTTL.
func (s *TaskToolService) Run(ctx context.Context) {
	if s == nil || s.Dir == "" {
		return
	}
	t := time.NewTicker(taskToolSweepInterval)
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

// Sweep removes files older than fileTTL since their last use.
func (s *TaskToolService) Sweep(now time.Time) {
	if s == nil || s.Dir == "" {
		return
	}
	ttl := s.ttl()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()

	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return
	}
	sweepDir := func(dir string, isIn bool) {
		files, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, fe := range files {
			if fe.IsDir() {
				continue
			}
			p := filepath.Join(dir, fe.Name())
			st, err := os.Lstat(p)
			if err != nil || !st.Mode().IsRegular() {
				continue
			}
			if now.Sub(st.ModTime()) > ttl {
				_ = os.Remove(p)
				if isIn {
					delete(s.inOwner, fe.Name())
				}
			}
		}
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if name == "_staged" {
			plats, _ := os.ReadDir(filepath.Join(s.Dir, "_staged"))
			for _, pe := range plats {
				if pe.IsDir() {
					sweepDir(filepath.Join(s.Dir, "_staged", pe.Name()), false)
				}
			}
			continue
		}
		sweepDir(filepath.Join(s.Dir, name, "in"), true)
		sweepDir(filepath.Join(s.Dir, name, "out"), false)
	}
}

func (s *TaskToolService) authSandbox(w http.ResponseWriter, r *http.Request) (JobGrant, bool) {
	tok := bearer(r)
	g, err := s.Jobs.GrantOf(tok)
	if err != nil {
		if s.Jobs.IsGone(tok) {
			writeTaskJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "This run is not ready after a broker restart. Try again."})
			return JobGrant{}, false
		}
		jobReply(w, nil, err)
		return JobGrant{}, false
	}
	if !g.TaskTool {
		writeTaskJSON(w, http.StatusNotFound, map[string]string{"error": "This task has no task platform tool."})
		return JobGrant{}, false
	}
	if !safeRunDir(g.RunID) {
		writeTaskJSON(w, http.StatusInternalServerError, map[string]string{"error": "run has no valid ID"})
		return JobGrant{}, false
	}
	return g, true
}

func (s *TaskToolService) postOp(w http.ResponseWriter, r *http.Request) {
	start := s.clock()
	g, ok := s.authSandbox(w, r)
	if !ok {
		return
	}
	op := r.PathValue("op")
	if !taskOpRe.MatchString(op) {
		writeTaskJSON(w, http.StatusBadRequest, map[string]string{"error": "bad operation name"})
		logTaskOp(g.RunID, op, s.clock().Sub(start), "bad_request")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, taskToolBodyMax))
	var large *http.MaxBytesError
	if errors.As(err, &large) {
		writeTaskJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body is too large"})
		logTaskOp(g.RunID, op, s.clock().Sub(start), "too_large")
		return
	}
	if err != nil {
		writeTaskJSON(w, http.StatusBadRequest, map[string]string{"error": "read request: " + err.Error()})
		logTaskOp(g.RunID, op, s.clock().Sub(start), "bad_request")
		return
	}
	var req taskToolReq
	if err := json.Unmarshal(raw, &req); err != nil {
		writeTaskJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request body: " + err.Error()})
		logTaskOp(g.RunID, op, s.clock().Sub(start), "bad_request")
		return
	}
	if !reqIDRe.MatchString(req.RequestID) {
		writeTaskJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request_id"})
		logTaskOp(g.RunID, op, s.clock().Sub(start), "bad_request")
		return
	}
	if len(req.Files) > tasktool.MaxFiles {
		writeTaskJSON(w, http.StatusBadRequest, map[string]string{"error": errTooManyFiles.Error()})
		logTaskOp(g.RunID, op, s.clock().Sub(start), "bad_request")
		return
	}
	for _, f := range req.Files {
		if !hex32Re.MatchString(f.ID) || !validFileName(f.Name) {
			writeTaskJSON(w, http.StatusBadRequest, map[string]string{"error": "bad file reference"})
			logTaskOp(g.RunID, op, s.clock().Sub(start), "bad_request")
			return
		}
	}

	rs, alive := s.enterRun(g.RunID)
	if !alive {
		writeTaskJSON(w, http.StatusUnauthorized, map[string]string{"error": "this run ended"})
		return
	}
	defer rs.wg.Done()

	// The check and the entry in rs.inflight are one step: after it, no upload of a
	// different command can take the place of these files.
	s.mu.Lock()
	files, missing := s.checkInFilesLocked(g.RunID, req.Files)
	if len(missing) > 0 {
		s.mu.Unlock()
		writeTaskJSON(w, http.StatusGone, map[string]any{
			"error":   "One or more files are not there. Send them again.",
			"missing": missing,
		})
		logTaskOp(g.RunID, op, s.clock().Sub(start), "missing_files")
		return
	}
	if rs.ended {
		s.mu.Unlock()
		writeTaskJSON(w, http.StatusUnauthorized, map[string]string{"error": "this run ended"})
		return
	}
	call, joined := rs.inflight[req.RequestID]
	if !joined {
		if len(rs.inflight) >= taskToolMaxConcurrent {
			s.mu.Unlock()
			writeTaskJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Wait for the operation that runs."})
			logTaskOp(g.RunID, op, s.clock().Sub(start), "busy")
			return
		}
		call = &inflightOp{done: make(chan struct{}), files: files}
		rs.inflight[req.RequestID] = call
		rs.wg.Add(1)
		go s.execOp(rs, call, g, op, req, files)
	}
	s.mu.Unlock()
	if joined && s.onJoin != nil {
		s.onJoin()
	}

	select {
	case <-call.done:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(call.status)
		_, _ = w.Write(call.body)
		logTaskOp(g.RunID, op, s.clock().Sub(start), call.kind)
	case <-r.Context().Done():
		logTaskOp(g.RunID, op, s.clock().Sub(start), "canceled")
	}
}

func (s *TaskToolService) execOp(rs *taskRunState, call *inflightOp, g JobGrant, op string, req taskToolReq, files []adapter.ToolFile) {
	defer func() {
		if call.status == http.StatusOK || call.status == http.StatusConflict {
			s.deleteInFiles(g.RunID, files)
		}
		s.mu.Lock()
		if rs.inflight[req.RequestID] == call {
			delete(rs.inflight, req.RequestID)
		}
		s.mu.Unlock()
		close(call.done)
		rs.wg.Done()
	}()

	set := func(status int, kind string, v any) {
		b, _ := json.Marshal(v)
		call.status = status
		call.kind = kind
		call.body = append(b, '\n')
	}

	pl := s.Adapters.installed(g.Key.Platform)
	if pl == nil {
		set(http.StatusConflict, "unsupported", map[string]string{"error": "This task platform cannot do this here."})
		return
	}
	params := adapter.ToolParams{
		Key:           adapter.KeyOf(g.Key),
		ExternalRunID: g.ExternalRunID,
		RequestID:     req.RequestID,
		Op:            op,
		Task:          req.Task,
		Args:          req.Args,
		Files:         files,
	}
	res, err := pl.ToolCall(rs.ctx, params)
	switch {
	case errors.Is(err, errToolUnsupported):
		set(http.StatusConflict, "unsupported", map[string]string{"error": "This task platform cannot do this here."})
		return
	case err != nil:
		kind := "away"
		if rs.ctx.Err() != nil {
			kind = "canceled"
		}
		set(http.StatusServiceUnavailable, kind, map[string]string{"error": "The task platform does not answer. Try again."})
		return
	case res.Refused != "":
		set(http.StatusConflict, "refused", map[string]string{"error": safetext.Secrets(res.Refused)})
		return
	}

	outFiles, err := s.claimOutFiles(g.RunID, g.Key.Platform, res.Files)
	if err != nil {
		set(http.StatusServiceUnavailable, "away", map[string]string{"error": "The task platform gave a file that is not there. Try again."})
		return
	}
	var ans struct {
		Result json.RawMessage    `json:"result,omitempty"`
		Files  []adapter.ToolFile `json:"files,omitempty"`
	}
	ans.Result = res.Result
	ans.Files = outFiles
	set(http.StatusOK, "ok", ans)
}

func (s *TaskToolService) deleteInFiles(runID string, files []adapter.ToolFile) {
	if len(files) == 0 || s.Dir == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range files {
		_ = os.Remove(filepath.Join(s.Dir, runID, "in", f.ID))
		if own, ok := s.inOwner[f.ID]; ok && own.runID == runID {
			delete(s.inOwner, f.ID)
		}
	}
}

func (s *TaskToolService) checkInFilesLocked(runID string, files []taskToolInFile) ([]adapter.ToolFile, []string) {
	if len(files) == 0 {
		return nil, nil
	}
	now := s.clock()
	ttl := s.ttl()
	s.initLocked()

	var out []adapter.ToolFile
	var missing []string
	for _, f := range files {
		p := filepath.Join(s.Dir, runID, "in", f.ID)
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() {
			missing = append(missing, f.ID)
			continue
		}
		if now.Sub(st.ModTime()) > ttl {
			_ = os.Remove(p)
			delete(s.inOwner, f.ID)
			missing = append(missing, f.ID)
			continue
		}
		_ = os.Chtimes(p, now, now)
		out = append(out, adapter.ToolFile{ID: f.ID, Name: f.Name, Size: st.Size()})
	}
	return out, missing
}

func (s *TaskToolService) claimOutFiles(runID, platform string, files []adapter.ToolFile) ([]adapter.ToolFile, error) {
	if len(files) == 0 {
		return nil, nil
	}
	if len(files) > taskToolMaxOutFiles {
		return nil, errors.New("too many output files")
	}
	now := s.clock()
	outDir := filepath.Join(s.Dir, runID, "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]adapter.ToolFile, 0, len(files))
	for _, f := range files {
		if !hex32Re.MatchString(f.ID) || !validFileName(f.Name) {
			return nil, errors.New("bad output file")
		}
		dst := filepath.Join(outDir, f.ID)
		staged := filepath.Join(s.Dir, "_staged", platform, f.ID)
		if st, err := os.Lstat(staged); err == nil && st.Mode().IsRegular() {
			if err := os.Rename(staged, dst); err != nil {
				return nil, err
			}
			_ = os.Chmod(dst, 0o600)
			_ = os.Chtimes(dst, now, now)
			f.Size = st.Size()
			out = append(out, f)
			continue
		}
		// Allow a retry whose output file was already moved into this run.
		if st, err := os.Lstat(dst); err == nil && st.Mode().IsRegular() {
			_ = os.Chtimes(dst, now, now)
			f.Size = st.Size()
			out = append(out, f)
			continue
		}
		return nil, fmt.Errorf("missing staged file %s", f.ID)
	}
	return out, nil
}

func (s *TaskToolService) putInFile(w http.ResponseWriter, r *http.Request) {
	g, ok := s.authSandbox(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !hex32Re.MatchString(id) {
		writeTaskJSON(w, http.StatusBadRequest, map[string]string{"error": "file ID must be 32 lowercase hex characters"})
		return
	}
	owner := inFileOwner{runID: g.RunID, platform: g.Key.Platform, request: r.URL.Query().Get("request")}
	if owner.request != "" && !reqIDRe.MatchString(owner.request) {
		writeTaskJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if s.Dir == "" {
		writeTaskJSON(w, http.StatusInternalServerError, map[string]string{"error": "task file storage is not configured"})
		return
	}
	rs, alive := s.enterRun(g.RunID)
	if !alive {
		writeTaskJSON(w, http.StatusUnauthorized, map[string]string{"error": "this run ended"})
		return
	}
	defer rs.wg.Done()
	defer bindRunDeadlines(rs.ctx, w)()

	inDir := filepath.Join(s.Dir, g.RunID, "in")
	if err := os.MkdirAll(inDir, 0o700); err != nil {
		writeTaskJSON(w, http.StatusInternalServerError, map[string]string{"error": "prepare file folder"})
		return
	}
	tmpPath, size, sum, err := writeLimitedTemp(inDir, r.Body, s.maxFile())
	if errors.Is(err, errFileTooLarge) {
		writeTaskJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "file exceeds the 50 MB limit"})
		return
	}
	if err != nil {
		if rs.ctx.Err() != nil {
			writeTaskJSON(w, http.StatusUnauthorized, map[string]string{"error": "this run ended"})
			return
		}
		writeTaskJSON(w, http.StatusBadRequest, map[string]string{"error": "read file: " + err.Error()})
		return
	}
	defer os.Remove(tmpPath)

	now := s.clock()
	ttl := s.ttl()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initLocked()
	if rs.ended {
		writeTaskJSON(w, http.StatusUnauthorized, map[string]string{"error": "this run ended"})
		return
	}
	if own, exists := s.inOwner[id]; exists && own.runID != g.RunID {
		writeTaskJSON(w, http.StatusConflict, map[string]string{"error": "file ID is in use"})
		return
	}

	dst := filepath.Join(inDir, id)
	if st, err := os.Lstat(dst); err == nil && st.Mode().IsRegular() {
		if now.Sub(st.ModTime()) <= ttl {
			oldSum, err := fileSHA256(dst)
			if err == nil && st.Size() == size && oldSum == sum {
				_ = os.Chtimes(dst, now, now)
				s.inOwner[id] = owner
				w.WriteHeader(http.StatusNoContent)
				return
			}
			writeTaskJSON(w, http.StatusConflict, map[string]string{"error": "A different file already uses this ID."})
			return
		}
		_ = os.Remove(dst)
		delete(s.inOwner, id)
	}

	switch err := s.makeRoomLocked(rs, inDir, owner.request, size, now); err {
	case nil:
	case errFilesBusy:
		writeTaskJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	default:
		writeTaskJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": err.Error()})
		return
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		writeTaskJSON(w, http.StatusInternalServerError, map[string]string{"error": "save file"})
		return
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		writeTaskJSON(w, http.StatusInternalServerError, map[string]string{"error": "save file"})
		return
	}
	_ = os.Chtimes(dst, now, now)
	s.inOwner[id] = owner
	w.WriteHeader(http.StatusNoContent)
}

// makeRoomLocked makes place for one more file of size bytes of the command request. The
// limits are for one command, and a run never keeps more than that on the disk. So the
// files that an earlier command left (it failed, or it was killed) go away, the oldest
// first. This is safe for a command that still tries: it gets 410 and sends them again.
// Only the files of an operation that runs stay.
func (s *TaskToolService) makeRoomLocked(rs *taskRunState, dir, request string, size int64, now time.Time) error {
	files := liveFiles(dir, now, s.ttl(), func(expired string) { delete(s.inOwner, expired) })
	busy := map[string]bool{}
	for _, call := range rs.inflight {
		for _, f := range call.files {
			busy[f.ID] = true
		}
	}
	drop := func(f liveFile) {
		_ = os.Remove(filepath.Join(dir, f.id))
		delete(s.inOwner, f.id)
	}
	var own, others []liveFile
	var ownBytes, total int64
	for _, f := range files {
		total += f.size
		if s.inOwner[f.id].request == request {
			own = append(own, f)
			ownBytes += f.size
		} else if !busy[f.id] {
			others = append(others, f)
		}
	}
	if len(own) >= tasktool.MaxFiles || ownBytes+size > s.maxRun() {
		// gc-task stops now. An older one gives no ID, so its next command has the same
		// request "": with these files still here, that one would fail too.
		for _, f := range own {
			if !busy[f.id] {
				drop(f)
			}
		}
		return errTooManyFiles
	}
	count := len(files)
	fits := func() bool { return count < tasktool.MaxFiles && total+size <= s.maxRun() }
	slices.SortFunc(others, func(a, b liveFile) int { return a.used.Compare(b.used) })
	for _, f := range others {
		if fits() {
			break
		}
		drop(f)
		count--
		total -= f.size
	}
	if !fits() {
		return errFilesBusy
	}
	return nil
}

func (s *TaskToolService) getOutFile(w http.ResponseWriter, r *http.Request) {
	g, ok := s.authSandbox(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !hex32Re.MatchString(id) {
		writeTaskJSON(w, http.StatusBadRequest, map[string]string{"error": "file ID must be 32 lowercase hex characters"})
		return
	}
	rs, alive := s.enterRun(g.RunID)
	if !alive {
		writeTaskJSON(w, http.StatusUnauthorized, map[string]string{"error": "this run ended"})
		return
	}
	defer rs.wg.Done()
	defer bindRunDeadlines(rs.ctx, w)()

	p := filepath.Join(s.Dir, g.RunID, "out", id)
	if !s.serveFile(w, p, false, id) {
		writeTaskJSON(w, http.StatusNotFound, map[string]string{"error": "file not found for this run"})
	}
}

func (s *TaskToolService) adapterGetFile(w http.ResponseWriter, r *http.Request, p *remotePlatform) {
	if s == nil || s.Dir == "" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	id := r.PathValue("id")
	if !hex32Re.MatchString(id) {
		http.Error(w, "file ID must be 32 lowercase hex characters", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.initLocked()
	own, ok := s.inOwner[id]
	s.mu.Unlock()
	if !ok || own.platform != p.name {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	rs, alive := s.enterRun(own.runID)
	if !alive {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer rs.wg.Done()
	defer bindRunDeadlines(rs.ctx, w)()

	if !s.serveFile(w, filepath.Join(s.Dir, own.runID, "in", id), true, id) {
		http.Error(w, "not found", http.StatusNotFound)
	}
}

func (s *TaskToolService) adapterPutFile(w http.ResponseWriter, r *http.Request, p *remotePlatform) {
	if s == nil || s.Dir == "" {
		http.Error(w, "task file storage is not configured", http.StatusInternalServerError)
		return
	}
	id := r.PathValue("id")
	if !hex32Re.MatchString(id) {
		http.Error(w, "file ID must be 32 lowercase hex characters", http.StatusBadRequest)
		return
	}
	stageDir := filepath.Join(s.Dir, "_staged", p.name)
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		http.Error(w, "prepare staging folder", http.StatusInternalServerError)
		return
	}
	tmpPath, _, _, err := writeLimitedTemp(stageDir, r.Body, s.maxFile())
	if errors.Is(err, errFileTooLarge) {
		http.Error(w, "file exceeds the 50 MB limit", http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		http.Error(w, "read file: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer os.Remove(tmpPath)

	now := s.clock()
	ttl := s.ttl()
	s.mu.Lock()
	defer s.mu.Unlock()
	dst := filepath.Join(stageDir, id)
	if _, err := os.Lstat(dst); errors.Is(err, fs.ErrNotExist) {
		if len(liveFiles(stageDir, now, ttl, nil)) >= taskToolMaxStaged {
			http.Error(w, "too many staged files", http.StatusRequestEntityTooLarge)
			return
		}
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		http.Error(w, "save file", http.StatusInternalServerError)
		return
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		http.Error(w, "save file", http.StatusInternalServerError)
		return
	}
	_ = os.Chtimes(dst, now, now)
	w.WriteHeader(http.StatusNoContent)
}

// bindRunDeadlines aborts slow reads or writes when the run ends so EndRun does
// not wait forever for a stalled client.
func bindRunDeadlines(runCtx context.Context, w http.ResponseWriter) func() {
	rc := http.NewResponseController(w)
	done := make(chan struct{})
	stop := context.AfterFunc(runCtx, func() {
		defer close(done)
		now := time.Now()
		_ = rc.SetReadDeadline(now)
		_ = rc.SetWriteDeadline(now)
	})
	return func() {
		if !stop() {
			<-done
		}
	}
}

func (s *TaskToolService) serveFile(w http.ResponseWriter, path string, isIn bool, id string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	now := s.clock()
	if now.Sub(st.ModTime()) > s.ttl() {
		_ = os.Remove(path)
		if isIn {
			s.mu.Lock()
			delete(s.inOwner, id)
			s.mu.Unlock()
		}
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	_ = os.Chtimes(path, now, now)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	_, _ = io.Copy(w, f)
	return true
}

var errFileTooLarge = errors.New("file too large")

func writeLimitedTemp(dir string, r io.Reader, limit int64) (path string, size int64, sum [sha256.Size]byte, err error) {
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return "", 0, sum, err
	}
	path = f.Name()
	h := sha256.New()
	n, rerr := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, limit+1))
	cerr := f.Close()
	if rerr != nil {
		_ = os.Remove(path)
		return "", 0, sum, rerr
	}
	if cerr != nil {
		_ = os.Remove(path)
		return "", 0, sum, cerr
	}
	if n > limit {
		_ = os.Remove(path)
		return "", 0, sum, errFileTooLarge
	}
	copy(sum[:], h.Sum(nil))
	return path, n, sum, nil
}

func fileSHA256(path string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, err
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

type liveFile struct {
	id   string
	size int64
	used time.Time
}

// liveFiles gives the files of dir, and removes those that nobody used for ttl.
func liveFiles(dir string, now time.Time, ttl time.Duration, onExpire func(string)) (files []liveFile) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if e.IsDir() || !hex32Re.MatchString(e.Name()) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if now.Sub(st.ModTime()) > ttl {
			_ = os.Remove(p)
			if onExpire != nil {
				onExpire(e.Name())
			}
			continue
		}
		files = append(files, liveFile{id: e.Name(), size: st.Size(), used: st.ModTime()})
	}
	return files
}

func safeRunDir(runID string) bool {
	return runID != "" && runID != "_staged" && !strings.ContainsAny(runID, "/\\.\x00")
}

func validFileName(name string) bool {
	return name != "" && len(name) <= 255 && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00\n\r")
}

func writeTaskJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func logTaskOp(runID, op string, d time.Duration, kind string) {
	log.Printf("task-tool: run=%s op=%s duration=%s kind=%s", runID, op, d.Round(time.Millisecond), kind)
}
