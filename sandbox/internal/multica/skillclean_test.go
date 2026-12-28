package multica

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/toolskills"
)

func toolSkill(t *testing.T, name string) skillSrvSkill {
	t.Helper()
	sk, err := toolskills.Render(name, toolskills.Data{Wakes: true})
	must(t, err)
	return skillSrvSkill{Name: name, Description: sk.Description, Content: sk.Content}
}

// oldSkill gives a tool skill of an earlier version, with its correct mark.
func oldSkill(t *testing.T, name string) skillSrvSkill {
	t.Helper()
	k := toolSkill(t, name)
	text := "---\nname: " + name + "\ndescription: Old.\n---\nOld text.\n"
	sum := sha256.Sum256([]byte(text))
	k.Content = text + "<!-- groundcrew tool skill: " + name + " " + hex.EncodeToString(sum[:])[:12] + " -->\n"
	k.Description = "Old."
	return k
}

const ownText = "---\nname: usage\ndescription: Mine.\n---\nThe text of the person.\n"

// cleanFix is a clean-up with a clock.
type cleanFix struct {
	*SkillCleanUp
	srv *skillSrv
	sp  *skillSrvSpace
	at  time.Time
}

// newCleanFix is 25 hours after the first start.
func newCleanFix(t *testing.T) *cleanFix {
	t.Helper()
	f := &cleanFix{at: time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)}
	f.srv, f.sp = newSkillSrv(t)
	f.SkillCleanUp = &SkillCleanUp{List: newAgentList(t, f.srv), File: filepath.Join(t.TempDir(), "skills.json"), Now: func() time.Time { return f.at }}
	must(t, os.WriteFile(f.File, []byte(`{"skipped":"v1"}`), 0o600)) // from an older version
	f.try(t, false)
	for range 2 { // no gap of 12 hours
		f.at = f.at.Add(8 * time.Hour)
		f.try(t, false)
	}
	f.at = f.at.Add(9 * time.Hour)
	return f
}

func (f *cleanFix) try(t *testing.T, want bool) {
	t.Helper()
	done, err := f.Try(context.Background())
	must(t, err)
	if done != want {
		t.Errorf("done %t, want %t", done, want)
	}
}

// state gives the skills of each agent, and the skills of the workspace.
func (f *cleanFix) state() string {
	var out []string
	for _, a := range f.sp.agents {
		out = append(out, a.name+": "+strings.Join(f.sp.names(a.id), " "))
	}
	all := []string{}
	for _, k := range f.sp.skills {
		all = append(all, k.Name)
	}
	slices.Sort(all)
	return strings.Join(append(out, "all: "+strings.Join(all, " ")), ", ")
}

func TestSkillCleanUp(t *testing.T) {
	f := newCleanFix(t)
	f.sp.agents = append(f.sp.agents, &skillSrvAgent{id: "bea", name: "Bea", runtime: "r1", owner: "ub"})
	f.sp.put(toolSkill(t, "connector"), "ada", "bea")
	f.sp.put(oldSkill(t, "audio"), "bea")
	f.sp.put(toolSkill(t, "mobbin")) // of no agent
	f.sp.put(skillSrvSkill{Name: "usage", Content: ownText}, "ada")
	f.sp.put(skillSrvSkill{Name: "review", Content: toolSkill(t, "audio").Content}, "ada") // not a name of a tool skill
	const before = "Ada: connector review usage, Bea: audio connector, all: audio connector mobbin review usage"

	f.at = f.at.Add(-2 * time.Hour)
	f.try(t, false)
	sameText(t, "after 23 hours", f.state(), before)
	if len(f.srv.reqs) > 0 {
		t.Errorf("requests in the first day: %q", f.srv.reqs)
	}
	f.at = f.at.Add(2 * time.Hour)
	f.try(t, true)
	sameText(t, "after a day", f.state(), "Ada: review usage, Bea: , all: review usage")

	// It is one time only, also after a start.
	f.sp.put(toolSkill(t, "connector"), "ada")
	f.srv.reqs = nil
	again := &SkillCleanUp{List: f.List, File: f.File}
	if done, err := again.Try(context.Background()); !done || err != nil || len(f.srv.reqs) > 0 {
		t.Errorf("after the end: %t %v %q", done, err, f.srv.reqs)
	}
}

// In a case of doubt, a skill stays.
func TestSkillCleanUpLeaves(t *testing.T) {
	const gone = "Ada: , all: "
	const left = "Ada: , all: audio"
	for name, c := range map[string]struct {
		change func(f *cleanFix, k *skillSrvSkill)
		want   string
	}{
		"nothing special":            {func(*cleanFix, *skillSrvSkill) {}, gone},
		"a person changed the text":  {func(_ *cleanFix, k *skillSrvSkill) { k.Content = strings.Replace(k.Content, "\n", "\nMy line.\n", 5) }, left},
		"a person added a file":      {func(_ *cleanFix, k *skillSrvSkill) { k.Files = []SkillFile{{Path: "mine.md"}} }, left},
		"a different person made it": {func(_ *cleanFix, k *skillSrvSkill) { k.CreatedBy = "ub" }, left},
		"the token is of a member": {func(f *cleanFix, _ *skillSrvSkill) {
			f.sp.roles["ua"] = "member"
		}, left},
		"an archived agent has it": {func(f *cleanFix, k *skillSrvSkill) {
			f.sp.agents = append(f.sp.agents, &skillSrvAgent{id: "old", name: "Old", runtime: "r1", owner: "ua", archived: true, skills: []string{k.ID}})
		}, "Ada: , Old: audio, all: audio"},
		"an agent of a second installation has it": {func(f *cleanFix, k *skillSrvSkill) {
			f.sp.agents = append(f.sp.agents, &skillSrvAgent{id: "far", name: "Far", runtime: "r2", owner: "ua", skills: []string{k.ID}})
		}, "Ada: , Far: audio, all: audio"},
		"a second installation uses a different one": {func(f *cleanFix, _ *skillSrvSkill) {
			f.sp.agents = append(f.sp.agents, &skillSrvAgent{id: "far", name: "Far", runtime: "r2", owner: "ua"})
			f.sp.put(toolSkill(t, "mobbin"), "far")
		}, "Ada: , Far: mobbin, all: audio mobbin"},
		"the token has no right for the agent": {func(f *cleanFix, _ *skillSrvSkill) {
			f.sp.roles["ua"], f.sp.agents[0].owner = "member", "ub"
		}, "Ada: audio, all: audio"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCleanFix(t)
			k := f.sp.put(toolSkill(t, "audio"), "ada")
			c.change(f, k)
			f.try(t, true)
			sameText(t, "skills", f.state(), c.want)
		})
	}
}

// A change by a person at the last moment stays.
func TestSkillCleanUpReadsAgain(t *testing.T) {
	f := newCleanFix(t)
	k := f.sp.put(toolSkill(t, "audio"), "ada")
	f.srv.before = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/agents/") {
			k.Revision++
		}
		return false
	}
	f.try(t, true)
	sameText(t, "skills", f.state(), "Ada: , all: audio")
}

// A fault in one workspace does not stop the others, and Groundcrew tries it again.
func TestSkillCleanUpAfterAFault(t *testing.T) {
	f := newCleanFix(t)
	f.sp.put(toolSkill(t, "audio"), "ada")
	beta := &skillSrvSpace{id: "w2", name: "Beta", roles: map[string]string{"ua": "owner"}, runtimes: f.sp.runtimes,
		agents: []*skillSrvAgent{{id: "eve", name: "Eve", runtime: "r1", owner: "ua"}}}
	beta.put(toolSkill(t, "mobbin"), "eve")
	f.srv.spaces = append(f.srv.spaces, beta)
	f.srv.before = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete && r.Header.Get("X-Workspace-ID") == "w1" {
			w.WriteHeader(502)
			return true
		}
		return false
	}
	if done, err := f.Try(context.Background()); done || err == nil || !strings.Contains(err.Error(), "Alpha") {
		t.Errorf("%t %v", done, err)
	}
	sameText(t, "with the fault", f.state(), "Ada: audio, all: audio")
	if len(beta.skills) > 0 || len(beta.names("eve")) > 0 {
		t.Error("the workspace with no fault is not clean")
	}
	f.srv.before = nil
	f.try(t, true)
	sameText(t, "after the fault", f.state(), "Ada: , all: ")
}

// With no Multica and with no daemon, the clean-up waits.
func TestSkillCleanUpWaits(t *testing.T) {
	f := newCleanFix(t)
	f.sp.put(toolSkill(t, "audio"), "ada")
	set := f.List.C.from
	set.setReport(DaemonReport{State: "failed"})
	if done, err := f.Try(context.Background()); done || err == nil {
		t.Errorf("no daemon: %t %v", done, err)
	}
	remove(t, set)
	f.try(t, false)
	sameText(t, "skills", f.state(), "Ada: audio, all: audio")
}

// The owner goes back to the older version and later updates again: there is a full day
// again for a return. The night of a computer does not start the day again.
func TestSkillCleanUpWaitsAgainAfterAGap(t *testing.T) {
	f := newCleanFix(t)
	f.sp.put(toolSkill(t, "connector"), "ada")
	const before, after = "Ada: connector, all: connector", "Ada: , all: "
	start := func(ran, away time.Duration) {
		st := skillCleanFile{Since: f.at.Add(-ran - away), Seen: f.at.Add(-away)}
		b, err := json.Marshal(st)
		must(t, err)
		must(t, os.WriteFile(f.File, b, 0o600))
	}
	start(20*time.Hour, 48*time.Hour)
	f.try(t, false)
	f.at = f.at.Add(12 * time.Hour)
	f.try(t, false)
	sameText(t, "after a gap of two days", f.state(), before)
	f.at = f.at.Add(12 * time.Hour)
	f.try(t, true)
	sameText(t, "a day later", f.state(), after)

	f.sp.put(toolSkill(t, "connector"), "ada")
	start(16*time.Hour, 9*time.Hour)
	f.try(t, true)
	sameText(t, "after a night", f.state(), after)
}
