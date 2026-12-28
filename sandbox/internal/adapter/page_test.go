package adapter

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func validPage() Page {
	return Page{
		Cards: []Card{{
			ID: "tokens", Title: "Address and tokens", Who: "person", State: "todo",
			Lines:   []Line{{Text: "Open Acme", Kind: "sub", URL: "https://acme.example/docs"}},
			Tables:  []Table{{Title: "Plan", Heads: []string{"Agent", "Gets"}, Rows: []Row{{Cells: []string{"Leo\nDemo", "connector"}}}}},
			Fields:  []Field{{ID: "token", Label: "Token", Secret: true, Value: "should-be-cleared"}, {ID: "addr", Label: "Address", Value: "https://acme.example"}},
			Actions: []Action{{ID: "save", Text: "Connect", Look: "main", Form: true}},
		}},
		Agents: []PageAgent{{ID: "ag1", Name: "Leo", Scope: "Demo"}},
	}
}

func TestPageCheckValidAndCleaning(t *testing.T) {
	p := validPage()
	// Control chars and bidi override/isolate chars are removed; \n stays in cells only.
	p.Cards[0].Title = "Bad\x00\u202eTitle\nLine2"
	p.Cards[0].Say = "Say \u2066hello\u2069\t!"
	p.Cards[0].Lines[0].Text = strings.Repeat("a", 700)
	p.Cards[0].Tables[0].Rows[0].Cells[0] = "Leo\nDemo\x07\u200f" + strings.Repeat("b", 250)
	p.Cards[0].Fields[1].Value = strings.Repeat("é", 3000) // 6000 bytes (> 4 KiB)

	if err := p.Check(); err != nil {
		t.Fatalf("Check failed: %v", err)
	}
	if p.Cards[0].Fields[0].Value != "" {
		t.Fatalf("secret field value kept: %q", p.Cards[0].Fields[0].Value)
	}
	if p.Cards[0].Title != "BadTitleLine2" {
		t.Fatalf("cleaned title = %q", p.Cards[0].Title)
	}
	if p.Cards[0].Say != "Say hello!" {
		t.Fatalf("cleaned say = %q", p.Cards[0].Say)
	}
	if n := utf8.RuneCountInString(p.Cards[0].Lines[0].Text); n != 600 {
		t.Fatalf("line text runes = %d, want 600", n)
	}
	cell := p.Cards[0].Tables[0].Rows[0].Cells[0]
	if !strings.HasPrefix(cell, "Leo\nDemo") || strings.ContainsAny(cell, "\x07\u200f") || utf8.RuneCountInString(cell) != 200 {
		t.Fatalf("cleaned cell = %q (runes=%d)", cell, utf8.RuneCountInString(cell))
	}
	val := p.Cards[0].Fields[1].Value
	if len(val) > 4096 || !utf8.ValidString(val) || len(val) < 4094 {
		t.Fatalf("cleaned field value len=%d valid=%t", len(val), utf8.ValidString(val))
	}
}

func TestPageCheckErrors(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Page)
	}{
		{"too many cards", func(p *Page) {
			p.Cards = make([]Card, 13)
			for i := range p.Cards {
				p.Cards[i] = Card{ID: fmt.Sprintf("c%d", i), Title: "T", Who: "person", State: "todo"}
			}
		}},
		{"too many agents", func(p *Page) {
			p.Agents = make([]PageAgent, 501)
			for i := range p.Agents {
				p.Agents[i] = PageAgent{ID: fmt.Sprintf("a%d", i), Name: "A"}
			}
		}},
		{"too many lines", func(p *Page) { p.Cards[0].Lines = make([]Line, 31) }},
		{"too many tables", func(p *Page) { p.Cards[0].Tables = make([]Table, 3) }},
		{"too many rows", func(p *Page) { p.Cards[0].Tables[0].Rows = make([]Row, 301) }},
		{"too many heads", func(p *Page) { p.Cards[0].Tables[0].Heads = make([]string, 7) }},
		{"too many cells", func(p *Page) { p.Cards[0].Tables[0].Rows[0].Cells = make([]string, 7) }},
		{"too many fields", func(p *Page) {
			p.Cards[0].Fields = make([]Field, 9)
			for i := range p.Cards[0].Fields {
				p.Cards[0].Fields[i] = Field{ID: fmt.Sprintf("f%d", i), Label: "F"}
			}
		}},
		{"too many actions", func(p *Page) {
			p.Cards[0].Actions = make([]Action, 5)
			for i := range p.Cards[0].Actions {
				p.Cards[0].Actions[i] = Action{ID: fmt.Sprintf("a%d", i), Text: "A"}
			}
		}},
		{"bad card id", func(p *Page) { p.Cards[0].ID = "Bad-ID" }},
		{"duplicate card id", func(p *Page) { p.Cards = append(p.Cards, Card{ID: "tokens", Title: "T", Who: "person", State: "todo"}) }},
		{"bad field id", func(p *Page) { p.Cards[0].Fields[0].ID = "a.b" }},
		{"duplicate field id", func(p *Page) { p.Cards[0].Fields[1].ID = "token" }},
		{"bad action id", func(p *Page) { p.Cards[0].Actions[0].ID = "A" }},
		{"duplicate action id", func(p *Page) { p.Cards[0].Actions = append(p.Cards[0].Actions, Action{ID: "save", Text: "Again"}) }},
		{"unknown state", func(p *Page) { p.Cards[0].State = "ask" }},
		{"unknown who", func(p *Page) { p.Cards[0].Who = "terminal" }},
		{"unknown line kind", func(p *Page) { p.Cards[0].Lines[0].Kind = "warn" }},
		{"unknown action look", func(p *Page) { p.Cards[0].Actions[0].Look = "primary" }},
		{"secret check field", func(p *Page) { p.Cards[0].Fields[0].Check = true }},
		{"javascript url", func(p *Page) { p.Cards[0].Lines[0].URL = "javascript:alert(1)" }},
		{"ftp url", func(p *Page) { p.Cards[0].Lines[0].URL = "ftp://example.com" }},
		{"relative url", func(p *Page) { p.Cards[0].Lines[0].URL = "/local/path" }},
		{"empty host url", func(p *Page) { p.Cards[0].Lines[0].URL = "https://" }},
		{"url with control char", func(p *Page) { p.Cards[0].Lines[0].URL = "https://acme.example/\nfoo" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := validPage()
			tc.mod(&p)
			if err := p.Check(); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}
