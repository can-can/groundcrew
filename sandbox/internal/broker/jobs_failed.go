package broker

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// selectFailed changes TestSpec.FailedOf into the selection of the tests that failed or
// did not run in that job. The caller sees only the results of its own jobs.
func (s *JobService) selectFailed(tok string, sp *JobSpec) error {
	if sp.Test == nil || sp.Test.FailedOf == "" {
		return nil
	}
	g, err := s.GrantOf(tok)
	if err != nil {
		return err
	}
	id := sp.Test.FailedOf
	if !jobIDRe.MatchString(id) {
		return jobErr(400, "failed_of must be the ID of a job")
	}
	if len(sp.Test.Select) > 0 || sp.Test.BuildOnly || sp.Test.FullBecause != "" {
		return jobErr(400, "failed_of selects the tests: do not use it with select, build_only or full_because")
	}
	work, err := openTaskFolder(g.Key, g.Workdir, s.WorkRoot)
	var dir *os.Root
	if err == nil {
		defer work.Close()
		dir, err = openFolderIn(work, filepath.Join(jobsDirName, id))
	}
	if errors.Is(err, os.ErrNotExist) {
		return jobErr(404, "there are no results of a job %q of this task", id)
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	r := readTestResults(dir)
	if r == nil || len(r.Items) == 0 {
		return jobErr(400, "the job %s ran no tests: send the plan again without failed_of", id)
	}
	if filepath.Clean(r.Plan) != filepath.Clean(sp.Test.Plan) {
		return jobErr(400, "the job %s ran a different test plan", id)
	}
	sel := r.FailedSel()
	if len(sel) == 0 {
		return jobErr(400, "all the tests of the job %s passed: there is nothing to run again", id)
	}
	// The spec of the caller stays as it is.
	t := *sp.Test
	t.Select, t.FailedOf = sel, ""
	sp.Test = &t
	return nil
}

// testCommand is the command with which the agent of k sends a test plan.
func testCommand(k key.Key) string {
	if k.Platform == key.PlatformOwn {
		return "send.sh test"
	}
	return "macos-run test -C <repo>"
}
