package multica

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// newAgentList has the settings of srv and the daemon d1.
func newAgentList(t *testing.T, srv *skillSrv) *AgentList {
	t.Helper()
	set := newSettings(t)
	usePage(t, set, Config{BaseURL: srv.URL, DaemonToken: tokA, BrokerToken: tokA})
	set.setReport(DaemonReport{State: "running", DaemonID: "d1"})
	return &AgentList{C: NewClient(set)}
}

func agentText(l *AgentList) string {
	var out []string
	for _, a := range l.View() {
		out = append(out, a.Scope+"/"+a.ScopeID+"/"+a.Name+"/"+a.ID)
	}
	return strings.Join(out, " ")
}

func TestAgentList(t *testing.T) {
	srv, sp := newSkillSrv(t)
	sp.agents = append(sp.agents,
		&skillSrvAgent{id: "old", name: "Old", runtime: "r1", owner: "ua", archived: true},
		&skillSrvAgent{id: "far", name: "Far", runtime: "r2", owner: "ua"},
		&skillSrvAgent{id: "bea", name: "Bea", runtime: "r1", owner: "ub"})
	beta := &skillSrvSpace{id: "w2", name: "\tAaa\n", roles: map[string]string{"ua": "member"},
		runtimes: []Runtime{{ID: "r3", DaemonID: "d1"}}, agents: []*skillSrvAgent{{id: "ada2", name: "Ada", runtime: "r3", owner: "ua"}}}
	srv.spaces = append(srv.spaces, beta, &skillSrvSpace{id: "w3", name: "Other", roles: map[string]string{"ua": "member"},
		runtimes: []Runtime{{ID: "r4", DaemonID: "d2"}}, agents: []*skillSrvAgent{{id: "zed", name: "Zed", runtime: "r4"}}})
	l := newAgentList(t, srv)
	sameText(t, "before the first read", agentText(l), "")
	must(t, l.Read(context.Background()))
	const all = "Aaa/w2/Ada/ada2 Alpha/w1/Ada/ada Alpha/w1/Bea/bea"
	sameText(t, "agents", agentText(l), all)
	if len(srv.writes) > 0 {
		t.Errorf("a read wrote: %q", srv.writes)
	}

	// A workspace that does not answer keeps its agents. The others are new.
	srv.mu.Lock()
	beta.agents[0].name = "Ada 2"
	sp.agents[0].name = "Ada 1"
	srv.before = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("X-Workspace-ID") == "w1" && r.URL.Path == "/api/agents" {
			w.WriteHeader(502)
			return true
		}
		return false
	}
	srv.mu.Unlock()
	if err := l.Read(context.Background()); err == nil {
		t.Error("the read must tell the fault")
	}
	sameText(t, "one workspace fails", agentText(l), "Aaa/w2/Ada 2/ada2 Alpha/w1/Ada/ada Alpha/w1/Bea/bea")
	srv.mu.Lock()
	srv.before = nil
	srv.spaces = srv.spaces[:1] // the person left the others
	srv.mu.Unlock()
	must(t, l.Read(context.Background()))
	sameText(t, "a workspace is gone", agentText(l), "Alpha/w1/Ada 1/ada Alpha/w1/Bea/bea")

	// The agents of one Multica do not show with the settings of a different one.
	other, sp2 := newSkillSrv(t)
	sp2.agents[0].name = "Eve"
	set := l.C.from
	usePage(t, set, Config{BaseURL: other.URL, DaemonToken: tokA, BrokerToken: tokA})
	sameText(t, "other settings", agentText(l), "")
	set.setReport(DaemonReport{State: "running", DaemonID: "d1"}) // it starts again
	must(t, l.Read(context.Background()))
	sameText(t, "the other Multica", agentText(l), "Alpha/w1/Eve/ada")
	remove(t, set)
	sameText(t, "no settings", agentText(l), "")
}

// After an update, the old container of the daemon works until its tasks end, and it
// does not report to this adapter. The ID of the daemon is known from before.
func TestAgentListWithNoReport(t *testing.T) {
	srv, _ := newSkillSrv(t)
	l := newAgentList(t, srv)
	l.C.from.setReport(DaemonReport{State: "failed"})
	if err := l.Read(context.Background()); !errors.Is(err, errNoDaemon) {
		t.Errorf("with no daemon: %v", err)
	}
	l.Daemon = func() string { return "d1" }
	must(t, l.Read(context.Background()))
	sameText(t, "agents", agentText(l), "Alpha/w1/Ada/ada")
	// The report of a daemon with a new ID counts more.
	l.C.from.setReport(DaemonReport{State: "running", DaemonID: "d2"})
	must(t, l.Read(context.Background()))
	sameText(t, "agents of the new daemon", agentText(l), "")
}

// A read during a change of the settings has no result.
func TestAgentListSettingsChange(t *testing.T) {
	srv, _ := newSkillSrv(t)
	l := newAgentList(t, srv)
	srv.before = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/api/agents" {
			remove(t, l.C.from)
		}
		return false
	}
	if err := l.Read(context.Background()); err == nil {
		t.Error("no error")
	}
	sameText(t, "agents", agentText(l), "")
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not in 5 seconds: %s", what)
		}
	}
}

func TestAgentListRun(t *testing.T) {
	srv, _ := newSkillSrv(t)
	set := newSettings(t)
	l := &AgentList{C: NewClient(set), Daemon: func() string { return "d1" }}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	usePage(t, set, Config{BaseURL: srv.URL, DaemonToken: tokA, BrokerToken: tokA})
	eventually(t, "the agents show at once after a save", func() bool { return agentText(l) == "Alpha/w1/Ada/ada" })
	cancel()
	<-done
}
