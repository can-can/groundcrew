// gc-test runs a test plan in a macOS build VM: it builds the app one time,
// owns the Simulators of the plan, runs the tests on each device, films the
// flows, and writes one report. The broker copies it to the VM and starts it
// for a job of "macos-run test". More than one plan can run in one VM: each
// plan has a number (its place), and it touches only the Simulators with this
// number.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout))
}

func run(ctx context.Context, args []string, out io.Writer) int {
	fs := flag.NewFlagSet("gc-test", flag.ContinueOnError)
	fs.SetOutput(out)
	r := &runner{out: out, start: time.Now()}
	plan := fs.String("plan", "", "plan file, relative to the repository root")
	sel := fs.String("select", "", "JSON list of the tests to run (default: all)")
	fs.StringVar(&r.root, "root", ".", "repository root")
	fs.StringVar(&r.dir, "out", "", "folder for the results")
	fs.StringVar(&r.tools, "tools", "", "folder for the tools that the runner installs")
	fs.IntVar(&r.place, "place", 1, "number of the plan among the plans in this VM")
	fs.IntVar(&r.lanes, "lanes", 1, "devices at the same time")
	fs.BoolVar(&r.res.BuildOnly, "build-only", false, "prepare, checks and build only: no Simulator starts and no test runs")
	fs.StringVar(&r.res.Commit, "commit", "", "commit of the agent")
	fs.BoolVar(&r.res.Dirty, "dirty", false, "there are changes without a commit")
	fs.StringVar(&r.res.Host, "host", "", "name of the Mac")
	fs.StringVar(&r.res.Job, "job", "", "job ID")
	if err := fs.Parse(args); err != nil {
		return testplan.ExitPlan
	}
	if r.dir == "" || r.tools == "" || r.place < 1 || r.place > 9 || r.lanes < 1 {
		fmt.Fprintln(out, "gc-test: --out, --tools, --place (1 to 9) and --lanes are necessary")
		return testplan.ExitPlan
	}
	var err error
	if r.root, err = filepath.Abs(r.root); err != nil {
		fmt.Fprintln(out, "gc-test:", err)
		return testplan.ExitPlan
	}
	r.res.Version, r.res.Plan, r.res.Place, r.res.Started = 1, *plan, r.place, r.start.UTC()
	var sels []testplan.Sel
	if *sel != "" {
		if err := json.Unmarshal([]byte(*sel), &sels); err != nil {
			fmt.Fprintln(out, "gc-test: --select:", err)
			return testplan.ExitPlan
		}
	}
	r.res.Partial = len(sels) > 0
	code := r.all(ctx, *plan, sels)
	r.finish(code)
	return code
}
