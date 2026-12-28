package broker

import (
	"errors"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// While the services run, the install gets the sandbox. Its reports come with the
// checks of the Docker host.
func TestOnboardingWhileTheSandboxDownloads(t *testing.T) {
	f := newOnboardingFix(t, `{"programs":[]}`) // a new installation has no check
	now := time.Date(2026, 12, 28, 4, 0, 0, 0, time.UTC)
	f.s.Now = func() time.Time { return now }
	f.a.Commands, f.a.Version = Commands{Prefix: "groundcrew"}, "0.1.0"
	f.m.Ready, f.a.PageRuns.Ready = f.s.Ready, f.s.Ready
	report := func(d *DownloadReport, images string) OnboardingView {
		must(t, f.s.SetHost(HostChecks{Repo: "0.1.0", Download: d, Steps: []StepView{{ID: "images", State: images, Detail: "An image is not there."}}}))
		return f.view()
	}

	v := report(&DownloadReport{Done: 620, Total: 1000}, "todo")
	wantStep(t, v, "images", "running", "The sandbox downloads: 62%.")
	wantStep(t, v, "sandbox_check", "todo", "This check starts after the download of the sandbox.")
	wantNext(t, v, "images")
	if s := stepOf(t, v, "images"); s.Who != "groundcrew" || s.Do != "" {
		t.Errorf("the step for the agent: %+v", s)
	}
	if v.Download == nil || *v.Download != (DownloadView{Percent: 62, State: "running"}) {
		t.Errorf("download %+v", v.Download)
	}
	f.fs.mu.Lock()
	n := len(f.fs.creates)
	f.fs.mu.Unlock()
	if n != 0 || f.a.Settings.Check.View().Running || f.a.Settings.Check.due() {
		t.Errorf("a check of a sandbox that is not there: %d sandboxes", n)
	}

	// The sign-in and the runs need the sandbox.
	const waits = "The sandbox downloads: 62%. This can start when the sandbox is ready."
	si := &SignInService{M: f.m}
	_, task := f.a.PageRuns.Start(PageRunSpec{Program: "claude", Agent: "me", Prompt: "hello"})
	for what, err := range map[string]error{"a sign-in": si.Begin(wire.ProgramClaude), "the first run": f.s.StartFirstRun("claude"), "a task": task} {
		var busy errBusy
		if !errors.As(err, &busy) || err.Error() != waits {
			t.Errorf("%s: %v", what, err)
		}
	}
	if n := f.runCount.Load(); n != 0 {
		t.Errorf("%d runs", n)
	}

	// "groundcrew info" sends checks with no download. The one of before stays.
	now = now.Add(60 * time.Second)
	wantStep(t, report(nil, "todo"), "images", "running", "The sandbox downloads: 62%.")

	// No report for a longer time: the install stopped.
	now = now.Add(31 * time.Second)
	v = f.view()
	wantStep(t, v, "images", "failed", "The download of the sandbox stopped at 62%.")
	if s := stepOf(t, v, "images"); s.Who != "terminal" || s.Do != "groundcrew install" || v.Download.State != "stopped" {
		t.Errorf("the step for the agent: %+v, download %+v", s, v.Download)
	}
	if err := si.Begin(wire.ProgramClaude); err == nil || err.Error() != "The download of the sandbox stopped. On the Docker host, run: groundcrew install" {
		t.Errorf("a sign-in: %v", err)
	}
	// The install tells it at once when it can.
	wantStep(t, report(&DownloadReport{Done: 900, Total: 1000, Stopped: true}, "todo"), "images", "failed", "The download of the sandbox stopped at 90%.")

	// The numbers of the script are not more than the whole.
	if v = report(&DownloadReport{Done: 1200, Total: 1000}, "todo"); v.Download.Percent != 100 {
		t.Errorf("percent %d", v.Download.Percent)
	}
	// After the download, the programs go into the sandbox. This can take minutes.
	wantStep(t, v, "images", "running", "The download is complete. The programs go into the sandbox.")
	if v = report(&DownloadReport{Done: 5}, "todo"); v.Download.Percent != 0 {
		t.Errorf("percent with no total %d", v.Download.Percent)
	}

	// The end: the check of the sandbox starts, and all is open.
	v = report(nil, "done")
	wantStep(t, v, "images", "done", "An image is not there.")
	wantStep(t, v, "sandbox_check", "running", "")
	if v.Download != nil || f.s.Ready("") != nil {
		t.Errorf("after the download: %+v, %v", v.Download, f.s.Ready(""))
	}
}

// A failed check from before the download says nothing about the new sandbox.
func TestTheEndOfTheDownloadStartsTheCheck(t *testing.T) {
	f := newOnboardingFix(t, `{"at":"2026-12-22T08:00:00Z","error":"x","programs":[]}`)
	f.m.Ready = f.s.Ready
	todo, done := []StepView{{ID: "images", State: "todo"}}, []StepView{{ID: "images", State: "done"}}
	must(t, f.s.SetHost(HostChecks{Download: &DownloadReport{Done: 1, Total: 2}, Steps: todo}))
	wantStep(t, f.view(), "sandbox_check", "todo", "This check starts after the download of the sandbox.")
	must(t, f.s.SetHost(HostChecks{Steps: done}))
	if !f.a.Settings.Check.View().Running {
		t.Error("no check after the download")
	}
}

// A program of a different company can be away from its address. The install goes on
// without it, and the portal tells it.
func TestAProgramThatIsNotInTheSandbox(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	f.a.Commands = Commands{Prefix: "groundcrew"}
	f.a.SignIn = &SignInService{M: f.m}
	f.m.Ready, f.m.Missing = f.s.Ready, f.s.Missing
	f.signOut()
	done := []StepView{{ID: "images", State: "done"}}
	must(t, f.s.SetHost(HostChecks{Missing: []string{"claude", "sh"}, Steps: done}))
	login := func() LoginView {
		for _, l := range f.a.State().Logins {
			if l.Program == wire.ProgramClaude {
				return l
			}
		}
		t.Fatal("no login")
		return LoginView{}
	}
	if l := login(); !l.Missing || l.CanSignIn {
		t.Errorf("login %+v", l)
	}
	if err := f.a.SignIn.Begin(wire.ProgramClaude); err == nil || err.Error() != "claude is not in the sandbox. On the Docker host, run: groundcrew update" {
		t.Errorf("a sign-in: %v", err)
	}
	c := &ProgramCheck{M: f.m}
	out := []byte("GCCHECK FAIL claude sh: claude: not found\nGCCHECK OK codex codex-cli 0.179.0\n")
	v := c.result(parseProgramCheck(out), nil)
	if len(v.faults()) != 0 || len(v.Programs) != 3 || v.Programs[0].Program != wire.ProgramCodex {
		t.Errorf("the check counts a program that is not there: %v %+v", v.faults(), v.Programs)
	}

	must(t, f.s.SetHost(HostChecks{Steps: done}))
	if l := login(); l.Missing || !l.CanSignIn {
		t.Errorf("after the update: login %+v", l)
	}
	if v := c.result(parseProgramCheck(out), nil); len(v.faults()) != 1 {
		t.Errorf("faults %v", v.faults())
	}
}
