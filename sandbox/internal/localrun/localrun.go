// Package localrun has the rules of a run that has only a prompt: the folders, the
// argv and the env of the program. The command groundcrew run, the runs of the page and the
// runs of adapters use it.
package localrun

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// Workspace is the workspace part of the key and of the work folder.
const Workspace = "local"

// ContinuePrompt is the prompt of the run after a usage limit.
const ContinuePrompt = "Continue the task."

// NewTaskID returns a new task id.
func NewTaskID() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Argv returns the argv of the program for a run with no person at the
// terminal: the result is printed as text and the program does not ask for
// permission (the sandbox is the safety boundary). With cont, the run
// continues the last session of the work folder with prompt. "--" is before the prompt,
// so a prompt that starts with "-" is not read as a flag.
func Argv(program, model, prompt string, cont bool) []string {
	var argv []string
	if program == wire.ProgramCodex {
		argv = []string{"exec"}
		if cont {
			argv = append(argv, "resume", "--last")
		}
		argv = append(argv, "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check")
	} else {
		argv = []string{"-p", "--dangerously-skip-permissions"}
		if cont {
			argv = append(argv, "--continue")
		}
	}
	if model != "" {
		argv = append(argv, "--model", model)
	}
	return append(argv, "--", prompt)
}

// Folders returns the work folder of the task and the config folder of the
// program for "groundcrew run --direct". All Claude runs of an agent name have
// the same config folder. The broker accepts <root>/ws/<a>/<b> and <root>/claude/<agent>.
// Codex keeps its sessions in CODEX_HOME, which must be below <root>/ws/.
func Folders(workRoot, program, agent, task string) (work, config string) {
	work = filepath.Join(workRoot, "ws", Workspace, task)
	if program == wire.ProgramCodex {
		return work, filepath.Join(work, ".codex-home")
	}
	return work, filepath.Join(workRoot, "claude", agent)
}

// TaskFolders is Folders for a task of the task service: see ConfigIn.
func TaskFolders(workRoot, program, task string) (work, config string) {
	work, _ = Folders(workRoot, program, "", task)
	return work, ConfigIn(work, program)
}

// ConfigIn returns the config folder of the program in the work folder of a task.
// Each task has its own one: the sandbox of a task then has no folder of another task,
// so code of one repository cannot read the sessions of the other tasks or leave
// settings and hooks for them.
func ConfigIn(work, program string) string {
	if program == wire.ProgramCodex {
		return filepath.Join(work, ".codex-home")
	}
	return filepath.Join(work, ".claude-home")
}

// MakeFolders makes the folders work, config and cwd of a task, and the Codex
// config when it is not there. A program of an earlier run can have left links in work:
// no link that goes out of work is followed.
func MakeFolders(program, work, config, cwd string) error {
	if err := os.MkdirAll(work, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(work)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, d := range []string{config, cwd} {
		rel, err := filepath.Rel(work, d)
		if err == nil {
			err = root.MkdirAll(rel, 0o700)
		}
		if err != nil {
			return err
		}
	}
	if program != wire.ProgramCodex {
		return nil
	}
	home, err := root.OpenRoot(filepath.Base(config))
	if err != nil {
		return err
	}
	defer home.Close()
	return codexHome(home)
}

// HasSession reports if the config folder of the program has a session. With none,
// "claude --continue" fails. The program in the sandbox can write each type of
// file there, so only real folders are opened: a FIFO does not block this.
func HasSession(program, config string) bool {
	if program == wire.ProgramCodex { // sessions/2026/12/26/rollout-...
		return hasFile(filepath.Join(config, "sessions"), 3, "")
	}
	return hasFile(filepath.Join(config, "projects"), 1, ".jsonl")
}

// hasFile looks for a name with the end suffix, deep folders below dir.
func hasFile(dir string, deep int, suffix string) bool {
	return slices.ContainsFunc(folderNames(dir), func(name string) bool {
		if deep > 0 {
			return hasFile(filepath.Join(dir, name), deep-1, suffix)
		}
		return strings.HasSuffix(name, suffix)
	})
}

// folderNames gives the names in the folder dir, or none.
func folderNames(dir string) []string {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	names, _ := f.Readdirnames(-1)
	return names
}

// RepoDir returns the folder of the repository owner/name in the work folder.
func RepoDir(work, repoName string) string {
	_, name, _ := strings.Cut(repoName, "/")
	return filepath.Join(work, name)
}

// codexConfig keeps the variables with TOKEN or KEY in their name in the
// commands that Codex runs. Without it, git in a Codex task cannot use the
// GitHub proxy of the broker.
const codexConfig = "[shell_environment_policy]\nignore_default_excludes = true\n"

// PrepareCodexHome writes config.toml in the Codex config folder when the
// file is not there.
func PrepareCodexHome(config string) error {
	home, err := os.OpenRoot(config)
	if err != nil {
		return err
	}
	defer home.Close()
	return codexHome(home)
}

func codexHome(home *os.Root) error {
	f, err := home.OpenFile("config.toml", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(codexConfig)
	return errors.Join(err, f.Close())
}

// Env returns the env of the run: it tells the program where its config
// folder is.
func Env(program, config string) map[string]string {
	if program == wire.ProgramCodex {
		return map[string]string{"CODEX_HOME": config}
	}
	return map[string]string{"CLAUDE_CONFIG_DIR": config}
}
