package multica

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// The agents in Multica that use the runtime of Groundcrew. The owner selects some of
// them for a tool or for a Mac. Groundcrew reads the list and changes nothing in it.

const (
	// agentsEvery is the time between two reads.
	agentsEvery = 2 * time.Minute
	// agentsRetry is the same after a read with a fault.
	agentsRetry = 30 * time.Second
	// agentsDaemonRetry is the same while there is no report of the daemon. This try
	// uses no network.
	agentsDaemonRetry = 5 * time.Second
	agentsLimit       = time.Minute // for one read
)

var errNoDaemon = errors.New("the Multica daemon did not report yet")

// AgentList keeps the agents of all workspaces.
type AgentList struct {
	C *Client
	// Daemon gives the ID of the daemon that there is with no report ("": none). The
	// container of the daemon can be older than the adapter. nil: only the report counts.
	Daemon func() string

	mu     sync.Mutex
	from   Config // the settings of the fields below
	spaces []agentSpace
	fault  string // the last text in the log
}

type agentSpace struct {
	id     string
	agents []adapter.PageAgent
}

// cleanName gives the name of a workspace for a text and for the log.
func cleanName(w Workspace) string {
	if name := safetext.Line(w.Name, 60); name != "" {
		return name
	}
	return w.ID
}

// refused tells if Multica answered with status.
func refused(err error, status int) bool {
	var e *statusError
	return errors.As(err, &e) && e.Status == status
}

// daemonID gives the ID of the daemon that has the runtimes of Groundcrew.
func (l *AgentList) daemonID() string {
	r, _ := l.C.from.DaemonReport()
	if r.DaemonID == "" && l.Daemon != nil {
		return l.Daemon()
	}
	return r.DaemonID
}

// ourRuntimes gives the runtimes of the daemon in a workspace.
func (l *AgentList) ourRuntimes(ctx context.Context, workspace, daemon string) (map[string]bool, error) {
	all, err := l.C.ListRuntimes(ctx, workspace)
	if err != nil {
		return nil, err
	}
	ours := map[string]bool{}
	for _, r := range all {
		if r.DaemonID == daemon {
			ours[r.ID] = true
		}
	}
	return ours, nil
}

// Read reads the agents of all workspaces now. A workspace that does not answer keeps
// the agents that it had.
func (l *AgentList) Read(ctx context.Context) error {
	daemon := l.daemonID()
	if daemon == "" {
		return errNoDaemon
	}
	cfg, _ := l.C.settings()
	ctx, cancel := context.WithTimeout(ctx, agentsLimit)
	defer cancel()
	workspaces, err := l.C.ListWorkspaces(ctx)
	if err != nil {
		return err
	}
	slices.SortStableFunc(workspaces, func(a, b Workspace) int { return strings.Compare(a.Name, b.Name) })
	var spaces []agentSpace
	var faults []error
	for _, w := range workspaces {
		s := agentSpace{id: w.ID}
		runtimes, err := l.ourRuntimes(ctx, w.ID, daemon)
		if err == nil && len(runtimes) > 0 {
			var agents []Agent
			agents, err = l.C.ListAgents(ctx, w.ID)
			for _, a := range agents {
				if a.ArchivedAt == nil && runtimes[a.RuntimeID] {
					s.agents = append(s.agents, adapter.PageAgent{ID: a.ID, Name: a.Name, Scope: cleanName(w), ScopeID: w.ID})
				}
			}
		}
		if err != nil {
			faults = append(faults, err)
			s.agents = l.of(cfg, w.ID)
		}
		spaces = append(spaces, s)
	}
	if now, _ := l.C.settings(); now != cfg {
		return errors.New("the Multica settings changed")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.from, l.spaces = cfg, spaces
	return errors.Join(faults...)
}

func (l *AgentList) of(cfg Config, workspace string) []adapter.PageAgent {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.from == cfg {
		for _, s := range l.spaces {
			if s.id == workspace {
				return s.agents
			}
		}
	}
	return nil
}

// View gives the agents of the last read, for the Multica of the settings now.
func (l *AgentList) View() []adapter.PageAgent {
	cfg, on := l.C.settings()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !on || l.from != cfg {
		return nil
	}
	var out []adapter.PageAgent
	for _, s := range l.spaces {
		out = append(out, s.agents...)
	}
	return out[:min(len(out), adapter.PageAgentsMax)]
}

// Run reads the agents now, after each change of the settings, and each 2 minutes,
// until ctx ends.
func (l *AgentList) Run(ctx context.Context) {
	for {
		_, changed, _ := l.C.from.daemonNow()
		pause := agentsEvery
		if l.C.On() {
			err := l.Read(ctx)
			switch {
			case errors.Is(err, errNoDaemon):
				pause = agentsDaemonRetry
			case err != nil:
				pause = agentsRetry
			}
			l.note(err)
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-changed:
		case <-t.C:
		}
		t.Stop()
	}
}

// note writes a fault to the log, one time for the same fault.
func (l *AgentList) note(err error) {
	text := ""
	if err != nil && !errors.Is(err, errNoDaemon) {
		text = err.Error()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if text != "" && text != l.fault {
		log.Printf("agents: Multica did not give all agents: %s", text)
	}
	l.fault = text
}

// hasRight tells if the token of the broker can change the agents and skills of others.
func (c *Client) hasRight(ctx context.Context, workspace string) (me string, admin bool, err error) {
	if me, err = c.UserID(ctx); err != nil {
		return "", false, err
	}
	role, err := c.Role(ctx, workspace, me)
	if refused(err, http.StatusForbidden) {
		return me, false, nil
	}
	return me, role == "owner" || role == "admin", err
}
