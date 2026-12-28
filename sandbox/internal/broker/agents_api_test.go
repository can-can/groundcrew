package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

func agentPager(name string, agents ...adapter.PageAgent) *fakePager {
	return &fakePager{
		fakePlatform: newFakePlatform(name, allPlatformCaps(key.KindTask)),
		pageFn: func(context.Context, adapter.PageParams) (adapter.Page, error) {
			return adapter.Page{Agents: agents}, nil
		},
	}
}

func TestAgentsGroups(t *testing.T) {
	spaces := agentPager("acme",
		adapter.PageAgent{ID: "b1", Name: "Zoe", Scope: "Website", ScopeID: "ws-2"},
		adapter.PageAgent{ID: "a1", Name: "Leo", Scope: "App", ScopeID: "ws-1"},
		adapter.PageAgent{ID: "b2", Name: "Leo", Scope: "Website", ScopeID: "ws-2"})
	bots := agentPager("bots", adapter.PageAgent{ID: "bot", Name: "Bot"})
	old := agentPager("older", adapter.PageAgent{ID: "x", Name: "Leo", Scope: "App"})
	f, _ := newPlatformPageFix(t, spaces, bots, old, newFakePlatform("plain", allPlatformCaps(key.KindTask)))
	f.a.Skills = &SkillService{WebFetch: &WebFetchService{Agents: []string{"acme/a1"}}}
	var v AgentsView
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		r, body := f.do("GET", "/api/agents", pageKey, "", false)
		if r.StatusCode != 200 {
			t.Fatalf("%d %s", r.StatusCode, body)
		}
		v = AgentsView{}
		must(t, json.Unmarshal([]byte(body), &v))
		if len(v.Away) == 0 {
			break
		}
	}
	var got []string
	for _, g := range v.Groups {
		for _, a := range g.Agents {
			got = append(got, fmt.Sprintf("%s/%s %s whole=%t: %s=%s %s %v", g.Platform, g.Scope, g.Name, g.Whole, a.Agent, a.Name, a.Ref, a.Skills))
		}
	}
	want := []string{
		"acme/ws-1 App whole=true: a1=Leo acme/a1 [usage web-fetch]",
		"acme/ws-2 Website whole=true: b2=Leo acme/b2 [usage]",
		"acme/ws-2 Website whole=true: b1=Zoe acme/b1 [usage]",
		"bots/ " + bots.Title() + " whole=true: bot=Bot bots/bot [usage]",
		"older/ App whole=false: x=Leo older/x [usage]",
		"local/local This computer whole=true: claude=Claude Code claude [usage]",
		"local/local This computer whole=true: codex=Codex codex [usage]",
	}
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Fatalf("got  %q\nwant %q", got, want)
		}
	}
}

// Two agents of Multica with the same name: the value of one is not good for the
// other, and a list from before, which has the name, is good for the two.
func TestSameNameHasTwoRefs(t *testing.T) {
	const one, two = "0f7b1c52-0000-4000-8000-000000000001", "0f7b1c52-0000-4000-8000-000000000002"
	list := agentChoices(key.PlatformMultica, []adapter.PageAgent{{ID: one, Name: "Leo", Scope: "App", ScopeID: "ws-1"}, {ID: two, Name: "Leo", Scope: "Website", ScopeID: "ws-2"}})
	if len(list) != 2 || list[0].Ref == list[1].Ref || list[0].Old != "leo" || list[1].Old != "leo" {
		t.Fatalf("%+v", list)
	}
	run := func(id string) wire.RunRequest {
		return wire.RunRequest{Key: key.Key{Platform: key.PlatformMultica, Scope: "ws", Agent: id}, AgentName: "Leo"}
	}
	has := func(names ...string) []bool { s := AgentSet(names); return []bool{s(run(one)), s(run(two))} }
	if got := has(list[0].Ref); !slices.Equal(got, []bool{true, false}) {
		t.Errorf("the value of the first: %v", got)
	}
	if got := has(list[0].Old); !slices.Equal(got, []bool{true, true}) {
		t.Errorf("the value of before: %v", got)
	}
}
