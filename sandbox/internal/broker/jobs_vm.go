package broker

import (
	"archive/tar"
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// jobRemoteBase is where the VM clones repos from (tests use a local folder).
var jobRemoteBase = "https://github.com/"

// simDevicesRepair makes the Simulator devices folder usable again. A job
// that follows an older CI recipe moves the folder to "Devices.image" and links
// "Devices" to a RAM disk. When a build VM stops the RAM disk goes and the link
// points to nothing, so simctl fails with "Failed to initialize simulator
// device set".
const simDevicesRepair = `D="$HOME/Library/Developer/CoreSimulator/Devices"; if [ -L "$D" ] && [ ! -e "$D" ]; then rm -f "$D"; if [ -d "$D.image" ]; then mv "$D.image" "$D"; fi; echo "== macos job: removed a dangling Simulator devices link"; fi`

// vmJobMark writes the mark of the job: $J/active/$ID with the process ID of
// the job script, the start time of the VM and the work folder. The mark goes
// away when the script ends. vmDiskGuard reads the marks of the other jobs
// that run in the VM at the same time.
const vmJobMark = `A="$J/active"; mkdir -p "$A"; ` + vmBoot + `
printf '%s\n%s\n%s\n' "$$" "$BOOT" "$U" > "$A/$ID"; trap '_rc=$?; rm -f "$A/$ID"; _vm_unlock; _use_keep' EXIT`

// vmBoot sets BOOT to a value that each start of the VM changes: the start time
// on macOS, and the ID of the start on Linux. A mark with a different value is
// from before a VM stop.
const vmBoot = `BOOT=$(cat /proc/sys/kernel/random/boot_id 2>/dev/null || sysctl -n kern.boottime 2>/dev/null | sed 's/^{ sec = \([0-9]*\).*/\1/')`

// vmSetupLock lets one job at a time prepare its work folder: two jobs that
// start together use the same repository mirror, and the job that cleans the
// Simulators or the disk must not meet a job that starts a Simulator. A lock
// of a job that does not run, or from before a VM stop, does not count. A
// wait of more than 15 minutes ends. vmSetupUnlock ends the lock.
const vmSetupLock = `K="$J/setup.lock"; ` + vmBoot + `; _k=0
while ! mkdir "$K" 2>/dev/null; do
  _q=; _qb=; read -r _q _qb 2>/dev/null < "$K/pid"
  if [ -n "$_q" ] && { [ "$_qb" != "$BOOT" ] || ! kill -0 "$_q" 2>/dev/null; }; then rm -rf "$K"; continue; fi
  [ "$_k" -ge "${GC_VM_SETUP_WAIT_S:-900}" ] && break
  [ "$_k" -eq 5 ] && echo "== macos job: waits for the preparation of a different job"
  sleep 1; _k=$((_k+1))
done
echo "$$ $BOOT" > "$K/pid"`

const vmSetupUnlock = `_vm_unlock() { _q=; read -r _q _qb 2>/dev/null < "$K/pid"; if [ "$_q" = "$$" ]; then rm -rf "$K"; fi; }`

// vmActive is a shell function that prints the work folder and the output
// folder of each other job that runs in the VM now (vmJobMark). It deletes
// the mark of a job that does not run (the VM stopped during the job).
const vmActive = `_vm_active() {
  for _m in "$J/active"/*; do
    [ -f "$_m" ] || continue
    [ "${_m##*/}" = "$ID" ] && continue
    { IFS= read -r _p; IFS= read -r _b; IFS= read -r _w; } < "$_m"
    if [ -n "$_p" ] && [ "$_b" = "$BOOT" ] && kill -0 "$_p" 2>/dev/null; then
      printf '%s\n%s\n' "$_w" "$J/out/${_m##*/}"
    else
      rm -f "$_m"
    fi
  done
}`

// vmLimit is a shell function that runs a command with no input and no
// output, for 90 seconds at most. (bash 3.2 of macOS has no "timeout".)
const vmLimit = `_vm_limit() {
  "$@" </dev/null >/dev/null 2>&1 &
  _s=$!
  _t=0
  while kill -0 "$_s" 2>/dev/null && [ "$_t" -lt 90 ]; do sleep 1; _t=$((_t+1)); done
  kill "$_s" 2>/dev/null
  wait "$_s" 2>/dev/null
}`

// vmSimErase is a shell function that erases the content of all Simulators,
// when no other job runs in the VM. The devices and their names stay. The
// data of the Simulators is the biggest user of the disk of a build VM (2 to
// 7 GB for each device that jobs used), and a job must not need the content
// that an earlier job left in a Simulator. macOS gives the space back in the
// background (measured: 40 GB in about 10 minutes), so the function waits
// until the free space is $1 KiB, for 5 minutes at most, and it stops the
// wait when the free space does not grow for 30 seconds. It needs vmActive
// and vmLimit.
const vmSimErase = `_vm_free_kb() { df -Pk "$HOME" 2>/dev/null | awk 'NR==2 {print $4}'; }
_vm_sim_erase() {
  command -v xcrun >/dev/null 2>&1 || return 0
  [ -z "$(_vm_active)" ] || return 0
  _vm_limit xcrun simctl shutdown all
  _vm_limit xcrun simctl erase all
  _e=0; _still=0; _was=$(_vm_free_kb)
  while [ "$_e" -lt "${GC_VM_ERASE_WAIT_S:-300}" ] && [ "$_still" -lt 6 ]; do
    _now=$(_vm_free_kb)
    [ -n "$_now" ] && [ "$_now" -ge "$1" ] 2>/dev/null && break
    if [ "${_now:-0}" -gt "${_was:-0}" ] 2>/dev/null; then _still=0; else _still=$((_still+1)); fi
    _was=$_now; sleep 5; _e=$((_e+5))
  done
  echo "== macos job: low disk: erased the content of all Simulators (the devices stay); $(_vm_free_kb) KiB free now"
}`

// vmDiskRescue runs before the patch goes to the VM. With a full disk the
// patch cannot be written, and the job ends before its script (and
// vmDiskGuard) starts. Below 2 GiB of free space it erases the Simulators
// (override the value with GC_VM_RESCUE_KB in tests).
func vmDiskRescue(id string) string {
	return `J="$HOME/gc-jobs"; ID=` + shellQuote(id) + `; ` + vmBoot + "\n" + vmActive + "\n" + vmLimit + "\n" + vmSimErase + `
_f=$(df -Pk "$HOME" 2>/dev/null | awk 'NR==2 {print $4}')
if [ -n "$_f" ] && [ "$_f" -lt "${GC_VM_RESCUE_KB:-2097152}" ] 2>/dev/null; then _vm_sim_erase "${GC_VM_RESCUE_KB:-2097152}"; fi`
}

// vmSimClean shuts down the Simulators that earlier jobs left on, when no
// other job runs in the VM. A Simulator that is on uses about 250 processes,
// and the user of a VM of 8 to 10 GB has a limit of 1333: with some
// Simulators of old jobs, the compiler cannot start ("posix_spawn failed:
// Resource temporarily unavailable"). It also writes the process count to
// the job log.
const vmSimClean = vmActive + "\n" + vmLimit + `
if [ -z "$(_vm_active)" ] && command -v xcrun >/dev/null 2>&1; then
  _n=$(xcrun simctl list devices 2>/dev/null | grep -c '(Booted)')
  if [ "${_n:-0}" -gt 0 ] 2>/dev/null; then
    _vm_limit xcrun simctl shutdown all
    echo "== macos job: stopped $_n Simulator(s) of earlier jobs"
  fi
fi
echo "== macos job: $(ps -x 2>/dev/null | wc -l | tr -d ' ') of $(ulimit -u) processes in use"`

// vmDiskGuard keeps the build VM disk above the free-space watermark (default
// 15 GiB; override with GC_VM_MIN_FREE_KB in tests). Because build VMs keep
// per-issue DerivedData and warm Simulators across jobs, old other issues'
// folders under $J/work/*/* are pruned oldest-first only when free space drops
// below the watermark. The active job folder $W and output folder $OUT are
// never deleted, and the folders of the other jobs that run now (vmJobMark)
// are not deleted. A mark of a job that does not run (the VM stopped during
// the job) is deleted. The results of a job with a run folder stay: the broker did
// not copy them yet (copyResults). Before it deletes a work folder, the guard erases the
// content of the Simulators (vmSimErase): that data is bigger than the work
// folders, and a work folder has the build data that makes the next job fast.
const vmDiskGuard = vmActive + "\n" + vmLimit + "\n" + vmSimErase + `
MIN_FREE_KB="${GC_VM_MIN_FREE_KB:-15728640}"
_free=$(_vm_free_kb)
if [ -n "$_free" ] && [ "$_free" -lt "$MIN_FREE_KB" ] 2>/dev/null; then
  echo "== macos job: low disk (${_free} KiB free < ${MIN_FREE_KB} KiB); pruning old build data"
  xcrun simctl delete unavailable >/dev/null 2>&1 || true
  _vm_sim_erase "$MIN_FREE_KB"
  _keep=$(_vm_active)
  for _o in "$J/out"/*; do
    [ -e "$_o" ] || continue
    [ "$_o" = "$OUT" ] && continue
    [ -e "$J/run/${_o##*/}" ] && continue
    printf '%s\n' "$_keep" | grep -Fxq -- "$_o" && continue
    rm -rf "$_o"
  done
  while IFS= read -r _d; do
    [ -d "$_d" ] || continue
    [ "$_d" = "$U" ] && continue
    printf '%s\n' "$_keep" | grep -Fxq -- "$_d" && continue
    _free=$(_vm_free_kb)
    [ -n "$_free" ] && [ "$_free" -ge "$MIN_FREE_KB" ] 2>/dev/null && break
    echo "== macos job: pruning old workdir $_d"
    rm -rf "$_d"
  done < <(ls -1drt "$J/work"/*/* 2>/dev/null)
fi`

// vmFetch is a shell function that gets the commit $BASE and all branches of
// origin into the repository $1. The branches go to the names that start with $2,
// and a branch that origin deleted goes away. When the branches cannot be
// updated, but the commit is there, the job runs: most commands read only the
// commit, and that one is correct. _old then has a value, and the log of the job
// gets a warning.
//
// A work folder is a clone with --shared: it has no copy of the objects, and it
// reads them from the mirror. So git must not delete an object of the mirror
// (gc.pruneExpire), also when no branch has it any more.
const vmFetch = `_old=
_vm_fetch() {
  git -C "$1" -c gc.pruneExpire=never fetch --quiet --prune origin "$BASE" "+refs/heads/*:$2*" && return 0
  git -C "$1" -c gc.pruneExpire=never fetch --quiet origin "$BASE" && _old=1
}`

// jobScript is the bash script of one job in the build VM. It gets the
// GitHub token, and the test token (only with sp.TestAccount), in its
// environment from jobLaunch. Paths are relative to the VM home.
// Exit 90: sync failed; 91: the patch does not apply; else the command's code.
// slot is the number of the job among the jobs in the VM (GC_JOB_SLOT).
// With no repository (SubmitCheck), the command runs in an empty folder,
// with only the files of the patch. systemParts has what is different on Linux.
func jobScript(sp JobSpec, id, issue string, slot int) string {
	slug := cmp.Or(strings.ReplaceAll(sp.Repo, "/", "__"), "no-repository")
	var arts []string
	for _, a := range sp.Artifacts {
		arts = append(arts, shellQuote(filepath.Clean(a)))
	}
	q := shellQuote
	keepTest := `unset TEST_ACCOUNT_TOKEN`
	if sp.TestAccount != "" {
		keepTest = `export TEST_ACCOUNT_TOKEN`
	}
	// U is the unit that vmDiskGuard deletes. The clone of a test plan is one
	// folder deeper: prepare can put sibling repositories next to the clone,
	// and two plans that run together must not share them.
	work := `U="$J/work/"` + q(slug) + `/` + q(issue) + `; W="$U"`
	if sp.Test != nil {
		_, name, _ := strings.Cut(cmp.Or(sp.Repo, "/no-repository"), "/")
		work = `U="$J/work/"` + q(slug) + `/` + q(issue+".plan") + `; W="$U/"` + q(name)
	}
	sync := []string{`echo "== macos job $ID: no repository"`, `rm -rf "$W" && mkdir -p "$W" && cd "$W" || exit 90`}
	if sp.Repo != "" {
		sync = []string{
			`echo "== macos job $ID: sync ` + sp.Repo + ` at $BASE"`,
			`if [ ! -d "$M" ]; then git clone --bare --quiet ` + q(jobRemoteBase+sp.Repo+".git") + ` "$M" || { echo "== cannot clone the repo"; exit 90; }; fi`,
			vmFetch,
			`_vm_fetch "$M" refs/heads/ || { echo "== cannot fetch $BASE (push the base commit to GitHub)"; exit 90; }`,
			`if [ ! -d "$W/.git" ]; then git clone --quiet --shared --no-checkout "$M" "$W" || exit 90; fi`,
			`cd "$W" && _vm_fetch . refs/remotes/origin/ && git checkout --quiet -f --detach "$BASE" && git clean -fdq || { echo "== checkout failed"; exit 90; }`,
			`if [ -n "$_old" ]; then echo "== macos job $ID: WARNING: origin/* can be old, because the update of the branches failed (see above). The commit $BASE is correct."; fi`,
		}
	}
	prepare, before, after := systemParts(sp.OS)
	return logWords(sp.OS, strings.Join([]string{
		`exec 2>&1`,
		`export GH_TOKEN`,
		keepTest,
		`unset CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_API_KEY OPENAI_API_KEY`,
		`J="$HOME/gc-jobs"; ID=` + q(id) + `; BASE=` + q(sp.Base),
		`M="$J/mirrors/"` + q(slug) + `.git; ` + work,
		`OUT="$J/out/$ID"; P="$J/tmp/$ID.patch"`,
		`mkdir -p "$J/mirrors" "$(dirname "$W")" "$OUT/files" "$OUT/extra" "$J/tmp"`,
		vmSetupLock,
		vmSetupUnlock,
		vmActive,
		vmUse(),
		vmJobMark,
		`_use_start`,
		prepare,
		strings.Join(sync, "\n"),
		`touch "$U" 2>/dev/null || true`,
		`if [ -s "$P" ]; then git apply --binary --whitespace=nowarn "$P" || { echo "== the patch does not apply to $BASE"; exit 91; }; fi`,
		simDevicesRepair,
		vmDiskGuard,
		before,
		`_vm_unlock`,
		`_use_begin`,
		`echo "== macos job $ID: run in $W"`,
		`export GC_JOB_ID="$ID" GC_ARTIFACTS="$OUT/extra" GC_JOB_SLOT=` + strconv.Itoa(max(slot, 1)),
		`set -m`,
		// set -m gives the command its own process group (for cancel). macOS
		// bash 3.2 then prints "[1]+ Exit N <command>" to stderr at the end;
		// the command writes its stderr to stdout, and the shell stderr is
		// off during the wait.
		`bash -lc ` + q(sp.Cmd) + ` </dev/null 2>&1 8<&- 9<&- &`,
		`pid=$!; echo "$pid" > "$J/tmp/$ID.pid"`,
		`{ wait "$pid"; rc=$?; } 2>/dev/null`,
		`set +m`,
		`_use_end "$rc"`, // before the clean-up: it gives space back
		after,
		`echo "== macos job $ID: exit $rc"`,
		`cd "$W" && for a in ` + strings.Join(append(arts, "''"), " ") + `; do [ -n "$a" ] && [ -e "$a" ] && tar -cf - "$a" | tar -xf - -C "$OUT/files"; done`,
		`rm -f "$P" "$J/tmp/$ID.pid"`,
		`exit $rc`,
	}, "\n"))
}

// vmExec runs a job in the build VM on host m.
func vmExec(ctx context.Context, m *TartManager, jr *jobRun, logw *os.File) (int, error) {
	code, called := -1, false
	err := m.withVM(ctx, jr.buildKey, 0, func(conn VMConn) error {
		called = true
		var err error
		code, err = runJobOnConn(ctx, conn, jr, logw)
		return err
	})
	if err != nil && !called && ctx.Err() == nil {
		// The Mac could not give the VM: the job did no work.
		err = &errNotStarted{err}
	}
	return code, err
}

// errCopyBroke: the end of the copy did not come. The results are still in the VM,
// so the broker can copy them again.
var errCopyBroke = errors.New("the copy of the results broke off")

// pullArtifacts copies gc-jobs/out/<id> from the VM to <dir>/artifacts. It deletes
// nothing. After tar, the VM writes the line "GC-OUT rc=<exit code of tar>" to stderr:
// the end of the output alone does not show that all of it came. With no such line
// the error is errCopyBroke. unread is what tar said about files that it could not read
// ("": all results came). No folder in the VM means no results.
func pullArtifacts(conn VMConn, jr *jobRun) (unread string, err error) {
	out := "gc-jobs/out/" + jr.job.ID
	p, err := conn.Start("if [ -e " + out + " ]; then (cd " + out + " && tar -cf - .); fi; echo \"GC-OUT rc=$?\" >&2")
	if err != nil {
		return "", fmt.Errorf("%w: %w", errCopyBroke, err)
	}
	defer p.Close()
	rc, off, said := -1, false, ""
	errDone := make(chan struct{})
	go func() {
		defer close(errDone)
		sc := bufio.NewScanner(p.Stderr())
		for sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "GC-OUT rc="); ok {
				if n, e := strconv.Atoi(v); e == nil {
					rc = n
				}
				continue
			}
			off = off || vmOffRe.MatchString(line)
			if said == "" {
				said = line
			}
		}
		_, _ = io.Copy(io.Discard, p.Stderr()) // after a line that is too long
	}()
	_ = p.Stdin().Close()
	files, xerr := jr.files()
	if xerr == nil {
		xerr = extractTree(p.Stdout(), files, "artifacts", jr.grant.UID, jr.grant.GID, MaxJobArtifacts)
		files.Close()
	}
	_, _ = io.Copy(io.Discard, p.Stdout())
	<-errDone
	code, werr := p.Wait()
	switch {
	case off && rc < 0:
		return "", errJobLost
	case rc < 0 || rc > 128 || code != 0 || werr != nil: // more than 128: a signal stopped tar
		why := cmp.Or(said, "no end of the copy")
		if werr != nil {
			why = werr.Error()
		}
		return "", fmt.Errorf("%w: %s", errCopyBroke, why)
	case xerr != nil:
		return "", fmt.Errorf("copy artifacts: %w", xerr)
	case rc != 0:
		return cmp.Or(said, "tar: exit "+strconv.Itoa(rc)), nil
	}
	return "", nil
}

// copyResults copies the results of a job that ended to its work folder, and only then
// deletes them in the VM. When the connection breaks, it copies them again from the
// start, for jobReattachWait at most.
//
// The run folder of the job shows that its results are still needed: it stays until the
// broker has them or cannot get them. Results with no run folder go away with the next
// job (vmOldResults).
func copyResults(ctx context.Context, conn VMConn, jr *jobRun, note func(format string, a ...any)) error {
	id := jr.job.ID
	var broke time.Time
	for {
		if jr.left(ctx) {
			return errJobLeft
		}
		unread, err := pullArtifacts(conn, jr)
		switch {
		case errors.Is(err, errJobLost):
			return err // the results are on the disk of the VM, for the second run
		case errors.Is(err, errCopyBroke):
		case err != nil:
			cleanRun(conn, id)
			return err
		case jr.left(ctx):
			return errJobLeft // the next broker asks for the results again
		case unread != "":
			note("some results did not come, because they could not be read (%s)", unread)
			cleanRun(conn, id)
			return nil
		default:
			if !broke.IsZero() {
				note("the broker connected to the Mac again and copied all the results")
			}
			removeJob(conn, jr.spec.OS, id)
			return nil
		}
		if broke.IsZero() {
			broke = time.Now()
			note("the connection to the Mac broke (%v); the results are still in the VM and the broker copies them again", err)
		} else if time.Since(broke) > jobReattachWait {
			return fmt.Errorf("%w in %s", errMacGone, jobReattachWait)
		}
		stop := ctx.Done()
		if ctx.Err() != nil {
			stop = nil // a job that was cancelled, or at its time limit, gives its results too
		}
		select {
		case <-stop:
		case <-time.After(jobReattachStep):
		}
	}
}

// vmRemoveOut is a shell function that deletes the results folder $1. A container can
// write files as root into it, and a job can make folders that are read-only.
func vmRemoveOut(system string) string {
	fn, own := "", ""
	if system == osLinux {
		fn, own = linuxOwn+"\n", `_own "$1"; `
	}
	return fn + `_rm_out() {
  rm -rf "$1" 2>/dev/null && return 0
  ` + own + `chmod -R u+rwX "$1" 2>/dev/null
  rm -rf "$1" 2>/dev/null
}`
}

// vmOldResults deletes the results in the VM that nobody needs: those of a job that has
// no run folder (see copyResults) and does not run. It is a part of the preparation of
// each job, also when other jobs run in the VM. The folder of a job is there before its
// results are.
func vmOldResults(system, id string) string {
	return `J="$HOME/gc-jobs"; ID=` + shellQuote(id) + `; ` + vmBoot + "\n" + vmActive + "\n" + vmRemoveOut(system) + `
_keep=$(_vm_active); _n=0
for _o in "$J/out"/*; do
  [ -e "$_o" ] || continue
  [ -e "$J/run/${_o##*/}" ] && continue
  printf '%s\n' "$_keep" | grep -Fxq -- "$_o" && continue
  _rm_out "$_o" && _n=$((_n+1))
done
[ "$_n" -eq 0 ] || echo "== macos job: removed the old results of $_n job(s)"`
}

// extractTree writes the folders and regular files of a tar to the folder dst
// in root (made if missing). It skips links, refuses names that leave dst, and
// stops after limit bytes.
func extractTree(r io.Reader, root *os.Root, dst string, uid, gid int, limit int64) error {
	if err := makeFolder(root, dst, uid, gid); err != nil {
		return err
	}
	tr := tar.NewReader(r)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			if total == 0 && errors.Is(err, io.ErrUnexpectedEOF) {
				return nil // no artifacts: empty output
			}
			return fmt.Errorf("read archive: %w", err)
		}
		name := filepath.Clean(filepath.FromSlash(h.Name))
		if name == "." {
			continue
		}
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, ".."+string(filepath.Separator)) {
			return fmt.Errorf("archive has a bad name %q", h.Name)
		}
		parts := strings.Split(name, string(filepath.Separator))
		cur := dst
		dirs := parts[:len(parts)-1]
		if h.Typeflag == tar.TypeDir {
			dirs = parts
		}
		for _, p := range dirs {
			cur = filepath.Join(cur, p)
			if err := makeFolder(root, cur, uid, gid); err != nil {
				return err
			}
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		total += h.Size
		if total > limit {
			return fmt.Errorf("artifacts are bigger than %d bytes", limit)
		}
		f, err := createRegular(root, filepath.Join(dst, name), uid, gid)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, io.LimitReader(tr, h.Size))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
}
