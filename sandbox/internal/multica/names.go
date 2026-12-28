package multica

import (
	"context"
	"net/url"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

type nameEntry struct {
	val  nameData
	at   time.Time
	busy bool
}

// nameData has the fields of an issue, an agent or a workspace that the page shows.
type nameData struct {
	Identifier string `json:"identifier"`
	Title      string `json:"title"`
	StatusName string `json:"status_name"`
	Name       string `json:"name"`
	Slug       string `json:"slug"`
}

// Names finds the names of issues, agents and workspaces in Multica. Label
// never waits: it gives what is known and reads the rest in the background.
type Names struct {
	C *Client // nil: no names

	mu    sync.Mutex
	from  Config // the settings of the names in cache
	cache map[string]*nameEntry
}

func (n *Names) lookup(cfg Config, ws, path string, ttl time.Duration) nameData {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.cache == nil || n.from != cfg {
		n.from, n.cache = cfg, map[string]*nameEntry{}
	}
	e := n.cache[path]
	if e == nil {
		e = &nameEntry{}
		n.cache[path] = e
	}
	if !e.busy && time.Since(e.at) >= ttl {
		e.busy = true
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var v nameData
			err := n.C.get(ctx, ws, path, "name", &v)
			n.mu.Lock()
			defer n.mu.Unlock()
			e.busy, e.at = false, time.Now()
			if err == nil {
				e.val = v
			}
		}()
	}
	return e.val
}

// Label returns the known names of k in Multica.
func (n *Names) Label(k key.Key) (l adapter.Label) {
	cfg, ok := n.C.settings()
	if !ok {
		return l
	}
	ws := n.lookup(cfg, k.Scope, "/api/workspaces/"+url.PathEscape(k.Scope), time.Hour)
	l.Scope = ws.Name
	if k.Agent != "" {
		l.Agent = n.lookup(cfg, k.Scope, "/api/agents/"+url.PathEscape(k.Agent), 10*time.Minute).Name
	}
	if k.Kind != key.KindIssue {
		return l
	}
	is := n.lookup(cfg, k.Scope, "/api/issues/"+url.PathEscape(k.TaskID), time.Minute)
	l.Name, l.Title, l.Status = is.Identifier, is.Title, is.StatusName
	if cfg.AppURL != "" && ws.Slug != "" {
		l.URL = cfg.AppURL + "/" + url.PathEscape(ws.Slug) + "/issues/" + url.PathEscape(k.TaskID)
	}
	return l
}

// settle waits until each answer that a Label asked for is here, for at most max.
func (n *Names) settle(ctx context.Context, max time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, max)
	defer cancel()
	for {
		busy := false
		n.mu.Lock()
		for _, e := range n.cache {
			busy = busy || e.busy
		}
		n.mu.Unlock()
		if !busy {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}
