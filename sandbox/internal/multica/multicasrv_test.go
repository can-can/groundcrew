package multica

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/testaddr"
)

// skillSrv stands in for a Multica backend with agents and skills. The roles,
// the revisions and the answers follow multica v0.17.1
// (server/internal/handler/skill.go, agent.go, skill_access.go).
type skillSrv struct {
	*httptest.Server
	mu     sync.Mutex
	users  map[string]string // token to user
	spaces []*skillSrvSpace
	reqs   []string // each request: "METHOD path"
	writes []string // the requests that are not GET
	// before runs before each request, with mu held. When it gives true, it
	// answered.
	before func(w http.ResponseWriter, r *http.Request) bool
}

type skillSrvSpace struct {
	id, name string
	roles    map[string]string // user to role
	runtimes []Runtime
	agents   []*skillSrvAgent
	skills   []*skillSrvSkill
}

type skillSrvAgent struct {
	id, name, runtime, owner string
	archived                 bool
	skills                   []string // skill IDs
}

type skillSrvSkill struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Content     string      `json:"content"`
	Revision    int64       `json:"revision"`
	CreatedBy   string      `json:"created_by"`
	Files       []SkillFile `json:"files"`
	hidden      bool        // only its creator and the admins see it
}

const (
	tokA = "mul_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" // the user ua
	tokB = "mul_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" // the user ub
)

// newSkillSrv has the workspace w1 "Alpha" with the runtime r1 of the daemon
// d1, the runtime r2 of the daemon d2, and the agent ada on r1.
func newSkillSrv(t *testing.T) (*skillSrv, *skillSrvSpace) {
	sp := &skillSrvSpace{id: "w1", name: "Alpha", roles: map[string]string{"ua": "owner", "ub": "member"},
		runtimes: []Runtime{{ID: "r1", DaemonID: "d1"}, {ID: "r2", DaemonID: "d2"}},
		agents:   []*skillSrvAgent{{id: "ada", name: "Ada", runtime: "r1", owner: "ua"}}}
	s := &skillSrv{users: map[string]string{tokA: "ua", tokB: "ub"}, spaces: []*skillSrvSpace{sp}}
	s.Server = testaddr.Server(t, http.HandlerFunc(s.serve))
	s.Start()
	t.Cleanup(s.Close)
	return s, sp
}

func (sp *skillSrvSpace) agent(id string) *skillSrvAgent {
	for _, a := range sp.agents {
		if a.id == id {
			return a
		}
	}
	return nil
}

func (sp *skillSrvSpace) skill(name string) *skillSrvSkill {
	for _, k := range sp.skills {
		if k.Name == name || k.ID == name {
			return k
		}
	}
	return nil
}

// put adds a skill to the workspace and gives it to the agents.
func (sp *skillSrvSpace) put(k skillSrvSkill, agents ...string) *skillSrvSkill {
	if k.ID == "" {
		k.ID = "id-" + k.Name
	}
	if k.Revision == 0 {
		k.Revision = 7
	}
	if k.CreatedBy == "" {
		k.CreatedBy = "ua"
	}
	sp.skills = append(sp.skills, &k)
	for _, id := range agents {
		a := sp.agent(id)
		a.skills = append(a.skills, k.ID)
	}
	return &k
}

// names gives the names of the skills of an agent.
func (sp *skillSrvSpace) names(agent string) []string {
	out := []string{}
	for _, id := range sp.agent(agent).skills {
		out = append(out, sp.skill(id).Name)
	}
	slices.Sort(out)
	return out
}

func (s *skillSrv) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = io.Copy(io.Discard, r.Body)
	s.reqs = append(s.reqs, r.Method+" "+r.URL.Path)
	if r.Method != http.MethodGet {
		s.writes = append(s.writes, r.Method+" "+r.URL.Path)
	}
	if s.before != nil && s.before(w, r) {
		return
	}
	answer := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(code int, text string) { answer(code, map[string]string{"error": text}) }
	user := s.users[bearer(r)]
	path := strings.Split(strings.Trim(r.URL.Path, "/"), "/")[1:]
	switch {
	case user == "":
		fail(401, "invalid token "+bearer(r))
		return
	case path[0] == "me":
		answer(200, map[string]string{"id": user})
		return
	case path[0] == "workspaces" && len(path) == 1:
		list := []Workspace{}
		for _, sp := range s.spaces {
			if sp.roles[user] != "" {
				list = append(list, Workspace{ID: sp.id, Name: sp.name})
			}
		}
		answer(200, list)
		return
	}
	id := r.Header.Get("X-Workspace-ID")
	if path[0] == "workspaces" {
		id = path[1]
	}
	i := slices.IndexFunc(s.spaces, func(sp *skillSrvSpace) bool { return sp.id == id && sp.roles[user] != "" })
	if i < 0 {
		fail(404, "workspace not found")
		return
	}
	sp := s.spaces[i]
	admin := sp.roles[user] == "owner" || sp.roles[user] == "admin"
	sees := func(k *skillSrvSkill) bool { return !k.hidden || admin || k.CreatedBy == user }
	showAgent := func(a *skillSrvAgent) map[string]any {
		skills := []map[string]any{}
		for _, id := range a.skills {
			k := sp.skill(id)
			skills = append(skills, map[string]any{"id": k.ID, "name": k.Name, "enabled": true, "restricted": !sees(k)})
		}
		v := map[string]any{"id": a.id, "workspace_id": sp.id, "name": a.name, "runtime_id": a.runtime, "owner_id": a.owner, "skills": skills, "archived_at": nil}
		if a.archived {
			v["archived_at"] = "2026-12-01T00:00:00Z"
		}
		return v
	}
	switch path[0] {
	case "workspaces": // members
		list := []map[string]string{}
		for u, role := range sp.roles {
			list = append(list, map[string]string{"user_id": u, "role": role})
		}
		answer(200, list)
	case "runtimes":
		answer(200, sp.runtimes)
	case "agents":
		if len(path) == 1 {
			list := []map[string]any{}
			for _, a := range sp.agents {
				if !a.archived || r.URL.Query().Get("include_archived") == "true" {
					list = append(list, showAgent(a))
				}
			}
			answer(200, list)
			return
		}
		a := sp.agent(path[1])
		switch {
		case a == nil:
			fail(404, "agent not found")
			return
		case r.Method == http.MethodGet:
			answer(200, showAgent(a))
			return
		case !admin && a.owner != user:
			fail(403, "only the agent owner can manage this agent")
			return
		}
		if r.Method != http.MethodDelete || len(path) != 4 || path[2] != "skills" {
			fail(500, "the test server does not have "+r.Method+" "+r.URL.Path)
			return
		}
		a.skills = slices.DeleteFunc(a.skills, func(id string) bool { return id == path[3] })
		answer(200, []string{})
	case "skills":
		if len(path) == 1 {
			list := []map[string]any{} // with no content and no revision
			for _, k := range sp.skills {
				if sees(k) {
					list = append(list, map[string]any{"id": k.ID, "name": k.Name, "description": k.Description, "created_by": k.CreatedBy})
				}
			}
			answer(200, list)
			return
		}
		k := sp.skill(path[1])
		switch {
		case k == nil:
			fail(404, "skill not found")
		case !sees(k):
			fail(403, "you do not have access to this skill")
		case r.Method == http.MethodGet:
			answer(200, k)
		case !admin && k.CreatedBy != user:
			fail(403, "only the skill creator can manage this skill")
		case r.Method == http.MethodDelete:
			sp.drop(k.Name)
			w.WriteHeader(204)
		default:
			fail(500, "the test server does not have "+r.Method+" "+r.URL.Path)
		}
	default:
		fail(404, "not found")
	}
}

// drop deletes a skill as Multica does.
func (sp *skillSrvSpace) drop(name string) {
	k := sp.skill(name)
	sp.skills = slices.DeleteFunc(sp.skills, func(o *skillSrvSkill) bool { return o == k })
	for _, a := range sp.agents {
		a.skills = slices.DeleteFunc(a.skills, func(id string) bool { return id == k.ID })
	}
}

// takeWrites gives the writes since the last call.
func (s *skillSrv) takeWrites() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.writes
	s.writes = nil
	return w
}
