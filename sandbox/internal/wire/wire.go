// Package wire holds the frame format shared by claude-shim, the broker and execd.
package wire

import (
	"errors"
	"path"
	"regexp"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// Binary frame prefixes (same as execd).
const (
	Stdin  byte = 0x00
	Stdout byte = 0x01
	Stderr byte = 0x02
	Replay byte = 0x03
)

const Subprotocol = "gc-run.v1"

// Subprotocol2 is the stream that a client can leave and connect to again. The
// client gives its position in the URL (?stdout=N&stderr=M). Input has its
// offset after the prefix byte (8 bytes, big-endian). See StreamFrame.
const Subprotocol2 = "gc-run.v2"

// StreamFrame is a text frame of gc-run.v2 with positions. They count bytes from
// the start of the program. From the server: "connected" (the first frame) and
// "stdin_ack". From the client: "ack", "stdin_close" (Stdin is the number of all
// input bytes), and "exit_ack" when it has the exit code.
type StreamFrame struct {
	Type        string `json:"type"`
	Stdin       int64  `json:"stdin"`
	StdinClosed bool   `json:"stdin_closed,omitempty"`
	Stdout      int64  `json:"stdout"`
	Stderr      int64  `json:"stderr"`
}

// StdinOffset is the length of the prefix of an input frame in gc-run.v2.
const StdinOffset = 9

// MulticaTokenKinds finds the start of each kind of token of Multica, before
// its "_" (a part of a regular expression). The broker and multica-supervisor
// remove these tokens from texts.
const MulticaTokenKinds = `(?:mul|mat|mdt|moa)`

// TextFrame is a JSON text frame (execd field names).
type TextFrame struct {
	Type     string `json:"type"`
	Signal   string `json:"signal,omitempty"`
	Data     string `json:"data,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Code     string `json:"code,omitempty"`
	Error    string `json:"error,omitempty"`
	// Guess is for the type "limit": Data is not a reset time that the provider
	// gave. It is only the time when the broker permits runs again.
	Guess bool `json:"guess,omitempty"`
}

// RunRequest is the body of POST /v1/runs.
type RunRequest struct {
	Key   key.Key           `json:"key"`
	Argv  []string          `json:"argv"`
	Env   map[string]string `json:"env"`
	Cwd   string            `json:"cwd"`
	Paths []string          `json:"paths"`
	// Prompt is for a platform with no program next to the work volume. Then Argv,
	// Env, Cwd and Paths are empty: the broker makes the folder of the task and
	// starts Claude Code or Codex there. The next run of the key continues the session.
	Prompt string `json:"prompt,omitempty"`
	Model  string `json:"model,omitempty"` // for Prompt; "": the default of the program
	// Program is the agent CLI to run: "" or "claude", "codex", "agy" or "grok".
	Program string `json:"program,omitempty"`
	// Repo is a GitHub repository that the run clones before the program
	// starts. Only claude and codex can have one.
	Repo *Repo `json:"repo,omitempty"`
	// NoWait says that the caller does not run the task again after a usage
	// limit. The broker then does not show the task as one that waits.
	NoWait bool `json:"no_wait,omitempty"`
	// AgentName is the name of the agent. It selects the GitHub token and the
	// right to send jobs.
	AgentName string `json:"agent_name,omitempty"`
	// ExternalRunID is the ID of this run at the platform. The broker gives it
	// back and does not read it.
	ExternalRunID string `json:"external_run_id,omitempty"`
	// TaskTool says that the sandbox gets nothing of its task platform; its
	// agent uses gc-task through the sandbox API.
	TaskTool bool `json:"task_tool,omitempty"`
	// SkillsDir is the folder in which the program of this run looks for its skills, in
	// one of the folders of the run. The broker puts the skills of the tools there. ""
	// is for a run whose configuration folder is only of its task: the broker finds it.
	SkillsDir string `json:"skills_dir,omitempty"`
}

// Repo is a repository on GitHub.
type Repo struct {
	Name string `json:"name"`          // owner/name
	Ref  string `json:"ref,omitempty"` // branch, tag or commit; "": the default branch
}

var (
	repoNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9_.-]{1,100}$`)
	repoRefRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]{0,199}$`)
)

// RepoOK gives nil for no repository and for one whose values can go into the
// shell command of a run.
func RepoOK(r *Repo) error {
	if r == nil {
		return nil
	}
	if !repoNameRe.MatchString(r.Name) || strings.Contains(r.Name, "..") || strings.HasSuffix(r.Name, "/.") {
		return errors.New("The repository must have the form owner/name.")
	}
	if r.Ref != "" && (!repoRefRe.MatchString(r.Ref) || strings.Contains(r.Ref, "..")) {
		return errors.New("The branch, tag or commit has a character that is not permitted.")
	}
	return nil
}

// Programs the broker can run.
const (
	ProgramClaude = "claude"
	ProgramCodex  = "codex"
	ProgramAgy    = "agy"
	ProgramGrok   = "grok"
)

// ProgramOf returns the program of req ("" means claude) and reports a known one.
func ProgramOf(p string) (string, bool) {
	switch p {
	case "", ProgramClaude:
		return ProgramClaude, true
	case ProgramCodex:
		return ProgramCodex, true
	case ProgramAgy:
		return ProgramAgy, true
	case ProgramGrok:
		return ProgramGrok, true
	}
	return p, false
}

// SkillsFolder gives the folder in which program looks for the skills of a task: in the
// work folder, or for codex in its home folder.
func SkillsFolder(program, work, codexHome string) string {
	switch prog, _ := ProgramOf(program); prog {
	case ProgramClaude:
		return path.Join(work, ".claude/skills")
	case ProgramCodex:
		return path.Join(codexHome, "skills")
	case ProgramAgy:
		return path.Join(work, ".agents/skills")
	case ProgramGrok:
		return path.Join(work, ".grok/skills")
	}
	return ""
}

// ProbeRequest is the body of a model-probe run. The broker runs it in the
// probe sandbox.
type ProbeRequest struct {
	Program string   `json:"program"`
	Argv    []string `json:"argv"`
}

// ProbeArgvOK reports whether argv is exactly the model-probe argv of program.
func ProbeArgvOK(program string, argv []string) bool {
	var want []string
	switch program {
	case ProgramAgy:
		want = []string{"models"}
	case ProgramGrok:
		want = []string{"--no-auto-update", "agent", "--always-approve", "stdio"}
	default:
		return false
	}
	if len(argv) != len(want) {
		return false
	}
	for i := range want {
		if argv[i] != want[i] {
			return false
		}
	}
	return true
}
