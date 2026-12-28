package broker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// The broker counts the failures of each test of a test plan, for each run key
// (issue). Two rules use the counts:
//
//   - The full plan waits until the tests that failed pass. A full run costs the
//     most time of a Mac, and with a test that is known to fail its result is
//     known too.
//   - After MaxTestTries failures in a row, no run of the test starts until a
//     person answers on the issue. One more try of the same agent seldom finds
//     the cause then.

// MaxTestTries is the number of failures in a row that stops a test.
const MaxTestTries = 3

// triesKept is the time after which the broker forgets the counts of a plan.
const triesKept = 30 * 24 * time.Hour

// maxTestResults is the most bytes of results.json that the broker reads.
const maxTestResults = 8 << 20

// planRef names a test plan of a run key.
type planRef struct {
	Owner string `json:"owner"` // run key ID
	Repo  string `json:"repo"`
	Plan  string `json:"plan"`
}

// testRef names a test: a method of an XCTest entry, or an entry (a Maestro
// flow, or an entry that failed with no failed method), on one device.
type testRef struct {
	Entry  string `json:"entry"`
	Device string `json:"device"`
	Method string `json:"method,omitempty"` // Target/Class/method
}

func (r testRef) String() string {
	if r.Method != "" {
		return r.Method + " on " + r.Device
	}
	return r.Entry + " on " + r.Device
}

// testTry is a test that failed and did not pass since.
type testTry struct {
	// Fails is the number of failures in a row. It is 0 after the answer of a
	// person: the test did not pass, but it has new tries.
	Fails int       `json:"fails"`
	Job   string    `json:"job"` // the last job in which it failed
	At    time.Time `json:"at"`  // the end of that job
}

type planTries map[testRef]testTry

// savedTry is one testTry in state.json.
type savedTry struct {
	planRef
	testRef
	testTry
}

func planOf(owner string, sp JobSpec) planRef {
	return planRef{Owner: owner, Repo: sp.Repo, Plan: filepath.Clean(sp.Test.Plan)}
}

// runs reports if a job with this test plan runs the test r.
func (ts *TestSpec) runs(r testRef) bool {
	if ts.BuildOnly {
		return false
	}
	return len(ts.Select) == 0 || slices.ContainsFunc(ts.Select, func(s testplan.Sel) bool {
		return s.Entry == r.Entry && (s.Device == "" || s.Device == r.Device) &&
			(len(s.Methods) == 0 || r.Method == "" || slices.Contains(s.Methods, r.Method))
	})
}

// full reports if a job with this test plan runs all its tests.
func (ts *TestSpec) full() bool { return !ts.BuildOnly && len(ts.Select) == 0 }

// readTestResults reads the results of a test plan in the results folder dir (nil:
// there are none).
func readTestResults(dir *os.Root) *testplan.Results {
	f, err := openRegular(dir, "artifacts/test/results.json")
	if err != nil {
		return nil
	}
	defer f.Close()
	var r testplan.Results
	if json.NewDecoder(io.LimitReader(f, maxTestResults)).Decode(&r) != nil {
		return nil
	}
	return &r
}

// after gives the counts after a job with the results r. A full run forgets the
// tests that are not in the plan now.
func (p planTries) after(r *testplan.Results, job string, at time.Time) planTries {
	next := planTries{}
	if r.Partial {
		maps.Copy(next, p)
	}
	failed := func(t testRef) { next[t] = testTry{Fails: p[t].Fails + 1, Job: job, At: at} }
	for _, it := range r.Items {
		one := testRef{Entry: it.Entry, Device: it.Device}
		if it.State != testplan.Passed && it.State != testplan.Failed {
			// Not run is no result: all that is known about the entry stays.
			for t, v := range p {
				if t.Entry == it.Entry && t.Device == it.Device {
					next[t] = v
				}
			}
			continue
		}
		named := false
		for _, m := range it.Methods {
			t := testRef{Entry: it.Entry, Device: it.Device, Method: m.ID}
			switch m.State {
			case testplan.Failed:
				failed(t)
				named = true
			case testplan.NotRun:
				if v, ok := p[t]; ok {
					next[t] = v
				}
			default:
				delete(next, t)
			}
		}
		if it.State == testplan.Failed && !named {
			failed(one)
		} else if it.State == testplan.Passed {
			delete(next, one)
		}
	}
	return next
}

// noteTests counts the results of a job, and tells the agent the next step in
// Job.Next. The results are nil when no test ran. Holds s.mu.
func (s *JobService) noteTests(jr *jobRun, r *testplan.Results) {
	if r == nil || r.BuildOnly || len(r.Items) == 0 || jr.only != "" {
		return
	}
	ref, now := planOf(jr.owner, jr.spec), time.Now().UTC()
	tries := s.tries[ref].after(r, jr.job.ID, now)
	if len(tries) == 0 {
		delete(s.tries, ref)
		if r.Partial && r.Exit == testplan.ExitPassed {
			jr.job.Next = "all the tests of this plan that failed before pass now. Run the full plan one time on the final commit: that run is the evidence."
		}
		return
	}
	s.tries[ref] = tries
	var mine, stopped, close []testRef
	for _, t := range tries.sorted() {
		if v := tries[t]; v.Job == jr.job.ID {
			mine = append(mine, t)
			switch {
			case v.Fails >= MaxTestTries && s.canStop(jr.grant.Key):
				stopped = append(stopped, t)
			case v.Fails > 1 && s.canStop(jr.grant.Key):
				close = append(close, t)
			}
		}
	}
	switch {
	case len(stopped) > 0:
		jr.job.Next = stoppedText(stopped) + " " + askText
	case len(mine) > 0:
		jr.job.Next = fmt.Sprintf("find the cause, correct it, then run only what failed: macos-run test -C <repo> %s --failed-of %s. The broker refuses the full plan until these tests pass.",
			jr.spec.Test.Plan, jr.job.ID)
		if len(close) > 0 {
			jr.job.Next += fmt.Sprintf(" Failed %d times in a row: %s. After %d failures the broker takes no more runs of a test until a person answers on the issue.",
				tries[close[0]].Fails, names(close), MaxTestTries)
		}
	default:
		jr.job.Next = "these tests failed before and did not pass since: " + names(tries.sorted()) + ". Run them before the full plan."
	}
}

var askText = fmt.Sprintf("Do not try again, and do not rename or remove the test. Write a comment on the issue for the owner: what the test shows (with the picture from failures/), what you tried, and what you think the cause is (the app, the test or a slow Mac). Then end your turn. When a person answers on the issue, you have %d new tries.", MaxTestTries)

func stoppedText(ts []testRef) string {
	return fmt.Sprintf("failed %d times in a row: %s. The broker takes no more runs of a test after %d failures.", MaxTestTries, names(ts), MaxTestTries)
}

// names gives the tests as text, three at most.
func names(ts []testRef) string {
	var out []string
	for _, t := range ts[:min(len(ts), 3)] {
		out = append(out, safetext.Cut(cleanWakeText(t.String()), 120))
	}
	s := strings.Join(out, ", ")
	if n := len(ts) - 3; n > 0 {
		s += fmt.Sprintf(" and %d more", n)
	}
	return s
}

// sorted gives the tests, those with the most failures first.
func (p planTries) sorted() []testRef {
	return slices.SortedFunc(maps.Keys(p), func(a, b testRef) int {
		if d := p[b].Fails - p[a].Fails; d != 0 {
			return d
		}
		return strings.Compare(a.String(), b.String())
	})
}

// canStop reports if there is a person who can answer: the platform of k can
// wake the agent and read replies on the task.
func (s *JobService) canStop(k key.Key) bool {
	return s.wakesUp(k) && s.Platforms.Can(k, adapter.CapHumanReply)
}

// stoppedFor gives the tests of the job that failed too often, and the time of
// the last failure of them. Holds s.mu.
func (s *JobService) stoppedFor(g JobGrant, sp JobSpec) (ts []testRef, last time.Time) {
	if sp.Test == nil || !s.canStop(g.Key) {
		return nil, last
	}
	tries := s.tries[planOf(g.Key.ID(), sp)]
	for _, t := range tries.sorted() {
		if v := tries[t]; v.Fails >= MaxTestTries && sp.Test.runs(t) {
			ts = append(ts, t)
			if v.At.After(last) {
				last = v.At
			}
		}
	}
	return ts, last
}

// askPerson gives the tests of the job new tries when a person answered on the
// task after the last failure. It must run without s.mu: it asks the platform.
func (s *JobService) askPerson(tok string, sp JobSpec) error {
	s.mu.Lock()
	g, err := s.grant(tok)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	ts, last := s.stoppedFor(g, sp)
	s.mu.Unlock()
	if len(ts) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ok, err := s.Platforms.Of(g.Key).PersonReplied(ctx, g.Key, last)
	if err != nil {
		log.Printf("macOS jobs: read the comments of issue %s: %v", g.Key.TaskID, err)
		return jobErr(409, "%s The broker could not read the comments of the issue to find an answer. If a person answered, send the job again in some minutes.", stoppedText(ts))
	}
	if !ok {
		return jobErr(409, "%s %s", stoppedText(ts), askText)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tries := s.tries[planOf(g.Key.ID(), sp)]
	for _, t := range ts {
		if v, ok := tries[t]; ok && !v.At.After(last) {
			v.Fails = 0
			tries[t] = v
		}
	}
	log.Printf("macOS jobs: a person answered on issue %s: new tries for %s", g.Key.TaskID, names(ts))
	s.save()
	return nil
}

// checkFull refuses the full plan while a test of it is known to fail. Holds s.mu.
func (s *JobService) checkFull(owner string, sp JobSpec) error {
	if sp.Test == nil || !sp.Test.full() || sp.Test.FullBecause != "" {
		return nil
	}
	tries := s.tries[planOf(owner, sp)]
	if len(tries) == 0 {
		return nil
	}
	var jobs []string
	for _, t := range tries.sorted() {
		if id := tries[t].Job; !slices.Contains(jobs, id) {
			jobs = append(jobs, id)
		}
	}
	how := "--failed-of " + jobs[0]
	if len(jobs) > 1 {
		how += " (then the same with " + strings.Join(jobs[1:min(len(jobs), 4)], ", ") + "), or --only NAME for each test"
	}
	return jobErr(409, "the full plan waits, because these tests failed and did not pass since: %s. Correct the cause, then run only them: macos-run test -C <repo> %s %s. When they pass, run the full plan one time. If such a test is not in the plan now, or if you must have a full run for a different reason, add --full-because \"REASON\".",
		names(tries.sorted()), sp.Test.Plan, how)
}

// savedTries gives the counts for state.json, without the old ones. Holds s.mu.
func (s *JobService) savedTries() []savedTry {
	var out []savedTry
	for ref, tries := range s.tries {
		old := true
		for _, v := range tries {
			old = old && time.Since(v.At) > triesKept
		}
		if old {
			delete(s.tries, ref)
			continue
		}
		for _, t := range tries.sorted() {
			out = append(out, savedTry{ref, t, tries[t]})
		}
	}
	slices.SortStableFunc(out, func(a, b savedTry) int {
		return strings.Compare(a.Owner+"\x00"+a.Repo+"\x00"+a.planRef.Plan, b.Owner+"\x00"+b.Repo+"\x00"+b.planRef.Plan)
	})
	return out
}

func (s *JobService) loadTries(saved []savedTry) {
	for _, v := range saved {
		if s.tries[v.planRef] == nil {
			s.tries[v.planRef] = planTries{}
		}
		s.tries[v.planRef][v.testRef] = v.testTry
	}
}
