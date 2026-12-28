// Package brief translates Multica runtime instructions and turn messages to gc-task.
package brief

import (
	"slices"
	"strings"
)

type flagKind int

const (
	flagBool flagKind = iota
	flagVal
	flagDropBool
	flagDropVal
	flagPosTask // issue run-messages --issue TASK -> positional TASK
	flagThreads // --roots-only (and optional --summary) -> --threads
	flagSummary // --summary paired with --roots-only
)

type flagMap struct {
	target string
	kind   flagKind
}

type posMode int

const (
	posKeep      posMode = iota // keep all positional args
	posDropAll                  // drop all positional args (people)
	posDropFirst                // drop first positional arg (<issue>) when present
	posRunID                    // first positional arg becomes --run <id>
	posCheckout                 // repo checkout: at most 1 positional (<url>)
)

type cmdSpec struct {
	prefix     []string
	target     []string // e.g. ["gc-task", "show"] or ["git", "clone"]
	extraFlags []string
	pos        posMode
	flags      map[string]flagMap
	reject     bool // explicitly unsupported (e.g. issue comment get)
}

var commonDropFlags = map[string]flagMap{
	"--output":             {kind: flagDropVal},
	"--compact":            {kind: flagDropBool},
	"--full-id":            {kind: flagDropBool},
	"--resolve-properties": {kind: flagDropBool},
}

var cmdSpecs = []cmdSpec{
	// 3-word commands first (longest prefix wins).
	{
		prefix: []string{"issue", "comment", "list"},
		target: []string{"gc-task", "comments"},
		flags: map[string]flagMap{
			"--roots-only": {target: "--threads", kind: flagThreads},
			"--summary":    {kind: flagSummary},
			"--thread":     {target: "--thread", kind: flagVal},
			"--tail":       {target: "--tail", kind: flagVal},
			"--recent":     {target: "--recent", kind: flagVal},
			"--since":      {target: "--since", kind: flagVal},
			"--before":     {target: "--before", kind: flagVal},
			"--full":       {target: "--full", kind: flagBool},
		},
	},
	{
		prefix: []string{"issue", "comment", "add"},
		target: []string{"gc-task", "comment"},
		flags: map[string]flagMap{
			"--content-file": {target: "--file", kind: flagVal},
			"--file":         {target: "--file", kind: flagVal},
			"--parent":       {target: "--reply-to", kind: flagVal},
			"--reply-to":     {target: "--reply-to", kind: flagVal},
			"--attachment":   {target: "--attach", kind: flagVal},
			"--attach":       {target: "--attach", kind: flagVal},
			"--steer":        {target: "--steer", kind: flagVal},
			"--steer-active": {target: "--steer-active", kind: flagBool},
		},
	},
	{
		prefix: []string{"issue", "comment", "get"},
		reject: true,
	},
	{
		prefix: []string{"issue", "wakeup", "create"},
		target: []string{"gc-task", "wake", "create"},
		pos:    posDropFirst,
		flags: map[string]flagMap{
			"--instruction-file":    {target: "--instruction-file", kind: flagVal},
			"--after":               {target: "--after", kind: flagVal},
			"--at":                  {target: "--at", kind: flagVal},
			"--every":               {target: "--every", kind: flagVal},
			"--until-pr":            {target: "--until-pr", kind: flagVal},
			"--until-issue":         {target: "--until-task", kind: flagVal},
			"--until-task":          {target: "--until-task", kind: flagVal},
			"--until-children-done": {target: "--until-children-done", kind: flagBool},
			"--parent":              {target: "--reply-to", kind: flagVal},
			"--reply-to":            {target: "--reply-to", kind: flagVal},
			"--expires-in":          {target: "--expires-in", kind: flagVal},
			"--on-timeout":          {target: "--on-timeout", kind: flagVal},
		},
	},
	{
		prefix: []string{"issue", "wakeup", "list"},
		target: []string{"gc-task", "wake", "list"},
		pos:    posDropFirst,
	},
	{
		prefix: []string{"issue", "wakeup", "get"},
		target: []string{"gc-task", "wake", "get"},
		pos:    posDropFirst,
	},
	{
		prefix: []string{"issue", "wakeup", "disable"},
		target: []string{"gc-task", "wake", "off"},
		pos:    posDropFirst,
	},
	{
		prefix: []string{"issue", "wakeup", "checkin"},
		target: []string{"gc-task", "wake", "check"},
		pos:    posDropFirst,
		flags: map[string]flagMap{
			"--note": {target: "--note", kind: flagVal},
		},
	},
	{
		prefix: []string{"issue", "question", "ask"},
		target: []string{"gc-task", "ask"},
		flags: map[string]flagMap{
			"--file":         {target: "--questions", kind: flagVal},
			"--questions":    {target: "--questions", kind: flagVal},
			"--content-file": {target: "--file", kind: flagVal},
			"--parent":       {target: "--reply-to", kind: flagVal},
			"--reply-to":     {target: "--reply-to", kind: flagVal},
		},
	},
	{
		prefix: []string{"squad", "member", "list"},
		target: []string{"gc-task", "people"},
		pos:    posDropAll,
	},
	{
		prefix: []string{"workspace", "member", "list"},
		target: []string{"gc-task", "people"},
		pos:    posDropAll,
	},
	// 2-word commands.
	{
		prefix: []string{"issue", "get"},
		target: []string{"gc-task", "show"},
		flags: map[string]flagMap{
			"--fields": {target: "--fields", kind: flagVal},
		},
	},
	{
		prefix:     []string{"issue", "children"},
		target:     []string{"gc-task", "show"},
		extraFlags: []string{"--children"},
	},
	{
		prefix: []string{"issue", "status"},
		target: []string{"gc-task", "status"},
		flags: map[string]flagMap{
			"--duplicate-of": {target: "--duplicate-of", kind: flagVal},
			"--no-start":     {target: "--no-start", kind: flagBool},
		},
	},
	{
		prefix: []string{"issue", "runs"},
		target: []string{"gc-task", "history"},
		flags: map[string]flagMap{
			"--active": {target: "--active", kind: flagBool},
		},
	},
	{
		prefix: []string{"issue", "run-messages"},
		target: []string{"gc-task", "history"},
		pos:    posRunID,
		flags: map[string]flagMap{
			"--since": {target: "--since", kind: flagVal},
			"--issue": {kind: flagPosTask},
		},
	},
	{
		prefix:     []string{"issue", "timeline"},
		target:     []string{"gc-task", "history"},
		extraFlags: []string{"--events"},
	},
	{
		prefix: []string{"issue", "search"},
		target: []string{"gc-task", "find"},
		flags: map[string]flagMap{
			"--status":         {target: "--status", kind: flagVal},
			"--project":        {target: "--project", kind: flagVal},
			"--include-closed": {target: "--closed", kind: flagBool},
			"--closed":         {target: "--closed", kind: flagBool},
			"--limit":          {target: "--limit", kind: flagVal},
		},
	},
	{
		prefix: []string{"issue", "list"},
		target: []string{"gc-task", "find"},
		flags: map[string]flagMap{
			"--status":         {target: "--status", kind: flagVal},
			"--project":        {target: "--project", kind: flagVal},
			"--include-closed": {target: "--closed", kind: flagBool},
			"--closed":         {target: "--closed", kind: flagBool},
			"--limit":          {target: "--limit", kind: flagVal},
			// runtime_config_sections.go:918 emits --fields on issue list; gc-task find always returns fixed JSON fields.
			"--fields": {kind: flagDropVal},
		},
	},
	{
		prefix: []string{"issue", "create"},
		target: []string{"gc-task", "create"},
		flags: map[string]flagMap{
			"--title":            {target: "--title", kind: flagVal},
			"--description-file": {target: "--file", kind: flagVal},
			"--file":             {target: "--file", kind: flagVal},
			"--status":           {target: "--status", kind: flagVal},
			"--priority":         {target: "--priority", kind: flagVal},
			"--assignee":         {target: "--assignee", kind: flagVal},
			"--assignee-id":      {target: "--assignee-id", kind: flagVal},
			"--parent":           {target: "--parent", kind: flagVal},
			"--stage":            {target: "--stage", kind: flagVal},
			"--project":          {target: "--project", kind: flagVal},
			"--blocked-by":       {target: "--blocked-by", kind: flagVal},
			"--attachment":       {target: "--attach", kind: flagVal},
			"--attach":           {target: "--attach", kind: flagVal},
			"--no-start":         {target: "--no-start", kind: flagBool},
		},
	},
	{
		prefix: []string{"squad", "activity"},
		target: []string{"gc-task", "outcome"},
		pos:    posDropFirst,
		flags: map[string]flagMap{
			"--reason": {target: "--reason", kind: flagVal},
		},
	},
	{
		prefix: []string{"attachment", "download"},
		target: []string{"gc-task", "file"},
		flags: map[string]flagMap{
			"--output-dir": {target: "--to", kind: flagVal},
			"-o":           {target: "--to", kind: flagVal},
			"--to":         {target: "--to", kind: flagVal},
		},
	},
	{
		prefix: []string{"attachment", "upload"},
		target: []string{"gc-task", "attach"},
	},
	{
		prefix:     []string{"project", "list"},
		target:     []string{"gc-task", "find"},
		extraFlags: []string{"--projects"},
		pos:        posDropAll,
	},
	{
		prefix: []string{"agent", "list"},
		target: []string{"gc-task", "people"},
		pos:    posDropAll,
	},
	{
		prefix: []string{"squad", "list"},
		target: []string{"gc-task", "people"},
		pos:    posDropAll,
	},
	{
		prefix: []string{"workspace", "members"},
		target: []string{"gc-task", "people"},
		pos:    posDropAll,
	},
	{
		prefix: []string{"doc", "list"},
		target: []string{"gc-task", "doc", "find"},
	},
	{
		prefix: []string{"doc", "search"},
		target: []string{"gc-task", "doc", "find"},
		flags: map[string]flagMap{
			"--limit": {target: "--limit", kind: flagVal},
		},
	},
	{
		prefix: []string{"doc", "get"},
		target: []string{"gc-task", "doc", "get"},
	},
	{
		prefix: []string{"doc", "create"},
		target: []string{"gc-task", "doc", "create"},
		flags: map[string]flagMap{
			"--title":        {target: "--title", kind: flagVal},
			"--content-file": {target: "--file", kind: flagVal},
			"--folder":       {target: "--folder", kind: flagVal},
			"--message":      {target: "--note", kind: flagVal},
		},
	},
	{
		prefix: []string{"doc", "edit"},
		target: []string{"gc-task", "doc", "edit"},
		flags: map[string]flagMap{
			"--old":      {target: "--old", kind: flagVal},
			"--old-file": {target: "--old-file", kind: flagVal},
			"--new":      {target: "--new", kind: flagVal},
			"--new-file": {target: "--new-file", kind: flagVal},
			"--message":  {target: "--note", kind: flagVal},
		},
	},
	{
		// runtime_config_sections.go:845,920,948 tell agents to fetch code with `multica repo checkout <url>`.
		prefix: []string{"repo", "checkout"},
		target: []string{"git", "clone"},
		pos:    posCheckout,
	},
}

// allowedLeftoverPrefixes are commands outside gc-task v1 that intentionally stay.
var allowedLeftoverPrefixes = [][]string{
	{"chat"},
	{"workspace", "get"},
	{"project", "checkin-silent"},
	{"project", "edit-description"},
	{"app"},
	{"daemon", "ensure-lark-cli"},
	{"autopilot"},
}

// Command gives the gc-task command for one command line that starts with multica or
// "$MULTICA_CLI_PATH". ok is false for a command that has no gc-task command.
func Command(line string) (out string, ok bool) {
	rest, ok := stripCommandPrefix(strings.TrimSpace(line))
	if !ok {
		return "", false
	}
	tokens, ok := tokenize(rest)
	if !ok || len(tokens) == 0 {
		return "", false
	}
	sp, matched := matchSpec(tokens)
	if !matched || sp.reject {
		return "", false
	}
	args := tokens[len(sp.prefix):]
	var pos []string
	var flags []string
	var posTask string
	sawRootsOnly := false
	sawSummary := false

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if !strings.HasPrefix(tok, "-") || tok == "-" {
			pos = append(pos, tok)
			continue
		}
		name, eqVal, hasEq := strings.Cut(tok, "=")
		if name == "--help" && !hasEq {
			flags = append(flags, "--help")
			continue
		}
		fm, found := sp.flags[name]
		if !found {
			fm, found = commonDropFlags[name]
		}
		if !found {
			return "", false
		}
		switch fm.kind {
		case flagDropBool:
			continue
		case flagDropVal:
			if !hasEq {
				if i+1 >= len(args) {
					return "", false
				}
				i++
			}
		case flagBool:
			if hasEq {
				flags = append(flags, fm.target+"="+eqVal)
			} else {
				flags = append(flags, fm.target)
			}
		case flagThreads:
			if !sawRootsOnly {
				flags = append(flags, fm.target)
				sawRootsOnly = true
			}
		case flagSummary:
			sawSummary = true
		case flagVal:
			val := eqVal
			if !hasEq {
				if i+1 >= len(args) {
					return "", false
				}
				i++
				val = args[i]
			}
			flags = append(flags, fm.target, val)
		case flagPosTask:
			val := eqVal
			if !hasEq {
				if i+1 >= len(args) {
					return "", false
				}
				i++
				val = args[i]
			}
			posTask = val
		}
	}
	if sawSummary && !sawRootsOnly {
		return "", false
	}

	parts := slices.Clone(sp.target)
	switch sp.pos {
	case posKeep:
		parts = append(parts, pos...)
	case posDropAll:
	case posDropFirst:
		if len(pos) > 1 {
			parts = append(parts, pos[1:]...)
		}
	case posRunID:
		if posTask != "" {
			parts = append(parts, posTask)
		}
		if len(pos) > 1 {
			return "", false
		}
		if len(pos) == 1 {
			parts = append(parts, "--run", pos[0])
		}
	case posCheckout:
		if len(pos) > 1 || len(flags) > 0 {
			return "", false
		}
		parts = append(parts, pos...)
	}
	parts = append(parts, sp.extraFlags...)
	parts = append(parts, flags...)
	return strings.Join(parts, " "), true
}

const (
	// prompt.go: repository work sentence in per-turn messages.
	repoCheckoutPromptOld = "For repository work, use the listed checkout command directly with --ref for a requested revision."
	repoCheckoutPromptNew = "For repository work, get the listed repository with `git clone`, and check out the revision that the task names."
)

// optionNames replaces the options of multica that stand alone in a sentence of Multica.
// The commands next to them have the names of gc-task, so an agent would not find
// "your `--parent` value".
var optionNames = strings.NewReplacer(
	"`--parent`", "`--reply-to`",
	"do NOT reuse --parent values", "do NOT reuse --reply-to values",
	"`--content-file`", "`--file`",
	"`--attachment <path>`", "`--attach PATH`",
	"`--roots-only --summary --compact`", "`--threads`",
	"`--roots-only --summary`", "`--threads`",
	// runtime_config_sections.go:1372: the documents of the workspace.
	"`gc-task doc create` or `multica doc folder create`", "`gc-task doc create`",
	"(`doc get` / `doc edit` / `doc update`)", "(`gc-task doc get` / `gc-task doc edit`)",
	"`multica doc`", "`gc-task doc`",
)

// Message replaces each known command in a message of Multica. The words of a person (a
// line that starts with ">") and a code block (the record of the issue as JSON) stay.
func Message(text string) string {
	var b strings.Builder
	lines := slices.Collect(strings.Lines(text))
	code := codeLines(lines)
	for i, line := range lines {
		if !code[i] && !strings.HasPrefix(line, ">") {
			line = strings.ReplaceAll(line, repoCheckoutPromptOld, repoCheckoutPromptNew)
			line = optionNames.Replace(replaceAllCommands(line))
		}
		b.WriteString(line)
	}
	return b.String()
}

// codeLines tells which lines are in a code block. Multica puts ">" only before the first
// line of a comment, so a block can start after it. A block with no end is no block: it
// would hide the commands of Multica that come after the comment.
func codeLines(lines []string) []bool {
	code := make([]bool, len(lines))
	start, marks := -1, 0
	for i, line := range lines {
		s := strings.TrimRight(strings.TrimLeft(line, " >"), " \t\r\n")
		info := strings.TrimLeft(s, "`")
		n := len(s) - len(info)
		switch {
		case n < 3 || strings.Contains(info, "`") || start >= 0 && n < marks:
		case start < 0 || info != "": // the end of a block has no more text
			start, marks = i, n
		default:
			for j := start; j <= i; j++ {
				code[j] = true
			}
			start = -1
		}
	}
	return code
}

// Leftover gives each multica command in a translated text that is not in the list of
// commands that stay. It does not look at the words of a person (see Message). The upgrade
// check fails when there is one.
func Leftover(text string) []string {
	var out []string
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, ">") {
			continue
		}
		for _, sp := range findCommands(line) {
			if cmd := line[sp.start:sp.end]; !isAllowedLeftover(cmd) {
				out = append(out, cmd)
			}
		}
	}
	return out
}

func isAllowedLeftover(cmd string) bool {
	rest, ok := stripCommandPrefix(strings.TrimSpace(cmd))
	if !ok {
		return false
	}
	tokens, ok := tokenize(rest)
	if !ok || len(tokens) == 0 {
		return false
	}
	for _, p := range allowedLeftoverPrefixes {
		if hasTokenPrefix(tokens, p) {
			return true
		}
	}
	return false
}

func replaceAllCommands(text string) string {
	return replaceCommands(text, Command)
}

func replaceCommands(text string, fn func(span string) (string, bool)) string {
	spans := findCommands(text)
	if len(spans) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	changed := false
	for _, sp := range spans {
		repl, ok := fn(text[sp.start:sp.end])
		if !ok {
			continue
		}
		b.WriteString(text[last:sp.start])
		b.WriteString(repl)
		last = sp.end
		changed = true
	}
	if !changed {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

type cmdSpan struct {
	start, end int
}

var cmdPrefixes = []string{
	`"$MULTICA_CLI_PATH" `,
	`'$MULTICA_CLI_PATH' `,
	`"${MULTICA_CLI_PATH}" `,
	`'${MULTICA_CLI_PATH}' `,
	`$MULTICA_CLI_PATH `,
	`${MULTICA_CLI_PATH} `,
	`multica `,
}

func stripCommandPrefix(s string) (string, bool) {
	for _, p := range cmdPrefixes {
		if strings.HasPrefix(s, p) {
			return strings.TrimSpace(s[len(p):]), true
		}
	}
	return "", false
}

func isBoundaryBefore(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return false
	case b == '_' || b == '.' || b == '/' || b == '-':
		return false
	}
	return true
}

// findCommands locates every multica / $MULTICA_CLI_PATH command span in text.
func findCommands(text string) []cmdSpan {
	var spans []cmdSpan
	for i := 0; i < len(text); {
		if i > 0 && !isBoundaryBefore(text[i-1]) {
			i++
			continue
		}
		plen := 0
		for _, p := range cmdPrefixes {
			if strings.HasPrefix(text[i:], p) {
				plen = len(p)
				break
			}
		}
		if plen == 0 {
			i++
			continue
		}
		end := scanCommandEnd(text, i+plen)
		for end > i+plen && (text[end-1] == ' ' || text[end-1] == '\t') {
			end--
		}
		if end > i+plen {
			spans = append(spans, cmdSpan{start: i, end: end})
		}
		i = end
	}
	return spans
}

func scanCommandEnd(s string, start int) int {
	var quote byte
	for i := start; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && quote == '"' && i+1 < len(s) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '`', '\n', '\r', ';', '|', ')':
			return i
		case '&':
			if i+1 < len(s) && s[i+1] == '&' {
				return i
			}
		case ',', '.':
			// Stop before sentence punctuation attached to a word, without breaking `-o . `.
			if i > start && s[i-1] != ' ' && s[i-1] != '\t' &&
				(i+1 == len(s) || s[i+1] == ' ' || s[i+1] == '\t' || s[i+1] == '\n' || s[i+1] == '\r') {
				return i
			}
		case ' ':
			if strings.HasPrefix(s[i:], " —") {
				return i
			}
		}
	}
	return len(s)
}

func tokenize(s string) ([]string, bool) {
	var tokens []string
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= len(s) {
			break
		}
		start := i
		var quote byte
		for i < len(s) {
			c := s[i]
			if quote != 0 {
				if c == '\\' && quote == '"' && i+1 < len(s) {
					i += 2
					continue
				}
				if c == quote {
					quote = 0
				}
				i++
				continue
			}
			if c == ' ' || c == '\t' {
				break
			}
			if c == '"' || c == '\'' {
				quote = c
			}
			i++
		}
		if quote != 0 {
			return nil, false
		}
		tokens = append(tokens, s[start:i])
	}
	return tokens, true
}

func matchSpec(tokens []string) (cmdSpec, bool) {
	for _, sp := range cmdSpecs {
		if hasTokenPrefix(tokens, sp.prefix) {
			return sp, true
		}
	}
	return cmdSpec{}, false
}

func hasTokenPrefix(tokens, prefix []string) bool {
	if len(tokens) < len(prefix) {
		return false
	}
	for i, w := range prefix {
		if tokens[i] != w {
			return false
		}
	}
	return true
}
