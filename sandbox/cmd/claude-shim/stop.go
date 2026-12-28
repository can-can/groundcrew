package main

import (
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/can-can/groundcrew/sandbox/internal/runclient"
)

// stopRunArg starts the shim only to stop a run: "claude --shim-stop-run ID".
const stopRunArg = "--shim-stop-run"

// leaveStop starts a process that stops the run when the broker is back. The
// Multica daemon kills the process group of a cancelled task 5 seconds after
// its SIGTERM, so the process has a session of its own. It has none of the
// pipes of the shim: the daemon waits for their end.
var leaveStop = func(runID string) {
	self, err := os.Executable()
	if err != nil {
		return // the broker stops the run after its lease
	}
	cmd := exec.Command(self, stopRunArg, runID)
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() == nil {
		_ = cmd.Process.Release()
	}
}

func stopRun(id string) error {
	defer forgetToken(map[string]string{"GC_ADAPTER_URL": os.Getenv("GC_ADAPTER_URL"), "GC_TOKEN_FILE": os.Getenv("GC_TOKEN_FILE"), "MULTICA_TASK_ID": os.Getenv("MULTICA_TASK_ID")})
	tok, err := os.ReadFile(os.Getenv("GC_TOKEN_FILE"))
	if err != nil {
		return err
	}
	return runclient.Client{URL: os.Getenv("BROKER_URL"), Token: strings.TrimSpace(string(tok))}.Stop(id)
}
