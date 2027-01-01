package broker

import (
	"cmp"
	"net/http"
	"slices"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// All agents for the page Tools: the task platforms tell which ones there are, and
// the broker tells what each one gets.

// AgentsView is the answer of GET /api/agents.
type AgentsView struct {
	Groups []AgentGroup `json:"groups"`
	// Away has the titles of the platforms that did not give their agents.
	Away []string `json:"away"`
}

// AgentGroup is a workspace of a platform, or this computer.
type AgentGroup struct {
	Platform string `json:"platform"`
	Title    string `json:"title"` // of the platform
	Scope    string `json:"scope"` // for an AgentScope
	Name     string `json:"name"`
	// Whole tells that the owner can select the group: then Scope is good for all its
	// agents, also for those that come later.
	Whole  bool        `json:"whole"`
	Agents []AgentView `json:"agents"`
}

// AgentView is one agent of a group.
type AgentView struct {
	Agent string `json:"agent"`
	Name  string `json:"name"`
	Ref   string `json:"ref"`           // see AgentChoice
	Old   string `json:"old,omitempty"` // see AgentChoice
	// Skills are the skills of the tools that its next run gets.
	Skills []string `json:"skills"`
}

// localAgents are the programs that can do a task of this computer. Their name is the
// agent of a task that names no agent.
var localAgents = []AgentChoice{
	{Agent: wire.ProgramClaude, Ref: wire.ProgramClaude, Name: "Claude Code"},
	{Agent: wire.ProgramCodex, Ref: wire.ProgramCodex, Name: "Codex"},
}

const thisComputer = "This computer"

// skillNames gives the names of the skills that a run of the agent gets.
func (s *SkillService) skillNames(k key.Key, name string) []string {
	out := []string{}
	if s != nil {
		for _, sk := range s.ForRun(wire.RunRequest{Key: k, AgentName: name}, false) {
			out = append(out, sk.Name)
		}
	}
	return out
}

func (a *Admin) agents() AgentsView {
	v := AgentsView{Groups: []AgentGroup{}, Away: []string{}}
	add := func(platform, title, scope, name string, whole bool, list []AgentChoice) {
		g := AgentGroup{Platform: platform, Title: title, Scope: scope, Name: name, Whole: whole, Agents: []AgentView{}}
		for _, c := range list {
			k := key.Key{Platform: platform, Scope: scope, Agent: c.Agent, Kind: key.KindTask}
			g.Agents = append(g.Agents, AgentView{Agent: c.Agent, Name: c.Name, Ref: c.Ref, Old: c.Old, Skills: a.Skills.skillNames(k, c.Name)})
		}
		slices.SortStableFunc(g.Agents, func(x, y AgentView) int {
			return strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
		})
		v.Groups = append(v.Groups, g)
	}
	for _, p := range a.platformPages().List() {
		if p.Page == nil {
			if pl, ok := a.Platforms.get(p.Name); ok {
				if _, pages := pl.(Pager); pages {
					v.Away = append(v.Away, p.Title)
				}
			}
			continue
		}
		type space struct{ id, name string }
		var spaces []space
		of := map[space][]AgentChoice{}
		for _, c := range p.Agents {
			s := space{c.ScopeID, c.Scope}
			if _, ok := of[s]; !ok {
				spaces = append(spaces, s)
			}
			of[s] = append(of[s], c)
		}
		slices.SortStableFunc(spaces, func(x, y space) int { return strings.Compare(x.name, y.name) })
		for _, s := range spaces {
			// An adapter of an older version gives the name of the workspace only.
			add(p.Name, p.Title, s.id, cmp.Or(s.name, p.Title), s.id != "" || s.name == "", of[s])
		}
	}
	add(key.PlatformLocal, thisComputer, key.PlatformLocal, thisComputer, true, localAgents)
	if a.Own != nil {
		if own := a.Own.Agents.List(); len(own) > 0 {
			v.Groups = append(v.Groups, ownGroup(own))
		}
	}
	return v
}

func (a *Admin) agentRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/agents", auth(func(w http.ResponseWriter, _ *http.Request) {
		adminReply(w, http.StatusOK, a.agents())
	}))
}
