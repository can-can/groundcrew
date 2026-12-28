// Package toolskills has the skills of the sandbox tools: one SKILL.md for
// each tool that tells an agent when and how to use it. The texts are
// generic; Render fills in the few values of an installation.
package toolskills

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"text/template"
)

//go:embed skills
var texts embed.FS

// Names are the tool skills, in the order that all lists use.
var Names = []string{"usage", "web-fetch", "connector", "artifacts", "macos-run", "linux-run", "audio", "mobbin"}

// Data has the values of an installation that the texts use.
type Data struct {
	Macs     int
	Plans    int // test plans that can run at the same time, on all Macs together
	MemoryGB int // memory of a build VM
	// LinuxMachines is the number of Linux machines, and LinuxJobs the number of
	// jobs that can run at the same time on all of them together.
	LinuxMachines int
	LinuxJobs     int
	// Wakes: the broker wakes the agent after a macOS job (a run from a
	// Multica issue). A run with no wake-up waits for the result.
	Wakes bool
}

// Skill is one skill for an agent.
type Skill struct {
	Name        string
	Description string // the value in the front matter
	Content     string // the full SKILL.md, with the front matter and the mark
}

// Render gives the skill name with the values of d.
func Render(name string, d Data) (Skill, error) {
	if !slices.Contains(Names, name) {
		return Skill{}, fmt.Errorf("no tool skill %q", name)
	}
	t, err := template.ParseFS(texts, "skills/"+name+"/SKILL.md")
	if err != nil {
		return Skill{}, fmt.Errorf("tool skill %s: %w", name, err)
	}
	var b strings.Builder
	if err := t.Execute(&b, d); err != nil {
		return Skill{}, fmt.Errorf("tool skill %s: %w", name, err)
	}
	text := b.String()
	_, rest, _ := strings.Cut(text, "\ndescription: ")
	desc, _, _ := strings.Cut(rest, "\n")
	return Skill{Name: name, Description: desc, Content: text + mark(name, text)}, nil
}

// mark is the last line of a skill. It tells that Groundcrew wrote the file,
// and it changes with the text.
func mark(name, text string) string {
	h := sha256.Sum256([]byte(text))
	return fmt.Sprintf("<!-- groundcrew tool skill: %s %s -->\n", name, hex.EncodeToString(h[:])[:12])
}

var markRe = regexp.MustCompile(`(?:^|\n)<!-- groundcrew tool skill: [a-z0-9-]+ [0-9a-f]{12} -->\n?$`)

// Marked tells if content ends with the mark of a tool skill. It checks only
// the form of the mark, so it also knows the skills of other versions.
func Marked(content string) bool { return markRe.MatchString(content) }

// Intact tells if content is the tool skill name as Groundcrew wrote it: the
// mark agrees with the text. A person can change the text and keep the mark.
func Intact(name, content string) bool {
	content = strings.TrimSuffix(content, "\n") + "\n" // a program can remove the last line end
	text := content[:max(0, len(content)-len(mark(name, "")))]
	return content == text+mark(name, text)
}
