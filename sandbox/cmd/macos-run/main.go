// macos-run sends a build or test step to a macOS VM as a job and gets its
// result. It runs in the Linux sandbox of a Multica agent; the broker gives
// the run GC_JOBS_URL and GC_JOBS_TOKEN.
//
// With the name linux-run (linux.go), the same program sends a step to a Linux
// machine with Docker.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const usage = `macos-run: run build, test and Simulator steps on a macOS VM (Xcode,
iOS Simulators, Maestro). Your sandbox is Linux; use this for anything that
needs macOS. Jobs wait in a queue for a free VM.

Async flow: send the job(s) you need (macos-run test or submit), then do what
the "next:" line says:
- A wake-up comes: end your turn immediately. Do NOT call wait, do NOT sleep,
  and do NOT poll status/list. The broker wakes you automatically when all
  queued macOS jobs for this issue finish, or soon after one fails.
- "this run gets no wake-up": wait for the result with macos-run wait ID.
Do NOT invoke macos-run from subagents.

  macos-run test PLAN [-C REPO_DIR] [--only NAME]... [--failed-of ID]
                 [--build-only] [--full-because "REASON"] [--timeout 2h]
      Run a test plan: XCTest and Maestro tests on an iPad and an iPhone
      Simulator. You say what to test. The runner builds one time, makes and
      starts the Simulators, runs the tests, films the flows, cleans up and
      writes one report. Plans of different issues can run at the same time.
      PLAN is a YAML file in the repo (committed or not; "macos-run plan-help"
      shows its form). Put all the tests of an issue in one plan.
      --only NAME       only this test of the plan, or one method of an XCTest
                        entry (Target/Class/method); repeat
      --failed-of ID    only what failed or did not run in the job ID
                        After a fix, use this first. Run the full plan one
                        time at the end, when these tests pass.
      --build-only      only prepare, the checks and the build: no Simulator
                        starts and no test runs. Use it to find out if the
                        code compiles. A full run builds too, so do not send
                        a build before it.
      --full-because "REASON"
                        run the full plan while a test of it is known to fail
      The broker counts the failures of each test for each issue:
      - A test failed: the broker refuses the full plan until the test passes
        in a run with --failed-of or --only. Use --full-because only if the
        test is not in the plan now, or if you must have all the results.
      - A test failed 3 times in a row: the broker takes no more runs of it
        until a person answers on the issue. Write a comment with what you
        found and end your turn. --full-because does not change this.
      A part of a plan, or a run with changes that you did not commit, is not
      evidence for the owner.
      Results: <workdir>/.macos-jobs/<ID>/artifacts/test/ with report.html
      (attach it for the owner, with the videos), results.json, videos/,
      shots/, failures/ and logs/.

  macos-run submit [-C REPO_DIR] [--artifact PATH]... [--timeout 60m]
                   [--test-account SERVICE] -- COMMAND...
      Send the repo (GitHub origin; your local commits and changes go as a
      patch on top of the newest commit that is on GitHub) and run COMMAND
      with bash in the repo root on macOS. Prints the job ID.
      --artifact PATH   file or folder (in the repo) to copy back; repeat.
      Files written to $GC_ARTIFACTS in the job are also copied back.
      This is for a build, a check or other macOS work. For tests on a
      Simulator use "macos-run test": do not make, start or film a Simulator
      in your own command.
      --test-account SERVICE   give the job the token of the owner's test
      account at SERVICE (for example cloudflare) as $TEST_ACCOUNT_TOKEN. Only
      for agents that the admin allows. Never write the token to a file.

  macos-run wait ID       only when submit says "this run gets no wake-up":
                          wait for the end of the job and show the result
  macos-run status ID     show the job state (do not poll while jobs run)
  macos-run list          jobs of this issue (do not poll while jobs run)
  macos-run cancel ID     stop the job

Results: <workdir>/.macos-jobs/<ID>/log.txt (written while the job runs),
result.json, artifacts/files/<PATH>, artifacts/extra/.
Example:
  macos-run submit -C MyApp --artifact build/screens -- just test-ui
  macos-run test -C MyApp tests/plan.yml
  # Then do what the "next:" line says.
`

func asyncWaitErr() error {
	return errors.New(prog() + " is async-only: end your turn after submit (do not call wait, sleep, or poll status/list); the broker will wake you automatically when all queued " + kind() + " for this issue finish, or soon after one fails")
}

type job struct {
	ID       string    `json:"id"`
	State    string    `json:"state"`
	Position int       `json:"position"`
	ExitCode *int      `json:"exit_code"`
	Error    string    `json:"error"`
	Host     string    `json:"host"`
	Repo     string    `json:"repo"`
	Cmd      string    `json:"cmd"`
	Dir      string    `json:"dir"`
	Queued   time.Time `json:"queued"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended"`
	Wake     bool      `json:"wake"`
	Next     string    `json:"next"`
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	linux = filepath.Base(os.Args[0]) == "linux-run"
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		if linux {
			fmt.Fprint(stdout, linuxUsage)
		} else {
			fmt.Fprint(stdout, usage)
		}
		return 0
	}
	if args[0] == "plan-help" && !linux {
		fmt.Fprint(stdout, planHelp)
		return 0
	}
	base, tok := strings.TrimRight(os.Getenv("GC_JOBS_URL"), "/"), os.Getenv("GC_JOBS_TOKEN")
	if base == "" || tok == "" {
		no := "macos-run: no GC_JOBS_URL/GC_JOBS_TOKEN: this agent cannot send macOS jobs (the owner must add it to a Mac on the page Machines of the portal, or to GC_MACOS_JOB_AGENTS in .env)"
		if linux {
			no = "linux-run: no GC_JOBS_URL/GC_JOBS_TOKEN: this agent cannot send Linux jobs (the owner must add it to a Linux machine on the page Machines of the portal)"
		}
		fmt.Fprintln(stderr, no)
		return 3
	}
	c := &client{base: base, tok: tok}
	var err error
	code := 0
	switch args[0] {
	case "submit":
		err = c.submit(args[1:], stdout, stderr)
	case "test":
		if err = errNoPlans; !linux {
			err = c.test(args[1:], stdout, stderr)
		}
	case "wait":
		code, err = c.wait(args[1:], stdout)
	case "status":
		code, err = c.status(args[1:], stdout)
	case "list":
		err = c.list(stdout)
	case "cancel":
		err = c.cancel(args[1:], stdout)
	default:
		err = fmt.Errorf("unknown command %q (see %s help)", args[0], prog())
	}
	if err != nil {
		fmt.Fprintln(stderr, prog()+":", err)
		return 3
	}
	return code
}

type client struct{ base, tok string }

func (c *client) do(method, path, ctype string, body io.Reader, timeout time.Duration, out any) error {
	rq, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return err
	}
	rq.Header.Set("Authorization", "Bearer "+c.tok)
	if ctype != "" {
		rq.Header.Set("Content-Type", ctype)
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(rq)
	if err != nil {
		return fmt.Errorf("job API: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("job API: HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(b, out)
}

func (c *client) submit(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("submit", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("C", ".", "repo folder")
	timeout := fs.Duration("timeout", 60*time.Minute, "job time limit (max 4h)")
	account := fs.String("test-account", "", "service whose test token the job gets as TEST_ACCOUNT_TOKEN")
	var arts multiFlag
	fs.Var(&arts, "artifact", "path in the repo to copy back (repeat)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// One argument is a shell command line; more are quoted words.
	cmd := ""
	if len(fs.Args()) == 1 {
		cmd = fs.Args()[0]
	} else {
		q := make([]string, len(fs.Args()))
		for i, a := range fs.Args() {
			q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		cmd = strings.Join(q, " ")
	}
	if strings.TrimSpace(cmd) == "" {
		return fmt.Errorf("no command: %s submit [options] -- COMMAND", prog())
	}
	for _, a := range arts {
		if err := checkArtifact(a); err != nil {
			return err
		}
	}
	sp := map[string]any{"cmd": cmd, "artifacts": []string(arts), "timeout_s": int(timeout.Seconds())}
	if *account != "" {
		sp["test_account"] = *account
	}
	top, err := gitTop(*dir)
	if err != nil {
		return err
	}
	return c.send(top, sp, stdout, stderr)
}

func gitTop(dir string) (string, error) {
	top, err := gitOut(dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s is not in a git repo: %v", dir, err)
	}
	return top, nil
}

// send sends the repository at top (its base commit and a patch) with the
// job sp, and tells the job ID.
func (c *client) send(top string, sp map[string]any, stdout, stderr io.Writer) error {
	repo, err := gitRepo(top)
	if err != nil {
		return err
	}
	base, err := gitBase(top)
	if err != nil {
		return err
	}
	patch, err := gitPatch(top, base)
	if err != nil {
		return err
	}
	sp["repo"], sp["base"] = repo, base
	if linux {
		sp["os"] = "linux"
	}
	spec, _ := json.Marshal(sp)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("spec", string(spec))
	fw, _ := mw.CreateFormFile("patch", "changes.diff")
	_, _ = fw.Write(patch)
	mw.Close()
	var j job
	if err := c.do("POST", "/v1/jobs", mw.FormDataContentType(), &body, 2*time.Minute, &j); err != nil {
		return err
	}
	fmt.Fprintln(stdout, j.ID)
	next := "end your turn now (do not poll status/list or sleep); the broker will wake you automatically when all queued " + kind() + " for this issue finish, or soon after one fails"
	if !j.Wake {
		next = "this run gets no wake-up: wait for the result with: " + prog() + " wait " + j.ID
	}
	fmt.Fprintf(stderr, "job %s %s (queue position %d): %s at %s, patch %d bytes\nlog: %s\nnext: %s\n",
		j.ID, j.State, j.Position, repo, base[:12], len(patch), filepath.Join(j.Dir, "log.txt"), next)
	return nil
}

func oneID(args []string, name string) (string, []string, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", nil, fmt.Errorf("usage: %s %s ID", prog(), name)
	}
	return args[0], args[1:], nil
}

// waitPause is the time between two reads of the job state in wait.
var waitPause = 5 * time.Second

// wait is for a run that gets no wake-up: it reads the job state until the
// job is done, then it prints the result as status does. A run with a
// wake-up must not wait.
func (c *client) wait(args []string, stdout io.Writer) (int, error) {
	id, _, err := oneID(args, "wait")
	if err != nil {
		return 3, err
	}
	for {
		var j job
		if err := c.do("GET", "/v1/jobs/"+id, "", nil, time.Minute, &j); err != nil {
			return 3, err
		}
		if j.Wake {
			return 3, asyncWaitErr()
		}
		if j.State != "queued" && j.State != "running" {
			return report(j, stdout), nil
		}
		time.Sleep(waitPause)
	}
}

func (c *client) status(args []string, stdout io.Writer) (int, error) {
	id, _, err := oneID(args, "status")
	if err != nil {
		return 3, err
	}
	var j job
	if err := c.do("GET", "/v1/jobs/"+id, "", nil, time.Minute, &j); err != nil {
		return 3, err
	}
	return report(j, stdout), nil
}

// report prints the job and returns the status exit code.
func report(j job, w io.Writer) int {
	if !j.Wake && (j.State == "queued" || j.State == "running") {
		fmt.Fprintf(w, "job %s: %s. This run gets no wake-up: wait for the result with: %s wait %s\n", j.ID, j.State, prog(), j.ID)
		return 2
	}
	switch j.State {
	case "queued":
		fmt.Fprintf(w, "job %s: queued, position %d. End your turn now; the broker will wake you automatically when all queued %s for this issue finish, or soon after one fails.\n", j.ID, j.Position, kind())
		return 2
	case "running":
		fmt.Fprintf(w, "job %s: running on %s since %s. Log: %s. End your turn now; the broker will wake you automatically when all queued %s for this issue finish, or soon after one fails.\n",
			j.ID, j.Host, j.Started.Format(time.TimeOnly), filepath.Join(j.Dir, "log.txt"), kind())
		return 2
	}
	ec := "none"
	if j.ExitCode != nil {
		ec = fmt.Sprint(*j.ExitCode)
	}
	fmt.Fprintf(w, "job %s: %s (exit %s", j.ID, j.State, ec)
	if j.Error != "" {
		fmt.Fprintf(w, ", %s", j.Error)
	}
	fmt.Fprintf(w, ") after %s on %s.\nResults: %s\n", j.Ended.Sub(j.Started).Round(time.Second), j.Host, j.Dir)
	if b, err := os.ReadFile(filepath.Join(j.Dir, "log.txt")); err == nil {
		lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
		if len(lines) > 40 {
			lines = lines[len(lines)-40:]
			fmt.Fprintln(w, "--- last 40 log lines ---")
		}
		fmt.Fprintln(w, strings.Join(lines, "\n"))
	}
	if j.Next != "" {
		fmt.Fprintln(w, "Next:", j.Next)
	}
	if j.State == "passed" {
		return 0
	}
	return 1
}

func (c *client) list(stdout io.Writer) error {
	var js []job
	if err := c.do("GET", "/v1/jobs", "", nil, time.Minute, &js); err != nil {
		return err
	}
	for _, j := range js {
		fmt.Fprintf(stdout, "%s  %-9s  %s  %s\n", j.ID, j.State, j.Queued.Format(time.DateTime), j.Cmd)
	}
	return nil
}

func (c *client) cancel(args []string, stdout io.Writer) error {
	id, _, err := oneID(args, "cancel")
	if err != nil {
		return err
	}
	var j job
	if err := c.do("POST", "/v1/jobs/"+id+"/cancel", "", nil, time.Minute, &j); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "job %s: %s\n", j.ID, j.State)
	return nil
}
