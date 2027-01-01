package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/can-can/groundcrew/sandbox/internal/envpolicy"
	"github.com/can-can/groundcrew/sandbox/internal/multica/brief"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// claudeConfigRoot has the config folders of claude.
const claudeConfigRoot = "/work/claude/"

const (
	configDirMsg = "claude-shim: CLAUDE_CONFIG_DIR must be under /work/claude/ (set it in the agent custom env)"
	warmPoolMsg  = "claude-shim: the daemon warm session pool is on (MULTICA_TASK_ENV_FILE is set); set MULTICA_WARM_POOL=0 in the agent service"
	// localClaude answers the daemon version probe (it has no task env).
	localClaude = "/usr/local/bin/claude"
	// localCodex answers the daemon probes `codex --version` and
	// `codex debug models` (no task env, no login in the agent image).
	localCodex   = "/usr/local/bin/codex"
	codexHomeMsg = "codex-shim: CODEX_HOME must be under /work/ws/ (the daemon sets it to the task codex-home)"
)

// mkdirAll is replaced in tests (they have no /work).
var mkdirAll = os.MkdirAll

// execLocal replaces the shim process (replaced in tests).
var execLocal = syscall.Exec

func validConfigDir(d string) bool {
	if d == "" {
		return false
	}
	c := filepath.Clean(d)
	return strings.HasPrefix(c, claudeConfigRoot) && len(c) > len(claudeConfigRoot)
}

// sandboxMultica is the multica program in a sandbox: multica-adapter puts it into the
// tools volume, and the broker mounts this volume at /opt/gc-tools (docs/adapters.md).
const sandboxMultica = "/opt/gc-tools/bin/multica"

// forwardEnv is the daemon child env minus the envpolicy denylist and
// names that are not shell-safe (the broker refuses those).
func forwardEnv(env map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		if envpolicy.ValidName(k) && !envpolicy.Denied(k) {
			out[k] = v
		}
	}
	// The daemon gives the path of its own program. The prompt of Multica tells the
	// agent to use this name, so it must have the path of the sandbox.
	if _, ok := out["MULTICA_CLI_PATH"]; ok {
		out["MULTICA_CLI_PATH"] = sandboxMultica
	}
	return out
}

// inlineMcpConfig replaces each --mcp-config file path with the file's JSON
// content: the daemon writes the file in its own /tmp, which the sandbox
// does not have. A value that is already JSON stays as it is.
func inlineMcpConfig(args []string, cwd string) ([]string, error) {
	out := make([]string, len(args))
	copy(out, args)
	read := func(v string) (string, error) {
		if strings.HasPrefix(strings.TrimSpace(v), "{") {
			return v, nil
		}
		p := v
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return "", fmt.Errorf("read --mcp-config file: %w", err)
		}
		s := strings.TrimSpace(string(b))
		if !json.Valid([]byte(s)) {
			return "", fmt.Errorf("--mcp-config file %s is not valid JSON", v)
		}
		return s, nil
	}
	for i := 0; i < len(out); i++ {
		a := out[i]
		switch {
		case a == "--mcp-config" && i+1 < len(out):
			v, err := read(out[i+1])
			if err != nil {
				return nil, err
			}
			out[i+1] = v
			i++
		case strings.HasPrefix(a, "--mcp-config="):
			v, err := read(strings.TrimPrefix(a, "--mcp-config="))
			if err != nil {
				return nil, err
			}
			out[i] = "--mcp-config=" + v
		}
	}
	return out, nil
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "claude-shim: %v\n", err)
	return 1
}

func envList(env map[string]string) []string {
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

func validCodexHome(d string) bool {
	if d == "" {
		return false
	}
	c := filepath.Clean(d)
	return strings.HasPrefix(c, "/work/ws/") && len(c) > len("/work/ws/")
}

// localCodexArgs reports a codex call that the local codex answers: the
// daemon probes, which have no task env.
func localCodexArgs(args []string) bool {
	if len(args) == 1 && args[0] == "--version" {
		return true
	}
	return len(args) >= 2 && args[0] == "debug" && args[1] == "models"
}

// claudeListModelsArgv is the exact argv of the daemon model probe
// (claudeListModelsArgs in Multica server/pkg/agent/claude_models.go,
// v0.17.0). The daemon writes one list_models control request on stdin.
var claudeListModelsArgv = []string{
	"--print",
	"--verbose",
	"--input-format", "stream-json",
	"--output-format", "stream-json",
	"--strict-mcp-config",
}

// taskEnvNames are set for a task run, never for a daemon probe.
var taskEnvNames = []string{
	"MULTICA_AGENT_ID", "MULTICA_TASK_ID", "MULTICA_TOKEN",
	"MULTICA_TASK_CONFIG_ROOT", "MULTICA_TASK_ENV_FILE", "CLAUDE_CONFIG_DIR",
}

// claudeListModelsProbe reports a daemon model probe: the exact probe argv
// and no task env. Fail closed: any task env sends the call to the sandbox.
func claudeListModelsProbe(env map[string]string, args []string) bool {
	if len(args) != len(claudeListModelsArgv) {
		return false
	}
	for i, a := range args {
		if a != claudeListModelsArgv[i] {
			return false
		}
	}
	for _, k := range taskEnvNames {
		if _, ok := env[k]; ok {
			return false
		}
	}
	return true
}

// claudeLoginNames give claude a login. The local model probe gets none.
var claudeLoginNames = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"}

func withoutClaudeLogin(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = v
	}
	for _, k := range claudeLoginNames {
		delete(out, k)
	}
	return out
}

// ProgramFor returns the program of a shim started as name (argv[0]).
func ProgramFor(name string) string {
	base := filepath.Base(name)
	switch {
	case strings.HasPrefix(base, "codex"):
		return wire.ProgramCodex
	case strings.HasPrefix(base, "agy"):
		return wire.ProgramAgy
	case strings.HasPrefix(base, "grok"):
		return wire.ProgramGrok
	}
	return wire.ProgramClaude
}

// Run executes claude through the broker and returns the process exit code.
func Run(stdin io.Reader, stdout, stderr io.Writer, env map[string]string, args []string, cwd string, sigs <-chan os.Signal) int {
	return RunProgram(wire.ProgramClaude, stdin, stdout, stderr, env, args, cwd, sigs)
}

// RunProgram executes prog (claude, codex, agy or grok) through the broker
// and returns the process exit code.
func RunProgram(prog string, stdin io.Reader, stdout, stderr io.Writer, env map[string]string, args []string, cwd string, sigs <-chan os.Signal) int {
	codex := prog == wire.ProgramCodex
	agy := prog == wire.ProgramAgy
	// newCLI is agy or grok. They have no config dir check and no
	// --mcp-config inlining.
	newCLI := agy || prog == wire.ProgramGrok
	// A daemon probe of agy or grok has no task env (no MULTICA_AGENT_ID).
	// The local CLI answers it, for any argv. A warm pool child is refused
	// below, not run locally.
	if _, warm := env["MULTICA_TASK_ENV_FILE"]; newCLI && !warm && env["MULTICA_AGENT_ID"] == "" {
		// Fail closed: task env without an agent id is not a probe.
		for _, k := range []string{"MULTICA_TASK_ID", "MULTICA_TOKEN", "MULTICA_TASK_CONFIG_ROOT"} {
			if env[k] != "" {
				fmt.Fprintf(stderr, "%s-shim: task env without MULTICA_AGENT_ID; refusing to run locally\n", prog)
				return 1
			}
		}
		if wire.ProbeArgvOK(prog, args) {
			return runProbe(prog, stdin, stdout, stderr, env, args, sigs)
		}
		local := localCLI(prog)
		if err := execLocal(local, append([]string{prog}, args...), envList(env)); err != nil {
			return fail(stderr, fmt.Errorf("exec %s %s: %w", local, strings.Join(args, " "), err))
		}
		return 0 // only in tests
	}
	// The daemon probes the version at startup with its own env (no task
	// env, no custom env). The local claude answers; it is the same Claude
	// Code version as the sandbox image (scripts/check-claude-version.sh).
	if !codex && !newCLI && len(args) == 1 && args[0] == "--version" {
		if err := execLocal(localClaude, []string{"claude", "--version"}, envList(env)); err != nil {
			return fail(stderr, fmt.Errorf("exec %s --version: %w", localClaude, err))
		}
		return 0 // only in tests: a real exec does not return
	}
	// The daemon model probe (the list of models in the model picker) has no
	// task env either. The local claude answers it from its own model list;
	// the agent image has no Claude login, so it cannot run a model.
	if !codex && !newCLI && claudeListModelsProbe(env, args) {
		if err := execLocal(localClaude, append([]string{"claude"}, args...), envList(withoutClaudeLogin(env))); err != nil {
			return fail(stderr, fmt.Errorf("exec %s %s: %w", localClaude, strings.Join(args, " "), err))
		}
		return 0 // only in tests
	}
	if codex && localCodexArgs(args) {
		if err := execLocal(localCodex, append([]string{"codex"}, args...), envList(env)); err != nil {
			return fail(stderr, fmt.Errorf("exec %s %s: %w", localCodex, strings.Join(args, " "), err))
		}
		return 0 // only in tests
	}
	if _, ok := env["MULTICA_TASK_ENV_FILE"]; ok {
		fmt.Fprintln(stderr, warmPoolMsg)
		return 1
	}
	if codex {
		if !validCodexHome(env["CODEX_HOME"]) {
			fmt.Fprintln(stderr, codexHomeMsg)
			return 1
		}
	} else if newCLI {
		if agy && !validTaskConfigRoot(env["MULTICA_TASK_CONFIG_ROOT"]) {
			fmt.Fprintln(stderr, configRootMsg)
			return 1
		}
	}
	// With no CLAUDE_CONFIG_DIR, claude gets the folder of its agent (below,
	// when the agent ID is checked).
	cfg, hasCfg := env["CLAUDE_CONFIG_DIR"]
	if !codex && !newCLI && hasCfg && !validConfigDir(cfg) {
		fmt.Fprintln(stderr, configDirMsg)
		return 1
	}
	k, err := Resolve(env, cwd, os.ReadFile)
	if err != nil {
		return fail(stderr, err)
	}
	if err := k.Validate(); err != nil {
		return fail(stderr, err)
	}
	// Validate limits the agent ID to [A-Za-z0-9_-], so it is one folder name.
	if !codex && !newCLI && !hasCfg {
		env["CLAUDE_CONFIG_DIR"] = claudeConfigRoot + k.Agent
	}
	if args == nil {
		args = []string{}
	}
	if codex {
		patchCodexShellEnv(env["CODEX_HOME"], stderr)
	} else if agy {
		var sandboxLog, daemonLog string
		configRoot := filepath.Clean(env["MULTICA_TASK_CONFIG_ROOT"])
		args, sandboxLog, daemonLog, err = rewriteAgyLogFile(args, configRoot)
		if err != nil {
			return fail(stderr, err)
		}
		if sandboxLog != "" {
			// The broker has the work volume read-only, so the shim makes the
			// log dir.
			if err := mkdirAll(filepath.Join(configRoot, agyLogSubdir), 0o700); err != nil {
				return fail(stderr, fmt.Errorf("make agy log dir: %w", err))
			}
			// The daemon reads the log after the process exits, also after a
			// failure or a signal. The copy does not change the exit code.
			defer func() {
				if err := copyBackAgyLog(sandboxLog, daemonLog); err != nil {
					fmt.Fprintf(stderr, "agy-shim: copy back log: %v\n", err)
				}
			}()
		}
	} else if !newCLI {
		args, err = inlineMcpConfig(args, cwd)
		if err != nil {
			return fail(stderr, err)
		}
		// The sandbox mounts CLAUDE_CONFIG_DIR as a volume subPath, and Docker
		// refuses a subPath that does not exist. The broker has the work volume
		// read-only, so the shim (in the agent, read-write) makes the dir.
		if err := mkdirAll(filepath.Clean(env["CLAUDE_CONFIG_DIR"]), 0o700); err != nil {
			return fail(stderr, fmt.Errorf("make CLAUDE_CONFIG_DIR: %w", err))
		}
	}
	paths := []string{}
	cfgDir := env["CLAUDE_CONFIG_DIR"]
	if codex {
		cfgDir = env["CODEX_HOME"]
	} else if newCLI {
		cfgDir = ""
	}
	for _, p := range []string{cwd, env["MULTICA_TASK_CONFIG_ROOT"], env["MULTICA_AGENT_TEMP_BASE"], cfgDir} {
		if p != "" {
			paths = append(paths, p)
		}
	}
	req := wire.RunRequest{
		Key:           k,
		Argv:          args,
		Env:           forwardEnv(env),
		Cwd:           cwd,
		Paths:         paths,
		Program:       prog,
		AgentName:     env["MULTICA_AGENT_NAME"],
		ExternalRunID: env["MULTICA_TASK_ID"],
		SkillsDir:     wire.SkillsFolder(prog, cwd, env["CODEX_HOME"]),
	}
	body, _ := json.Marshal(req)
	var g *guard
	if prog == wire.ProgramGrok {
		g = startGuard(k.ID(), env)
		defer g.end()
		stdout = g.output(stdout)
	}
	taskTool, has, err := giveToken(env, k, stderr, sigs)
	if has {
		defer forgetToken(env)
	}
	if err != nil {
		return fail(stderr, err)
	}
	if !taskTool {
		return brokerRun(stdin, stdout, stderr, env, "/v1/runs", body, nil, g.started, sigs)
	}
	t := &taskToolRun{cwd: cwd, program: prog, before: body, stdin: stdin, stderr: stderr, known: make(chan struct{})}
	if codex {
		t.codexHome = env["CODEX_HOME"]
	}
	req.TaskTool, req.Env = true, withoutMultica(req.Env)
	for i, a := range req.Argv { // the prompt of agy is an argument
		req.Argv[i] = brief.Message(a)
	}
	body, _ = json.Marshal(req)
	return brokerRun(t, stdout, stderr, env, "/v1/runs", body, t.answer, g.started, sigs)
}

// brokerRun POSTs body to the broker endpoint ("/v1/runs" or "/v1/probes"),
// streams the run it starts, and returns the process exit code. A limit
// frame of the broker is ignored: the daemon gets only the exit code. answer
// is runclient.Client.Answer, and onStart is its OnStart.
func brokerRun(stdin io.Reader, stdout, stderr io.Writer, env map[string]string, endpoint string, body []byte, answer func([]byte) ([]byte, error), onStart func(string), sigs <-chan os.Signal) int {
	tok, err := os.ReadFile(env["GC_TOKEN_FILE"])
	if err != nil {
		return fail(stderr, fmt.Errorf("read token: %w", err))
	}
	c := runclient.Client{URL: env["BROKER_URL"], Token: strings.TrimSpace(string(tok)), Away: leaveStop, Answer: answer, OnStart: onStart}
	res, err := c.Run(stdin, stdout, stderr, endpoint, body, sigs)
	if err != nil {
		return fail(stderr, err)
	}
	return res.ExitCode
}
