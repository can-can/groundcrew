// Package testplan is the test plan of "macos-run test": the YAML file that
// an agent writes, the part of it that a job runs, and the results. The
// sandbox (macos-run), the broker and the runner in the build VM (gc-test)
// use the same code.
package testplan

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Families of the devices of a plan.
const (
	IPad   = "iPad"
	IPhone = "iPhone"
)

// Plan is one test plan. The agent says what to test; the runner owns the
// Simulators.
type Plan struct {
	Version int     `yaml:"version"`
	App     string  `yaml:"app"` // bundle ID
	Prepare string  `yaml:"prepare"`
	Checks  []Check `yaml:"checks"`
	Build   string  `yaml:"build"`
	// XCTestRun names the .xctestrun file when the build makes more than one.
	XCTestRun string            `yaml:"xctestrun"`
	IOS       string            `yaml:"ios"` // "27.2"; "": the newest iOS of the VM
	Devices   map[string]Device `yaml:"devices"`
	// Services names the groups of background services of iOS that stay on
	// in the Simulators (see ServiceGroups). The runner turns the others off.
	Services []string `yaml:"services"`
	Tests    []Entry  `yaml:"tests"`
}

// AllServices in Services keeps the Simulators as Apple makes them.
const AllServices = "all"

// ServiceGroups are the groups of background services of a Simulator that a
// plan can name. The groups in KeptServices are always on.
var ServiceGroups = []string{"apps", "connectivity", "family", "health", "icloud", "mdm", "messaging", "other",
	"photos", "pim", "search", "siri", "store", "telemetry", "web", "widgets"}

// KeptServices stay on in each plan: iCloud and the Apple Account, StoreKit,
// and the photo library. Only push, which is in the group store, is off if the
// plan does not name the group: it does not work in a VM.
var KeptServices = []string{"icloud", "photos", "store"}

// Check is a shell command that gives a pass or a failure of its own.
type Check struct {
	Name string `yaml:"name"`
	Run  string `yaml:"run"`
}

// Device is one Simulator of the plan.
type Device struct {
	Family string `yaml:"family"`
	Model  string `yaml:"model"` // a device name or the start of one
}

// Entry is one line of the test list: an XCTest identifier or a Maestro flow.
type Entry struct {
	Name      string            `yaml:"name"`
	XCTest    string            `yaml:"xctest"`
	Maestro   string            `yaml:"maestro"`
	On        []string          `yaml:"on"`
	Scenarios []string          `yaml:"scenarios"`
	Film      bool              `yaml:"film"`
	Setup     string            `yaml:"setup"`
	Env       map[string]string `yaml:"env"`
	Timeout   string            `yaml:"timeout"`
}

// Limit is the time limit of the entry.
func (e *Entry) Limit() time.Duration {
	if d, err := time.ParseDuration(e.Timeout); err == nil && d > 0 {
		return d
	}
	if e.Maestro != "" {
		return 5 * time.Minute
	}
	return 10 * time.Minute
}

// Kind is "xctest" or "maestro".
func (e *Entry) Kind() string {
	if e.Maestro != "" {
		return "maestro"
	}
	return "xctest"
}

var (
	bundleRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,200}$`)
	xctestRe = regexp.MustCompile(`^[A-Za-z0-9_]+(/[A-Za-z0-9_]+(\(\))?){0,2}$`)
	deviceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	iosRe    = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}$`)
	envRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	runRe    = regexp.MustCompile(`^[A-Za-z0-9_. -]+\.xctestrun$`)
)

// Load reads the plan at path (relative to the repository root) and checks
// it with the files of the repository.
func Load(root, path string) (*Plan, error) {
	if err := relPath(path); err != nil {
		return nil, fmt.Errorf("plan: %w", err)
	}
	b, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		return nil, fmt.Errorf("plan: %w", err)
	}
	p, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("plan %s: %w", path, err)
	}
	for i := range p.Tests {
		for _, f := range []string{p.Tests[i].Maestro, p.Tests[i].Setup} {
			if f == "" {
				continue
			}
			if fi, err := os.Stat(filepath.Join(root, f)); err != nil || fi.IsDir() {
				return nil, fmt.Errorf("plan %s: tests: the flow %s is not a file in the repository", path, f)
			}
		}
	}
	return p, nil
}

// Parse reads a plan and checks all that needs no files. The error names all
// the faults that it found.
func Parse(b []byte) (*Plan, error) {
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	var p Plan
	if err := d.Decode(&p); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file is empty")
		}
		return nil, err
	}
	var errs []error
	bad := func(f string, a ...any) { errs = append(errs, fmt.Errorf(f, a...)) }
	if p.Version != 1 {
		bad("version must be 1")
	}
	if !bundleRe.MatchString(p.App) {
		bad("app must be the bundle ID of the app")
	}
	if strings.TrimSpace(p.Build) == "" {
		bad("build is empty")
	}
	if p.IOS != "" && !iosRe.MatchString(p.IOS) {
		bad("ios %q must be a version, for example \"27.2\"", p.IOS)
	}
	if p.XCTestRun != "" && !runRe.MatchString(p.XCTestRun) {
		bad("xctestrun %q must be the name of a .xctestrun file", p.XCTestRun)
	}
	for _, s := range p.Services {
		if s != AllServices && !slices.Contains(ServiceGroups, s) {
			bad("services: %q must be %s or one of %s", s, AllServices, strings.Join(ServiceGroups, ", "))
		}
	}
	for i, c := range p.Checks {
		if c.Name == "" || strings.TrimSpace(c.Run) == "" {
			bad("checks: item %d needs name and run", i+1)
		}
	}
	if len(p.Devices) == 0 {
		bad("devices is empty")
	}
	families := map[string]string{}
	for _, name := range p.DeviceNames() {
		dev := p.Devices[name]
		if !deviceRe.MatchString(name) {
			bad("devices: %q must be a name of a-z, 0-9 and -", name)
		}
		if dev.Family != IPad && dev.Family != IPhone {
			bad("devices: %s: family %q must be iPad or iPhone", name, dev.Family)
			continue
		}
		if other := families[dev.Family]; other != "" {
			bad("devices: %s and %s are both an %s; a plan has one iPad and one iPhone at most", other, name, dev.Family)
		}
		families[dev.Family] = name
		if dev.Model != "" && !strings.HasPrefix(dev.Model, dev.Family) {
			bad("devices: %s: model %q is not an %s", name, dev.Model, dev.Family)
		}
	}
	if len(p.Tests) == 0 {
		bad("tests is empty")
	}
	names := map[string]bool{}
	for i := range p.Tests {
		e := &p.Tests[i]
		at := fmt.Sprintf("tests: item %d", i+1)
		switch {
		case (e.XCTest == "") == (e.Maestro == ""):
			bad("%s needs one of xctest and maestro", at)
			continue
		case e.XCTest != "":
			if !xctestRe.MatchString(e.XCTest) {
				bad("%s: xctest %q must be Target, Target/Class or Target/Class/method", at, e.XCTest)
			}
			if e.Film || e.Setup != "" || len(e.Env) > 0 {
				bad("%s: film, setup and env are for a Maestro flow", at)
			}
			e.XCTest = strings.TrimSuffix(e.XCTest, "()")
		default:
			if err := relPath(e.Maestro); err != nil {
				bad("%s: %v", at, err)
			}
			if e.Setup != "" {
				if err := relPath(e.Setup); err != nil {
					bad("%s: setup: %v", at, err)
				}
				if !e.Film {
					bad("%s: setup is only for a filmed flow (film: true)", at)
				}
			}
		}
		if e.Name == "" {
			e.Name = e.XCTest + e.Maestro
		}
		if names[e.Name] {
			bad("%s: the name %q is used twice", at, e.Name)
		}
		names[e.Name] = true
		if strings.ContainsAny(e.Name, "\n\x00") || len(e.Name) > 300 {
			bad("%s: bad name", at)
		}
		if e.Timeout != "" {
			if t, err := time.ParseDuration(e.Timeout); err != nil || t < time.Second || t > 2*time.Hour {
				bad("%s: timeout %q must be from 1s to 2h", at, e.Timeout)
			}
		}
		for k := range e.Env {
			if !envRe.MatchString(k) {
				bad("%s: env name %q", at, k)
			}
		}
		if len(e.On) == 0 {
			e.On = p.DeviceNames()
		}
		for j, on := range e.On {
			if _, ok := p.Devices[on]; !ok {
				bad("%s: on: %q is not in devices", at, on)
			}
			if slices.Contains(e.On[:j], on) {
				bad("%s: on: %q is there twice", at, on)
			}
		}
	}
	return &p, errors.Join(errs...)
}

// DeviceNames gives the names of the devices, the iPad first.
func (p *Plan) DeviceNames() []string {
	out := make([]string, 0, len(p.Devices))
	for n := range p.Devices {
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b string) int {
		if c := strings.Compare(p.Devices[a].Family, p.Devices[b].Family); c != 0 {
			return c // "iPad" is before "iPhone"
		}
		return strings.Compare(a, b)
	})
	return out
}

// Sel selects a part of a plan: an entry, on one device or on all its
// devices, and only some methods of an XCTest entry.
type Sel struct {
	Entry   string   `json:"entry"`
	Device  string   `json:"device,omitempty"`
	Methods []string `json:"methods,omitempty"` // Target/Class/method
}

// Item is one entry on one device.
type Item struct {
	Entry   *Entry
	Device  string
	Methods []string // not empty: only these methods
}

// Items gives the work of a job in the order of the plan: all of the plan, or
// the part that sel selects.
func (p *Plan) Items(sel []Sel) ([]Item, error) {
	var out []Item
	used := make([]bool, len(sel))
	for i := range p.Tests {
		e := &p.Tests[i]
		for _, dev := range e.On {
			if len(sel) == 0 {
				out = append(out, Item{Entry: e, Device: dev})
				continue
			}
			it, take, whole := Item{Entry: e, Device: dev}, false, false
			for k, s := range sel {
				if s.Entry != e.Name || (s.Device != "" && s.Device != dev) {
					continue
				}
				used[k], take = true, true
				if len(s.Methods) == 0 {
					whole = true
				}
				it.Methods = append(it.Methods, s.Methods...)
			}
			if whole || e.Kind() == "maestro" {
				it.Methods = nil
			}
			if take {
				out = append(out, it)
			}
		}
	}
	for k, ok := range used {
		if !ok {
			on := ""
			if sel[k].Device != "" {
				on = " on " + sel[k].Device
			}
			return nil, fmt.Errorf("the plan has no test %q%s", sel[k].Entry, on)
		}
	}
	return out, nil
}

func relPath(p string) error {
	c := filepath.Clean(p)
	if p == "" || filepath.IsAbs(p) || c == "." || c == ".." || strings.HasPrefix(c, "../") || strings.ContainsAny(p, "\x00\n") {
		return fmt.Errorf("path %q must be relative to the repository and stay in it", p)
	}
	return nil
}
