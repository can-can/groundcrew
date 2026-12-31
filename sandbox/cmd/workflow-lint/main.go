// Command workflow-lint checks GitHub Actions workflow files for errors that
// plain YAML syntax checks miss.
package main

import (
	"fmt"
	"os"

	"github.com/can-can/groundcrew/sandbox/internal/wflint"
)

func main() {
	dir := "../.github/workflows"
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	issues, err := wflint.CheckDir(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "workflow-lint: %v\n", err)
		os.Exit(1)
	}
	for _, iss := range issues {
		fmt.Fprintln(os.Stderr, iss.String())
	}
	if len(issues) > 0 {
		os.Exit(1)
	}
}
