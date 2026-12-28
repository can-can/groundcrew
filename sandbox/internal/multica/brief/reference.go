package brief

import (
	"regexp"
	"strings"
)

// platformSkill is the skill of the daemon with the rules of its platform. It is not in
// a sandbox. An agent that reads its name looks for the files in vain.
const platformSkill = "multica-platform"

var (
	// The page about mentions tells how to see who gets a comment. gc-task tells it itself.
	mentionsReference = regexp.MustCompile("\\(`references/mentions\\.md` in the `[^`]+` skill says how to tell\\)")
	listMark          = regexp.MustCompile(`^\s*(?:(?:[-*]|\d+\.)(?:\s+|$))?`)
)

const mentionsResult = "(see `mentions` in the result of `gc-task comment`)"

// dropSkillReferences removes each sentence that sends the agent to the platform skill, or
// only the words in brackets when the name is in brackets.
func dropSkillReferences(text string) string {
	if !strings.Contains(text, platformSkill) {
		return text
	}
	var b strings.Builder
	for line := range strings.Lines(mentionsReference.ReplaceAllLiteralString(text, mentionsResult)) {
		body := strings.TrimRight(line, "\r\n")
		end := line[len(body):]
		had := false
		for i := strings.Index(body, platformSkill); i >= 0; i = strings.Index(body, platformSkill) {
			had = true
			from, to := referenceSpan(body, i)
			body = strings.TrimRight(body[:from]+body[to:], " ")
		}
		if had && strings.TrimSpace(body[len(listMark.FindString(body)):]) == "" {
			continue
		}
		b.WriteString(body + end)
	}
	return b.String()
}

// referenceSpan gives the part of the line to remove for the name at i.
func referenceSpan(line string, i int) (from, to int) {
	start := len(listMark.FindString(line))
	for j := i; j > start+1; j-- {
		if line[j-1] == ' ' && endsSentence(line[:j-1]) {
			start = j
			break
		}
	}
	stop := len(line)
	for j := i; j < len(line); j++ {
		if line[j] == ' ' && endsSentence(line[:j]) {
			stop = j + 1
			break
		}
	}
	if open := openBracket(line[start:i]); open >= 0 {
		if n := strings.IndexByte(line[i:stop], ')'); n >= 0 {
			return len(strings.TrimRight(line[:start+open], " ")), i + n + 1
		}
	}
	return start, stop
}

// endsSentence tells if s ends with the mark of a sentence, with or without bold marks.
func endsSentence(s string) bool {
	s = strings.TrimRight(s, "*")
	return s != "" && strings.ContainsRune(".!?", rune(s[len(s)-1]))
}

// openBracket gives the place of the last bracket that is still open at the end of s, or -1.
func openBracket(s string) int {
	closed := 0
	for i := len(s) - 1; i >= 0; i-- {
		switch s[i] {
		case ')':
			closed++
		case '(':
			if closed == 0 {
				return i
			}
			closed--
		}
	}
	return -1
}

// SkillReferences gives the lines of a translated text that still name the platform skill.
// Notice names it to say that it is not there.
func SkillReferences(text string) []string {
	var out []string
	for line := range strings.Lines(strings.ReplaceAll(text, Notice, "")) {
		if strings.Contains(line, platformSkill) && !strings.HasPrefix(line, ">") {
			out = append(out, strings.TrimSpace(line))
		}
	}
	return out
}
