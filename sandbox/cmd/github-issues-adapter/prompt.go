package main

import (
	"fmt"
	"strings"
)

// promptMax is less than the limit of the broker (20000 characters), for the head.
const promptMax = 18_000

// promptOf is the text of a run. The head comes each time: the program can be a new
// one that does not know the issue.
func promptOf(r repo, t task, text string) string {
	return fmt.Sprintf(`You work on the GitHub issue #%[1]d of %[2]s: %[3]s
%[4]s

- The repository is in this folder. If you do not know the issue, read it first: gh issue view %[1]d --comments
- When you change code, push a branch, open a pull request with gh, and write its address in your answer.
- Your last answer becomes a comment on the issue by itself. So do not write a comment there, and do not close the issue. If you must write one, put the line %[5]s in it.
- When you need an answer from a person, ask in your last answer. The reply comes to you.

%[6]s`, t.Number, r.Name, t.Title, t.URL, marker, strings.TrimSpace(text))
}

// issueText is the issue with the comments of the people who can write to the repository.
func issueText(i issue, comments []comment) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s wrote the issue:\n\n%s\n", i.User.Login, cut(i.Body, promptMax/2))
	var said []string
	for _, c := range comments {
		if c.forAgent() {
			said = append(said, fmt.Sprintf("%s wrote:\n\n%s\n", c.User.Login, c.Body))
		}
	}
	if len(said) > 0 {
		b.WriteString("\n" + end(strings.Join(said, "\n"), promptMax/2-200))
	}
	return b.String()
}

func joined(ms []message) string {
	var texts []string
	for _, m := range ms {
		texts = append(texts, m.Text)
	}
	return end(strings.Join(texts, "\n\n"), promptMax)
}

// cut gives the start of s, and end its end, with limit characters at most.
func cut(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit]) + " (there is more)"
	}
	return s
}

func end(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return "(there is more before this)\n" + string(r[len(r)-limit:])
	}
	return s
}
