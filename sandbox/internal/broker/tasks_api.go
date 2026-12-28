package broker

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The API of the tasks. The portal and the run API have the same handlers. The
// run API also gets the report of the command groundcrew about itself.

const (
	// promptMax is the most characters of the prompt of a task.
	promptMax = 20000
	// taskBodyMax is the most bytes of a request. A prompt of promptMax
	// characters fits also when the JSON has each one as \uXXXX.
	taskBodyMax = 1 << 20
)

const (
	taskRunsNow = errBusy("This task runs now.")
	// errOldSandbox: see pageRun.lost.
	errOldSandbox = errBusy("The broker must first delete the old sandbox of this task. " +
		"Try again after some seconds. If this text stays, OpenSandbox does not answer.")
)

// programNames are the names of the programs in the texts for the person.
var programNames = map[string]string{wire.ProgramClaude: "Claude Code", wire.ProgramCodex: "Codex"}

// clientTextRe is the form of each value of a client report.
var clientTextRe = regexp.MustCompile(`^[A-Za-z0-9._-]{0,40}$`)

// taskRequest is the body of a request that starts a run of a task.
type taskRequest struct {
	Program  string `json:"program"`
	Prompt   string `json:"prompt"`
	Repo     string `json:"repo"`
	Ref      string `json:"ref"`
	Task     string `json:"task"`
	Continue bool   `json:"continue"`
}

// runAPIRoutes adds the task routes and the client report to the run API.
func (s *OnboardingService) runAPIRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	s.taskRoutes(mux, auth, "/v1", fromCommand)
	mux.HandleFunc("POST /v1/client", auth(func(w http.ResponseWriter, r *http.Request) {
		var in ClientReport
		if !readTaskBody(w, r, &in) {
			return
		}
		if err := s.SetClient(in); err != nil {
			apiFail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

// taskRoutes adds the task routes below root. from is the From of each run that
// these routes start.
func (s *OnboardingService) taskRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc, root, from string) {
	mux.HandleFunc("GET "+root+"/tasks", auth(func(w http.ResponseWriter, _ *http.Request) {
		adminReply(w, http.StatusOK, map[string][]PageRunView{"tasks": s.Runs.List()})
	}))
	mux.HandleFunc("GET "+root+"/tasks/{task}", auth(func(w http.ResponseWriter, r *http.Request) {
		after := 0
		if q := r.URL.Query().Get("after"); q != "" {
			n, err := strconv.Atoi(q)
			if err != nil || n < 0 {
				apiFail(w, r, errBadInput("The value after must be a line number: 0 or more."))
				return
			}
			after = n
		}
		v, ok := s.Runs.GetAfter(r.PathValue("task"), after)
		if !ok {
			apiFail(w, r, errNoTask)
			return
		}
		adminReply(w, http.StatusOK, v)
	}))
	mux.HandleFunc("POST "+root+"/tasks", auth(func(w http.ResponseWriter, r *http.Request) {
		var in taskRequest
		if !readTaskBody(w, r, &in) {
			return
		}
		v, err := s.startTask(PageRunSpec{
			Program: in.Program, Prompt: in.Prompt, Repo: in.Repo, Ref: in.Ref,
			Task: in.Task, Continue: in.Continue, From: from,
		})
		if err != nil {
			apiFail(w, r, err)
			return
		}
		adminReply(w, http.StatusCreated, v)
	}))
	mux.HandleFunc("POST "+root+"/tasks/{task}/stop", auth(func(w http.ResponseWriter, r *http.Request) {
		if err := s.Runs.Stop(r.PathValue("task")); err != nil {
			apiFail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}

// startTask checks the request of a person and starts the run. PageRuns.Start
// checks the values again, but the answers here must come in this order: a
// bad value, then the state of the task, then the sign-in.
func (s *OnboardingService) startTask(spec PageRunSpec) (PageRunView, error) {
	var none PageRunView
	spec.Prompt = strings.TrimSpace(spec.Prompt)
	if spec.Prompt == "" {
		return none, errBadInput("the prompt is empty")
	}
	if utf8.RuneCountInString(spec.Prompt) > promptMax {
		return none, errBadInput("The prompt has more than 20,000 characters.")
	}
	// Also for a continue, which does not use these values.
	if err := wire.RepoOK(repoOf(spec.Repo, spec.Ref)); err != nil {
		return none, errBadInput(err.Error())
	}
	if spec.Continue {
		v, ok := s.Runs.Get(spec.Task)
		if !ok {
			return none, errNoTask
		}
		if v.State == "running" {
			return none, taskRunsNow
		}
		spec.Program = v.Program
	} else {
		given := spec.Task
		if err := newTask(&spec); err != nil {
			return none, err
		}
		// Start replaces an old task with the same ID: a caller must not lose
		// a task in this way.
		if v, ok := s.Runs.Get(given); ok {
			if v.State == "running" {
				return none, taskRunsNow
			}
			return none, errBadInput(`There is a task with this ID. Set "continue" to continue it.`)
		}
	}
	if !goodSignIn(s.signIns()[spec.Program]) {
		return none, errNoSignIn("Connect " + programNames[spec.Program] + " on the Setup page first.")
	}
	return s.Runs.Start(spec)
}

// readTaskBody decodes the body into in. When it cannot, it answers and gives
// false.
func readTaskBody(w http.ResponseWriter, r *http.Request, in any) bool {
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, taskBodyMax)).Decode(in) != nil {
		adminFail(w, http.StatusBadRequest, "bad request body")
		return false
	}
	return true
}
