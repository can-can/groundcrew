// gc-brief-check finds out if the translator of the Multica instructions (package brief)
// is good for a version of Multica. adapters/multica/check-instructions.sh runs it next to a
// real Multica server of this version. It has three parts:
//
//	gc-brief-check run           starts the real daemon, makes tasks, records and checks
//	gc-brief-check check FOLDER  checks records that are there
//	claude, codex, agy, grok     (names of this program) the recorder: the daemon starts it
//	                             in place of the agent program
package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if name := filepath.Base(os.Args[0]); versions[name] != "" {
		record(name, os.Args[1:])
		return
	}
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "run":
		err = run()
	case len(os.Args) == 3 && os.Args[1] == "check":
		err = checkAll(os.Args[2], os.Stdout)
	default:
		err = fmt.Errorf("usage: gc-brief-check run | check FOLDER")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "gc-brief-check:", err)
		os.Exit(1)
	}
}
