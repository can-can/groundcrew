package broker

import (
	"fmt"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// The steps of the check of a Mac (MacCheck) for the page, and their texts.

const (
	sayOpen  = "Open the portal. The page Setup shows your step: "
	sayAgain = "Read the status again after some seconds."
)

// Steps gives the steps of the part macos after its question. It asks no Mac.
func (c *MacCheck) Steps() []StepView {
	if p := c.Part(); p != nil {
		return c.stepsOf(p.Name)
	}
	steps := []StepView{{ID: stepMacAdded, Who: "person", State: stepTodo,
		Say: sayOpen + "give the name of the Mac, and select the agents that can use it."}}
	for _, id := range []string{stepMacAgent, stepMacOnline, stepMacImage, stepMacFirstJob, stepMacFirstTest} {
		steps = append(steps, StepView{ID: id, Who: macWho(id), State: stepTodo})
	}
	return steps
}

// Part gives the Mac that is in the procedure of the page Setup (nil: there is no
// Mac): the first one that is not complete. When all are complete, it is one with
// a film.
func (c *MacCheck) Part() *MacPartView {
	var out *MacPartView
	for _, m := range c.macs() {
		if m.os != "" {
			continue
		}
		p := &MacPartView{Name: m.name, Film: c.kept(m.name).Test.Film}
		if !allClosed(c.stepsOf(m.name)) {
			return p
		}
		if out == nil || p.Film && !out.Film {
			out = p
		}
	}
	return out
}

// of gives the steps of the check for the page Machines.
func (c *MacCheck) of(name string) (steps []StepView, film bool) {
	if steps = c.stepsOf(name); len(steps) > 3 {
		steps = steps[3:]
	}
	return steps, c.kept(name).Test.Film
}

func macWho(id string) string {
	switch id {
	case stepMacAdded:
		return "person"
	case stepMacAgent:
		return "terminal"
	}
	return "groundcrew"
}

// stepsOf gives the steps of one Mac (nil: it is not in the list). A Linux
// machine has four of them.
func (c *MacCheck) stepsOf(name string) []StepView {
	m, ok := c.find(name)
	if !ok {
		return nil
	}
	steps := c.macSteps(m)
	if m.os == "" {
		return steps
	}
	var out []StepView
	for _, st := range steps {
		if st.ID != stepMacImage && st.ID != stepMacFirstTest {
			st.Detail, st.Say = says(m.os, st.Detail), says(m.os, st.Say)
			out = append(out, st)
		}
	}
	return out
}

func (c *MacCheck) macSteps(m checkedMac) []StepView {
	name, checkCmd := m.name, macCheckCmd
	if m.os == osLinux {
		checkCmd = linuxCheckCmd
	}
	st := c.kept(name)
	_, l := c.liveOf(name)
	online := c.isOnline(name)
	complete := st.open() == "" || m.env && st.Asked == "" && st.open() == macImage
	step := func(id, state, detail string) StepView {
		return StepView{ID: id, Who: macWho(id), State: state, Detail: detail}
	}

	agents := eachAgent(c.Macs.EnvAgents, m.agents)
	added := step(stepMacAdded, stepDone, safetext.Line(name+". Agents that can send macOS jobs: "+strings.Join(agents, ", "), macTextMax)+".")
	if len(agents) == 0 {
		added.State, added.Detail = stepTodo, "No agent can use the Mac "+name+"."
		added.Say = sayOpen + "select the agents that can use the Mac."
		if m.env { // an old installation: this is no open step
			added = step(stepMacAdded, stepDone, name+". No agent can send macOS jobs (GC_MACOS_JOB_AGENTS in .env is empty).")
		}
	}

	agent := step(stepMacAgent, stepDone, "")
	if !online && !st.Seen && !m.env {
		agent.State, agent.Where, agent.Do = stepTodo, "mac:"+name, c.O.A.Commands.MacJoin(name)
		agent.Say = sayOpen + "run the join command on the Mac."
		if m.joined {
			agent.State, agent.Detail = stepRunning, "The Mac used its join code. Groundcrew waits for the host agent. If the command on the Mac failed, run it again with a new code."
		}
	}

	on := step(stepMacOnline, stepDone, name+" is online.")
	switch {
	case online:
	case complete:
		// A Mac that sleeps does not open the setup again.
		on.Detail = name + " is not connected now."
	case agent.State != stepDone:
		on.State, on.Detail = stepTodo, ""
	default:
		on.State, on.Detail = stepRunning, macAway+"Make sure that it is on, that it does not sleep and that it has a network connection."
		on.Say = "The Mac " + name + " is not connected to Groundcrew. The person must make sure that it is on, that it does not sleep and that it has a network connection."
	}

	image, job, test := step(stepMacImage, stepTodo, "An hour or more."), step(stepMacFirstJob, stepTodo, checkCmd), step(stepMacFirstTest, stepTodo, "The sample test plan.")
	if m.env && st.Asked == "" && st.open() == macImage {
		image.State, job.State, test.State = stepDone, stepDone, stepDone
		image.Detail, job.Detail, test.Detail = noMacCheck, noMacCheck, noMacCheck
		if st.Passed {
			image.Detail, job.Detail = "A job passed on this Mac.", "A job passed on this Mac."
		}
		return []StepView{added, agent, on, image, job, test}
	}
	parts := map[string]*StepView{macImage: &image, macJob: &job, macTest: &test}
	for part, v := range parts {
		p := st.part(part)
		switch p.State {
		case stepFailed:
			v.State, v.Detail, v.Output = stepFailed, p.Error, p.Output
			if part == macImage {
				v.Detail = "The build of the VM image failed: " + p.Error
			}
		case stepRunning:
			v.State, v.Say = stepRunning, sayAgain
			if part != macImage && !online {
				v.Detail = macContinues
			} else if part != macImage && c.waits(p.Job) {
				v.Detail = "The job waits for a free place on the Mac."
			}
		case stepDone:
			v.State = stepDone
		}
	}
	if st.Image.State == stepDone {
		image.Detail = "The VM image is there."
	}
	if st.Job.State == stepDone {
		job.Detail = "The job " + checkCmd + " passed."
	}
	if p := st.Test; p.State == stepDone {
		test.Detail = fmt.Sprintf("The sample test plan passed: %s and %s, %s.", count(p.Tests, "UI test"), count(p.Flows, "flow"), secondsText(p.Seconds))
	}
	open := st.open()
	if agent.State == stepDone && open != "" {
		v := parts[open]
		switch why := c.blocked(&st, l, m.env); {
		case why != "":
			v.State, v.Detail = stepFailed, why
			if open == macImage && l.old && !m.env {
				v.Where, v.Do = "mac:"+name, c.O.A.Commands.MacJoin(name)
			}
		case open == macImage && v.State != stepFailed && (online || st.Image.State == stepRunning):
			v.State, v.Detail = stepRunning, c.imageText(st.Image, l, online)
			v.Say = "The build of the VM image can take an hour or more. There is no step for the person."
		case v.State == stepTodo && open != macImage: // between two looks
			v.State, v.Say = stepRunning, sayAgain
			if !online {
				v.Detail = macContinues
			}
		}
		if v.State == stepFailed {
			v.Say = sayOpen + "the check of the Mac failed. The page shows the cause. Correct it, then select Try again."
		}
	}
	return []StepView{added, agent, on, image, job, test}
}

// waits tells if a job is in the queue.
func (c *MacCheck) waits(id string) bool {
	if c.Jobs == nil {
		return false
	}
	j, ok := c.Jobs.peek(id)
	return ok && j.State == JobQueued
}

// imageText tells how the build goes on.
func (c *MacCheck) imageText(p macCheckState, l macLive, online bool) string {
	s := l.image
	switch {
	case !online:
		return macAway + "The build continues on the Mac, and this step shows it again when the Mac is online."
	case l.old:
		return macTooOld + "The first job shows it."
	case l.fault != "":
		return "The Mac gave a fault, and Groundcrew asks it again: " + l.fault
	case s.State != hostlink.ImageBuilding:
		return "Groundcrew asks the Mac for the state of its VM image."
	}
	now := c.O.now()
	text := minutesText(now.Sub(s.Started)) + "."
	if s.Phase != "" {
		text += " Now: " + phaseText(s.Phase) + "."
	}
	// The last output can be from an earlier build.
	if quiet := now.Sub(s.LastOutput); quiet > macQuiet && !s.LastOutput.Before(s.Started) {
		text += " The build gave no output for " + minutesText(quiet) + "."
	}
	return text
}

// phaseTexts are the words for the phases of vmimage/build-image.sh and
// provision.sh, by the start of the line.
var phaseTexts = []struct{ start, text string }{
	{"a build by hand", "a person builds the image on the Mac"},
	{"clone ", "the base image is downloaded and copied"},
	{"Homebrew formulae", "the tools are installed in the image"},
	{"Maestro ", "Maestro is installed in the image"},
	{"Simulator runtime", "a Simulator runtime is downloaded"},
	{"git uses gh", "the settings are written"},
	{"shell environment", "the settings are written"},
	{"clean up", "the image is cleaned"},
	{"provision done", "the image starts again for its checks"},
	{"checks", "the tools in the image are checked"},
}

func phaseText(phase string) string {
	phase = strings.TrimPrefix(phase, "== ")
	for _, p := range phaseTexts {
		if strings.HasPrefix(phase, p.start) {
			return p.text
		}
	}
	return safeText(phase)
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

// minutesText gives "38 min" or "1 h 12 min". The clock of the Mac can be some
// seconds before the clock of the broker.
func minutesText(d time.Duration) string {
	m := max(int(d/time.Minute), 0)
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

// secondsText gives "42 s" or "3 min 12 s".
func secondsText(s int) string {
	if s < 60 {
		return fmt.Sprintf("%d s", s)
	}
	return fmt.Sprintf("%d min %d s", s/60, s%60)
}
