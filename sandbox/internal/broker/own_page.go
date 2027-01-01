package broker

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// The portal part of the own agents: the page that permits a new one, and the lists on
// the pages Tools and Machines.

// OwnRequestView is an agent that waits for the owner.
type OwnRequestView struct {
	Code    string    `json:"code"`
	Name    string    `json:"name"`
	Expires time.Time `json:"expires"`
}

// OwnAgentView is an own agent that has access.
type OwnAgentView struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
	LastUse time.Time `json:"last_use"`
	OwnRights
	Services []string `json:"services"`
}

// OwnView is the answer of GET /api/own-agents.
type OwnView struct {
	Requests []OwnRequestView `json:"requests"`
	Agents   []OwnAgentView   `json:"agents"`
	// What this installation has. The owner can turn on a thing also before it is there.
	Macs        int  `json:"macs"`
	Linux       int  `json:"linux_machines"`
	ArtifactsOn bool `json:"artifacts_on"`
}

// Waiting gives the requests that wait for the owner, the oldest first.
func (p *PairCodes) Waiting() []OwnRequestView {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prune(p.now())
	out := []OwnRequestView{}
	for _, r := range p.reqs {
		if r.state == pairWaiting {
			out = append(out, OwnRequestView{Code: formatPairCode(r.code), Name: r.browser, Expires: r.expires.UTC()})
		}
	}
	return out
}

func (o *OwnAPI) view() OwnView {
	v := OwnView{Requests: o.pairs.Waiting(), Agents: []OwnAgentView{}, ArtifactsOn: o.Artifacts.On()}
	if o.Machines != nil {
		v.Macs, v.Linux = o.Machines()
	}
	for _, a := range o.Agents.List() {
		s := o.connectors().servicesOf(a.ref())
		if s == nil {
			s = []string{}
		}
		v.Agents = append(v.Agents, OwnAgentView{a.ID, a.Name, a.Created, a.LastUse, a.OwnRights, s})
	}
	return v
}

// EndedIn gives the function for OwnAgents.Ended: it takes an agent whose access ended
// out of the lists of the services and of the code accounts.
func (o *OwnAPI) EndedIn(code *CodeAccounts) func(AgentRef) {
	return func(g AgentRef) {
		o.connectors().dropAgent(g)
		if code != nil {
			code.dropAgent(g)
		}
	}
}

var errNoOwnCode = errors.New("No agent waits with this code. A code is good for 5 minutes. Ask the agent to connect again.")

func (o *OwnAPI) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	read := func(w http.ResponseWriter, r *http.Request, v any) bool {
		if json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(v) != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return false
		}
		return true
	}
	done := func(w http.ResponseWriter, r *http.Request, err error) {
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, errNoOwnCode), errors.Is(err, errNoOwnAgent):
			adminFail(w, http.StatusNotFound, err.Error())
		default:
			apiFail(w, r, err)
		}
	}
	mux.HandleFunc("GET /api/own-agents", auth(func(w http.ResponseWriter, _ *http.Request) {
		adminReply(w, http.StatusOK, o.view())
	}))
	mux.HandleFunc("POST /api/own-agents/allow", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Code string `json:"code"`
			OwnRights
			Services []string `json:"services"`
		}
		if !read(w, r, &in) {
			return
		}
		done(w, r, o.allow(r, in.Code, in.OwnRights, in.Services))
	}))
	mux.HandleFunc("POST /api/own-agents/refuse", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Code string `json:"code"`
		}
		if !read(w, r, &in) {
			return
		}
		if _, ok := o.pairs.Decide(in.Code, false, ""); !ok {
			done(w, r, errNoOwnCode)
			return
		}
		log.Printf("own agents: the owner refused an agent")
		done(w, r, nil)
	}))
	mux.HandleFunc("POST /api/own-agents/{id}/rights", auth(func(w http.ResponseWriter, r *http.Request) {
		var in OwnRights
		if !read(w, r, &in) {
			return
		}
		err := o.Agents.SetRights(r.PathValue("id"), in)
		if err == nil {
			log.Printf("own agents: the owner set the rights of %s: macOS jobs %t, Linux jobs %t, artifacts %t", r.PathValue("id"), in.MacOS, in.Linux, in.Artifacts)
		}
		done(w, r, err)
	}))
	mux.HandleFunc("POST /api/own-agents/{id}/remove", auth(func(w http.ResponseWriter, r *http.Request) {
		err := o.Agents.Remove(r.PathValue("id"))
		if err == nil {
			log.Printf("own agents: the owner removed the access of %s", r.PathValue("id"))
		}
		done(w, r, err)
	}))
}

// allow permits the agent that waits with the code. All the rights are there before the
// agent gets its token.
func (o *OwnAPI) allow(r *http.Request, code string, rights OwnRights, services []string) error {
	v, ok := o.pairs.Check(code)
	if !ok {
		return errNoOwnCode
	}
	a, err := o.Agents.Add(v.Browser, rights)
	if err != nil {
		return err
	}
	slices.Sort(services)
	if err = o.connectors().allowAgent(r.Context(), a.ref(), slices.Compact(services)); err == nil {
		if _, ok := o.pairs.Decide(code, true, a.ID); !ok {
			err = errNoOwnCode
		}
	}
	if err != nil {
		_ = o.Agents.Remove(a.ID)
		return err
	}
	log.Printf("own agents: the owner permitted %s: macOS jobs %t, Linux jobs %t, artifacts %t, %d services", a.ID, rights.MacOS, rights.Linux, rights.Artifacts, len(services))
	return nil
}

// ownGroup gives the own agents to the lists of agents of the portal. The owner selects
// each one: there is no choice for all of them.
func ownGroup(list []OwnAgent) AgentGroup {
	g := AgentGroup{Platform: key.PlatformOwn, Title: ownTitle, Scope: ownScope, Name: ownTitle, Agents: []AgentView{}}
	for _, a := range list {
		g.Agents = append(g.Agents, AgentView{Agent: a.ID, Name: a.Name, Ref: key.PlatformOwn + "/" + a.ID, Skills: []string{}})
	}
	return g
}
