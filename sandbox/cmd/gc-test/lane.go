package main

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// lane runs the tests mine (indexes of items) on one Simulator, one after the
// other: XCTest first, then Maestro, because the two tools must not use one
// Simulator at the same time. A failed test does not stop the others.
func (r *runner) lane(ctx context.Context, d *device, items []testplan.Item, mine []int) {
	t := time.Now()
	r.mu.Lock()
	r.tests = true
	r.mu.Unlock()
	r.clean(ctx, d)
	var units, flows []int
	for _, i := range mine {
		if items[i].Entry.Kind() == "xctest" {
			units = append(units, i)
		} else {
			flows = append(flows, i)
		}
	}
	alive := true
	if len(units) > 0 {
		alive = r.xctests(ctx, d, items, units)
	}
	if len(flows) > 0 && alive && ctx.Err() == nil {
		if _, err := r.xcrun(ctx, 5*time.Minute, "simctl", "install", d.udid, r.app); err != nil && ctx.Err() == nil {
			if alive = r.restart(ctx, d, "the app was not installed: "+oneLine(err.Error(), 200)); alive {
				_, err = r.xcrun(ctx, 5*time.Minute, "simctl", "install", d.udid, r.app)
			}
			if err != nil {
				alive = false
				for _, i := range flows {
					r.res.Items[i].Reason = "the app was not installed on the Simulator: " + oneLine(err.Error(), 300)
				}
			}
		}
	}
	for _, i := range flows {
		if ctx.Err() != nil {
			return
		}
		if !alive {
			if strings.HasPrefix(r.res.Items[i].Reason, "the run stopped") {
				r.res.Items[i].Reason = "the Simulator stopped and did not start again"
			}
			continue
		}
		alive = r.flow(ctx, d, &items[i], &r.res.Items[i])
	}
	r.say("%s is done in %s", d.name, time.Since(t).Round(time.Second))
}

// restart starts the Simulator again after a fault of a tool.
func (r *runner) restart(ctx context.Context, d *device, why string) bool {
	if ctx.Err() != nil {
		return false
	}
	r.note("%s: %s. The runner starts the Simulator again", d.name, why)
	r.shutdown(ctx, d)
	if err := r.boot(ctx, d); err != nil {
		r.note("%s: %v", d.name, err)
		return false
	}
	return true
}

func (r *runner) told(it *testplan.ItemResult) {
	word := map[string]string{testplan.Passed: "PASS", testplan.Failed: "FAIL"}[it.State]
	r.say("%-7s %-7s %s (%.0f s)%s", orText(word, "NOT RUN"), it.Device, it.Entry, it.Seconds, ifText(it.State != testplan.Passed, ": "+oneLine(it.Reason, 300)))
}

// xctests runs the XCTest entries of one device in one xcodebuild. It reports
// if the Simulator is good for more tests.
func (r *runner) xctests(ctx context.Context, d *device, items []testplan.Item, idx []int) bool {
	alive := true
	items = slices.Clone(items)
	left := idx
	keep := map[int][]testplan.MethodResult{} // the good results of an entry that runs again in part
	for try := 1; try <= 2 && len(left) > 0 && ctx.Err() == nil; try++ {
		if try == 2 {
			// A tool fault left tests with no result: only these run again, once.
			if alive = r.restart(ctx, d, fmt.Sprintf("a tool fault in %d XCTest entries", len(left))); !alive {
				break
			}
			for _, i := range left {
				r.res.Items[i].Repaired = true
			}
		}
		left = r.xcodebuild(ctx, d, items, left, try)
		if try == 2 {
			break
		}
		for _, i := range idx {
			var again []string
			var good []testplan.MethodResult
			for _, m := range r.res.Items[i].Methods {
				if m.State == testplan.Failed && launchFaults.MatchString(m.Reason) {
					again = append(again, m.ID)
				} else {
					good = append(good, m)
				}
			}
			if len(again) > 0 && !slices.Contains(left, i) {
				items[i].Methods, keep[i] = again, good
				left = append(left, i)
			}
		}
	}
	for i, good := range keep {
		if it := &r.res.Items[i]; it.Repaired && len(good) > 0 {
			for _, m := range good {
				it.Seconds += m.Seconds
			}
			it.Methods = append(good, it.Methods...)
			if it.State != testplan.NotRun {
				it.State, it.Reason = judge(it.Methods)
			}
		}
		if it := &r.res.Items[i]; it.State == testplan.Passed {
			it.Picture = ""
		}
	}
	for _, i := range idx {
		r.told(&r.res.Items[i])
	}
	return alive
}

// launchFaults are the texts of XCTest when Xcode did not start the app in
// its time limit. The test did no step. (An app that hangs at its start gives
// the same text again at the second try, and then the test fails.)
var launchFaults = regexp.MustCompile(`Timed out while launching application via Xcode|Timed out while enabling automation mode|Failed to initialize for UI testing`)

// xcodebuild runs entries and fills their results. It gives the entries that
// have no result because of a tool.
func (r *runner) xcodebuild(ctx context.Context, d *device, items []testplan.Item, idx []int, try int) (left []int) {
	name := d.name + "-xctest"
	if try > 1 {
		name += fmt.Sprintf("-%d", try)
	}
	bundle := r.path(gcDir, "results", fmt.Sprintf("%s.xcresult", name))
	r.remove(bundle)
	args := []string{"test-without-building", "-xctestrun", r.runfile, "-destination", "id=" + d.udid,
		"-derivedDataPath", r.path(gcDir, "lanes", d.name), "-resultBundlePath", bundle,
		"-parallel-testing-enabled", "NO", "-collect-test-diagnostics", "never"}
	limit := 3 * time.Minute // the start of xcodebuild and of the test app
	seen := map[string]bool{}
	for _, i := range idx {
		limit += items[i].Entry.Limit()
		ids := items[i].Methods
		if len(ids) == 0 {
			ids = []string{items[i].Entry.XCTest}
		}
		for _, id := range ids {
			if !seen[id] {
				seen[id] = true
				args = append(args, "-only-testing:"+id)
			}
		}
	}
	log := r.logPath(name + ".txt")
	_, code, err := r.do(ctx, command{name: "xcodebuild", args: args, log: log, limit: limit})
	got := r.xcresult(ctx, bundle)
	// When xcodebuild was stopped, the bundle has no results: the log has them.
	for _, m := range logMethods(lines(log)) {
		if !slices.ContainsFunc(got, func(x testplan.MethodResult) bool { return x.ID == m.ID }) {
			got = append(got, m)
		}
	}
	why := ""
	switch {
	case ctx.Err() != nil:
		why = "the job was stopped"
	case err != nil:
		why = err.Error()
	case code != 0:
		why = fmt.Sprintf("xcodebuild ended with %d. %s", code, firstErrors(log))
	}
	pics := map[string]string{}
	for _, i := range idx {
		it := &r.res.Items[i]
		it.Log = "logs/" + name + ".txt"
		it.Methods, it.Seconds = nil, 0
		want := items[i].Methods
		for _, m := range got {
			if len(want) > 0 && !slices.Contains(want, m.ID) || !under(m.ID, items[i].Entry.XCTest) {
				continue
			}
			it.Methods = append(it.Methods, m)
			it.Seconds += m.Seconds
		}
		for _, w := range want {
			if !slices.ContainsFunc(it.Methods, func(m testplan.MethodResult) bool { return m.ID == w }) {
				it.Methods = append(it.Methods, testplan.MethodResult{ID: w, State: testplan.NotRun, Reason: "no result"})
			}
		}
		it.State, it.Reason = judge(it.Methods)
		if it.State == testplan.Passed && why != "" && err != nil {
			// xcodebuild was stopped: some methods of a class can be missing.
			if strings.Count(items[i].Entry.XCTest, "/") < 2 && len(want) == 0 {
				it.State, it.Reason = testplan.NotRun, "not all of its tests ran: "+why
			}
		}
		if it.State == testplan.NotRun && why != "" {
			it.Reason = why
		}
		if it.State == testplan.Failed {
			if len(pics) == 0 {
				pics = r.failurePictures(ctx, bundle, d)
			}
			for _, m := range it.Methods {
				if m.State == testplan.Failed && pics[m.ID] != "" {
					it.Picture = pics[m.ID]
					break
				}
			}
		}
		skipped := slices.ContainsFunc(it.Methods, func(m testplan.MethodResult) bool { return m.State == testplan.Skipped })
		if it.State == testplan.NotRun && !skipped && ctx.Err() == nil {
			left = append(left, i)
		}
	}
	return left
}

// under reports if the test id is in the entry want (Target, Target/Class or
// Target/Class/method).
func under(id, want string) bool { return id == want || strings.HasPrefix(id, want+"/") }

// judge gives the state of an entry from its methods.
func judge(ms []testplan.MethodResult) (state, reason string) {
	n := map[string]int{}
	var first *testplan.MethodResult
	for i, m := range ms {
		n[m.State]++
		if m.State == testplan.Failed && first == nil {
			first = &ms[i]
		}
	}
	switch {
	case n[testplan.Failed] > 0:
		return testplan.Failed, fmt.Sprintf("%d of %d failed. %s: %s", n[testplan.Failed], len(ms), first.ID[strings.LastIndexByte(first.ID, '/')+1:], first.Reason)
	case n[testplan.NotRun] > 0:
		return testplan.NotRun, fmt.Sprintf("%d of %d gave no result", n[testplan.NotRun], len(ms))
	case n[testplan.Passed] > 0:
		return testplan.Passed, ""
	case n[testplan.Skipped] > 0:
		return testplan.NotRun, "the test skipped itself"
	}
	return testplan.NotRun, "no result: is the name of the test correct?"
}
