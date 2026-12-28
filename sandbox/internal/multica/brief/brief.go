package brief

import (
	"slices"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/tasktool"
)

const (
	markerBeginPrefix  = "<!-- BEGIN MULTICA-RUNTIME"
	markerEnd          = "<!-- END MULTICA-RUNTIME -->"
	boundaryMetaPrefix = "<!-- MULTICA-RUNTIME original-boundary:"
	agyRuleMarker      = "<!-- MULTICA-RUNTIME rule file (auto-managed; do not edit) -->"
)

// Notice replaces "# Multica Agent Runtime" at the start of translated instructions.
const Notice = "# Your task\n\n" +
	"Groundcrew runs you in a sandbox. Use `gc-task` for all that the task platform has.\n\n" +
	"There is no `multica` program and no skill `multica-platform` here. Where a text names a `multica` command, use the `gc-task` command from the list below; `gc-task OPERATION --help` has more. When the list has no such command, say in your result what you could not do.\n"

const (
	commentFormattingText = "## Comment Formatting\n\n" +
		"Write the comment body to a UTF-8 file in your work folder and pass `--file PATH` to `gc-task comment`. " +
		"Delete the file only when the command gives no error. " +
		"To show a picture in the text, attach it and link it in the file: `![name](./a.png)`.\n\n"
	attachmentsText = "## Attachments\n\n" +
		"Fetch attachments with `gc-task file ID [--to FOLDER]`; never open platform URLs directly. " +
		"A downloaded file stays local in your work folder and is not a deliverable.\n\n"
	alwaysUseCLIText = "## Always Use gc-task\n\n" +
		"Access the task platform only through `gc-task`, never `curl` or `wget`. " +
		"Report any missing capability in your result.\n\n"
	reposOpening = "Get a repository with `git clone` and make a branch for the task. `git` and `gh` have the sign-in already."
)

type sectionAction int

const (
	actTranslate sectionAction = iota
	actNotice
	actAvailableCommands
	actCommentFormatting
	actAttachments
	actAlwaysUseCLI
	actRepositories
	actSkills
	actBackgroundTaskSafety
	actShellSafety
)

type sectionSpec struct {
	heading   string
	first     []string // fixed opening words of the first body line; empty matches free-text owner sections
	mandatory bool
	action    sectionAction
}

// sectionSpecs is the single table of Multica v0.17.1 runtime brief sections
// (server/internal/daemon/execenv/runtime_config_sections.go).
var sectionSpecs = []sectionSpec{
	{
		heading:   "# Multica Agent Runtime",
		first:     []string{"You are a coding agent in the Multica platform."},
		mandatory: true,
		action:    actNotice,
	},
	{
		heading: "## Background Task Safety",
		first:   []string{"Multica marks the task terminal"},
		action:  actBackgroundTaskSafety,
	},
	{
		heading: "## Agent Identity",
		action:  actTranslate,
	},
	{
		heading: "## Requesting User",
		first:   []string{"You are working on behalf of "},
		action:  actTranslate,
	},
	{
		heading: "## Workspace Context",
		action:  actTranslate,
	},
	{
		heading: "## Available Commands",
		first: []string{
			"Prefer `--output json` for structured data.",
			"**Use `--output json` for structured data.**",
		},
		mandatory: true,
		action:    actAvailableCommands,
	},
	{
		heading:   "## Shell Safety",
		first:     []string{"With `--output json`, `multica` writes JSON to stdout"},
		mandatory: true,
		action:    actShellSafety,
	},
	{
		heading:   "## Issue Body Formatting",
		first:     []string{"An issue title already serves as its H1."},
		mandatory: true,
		action:    actTranslate,
	},
	{
		heading: "## Comment Formatting",
		first: []string{
			"For issue comments, **always write the comment body",
			"On Windows, **always write the comment body",
		},
		action: actCommentFormatting,
	},
	{
		heading: "## Repositories",
		first:   []string{"Available in this workspace — `multica repo checkout"},
		action:  actRepositories,
	},
	{
		heading: "## Project Context",
		first: []string{
			"The active project for this task is ",
			"This project is **archived**:",
			"Project description — durable context",
			"Project resources (also written to",
			"This project has no resources attached yet.",
		},
		action: actTranslate,
	},
	{
		heading: "## Instruction Precedence",
		first:   []string{"Agent Identity instructions have priority over the issue workflow below."},
		action:  actTranslate,
	},
	{
		heading: "### Workflow",
		first: []string{
			"**Every issue turn runs the same workflow.**",
			"**You are in chat mode.**",
			"**You were asked for in a discussion on a Multica doc.**",
			"**This task was triggered by quick-create.**",
			"**This task was triggered by an Autopilot in run-only mode.**",
		},
		mandatory: true,
		action:    actTranslate,
	},
	{
		heading: "### Asking for a decision",
		first:   []string{"Ask with a question card when"},
		action:  actTranslate,
	},
	{
		heading: "## Sub-issue Creation",
		first:   []string{"Default to one issue, one PR."},
		action:  actTranslate,
	},
	{
		heading: "## Skills",
		first: []string{
			"You have the following skills installed",
			"The following skills are available as files",
		},
		action: actSkills,
	},
	{
		heading: "## Mentions",
		first:   []string{"Mention links are **side-effecting actions**:"},
		action:  actTranslate,
	},
	{
		heading: "## Mention References",
		first:   []string{"In direct chat, `mention://` links"},
		action:  actTranslate,
	},
	{
		heading: "## Attachments",
		first:   []string{"Fetch issue/comment attachments via the authenticated CLI"},
		action:  actAttachments,
	},
	{
		heading:   "## Important: Always Use the `multica` CLI",
		first:     []string{"Access Multica platform resources only through the `multica` CLI"},
		mandatory: true,
		action:    actAlwaysUseCLI,
	},
	{
		heading: "## Output",
		first: []string{
			"⚠️ **Final results MUST be delivered",
			"This is a chat session.",
			"⚠️ **Your result MUST be delivered",
			"This is a quick-create task.",
			"This is a run-only autopilot task",
		},
		mandatory: true,
		action:    actTranslate,
	},
}

// Instructions translates the part of a file between the markers of the daemon. missing
// names each section of Multica that it did not find where it must be. With a missing
// section it cuts nothing: it only adds Notice and the help of gc-task at the top and
// replaces commands. skills are the names of the skills that Groundcrew put into the
// folder of the task: Multica does not know them.
func Instructions(file string, skills ...string) (out string, missing []string) {
	if prefix, inner, suffix, ok := splitStandardMarkers(file); ok {
		if alreadyTranslated(inner) {
			return file, nil
		}
		translated, miss := translateManagedBody(inner, true, skills)
		return prefix + translated + suffix, miss
	}
	if header, body, ok := splitAgyRuleHeader(file); ok {
		if alreadyTranslated(body) {
			return file, nil
		}
		translated, _ := translateBodyOnly(body, skills)
		return header + translated, nil
	}
	return file, nil
}

func alreadyTranslated(body string) bool {
	return strings.HasPrefix(strings.TrimLeft(body, "\r\n"), Notice)
}

func splitStandardMarkers(file string) (prefix, inner, suffix string, ok bool) {
	bIdx := strings.Index(file, markerBeginPrefix)
	if bIdx < 0 {
		return "", "", "", false
	}
	bLineEnd := strings.IndexByte(file[bIdx:], '\n')
	if bLineEnd < 0 {
		return "", "", "", false
	}
	innerStart := bIdx + bLineEnd + 1
	// Keep optional boundary metadata comment right after BEGIN marker untouched.
	if strings.HasPrefix(file[innerStart:], boundaryMetaPrefix) {
		if nl := strings.IndexByte(file[innerStart:], '\n'); nl >= 0 {
			innerStart += nl + 1
		}
	}
	eIdx := strings.Index(file[innerStart:], markerEnd)
	if eIdx < 0 {
		return "", "", "", false
	}
	eIdx += innerStart
	return file[:innerStart], file[innerStart:eIdx], file[eIdx:], true
}

func splitAgyRuleHeader(file string) (header, body string, ok bool) {
	if !strings.HasPrefix(file, "---\n") {
		return "", "", false
	}
	endFM := strings.Index(file[4:], "\n---\n")
	if endFM < 0 {
		return "", "", false
	}
	afterFM := 4 + endFM + len("\n---\n")
	if !strings.HasPrefix(file[afterFM:], agyRuleMarker+"\n") {
		return "", "", false
	}
	hEnd := afterFM + len(agyRuleMarker+"\n")
	return file[:hEnd], file[hEnd:], true
}

type parsedSection struct {
	spec *sectionSpec // nil for leading text before first recognized heading
	text string
}

func translateManagedBody(inner string, requireAll bool, skills []string) (string, []string) {
	secs, seen := parseSections(inner)
	var missing []string
	if requireAll {
		missing = missingMandatory(seen)
	}
	if len(missing) > 0 {
		return fallbackTranslate(inner, skills), missing
	}
	return renderSections(secs, skills), nil
}

// translateBodyOnly translates all recognized sections in body and returns which headings were seen.
func translateBodyOnly(body string, skills []string) (string, map[string]bool) {
	secs, seen := parseSections(body)
	return renderSections(secs, skills), seen
}

func fallbackTranslate(inner string, skills []string) string {
	out := Notice + "\n" + tasktool.Help() + "\n"
	if len(skills) > 0 {
		out += "You also have these skills for your tools (discovered automatically): " + strings.Join(skills, ", ") + ".\n\n"
	}
	return out + replaceAllCommands(inner)
}

func missingMandatory(seen map[string]bool) []string {
	var missing []string
	for _, sp := range sectionSpecs {
		if sp.mandatory && !seen[sp.heading] {
			missing = append(missing, sp.heading)
		}
	}
	return missing
}

func parseSections(body string) ([]parsedSection, map[string]bool) {
	lines := strings.SplitAfter(body, "\n")
	// Drop trailing empty split element when body ends with '\n'.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	seen := map[string]bool{}
	var secs []parsedSection
	var curSpec *sectionSpec
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 || curSpec != nil {
			secs = append(secs, parsedSection{spec: curSpec, text: cur.String()})
			cur.Reset()
		}
	}

	var fence string
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimRight(lines[i], "\r\n")
		if nextFence, toggled := toggleFence(fence, trimmed); toggled {
			fence = nextFence
			cur.WriteString(lines[i])
			continue
		}
		if fence == "" {
			if sp := matchSectionAt(lines, i, seen); sp != nil {
				flush()
				curSpec = sp
				seen[sp.heading] = true
			}
		}
		cur.WriteString(lines[i])
	}
	flush()
	return secs, seen
}

func toggleFence(curFence, line string) (string, bool) {
	t := strings.TrimLeft(line, " \t")
	if curFence == "" {
		if strings.HasPrefix(t, "```") {
			return "```", true
		}
		if strings.HasPrefix(t, "~~~") {
			return "~~~", true
		}
		return "", false
	}
	if strings.HasPrefix(t, curFence) && strings.TrimSpace(strings.TrimLeft(t, curFence[:1])) == "" {
		return "", true
	}
	return curFence, false
}

func matchSectionAt(lines []string, idx int, seen map[string]bool) *sectionSpec {
	h := strings.TrimRight(lines[idx], "\r\n")
	if !strings.HasPrefix(h, "#") {
		return nil
	}
	firstLine := nextNonEmptyLine(lines, idx+1)
	for i := range sectionSpecs {
		sp := &sectionSpecs[i]
		if sp.heading != h {
			continue
		}
		// Free-text owner sections (Agent Identity, Workspace Context) only start before Available Commands
		// and only once, so an owner heading inside them does not re-trigger them.
		if len(sp.first) == 0 {
			if seen[sp.heading] || seen["## Available Commands"] {
				continue
			}
			return sp
		}
		if slices.ContainsFunc(sp.first, func(p string) bool { return strings.HasPrefix(firstLine, p) }) {
			return sp
		}
	}
	return nil
}

func nextNonEmptyLine(lines []string, start int) string {
	for i := start; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t != "" {
			return t
		}
	}
	return ""
}

func renderSections(secs []parsedSection, skills []string) string {
	var b strings.Builder
	for _, s := range secs {
		if s.spec == nil {
			b.WriteString(replaceAllCommands(s.text))
			continue
		}
		switch s.spec.action {
		case actNotice:
			b.WriteString(Notice)
			b.WriteByte('\n')
		case actAvailableCommands:
			b.WriteString(renderAvailableCommands(s.text))
		case actCommentFormatting:
			b.WriteString(commentFormattingText)
		case actAttachments:
			b.WriteString(attachmentsText)
		case actAlwaysUseCLI:
			b.WriteString(alwaysUseCLIText)
		case actRepositories:
			b.WriteString(renderRepositories(s.text))
		case actSkills:
			b.WriteString(renderSkills(s.text, skills))
		case actBackgroundTaskSafety:
			b.WriteString(renderBackgroundTaskSafety(s.text))
		case actShellSafety:
			b.WriteString(renderShellSafety(s.text))
		case actTranslate:
			text := replaceAllCommands(s.text)
			if len(s.spec.first) > 0 { // the words of Multica, not of an owner
				text = optionNames.Replace(text)
				text = dropSkillReferences(text)
			}
			b.WriteString(text)
		}
	}
	return b.String()
}

func renderAvailableCommands(sec string) string {
	var b strings.Builder
	b.WriteString("## Available Commands\n\n")
	b.WriteString(tasktool.Help())
	if statusBlock := extractStatusBlock(sec); statusBlock != "" {
		b.WriteByte('\n')
		b.WriteString(statusBlock)
	}
	b.WriteByte('\n')
	return b.String()
}

// extractStatusBlock keeps Multica's workspace status catalog lines from
// writeIssueStatusCommand, rewritten for gc-task status.
func extractStatusBlock(sec string) string {
	lines := strings.SplitAfter(sec, "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, "- `multica issue status <id> <status>`") {
			continue
		}
		var b strings.Builder
		b.WriteString(strings.Replace(line, "`multica issue status <id> <status>`", "`gc-task status [TASK] STATUS`", 1))
		for j := i + 1; j < len(lines); j++ {
			if !strings.HasPrefix(lines[j], "  - ") {
				break
			}
			b.WriteString(lines[j])
		}
		return b.String()
	}
	return ""
}

func renderRepositories(sec string) string {
	heading, rest, _ := strings.Cut(sec, "\n")
	paras := splitParagraphs(rest)
	var kept []string
	for i, p := range paras {
		if i == 0 && strings.HasPrefix(p, "Available in this workspace") {
			kept = append(kept, reposOpening)
			continue
		}
		if strings.Contains(p, "multica repo checkout") {
			continue
		}
		kept = append(kept, replaceAllCommands(p))
	}
	return heading + "\n\n" + strings.Join(kept, "\n\n") + "\n\n"
}

func renderSkills(sec string, add []string) string {
	heading, rest, _ := strings.Cut(sec, "\n")
	lines := strings.Split(strings.TrimSpace(rest), "\n")
	var kept []string
	skillCount := 0
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "- **multica-platform**") || strings.HasPrefix(t, "- **multica-platform-") {
			continue
		}
		if strings.HasPrefix(t, "For a Multica platform action this brief does not fully cover") {
			continue
		}
		if strings.HasPrefix(t, "- **") {
			skillCount++
		}
		kept = append(kept, replaceAllCommands(line))
	}
	body := strings.TrimSpace(strings.Join(kept, "\n"))
	for _, name := range add {
		line := "- **" + name + "**"
		if strings.Contains(body, line) {
			continue
		}
		if skillCount == 0 {
			body += "\n" // between the text and the list
		}
		body += "\n" + line
		skillCount++
	}
	if skillCount == 0 {
		return ""
	}
	return heading + "\n\n" + body + "\n\n"
}

func renderBackgroundTaskSafety(sec string) string {
	heading, rest, _ := strings.Cut(sec, "\n")
	paras := splitParagraphs(rest)
	var kept []string
	for _, p := range paras {
		if strings.HasPrefix(p, "Never terminate `multica`") {
			continue
		}
		// Remove the multica env start sentence from the persistent service paragraph.
		const envStart = " When the repository declares the service in `.multica/environments.toml`"
		if idx := strings.Index(p, envStart); idx >= 0 {
			p = strings.TrimSpace(p[:idx])
		}
		if p != "" {
			kept = append(kept, replaceAllCommands(p))
		}
	}
	return heading + "\n\n" + strings.Join(kept, "\n\n") + "\n\n"
}

func renderShellSafety(sec string) string {
	heading, rest, _ := strings.Cut(sec, "\n")
	paras := splitParagraphs(rest)
	if len(paras) > 0 && strings.HasPrefix(paras[0], "With `--output json`, `multica`") {
		paras = paras[1:]
	}
	if len(paras) == 0 {
		return ""
	}
	for i := range paras {
		paras[i] = replaceAllCommands(paras[i])
	}
	return heading + "\n\n" + strings.Join(paras, "\n\n") + "\n\n"
}

func splitParagraphs(s string) []string {
	raw := strings.Split(strings.TrimSpace(s), "\n\n")
	var out []string
	for _, p := range raw {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
