// Package tasktool defines the operations, options and help text of gc-task.
package tasktool

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Op is an operation on a task.
type Op string

const (
	Show     Op = "show"
	Comments Op = "comments"
	Comment  Op = "comment"
	Outcome  Op = "outcome"
	History  Op = "history"
	Status   Op = "status"
	Wake     Op = "wake"
	File     Op = "file"
	Attach   Op = "attach"
	Find     Op = "find"
	Ask      Op = "ask"
	People   Op = "people"
	Create   Op = "create"
	Doc      Op = "doc"
)

// Argument keys in Request.Args and the JSON args payload sent to adapters.
const (
	ArgFields            = "fields"
	ArgChildren          = "children"
	ArgThreads           = "threads"
	ArgThread            = "thread"
	ArgTail              = "tail"
	ArgRecent            = "recent"
	ArgSince             = "since"
	ArgBefore            = "before"
	ArgFull              = "full"
	ArgText              = "text"
	ArgReplyTo           = "reply_to"
	ArgSteer             = "steer"
	ArgSteerActive       = "steer_active"
	ArgOutcome           = "outcome"
	ArgReason            = "reason"
	ArgActive            = "active"
	ArgEvents            = "events"
	ArgRun               = "run"
	ArgStatus            = "status"
	ArgDuplicateOf       = "duplicate_of"
	ArgNoStart           = "no_start"
	ArgAction            = "action"
	ArgID                = "id"
	ArgNote              = "note"
	ArgInstruction       = "instruction"
	ArgAfter             = "after"
	ArgAt                = "at"
	ArgEvery             = "every"
	ArgUntilPR           = "until_pr"
	ArgUntilTask         = "until_task"
	ArgUntilChildrenDone = "until_children_done"
	ArgExpiresIn         = "expires_in"
	ArgOnTimeout         = "on_timeout"
	ArgQuery             = "query"
	ArgProject           = "project"
	ArgClosed            = "closed"
	ArgLimit             = "limit"
	ArgProjects          = "projects"
	ArgQuestions         = "questions"
	ArgTitle             = "title"
	ArgPriority          = "priority"
	ArgAssignee          = "assignee"
	ArgAssigneeID        = "assignee_id"
	ArgParent            = "parent"
	ArgStage             = "stage"
	ArgBlockedBy         = "blocked_by"
	ArgFolder            = "folder"
	ArgOld               = "old"
	ArgNew               = "new"
)

// Limits for the attachments of one command. gc-task checks them before it sends a file,
// and the broker checks them again. 20 is enough for the pictures and videos of a large
// report, and the files still go to the task platform in the time of one command.
const (
	MaxFiles      = 20
	MaxFileBytes  = 50 << 20
	MaxTotalBytes = 100 << 20
)

// LimitText gives the limits for a help text or an error.
func LimitText() string {
	return fmt.Sprintf("at most %d attachments, %d MB each and %d MB together", MaxFiles, MaxFileBytes>>20, MaxTotalBytes>>20)
}

// Request is one operation. Task is "" for the task of the run.
type Request struct {
	Op    Op
	Task  string
	Args  map[string]any // names of the options with "_" for "-"; string, bool, float64 or []string
	Files []string       // paths of the files that go with it: --file, --attach, --questions, --instruction-file, --old-file, --new-file
	To    string         // file: the folder for the result
}

const contentError = "Write the text to a file in your work folder and use --file PATH: the shell changes long texts."

type optKind int

const (
	optString optKind = iota
	optBool
	optIgnoreBool
	optInt
	optStrings
)

type optSpec struct {
	kind optKind
	file bool // path goes into Request.Files
	to   bool // value goes into Request.To
	min  int  // for optInt
}

type opSpec struct {
	opts    map[string]optSpec
	aliases map[string]string
	summary string
	detail  string
}

var opOrder = []Op{Show, Comments, Comment, Outcome, History, Status, Wake, File, Attach, Find, Ask, People, Create, Doc}

const pictureHelp = "\nTo show a picture in the text, attach it and link it in the file: --attach a.png, and ![name](./a.png) in the text. The link gets the address of the attached file."

var (
	commentLimit = "\nOne comment can have " + LimitText() + ". The text of --file does not count. Send more files in a second comment."
	createLimit  = "\nOne task can have " + LimitText() + ". The text of --file does not count. Add more files with gc-task comment."
	attachLimit  = "\nOne command can have " + LimitText() + ". For more files, run it again."
)

var specs = map[Op]opSpec{
	Show: {
		opts: map[string]optSpec{
			"fields":   {kind: optString},
			"children": {kind: optBool},
		},
		summary: "- `gc-task show [TASK] [--fields LIST] [--children]` — read the task title, description, status and sub-tasks.",
		detail:  "Usage: gc-task show [TASK] [--fields LIST] [--children]\nRead the task title, description and status, with --children also the sub-tasks. With no TASK it reads the task of this run.",
	},
	Comments: {
		opts: map[string]optSpec{
			"threads": {kind: optBool},
			"summary": {kind: optIgnoreBool},
			"thread":  {kind: optString},
			"tail":    {kind: optInt, min: 0},
			"recent":  {kind: optInt, min: 1},
			"since":   {kind: optString},
			"before":  {kind: optString},
			"full":    {kind: optBool},
		},
		aliases: map[string]string{"roots-only": "threads"},
		summary: "- `gc-task comments [TASK] [--threads | --thread ID [--tail N]] [--recent N] [--since TIME] [--before CURSOR] [--full]` — read comments. Scan with `--threads`, then open one thread with `--thread ID --tail N`.",
		detail:  "Usage: gc-task comments [TASK] [--threads | --thread ID [--tail N]] [--recent N] [--since TIME] [--before CURSOR] [--full]\nRead comments as JSON. Scan with --threads, then expand one thread with --thread ID --tail N.",
	},
	Comment: {
		opts: map[string]optSpec{
			"file":         {kind: optString, file: true},
			"reply-to":     {kind: optString},
			"attach":       {kind: optStrings, file: true},
			"steer":        {kind: optStrings},
			"steer-active": {kind: optBool},
		},
		aliases: map[string]string{"parent": "reply-to", "content-file": "file", "attachment": "attach"},
		summary: "- `gc-task comment [TASK] --file PATH [--reply-to ID] [--attach PATH]... [--steer RUN]... [--steer-active]` — post a comment from a file in your work folder. Repeat `--attach` for more files.",
		detail:  "Usage: gc-task comment [TASK] --file PATH [--reply-to ID] [--attach PATH]... [--steer RUN]... [--steer-active]\nWrite the comment body to a UTF-8 file in your work folder and pass --file PATH. Pass --reply-to ID to reply in a thread. Repeat --attach for files, --steer for active runs, or --steer-active for all active runs you can steer." + commentLimit + pictureHelp,
	},
	Outcome: {
		opts: map[string]optSpec{
			"reason": {kind: optString},
		},
		summary: "- `gc-task outcome action|no_action|failed --reason TEXT` — record the squad leader decision for this run.",
		detail:  "Usage: gc-task outcome [TASK] action|no_action|failed --reason TEXT\nRecord the squad leader decision for this run before you exit.",
	},
	History: {
		opts: map[string]optSpec{
			"active": {kind: optBool},
			"events": {kind: optBool},
			"run":    {kind: optString},
			"since":  {kind: optInt, min: 0},
		},
		summary: "- `gc-task history [TASK] [--active] [--events] [--run ID [--since N]]` — read runs, active runs, events, or the steps of one run.",
		detail:  "Usage: gc-task history [TASK] [--active] [--events] [--run ID [--since N]]\nList runs of a task (--active for live runs, --events for the timeline, --run ID [--since N] for one run's steps).",
	},
	Status: {
		opts: map[string]optSpec{
			"duplicate-of": {kind: optString},
			"no-start":     {kind: optBool},
		},
		summary: "- `gc-task status [TASK] STATUS [--duplicate-of TASK] [--no-start]` — change task status, or mark a duplicate with `cancelled --duplicate-of TASK`.",
		detail:  "Usage: gc-task status [TASK] STATUS [--duplicate-of TASK] [--no-start]\nSet the status of the task. Use --duplicate-of TASK with cancelled for duplicates, and --no-start to skip starting a run.",
	},
	Wake: {
		summary: "- `gc-task wake list | get ID | off ID | check ID --note TEXT | create --instruction-file PATH (--after DUR | --at TIME | --every DUR | --until-pr checks|merged|conflicts | --until-task TASK | --until-children-done) [--reply-to ID] [--expires-in DUR] [--on-timeout end|wake]` — manage wake-ups.",
		detail:  "Usage:\n  gc-task wake list\n  gc-task wake get ID\n  gc-task wake off ID\n  gc-task wake check ID --note TEXT\n  gc-task wake create --instruction-file PATH (--after DURATION | --at TIME | --every DURATION | --until-pr checks|merged|conflicts | --until-task TASK | --until-children-done) [--reply-to ID] [--expires-in DURATION] [--on-timeout end|wake]",
	},
	File: {
		opts: map[string]optSpec{
			"to": {kind: optString, to: true},
		},
		aliases: map[string]string{"output-dir": "to"},
		summary: "- `gc-task file ID [--to FOLDER]` — download an attachment to FOLDER (default `.`).",
		detail:  "Usage: gc-task file ID [--to FOLDER]\nDownload an attachment by ID into FOLDER (default .). It never overwrites an existing file.",
	},
	Attach: {
		summary: "- `gc-task attach PATH...` — attach one or more files from your work folder to your chat reply (chat only).",
		detail:  "Usage: gc-task attach PATH...\nAttach one or more files in your work folder to your reply in a chat. For a task, use gc-task comment --attach PATH." + attachLimit,
	},
	Find: {
		opts: map[string]optSpec{
			"status":   {kind: optString},
			"project":  {kind: optString},
			"closed":   {kind: optBool},
			"limit":    {kind: optInt, min: 1},
			"projects": {kind: optBool},
		},
		aliases: map[string]string{"include-closed": "closed"},
		summary: "- `gc-task find [WORDS] [--status LIST] [--project ID] [--closed] [--limit N]` or `gc-task find --projects` — search tasks or list projects.",
		detail:  "Usage: gc-task find [WORDS] [--status LIST] [--project ID] [--closed] [--limit N] | gc-task find --projects\nList or search tasks in this workspace as JSON, or list projects with --projects alone.",
	},
	Ask: {
		opts: map[string]optSpec{
			"questions": {kind: optString, file: true},
			"file":      {kind: optString, file: true},
			"reply-to":  {kind: optString},
		},
		aliases: map[string]string{"parent": "reply-to", "content-file": "file"},
		summary: "- `gc-task ask [TASK] --questions PATH --file PATH [--reply-to ID]` — post a decision question from a JSON file and a body file.",
		detail: "Usage: gc-task ask [TASK] --questions PATH --file PATH [--reply-to ID]\n" +
			"Ask a person for a decision with choices in --questions PATH (JSON) and text in --file PATH.\n" +
			"The answer arrives as a reply and starts the next run.\n\n" +
			"Questions JSON (1 to 4 questions; type is single or multiple; 2 to 6 options each):\n" +
			"{\n" +
			"  \"questions\": [\n" +
			"    {\n" +
			"      \"id\": \"target\",\n" +
			"      \"type\": \"single\",\n" +
			"      \"title\": \"Which branch should get the fix?\",\n" +
			"      \"options\": [\n" +
			"        {\"id\": \"main\", \"label\": \"main\", \"description\": \"Ship in the next release\", \"recommended\": true},\n" +
			"        {\"id\": \"hotfix\", \"label\": \"hotfix\", \"description\": \"Release now\", \"recommended\": false}\n" +
			"      ]\n" +
			"    }\n" +
			"  ]\n" +
			"}",
	},
	People: {
		summary: "- `gc-task people` — list agents, squads and members, with their mention links.",
		detail:  "Usage: gc-task people\nList agents, squads and members in this workspace, with the exact mention link for each.",
	},
	Create: {
		opts: map[string]optSpec{
			"title":       {kind: optString},
			"file":        {kind: optString, file: true},
			"status":      {kind: optString},
			"priority":    {kind: optString},
			"assignee":    {kind: optString},
			"assignee-id": {kind: optString},
			"parent":      {kind: optString},
			"stage":       {kind: optInt, min: 1},
			"project":     {kind: optString},
			"blocked-by":  {kind: optStrings},
			"attach":      {kind: optStrings, file: true},
			"no-start":    {kind: optBool},
		},
		aliases: map[string]string{"description-file": "file", "attachment": "attach"},
		summary: "- `gc-task create --title TEXT [--file PATH] [--status KEY] [--priority P] [--assignee NAME | --assignee-id ID] [--parent TASK] [--stage N] [--project ID] [--blocked-by TASK]... [--attach PATH]... [--no-start]` — create a task or sub-task.",
		detail:  "Usage: gc-task create --title TEXT [--file PATH] [--status KEY] [--priority P] [--assignee NAME | --assignee-id ID] [--parent TASK] [--stage N] [--project ID] [--blocked-by TASK]... [--attach PATH]... [--no-start]\nCreate a task. Put multi-line descriptions in a UTF-8 file and pass --file PATH." + createLimit + pictureHelp,
	},
	Doc: {
		summary: "- `gc-task doc find [WORDS] [--limit N] | get ID | create --title TEXT --file PATH [--folder ID] [--note TEXT] | edit ID (--old TEXT | --old-file PATH) (--new TEXT | --new-file PATH) [--note TEXT]` — read and change the documents of the workspace, its shared knowledge. Make a new one only when your instructions ask for it.",
		detail: "Usage:\n  gc-task doc find [WORDS] [--limit N]\n  gc-task doc get ID\n  gc-task doc create --title TEXT --file PATH [--folder ID] [--note TEXT]\n  gc-task doc edit ID (--old TEXT | --old-file PATH) (--new TEXT | --new-file PATH) [--note TEXT]\n" +
			"With no WORDS, find lists all documents and folders. edit replaces one part of a document: the old text must be in it exactly one time, as gc-task doc get shows it. " +
			"Use files for more than one line and for text with quotes or code. --new \"\" deletes the old text. --note tells what you changed and why.",
	},
}

var wakeOpts = map[string]map[string]optSpec{
	"list":  {},
	"get":   {},
	"off":   {},
	"check": {"note": {kind: optString}},
	"create": {
		"instruction-file":    {kind: optString, file: true},
		"after":               {kind: optString},
		"at":                  {kind: optString},
		"every":               {kind: optString},
		"until-pr":            {kind: optString},
		"until-task":          {kind: optString},
		"until-children-done": {kind: optBool},
		"reply-to":            {kind: optString},
		"expires-in":          {kind: optString},
		"on-timeout":          {kind: optString},
	},
}

var wakeAliases = map[string]string{"parent": "reply-to", "until-issue": "until-task"}

var docOpts = map[string]map[string]optSpec{
	"find": {"limit": {kind: optInt, min: 1}},
	"get":  {},
	"create": {
		"title":  {kind: optString},
		"file":   {kind: optString, file: true},
		"folder": {kind: optString},
		"note":   {kind: optString},
	},
	"edit": {
		"old":      {kind: optString},
		"old-file": {kind: optString, file: true},
		"new":      {kind: optString},
		"new-file": {kind: optString, file: true},
		"note":     {kind: optString},
	},
}

var docAliases = map[string]string{"content-file": "file", "message": "note"}

// Help returns all operations as Markdown lines, plus the mention and file rules.
func Help() string {
	var b strings.Builder
	b.WriteString("Use `gc-task` for all task platform actions. Reading operations always return JSON. Write comment or description text to a UTF-8 file in your work folder and pass `--file PATH`. A mention `[@Name](mention://agent/ID)` starts that agent. One command can have " + LimitText() + ".\n\n")
	for _, op := range opOrder {
		b.WriteString(specs[op].summary)
		b.WriteByte('\n')
	}
	return b.String()
}

// OpHelp returns the help text for one operation, or "" for an unknown one.
func OpHelp(op Op) string {
	s, ok := specs[op]
	if !ok {
		return ""
	}
	return s.detail
}

// Parse parses gc-task command-line arguments (without argv[0]).
func Parse(args []string) (Request, error) {
	if len(args) == 0 {
		return Request{}, errors.New("Give an operation. Run gc-task --help.")
	}
	op := Op(args[0])
	sp, ok := specs[op]
	if !ok {
		return Request{}, fmt.Errorf("Unknown operation %q. Run gc-task --help.", args[0])
	}
	switch op {
	case Wake:
		return parseWake(args[1:])
	case Doc:
		return parseDoc(args[1:])
	}
	req := Request{Op: op, Args: map[string]any{}}
	pos, err := parseFlags(op, args[1:], sp.opts, sp.aliases, &req)
	if err != nil {
		return Request{}, err
	}
	if err := applyPositional(&req, pos); err != nil {
		return Request{}, err
	}
	return req, nil
}

func parseWake(args []string) (Request, error) {
	if len(args) == 0 {
		return Request{}, errors.New("Give a wake action: list, get, off, check or create. Run gc-task wake --help.")
	}
	action := args[0]
	opts, ok := wakeOpts[action]
	if !ok {
		return Request{}, fmt.Errorf("Unknown wake action %q. Run gc-task wake --help.", action)
	}
	req := Request{Op: Wake, Args: map[string]any{"action": action}}
	var aliases map[string]string
	if action == "create" {
		aliases = wakeAliases
	}
	pos, err := parseFlags(Wake, args[1:], opts, aliases, &req)
	if err != nil {
		return Request{}, err
	}
	switch action {
	case "list", "create":
		if len(pos) > 1 {
			return Request{}, errors.New("Too many arguments. Run gc-task wake --help.")
		}
		if len(pos) == 1 {
			req.Task = pos[0]
		}
	case "get", "off", "check":
		switch len(pos) {
		case 1:
			req.Args["id"] = pos[0]
		case 2:
			req.Task, req.Args["id"] = pos[0], pos[1]
		default:
			return Request{}, fmt.Errorf("Give the wake-up ID for wake %s. Run gc-task wake --help.", action)
		}
	}
	if action == "check" {
		if note, _ := req.Args["note"].(string); strings.TrimSpace(note) == "" {
			return Request{}, errors.New("Pass --note TEXT for wake check. Run gc-task wake --help.")
		}
	}
	if action == "create" {
		if err := validateWakeCreate(req.Args); err != nil {
			return Request{}, err
		}
	}
	return req, nil
}

func parseDoc(args []string) (Request, error) {
	if len(args) == 0 {
		return Request{}, errors.New("Give a doc action: find, get, create or edit. Run gc-task doc --help.")
	}
	action := args[0]
	opts, ok := docOpts[action]
	if !ok {
		return Request{}, fmt.Errorf("Unknown doc action %q. Run gc-task doc --help.", action)
	}
	req := Request{Op: Doc, Args: map[string]any{"action": action}}
	pos, err := parseFlags(Doc, args[1:], opts, docAliases, &req)
	if err != nil {
		return Request{}, err
	}
	switch action {
	case "find":
		if len(pos) > 0 {
			req.Args["query"] = strings.Join(pos, " ")
		}
	case "get", "edit":
		if len(pos) != 1 {
			return Request{}, fmt.Errorf("Give the document ID for doc %s. Run gc-task doc --help.", action)
		}
		req.Args["id"] = pos[0]
	case "create":
		if len(pos) > 0 {
			return Request{}, errors.New("Too many arguments. Run gc-task doc --help.")
		}
		for _, name := range []string{"title", "file"} {
			if v, _ := req.Args[name].(string); strings.TrimSpace(v) == "" {
				return Request{}, errors.New("Pass --title TEXT and --file PATH for doc create. Run gc-task doc --help.")
			}
		}
	}
	if action == "edit" {
		old, hasOld := req.Args["old"]
		_, hasOldFile := req.Args["old_file"]
		if hasOld == hasOldFile || old == "" {
			return Request{}, errors.New("Pass --old TEXT or --old-file PATH for doc edit, with the text to replace. Run gc-task doc --help.")
		}
		_, hasNew := req.Args["new"]
		_, hasNewFile := req.Args["new_file"]
		if hasNew == hasNewFile {
			return Request{}, errors.New("Pass --new TEXT or --new-file PATH for doc edit. Run gc-task doc --help.")
		}
	}
	return req, nil
}

func validateWakeCreate(args map[string]any) error {
	if f, _ := args["instruction_file"].(string); strings.TrimSpace(f) == "" {
		return errors.New("Pass --instruction-file PATH for wake create. Run gc-task wake --help.")
	}
	triggers := 0
	for _, k := range []string{"after", "at", "every", "until_pr", "until_task", "until_children_done"} {
		if _, ok := args[k]; ok {
			triggers++
		}
	}
	if triggers != 1 {
		return errors.New("Pass exactly one trigger (--after, --at, --every, --until-pr, --until-task or --until-children-done). Run gc-task wake --help.")
	}
	if pr, ok := args["until_pr"].(string); ok && !slices.Contains([]string{"checks", "merged", "conflicts"}, pr) {
		return fmt.Errorf("Option --until-pr must be checks, merged or conflicts, not %q. Run gc-task wake --help.", pr)
	}
	if ot, ok := args["on_timeout"].(string); ok && ot != "end" && ot != "wake" {
		return fmt.Errorf("Option --on-timeout must be end or wake, not %q. Run gc-task wake --help.", ot)
	}
	return nil
}

// parseFlags parses options anywhere in args and returns remaining positional arguments.
func parseFlags(op Op, args []string, opts map[string]optSpec, aliases map[string]string, req *Request) ([]string, error) {
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "--") {
			if strings.HasPrefix(a, "-") && a != "-" {
				return nil, fmt.Errorf("Unknown option %q. Run gc-task %s --help.", a, op)
			}
			pos = append(pos, a)
			continue
		}
		raw := strings.TrimPrefix(a, "--")
		name, val, hasVal := strings.Cut(raw, "=")
		// Inline content flags always give the file-first error.
		if name == "content" || name == "content-stdin" {
			return nil, errors.New(contentError)
		}
		// Decision N4: ignore --output VALUE and --compact everywhere.
		if name == "compact" {
			continue
		}
		if name == "output" {
			if !hasVal {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("Option --output needs a value. Run gc-task %s --help.", op)
				}
				i++
			}
			continue
		}
		if canonical, ok := aliases[name]; ok {
			name = canonical
		}
		sp, ok := opts[name]
		if !ok {
			return nil, fmt.Errorf("Unknown option %q. Run gc-task %s --help.", "--"+name, op)
		}
		key := strings.ReplaceAll(name, "-", "_")
		if sp.kind == optBool || sp.kind == optIgnoreBool {
			b := true
			if hasVal {
				var err error
				b, err = strconv.ParseBool(val)
				if err != nil {
					return nil, fmt.Errorf("Option --%s must be true or false. Run gc-task %s --help.", name, op)
				}
			}
			if b && sp.kind == optBool {
				req.Args[key] = true
			}
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				return nil, fmt.Errorf("Option --%s needs a value. Run gc-task %s --help.", name, op)
			}
			i++
			val = args[i]
		}
		switch sp.kind {
		case optString:
			if sp.to {
				req.To = val
			} else {
				req.Args[key] = val
			}
			if sp.file {
				req.Files = append(req.Files, val)
			}
		case optStrings:
			prev, _ := req.Args[key].([]string)
			req.Args[key] = append(prev, val)
			if sp.file {
				req.Files = append(req.Files, val)
			}
		case optInt:
			n, err := strconv.Atoi(val)
			if err != nil || n < sp.min {
				return nil, fmt.Errorf("Option --%s must be a number of at least %d. Run gc-task %s --help.", name, sp.min, op)
			}
			req.Args[key] = float64(n)
		}
	}
	return pos, nil
}

func applyPositional(req *Request, pos []string) error {
	switch req.Op {
	case Show, Comments, Comment, History, Ask:
		if len(pos) > 1 {
			return fmt.Errorf("Too many arguments. Run gc-task %s --help.", req.Op)
		}
		if len(pos) == 1 {
			req.Task = pos[0]
		}
	case People, Create:
		if len(pos) > 0 {
			return fmt.Errorf("Too many arguments. Run gc-task %s --help.", req.Op)
		}
	case Status:
		switch len(pos) {
		case 1:
			req.Args["status"] = pos[0]
		case 2:
			req.Task, req.Args["status"] = pos[0], pos[1]
		default:
			return errors.New("Give a status, or a task and a status. Run gc-task status --help.")
		}
	case Outcome:
		var v string
		switch len(pos) {
		case 1:
			v = pos[0]
		case 2:
			req.Task, v = pos[0], pos[1]
		default:
			return errors.New("Give action, no_action or failed. Run gc-task outcome --help.")
		}
		if !slices.Contains([]string{"action", "no_action", "failed"}, v) {
			return fmt.Errorf("Outcome must be action, no_action or failed, not %q. Run gc-task outcome --help.", v)
		}
		req.Args["outcome"] = v
	case File:
		if len(pos) != 1 {
			return errors.New("Give the file ID. Run gc-task file --help.")
		}
		req.Args["id"] = pos[0]
		if req.To == "" {
			req.To = "."
		}
	case Attach:
		if len(pos) == 0 {
			return errors.New("Give one or more file paths. Run gc-task attach --help.")
		}
		req.Files = append(req.Files, pos...)
	case Find:
		if len(pos) > 0 {
			req.Args["query"] = strings.Join(pos, " ")
		}
	}
	return validateOp(req)
}

func validateOp(req *Request) error {
	switch req.Op {
	case Comments:
		_, threads := req.Args["threads"]
		_, thread := req.Args["thread"]
		_, tail := req.Args["tail"]
		if threads && thread {
			return errors.New("Use either --threads or --thread, not both. Run gc-task comments --help.")
		}
		if tail && !thread {
			return errors.New("Option --tail needs --thread ID. Run gc-task comments --help.")
		}
	case Comment:
		if f, _ := req.Args["file"].(string); strings.TrimSpace(f) == "" {
			return errors.New("Pass --file PATH for the comment body. Run gc-task comment --help.")
		}
	case Outcome:
		if r, _ := req.Args["reason"].(string); strings.TrimSpace(r) == "" {
			return errors.New("Pass --reason TEXT for outcome. Run gc-task outcome --help.")
		}
	case History:
		if _, since := req.Args["since"]; since {
			if _, run := req.Args["run"]; !run {
				return errors.New("Option --since needs --run ID. Run gc-task history --help.")
			}
		}
	case Find:
		if _, projects := req.Args["projects"]; projects && len(req.Args) > 1 {
			return errors.New("Option --projects cannot be combined with search words or filters. Run gc-task find --help.")
		}
	case Ask:
		if q, _ := req.Args["questions"].(string); strings.TrimSpace(q) == "" {
			return errors.New("Pass --questions PATH for ask. Run gc-task ask --help.")
		}
		if f, _ := req.Args["file"].(string); strings.TrimSpace(f) == "" {
			return errors.New("Pass --file PATH for ask. Run gc-task ask --help.")
		}
	case Create:
		if t, _ := req.Args["title"].(string); strings.TrimSpace(t) == "" {
			return errors.New("Pass --title TEXT for create. Run gc-task create --help.")
		}
		_, a := req.Args["assignee"]
		_, aid := req.Args["assignee_id"]
		if a && aid {
			return errors.New("Use either --assignee or --assignee-id, not both. Run gc-task create --help.")
		}
	}
	return nil
}
