package toolskills

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// wakes are the two kinds of run: with and without a wake-up.
var wakes = []bool{true, false}

func render(t *testing.T, name string, d Data) Skill {
	t.Helper()
	s, err := Render(name, d)
	if err != nil {
		t.Fatalf("Render(%q): %v", name, err)
	}
	return s
}

func has(t *testing.T, s Skill, text string) {
	t.Helper()
	if !strings.Contains(s.Content, text) {
		t.Errorf("%s: the text has no %q", s.Name, text)
	}
}

func hasNot(t *testing.T, s Skill, text string) {
	t.Helper()
	if strings.Contains(strings.ToLower(s.Content), strings.ToLower(text)) {
		t.Errorf("%s: the text has %q", s.Name, text)
	}
}

func TestRenderAll(t *testing.T) {
	want := []string{"usage", "web-fetch", "connector", "artifacts", "macos-run", "linux-run", "audio", "mobbin"}
	if strings.Join(Names, " ") != strings.Join(want, " ") {
		t.Fatalf("Names = %v, want %v", Names, want)
	}
	for _, name := range Names {
		for _, w := range wakes {
			s := render(t, name, Data{Macs: 2, Plans: 5, MemoryGB: 8, Wakes: w})
			if s.Name != name {
				t.Errorf("Name = %q, want %q", s.Name, name)
			}
			if !strings.HasPrefix(s.Content, "---\nname: "+name+"\n") {
				t.Errorf("%s: bad start of the text: %.60q", name, s.Content)
			}
			if s.Description == "" || len(s.Description) > 1024 || strings.ContainsAny(s.Description, "\r\n") {
				t.Errorf("%s: bad description (%d characters): %q", name, len(s.Description), s.Description)
			}
			if !Marked(s.Content) {
				t.Errorf("%s: the text has no mark", name)
			}
			for _, bad := range []string{"{{", "<no value>", "MSBX", "squad"} {
				hasNot(t, s, bad)
			}
			// The agent programs read the front matter as YAML: a ": " in the
			// description would make the skill unreadable.
			head, _, ok := strings.Cut(strings.TrimPrefix(s.Content, "---\n"), "\n---\n")
			if !ok {
				t.Fatalf("%s: the front matter has no end", name)
			}
			var front struct{ Name, Description string }
			if err := yaml.Unmarshal([]byte(head), &front); err != nil {
				t.Errorf("%s: the front matter is not YAML: %v", name, err)
			}
			if front.Name != name || front.Description != s.Description {
				t.Errorf("%s: front matter = %+v, Description = %q", name, front, s.Description)
			}
		}
	}
}

func TestRenderHasNoInstallationData(t *testing.T) {
	for _, name := range Names {
		for _, w := range wakes {
			s := render(t, name, Data{Macs: 2, Plans: 5, MemoryGB: 8, Wakes: w})
			for line := range strings.Lines(s.Content) {
				if strings.Contains(line, "example") {
					continue
				}
				for _, bad := range []string{"issue comment", "Jessica", "xcodegen generate"} {
					if strings.Contains(line, bad) {
						t.Errorf("%s: the text has %q: %s", name, bad, line)
					}
				}
			}
		}
	}
}

func TestRenderMacs(t *testing.T) {
	for _, w := range wakes {
		one := render(t, "macos-run", Data{Macs: 1, Plans: 1, MemoryGB: 8, Wakes: w})
		has(t, one, "has one Mac.")
		has(t, one, "one test plan can run")
		hasNot(t, one, "1 Mac")
		hasNot(t, one, "1 test plan")
		has(t, one, "8 GB")

		more := render(t, "macos-run", Data{Macs: 2, Plans: 5, MemoryGB: 8, Wakes: w})
		has(t, more, "2 Macs")
		has(t, more, "5 test plans")
		has(t, more, "8 GB")

		// The memory comes from the data, not from the text.
		big := render(t, "macos-run", Data{Macs: 2, Plans: 5, MemoryGB: 16, Wakes: w})
		has(t, big, "16 GB")
		hasNot(t, big, "8 GB")
	}
}

func TestRenderLinuxMachines(t *testing.T) {
	for _, w := range wakes {
		one := render(t, "linux-run", Data{LinuxMachines: 1, LinuxJobs: 1, Wakes: w})
		has(t, one, "has one Linux machine. At most one job can run at the same time. All agents and projects share it.")
		has(t, one, "linux-run submit -C <repo>")

		more := render(t, "linux-run", Data{LinuxMachines: 2, LinuxJobs: 3, Wakes: w})
		has(t, more, "has 2 Linux machines. At most 3 jobs can run at the same time on all of them together. All agents and projects share them.")
	}
	has(t, render(t, "linux-run", Data{Wakes: true}), "**end your turn** immediately")
	has(t, render(t, "linux-run", Data{}), "linux-run wait <job ID>")
	hasNot(t, render(t, "linux-run", Data{}), "end your turn")
}

func TestRenderWakes(t *testing.T) {
	yes := render(t, "macos-run", Data{Macs: 2, Plans: 5, MemoryGB: 8, Wakes: true})
	has(t, yes, "end your turn")
	hasNot(t, yes, "macos-run wait <job ID>")

	no := render(t, "macos-run", Data{Macs: 2, Plans: 5, MemoryGB: 8})
	has(t, no, "macos-run wait <job ID>")
	hasNot(t, no, "end your turn")
	hasNot(t, no, "wakes you")

	if yes.Description != no.Description {
		t.Error("the description must be the same with and without a wake-up")
	}
	if strings.Contains(strings.ToLower(yes.Description), "async") {
		t.Errorf("the description is not true without a wake-up: %q", yes.Description)
	}
}

// markLine is the last line of the text.
func markLine(s Skill) string {
	lines := strings.Split(strings.TrimSuffix(s.Content, "\n"), "\n")
	return lines[len(lines)-1]
}

func TestMarkChangesWithTheText(t *testing.T) {
	d := Data{Macs: 2, Plans: 5, MemoryGB: 8}
	a, b := render(t, "macos-run", d), render(t, "macos-run", d)
	if a != b {
		t.Error("the same data gives two texts")
	}
	d.Macs = 3
	c := render(t, "macos-run", d)
	if markLine(a) == markLine(c) {
		t.Errorf("two texts have the same mark %s", markLine(a))
	}
	if !strings.HasPrefix(markLine(a), "<!-- groundcrew tool skill: macos-run ") {
		t.Errorf("bad mark %s", markLine(a))
	}
}

func TestMarked(t *testing.T) {
	const mark = "<!-- groundcrew tool skill: usage 0123456789ab -->"
	for _, c := range []struct {
		text string
		want bool
	}{
		{"# A skill\n" + mark + "\n", true},
		{"# A skill\n" + mark, true}, // a program can remove the last line end
		{"# A skill\n<!-- groundcrew tool skill: other ba9876543210 -->\n", true},
		{"", false},
		{"# A skill\n", false},
		{"# A skill\n" + mark + "\nmore text\n", false},
		{"# A skill\ntext before " + mark + "\n", false},
		{"# A skill\n<!-- groundcrew tool skill: usage 0123 -->\n", false},
	} {
		if got := Marked(c.text); got != c.want {
			t.Errorf("Marked(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}

func TestRenderUnknown(t *testing.T) {
	for _, name := range []string{"x", "", "../skills/usage"} {
		if _, err := Render(name, Data{}); err == nil {
			t.Errorf("Render(%q) gives no error", name)
		}
	}
}

func TestIntact(t *testing.T) {
	good := render(t, "usage", Data{}).Content
	for _, c := range []struct {
		name, text string
		want       bool
	}{
		{"as written", good, true},
		{"no last line end", strings.TrimSuffix(good, "\n"), true},
		{"a new line in the text", strings.Replace(good, "\n<!--", "\nMy line.\n<!--", 1), false},
		{"a different name", strings.Replace(good, "tool skill: usage", "tool skill: audio", 1), false},
		{"text after the mark", good + "more\n", false},
		{"no mark", "# A skill\n", false},
		{"nothing", "", false},
	} {
		if got := Intact("usage", c.text); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
