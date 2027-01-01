// Command claude-shim replaces `claude` for the Multica daemon and runs it in
// the sandbox via the broker. Started as `codex-shim` (a link), it does the
// same for `codex`. The Multica daemon gets it from the broker (shim.go of
// multica-supervisor).
package main

import (
	"os"
	"os/signal"
	"strings"
	"syscall"
)

func main() {
	// multica-supervisor starts a new shim one time with this argument before it
	// uses it.
	if len(os.Args) == 2 && os.Args[1] == "--shim-check" {
		return
	}
	if len(os.Args) == 3 && os.Args[1] == stopRunArg {
		if err := stopRun(os.Args[2]); err != nil {
			os.Exit(1)
		}
		return
	}
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	if len(os.Args) == 2 && os.Args[1] == guardArg {
		if err := runGuard(os.Stdin, env, grokEndTime); err != nil {
			os.Exit(1)
		}
		return
	}
	cwd, _ := os.Getwd()
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	os.Exit(RunProgram(ProgramFor(os.Args[0]), os.Stdin, os.Stdout, os.Stderr, env, os.Args[1:], cwd, sigs))
}
