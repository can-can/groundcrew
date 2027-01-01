package broker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// A job runs in the build VM apart from the command that started it. Its
// folder gc-jobs/run/<id> in the VM has the script (job.sh), the output (log),
// the process ID with the start time of the VM (pid) and, at the end, the exit
// code (rc) and what a job that failed used (use, see vmUse). The file spare keeps
// some space for these two: a job can fill the disk. The broker follows the job with a
// second command, which sends the new bytes of the log. When the connection to the Mac
// breaks, or the broker starts again, the job continues and the broker follows it again.

var (
	// jobReattachWait is the longest time that a job waits for the Mac after
	// the connection broke. Tests set a short time.
	jobReattachWait = 10 * time.Minute
	// jobReattachStep is the time between two tries.
	jobReattachStep = 5 * time.Second
)

var (
	// errJobLost: the job script does not run and gave no exit code (the VM
	// stopped during the job).
	errJobLost = errors.New("the build VM stopped during the job")
	// errNoRoom: the job gave no exit code, or it did not start, and the disk is full.
	errNoRoom = errors.New("the disk of the build VM is full, and the job could not write its result")
	// errMacGone: the connection to the Mac broke during the job and did not
	// come back in jobReattachWait.
	errMacGone = errors.New("the connection to the Mac broke and did not come back")
	// errJobLeft: the broker stops and the job continues in the VM.
	errJobLeft = errors.New("the broker stops; the job continues in the VM")
)

// errNotStarted is an error from before the start of the job in the VM. The
// job did no work, so it can go back to the queue.
type errNotStarted struct{ err error }

func (e *errNotStarted) Error() string { return e.err.Error() }
func (e *errNotStarted) Unwrap() error { return e.err }

func notStarted(format string, a ...any) error {
	return &errNotStarted{fmt.Errorf(format, a...)}
}

// vmOffRe is what tart on the Mac says when the VM of a command is off. A VM
// that stopped has no job any more: the job must not wait for it.
var vmOffRe = regexp.MustCompile(`VM "gc-[0-9a-f]{16}" is not running`)

func runDir(id string) string { return "gc-jobs/run/" + id }

// jobLaunch starts the job script in the VM and returns at once. It reads the
// GitHub token from the first stdin line, and the test token (only with
// sp.TestAccount) from the second: the tokens go to the job in its
// environment, not to the disk. A second call for a job that was started
// does nothing.
func jobLaunch(sp JobSpec, id, issue string, slot int) string {
	return vmLaunch(id, jobScript(sp, id, issue, slot), sp.TestAccount != "")
}

// vmLaunch starts script in the VM as the job id (jobLaunch).
func vmLaunch(id, script string, testToken bool) string {
	readTest := ""
	if testToken {
		readTest = "IFS= read -r TEST_ACCOUNT_TOKEN || true; export TEST_ACCOUNT_TOKEN\n"
	}
	return `D="$HOME/` + runDir(id) + `"; ` + vmBoot + `
if [ -s "$D/pid" ]; then exit 0; fi
mkdir -p "$D" && printf '%s\n' ` + shellQuote(script) + ` > "$D/job.sh" || { echo "cannot write the job script (is the disk full?)" >&2; exit 92; }
head -c 1048576 /dev/urandom > "$D/spare" 2>/dev/null
IFS= read -r GH_TOKEN || true; export GH_TOKEN
` + readTest + `set -m
nohup /bin/bash -c '/bin/bash "$0/job.sh"; rc=$?; rm -f "$0/spare"; n=0
until echo "$rc" 2>/dev/null > "$0/rc.tmp" && [ -s "$0/rc.tmp" ] && mv "$0/rc.tmp" "$0/rc"; do n=$((n+1)); [ "$n" -lt ` + strconv.Itoa(keepTries) + ` ] || break; sleep 1; done' "$D" </dev/null >"$D/log" 2>&1 &
printf '%s %s\n' "$!" "$BOOT" > "$D/pid.tmp" && mv "$D/pid.tmp" "$D/pid"`
}

// jobFollow sends the log of the job from byte off to stdout until the job
// ends. Its stderr has the state lines: "GC-VM ..." (the health of the VM, at
// the start and at the end), "GC-USE ..." (what a job that failed used) and one last
// line "GC-JOB rc=<n>", "GC-JOB lost"
// (the script does not run and gave no exit code) or "GC-JOB none" (the job
// was not started). When the connection breaks there is no last line.
func jobFollow(id string, off int64) string {
	return `D="$HOME/` + runDir(id) + `"; off=` + strconv.FormatInt(off, 10) + `; ` + vmBoot + `
_vm() { echo "GC-VM free_kb=$(df -Pk "$HOME" 2>/dev/null | awk 'NR==2 {print $4}') procs=$(ps -x 2>/dev/null | wc -l | tr -d ' ') limit=$(ulimit -u)" >&2; }
_size() { ls -ln "$D/log" 2>/dev/null | awk '{print $5}'; }
_drain() {
  _s=$(_size)
  if [ -n "$_s" ] && [ "$_s" -gt "$off" ] 2>/dev/null; then
    tail -c +$((off+1)) "$D/log" | head -c $((_s-off)); off=$_s
  fi
}
_vm
if [ ! -s "$D/pid" ]; then echo "GC-JOB none" >&2; exit 0; fi
while :; do
  if [ -f "$D/rc" ]; then _drain; _vm; [ ! -s "$D/use" ] || echo "GC-USE $(cat "$D/use")" >&2; echo "GC-JOB rc=$(cat "$D/rc")" >&2; exit 0; fi
  _p=; _b=; read -r _p _b 2>/dev/null < "$D/pid"
  if [ -z "$_p" ] || [ "$_b" != "$BOOT" ] || ! kill -0 "$_p" 2>/dev/null; then
    sleep 1
    [ -f "$D/rc" ] && continue
    _drain; _vm; echo "GC-JOB lost" >&2; exit 0
  fi
  _drain
  sleep 1
done`
}

// jobKill stops the command of the job (its process group). The job script
// then writes the end of the log and the exit code. When the command did not
// start yet, it stops the script and writes the exit code 143.
func jobKill(id string) string {
	return `J="$HOME/gc-jobs"; D="$HOME/` + runDir(id) + `"; ID=` + shellQuote(id) + `
: 2>/dev/null > "$D/stop" # _use_end then does not measure
p=$(cat "$J/tmp/$ID.pid" 2>/dev/null)
if [ -n "$p" ]; then
  # A test plan turns its Simulators off after TERM.
  kill -TERM -- -"$p" 2>/dev/null; _n=0
  while [ "$_n" -lt 45 ] && kill -0 -- -"$p" 2>/dev/null; do sleep 1; _n=$((_n+1)); done
  kill -KILL -- -"$p" 2>/dev/null
else
  _s=; read -r _s _b 2>/dev/null < "$D/pid"
  if [ -n "$_s" ]; then kill -TERM -- -"$_s" 2>/dev/null; sleep 2; kill -KILL -- -"$_s" 2>/dev/null; fi
  p=$(cat "$J/tmp/$ID.pid" 2>/dev/null); [ -n "$p" ] && kill -KILL -- -"$p" 2>/dev/null
  [ -f "$D/rc" ] || echo 143 > "$D/rc"
  rm -f "$J/active/$ID"
fi
true`
}

// vmOrphans removes the jobs in the VM that no broker follows: a job from
// before a loss of the saved state, or a job whose Mac did not come back in
// time and that ran again on a different Mac. The broker adds it only for a
// job that had no other job in its build VM at its start. others are the jobs
// that the broker follows in this VM now: a job that got its place in the
// time since then must stay.
func vmOrphans(id string, others []string) string {
	return `J="$HOME/gc-jobs"; ID=` + shellQuote(id) + `; _follow=` + shellQuote(" "+strings.Join(others, " ")+" ") + `; ` + vmBoot + `
for _d in "$J/run"/*; do
  [ -d "$_d" ] || continue
  _o=${_d##*/}; [ "$_o" = "$ID" ] && continue
  case "$_follow" in *" $_o "*) continue;; esac
  _s=; _b=; read -r _s _b 2>/dev/null < "$_d/pid"
  if [ -n "$_s" ] && [ "$_b" = "$BOOT" ] && kill -0 "$_s" 2>/dev/null; then
    _c=$(cat "$J/tmp/$_o.pid" 2>/dev/null)
    [ -n "$_c" ] && kill -KILL -- -"$_c" 2>/dev/null
    kill -KILL -- -"$_s" 2>/dev/null
  fi
  rm -rf "$_d" "$J/active/$_o" "$J/tmp/$_o.pid" "$J/tmp/$_o.patch" "$J/out/$_o"
  echo "== macos job: removed the job $_o, which no broker followed"
done`
}

// VMHealth is what a build VM said about itself.
type VMHealth struct {
	FreeKB    int64     `json:"free_kb"`
	Procs     int       `json:"procs"`
	ProcLimit int       `json:"proc_limit"`
	At        time.Time `json:"at"`
}

func parseVMHealth(line string) (VMHealth, bool) {
	h := VMHealth{At: time.Now().UTC()}
	ok := false
	for _, f := range strings.Fields(strings.TrimPrefix(line, "GC-VM")) {
		k, v, _ := strings.Cut(f, "=")
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			continue
		}
		switch k {
		case "free_kb":
			h.FreeKB, ok = n, true
		case "procs":
			h.Procs = int(n)
		case "limit":
			h.ProcLimit = int(n)
		}
	}
	return h, ok
}

// followOnce follows the job until it ends, the connection breaks or ctx
// ends. It adds the bytes that it wrote to logw to *off. state is "rc" (the
// job ended with the exit code rc), "lost", "full" (no exit code, and the disk is
// full), "none" or "" (no last line).
// attached tells if the follow command gave a line: the VM answered.
func followOnce(ctx context.Context, conn VMConn, jr *jobRun, off *int64, logw io.Writer) (state string, rc int, attached bool, err error) {
	proc, err := conn.Start("/bin/bash -c " + shellQuote(jobFollow(jr.job.ID, *off)))
	if err != nil {
		return "", 0, false, err
	}
	defer proc.Close()
	_ = proc.Stdin().Close()
	var got atomic.Bool
	errDone := make(chan struct{})
	free := int64(-1)
	noResult := func(state string) string {
		if free >= 0 && free <= diskFullKB {
			return "full"
		}
		return state
	}
	go func() {
		defer close(errDone)
		sc := bufio.NewScanner(proc.Stderr())
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "GC-") {
				got.Store(true) // other lines are from the Mac, not from the VM
			}
			switch {
			case vmOffRe.MatchString(line):
				state = "lost"
			case strings.HasPrefix(line, "GC-VM"):
				if h, ok := parseVMHealth(line); ok {
					free = h.FreeKB
					if jr.health != nil {
						jr.health(h)
					}
				}
			case strings.HasPrefix(line, "GC-USE "):
				jr.use = parseUse(line)
			case strings.HasPrefix(line, "GC-JOB rc="):
				if n, e := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "GC-JOB rc="))); e == nil {
					state, rc = "rc", n
					if n != 0 && jr.use == nil && noResult("") != "" {
						// There was room for the exit code only.
						jr.use = &jobUse{disks: []diskUse{{start: -1, low: free, end: -1, own: -1}}}
					}
				} else {
					state = noResult("lost") // an rc file with no number
				}
			case line == "GC-JOB lost", line == "GC-JOB none":
				state = noResult(strings.TrimPrefix(line, "GC-JOB "))
			}
		}
	}()
	outDone := make(chan struct{})
	var readErr error
	go func() {
		defer close(outDone)
		buf := make([]byte, 32<<10)
		for {
			n, rerr := proc.Stdout().Read(buf)
			if n > 0 {
				_, _ = logw.Write(buf[:n])
				*off += int64(n)
			}
			if rerr != nil {
				if rerr != io.EOF {
					readErr = rerr
				}
				return
			}
		}
	}()
	select {
	case <-outDone:
	case <-ctx.Done():
		_ = proc.Close() // this stops the follow command, not the job
		<-outDone
	}
	<-errDone
	_, _ = proc.Wait()
	if state == "" && readErr == nil {
		readErr = errors.New("the follow command ended with no state")
	}
	return state, rc, got.Load(), readErr
}

// runJobOnConn starts the job in the VM (if it does not run there), follows
// it with its log going to logw, stops it when the job is cancelled or its
// time ends, and copies the artifacts back. When ctx ends because the broker
// stops and jr.keep is set, the job stays in the VM and the error is
// errJobLeft.
func runJobOnConn(ctx context.Context, conn VMConn, jr *jobRun, logw io.Writer) (int, error) {
	id := jr.job.ID
	if jr.testToken != "" {
		sw := &secretWriter{w: logw, secret: []byte(jr.testToken)}
		defer sw.Flush()
		logw = sw
	}
	note := func(format string, a ...any) {
		_, _ = io.WriteString(logw, logWords(jr.spec.OS, "== macos job: ")+says(jr.spec.OS, fmt.Sprintf(format, a...))+"\n")
	}
	out, err := conn.Run(ctx, "test -s "+runDir(id)+"/pid && echo launched || true", nil)
	if err != nil {
		return -1, notStarted("the build VM does not answer: %w", err)
	}
	if strings.Contains(string(out), "launched") {
		note("the broker follows the job again; the job continued in the VM")
	} else {
		setup := vmOldResults(jr.spec.OS, id) + "\n" + vmDiskRescue(id)
		if jr.alone {
			var others []string
			if jr.others != nil {
				others = jr.others()
			}
			setup = vmOrphans(id, others) + "\n" + setup
		}
		out, err := conn.Run(ctx, "/bin/bash -c "+shellQuote(logWords(jr.spec.OS, setup)+"\nmkdir -p gc-jobs/tmp && umask 077 && cat > gc-jobs/tmp/"+id+".patch"), strings.NewReader(string(jr.patch)))
		if err != nil {
			return -1, notStarted("copy the patch to the VM: %w", err)
		}
		if len(out) > 0 {
			_, _ = logw.Write(out)
		}
		sp := jr.spec
		if jr.isPlan() {
			if err := jr.runner.install(ctx, conn); err != nil {
				return -1, notStarted("copy the test runner to the VM: %w", err)
			}
			sp.Cmd = jr.runner.command(jr)
		}
		tokens := jr.grant.GHToken + "\n"
		if jr.spec.TestAccount != "" {
			tokens += jr.testToken + "\n"
		}
		// An error here can be a connection that broke after the start of
		// the job: the follow command finds out ("none": not started).
		if _, err := conn.Run(ctx, "/bin/bash -c "+shellQuote(jobLaunch(sp, id, taskFolder(jr.grant.Key), jr.slot)), strings.NewReader(tokens)); err != nil && ctx.Err() == nil {
			note("the start command of the job gave an error (%v); the broker looks for the job in the VM", err)
		}
	}
	var off int64
	var broke time.Time
	code := -1
follow:
	for {
		state, rc, attached, ferr := followOnce(ctx, conn, jr, &off, logw)
		switch state {
		case "rc":
			if !broke.IsZero() {
				note("the broker connected to the Mac again and read the rest of the log")
			}
			code = rc
			break follow
		case "lost":
			cleanRun(conn, id)
			return -1, errJobLost
		case "full":
			cleanRun(conn, id)
			return -1, errNoRoom
		case "none":
			return -1, notStarted("the job did not start in the build VM")
		}
		if ctx.Err() != nil {
			if jr.left(ctx) {
				return -1, errJobLeft
			}
			// Cancelled, or the time limit: stop the command, then read the
			// end of the job.
			kctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
			_, _ = conn.Run(kctx, "/bin/bash -c "+shellQuote(jobKill(id)), nil)
			state, rc, _, _ = followOnce(kctx, conn, jr, &off, logw)
			cancel()
			if state != "rc" {
				cleanRun(conn, id)
				return -1, ctx.Err()
			}
			code = rc
			break follow
		}
		// No last line: the connection to the Mac broke. The job continues.
		now := time.Now()
		switch {
		case broke.IsZero():
			broke = now
			note("the connection to the Mac broke (%v); the job continues in the VM and the broker connects again", ferr)
		case attached:
			broke = now // it was connected again, and broke again
		case now.Sub(broke) > jobReattachWait:
			return -1, fmt.Errorf("%w in %s", errMacGone, jobReattachWait)
		}
		select {
		case <-ctx.Done():
		case <-time.After(jobReattachStep):
		}
	}
	return code, copyResults(ctx, conn, jr, note)
}

// left reports if the broker stops and the job stays in the VM for the next broker.
func (jr *jobRun) left(ctx context.Context) bool {
	return jr.keep && !jr.cancelled.Load() && errors.Is(ctx.Err(), context.Canceled)
}

func cleanRunCmd(id string) string {
	return "rm -rf " + runDir(id) + " gc-jobs/tmp/" + id + ".patch gc-jobs/tmp/" + id + ".pid"
}

// cleanRun deletes the folder of a job that ended, and its patch. Its results go away
// with the next job (vmOldResults).
func cleanRun(conn VMConn, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _ = conn.Run(ctx, cleanRunCmd(id), nil)
}

// removeJob deletes the results of a job that are in its work folder now, and then does
// cleanRun. What it cannot delete goes away with the next job.
func removeJob(conn VMConn, system, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, _ = conn.Run(ctx, "/bin/bash -c "+shellQuote(vmRemoveOut(system)+"\n_rm_out \"$HOME/gc-jobs/out/"+id+"\"; "+cleanRunCmd(id)), nil)
}
