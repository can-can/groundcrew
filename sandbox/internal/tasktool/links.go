package tasktool

import (
	"net/url"
	"strings"
)

// ReplaceLinks gives the target of each inline link and picture of a Markdown text to f,
// and puts the result of f in its place. Text in code has no links: an agent
// writes a path as code when it talks about the path.
func ReplaceLinks(text string, f func(target string) string) string {
	var out strings.Builder
	fence := ""
	for line := range strings.Lines(text) {
		trimmed := strings.TrimLeft(line, " ")
		mark := fenceMark(trimmed)
		switch {
		case fence == "" && mark != "" && len(line)-len(trimmed) < 4:
			fence = mark
			out.WriteString(line)
		case fence != "":
			if strings.HasPrefix(mark, fence) && strings.Trim(trimmed, mark[:1]+" \t\r\n") == "" {
				fence = ""
			}
			out.WriteString(line)
		default:
			replaceLineLinks(&out, line, f)
		}
	}
	return out.String()
}

// fenceMark gives the three or more ` or ~ at the start of a line of a code block.
func fenceMark(line string) string {
	for _, c := range []string{"`", "~"} {
		if n := len(line) - len(strings.TrimLeft(line, c)); n >= 3 {
			return line[:n]
		}
	}
	return ""
}

func replaceLineLinks(out *strings.Builder, line string, f func(string) string) {
	for i := 0; i < len(line); {
		rest := line[i:]
		switch {
		case rest[0] == '\\' && len(rest) > 1:
			out.WriteString(rest[:2])
			i += 2
		case rest[0] == '`':
			n := len(rest) - len(strings.TrimLeft(rest, "`"))
			end := n
			if at := codeEnd(rest[n:], n); at >= 0 {
				end = n + at
			}
			out.WriteString(rest[:end])
			i += end
		case strings.HasPrefix(rest, "]("):
			start, end := linkTarget(rest)
			out.WriteString(rest[:start])
			out.WriteString(f(rest[start:end]))
			i += end
		default:
			out.WriteByte(rest[0])
			i++
		}
	}
}

// codeEnd gives the place after the next run of exactly n backticks, -1 when there is none.
func codeEnd(s string, n int) int {
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		run := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
		i += run
		if run == n {
			return i
		}
	}
	return -1
}

// linkTarget gives the place of the target in s, which starts with "](".
func linkTarget(s string) (start, end int) {
	start = 2
	for start < len(s) && s[start] == ' ' {
		start++
	}
	if start < len(s) && s[start] == '<' {
		if n := strings.IndexAny(s[start+1:], ">\n"); n >= 0 && s[start+1+n] == '>' {
			return start + 1, start + 1 + n
		}
	}
	depth := 0
	for end = start; end < len(s); end++ {
		switch s[end] {
		case '\\':
			end++
		case '(':
			depth++
		case ')':
			if depth--; depth < 0 {
				return start, end
			}
		case ' ', '\t', '\r', '\n':
			return start, end
		}
	}
	return start, len(s)
}

// LocalPath gives the path of a link target that can be a file: no address of a web page,
// no link to a person (mention://...) and no place in the text (#...).
func LocalPath(target string) (path string, ok bool) {
	target = strings.TrimPrefix(target, "file://")
	if target == "" || target[0] == '#' || strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:") {
		return "", false
	}
	if p, err := url.PathUnescape(target); err == nil {
		target = p
	}
	return target, true
}
