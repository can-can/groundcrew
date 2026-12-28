package broker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

func TestParseTartHosts(t *testing.T) {
	got, err := ParseTartHosts("mini, studio")
	must(t, err)
	if !reflect.DeepEqual(got, []string{"mini", "studio"}) {
		t.Fatalf("got %v", got)
	}
	// The form of the change-over is read too.
	got, err = ParseTartHosts("mini=agent:")
	must(t, err)
	if !reflect.DeepEqual(got, []string{"mini"}) {
		t.Fatalf("got %v", got)
	}
	if got, err := ParseTartHosts(" "); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	for _, bad := range []string{"Mini", "a,a", "../x", "a b", "-a"} {
		if _, err := ParseTartHosts(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
	// A host name was the SSH form. The error says what to do.
	if _, err := ParseTartHosts("mini=mac-mini.local"); err == nil || !strings.Contains(err.Error(), "no SSH") {
		t.Errorf("SSH form: %v", err)
	}
}

func TestPageShowsIfAMacIsConnected(t *testing.T) {
	f := newPageFix(t)
	on := false
	f.a.Pool = &TartPool{Hosts: []TartHost{{Name: "mini", M: NewTartManager(newFakeGate(), TartConfig{StateDir: t.TempDir()}), Online: func() bool { return on }}}}
	if m := f.a.State().Macs; len(m) != 1 || m[0].Online {
		t.Fatalf("%+v", m)
	}
	on = true
	if m := f.a.State().Macs; !m[0].Online {
		t.Fatalf("%+v", m)
	}
}

func TestParseHostInts(t *testing.T) {
	got, err := ParseHostInts("studio=8192")
	must(t, err)
	if got["studio"] != 8192 || len(got) != 1 {
		t.Fatalf("got %v", got)
	}
	for _, bad := range []string{"studio", "studio=x", "studio=0", "studio=-1"} {
		if _, err := ParseHostInts(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func newTwoHostPool(t *testing.T) (p *TartPool, m1, m2 *TartManager) {
	t.Helper()
	root := t.TempDir()
	m1 = NewTartManager(newFakeGate(), TartConfig{StateDir: filepath.Join(root, "tart")})
	m2 = NewTartManager(newFakeGate(), TartConfig{StateDir: filepath.Join(root, "tart", "studio")})
	return &TartPool{Hosts: []TartHost{{Name: "mini", M: m1}, {Name: "studio", M: m2}}}, m1, m2
}

func TestTartPoolClaimForJobs(t *testing.T) {
	p, m1, m2 := newTwoHostPool(t)
	ctx := context.Background()
	bk := key.Key{Platform: key.PlatformCore, Scope: "w1", Agent: "a1", Kind: key.KindBuild, TaskID: "macos"}
	// A new key takes the first free Mac; the next job takes the other one.
	if got, slot := p.claim("", bk.ID(), "f1", false, "", nil); got != m1 || slot != 1 {
		t.Fatal("the first claim did not give the first Mac")
	}
	if got, _ := p.claim("", "other", "f1", false, "", nil); got != m2 {
		t.Fatal("the second claim did not give the free Mac")
	}
	if got, _ := p.claim("", "third", "f1", false, "", nil); got != nil {
		t.Fatal("a third claim must find no free Mac")
	}
	// The default is one job for each Mac: no second job in the VM of the key.
	if got, _ := p.claim("", bk.ID(), "f2", false, "", nil); got != nil {
		t.Fatal("a Mac with the default limit took a second job")
	}
	p.unclaim(m1, 1)
	p.unclaim(m2, 1)
	// A Mac that has the build VM of the key is chosen first when it is free.
	called := false
	must(t, m2.withVM(ctx, bk, 0, func(VMConn) error { called = true; return nil }))
	if !called || m2.hasRun() {
		t.Fatalf("withVM: called=%v hasRun=%v", called, m2.hasRun())
	}
	if got, _ := p.claim("", bk.ID(), "f1", false, "", nil); got != m2 {
		t.Fatal("claim did not prefer the Mac with the build VM")
	}
	p.unclaim(m2, 1)
}

// A test plan goes into the VM of its key that has a free place, also when a
// different Mac is free. A command takes the free Mac.
func TestTartPoolAPlanFillsAVMFirst(t *testing.T) {
	p, m1, m2 := newTwoHostPool(t)
	p.Hosts[1].Plans = 2 // studio
	m2.withVM(context.Background(), key.Key{Platform: key.PlatformCore, Scope: "w1", Agent: "a1", Kind: key.KindBuild, TaskID: "macos"}, 0, func(VMConn) error { return nil })
	id := key.Key{Platform: key.PlatformCore, Scope: "w1", Agent: "a1", Kind: key.KindBuild, TaskID: "macos"}.ID()
	if m, slot := p.claim("", id, "f1", true, "", nil); m != m2 || slot != 1 {
		t.Fatal("the first plan goes to the Mac with the build VM")
	}
	if m, _ := p.claim("", "other", "f1", true, "", nil); m != m1 {
		t.Fatal("a plan of a different key takes the free Mac")
	}
	p.unclaim(m1, 1)
	if m, slot := p.claim("", id, "f2", true, "", nil); m != m2 || slot != 2 {
		t.Fatal("the second plan did not go into the same VM")
	}
	if m, _ := p.claim("", id, "f3", true, "", nil); m != m1 {
		t.Fatal("the third plan takes the free Mac")
	}
	p.unclaim(m1, 1)
	p.unclaim(m2, 2)
	// After a fault of the Mac, no new plan goes there for a time.
	p.cool(m2, time.Minute)
	if m, _ := p.claim("", id, "f2", true, "", nil); m != m1 {
		t.Fatal("a plan went to a Mac that had a fault")
	}
}

// A Mac that permits two jobs takes a second job of the same key in the same
// VM, when no Mac is free.
func TestTartPoolTwoJobsInOneVM(t *testing.T) {
	p, m1, m2 := newTwoHostPool(t)
	p.Hosts[1].Jobs = 2 // studio
	claim := func(keyID, folder string, join bool) (*TartManager, int) {
		t.Helper()
		return p.claim("", keyID, folder, false, "", map[string]bool{"studio": !join})
	}
	// A free Mac comes first: the two jobs of k go to the two Macs.
	if got, slot := claim("k", "f1", true); got != m1 || slot != 1 {
		t.Fatalf("job 1: slot %d", slot)
	}
	if got, slot := claim("k", "f2", true); got != m2 || slot != 1 {
		t.Fatalf("job 2: slot %d", slot)
	}
	// No Mac is free. The work folder f2 is in use in the VM on studio.
	if got, _ := claim("k", "f2", true); got != nil {
		t.Fatal("two jobs with the same work folder ran together in one VM")
	}
	// A job of a different key needs a different VM.
	if got, _ := claim("other", "f3", true); got != nil {
		t.Fatal("a job of a different key went into the VM")
	}
	// When a job in front holds studio, the job waits.
	if got, _ := claim("k", "f3", false); got != nil {
		t.Fatal("the job joined the VM on a Mac that is held")
	}
	// The job joins the VM on studio as number 2. The Mac mini permits one job.
	if got, slot := claim("k", "f3", true); got != m2 || slot != 2 {
		t.Fatalf("job 3: got studio=%v slot %d", got == m2, slot)
	}
	// The limit of studio is 2.
	if got, _ := claim("k", "f4", true); got != nil {
		t.Fatal("a third job went into the VM")
	}
	// Job 2 ends: its number is free again, and so is its folder.
	p.unclaim(m2, 1)
	if got, slot := claim("k", "f2", true); got != m2 || slot != 1 {
		t.Fatalf("job 4: got studio=%v slot %d", got == m2, slot)
	}
	// A Mac that is not connected takes no second job.
	p.unclaim(m2, 1)
	p.Hosts[1].Online = func() bool { return false }
	if got, _ := claim("k", "f5", true); got != nil {
		t.Fatal("a job joined the VM of a Mac that is not connected")
	}
}

// A Mac that is not connected gets no job: the job waits in the queue.
func TestTartPoolSkipsAMacThatIsNotConnected(t *testing.T) {
	p, m1, m2 := newTwoHostPool(t)
	on := false
	p.Hosts[0].Online = func() bool { return on }
	if got, _ := p.claim("", "k", "f", false, "", nil); got != m2 {
		t.Fatal("the job did not go to the connected Mac")
	}
	if got, _ := p.claim("", "k2", "f", false, "", nil); got != nil {
		t.Fatal("a job went to a Mac that is not connected")
	}
	on = true
	if got, _ := p.claim("", "k2", "f", false, "", nil); got != m1 {
		t.Fatal("the Mac got no job after it connected")
	}
}

func TestKeyKindBuildRefusedFromShim(t *testing.T) {
	k := key.Key{Platform: key.PlatformCore, Scope: "w1", Agent: "a1", Kind: key.KindBuild, TaskID: "macos"}
	if k.Validate() == nil {
		t.Fatal("a build key must not pass Validate (shim requests)")
	}
}

// A person changes the Macs of the pool while jobs take places and free them.
func TestTartPoolChangesWhileJobsRun(t *testing.T) {
	p, m1, _ := newTwoHostPool(t)
	s := &JobService{Pool: p, Tick: time.Millisecond, MaxQueue: 1000, PerKey: 1000, Exec: func(_ context.Context, m *TartManager, _ *jobRun, _ *os.File) (int, error) {
		if p.name(m) == "" {
			return 1, nil // the Mac went away while the job ran on it
		}
		time.Sleep(time.Millisecond)
		if p.name(m) == "" {
			return 1, nil
		}
		return 0, nil
	}}
	wd := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done; s.Drain() })

	stop, changed := make(chan struct{}), make(chan int)
	go func() { // a third Mac comes and goes, and a limit changes
		n := 0
		for {
			select {
			case <-stop:
				changed <- n
				return
			default:
			}
			p.AddHost(TartHost{Name: "air", M: NewTartManager(newFakeGate(), TartConfig{StateDir: filepath.Join(wd, "air")}), Jobs: 2})
			p.SetLimits("mini", 1+n%4, 1, 1)
			time.Sleep(time.Millisecond)
			for p.RemoveHost("air") != nil {
				time.Sleep(100 * time.Microsecond)
			}
			n++
		}
	}()
	var toks, ids []string
	for i := range 60 {
		tok := s.Grant(JobGrant{Key: key.Key{Platform: key.PlatformMultica, Scope: "w1", Agent: "a1", Kind: key.KindIssue, TaskID: "i" + strconv.Itoa(i)}, Workdir: wd, UID: os.Getuid(), GID: os.Getgid()})
		j, err := s.Submit(tok, testSpec, nil)
		must(t, err)
		toks, ids = append(toks, tok), append(ids, j.ID)
	}
	for i, id := range ids {
		if j, err := s.Wait(ctx, toks[i], id, 20*time.Second); err != nil || j.State != JobPassed || j.Host == "" {
			t.Errorf("%+v %v", j, err)
		}
	}
	close(stop)
	if n := <-changed; n < 2 {
		t.Fatalf("the Macs changed %d times", n)
	}
	if l := p.Macs(); len(l) != 2 || l[0].M != m1 {
		t.Fatalf("%+v", l)
	}
}

func TestTartPoolAddAndRemove(t *testing.T) {
	p, m1, m2 := newTwoHostPool(t)
	l := p.Macs()
	l[0].Name = "x"
	if p.name(m1) != "mini" {
		t.Fatal("Macs gave the data of the pool")
	}
	m, slot := p.claim("", "k", "f1", false, "", nil)
	if m != m1 {
		t.Fatal("the first Mac did not get the job")
	}
	var busy errBusy
	if err := p.RemoveHost("mini"); !errors.As(err, &busy) || !strings.Contains(err.Error(), "mini") {
		t.Fatalf("a job runs on the Mac: %v", err)
	}
	if err := p.RemoveHost("air"); !errors.Is(err, errNone) {
		t.Fatalf("%v", err)
	}
	// A new limit is good for the next job, and the job that runs stays.
	must(t, p.RemoveHost("studio"))
	if p.name(m2) != "" {
		t.Fatal("studio is there")
	}
	if got, _ := p.claim("", "k", "f2", false, "", nil); got != nil {
		t.Fatal("a second job with a limit of 1")
	}
	p.SetLimits("mini", 2, 3, 2)
	if got, n := p.claim("", "k", "f2", false, "", nil); got != m1 || n != 2 || p.lanes(m1) != 2 {
		t.Fatal("the new limit does not work")
	}
	p.SetLimits("mini", 1, 1, 1)
	p.unclaim(m1, slot)
	if err := p.RemoveHost("mini"); !errors.As(err, &busy) {
		t.Fatalf("job 2 runs: %v", err)
	}
	p.unclaim(m1, 2)
	p.noteFault(m1, faultDiskFull)
	must(t, p.RemoveHost("mini"))
	if len(p.Macs()) != 0 || len(p.notes) != 0 || len(p.jobs) != 0 {
		t.Fatalf("%+v %+v %+v", p.Macs(), p.notes, p.jobs)
	}
}
