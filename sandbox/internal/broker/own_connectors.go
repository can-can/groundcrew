package broker

import (
	"context"
	"errors"
	"log"
	"slices"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// serves tells if the agent of k can use the service. An own agent needs its own name in
// the list: "all agents" is a choice for the agents that have a sandbox.
func (a Access) serves(k key.Key) bool {
	if k.Platform == key.PlatformOwn {
		return k.Agent != "" && slices.Contains(a.Agents, AgentRef{Platform: k.Platform, Scope: k.Scope, Agent: k.Agent})
	}
	return a.Has(k)
}

// connected gives the services with an account that the agent of k can use now.
func (c *ConnectorAdmin) connected(ctx context.Context, k key.Key) ([]OwnService, error) {
	_, rows, err := c.List(ctx, "", "", true, 0, 0)
	out := []OwnService{}
	for _, row := range rows {
		if row.Connected && row.Access.serves(k) {
			out = append(out, OwnService{row.Service, row.Name, row.Level})
		}
	}
	return out, err
}

// servicesOf gives the services that have g in their list.
func (c *ConnectorAdmin) servicesOf(g AgentRef) []string {
	if !c.On() {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadAccess()
	var out []string
	for s, a := range c.access {
		if slices.Contains(a.Agents, g) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

// allowAgent puts g into the list of each of the services. All of them, or none.
func (c *ConnectorAdmin) allowAgent(ctx context.Context, g AgentRef, services []string) error {
	if len(services) == 0 {
		return nil
	}
	if !c.On() {
		return errBadInput("there is no connector")
	}
	if err := c.oldServices(ctx); err != nil {
		return errBusy("The connector does not answer. Try again.")
	}
	_, _ = c.providers(ctx) // sets c.open
	c.mu.Lock()
	defer c.mu.Unlock()
	old := map[string]*Access{}
	undo := func() {
		for s, a := range old {
			if a == nil {
				delete(c.access, s)
			} else {
				c.access[s] = *a
			}
		}
	}
	for _, s := range services {
		if !validService(s) {
			undo()
			return errBadInput("bad service name")
		}
		now, listed := c.listOf(s)
		if slices.Contains(now.Agents, g) {
			continue
		}
		if len(now.Agents)+len(now.Scopes) >= accessMax {
			undo()
			return errBusy("The list of " + s + " is full.")
		}
		old[s] = nil // no list before
		if listed {
			old[s] = &now
		}
		next := now
		next.Agents = append(slices.Clone(now.Agents), g)
		c.access[s] = next
	}
	if err := c.saveAccess(); err != nil {
		undo()
		return err
	}
	return nil
}

// dropAgent takes g out of all lists.
func (c *ConnectorAdmin) dropAgent(g AgentRef) {
	if !c.On() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadAccess()
	changed := false
	for s, a := range c.access {
		if !slices.Contains(a.Agents, g) {
			continue
		}
		a.Agents = slices.DeleteFunc(slices.Clone(a.Agents), func(x AgentRef) bool { return x == g })
		c.access[s], changed = a, true
	}
	if changed {
		if err := c.saveAccess(); err != nil {
			log.Printf("connectors: %v", err)
		}
	}
}

// dropAgent takes g out of the lists of the code accounts.
func (c *CodeAccounts) dropAgent(g AgentRef) {
	for _, a := range c.Accounts() {
		if !slices.Contains(a.Access.Agents, g) {
			continue
		}
		next := a.Access
		next.Agents = slices.DeleteFunc(slices.Clone(next.Agents), func(x AgentRef) bool { return x == g })
		if err := c.SetAccess(a.ID, next, nil); err != nil && !errors.Is(err, errNone) {
			log.Printf("code accounts: %v", err)
		}
	}
}
