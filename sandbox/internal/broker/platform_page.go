package broker

import (
	"cmp"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// Pager is a Platform that has something to show to the owner.
type Pager interface {
	Page(ctx context.Context, p adapter.PageParams) (adapter.Page, error)
	Act(ctx context.Context, p adapter.ActParams) (adapter.ActResult, error)
}

// PlatformView is one entry of GET /api/platforms.
type PlatformView struct {
	Name      string        `json:"name"`
	Title     string        `json:"title"`
	Connected bool          `json:"connected"`
	AwaySince *time.Time    `json:"away_since,omitempty"`
	Runs      int           `json:"runs"`
	Page      *adapter.Page `json:"page,omitempty"` // with no agents
	Agents    []AgentChoice `json:"agents,omitempty"`
	// Adapter is the job of the setup helper for the adapter. nil: none.
	Adapter *AdapterWork `json:"adapter,omitempty"`
	// CanRemove: the setup helper can remove the adapter now.
	CanRemove bool `json:"can_remove"`
}

// AgentChoice is an agent of a platform for the lists of the owner.
type AgentChoice struct {
	Agent string `json:"agent"` // its ID in the keys of its runs
	// Ref is its value in a list of the Macs. Each agent has a different one.
	Ref string `json:"ref"`
	// Old is the value that a list from before has for it: its short name. All agents
	// with this name have the same one. "" when it is Ref.
	Old     string `json:"old,omitempty"`
	Name    string `json:"name"`
	Scope   string `json:"scope,omitempty"` // the name of the workspace
	ScopeID string `json:"scope_id,omitempty"`
}

func agentChoices(platform string, agents []adapter.PageAgent) (list []AgentChoice) {
	for _, a := range agents {
		// A name of only signs gives no short name, and an ID can be such a name.
		ref, old := nameRef(platform, a.ID), ""
		if shortNames(platform) {
			old = nameRef(platform, a.Name)
		}
		if ref = cmp.Or(ref, old); ref == "" {
			continue
		}
		if old == ref {
			old = ""
		}
		list = append(list, AgentChoice{Agent: a.ID, Ref: ref, Old: old, Name: cmp.Or(a.Name, a.ID), Scope: a.Scope, ScopeID: a.ScopeID})
	}
	return list
}

const (
	pageCacheTTL       = 2 * time.Second
	pageReadTimeout    = 10 * time.Second
	pageActTimeout     = 60 * time.Second
	pageRefreshTimeout = 5 * time.Second
	pageActBodyMax     = 64 << 10
	pageActTextMax     = 4096
)

type platformPageEntry struct {
	page       *adapter.Page
	at         time.Time
	awaySince  *time.Time
	failed     bool
	busy       bool
	seq        uint64
	appliedSeq uint64
}

// PlatformPages caches the last validated page of each Pager platform.
type PlatformPages struct {
	platforms func() *Platforms
	helper    func() *Helper
	runs      func(platform string) int
	firstTask func(platform string) adapter.FirstTask
	onSince   func(platform string, since time.Time)
	now       func() time.Time

	mu      sync.Mutex
	entries map[string]*platformPageEntry
}

func (a *Admin) platformPages() *PlatformPages {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pages == nil {
		a.pages = &PlatformPages{
			platforms: func() *Platforms {
				a.mu.Lock()
				p := a.Platforms
				a.mu.Unlock()
				return p
			},
			helper: func() *Helper {
				a.mu.Lock()
				defer a.mu.Unlock()
				return a.Helper
			},
			runs: a.PlatformRuns,
			firstTask: func(name string) adapter.FirstTask {
				a.mu.Lock()
				o := a.Onboarding
				a.mu.Unlock()
				if o == nil {
					return adapter.FirstTask{}
				}
				return o.FirstTask(name)
			},
			onSince: func(name string, since time.Time) {
				a.mu.Lock()
				o := a.Onboarding
				a.mu.Unlock()
				if o != nil {
					o.PlatformSince(name, since)
				}
			},
			now:     time.Now,
			entries: map[string]*platformPageEntry{},
		}
	}
	return a.pages
}

func (c *PlatformPages) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *PlatformPages) paramsFor(name string) adapter.PageParams {
	var p adapter.PageParams
	if c.runs != nil {
		p.Runs = c.runs(name)
	}
	if c.firstTask != nil {
		p.FirstTask = c.firstTask(name)
	}
	return p
}

func (c *PlatformPages) entry(name string) *platformPageEntry {
	if c.entries == nil {
		c.entries = map[string]*platformPageEntry{}
	}
	e := c.entries[name]
	if e == nil {
		e = &platformPageEntry{}
		c.entries[name] = e
	}
	return e
}

// ReadPlatformPage reads the page of a platform now. So the portal has the cards of an
// adapter as soon as it connects, and does not say that it is away.
func (a *Admin) ReadPlatformPage(platform string) {
	if pl, ok := a.Platforms.get(platform); ok {
		if pg, ok := pl.(Pager); ok {
			a.platformPages().refreshNow(platform, pg)
		}
	}
}

// Since returns the cached Page.Since of platform, or zero if not known.
func (c *PlatformPages) Since(name string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[name]; e != nil && e.page != nil {
		return e.page.Since
	}
	return time.Time{}
}

// viewFor returns the cached view of one platform without waiting and starts a
// background read when the cache is older than pageCacheTTL.
func (c *PlatformPages) viewFor(pl Platform) PlatformView {
	runs := 0
	if c.runs != nil {
		runs = c.runs(pl.Name())
	}
	v := PlatformView{
		Name:      pl.Name(),
		Title:     pl.Title(),
		Connected: true,
		Runs:      runs,
	}
	if _, ok := pl.(*remotePlatform); ok && c.helper != nil {
		h := c.helper()
		v.Adapter = h.Work(pl.Name())
		v.CanRemove = h.Here() && (v.Adapter == nil || v.Adapter.State == stepFailed)
	}
	pg, ok := pl.(Pager)
	if !ok {
		return v
	}
	// The cache is older than the stream, and empty after a start of the broker.
	if r, ok := pl.(*remotePlatform); ok {
		if since, away := r.Away(); away {
			v.Connected, v.AwaySince = false, &since
			return v
		}
	}
	now := c.clock()
	c.mu.Lock()
	e := c.entry(pl.Name())
	if e.failed {
		v.Connected = false
		if e.awaySince != nil {
			t := *e.awaySince
			v.AwaySince = &t
		}
	} else if e.page != nil {
		page := *e.page
		page.Agents = nil
		v.Page, v.Agents = &page, agentChoices(pl.Name(), e.page.Agents)
	}
	stale := e.at.IsZero() || now.Sub(e.at) >= pageCacheTTL
	var seq uint64
	if stale && !e.busy {
		e.busy = true
		e.seq++
		seq = e.seq
	}
	c.mu.Unlock()
	if seq != 0 {
		go c.fetch(pl.Name(), pg, seq, pageReadTimeout)
	}
	return v
}

// List gives the cached view of each platform in name order. It never waits:
// when a cached page is older than pageCacheTTL, one read starts in the
// background.
func (c *PlatformPages) List() []PlatformView {
	var all []Platform
	if c.platforms != nil {
		all = c.platforms().All()
	}
	out := make([]PlatformView, 0, len(all))
	for _, pl := range all {
		out = append(out, c.viewFor(pl))
	}
	return out
}

func (c *PlatformPages) fetch(name string, pg Pager, seq uint64, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	read := func() (adapter.Page, error) {
		page, err := pg.Page(ctx, c.paramsFor(name))
		if err != nil {
			return adapter.Page{}, err
		}
		if cerr := page.Check(); cerr != nil {
			return adapter.Page{}, cerr
		}
		redactPage(&page)
		return page, nil
	}
	page, err := read()
	if err == nil && !page.Since.IsZero() && c.onSince != nil {
		c.mu.Lock()
		var oldSince time.Time
		if e := c.entries[name]; e != nil && e.page != nil {
			oldSince = e.page.Since
		}
		c.mu.Unlock()
		if !page.Since.Equal(oldSince) {
			c.onSince(name, page.Since)
			// Re-read once so cards reflect any first_task invalidated by the new Since.
			if p2, err2 := read(); err2 == nil {
				page = p2
			}
		}
	}
	now := c.clock()
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entry(name)
	if seq == e.seq {
		e.busy = false
	}
	if seq < e.appliedSeq {
		return
	}
	e.appliedSeq = seq
	e.at = now
	if err != nil {
		log.Printf("platform %s: page read failed: %v", name, safetext.Secrets(err.Error()))
		e.failed = true
		e.page = nil
		if e.awaySince == nil {
			t := now.UTC()
			e.awaySince = &t
		}
		return
	}
	e.failed = false
	e.awaySince = nil
	e.page = &page
}

// refreshNow reads the page synchronously with at most pageRefreshTimeout so a
// browser sees the updated page immediately after an action.
func (c *PlatformPages) refreshNow(name string, pg Pager) {
	c.mu.Lock()
	e := c.entry(name)
	e.seq++
	seq := e.seq
	c.mu.Unlock()
	c.fetch(name, pg, seq, pageRefreshTimeout)
}

// secretValues collects values from fields that belong to secret fields of the
// cached card, or whose key name indicates a secret.
func (c *PlatformPages) secretValues(name, card string, fields map[string]string) []string {
	secretFields := map[string]bool{}
	c.mu.Lock()
	if e := c.entries[name]; e != nil && e.page != nil {
		for _, cd := range e.page.Cards {
			if cd.ID == card {
				for _, f := range cd.Fields {
					if f.Secret {
						secretFields[f.ID] = true
					}
				}
			}
		}
	}
	c.mu.Unlock()
	var out []string
	for k, v := range fields {
		if v == "" {
			continue
		}
		lk := strings.ToLower(k)
		if secretFields[k] || strings.Contains(lk, "token") || strings.Contains(lk, "secret") || strings.Contains(lk, "password") || strings.Contains(lk, "key") {
			out = append(out, v)
			if t := strings.TrimSpace(v); t != "" && t != v {
				out = append(out, t)
			}
		}
	}
	return out
}

func scrubSecrets(s string, secrets []string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	return safetext.Secrets(s)
}

func cleanActionText(s string, secrets []string) string {
	s = scrubSecrets(s, secrets)
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == 0x061C || r == 0x200E || r == 0x200F ||
			(r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			return -1
		}
		return r
	}, s)
	return safetext.Cut(s, pageActTextMax)
}

// redactPage runs safetext.Secrets on every human-readable text in p. Machine IDs
// and Rev tokens are kept intact.
func redactPage(p *adapter.Page) {
	for i := range p.Agents {
		p.Agents[i].Name = safetext.Secrets(p.Agents[i].Name)
		p.Agents[i].Scope = safetext.Secrets(p.Agents[i].Scope)
	}
	for i := range p.Cards {
		c := &p.Cards[i]
		c.Title = safetext.Secrets(c.Title)
		c.Tag = safetext.Secrets(c.Tag)
		c.Say = safetext.Secrets(c.Say)
		for j := range c.Lines {
			c.Lines[j].Text = safetext.Secrets(c.Lines[j].Text)
			c.Lines[j].URL = safetext.Secrets(c.Lines[j].URL)
		}
		for j := range c.Tables {
			tb := &c.Tables[j]
			tb.Title = safetext.Secrets(tb.Title)
			for k := range tb.Heads {
				tb.Heads[k] = safetext.Secrets(tb.Heads[k])
			}
			for k := range tb.Rows {
				for m := range tb.Rows[k].Cells {
					tb.Rows[k].Cells[m] = safetext.Secrets(tb.Rows[k].Cells[m])
				}
				tb.Rows[k].Note = safetext.Secrets(tb.Rows[k].Note)
			}
		}
		for j := range c.Fields {
			f := &c.Fields[j]
			f.Label = safetext.Secrets(f.Label)
			f.Help = safetext.Secrets(f.Help)
			f.Placeholder = safetext.Secrets(f.Placeholder)
			if !f.Secret {
				f.Value = safetext.Secrets(f.Value)
			}
		}
		for j := range c.Actions {
			c.Actions[j].Text = safetext.Secrets(c.Actions[j].Text)
			c.Actions[j].Confirm = safetext.Secrets(c.Actions[j].Confirm)
		}
	}
}

func (a *Admin) platformPageRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/platforms", auth(func(w http.ResponseWriter, _ *http.Request) {
		adminReply(w, http.StatusOK, a.platformPages().List())
	}))
	mux.HandleFunc("POST /api/platforms/{platform}/act", auth(func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("platform")
		pl, ok := a.Platforms.get(name)
		if !ok {
			adminFail(w, http.StatusNotFound, "There is no platform with this name.")
			return
		}
		pg, ok := pl.(Pager)
		if !ok {
			adminFail(w, http.StatusNotFound, "This platform has no actions.")
			return
		}
		var in struct {
			Card   string            `json:"card"`
			Action string            `json:"action"`
			Rev    string            `json:"rev"`
			Fields map[string]string `json:"fields"`
			Force  bool              `json:"force"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, pageActBodyMax)).Decode(&in) != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return
		}
		pages := a.platformPages()
		secrets := pages.secretValues(name, in.Card, in.Fields)
		ctx, cancel := context.WithTimeout(r.Context(), pageActTimeout)
		defer cancel()
		res, err := pg.Act(ctx, adapter.ActParams{
			Card:   in.Card,
			Action: in.Action,
			Rev:    in.Rev,
			Fields: in.Fields,
			Runs:   a.PlatformRuns(name),
			Force:  in.Force,
		})
		if err != nil {
			log.Printf("broker page: platform %s action %s/%s: %s", name, in.Card, in.Action, scrubSecrets(err.Error(), secrets))
			adminFail(w, http.StatusBadGateway, pl.Title()+" does not answer now.")
			return
		}
		res.Text = cleanActionText(res.Text, secrets)
		res.Error = cleanActionText(res.Error, secrets)
		if res.Stale {
			pages.refreshNow(name, pg)
			adminReply(w, http.StatusConflict, map[string]any{
				"error": cmp.Or(res.Error, "The settings changed. Look at them again."),
				"stale": true,
			})
			return
		}
		if res.Error != "" {
			body := map[string]string{"error": res.Error}
			if res.Field != "" {
				body["field"] = res.Field
			}
			adminReply(w, http.StatusBadRequest, body)
			return
		}
		pages.refreshNow(name, pg)
		out := map[string]string{}
		if res.Text != "" {
			out["text"] = res.Text
		}
		adminReply(w, http.StatusOK, out)
	}))
}
