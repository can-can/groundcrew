package broker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

const gb = 1 << 20 // in KiB

// fullByOthers is a job on a disk that a different program filled.
func fullByOthers() *jobUse {
	return &jobUse{ran: true, minFree: 15 * gb, disks: []diskUse{{start: 40 * gb, low: 0, end: 0, own: 2 * gb}}}
}

// The numbers decide. The words in the log alone decide nothing.
func TestTheCauseOfAFailure(t *testing.T) {
	const upper, lower = "cp: No space left on device", "failed to export layer: no space left on device"
	const noFork = "bash: fork: retry: Resource temporarily unavailable"
	disk := func(start, low, end, own int64) string {
		u := []string{}
		for _, n := range []int64{start, low, end, own} {
			u = append(u, gibKB(n))
		}
		return "others=0 tight=1 procs=20:30 disk1=" + u[0] + ":" + u[1] + " disk2=: nofork=0 limit=1333 run=1 min=15728640 end=" + u[2] + ": own=" + u[3] + ":"
	}
	procs := func(of string) string {
		return "others=0 tight=0 procs=" + of + " disk1=90000000:80000000 disk2=: nofork=0 limit=1333 run=1 min=15728640"
	}
	for name, c := range map[string]struct {
		line, log string
		fault     string
		own       bool
	}{
		"a lot of space, upper case":           {disk(40, 21, 21, 19), upper, "", false},
		"a lot of space, lower case":           {disk(40, 21, 21, 19), lower, "", false},
		"full, no words in the log":            {disk(40, 0, 0, 40), "", faultDiskFull, true},
		"almost full, lower case":              {disk(40, 1, 1, 39), lower, faultDiskFull, true},
		"almost full, no words":                {disk(40, 1, 1, 39), "", "", false},
		"the job gave its space back":          {disk(40, 0, 21, 19), lower, faultDiskFull, true},
		"a different program took the space":   {disk(40, 0, 0, 10), upper, faultDiskFull, false},
		"too little space before the command":  {disk(9, 0, 0, 9), upper, faultDiskFull, false},
		"what the job used is not known":       {strings.Replace(disk(40, 0, 0, 40), "own=41943040", "own=", 1), upper, faultDiskFull, false},
		"a different job ran, space came back": {strings.Replace(disk(40, 0, 30, 10), "others=0", "others=1", 1), upper, faultDiskFull, false},
		"a different job ran, this one did it": {strings.Replace(disk(40, 0, 0, 40), "others=0", "others=1", 1), upper, faultDiskFull, true},
		"full before the command":              {"others=0 tight=1 procs=20:30 disk1=100:0 disk2=: nofork=0 limit=1333", "", faultDiskFull, false},
		"the disk of Docker is full":           {strings.NewReplacer("disk2=:", "disk2=31457280:0", "end=20971520:", "end=20971520:0", "own=0:", "own=0:31457280").Replace(disk(20, 20, 20, 0)), lower, faultDiskFull, true},
		"process words, few processes":         {procs("200:300"), noFork, "", false},
		"all processes, no words":              {procs("200:1330"), "assertion failed", "", false},
		"the job used all processes":           {procs("200:1330"), noFork, faultProcLimit, true},
		"many processes before the job":        {procs("900:1330"), "posix_spawn failed: Resource temporarily unavailable", faultProcLimit, false},
		"the script could not start a process": {strings.Replace(procs("200:300"), "nofork=0", "nofork=1", 1), noFork, faultProcLimit, false},
		"a line that is not good":              {"disk1=x:y procs=", upper, "", false},
	} {
		got := parseUse(c.line).judge(func(re *regexp.Regexp) bool { return re.MatchString(c.log) })
		if got.fault != c.fault || got.own != c.own {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := (*jobUse)(nil).judge(nil); got != (cause{}) {
		t.Errorf("a job of an older version: %+v", got)
	}
}

func gibKB(n int64) string {
	b := []byte{}
	for n *= gb; n > 0 || len(b) == 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// eater is a different program that fills the disk. A greedy one also takes the space
// that comes back. stop ends it and deletes its file.
func eater(t *testing.T, file string, greedy bool) (stop func()) {
	f, err := os.Create(file)
	if err != nil {
		t.Error(err)
		return func() {}
	}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for size := 1 << 20; ; {
			select {
			case <-quit:
				return
			default:
			}
			if _, err := f.Write(make([]byte, size)); err == nil {
				continue
			}
			if size == 4096 && !greedy {
				return
			}
			size = 4096
			time.Sleep(time.Millisecond)
		}
	}()
	return func() { close(quit); <-done; f.Close(); _ = os.Remove(file) }
}

func waitWakeLong(t *testing.T, fw *fakeWaker) wakeCall {
	t.Helper()
	select {
	case c := <-fw.gotCall:
		return c
	case <-time.After(90 * time.Second):
		t.Fatal("no wake-up: the broker hangs")
		return wakeCall{}
	}
}

// The scenarios on a real small disk, with the real script of a job, the queue and the
// wake-up. /dev/shm of a container is a disk of 64 MiB.
func TestAFullDisk(t *testing.T) {
	const shm = "/dev/shm"
	x, err := localConn{"/"}.Run(context.Background(), "df -Pk "+shm+" | awk 'NR == 2 { print $2 }'", nil)
	if size := strings.TrimSpace(string(x)); err != nil || size != "65536" {
		t.Skipf("%s is not a disk of 64 MiB: %q %v", shm, size, err)
	}
	full, tight, noise, tries := diskFullKB, diskTightKB, diskNoiseKB, keepTries
	diskFullKB, diskTightKB, diskNoiseKB, keepTries = 512, 4096, 4096, 2
	t.Cleanup(func() { diskFullKB, diskTightKB, diskNoiseKB, keepTries = full, tight, noise, tries })

	const probe = `touch "$HOME/started"; until ! head -c 65536 /dev/zero 2>/dev/null >> probe; do sleep 0.1; done; `
	for _, c := range []struct {
		name, cmd  string
		linux, eat bool // a Linux job; a different program fills the disk in the first run
		keepsOn    bool // it does so in the second run too
		greedy     bool // it leaves no room for the result
		holds      int  // MiB that are not free before the job
		state      string
		runs       int
		fault      string
		says, not  string
	}{
		{name: "1 the words, and a lot of space", cmd: `echo "No space left on device"; echo "no space left on device"; exit 1`,
			state: JobFailed, runs: 1, says: "No space left on device", not: "fault of"},
		{name: "2 a different program fills the disk", cmd: `[ ! -e "$HOME/second" ] || exit 0; ` + probe + `exit 1`, eat: true,
			state: JobPassed, runs: 2, fault: faultDiskFull, not: "fault of"},
		{name: "2b it does so two times", cmd: probe + `exit 1`, eat: true, keepsOn: true,
			state: JobFailed, runs: 2, fault: faultDiskFull, says: "Send the job again later", not: "not a fault of the code"},
		{name: "2c too little space before the job", cmd: `head -c 80000000 /dev/zero > big; exit 1`, holds: 50,
			state: JobFailed, runs: 2, fault: faultDiskFull, says: "fault of the Mac", not: "this job filled"},
		{name: "3 the job fills the disk", cmd: `head -c 80000000 /dev/zero > big; echo "--- FAIL: TestReal"; exit 1`,
			state: JobFailed, runs: 1, says: "this job filled the disk of the build VM: 0.1 GiB free at the start, 0.0 GiB at the lowest", not: "fault of the"},
		{name: "3b the job fills the disk and cleans it", cmd: `head -c 80000000 /dev/zero > big; sleep 1.5; rm big; echo "no space left on device"; exit 1`,
			state: JobFailed, runs: 1, says: "this job filled the disk", not: "fault of the"},
		{name: "3c the images of a Linux job fill the disk", linux: true,
			cmd:   `head -c 80000000 /dev/zero > "$(cat "$FAKE_DOCKER/root")/layer"; echo 64MB > "$FAKE_DOCKER/size"; echo "failed to export layer: no space left on device"; exit 1`,
			state: JobFailed, runs: 1, says: "this job filled the disk of the Linux machine", not: "fault of the"},
		{name: "4 only the lower-case words, and a full disk", cmd: `[ ! -e "$HOME/second" ] || exit 0; ` + probe + `echo "failed to export layer: no space left on device"; exit 1`, eat: true,
			state: JobPassed, runs: 2, fault: faultDiskFull, not: "fault of"},
		{name: "5 the words and a full disk, and the job passes", cmd: `head -c 80000000 /dev/zero > big; echo "No space left on device"; exit 0`,
			state: JobPassed, runs: 1, not: "fault of"},
		{name: "6 no room for the result", cmd: `[ ! -e "$HOME/second" ] || exit 0; ` + probe + `exit 1`, eat: true, greedy: true,
			state: JobPassed, runs: 2, fault: faultDiskFull, not: "fault of"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, mk := vmJobFixture(t)
			disk, err := os.MkdirTemp(shm, "gc-test-")
			must(t, err)
			defer os.RemoveAll(disk)
			home, images := filepath.Join(disk, "home"), filepath.Join(disk, "images")
			must(t, os.Mkdir(home, 0o755))
			must(t, os.Mkdir(images, 0o755))
			must(t, os.WriteFile(filepath.Join(disk, "data"), make([]byte, c.holds<<20), 0o644))
			fake, conn := dockerFixture(t, home)
			must(t, os.WriteFile(filepath.Join(fake, "root"), []byte(images+"\n"), 0o644))
			must(t, os.WriteFile(filepath.Join(fake, "size"), []byte("0B\n"), 0o644))
			conn.set += "export GC_VM_MIN_FREE_KB=20000\n"

			s, e, fw, wd, tok := faultFixture(t, func(run int, jr *jobRun, logw *os.File) (int, error) {
				if run == 2 {
					must(t, os.WriteFile(filepath.Join(home, "second"), nil, 0o644))
				}
				_ = os.Remove(filepath.Join(home, "started"))
				over, eaten := make(chan struct{}), make(chan struct{})
				go func() {
					defer close(eaten)
					for c.eat && (run == 1 || c.keepsOn) {
						if _, err := os.Stat(filepath.Join(home, "started")); err == nil {
							stop := eater(t, filepath.Join(disk, "eaten"), c.greedy)
							<-over
							stop()
							return
						}
						time.Sleep(20 * time.Millisecond)
					}
				}()
				code, err := runJobOnConn(context.Background(), conn, jr, logw)
				close(over)
				<-eaten
				return code, err
			})
			sp := mk("0123456789abcdef", "i1", c.cmd).spec
			if c.linux {
				sp.OS = osLinux
				s.Pool.mu.Lock()
				s.Pool.Hosts[0].OS = osLinux
				s.Pool.mu.Unlock()
				k := key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i1"}
				tok = s.Grant(JobGrant{Key: k, Workdir: wd, Linux: true, UID: os.Getuid(), GID: os.Getgid()})
			}
			start := time.Now()
			j, err := s.Submit(tok, sp, nil)
			must(t, err)
			w := waitWakeLong(t, fw)
			got := readResult(t, wd, j.ID)
			t.Logf("%s after %d run(s) in %s, fault %q, error %q", got.State, e.runs, time.Since(start).Round(time.Second), got.Fault, got.Error)
			if got.State != c.state || e.runs != c.runs || got.Fault != c.fault ||
				!strings.Contains(w.instruction, c.says) || strings.Contains(w.instruction, c.not) {
				t.Fatalf("result %+v, %d runs, wake-up:\n%s", got, e.runs, w.instruction)
			}
			if c.runs == 1 && c.state == JobFailed {
				t.Logf("the wake-up:\n%s", w.instruction)
			}
			// The agent sees the failures of its tests too.
			if c.name == "3 the job fills the disk" && (!strings.Contains(w.instruction, "--- FAIL: TestReal") || !strings.Contains(w.instruction, logToo)) {
				t.Fatal("the wake-up does not show the failure of the test")
			}
		})
	}
}

// The script counts the processes while the command runs.
func TestAJobThatUsesAllProcesses(t *testing.T) {
	home, mk := vmJobFixture(t)
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "ps"), []byte("#!/bin/sh\nn=100; [ ! -e \"$HOME/many\" ] || n=990\nseq $n\n"), 0o755))
	conn := dockerConn{localConn{home}, "export PATH='" + bin + "':\"$PATH\"; ulimit -p 1000 2>/dev/null || ulimit -u 1000\n"}
	jr := mk("0123456789abcdef", "i1", `touch "$HOME/many"; sleep 2; exit 1`)
	var log strings.Builder
	code, err := runJobOnConn(context.Background(), conn, jr, &log)
	must(t, err)
	got := jr.use.judge(func(re *regexp.Regexp) bool {
		return re.MatchString("fork: Resource temporarily unavailable")
	})
	if code != 1 || got.fault != faultProcLimit || !got.own || got.detail != "100 processes at the start, 990 at the most, the limit is 1000" {
		t.Fatalf("exit %d, %+v, %+v, log:\n%s", code, got, jr.use, log.String())
	}
}

// longPauses makes each pause of the measuring loop 10 minutes long, so a job that waits
// for the end of a pause hangs. left gives the processes of the loops (the loop and its
// pause) that still run. The other parts of the broker that sleep for 1 second do not
// have the token of the job.
func longPauses(t *testing.T, home string) (conn dockerConn, left func() []string) {
	t.Helper()
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "sleep"), []byte(`#!/bin/sh
[ "$*" = 1 ] && [ -n "${GH_TOKEN+x}" ] || exec /bin/sleep "$@"
echo "$$ $PPID" >> "$HOME/pauses"
exec /bin/sleep 600
`), 0o755))
	return dockerConn{localConn{home}, "export PATH='" + bin + "':\"$PATH\"\n"}, func() []string {
		b, _ := os.ReadFile(filepath.Join(home, "pauses"))
		return slices.DeleteFunc(strings.Fields(string(b)), func(pid string) bool {
			// A process that ended has no command line, also before its parent knows it.
			line, _ := os.ReadFile("/proc/" + pid + "/cmdline")
			return !strings.Contains(string(line), "sleep\x00600") && !strings.Contains(string(line), "/gc-jobs/run/")
		})
	}
}

// The measuring stops at once when the command ends, and no process of it stays: also
// not after a cancel, after a new start of the broker, or for a job that no broker follows.
func TestTheMeasuringStopsAtOnce(t *testing.T) {
	// The command runs on until the loop is in a pause and the file go-on is there.
	const cmd = `until kill -0 $(tail -n 1 "$HOME/pauses" 2>/dev/null) 2>/dev/null; do sleep 0.05; done
touch "$HOME/started"; until [ -e "$HOME/go-on" ]; do sleep 0.05; done; exit 1`
	const id = "0123456789abcdef"
	type fix struct {
		home string
		conn dockerConn
		mk   func(id, issue, cmd string) *jobRun
		log  strings.Builder
	}
	goOn := func(f *fix) { must(t, os.WriteFile(filepath.Join(f.home, "go-on"), nil, 0o644)) }
	// run calls then when the command runs, and gives the end of the job.
	run := func(f *fix, jr *jobRun, then func(cancel context.CancelFunc)) (int, error) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		over, told := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(told)
			for {
				if _, err := os.Stat(filepath.Join(f.home, "started")); err == nil {
					then(cancel)
					return
				}
				select {
				case <-over:
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		}()
		code, err := runJobOnConn(ctx, f.conn, jr, &f.log)
		close(over)
		<-told
		return code, err
	}
	// leave is a stop of the broker: the job stays.
	leave := func(t *testing.T, f *fix) {
		t.Helper()
		jr := f.mk(id, "i1", cmd)
		jr.keep = true
		if _, err := run(f, jr, func(cancel context.CancelFunc) { cancel() }); !errors.Is(err, errJobLeft) {
			t.Fatalf("error %v, log:\n%s", err, f.log.String())
		}
	}
	for name, do := range map[string]func(t *testing.T, f *fix){
		"the command ends": func(t *testing.T, f *fix) {
			jr := f.mk(id, "i1", cmd)
			code, err := run(f, jr, func(context.CancelFunc) { goOn(f) })
			if err != nil || code != 1 {
				t.Fatalf("exit %d, error %v, log:\n%s", code, err, f.log.String())
			}
			if jr.use == nil || !jr.use.ran || len(jr.use.disks) != 1 {
				t.Fatalf("the numbers did not come: %+v", jr.use)
			}
		},
		"a cancel": func(t *testing.T, f *fix) {
			jr := f.mk(id, "i1", cmd)
			code, err := run(f, jr, func(cancel context.CancelFunc) { jr.cancelled.Store(true); cancel() })
			if err != nil || code != 143 {
				t.Fatalf("exit %d, error %v, log:\n%s", code, err, f.log.String())
			}
		},
		"a new start of the broker": func(t *testing.T, f *fix) {
			leave(t, f)
			jr := f.mk(id, "i1", cmd)
			jr.keep, jr.resumed = true, true
			code, err := run(f, jr, func(context.CancelFunc) { goOn(f) })
			if err != nil || code != 1 || jr.use == nil {
				t.Fatalf("exit %d, error %v, numbers %+v, log:\n%s", code, err, jr.use, f.log.String())
			}
		},
		"a job that no broker follows": func(t *testing.T, f *fix) {
			leave(t, f)
			jr := f.mk("1123456789abcdef", "i2", "true")
			jr.alone = true
			if code, err := run(f, jr, func(context.CancelFunc) {}); err != nil || code != 0 {
				t.Fatalf("exit %d, error %v, log:\n%s", code, err, f.log.String())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			home, mk := vmJobFixture(t)
			conn, left := longPauses(t, home)
			do(t, &fix{home: home, conn: conn, mk: mk})
			end := time.Now().Add(30 * time.Second)
			for len(left()) > 0 && time.Now().Before(end) {
				time.Sleep(20 * time.Millisecond)
			}
			if pids := left(); len(pids) > 0 {
				t.Fatalf("processes of the measuring still run: %v", pids)
			}
		})
	}
}

// A stop can come directly after the start, before the process of the pause is ready for
// a signal.
func TestTheMeasuringStopsDirectlyAfterItsStart(t *testing.T) {
	home := t.TempDir()
	conn, left := longPauses(t, home)
	script := "_vm_active() { :; }\n" + vmUse() + `
for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
  _use_start; _use_stop
  [ -n "$_use" ] || { echo "stop $i gave no numbers"; exit 1; }
done`
	out, err := conn.Run(context.Background(), "export GH_TOKEN=x; /bin/bash -c "+shellQuote(script), nil)
	if err != nil || len(out) > 0 {
		t.Fatalf("error %v: %s", err, out)
	}
	if pids := left(); len(pids) > 0 {
		t.Fatalf("processes of the measuring still run: %v", pids)
	}
}
