package broker

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
)

// routes adds the API of the page Setup to the page mux.
func (s *OnboardingService) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	// read decodes the body into in. When it cannot, it answers and gives false.
	read := func(w http.ResponseWriter, r *http.Request, in any) bool {
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(in) != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return false
		}
		return true
	}
	// answer gives the status good, or the status of err.
	answer := func(w http.ResponseWriter, r *http.Request, good int, err error) {
		if err != nil {
			apiFail(w, r, err)
			return
		}
		w.WriteHeader(good)
	}

	mux.HandleFunc("GET /api/onboarding", auth(func(w http.ResponseWriter, r *http.Request) {
		adminReply(w, http.StatusOK, s.View(r.Context()))
	}))
	mux.HandleFunc("POST /api/onboarding/host", auth(func(w http.ResponseWriter, r *http.Request) {
		var in HostChecks
		if !read(w, r, &in) {
			return
		}
		if err := s.SetHost(in); err != nil {
			answer(w, r, http.StatusOK, err)
			return
		}
		adminReply(w, http.StatusOK, s.View(r.Context()))
	}))
	// No answer and no log line has the token.
	mux.HandleFunc("POST /api/onboarding/github", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Token string `json:"token"`
			Skip  *bool  `json:"skip"`
		}
		if !read(w, r, &in) {
			return
		}
		if in.Token == "" && in.Skip != nil {
			answer(w, r, http.StatusNoContent, s.SkipGitHub(*in.Skip))
			return
		}
		answer(w, r, http.StatusNoContent, s.SetGitHub(r.Context(), in.Token))
	}))
	mux.HandleFunc("DELETE /api/onboarding/github", auth(func(w http.ResponseWriter, r *http.Request) {
		answer(w, r, http.StatusNoContent, s.RemoveGitHub())
	}))
	// The choice of the person for an optional part.
	mux.HandleFunc("POST /api/onboarding/parts", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Part   string `json:"part"`
			Choice string `json:"choice"`
		}
		if !read(w, r, &in) {
			return
		}
		answer(w, r, http.StatusNoContent, s.SetPart(in.Part, in.Choice))
	}))
	// The person leaves the onboarding, or finished it.
	mux.HandleFunc("POST /api/onboarding/flow", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Open *bool `json:"open"`
		}
		if !read(w, r, &in) {
			return
		}
		if in.Open == nil {
			adminFail(w, http.StatusBadRequest, "The value open must be true or false.")
			return
		}
		answer(w, r, http.StatusNoContent, s.SetFlow(*in.Open))
	}))
	// The answer comes at once; the page reads the result from
	// GET /api/onboarding.
	mux.HandleFunc("POST /api/onboarding/first-run", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Program string `json:"program"`
		}
		if !read(w, r, &in) {
			return
		}
		answer(w, r, http.StatusAccepted, s.StartFirstRun(in.Program))
	}))
}

// apiFail answers with the status and the text of err, for the routes of the
// onboarding and of the tasks.
func apiFail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		bad      errBadInput
		busy     errBusy
		noSignIn errNoSignIn
		partDone errPartDone
	)
	status := http.StatusInternalServerError
	switch {
	case errors.As(err, &bad):
		status = http.StatusBadRequest
	case errors.Is(err, errNoTask):
		status = http.StatusNotFound
	case errors.As(err, &busy), errors.As(err, &noSignIn), errors.As(err, &partDone):
		status = http.StatusConflict
	default:
		log.Printf("broker: %s: %v", r.URL.Path, err)
	}
	adminFail(w, status, err.Error())
}
