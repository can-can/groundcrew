package testplan

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// States of an item, a method, a check and a scenario.
const (
	Passed = "passed"
	Failed = "failed"
	// NotRun: there is no result. It is never shown as passed.
	NotRun = "not_run"
	// Skipped: the test skipped itself (XCTSkip). Only a method has it.
	Skipped = "skipped"
)

// Exit codes of the runner.
const (
	ExitPassed      = 0
	ExitFailed      = 1  // a test or a check failed
	ExitPlan        = 2  // the plan has an error
	ExitBuild       = 3  // prepare or the build failed
	ExitNotRun      = 4  // no failure, but a tool fault left tests not run
	ExitNoSimulator = 75 // a Simulator did not start before the first test
)

// Results is results.json.
type Results struct {
	Version int    `json:"version"`
	Job     string `json:"job,omitempty"`
	Plan    string `json:"plan"`
	Commit  string `json:"commit,omitempty"`
	// Dirty: the job had changes with no commit. Partial: a part of the plan.
	Dirty   bool `json:"dirty,omitempty"`
	Partial bool `json:"partial,omitempty"`
	// BuildOnly: prepare, the checks and the build, with no Simulator and no test.
	BuildOnly bool   `json:"build_only,omitempty"`
	Host      string `json:"host,omitempty"`
	// Place is the number of the plan among the plans that run in the VM.
	Place   int            `json:"place"`
	Started time.Time      `json:"started"`
	Ended   time.Time      `json:"ended"`
	Error   string         `json:"error,omitempty"` // why the run stopped early
	Exit    int            `json:"exit"`
	Devices []DeviceResult `json:"devices"`
	Steps   []StepResult   `json:"steps"` // prepare, checks and build
	Items   []ItemResult   `json:"items"`
	Notes   []string       `json:"notes,omitempty"`
}

// DeviceResult tells the exact Simulator that a device of the plan was.
type DeviceResult struct {
	Name  string `json:"name"`
	Model string `json:"model"`
	IOS   string `json:"ios"`
	// ServicesOff is the number of background services of iOS that the runner
	// turned off (0: the Simulator is as Apple makes it).
	ServicesOff int `json:"services_off"`
}

// StepResult is prepare, a check or the build.
type StepResult struct {
	Name    string  `json:"name"`
	Kind    string  `json:"kind"` // prepare, check, build
	State   string  `json:"state"`
	Seconds float64 `json:"seconds"`
	Reason  string  `json:"reason,omitempty"`
	Log     string  `json:"log,omitempty"`
}

// ItemResult is one entry on one device.
type ItemResult struct {
	Entry     string         `json:"entry"`
	Kind      string         `json:"kind"`
	Device    string         `json:"device"`
	Scenarios []string       `json:"scenarios,omitempty"`
	State     string         `json:"state"`
	Seconds   float64        `json:"seconds"`
	Reason    string         `json:"reason,omitempty"`
	Methods   []MethodResult `json:"methods,omitempty"`
	Video     string         `json:"video,omitempty"`
	Shots     []string       `json:"shots,omitempty"`
	Picture   string         `json:"picture,omitempty"` // at the failure
	Log       string         `json:"log,omitempty"`
	// Repaired: a tool stopped, and the runner ran this test one more time.
	Repaired bool `json:"repaired,omitempty"`
}

// MethodResult is one test method of an XCTest entry.
type MethodResult struct {
	ID      string  `json:"id"` // Target/Class/method
	State   string  `json:"state"`
	Seconds float64 `json:"seconds"`
	Reason  string  `json:"reason,omitempty"`
}

// Count gives the number of items in each state.
func (r *Results) Count() (passed, failed, notRun int) {
	for _, it := range r.Items {
		switch it.State {
		case Passed:
			passed++
		case Failed:
			failed++
		default:
			notRun++
		}
	}
	return
}

// ExitCode is the exit code of a run that came to its tests.
func (r *Results) ExitCode() int {
	_, failed, notRun := r.Count()
	for _, s := range r.Steps {
		if s.State == Failed {
			failed++
		}
	}
	switch {
	case failed > 0:
		return ExitFailed
	case notRun > 0 || len(r.Items) == 0 && !r.BuildOnly:
		return ExitNotRun
	}
	return ExitPassed
}

// NotEvidence tells why the run is not evidence for the owner ("": it is).
func (r *Results) NotEvidence() string {
	var why []string
	if r.Dirty {
		why = append(why, "changes without a commit")
	}
	if r.Partial {
		why = append(why, "partial run")
	}
	if r.BuildOnly {
		why = append(why, "no test ran")
	}
	return strings.Join(why, ", ")
}

// BuildWord is the result of a run with BuildOnly.
func (r *Results) BuildWord() string {
	switch r.Exit {
	case ExitPassed:
		return "passed"
	case ExitNotRun:
		return "stopped"
	}
	return "failed"
}

// Scenario is the result of one scenario of the feature file.
type Scenario struct {
	Name  string
	State string
	Items []*ItemResult
}

// Scenarios groups the items by scenario, in the order of the plan. Items
// with no scenario come after them, under their own name. A scenario fails if
// one item fails, and it is "not run" if an item did not run.
func (r *Results) Scenarios() []Scenario {
	var out []Scenario
	add := func(name string, it *ItemResult) {
		i := slices.IndexFunc(out, func(s Scenario) bool { return s.Name == name })
		if i < 0 {
			out = append(out, Scenario{Name: name, State: Passed})
			i = len(out) - 1
		}
		s := &out[i]
		s.Items = append(s.Items, it)
		switch {
		case it.State == Failed:
			s.State = Failed
		case it.State != Passed && s.State != Failed:
			s.State = NotRun
		}
	}
	for i := range r.Items {
		for _, n := range r.Items[i].Scenarios {
			add(n, &r.Items[i])
		}
	}
	for i := range r.Items {
		if len(r.Items[i].Scenarios) == 0 {
			add(r.Items[i].Entry, &r.Items[i])
		}
	}
	return out
}

// maxSummary is the limit of Summary in bytes: it goes into the wake-up.
const maxSummary = 3000

// Summary is the short text for the agent: the totals and what failed.
func (r *Results) Summary() string {
	var b strings.Builder
	p, f, n := r.Count()
	kind := "Full run"
	if r.Partial {
		kind = "Partial run"
	}
	if r.BuildOnly {
		fmt.Fprintf(&b, "Build only of %s: %s. No test ran.\n", r.Plan, r.BuildWord())
	} else {
		fmt.Fprintf(&b, "%s of %s: %d passed, %d failed, %d not run (a test on one device counts as one).\n", kind, r.Plan, p, f, n)
	}
	if w := r.NotEvidence(); w != "" {
		fmt.Fprintf(&b, "Not evidence: %s.\n", w)
	}
	if r.Error != "" {
		fmt.Fprintf(&b, "The run stopped: %s\n", oneLine(r.Error, 400))
	}
	for _, s := range r.Steps {
		if s.State != Passed {
			fmt.Fprintf(&b, "%s %s: %s. %s\n", s.Kind, s.Name, strings.ReplaceAll(s.State, "_", " "), oneLine(s.Reason, 300))
		}
	}
	for _, state := range []string{Failed, NotRun} {
		for _, it := range r.Items {
			if it.State != state {
				continue
			}
			line := fmt.Sprintf("%s on %s: %s. %s\n", strings.ReplaceAll(state, "_", " "), it.Device, it.Entry, oneLine(it.Reason, 200))
			for _, m := range it.Methods {
				if m.State == Failed {
					line += fmt.Sprintf("  %s: %s\n", m.ID, oneLine(m.Reason, 200))
				}
			}
			if b.Len()+len(line) > maxSummary-60 {
				b.WriteString("More tests are in results.json.\n")
				return b.String()
			}
			b.WriteString(line)
		}
	}
	return b.String()
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// FailedSel selects what failed or did not run: the failed methods of an
// XCTest entry, and all of an entry that has no method result.
func (r *Results) FailedSel() []Sel {
	var out []Sel
	for _, it := range r.Items {
		if it.State == Passed {
			continue
		}
		s := Sel{Entry: it.Entry, Device: it.Device}
		whole := it.State != Failed
		for _, m := range it.Methods {
			if m.State == Failed || m.State == NotRun {
				s.Methods = append(s.Methods, m.ID)
			}
		}
		if whole {
			s.Methods = nil
		}
		out = append(out, s)
	}
	return out
}

// ReadResults reads a results.json file.
func ReadResults(path string) (*Results, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Results
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &r, nil
}
