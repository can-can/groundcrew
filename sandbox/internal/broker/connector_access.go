package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// Which agents can use a service of the connector. The owner selects them on the
// page of the service. The broker knows the agent of a call from the token of its
// run, so the word of an agent about itself does not count.

// AgentScope is a workspace of a platform: all its agents, also those that come
// later. With no Scope it is the platform with all its workspaces.
type AgentScope struct {
	Platform string `json:"platform"`
	Scope    string `json:"scope,omitempty"`
}

// AgentRef is one agent, by its ID. Two workspaces can have an agent with the same
// name. Scope is empty for a platform whose agents are not of a workspace.
type AgentRef struct {
	Platform string `json:"platform"`
	Scope    string `json:"scope,omitempty"`
	Agent    string `json:"agent"`
}

// Access tells who can use a service. The empty value is nobody.
type Access struct {
	All    bool         `json:"all"`
	Scopes []AgentScope `json:"scopes"`
	Agents []AgentRef   `json:"agents"`
}

// accessMax is the most entries of one list.
const accessMax = 500

// Has tells if the agent of k can use the service.
func (a Access) Has(k key.Key) bool {
	return a.All ||
		slices.ContainsFunc(a.Scopes, func(s AgentScope) bool {
			return s.Platform == k.Platform && (s.Scope == "" || s.Scope == k.Scope)
		}) ||
		slices.ContainsFunc(a.Agents, func(g AgentRef) bool {
			return g.Platform == k.Platform && (g.Scope == "" || g.Scope == k.Scope) && g.Agent != "" && g.Agent == k.Agent
		})
}

// check refuses values that no agent can have, and removes an entry that is there
// two times. An ID that no agent has now is good: the platform can be away.
func (a Access) check() (Access, error) {
	if len(a.Scopes)+len(a.Agents) > accessMax {
		return a, fmt.Errorf("too many agents (limit is %d)", accessMax)
	}
	out := Access{All: a.All, Scopes: []AgentScope{}, Agents: []AgentRef{}}
	for _, s := range a.Scopes {
		if !key.ValidPlatform(s.Platform) || s.Scope != "" && !key.ValidID(s.Scope) {
			return a, errors.New("bad workspace")
		}
		if !slices.Contains(out.Scopes, s) {
			out.Scopes = append(out.Scopes, s)
		}
	}
	for _, g := range a.Agents {
		if !key.ValidPlatform(g.Platform) || g.Scope != "" && !key.ValidID(g.Scope) || !key.ValidID(g.Agent) {
			return a, errors.New("bad agent")
		}
		if !slices.Contains(out.Agents, g) {
			out.Agents = append(out.Agents, g)
		}
	}
	return out, nil
}

// accessFile is the file with the lists. It is not the state file: an older version
// of the broker writes that one again without the values that it does not know.
func (c *ConnectorAdmin) accessFile() string {
	if c.StateFile == "" {
		return ""
	}
	return strings.TrimSuffix(c.StateFile, filepath.Ext(c.StateFile)) + "-access.json"
}

// noList is the entry for all services with no list of their own. It is there after a
// fault of the file: the broker does not know then which services the owner closed. It
// is not a name of a service.
const noList = "*"

// loadAccess reads the lists once. c.access stays nil when there is no file: the
// owner has the services of before this function, see oldServices. Call it with c.mu
// held.
func (c *ConnectorAdmin) loadAccess() {
	if c.accessLoaded {
		return
	}
	c.accessLoaded = true
	name := c.accessFile()
	if name == "" {
		return
	}
	b, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	lists := map[string]Access{}
	if err == nil {
		err = json.Unmarshal(b, &lists)
	}
	if err == nil && lists == nil {
		err = errors.New("no lists in it") // the text "null"
	}
	if err != nil {
		log.Printf("connectors: the file %s is not readable, and its copy is %s.bad; no agent can use a service until the owner selects the agents again: %v", name, name, err)
		c.access = map[string]Access{noList: {}}
		// A link, not a rename: with no file, the next start opens all services.
		_ = os.Remove(name + ".bad")
		if err := os.Link(name, name+".bad"); err != nil {
			log.Printf("connectors: %v", err)
			return
		}
		if err := c.saveAccess(); err != nil {
			log.Printf("connectors: %v", err)
		}
		return
	}
	c.access = lists
}

// saveAccess writes the lists. Call it with c.mu held.
func (c *ConnectorAdmin) saveAccess() error {
	name := c.accessFile()
	if name == "" {
		return nil
	}
	b, err := json.Marshal(c.access)
	if err != nil {
		return err
	}
	return filestore.Write(name, b)
}

// oldServices runs one time in the life of an installation: the services that have
// an account now are for all agents, as they were before there was a list for each
// service. Until the connector answers, all stays as before.
func (c *ConnectorAdmin) oldServices(ctx context.Context) error {
	c.mu.Lock()
	c.loadAccess()
	done := c.access != nil
	c.mu.Unlock()
	if done {
		return nil
	}
	var conns []connectorConnection
	if err := c.do(ctx, http.MethodGet, "/api/connections", nil, &conns); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.access != nil { // a request at the same time did it
		return nil
	}
	c.access = map[string]Access{}
	for _, cn := range conns {
		if !cn.Virtual {
			c.access[cn.Service] = Access{All: true}
		}
	}
	if err := c.saveAccess(); err != nil {
		log.Printf("connectors: %v", err)
	}
	return nil
}

// AccessOf tells who can use service. A service that needs no account is for all
// until the owner selects something else: there is nothing of the owner in it.
func (c *ConnectorAdmin) AccessOf(ctx context.Context, service string) Access {
	a, _ := c.accessOf(ctx, service)
	return a
}

// accessOf is AccessOf. listed is false when there is no list for the service: it
// has no account that the owner connected.
func (c *ConnectorAdmin) accessOf(ctx context.Context, service string) (a Access, listed bool) {
	// The page gets lists, not null.
	defer func() {
		if a.Scopes == nil {
			a.Scopes = []AgentScope{}
		}
		if a.Agents == nil {
			a.Agents = []AgentRef{}
		}
	}()
	if c.oldServices(ctx) != nil {
		return Access{All: true}, false
	}
	_, _ = c.providers(ctx) // sets c.open; an old catalogue is better than none
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listOf(service)
}

// listOf gives the list of a service, or what is good for a service with no list. Call
// it with c.mu held.
func (c *ConnectorAdmin) listOf(service string) (a Access, listed bool) {
	if a, ok := c.access[service]; ok {
		return a, true
	}
	if a, ok := c.access[noList]; ok {
		return a, false
	}
	return Access{All: c.open[service]}, false
}

// errOldList: the owner changed the list in a different window.
var errOldList = errors.New("the list of agents changed in a different window")

func (a Access) nobody() bool { return !a.All && len(a.Scopes)+len(a.Agents) == 0 }

func (a Access) equal(b Access) bool {
	return a.All == b.All && slices.Equal(a.Scopes, b.Scopes) && slices.Equal(a.Agents, b.Agents)
}

// SetAccess saves who can use service. was is the list that the owner saw (nil: not
// known). With a different list in the broker nothing changes, and the error is
// errOldList: a window with an old list must not give an access back.
func (c *ConnectorAdmin) SetAccess(ctx context.Context, service string, a Access, was *Access) error {
	if !validService(service) {
		return errors.New("bad service name")
	}
	a, err := a.check()
	if err != nil {
		return err
	}
	if was != nil {
		_, _ = c.providers(ctx) // sets c.open
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadAccess()
	if c.access == nil {
		return errors.New("the connector did not answer yet: try again after some seconds")
	}
	old, had := c.access[service]
	if was != nil {
		now, _ := c.listOf(service)
		now, _ = now.check()
		if seen, err := was.check(); err != nil {
			return err
		} else if !now.equal(seen) {
			return errOldList
		}
	}
	c.access[service] = a
	if err := c.saveAccess(); err != nil {
		if delete(c.access, service); had {
			c.access[service] = old
		}
		return fmt.Errorf("the broker cannot save the list: %w", err)
	}
	log.Printf("connectors: the owner set who can use %s: all %t, %d workspaces, %d agents", service, a.All, len(a.Scopes), len(a.Agents))
	return nil
}

// newService gives a service that gets its first account an empty list. A list
// that is there stays, for example when the owner changes a key. undo takes the new
// list away again: the service did not get the account.
func (c *ConnectorAdmin) newService(ctx context.Context, service string) (undo func(), err error) {
	if err := c.oldServices(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.access[service]; ok {
		return func() {}, nil
	}
	c.access[service] = Access{}
	if err := c.saveAccess(); err != nil {
		delete(c.access, service)
		return nil, fmt.Errorf("the broker cannot save the list of agents: %w", err)
	}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if a, ok := c.access[service]; !ok || !a.nobody() {
			return // the owner selected agents at the same time
		}
		delete(c.access, service)
		if err := c.saveAccess(); err != nil {
			log.Printf("connectors: %v", err)
		}
	}, nil
}

// notForAgent is the text for an agent that is not in the list of a service.
func notForAgent(service string) string {
	return fmt.Sprintf("the owner did not give you the service %s: the owner can do it in the portal, page Tools, “Who can use it”", service)
}

// visible removes the services that the agent of k cannot use from an answer of the
// connector to the list path. accounts tells that the list has the connected
// accounts: then all other services go. In a catalogue, only the services with a
// list that has no k go, so that an agent can still tell the owner what to connect.
// limit is the most items of the answer (0: all).
func (c *ConnectorAdmin) visible(ctx context.Context, k key.Key, accounts bool, limit int, body []byte) ([]byte, error) {
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, err
	}
	var items []json.RawMessage
	if data := answer["data"]; len(data) == 0 || json.Unmarshal(data, &items) != nil {
		return body, nil // not a list
	}
	known := map[string]bool{}
	kept := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		// /v1/apps/authenticated gives only the names of the services.
		var service string
		if json.Unmarshal(item, &service) != nil {
			var of struct {
				Service string `json:"service"`
			}
			_ = json.Unmarshal(item, &of)
			service = of.Service
		}
		show, seen := known[service]
		if !seen {
			a, listed := c.accessOf(ctx, service)
			show = a.serves(k) || !accounts && !listed
			known[service] = show
		}
		if show {
			kept = append(kept, item)
		}
	}
	if limit > 0 {
		kept = kept[:min(len(kept), limit)]
	}
	data, err := json.Marshal(kept)
	if err != nil {
		return nil, err
	}
	answer["data"] = data
	return json.Marshal(answer)
}
