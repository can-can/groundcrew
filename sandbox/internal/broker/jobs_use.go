package broker

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// A job can fail because the disk was full, or because no process could start. The
// text in its log does not prove that: a test can print the same words. So the job
// script measures the computer while the job runs (vmUse), and the broker decides with
// these numbers (jobUse.judge). The numbers do not go through the log: the command of
// the job can write there.

// Limits for the decision, in KiB. Tests set small ones.
var (
	// diskFullKB: with so little free space, the disk was full.
	diskFullKB int64 = 256 << 10
	// diskTightKB: below it, the disk was full if the log says so too. The script reads
	// the free space one time each second, so it can miss the lowest point.
	diskTightKB int64 = 2 << 20
	// diskNoiseKB: the system itself writes some data, and the numbers are not exact.
	diskNoiseKB int64 = 1 << 20
	// keepTries is how often a job tries to write its result to a full disk, one time
	// each second.
	keepTries = 15
)

// vmUse has the shell functions that measure a job. _use_start starts a loop that keeps
// the free space of the disks, the number of processes and the other jobs in its
// memory: a full disk takes no file. _use_stop ends the loop, which reads the numbers
// one more time, and takes its line. When the loop cannot start a process, its shell
// says "fork" on stderr, and bash 3.2 also ends: the line comes from the trap. bash 3.2
// runs this trap only in a shell of "( )", not in one of "<( )".
//
// The loop sleeps in the background and waits for that (_z): bash runs a trap only after
// a command in the foreground ends, but at once during "wait". So _use_stop does not wait
// for the end of the second. The second "wait" is for the sleep that the trap ended: no
// process stays. The signal for the sleep is KILL: a process that started a moment ago
// still has the traps of its shell, and a TERM is lost.
//
// _use_end runs after the command and before the clean-up. Only when the disk was almost
// full, it finds how much of the used space is of this job (_use_files, and Docker on a
// Linux machine). Each question has a time limit, and a number that is not known stays
// empty. _use_keep writes the line to the run folder of the job, for jobFollow.
//
// bash 3.2 of macOS has no BASHPID and no "wait" for "<( )", and "<<" needs a file.
func vmUse() string {
	return `_disk2=; _use=; _wp=; _tight=` + strconv.FormatInt(diskTightKB, 10) + `
_use_free() { df -Pk "$HOME" ${_disk2:+"$_disk2"} 2>/dev/null | awk 'NR > 1 { print $4 }'; }
_use_procs() { if [ -d /proc/self/task ]; then ps -L -u "$(id -u)" 2>/dev/null; else ps -x 2>/dev/null; fi | wc -l | tr -d ' '; }
_use_read() {
  set -- $(_use_free)
  if [ -n "$1" ]; then _s1=${_s1:-$1}; [ "$1" -ge "${_l1:-$1}" ] && [ -n "$_l1" ] || _l1=$1; [ "$1" -ge "$_tight" ] || _t=1; fi
  if [ -n "$2" ]; then _s2=${_s2:-$2}; [ "$2" -ge "${_l2:-$2}" ] && [ -n "$_l2" ] || _l2=$2; [ "$2" -ge "$_tight" ] || _t=1; fi
  _n=$(_use_procs); _p0=${_p0:-$_n}; [ "${_n:-0}" -le "${_pm:-0}" ] || _pm=$_n
  [ -z "$(_vm_active)" ] || _o=1
}
_use_loop() {
  _s1=; _s2=; _l1=; _l2=; _p0=; _pm=; _o=0; _t=0; _q=; _z=
  trap 'echo "use others=$_o tight=$_t procs=$_p0:$_pm disk1=$_s1:$_l1 disk2=$_s2:$_l2"' EXIT
  trap '_q=1; [ -z "$_z" ] || kill -9 "$_z" 2>/dev/null' TERM
  _use_read; echo "pid $(exec sh -c 'echo $PPID')"
  while [ -z "$_q" ] && kill -0 $$ 2>/dev/null; do
    sleep 1 >/dev/null 2>&1 & _z=$!
    { [ -z "$_q" ] || kill -9 "$_z"; wait "$_z"; [ -z "$_q" ] || wait "$_z"; } 2>/dev/null
    _z=; _use_read
  done
}
_use_start() {
  _use=; exec 8< <( (_use_loop) 2>&1 </dev/null)
  IFS=' ' read -r -t 30 _x _wp <&8; case "$_x:$_wp" in pid:*[!0-9]* | pid:) _wp=;; pid:*) ;; *) _wp=;; esac
}
_use_stop() {
  [ -n "$_wp" ] || return 0
  kill "$_wp" 2>/dev/null; _wp=; _nofork=0
  while IFS= read -r -t 30 _x <&8; do case "$_x" in "use "*) _use=${_x#use };; *fork*) _nofork=1;; esac; done
  exec 8<&-; [ -z "$_use" ] || _use="$_use nofork=$_nofork limit=$(ulimit -u)"
}
_use_ask() { _a=; IFS= read -r -t "$1" _a < <(shift; "$@" 2>/dev/null </dev/null); }
_use_where() { df -Pk "$1" 2>/dev/null | awk 'NR == 2 { print $1, $NF }'; }
_use_files() {
  _h=$(_use_where "$HOME")
  { find "$HOME" -xdev -path "$J" -prune -o -type f -cnewer "$_since" -exec du -k {} +
    for _d in "$U" "$OUT" "$J/run/$ID" /tmp/. /var/tmp/. "$(getconf DARWIN_USER_DIR 2>/dev/null)"; do
      [ -n "$_d" ] && [ -d "$_d" ] && [ "$(_use_where "$_d")" = "$_h" ] || continue
      case "$_d" in /*tmp/.) case "$HOME/" in "${_d%.}"*) continue;; esac;; esac
      find "$_d" -xdev -type f -cnewer "$_since" -exec du -k {} +
    done
  } | awk '{ s += $1 } END { printf "%d\n", s }'
}
_use_docker() { echo 0; }
_use_begin() {
  _use_stop; _since="$J/tmp/$ID.since"; : > "$_since"
  _use_start
}
_use_end() {
  _use_stop
  [ "$1" != 0 ] && [ -n "$_use" ] || { _use=; return 0; }
  _use="$_use run=1 min=$MIN_FREE_KB"
  case "$_use" in *" tight=1 "*) ;; *) return 0;; esac
  [ ! -e "$J/run/$ID/stop" ] || return 0
  set -- $(_use_free); _use="$_use end=$1:$2"
  _use_ask 120 _use_files; _f=$_a; _k=$(_use_docker)
  if [ -n "$_disk2" ]; then _use="$_use own=$_f:$_k"; elif [ -n "$_f" ] && [ -n "$_k" ]; then _use="$_use own=$((_f + _k)):"; fi
}
_use_keep() {
  _use_stop; rm -f "$J/tmp/$ID.since"
  [ "$_rc" != 0 ] && [ -n "$_use" ] && [ -d "$J/run/$ID" ] || return 0
  rm -f "$J/run/$ID/spare"; _n=0
  until echo "$_use" 2>/dev/null > "$J/run/$ID/use.tmp" && [ -s "$J/run/$ID/use.tmp" ] && mv "$J/run/$ID/use.tmp" "$J/run/$ID/use"; do
    _n=$((_n+1)); [ "$_n" -lt ` + strconv.Itoa(keepTries) + ` ] || break; sleep 1
  done
}`
}

// linuxUse adds Docker to vmUse: its data can be on a disk of its own, and it grows when
// the job makes images, containers, volumes or build data. The size from before the
// command comes in the background (file 9), so the job does not wait for it.
const linuxUse = `_use_docker_kb() {
  docker system df --format '{{.Size}}' | awk '
    { n = $1 + 0; u = $1; gsub(/[0-9.]/, "", u); f = u == "TB" ? 1e12 : u == "GB" ? 1e9 : u == "MB" ? 1e6 : u == "kB" ? 1e3 : 1; s += n * f }
    END { if (NR) printf "%d\n", s / 1024 }'
}
if command -v docker >/dev/null 2>&1; then
  _use_ask 20 docker info --format '{{.DockerRootDir}}'
  for _d in "$_a" /var/lib/containerd; do
    [ -z "$_disk2" ] && [ -n "$_d" ] && [ -n "$(_use_where "$_d")" ] && [ "$(_use_where "$_d")" != "$(_use_where "$HOME")" ] && _disk2=$_d
  done
  exec 9< <(_use_docker_kb 2>/dev/null </dev/null)
  _use_docker() {
    _k0=; IFS= read -r -t 30 _k0 <&9
    _use_ask 60 _use_docker_kb
    [ -z "$_k0" ] || [ -z "$_a" ] || echo "$((_a > _k0 ? _a - _k0 : 0))"
  }
fi`

// diskUse is what the script measured for one disk, in KiB. -1: not known.
type diskUse struct {
	start, low int64 // the free space when the command started, and the lowest
	end        int64 // the free space when the command ended
	own        int64 // the data that the job wrote and that is still there at the end
}

// jobUse is what the script of a job measured (vmUse).
type jobUse struct {
	ran     bool // the command of the job started
	others  bool // a different job ran at the same time
	minFree int64
	disks   []diskUse
	procs   struct{ start, most, limit int64 }
	noFork  bool // the script itself could not start a process
}

// parseUse reads the line of _use_keep. A part that is missing or not good is not known.
func parseUse(line string) *jobUse {
	part := map[string][]int64{}
	for _, f := range strings.Fields(line) {
		k, v, _ := strings.Cut(f, "=")
		for _, s := range strings.Split(v, ":") {
			n, err := strconv.ParseInt(s, 10, 64)
			if err != nil || n < 0 {
				n = -1
			}
			part[k] = append(part[k], n)
		}
	}
	at := func(k string, i int) int64 {
		if i < len(part[k]) {
			return part[k][i]
		}
		return -1
	}
	u := &jobUse{ran: at("run", 0) == 1, others: at("others", 0) != 0, minFree: at("min", 0), noFork: at("nofork", 0) == 1}
	u.procs.start, u.procs.most, u.procs.limit = at("procs", 0), at("procs", 1), at("limit", 0)
	for i, k := range []string{"disk1", "disk2"} {
		if d := (diskUse{start: at(k, 0), low: at(k, 1), end: at("end", i), own: at("own", i)}); d.start >= 0 && d.low >= 0 {
			u.disks = append(u.disks, d)
		}
	}
	return u
}

// cause is why a job failed, if the computer had no space or no process left.
type cause struct {
	fault  string // faultDiskFull, faultProcLimit, or "": neither
	own    bool   // the job itself used it all: a second run fails in the same way
	detail string // the numbers
}

var (
	diskFullRe  = regexp.MustCompile(`(?i)no space left on device|disk is full`)
	procLimitRe = regexp.MustCompile(`(?i)(fork|posix_spawn)[^\n]{0,200}resource temporarily unavailable`)
)

// judge finds the cause of a job that failed. logHas reports if the log has a text. The
// text alone decides nothing. A nil u (a job from before this version) has no cause.
func (u *jobUse) judge(logHas func(*regexp.Regexp) bool) cause {
	if u == nil {
		return cause{}
	}
	for _, d := range u.disks {
		if d.low <= diskFullKB || d.low < diskTightKB && logHas(diskFullRe) {
			return cause{faultDiskFull, u.ownDisk(d), d.say()}
		}
	}
	p := u.procs
	near := p.limit > 0 && p.most >= p.limit/10*9
	if (near || u.noFork) && logHas(procLimitRe) {
		c := cause{fault: faultProcLimit, own: u.ran && !u.others && near && p.start >= 0 && p.start < p.limit/2}
		if near {
			c.detail = fmt.Sprintf("%d processes at the start, %d at the most, the limit is %d", p.start, p.most, p.limit)
		}
		return c
	}
	return cause{}
}

// ownDisk reports if the job itself filled the disk d. It did not when the space was too
// small before the command (below the value at which vmDiskGuard cleans), or when other
// programs took a part without which the disk was not full. What they took is the space
// that is gone at the end and is not in the data of the job. Space that came back was of
// the job, but with a different job at the same time nobody knows whose it was.
func (u *jobUse) ownDisk(d diskUse) bool {
	if !u.ran || d.start < u.minFree || d.end < 0 || d.own < 0 {
		return false
	}
	gone := d.start - d.end
	if u.others {
		gone = d.start - d.low
	}
	return gone-d.own <= max(diskNoiseKB, (d.start-d.low)/10)
}

func (d diskUse) say() string {
	if d.start < 0 {
		return ""
	}
	return fmt.Sprintf("%s free at the start, %s at the lowest", gib(d.start), gib(d.low))
}

func gib(kb int64) string { return fmt.Sprintf("%.1f GiB", float64(kb)/(1<<20)) }

// ownText is what the agent reads when its job used all of something.
func (c cause) ownText() string {
	what, less := "filled the disk of the build VM", "Use less disk space"
	if c.fault == faultProcLimit {
		what, less = "used all processes of the build VM", "Start fewer processes"
	}
	return fmt.Sprintf("this job %s: %s. The broker does not run it again. %s, then send the job again. %s", what, c.detail, less, logToo)
}

// logToo goes with each cause that does not exclude a failure of the code.
const logToo = "The log can also show failures of the code"

// logHas gives a function that searches the last part of the job log in the results
// folder dir. It reads the log only when it is necessary, and one time.
func logHas(dir *os.Root) func(*regexp.Regexp) bool {
	var b []byte
	return func(re *regexp.Regexp) bool {
		if b == nil {
			b = logEnd(dir)
		}
		return re.Match(b)
	}
}
