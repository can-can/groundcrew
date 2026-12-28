package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// device is a Simulator of this plan. Only the runner makes, starts, stops
// and erases it. Its name has the place of the plan: gc-ipad-1.
type device struct {
	name    string // in the plan
	simName string
	family  string
	typeID  string
	model   string
	runtime string
	ios     string
	udid    string
	port    int // of the Maestro driver
}

type simType struct {
	Name    string `json:"name"`
	ID      string `json:"identifier"`
	Family  string `json:"productFamily"`
	ModelID string `json:"modelIdentifier"`
}

type simRuntime struct {
	ID        string    `json:"identifier"`
	Version   string    `json:"version"`
	Platform  string    `json:"platform"`
	Available bool      `json:"isAvailable"`
	Types     []simType `json:"supportedDeviceTypes"`
}

type simList struct {
	Runtimes []simRuntime `json:"runtimes"`
	Types    []simType    `json:"devicetypes"`
	Devices  map[string][]struct {
		Name      string `json:"name"`
		UDID      string `json:"udid"`
		State     string `json:"state"`
		Available bool   `json:"isAvailable"`
		TypeID    string `json:"deviceTypeIdentifier"`
	} `json:"devices"`
}

func (r *runner) simList(ctx context.Context) (*simList, error) {
	// The first simctl of a VM can take a long time.
	out, err := r.xcrun(ctx, 5*time.Minute, "simctl", "list", "-j")
	if err != nil {
		return nil, err
	}
	// A warning can be in front of the JSON.
	if i := strings.IndexByte(out, '{'); i > 0 {
		out = out[i:]
	}
	var l simList
	d := json.NewDecoder(strings.NewReader(out))
	if err := d.Decode(&l); err != nil {
		return nil, fmt.Errorf("simctl list: %w", err)
	}
	return &l, nil
}

func versionKey(v string) []int {
	var out []int
	for _, p := range strings.Split(v, ".") {
		n, _ := strconv.Atoi(p)
		out = append(out, n)
	}
	return out
}

var modelRe = regexp.MustCompile(`(\d+),(\d+)$`)

func modelKey(id string) []int {
	m := modelRe.FindStringSubmatch(id)
	if m == nil {
		return nil
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	return []int{a, b}
}

var stdPhoneRe = regexp.MustCompile(`^iPhone \d+$`)

// plainRuntimeRe is an iOS runtime for all models. A VM can have a second
// runtime of the same iOS for one new model ("iOS-27-2-iPhone19-4"), and the
// order of the two in the list changes.
var plainRuntimeRe = regexp.MustCompile(`SimRuntime\.iOS-[0-9-]+$`)

// pick finds the iOS and the exact model of a device of the plan. No match is
// an error of the plan, never a silent change.
func (l *simList) pick(want testplan.Device, ios string) (simRuntime, simType, error) {
	var rts []simRuntime // the newest iOS that fits
	for _, x := range l.Runtimes {
		if !x.Available || (x.Platform != "" && x.Platform != "iOS") || !strings.Contains(x.ID, "SimRuntime.iOS-") {
			continue
		}
		if ios != "" && x.Version != ios && !strings.HasPrefix(x.Version, ios+".") {
			continue
		}
		c := 1
		if len(rts) > 0 {
			c = slices.Compare(versionKey(x.Version), versionKey(rts[0].Version))
		}
		switch {
		case c > 0:
			rts = []simRuntime{x}
		case c == 0 && plainRuntimeRe.MatchString(x.ID):
			rts = append([]simRuntime{x}, rts...)
		case c == 0:
			rts = append(rts, x)
		}
	}
	if len(rts) == 0 {
		return simRuntime{}, simType{}, fmt.Errorf("this VM has no iOS %s Simulator runtime", ios)
	}
	var have []string
	for _, rt := range rts {
		tp, names := l.model(want, rt)
		if tp != nil {
			return rt, *tp, nil
		}
		have = append(have, names...)
	}
	if len(have) == 0 {
		return simRuntime{}, simType{}, &toolError{fmt.Errorf("simctl gave no %s models for iOS %s", want.Family, rts[0].Version)}
	}
	return simRuntime{}, simType{}, fmt.Errorf("iOS %s has no %s model %q; it has: %s", rts[0].Version, want.Family, want.Model, strings.Join(have, ", "))
}

// model finds the model of a device in one runtime, and gives the names of
// all models of the family.
func (l *simList) model(want testplan.Device, rt simRuntime) (best *simType, have []string) {
	// The model identifier is in devicetypes; the runtime tells which types it supports.
	info := map[string]simType{}
	for _, t := range l.Types {
		info[t.ID] = t
	}
	for _, t := range rt.Types {
		if full, ok := info[t.ID]; ok {
			t = full
		}
		if t.Family != want.Family && !(t.Family == "" && strings.HasPrefix(t.Name, want.Family)) {
			continue
		}
		have = append(have, t.Name)
		ok := strings.HasPrefix(t.Name, want.Model)
		if want.Model == "" {
			ok = stdPhoneRe.MatchString(t.Name)
			if want.Family == testplan.IPad {
				ok = strings.HasPrefix(t.Name, "iPad Pro 13-inch")
			}
		}
		if t.Name == want.Model {
			return &t, have
		}
		if ok && (best == nil || slices.Compare(modelKey(t.ModelID), modelKey(best.ModelID)) > 0) {
			best = &t
		}
	}
	return best, have
}

// devices finds the models and the Simulators of the plan. A Simulator from
// an earlier plan stays when its model and iOS are the same.
func (r *runner) findDevices(ctx context.Context, names []string) error {
	l, err := r.simList(ctx)
	if err != nil {
		return &toolError{err}
	}
	for i, name := range names {
		want := r.plan.Devices[name]
		rt, tp, err := l.pick(want, r.plan.IOS)
		if err != nil {
			return fmt.Errorf("devices: %s: %w", name, err) // a toolError stays one
		}
		d := &device{name: name, family: want.Family, typeID: tp.ID, model: tp.Name, runtime: rt.ID, ios: rt.Version,
			simName: fmt.Sprintf("gc-%s-%d", strings.ToLower(want.Family), r.place), port: 7100 + 10*r.place + i}
		for run, devs := range l.Devices {
			for _, x := range devs {
				if x.Name != d.simName {
					continue
				}
				if run == rt.ID && x.TypeID == tp.ID && x.Available && d.udid == "" {
					d.udid = x.UDID
					continue
				}
				// A different model or iOS from an earlier plan at this place.
				_, _ = r.xcrun(ctx, time.Minute, "simctl", "shutdown", x.UDID)
				_, _ = r.xcrun(ctx, time.Minute, "simctl", "delete", x.UDID)
			}
		}
		if d.udid == "" {
			out, err := r.xcrun(ctx, 2*time.Minute, "simctl", "create", d.simName, d.typeID, d.runtime)
			if err != nil {
				return &toolError{err}
			}
			f := strings.Fields(out)
			if len(f) == 0 {
				return &toolError{fmt.Errorf("simctl create gave no Simulator ID")}
			}
			d.udid = f[len(f)-1]
		}
		r.devs = append(r.devs, d)
		r.res.Devices = append(r.res.Devices, testplan.DeviceResult{Name: name, Model: d.model, IOS: d.ios})
		r.say("%s is %s, iOS %s (Simulator %s)", name, d.model, d.ios, d.simName)
	}
	return nil
}

// toolError is a fault of the Mac or the Simulator service, not of the plan.
type toolError struct{ err error }

func (e *toolError) Error() string { return e.err.Error() }
func (e *toolError) Unwrap() error { return e.err }

// The number of processes that one Simulator needs: as Apple makes it, and
// with the background services off (measured: 242 to 271, and 95 to 97; the
// app, the tests and Maestro need some more).
const (
	simRoom     = 320
	slimSimRoom = 160
)

// bootLimit is the longest time of one Simulator start (a VM with a cold disk
// cache needs about 100 s for two Simulators).
const bootLimit = 6 * time.Minute

// boot starts the Simulator of d. When it does not start, the runner erases
// it and tries one more time.
func (r *runner) boot(ctx context.Context, d *device) error {
	r.waitForRoom(ctx, r.slim.room())
	t := time.Now()
	err := r.bootOnce(ctx, d)
	if err != nil && ctx.Err() == nil {
		r.note("%s did not start (%v); the runner erased it and tried again", d.simName, err)
		_, _ = r.xcrun(ctx, 90*time.Second, "simctl", "shutdown", d.udid)
		_, _ = r.xcrun(ctx, 2*time.Minute, "simctl", "erase", d.udid)
		err = r.bootOnce(ctx, d)
	}
	if err != nil {
		return &toolError{fmt.Errorf("the Simulator %s did not start: %w", d.simName, err)}
	}
	// A fixed time and a full battery, so pictures are easy to compare.
	_, _ = r.xcrun(ctx, time.Minute, "simctl", "status_bar", d.udid, "override", "--time", "9:41", "--batteryState", "charged", "--batteryLevel", "100", "--wifiBars", "3", "--cellularBars", "4")
	r.say("%s started in %s, with %d background services off", d.simName, time.Since(t).Round(time.Second), r.servicesOff(d))
	r.waitForCalm(ctx, d)
	return nil
}

// A Simulator that starts for the first time (or after an erase) works for
// some minutes on its own data. An app that starts in this time can go over
// the time limit of Xcode, and the test then fails with no fault of the app.
var (
	calmLimit = 6 * time.Minute
	calmStep  = 5 * time.Second
)

// calmCPU is the use of a Simulator that does nothing, in percent of one CPU.
const calmCPU = 60

// waitForCalm waits until the processes of the Simulator use little CPU, two
// times one after the other.
func (r *runner) waitForCalm(ctx context.Context, d *device) {
	t := time.Now()
	told := false
	for calm := 0; ; {
		cpu, ok := r.simCPU(ctx, d)
		if !ok {
			return
		}
		if calm++; cpu > calmCPU {
			calm = 0
		}
		if calm == 2 {
			if told {
				r.say("%s is ready after %s more", d.simName, time.Since(t).Round(time.Second))
			}
			return
		}
		if calm == 0 && !told {
			r.say("wait: %s still prepares itself after the start (%.0f%% CPU)", d.simName, cpu)
			told = true
		}
		if time.Since(t) > calmLimit {
			r.note("%s was not calm after %s (%.0f%% CPU); the tests started", d.simName, calmLimit, cpu)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(calmStep):
		}
	}
}

// simCPU adds the CPU use of the processes of the Simulator: the children of
// its launchd_sim, whose arguments have the ID of the Simulator.
func (r *runner) simCPU(ctx context.Context, d *device) (float64, bool) {
	out, _, err := r.do(ctx, command{name: "ps", args: []string{"-axo", "pid=,ppid=,pcpu=,args="}, limit: 30 * time.Second})
	if err != nil {
		return 0, false
	}
	return simCPU(out, d.udid)
}

func simCPU(ps, udid string) (float64, bool) {
	root := ""
	use := map[string]float64{}
	for _, l := range strings.Split(ps, "\n") {
		f := strings.Fields(l)
		if len(f) < 4 {
			continue
		}
		c, _ := strconv.ParseFloat(f[2], 64)
		use[f[1]] += c
		if strings.HasSuffix(f[3], "launchd_sim") && strings.Contains(l, udid) {
			root = f[0]
		}
	}
	return use[root], root != ""
}

func (r *runner) bootOnce(ctx context.Context, d *device) error {
	switch err := r.slim.boot(ctx, d.udid); {
	case err == nil:
		r.slimmed(d, r.slim.off())
		return nil
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		return err
	default:
		// The tests can run without this change, only slower.
		r.note("%s: the background services are not as the plan needs them: %s", d.simName, oneLine(err.Error(), 300))
		r.slimmed(d, 0)
	}
	// "boot" gives an error for a Simulator that is on: bootstatus decides.
	_, _ = r.xcrun(ctx, 2*time.Minute, "simctl", "boot", d.udid)
	_, err := r.xcrun(ctx, bootLimit, "simctl", "bootstatus", d.udid, "-b")
	return err
}

func (r *runner) shutdown(ctx context.Context, d *device) {
	_, _ = r.xcrun(ctx, 45*time.Second, "simctl", "shutdown", d.udid)
}

// clean gives the device a clean start: no app, no saved keys, no permissions.
func (r *runner) clean(ctx context.Context, d *device) {
	_, _ = r.xcrun(ctx, time.Minute, "simctl", "terminate", d.udid, r.plan.App)
	_, _ = r.xcrun(ctx, 2*time.Minute, "simctl", "uninstall", d.udid, r.plan.App)
	_, _ = r.xcrun(ctx, time.Minute, "simctl", "keychain", d.udid, "reset")
	_, _ = r.xcrun(ctx, time.Minute, "simctl", "privacy", d.udid, "reset", "all")
}

// roomWait is the longest wait for a place for one more Simulator. (Tests
// set a short time.)
var roomWait = 30 * time.Minute

// waitForRoom waits while the processes of the VM user are near their limit:
// more processes than 80% of the limit with need more. A Simulator that
// starts above the limit makes the tests of all plans in the VM fail.
func (r *runner) waitForRoom(ctx context.Context, need int) {
	end := time.Now().Add(roomWait)
	told := false
	for {
		used, limit := r.procs(ctx)
		if limit <= 0 || used+need <= limit*8/10 {
			return
		}
		if !told {
			r.say("wait: %d of %d processes are in use, and a Simulator needs about %d", used, limit, need)
			told = true
		}
		if time.Now().After(end) {
			r.note("the VM had no free place for a Simulator in %s; the runner started it", roomWait)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(roomStep):
		}
	}
}

var roomStep = 15 * time.Second

// procs gives the number of processes of the user and the limit.
func (r *runner) procs(ctx context.Context) (used, limit int) {
	b, err := exec.CommandContext(ctx, "/bin/bash", "-c", "ps -x | wc -l; ulimit -u").Output()
	if err != nil {
		return 0, 0
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return 0, 0
	}
	used, _ = strconv.Atoi(f[0])
	limit, _ = strconv.Atoi(f[1]) // "unlimited" gives 0
	return used, limit
}
