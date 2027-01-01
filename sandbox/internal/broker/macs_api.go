package broker

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"time"
)

// The Macs with their settings for the page, and the change of the settings of
// one Mac. macjoin.go adds and removes a Mac.

// MacLimits are the size of a new build VM and the limits of a Mac. A number
// that is 0 is not set.
type MacLimits struct {
	CPU      int `json:"cpu"`
	MemoryMB int `json:"memory_mb"`
	DiskGB   int `json:"disk_gb"`
	Jobs     int `json:"jobs"`
	Plans    int `json:"plans"`
	Lanes    int `json:"lanes"`
}

func (m MacSettings) limits() MacLimits {
	return MacLimits{m.CPU, m.MemoryMB, m.DiskGB, m.Jobs, m.Plans, m.Lanes}
}

// MacEntryView is one Mac with its settings. It has no token.
type MacEntryView struct {
	Name  string `json:"name"`
	OS    string `json:"os,omitempty"` // "linux": a Linux machine
	Env   bool   `json:"env"`          // it is in .env
	Saved bool   `json:"saved"`        // the page has values for it
	// Address, Agents and Limits are the values of the page.
	Address string    `json:"address"`
	Agents  []string  `json:"agents"`
	Limits  MacLimits `json:"limits"`
	// Base are the values for a limit that is not set: those of .env, or the
	// defaults.
	Base  MacLimits  `json:"base"`
	Steps []StepView `json:"steps"` // the 6 steps of its check
	// Film is the time of the test with the film (nil: there is no film).
	Film     *time.Time `json:"film"`
	OldAgent bool       `json:"old_agent"` // its host agent cannot tell the state of the VM image
	// CodeUntil is the end of its open join code (nil: a Mac cannot use a code).
	CodeUntil *time.Time `json:"code_until"`
	// TokenOnDisk: the host agent has its token in a file. A new join moves it.
	TokenOnDisk bool `json:"token_on_disk,omitempty"`
}

// MacListView has all Macs, in the order of the pool.
type MacListView struct {
	// EnvAgents are the agents of .env that can send jobs to all Macs.
	EnvAgents []string       `json:"env_agents"`
	Macs      []MacEntryView `json:"macs"`
}

func (a *Admin) macList() MacListView {
	s := a.MacJoin.Macs
	v := MacListView{EnvAgents: append([]string{}, eachAgent(s.EnvAgents)...), Macs: []MacEntryView{}}
	for _, h := range s.Pool.Macs() {
		m, saved := s.Store.get(h.Name)
		_, env := s.env(h.Name)
		e := MacEntryView{Name: h.Name, OS: h.OS, Env: env, Saved: saved, Address: m.Address, Agents: append([]string{}, m.Agents...), Limits: m.limits(), Base: s.base(h.Name).limits(), CodeUntil: a.MacJoin.codes.Until(h.Name), TokenOnDisk: s.Link.TokenOnDisk(h.Name)}
		if c := a.MacCheck; c != nil {
			e.Steps = c.stepsOf(h.Name)
			if t := c.kept(h.Name).Test; t.Film {
				e.Film = &t.Ended
			}
			_, l := c.liveOf(h.Name)
			e.OldAgent = l.old
		}
		v.Macs = append(v.Macs, e)
	}
	return v
}

// macRoutes adds the settings of the Macs to the page mux.
func (a *Admin) macRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/macs", auth(func(w http.ResponseWriter, _ *http.Request) {
		adminReply(w, http.StatusOK, a.macList())
	}))
	mux.HandleFunc("POST /api/macs/{name}", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Agents []string `json:"agents"`
			MacLimits
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return
		}
		// A body with no agents would remove them all without a word.
		if in.Agents == nil {
			adminFail(w, http.StatusBadRequest, "Give the agents that can send macOS jobs.")
			return
		}
		l, name := in.MacLimits, r.PathValue("name")
		err := a.MacJoin.Macs.Change(MacSettings{Name: name, Agents: agentNames(in.Agents), CPU: l.CPU, MemoryMB: l.MemoryMB, DiskGB: l.DiskGB, Jobs: l.Jobs, Plans: l.Plans, Lanes: l.Lanes})
		if err != nil {
			macFail(w, r, err)
			return
		}
		log.Printf("Mac %s: changed in the portal", name)
		w.WriteHeader(http.StatusNoContent)
	}))
}
