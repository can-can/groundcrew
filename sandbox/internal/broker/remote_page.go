package broker

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"
)

// The portal part of the remote entry: the switch, and the remote agents.

// RemoteAgentView is a remote agent that has a key.
type RemoteAgentView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Created   time.Time `json:"created"`
	LastUse   time.Time `json:"last_use"`
	Artifacts bool      `json:"artifacts"`
	Services  []string  `json:"services"`
}

// RemoteView is the answer of GET /api/remote. It has no key.
type RemoteView struct {
	On      bool   `json:"on"`      // the switch
	Opening bool   `json:"opening"` // the tunnel starts, and the broker looks at the address
	Open    bool   `json:"open"`    // the listener is open
	Locked  bool   `json:"locked"`  // it opens after the owner unlocks the secret store
	Host    string `json:"host"`
	Address string `json:"address"` // for the remote agent
	Target  string `json:"target"`  // the service of the address at Cloudflare
	HasKey  bool   `json:"has_key"` // the secret store has the key of the tunnel
	// Connected tells that the last look at the public address came back here. Lost is the
	// time since when it does not.
	Connected bool              `json:"connected"`
	Seen      *time.Time        `json:"seen,omitempty"`
	Lost      *time.Time        `json:"lost,omitempty"`
	Fault     string            `json:"fault,omitempty"`
	Agents    []RemoteAgentView `json:"agents"`
}

// View tells the state for the page.
func (e *RemoteEntry) View() RemoteView {
	locked := e.locked()
	_, noKey := e.Store.Get(secretTunnelKey)
	e.mu.Lock()
	e.load()
	v := RemoteView{On: e.st.On, Opening: e.opening, Open: e.srv != nil, Locked: locked, Host: e.st.Host, Target: RemoteTarget,
		HasKey: noKey == nil, Connected: e.srv != nil && !e.seen.IsZero() && e.lost.IsZero(), Fault: e.fault, Agents: []RemoteAgentView{}}
	if v.Host != "" {
		v.Address = "https://" + v.Host + remotePath
	}
	for _, t := range []struct {
		at  time.Time
		out **time.Time
	}{{e.seen, &v.Seen}, {e.lost, &v.Lost}} {
		if !t.at.IsZero() {
			*t.out = &t.at
		}
	}
	e.mu.Unlock()
	if v.On && !locked && !v.HasKey {
		v.Fault = "The key of the tunnel is gone. Give it again."
	}
	for _, a := range e.Agents.List() {
		s := e.Connectors.servicesOf(a.ref())
		if s == nil {
			s = []string{}
		}
		v.Agents = append(v.Agents, RemoteAgentView{a.ID, a.Name, a.Created, a.LastUse, a.Artifacts, s})
	}
	return v
}

// RemoteKey is the answer after a new key: the page shows it one time.
type RemoteKey struct {
	ID      string `json:"id"`
	Key     string `json:"key"`
	Address string `json:"address"`
}

func (e *RemoteEntry) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	read := func(w http.ResponseWriter, r *http.Request, v any) bool {
		err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(v)
		if err != nil && !errors.Is(err, io.EOF) { // no body is good: nothing is given
			adminFail(w, http.StatusBadRequest, "bad request body")
			return false
		}
		return true
	}
	done := func(w http.ResponseWriter, r *http.Request, v any, err error) {
		switch {
		case errors.Is(err, errNoOwnAgent):
			adminFail(w, http.StatusNotFound, err.Error())
		case err != nil:
			apiFail(w, r, err)
		case v != nil:
			adminReply(w, http.StatusOK, v)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
	mux.HandleFunc("GET /api/remote", auth(func(w http.ResponseWriter, _ *http.Request) {
		adminReply(w, http.StatusOK, e.View())
	}))
	mux.HandleFunc("POST /api/remote/open", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Address   string `json:"address"`
			TunnelKey string `json:"tunnel_key"`
		}
		if !read(w, r, &in) {
			return
		}
		if err := e.Open(in.Address, in.TunnelKey); err != nil {
			done(w, r, nil, err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	mux.HandleFunc("POST /api/remote/close", auth(func(w http.ResponseWriter, r *http.Request) {
		done(w, r, nil, e.Close())
	}))
	mux.HandleFunc("POST /api/remote/agents", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name      string   `json:"name"`
			Artifacts bool     `json:"artifacts"`
			Services  []string `json:"services"`
		}
		if !read(w, r, &in) {
			return
		}
		v, err := e.addAgent(r, in.Name, in.Artifacts, in.Services)
		if err != nil {
			done(w, r, nil, err)
			return
		}
		done(w, r, v, nil)
	}))
	mux.HandleFunc("POST /api/remote/agents/{id}/key", auth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		token, err := e.Agents.Renew(id)
		if err != nil {
			done(w, r, nil, err)
			return
		}
		log.Printf("remote entry: the owner made a new key for %s", id)
		done(w, r, RemoteKey{id, token, e.View().Address}, nil)
	}))
	mux.HandleFunc("POST /api/remote/agents/{id}/remove", auth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		err := e.Agents.Remove(id)
		if err == nil {
			log.Printf("remote entry: the owner removed %s", id)
		}
		done(w, r, nil, err)
	}))
}

// addAgent makes a remote agent with its key. All its rights are there before the key.
func (e *RemoteEntry) addAgent(r *http.Request, name string, artifacts bool, services []string) (RemoteKey, error) {
	if strings.TrimSpace(name) == "" {
		return RemoteKey{}, errBadInput("Give the agent a name, for example Claude Duet.")
	}
	a, err := e.Agents.Add(ownAgentName(name), OwnRights{Artifacts: artifacts})
	if err != nil {
		return RemoteKey{}, err
	}
	token := ""
	services = slices.Compact(slices.Sorted(slices.Values(services)))
	if err = e.Connectors.allowAgent(r.Context(), a.ref(), services); err == nil {
		token, err = e.Agents.Mint(a.ID)
	}
	if err != nil {
		_ = e.Agents.Remove(a.ID)
		return RemoteKey{}, err
	}
	log.Printf("remote entry: the owner added %s: artifacts %t, %d services", a.ID, artifacts, len(services))
	return RemoteKey{a.ID, token, e.View().Address}, nil
}
