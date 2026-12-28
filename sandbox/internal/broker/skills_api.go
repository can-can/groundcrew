package broker

import (
	"archive/zip"
	"bytes"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/toolskills"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The tool skills in Settings: which agents get each skill, and a download of
// the skills for an agent of another platform.

// SkillsView is the answer of GET /api/skills.
type SkillsView struct {
	Version    string      `json:"version"`
	Downloaded *time.Time  `json:"downloaded"` // the last download (null: none)
	Skills     []SkillView `json:"skills"`     // in the order of toolskills.Names
}

// SkillView is the state of one tool skill.
type SkillView struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	On          bool     `json:"on"`     // at least one agent can get it
	Agents      []string `json:"agents"` // ["all"], or the agents that can get it
	Why         string   `json:"why"`    // "" when On
}

// view gives the state of each tool skill.
func (s *SkillService) view() []SkillView {
	d := s.data()
	rules := s.rules(d)
	var out []SkillView
	for _, sk := range s.render(toolskills.Names, d) {
		r := rules[sk.Name]
		v := SkillView{Name: sk.Name, Description: sk.Description, Agents: []string{}}
		for _, a := range r.agents {
			// A run of the agent a. The list of the macOS jobs has names or IDs.
			platform, name := splitAgent(a)
			if r.gets(wire.RunRequest{Key: key.Key{Platform: platform, Agent: name}, AgentName: name}) {
				v.Agents = append(v.Agents, strings.TrimSpace(a))
			}
		}
		if slices.Contains(v.Agents, "all") {
			v.Agents = []string{"all"}
		}
		if v.On = len(v.Agents) > 0; !v.On {
			v.Why = r.why
		}
		out = append(out, v)
	}
	return out
}

// zipOn gives a zip file with each skill that at least one agent can get.
func (s *SkillService) zipOn() ([]byte, error) {
	var names []string
	for _, v := range s.view() {
		if v.On {
			names = append(names, v.Name)
		}
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, sk := range s.render(names, s.data()) {
		f, err := z.Create(sk.Name + "/SKILL.md")
		if err != nil {
			return nil, err
		}
		if _, err := f.Write([]byte(sk.Content)); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// routes adds the API of the tool skills to the page mux. settings keeps the
// time of the last download (nil: no time).
func (s *SkillService) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc, settings *SettingsService, version string) {
	mux.HandleFunc("GET /api/skills", auth(func(w http.ResponseWriter, _ *http.Request) {
		adminReply(w, http.StatusOK, SkillsView{Version: version, Downloaded: settings.SkillsDownloaded(), Skills: s.view()})
	}))
	// AdminHandler gives each answer "Cache-Control: no-store".
	mux.HandleFunc("GET /api/skills.zip", auth(func(w http.ResponseWriter, _ *http.Request) {
		b, err := s.zipOn()
		if err != nil {
			s.logf("skills: download: %v", err)
			adminFail(w, http.StatusInternalServerError, "The broker cannot make the zip file.")
			return
		}
		if err := settings.SetSkillsDownloaded(time.Now().UTC()); err != nil {
			s.logf("skills: keep the time of the download: %v", err)
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="groundcrew-skills.zip"`)
		_, _ = w.Write(b)
	}))
}
