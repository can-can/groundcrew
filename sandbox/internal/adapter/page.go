package adapter

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// Page is what a platform shows the owner: its steps, in their order.
type Page struct {
	Cards  []Card      `json:"cards"`
	Agents []PageAgent `json:"agents,omitempty"` // the choices in the lists of the owner (Macs)
	// Since: a run that started before this time tells nothing about the
	// connection of now. The adapter keeps it in its volume.
	Since time.Time `json:"since,omitzero"`
}

// PageAgent is one agent choice that a platform gives for lists of the owner.
type PageAgent struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Scope string `json:"scope,omitempty"` // the name of the workspace
	// ScopeID is the scope of the keys of its runs. With it, the owner can select the
	// whole workspace. Two agents can have the same Name and the same Scope name.
	ScopeID string `json:"scope_id,omitempty"`
}

// Card is one setup step or settings card of a platform.
type Card struct {
	ID      string   `json:"id"` // [a-z0-9_]{1,32}; the step ID is <platform>_<id>
	Title   string   `json:"title"`
	Who     string   `json:"who"`           // person or groundcrew
	State   string   `json:"state"`         // todo, running, done, failed, skipped
	Tag     string   `json:"tag,omitempty"` // other words for the tag
	Say     string   `json:"say,omitempty"` // what an install agent tells the person
	Rev     string   `json:"rev,omitempty"` // an action sends it back
	Lines   []Line   `json:"lines,omitempty"`
	Tables  []Table  `json:"tables,omitempty"`
	Fields  []Field  `json:"fields,omitempty"`
	Actions []Action `json:"actions,omitempty"`
}

// Line is one line of text or a link in a card.
type Line struct {
	Text string `json:"text"`
	Kind string `json:"kind,omitempty"` // "", sub, error, step (a numbered thing to do)
	URL  string `json:"url,omitempty"`  // http or https: the line is a link
}

// Table is a table of rows in a card.
type Table struct {
	Title string   `json:"title,omitempty"`
	Heads []string `json:"heads"`
	Rows  []Row    `json:"rows"`
}

// Row is one row of a Table.
type Row struct {
	Cells []string `json:"cells"`          // "\n" starts the small second line of a cell
	Note  string   `json:"note,omitempty"` // one line below the row
	Bad   bool     `json:"bad,omitempty"`  // the row has a fault
}

// Field is an input field of a card form.
type Field struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Help        string `json:"help,omitempty"`
	Secret      bool   `json:"secret,omitempty"` // the broker removes Value
	Check       bool   `json:"check,omitempty"`  // check box; Value is "true" or ""
	Value       string `json:"value,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
}

// Action is a button of a card.
type Action struct {
	ID       string `json:"id"`
	Text     string `json:"text"`
	Look     string `json:"look,omitempty"`      // "", main, danger
	Form     bool   `json:"form,omitempty"`      // sends the fields
	Confirm  string `json:"confirm,omitempty"`   // a question before the action
	EndsRuns bool   `json:"ends_runs,omitempty"` // can end the active runs of the platform
}

// PageParams is the input to page.view.
type PageParams struct {
	Runs      int       `json:"runs"` // active runs of the platform
	FirstTask FirstTask `json:"first_task"`
}

// FirstTask is the broker's record of the first task of a platform.
type FirstTask struct {
	State string `json:"state"` // "", running, passed, failed, not_started
	Exit  int    `json:"exit,omitempty"`
}

// ActParams is the input to page.action.
type ActParams struct {
	Card   string            `json:"card"`
	Action string            `json:"action"`
	Rev    string            `json:"rev,omitempty"`
	Fields map[string]string `json:"fields,omitempty"`
	Runs   int               `json:"runs"`
	Force  bool              `json:"force,omitempty"` // the person agreed to end the runs
}

// ActResult is the answer of page.action.
type ActResult struct {
	Text  string `json:"text,omitempty"`  // what the page says after a good action
	Error string `json:"error,omitempty"` // a refusal, for the person
	Field string `json:"field,omitempty"` // the field of the refusal
	Stale bool   `json:"stale,omitempty"` // Rev is old
}

// PageAgentsMax is the most entries of Page.Agents.
const PageAgentsMax = 500

const (
	maxPageCards     = 12
	maxCardLines     = 30
	maxCardTables    = 2
	maxCardFields    = 8
	maxCardActions   = 4
	maxTableRows     = 300
	maxTableCells    = 6
	maxTextRunes     = 600
	maxCellRunes     = 200
	maxFieldValBytes = 4096
	maxURLBytes      = 2048
)

var cardIDRe = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// Check enforces the limits and valid values of a Page, clears each secret
// field value, strips control and text-direction characters, and cuts long
// texts to their limits.
func (p *Page) Check() error {
	if len(p.Cards) > maxPageCards {
		return fmt.Errorf("page has %d cards; limit is %d", len(p.Cards), maxPageCards)
	}
	if len(p.Agents) > PageAgentsMax {
		return fmt.Errorf("page has %d agents; limit is %d", len(p.Agents), PageAgentsMax)
	}
	for i := range p.Agents {
		a := &p.Agents[i]
		if !key.ValidID(a.ID) {
			return fmt.Errorf("agents[%d]: bad id %q", i, a.ID)
		}
		if a.ScopeID != "" && !key.ValidID(a.ScopeID) {
			return fmt.Errorf("agents[%d]: bad scope id %q", i, a.ScopeID)
		}
		a.Name = cleanPageText(a.Name, maxTextRunes, false)
		a.Scope = cleanPageText(a.Scope, maxTextRunes, false)
	}
	seenCards := make(map[string]bool, len(p.Cards))
	for i := range p.Cards {
		c := &p.Cards[i]
		if !cardIDRe.MatchString(c.ID) {
			return fmt.Errorf("cards[%d]: bad id %q", i, c.ID)
		}
		if seenCards[c.ID] {
			return fmt.Errorf("duplicate card id %q", c.ID)
		}
		seenCards[c.ID] = true
		if err := checkCard(c); err != nil {
			return fmt.Errorf("card %s: %w", c.ID, err)
		}
	}
	return nil
}

func checkCard(c *Card) error {
	switch c.Who {
	case "person", "groundcrew":
	default:
		return fmt.Errorf("unknown who %q", c.Who)
	}
	switch c.State {
	case "todo", "running", "done", "failed", "skipped":
	default:
		return fmt.Errorf("unknown state %q", c.State)
	}
	c.Title = cleanPageText(c.Title, maxTextRunes, false)
	c.Tag = cleanPageText(c.Tag, maxTextRunes, false)
	c.Say = cleanPageText(c.Say, maxTextRunes, false)
	c.Rev = cleanPageText(c.Rev, maxTextRunes, false)

	if len(c.Lines) > maxCardLines {
		return fmt.Errorf("%d lines; limit is %d", len(c.Lines), maxCardLines)
	}
	for i := range c.Lines {
		ln := &c.Lines[i]
		switch ln.Kind {
		case "", "sub", "error", "step":
		default:
			return fmt.Errorf("lines[%d]: unknown kind %q", i, ln.Kind)
		}
		if ln.URL != "" {
			if err := checkPageURL(ln.URL); err != nil {
				return fmt.Errorf("lines[%d]: %w", i, err)
			}
		}
		ln.Text = cleanPageText(ln.Text, maxTextRunes, false)
	}

	if len(c.Tables) > maxCardTables {
		return fmt.Errorf("%d tables; limit is %d", len(c.Tables), maxCardTables)
	}
	for i := range c.Tables {
		tb := &c.Tables[i]
		tb.Title = cleanPageText(tb.Title, maxTextRunes, false)
		if len(tb.Heads) > maxTableCells {
			return fmt.Errorf("tables[%d]: %d heads; limit is %d", i, len(tb.Heads), maxTableCells)
		}
		for j := range tb.Heads {
			tb.Heads[j] = cleanPageText(tb.Heads[j], maxTextRunes, false)
		}
		if len(tb.Rows) > maxTableRows {
			return fmt.Errorf("tables[%d]: %d rows; limit is %d", i, len(tb.Rows), maxTableRows)
		}
		for j := range tb.Rows {
			r := &tb.Rows[j]
			if len(r.Cells) > maxTableCells {
				return fmt.Errorf("tables[%d].rows[%d]: %d cells; limit is %d", i, j, len(r.Cells), maxTableCells)
			}
			for k := range r.Cells {
				r.Cells[k] = cleanPageText(r.Cells[k], maxCellRunes, true)
			}
			r.Note = cleanPageText(r.Note, maxTextRunes, false)
		}
	}

	if len(c.Fields) > maxCardFields {
		return fmt.Errorf("%d fields; limit is %d", len(c.Fields), maxCardFields)
	}
	seenFields := make(map[string]bool, len(c.Fields))
	for i := range c.Fields {
		f := &c.Fields[i]
		if !cardIDRe.MatchString(f.ID) {
			return fmt.Errorf("fields[%d]: bad id %q", i, f.ID)
		}
		if seenFields[f.ID] {
			return fmt.Errorf("duplicate field id %q", f.ID)
		}
		seenFields[f.ID] = true
		if f.Check && f.Secret {
			return fmt.Errorf("fields[%d]: check field cannot be secret", i)
		}
		f.Label = cleanPageText(f.Label, maxTextRunes, false)
		f.Help = cleanPageText(f.Help, maxTextRunes, false)
		f.Placeholder = cleanPageText(f.Placeholder, maxTextRunes, false)
		switch {
		case f.Secret:
			f.Value = ""
		case f.Check:
			if f.Value != "true" {
				f.Value = ""
			}
		default:
			f.Value = cleanFieldValue(f.Value, maxFieldValBytes)
		}
	}

	if len(c.Actions) > maxCardActions {
		return fmt.Errorf("%d actions; limit is %d", len(c.Actions), maxCardActions)
	}
	seenActions := make(map[string]bool, len(c.Actions))
	for i := range c.Actions {
		a := &c.Actions[i]
		if !cardIDRe.MatchString(a.ID) {
			return fmt.Errorf("actions[%d]: bad id %q", i, a.ID)
		}
		if seenActions[a.ID] {
			return fmt.Errorf("duplicate action id %q", a.ID)
		}
		seenActions[a.ID] = true
		switch a.Look {
		case "", "main", "danger":
		default:
			return fmt.Errorf("actions[%d]: unknown look %q", i, a.Look)
		}
		a.Text = cleanPageText(a.Text, maxTextRunes, false)
		a.Confirm = cleanPageText(a.Confirm, maxTextRunes, false)
	}
	return nil
}

func checkPageURL(raw string) error {
	if len(raw) > maxURLBytes {
		return errors.New("url is too long")
	}
	for _, r := range raw {
		if unicode.IsControl(r) || isBidi(r) {
			return errors.New("url has a forbidden character")
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("url %q must be http or https", raw)
	}
	return nil
}

func isBidi(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

func cleanPageText(s string, maxRunes int, allowNL bool) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if allowNL && r == '\n' {
			return '\n'
		}
		if unicode.IsControl(r) || isBidi(r) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > maxRunes {
		return string(r[:maxRunes])
	}
	return s
}

func cleanFieldValue(s string, maxBytes int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || isBidi(r) {
			return -1
		}
		return r
	}, s)
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}
