package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// gcDir is the folder of the runner in the repository clone. Git does not
// see it, so it stays between jobs and the next build is fast.
const gcDir = ".gc"

type runner struct {
	out   io.Writer
	start time.Time
	root  string // the repository
	dir   string // results
	tools string
	place int
	lanes int

	plan    *testplan.Plan
	devs    []*device
	slim    slimmer // the background services of the Simulators
	maestro string  // the program
	java    string  // JAVA_HOME ("": the java in PATH)
	app     string  // the .app
	runfile string  // the .xctestrun

	mu    sync.Mutex // out, res
	res   testplan.Results
	tests bool // a test started
}

func (r *runner) say(f string, a ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Fprintf(r.out, "[t+%5ds] %s\n", int(time.Since(r.start).Seconds()), fmt.Sprintf(f, a...))
}

// note says a line and puts it in the report.
func (r *runner) note(f string, a ...any) {
	r.say(f, a...)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.res.Notes = append(r.res.Notes, fmt.Sprintf(f, a...))
}

func (r *runner) logPath(name string) string { return filepath.Join(r.dir, "logs", name) }

// all does the work and gives the exit code.
func (r *runner) all(ctx context.Context, planPath string, sel []testplan.Sel) int {
	stop := func(code int, err error) int {
		r.res.Error = err.Error()
		r.say("STOP: %v", err)
		return code
	}
	if err := os.MkdirAll(filepath.Join(r.dir, "logs"), 0o755); err != nil {
		return stop(testplan.ExitBuild, err)
	}
	p, err := testplan.Load(r.root, planPath)
	if err != nil {
		return stop(testplan.ExitPlan, err)
	}
	r.plan = p
	items, err := p.Items(sel)
	if err != nil {
		return stop(testplan.ExitPlan, err)
	}
	if r.res.BuildOnly {
		return r.buildOnly(ctx, planPath, stop)
	}
	for _, it := range items {
		r.res.Items = append(r.res.Items, testplan.ItemResult{Entry: it.Entry.Name, Kind: it.Entry.Kind(), Device: it.Device,
			Scenarios: it.Entry.Scenarios, State: testplan.NotRun, Reason: "the run stopped before this test"})
	}
	var names []string
	for _, n := range p.DeviceNames() {
		if slices.ContainsFunc(items, func(it testplan.Item) bool { return it.Device == n }) {
			names = append(names, n)
		}
	}
	r.say("PLAN %s: %d tests on %s; place %d in this VM, %d device(s) at the same time", planPath, len(items), strings.Join(names, " and "), r.place, min(r.lanes, len(names)))
	if err := r.hide(); err != nil {
		return stop(testplan.ExitBuild, err)
	}
	r.slim = newSlimmer(p.Services)
	if err := r.findDevices(ctx, names); err != nil {
		var te *toolError
		if errors.As(err, &te) {
			return stop(testplan.ExitNoSimulator, err)
		}
		return stop(testplan.ExitPlan, err)
	}
	defer r.off()

	// The Simulators start during prepare and the build: their first start
	// takes minutes. With one lane, only one Simulator is on at a time: the
	// first one starts here, and each other lane starts its own.
	together := r.lanes >= len(r.devs)
	early := r.devs
	if !together {
		early = r.devs[:r.lanes]
	}
	boots := map[*device]chan error{}
	bootCtx, stopBoots := context.WithCancel(ctx)
	var booting sync.WaitGroup
	defer func() { stopBoots(); booting.Wait() }() // before off
	for _, d := range early {
		c := make(chan error, 1)
		boots[d] = c
		booting.Go(func() { c <- r.boot(bootCtx, d) })
	}
	bctx, cancel := context.WithCancel(ctx)
	defer cancel()
	needMaestro := slices.ContainsFunc(items, func(it testplan.Item) bool { return it.Entry.Kind() == "maestro" })
	if err := r.build(bctx, needMaestro); err != nil {
		if ctx.Err() != nil {
			return stop(testplan.ExitNotRun, errors.New("the job was stopped"))
		}
		var te *toolError
		if errors.As(err, &te) {
			return stop(testplan.ExitNoSimulator, err)
		}
		return stop(testplan.ExitBuild, err)
	}
	if together {
		for _, d := range r.devs {
			if err := <-boots[d]; err != nil {
				if ctx.Err() != nil {
					return stop(testplan.ExitNotRun, errors.New("the job was stopped"))
				}
				return stop(testplan.ExitNoSimulator, err)
			}
		}
	}

	var wg sync.WaitGroup
	free := make(chan struct{}, r.lanes)
	var first error // the start error of the first lane, before any test
	for _, d := range r.devs {
		var mine []int
		for i, it := range items {
			if it.Device == d.name {
				mine = append(mine, i)
			}
		}
		free <- struct{}{}
		wg.Go(func() {
			defer func() { <-free }()
			if !together {
				var err error
				if c := boots[d]; c != nil {
					err = <-c
				} else {
					err = r.boot(ctx, d)
				}
				if err != nil {
					r.mu.Lock()
					if !r.tests && first == nil {
						first = err
					}
					for _, i := range mine {
						r.res.Items[i].Reason = err.Error()
					}
					r.mu.Unlock()
					return
				}
				defer r.off(d)
			}
			r.lane(ctx, d, items, mine)
		})
	}
	wg.Wait()
	switch {
	case ctx.Err() != nil:
		return stop(testplan.ExitNotRun, errors.New("the job was stopped"))
	case first != nil && !r.tests:
		return stop(testplan.ExitNoSimulator, first)
	}
	return r.res.ExitCode()
}

// buildOnly does prepare, the checks and the build. The Simulators are only
// the destinations of the build, the same as for the tests, so the next run
// uses this build again. None of them starts.
func (r *runner) buildOnly(ctx context.Context, planPath string, stop func(int, error) int) int {
	r.say("BUILD ONLY %s: no test runs; place %d in this VM", planPath, r.place)
	if err := r.hide(); err != nil {
		return stop(testplan.ExitBuild, err)
	}
	var te *toolError
	if err := r.findDevices(ctx, r.plan.DeviceNames()); err != nil {
		if errors.As(err, &te) {
			return stop(testplan.ExitNoSimulator, err)
		}
		return stop(testplan.ExitPlan, err)
	}
	if err := r.build(ctx, false); err != nil {
		if ctx.Err() != nil {
			return stop(testplan.ExitNotRun, errors.New("the job was stopped"))
		}
		return stop(testplan.ExitBuild, err)
	}
	return r.res.ExitCode()
}

// hide makes the folder of the runner in the clone, unseen by git.
func (r *runner) hide() error {
	if err := os.MkdirAll(filepath.Join(r.root, gcDir, "flows"), 0o755); err != nil {
		return err
	}
	ex := filepath.Join(r.root, ".git", "info", "exclude")
	b, _ := os.ReadFile(ex)
	if slices.Contains(strings.Split(string(b), "\n"), "/"+gcDir+"/") {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(ex), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(ex, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "\n/%s/\n", gcDir)
	return err
}

// off shuts down the Simulators (all, or ds), also after a cancel.
func (r *runner) off(ds ...*device) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if len(ds) == 0 {
		ds = r.devs
	}
	var wg sync.WaitGroup
	for _, d := range ds {
		wg.Go(func() { r.shutdown(ctx, d) })
	}
	wg.Wait()
}

// step runs a shell command of the plan.
func (r *runner) step(ctx context.Context, kind, name, cmd string, limit time.Duration, env ...string) testplan.StepResult {
	t := time.Now()
	log := kind + ".txt"
	if kind == "check" {
		log = "check-" + slug(name) + ".txt"
	}
	s := testplan.StepResult{Name: name, Kind: kind, State: testplan.Passed, Log: "logs/" + log}
	_, code, err := r.do(ctx, command{name: "/bin/bash", args: []string{"-c", cmd}, env: env, log: r.logPath(log), limit: limit})
	s.Seconds = time.Since(t).Round(100 * time.Millisecond).Seconds()
	if err != nil || code != 0 {
		s.State = testplan.Failed
		s.Reason = firstErrors(r.logPath(log))
		if err != nil {
			s.Reason = err.Error() + ". " + s.Reason
		} else {
			s.Reason = fmt.Sprintf("exit %d. %s", code, s.Reason)
		}
	}
	r.mu.Lock()
	r.res.Steps = append(r.res.Steps, s)
	r.mu.Unlock()
	r.say("%s %s (%.0f s)%s", strings.ToUpper(s.State), strings.TrimSpace(kind+" "+name), s.Seconds, ifText(s.Reason != "", ": "+oneLine(s.Reason, 600)))
	return s
}

func ifText(b bool, s string) string {
	if b {
		return s
	}
	return ""
}

// firstErrors gives the first compiler errors of a log, or its end.
func firstErrors(path string) string {
	ls := lines(path)
	var out []string
	for _, l := range ls {
		if strings.Contains(l, "error:") && !slices.Contains(out, strings.TrimSpace(l)) {
			out = append(out, strings.TrimSpace(l))
			if len(out) == 5 {
				break
			}
		}
	}
	if len(out) == 0 {
		out = ls[max(0, len(ls)-5):]
	}
	return strings.Join(out, "\n")
}

// build runs prepare, the checks and the build, and finds the app and the
// test run file. An error stops the job; a failed check does not.
func (r *runner) build(ctx context.Context, needMaestro bool) error {
	dd := filepath.Join(r.root, gcDir, "DerivedData")
	args := []string{"-derivedDataPath", dd}
	for _, d := range r.devs {
		args = append(args, "-destination", "id="+d.udid)
	}
	env := []string{"GC_DERIVED_DATA=" + dd, "GC_XCODEBUILD_ARGS=" + strings.Join(args, " ")}
	if r.plan.Prepare != "" {
		if s := r.step(ctx, "prepare", "", r.plan.Prepare, 30*time.Minute, env...); s.State != testplan.Passed {
			return fmt.Errorf("prepare failed: %s", s.Reason)
		}
	}
	tools := make(chan error, 1)
	go func() {
		if !needMaestro {
			tools <- nil
			return
		}
		tools <- r.findMaestro(ctx)
	}()
	for _, c := range r.plan.Checks {
		r.step(ctx, "check", c.Name, c.Run, 30*time.Minute, env...)
	}
	s := r.step(ctx, "build", "", r.plan.Build, 90*time.Minute, env...)
	terr := <-tools
	if s.State != testplan.Passed {
		return fmt.Errorf("the build failed: %s", s.Reason)
	}
	if terr != nil {
		return &toolError{terr}
	}
	return r.findProducts(ctx, filepath.Join(dd, "Build", "Products"))
}

// findProducts finds the .app with the bundle ID of the plan and the
// .xctestrun file.
func (r *runner) findProducts(ctx context.Context, products string) error {
	apps, _ := filepath.Glob(filepath.Join(products, "*-iphonesimulator", "*.app"))
	for _, a := range apps {
		out, code, err := r.do(ctx, command{name: "plutil", args: []string{"-extract", "CFBundleIdentifier", "raw", "-o", "-", filepath.Join(a, "Info.plist")}})
		if err == nil && code == 0 && strings.TrimSpace(out) == r.plan.App {
			r.app = a
			break
		}
	}
	if r.app == "" {
		return fmt.Errorf("the build made no Simulator app with the bundle ID %s in $GC_DERIVED_DATA (found: %s)", r.plan.App, baseNames(apps))
	}
	if !slices.ContainsFunc(r.plan.Tests, func(e testplan.Entry) bool { return e.Kind() == "xctest" }) {
		return nil
	}
	runs, _ := filepath.Glob(filepath.Join(products, "*.xctestrun"))
	if r.plan.XCTestRun != "" {
		runs = slices.DeleteFunc(runs, func(p string) bool { return filepath.Base(p) != r.plan.XCTestRun })
	}
	switch len(runs) {
	case 0:
		return fmt.Errorf("the build made no .xctestrun file %s in $GC_DERIVED_DATA (use \"xcodebuild build-for-testing\")", r.plan.XCTestRun)
	case 1:
		r.runfile = runs[0]
		return nil
	}
	return fmt.Errorf("the build made more than one .xctestrun file (%s); name one in the plan with xctestrun", baseNames(runs))
}

func baseNames(ps []string) string {
	var out []string
	for _, p := range ps {
		out = append(out, filepath.Base(p))
	}
	sort.Strings(out)
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, ", ")
}

// finish writes the results and the report.
func (r *runner) finish(code int) {
	r.res.Ended, r.res.Exit = time.Now().UTC(), code
	if r.dir == "" {
		return
	}
	r.trim()
	b, _ := json.MarshalIndent(&r.res, "", "  ")
	for name, data := range map[string][]byte{"results.json": append(b, '\n'), "summary.txt": []byte(r.res.Summary()), "report.html": r.report()} {
		if err := os.WriteFile(filepath.Join(r.dir, name), data, 0o644); err != nil {
			r.say("write %s: %v", name, err)
		}
	}
	fmt.Fprint(r.out, "\n", r.res.Summary())
}

// maxResults is the size limit of the results folder. The broker takes 512 MB
// at most, and a job above that limit loses its result.
var maxResults int64 = 400 << 20

// trim keeps the results folder below maxResults: it deletes the result
// bundles, then the logs of the tools, then the films that were not made
// smaller. The other videos and the pictures stay.
func (r *runner) trim() {
	for _, pat := range []string{"failures/*.xcresult", "logs/maestro-*/*", "videos/*.mov"} {
		if folderSize(r.dir) <= maxResults {
			return
		}
		ps, _ := filepath.Glob(filepath.Join(r.dir, pat))
		for _, p := range ps {
			_ = os.RemoveAll(p)
		}
		if len(ps) > 0 {
			r.note("the results were too big: the runner deleted %s", pat)
		}
	}
}

func folderSize(dir string) (n int64) {
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if rs := []rune(s); len(rs) > n {
		return string(rs[:n]) + "..."
	}
	return s
}

// slug makes a file name from a test name.
func slug(s string) string {
	var b strings.Builder
	dash := true
	for _, c := range strings.TrimSuffix(strings.TrimSuffix(s, ".yaml"), ".yml") {
		switch {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_':
			b.WriteRune(c)
			dash = false
		case !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 80 {
		out = strings.Trim(out[len(out)-80:], "-")
	}
	return orText(out, "test")
}

func orText(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
