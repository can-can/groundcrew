package broker

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// jobReadTime is the time to read a new job with its patch (MaxJobPatch).
const jobReadTime = 5 * time.Minute

// JobsHandler is the job API that sandboxes reach through sandbox-relay (port 18081).
// Each call carries the run's job token as a Bearer token.
func JobsHandler(s *JobService) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		submitJob(s, w, r, bearer(r), nil)
	})
	mux.HandleFunc("GET /v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		js, err := s.List(bearer(r))
		jobReply(w, js, err)
	})
	mux.HandleFunc("GET /v1/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		if v := r.URL.Query().Get("wait"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				jobReply(w, nil, jobErr(400, "wait must be seconds"))
				return
			}
			if n > 0 {
				jobReply(w, nil, jobErr(400, "%s", asyncOnlyMsg))
				return
			}
		}
		j, err := s.Status(bearer(r), r.PathValue("id"))
		jobReply(w, j, err)
	})
	mux.HandleFunc("POST /v1/jobs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		j, err := s.Cancel(bearer(r), r.PathValue("id"))
		jobReply(w, j, err)
	})
	return mux
}

// submitJob reads a job from the request and sends it with the job token tok. check (nil:
// none) can refuse the job.
func submitJob(s *JobService, w http.ResponseWriter, r *http.Request, tok string, check func(JobSpec) error) {
	// The patch can be large: only a run that has a token can send it, and not
	// without an end. After an error, the server does not read the rest.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(jobReadTime))
	if _, err := s.GrantOf(tok); err != nil {
		w.Header().Set("Connection", "close")
		jobReply(w, nil, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxJobPatch+(1<<20))
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		jobReply(w, nil, jobErr(400, "read request: %v", err))
		return
	}
	defer r.MultipartForm.RemoveAll()
	var sp JobSpec
	if err := json.Unmarshal([]byte(r.FormValue("spec")), &sp); err != nil {
		jobReply(w, nil, jobErr(400, "spec: %v", err))
		return
	}
	if check != nil {
		if err := check(sp); err != nil {
			jobReply(w, nil, err)
			return
		}
	}
	var patch []byte
	if f, _, err := r.FormFile("patch"); err == nil {
		patch, err = io.ReadAll(io.LimitReader(f, MaxJobPatch+1))
		f.Close()
		if err != nil {
			jobReply(w, nil, jobErr(400, "read patch: %v", err))
			return
		}
	}
	j, err := s.Submit(tok, sp, patch)
	if err == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
	}
	jobReply(w, j, err)
}

func bearer(r *http.Request) string {
	return strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
}

func jobReply(w http.ResponseWriter, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		status := http.StatusInternalServerError
		var je *JobError
		if errors.As(err, &je) {
			status = je.Status
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

// SandboxAPI is JobsHandler(s) plus the audio API, the Mobbin API and the web
// fetch API, when they are on.
func SandboxAPI(s *JobService, a *AudioService, mb *MobbinService, wf *WebFetchService, more ...SandboxRoutes) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", JobsHandler(s))
	if a.On() {
		mux.Handle("POST /v1/audio", a)
	}
	if mb.On() {
		mb.routes(mux)
	}
	if wf.On() {
		mux.Handle("POST /v1/webfetch", wf)
	}
	for _, m := range more {
		if m.On() {
			m.routes(mux)
		}
	}
	return mux
}

// SandboxRoutes is one more API for the sandboxes (for example the connector).
type SandboxRoutes interface {
	On() bool
	routes(mux *http.ServeMux)
}
