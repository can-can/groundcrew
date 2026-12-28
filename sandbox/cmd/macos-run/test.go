package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

const planHelp = `A test plan of "macos-run test" (YAML):

version: 1
app: com.example.app                     # bundle ID
prepare: scripts/prepare.sh              # optional: before the checks and the build
checks:                                  # optional: each one passes or fails
  - { name: lint, run: scripts/lint.sh }
build: >-                                # one build for all the tests
  xcodebuild build-for-testing -project App.xcodeproj -scheme App
  $GC_XCODEBUILD_ARGS -quiet
devices:                                 # one iPad and one iPhone at most
  ipad:   { family: iPad,   model: "iPad Pro 13-inch" }
  iphone: { family: iPhone, model: "iPhone 17" }
tests:
  - xctest: AppUITests/TempoUITests/test_oneTap   # Target, Target/Class or Target/Class/method
    on: [ipad, iphone]                   # default: all devices
    scenarios: ["One tap to a tempo"]    # names from the feature file
  - maestro: maestro/quick.yaml          # a flow file in the repository
    on: [ipad]
    scenarios: ["One tap to a tempo"]
    film: true
    setup: maestro/open.yaml             # runs before the filmed part
    env: { LEVEL: "3" }
    timeout: 5m

Other fields: ios: "27.2" (default: the newest iOS), xctestrun: NAME (when the
build makes more than one), and name for a test (default: its ID or path).

The Simulators run with only the background services of iOS that most apps
need, so they start faster and more of them fit in one Mac. iCloud, StoreKit
and photos are always on. When the app or a test needs a different group, name
it:

services: [widgets]

The groups: widgets (widgets, Live Activities, App Intents, wallpaper), siri
(Siri, speech, Apple Intelligence), search (Spotlight, recent files), pim
(contacts, calendar, mail), web (universal links, web push), health (HealthKit,
HomeKit), family (Screen Time), apps (maps, weather, game controllers),
messaging (iMessage, FaceTime), store (adds the push service; real push does
not work in the build VM), connectivity (AirDrop, Watch, CarPlay),
telemetry (DeviceCheck, ads), mdm, and other (Wallet, App Clips, asset
downloads). services: [all] gives a Simulator as Apple makes it: use it to
find out if a missing service is the cause of a failure.

prepare, checks and build run in the repository root. The build must use
$GC_XCODEBUILD_ARGS (the derived data path and the destinations): the runner
looks for the app and the .xctestrun file in $GC_DERIVED_DATA. The folder
above the repository root belongs to this plan only: prepare can put sibling
repositories there.

Do not start, stop or erase a Simulator in the plan: the runner owns them.
`

// test sends a test plan. It checks the plan first, so a typing error costs
// no time of a Mac.
func (c *client) test(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("C", ".", "repo folder")
	timeout := fs.Duration("timeout", 2*time.Hour, "job time limit (max 4h)")
	failedOf := fs.String("failed-of", "", "run only what failed or did not run in this job")
	buildOnly := fs.Bool("build-only", false, "prepare, checks and build only: no Simulator starts and no test runs")
	because := fs.String("full-because", "", "run the full plan while a test of it is known to fail, for this reason")
	account := fs.String("test-account", "", "service whose test token the job gets as TEST_ACCOUNT_TOKEN")
	var only multiFlag
	fs.Var(&only, "only", "run only this test of the plan (repeat)")
	path := ""
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		if path != "" {
			return fmt.Errorf("one plan for each command: %q and %q", path, fs.Arg(0))
		}
		path, rest = fs.Arg(0), fs.Args()[1:]
	}
	if path == "" {
		return fmt.Errorf("usage: macos-run test PLAN (see macos-run plan-help)")
	}
	if len(only) > 0 && *failedOf != "" {
		return fmt.Errorf("use --only or --failed-of, not both")
	}
	if *buildOnly && (len(only) > 0 || *failedOf != "") {
		return fmt.Errorf("--build-only runs no tests: do not use it with --only or --failed-of")
	}
	if *because != "" && (*buildOnly || len(only) > 0 || *failedOf != "") {
		return fmt.Errorf("--full-because is for the full plan: do not use it with --only, --failed-of or --build-only")
	}
	top, err := gitTop(*dir)
	if err != nil {
		return err
	}
	if path, err = inRepo(top, *dir, path); err != nil {
		return err
	}
	if _, err := gitOut(top, nil, "check-ignore", "-q", "--", path); err == nil {
		return fmt.Errorf("git ignores %s, so the plan would not go to the Mac", path)
	}
	plan, err := testplan.Load(top, path)
	if err != nil {
		return err
	}
	var sel []testplan.Sel
	if *failedOf != "" {
		r, err := findResults(*dir, *failedOf)
		if err != nil {
			return err
		}
		if len(r.Items) == 0 {
			return fmt.Errorf("the job %s ran no tests: run the plan without --failed-of", *failedOf)
		}
		if sel = r.FailedSel(); len(sel) == 0 {
			return fmt.Errorf("all the tests of the job %s passed: there is nothing to run again", *failedOf)
		}
	}
	for _, name := range only {
		sel = append(sel, pick(plan, name))
	}
	items, err := plan.Items(sel)
	if err != nil {
		return err
	}
	head, err := gitOut(top, nil, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	state, err := gitOut(top, nil, "status", "--porcelain")
	if err != nil {
		return err
	}
	ts := map[string]any{"plan": path, "commit": head, "dirty": state != ""}
	if len(sel) > 0 {
		ts["select"] = sel
	}
	if *buildOnly {
		ts["build_only"] = true
	}
	if *because != "" {
		ts["full_because"] = *because
	}
	sp := map[string]any{"test": ts, "timeout_s": int(timeout.Seconds())}
	if *account != "" {
		sp["test_account"] = *account
	}
	if *buildOnly {
		fmt.Fprintf(stderr, "plan %s: only the build; no test runs, so this run is not evidence for the owner\n", path)
		return c.send(top, sp, stdout, stderr)
	}
	fmt.Fprintf(stderr, "plan %s: %d tests (a test on one device counts as one)\n", path, len(items))
	if state != "" || len(sel) > 0 {
		fmt.Fprintln(stderr, "note: this run is not evidence for the owner (a part of the plan, or changes without a commit)")
	}
	return c.send(top, sp, stdout, stderr)
}

// pick finds the test that --only names: an entry, or a method of an entry.
func pick(p *testplan.Plan, name string) testplan.Sel {
	for _, e := range p.Tests {
		if e.Name == name {
			return testplan.Sel{Entry: name}
		}
	}
	for _, e := range p.Tests {
		if e.XCTest != "" && strings.HasPrefix(name, e.XCTest+"/") {
			return testplan.Sel{Entry: e.Name, Methods: []string{strings.TrimSuffix(name, "()")}}
		}
	}
	return testplan.Sel{Entry: name} // Items tells that there is no such test
}

// inRepo gives the path of the plan from the repository root. The path can
// be from the folder dir or from the root.
func inRepo(top, dir, path string) (string, error) {
	for _, from := range []string{dir, top} {
		p := path
		if !filepath.IsAbs(p) {
			p = filepath.Join(from, path)
		}
		p, err := filepath.Abs(p)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if q, err := filepath.EvalSymlinks(p); err == nil {
			p = q
		}
		root, err := filepath.EvalSymlinks(top)
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || !filepath.IsLocal(rel) {
			return "", fmt.Errorf("the plan %s is not in the repository %s", path, top)
		}
		return filepath.ToSlash(rel), nil
	}
	return "", fmt.Errorf("there is no plan file %s", path)
}

// findResults finds the results of an earlier job of the same issue: the
// folder .macos-jobs is in the work folder of the run, above the repository.
func findResults(dir, id string) (*testplan.Results, error) {
	if id == "" || strings.Trim(id, "0123456789abcdef") != "" {
		return nil, fmt.Errorf("--failed-of: %q is not a job ID", id)
	}
	for _, from := range []string{dir, "."} {
		at, err := filepath.Abs(from)
		if err != nil {
			return nil, err
		}
		for {
			job := filepath.Join(at, ".macos-jobs", id)
			if _, err := os.Stat(job); err == nil {
				r, err := testplan.ReadResults(filepath.Join(job, "artifacts", "test", "results.json"))
				if err != nil {
					return nil, fmt.Errorf("the job %s has no test results: %w", id, err)
				}
				return r, nil
			}
			up := filepath.Dir(at)
			if up == at {
				break
			}
			at = up
		}
	}
	return nil, fmt.Errorf("no results of the job %s: --failed-of needs a job of this issue", id)
}
