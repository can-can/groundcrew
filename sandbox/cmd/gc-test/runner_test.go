package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mobai-app/simslim"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

const planText = `
version: 1
app: app.sample.ios
prepare: echo prepare >> "$CALLS"
checks:
  - { name: lint, run: "test ! -e fail-lint" }
build: |
  echo "build $GC_XCODEBUILD_ARGS" >> "$CALLS"
  if [ -e fail-build ]; then echo "x.swift:1: error: no such type"; exit 65; fi
  mkdir -p "$GC_DERIVED_DATA/Build/Products/Debug-iphonesimulator/Sample.app"
  touch "$GC_DERIVED_DATA/Build/Products/Sample.xctestrun"
devices:
  ipad:   { family: iPad }
  iphone: { family: iPhone, model: "iPhone 17" }
tests:
  - { xctest: U/A, scenarios: ["One tap"] }
  - { xctest: U/B/test_z, on: [ipad] }
  - { maestro: flows/main.yaml, on: [ipad], film: true, setup: flows/open.yaml, scenarios: ["One tap", "Hold"] }
  - { maestro: flows/phone.yaml, on: [iphone] }
`

// The stub programs write each call to $CALLS. Files in the state folder
// change what they do.
const stubXcrun = `#!/bin/bash
echo "$(basename "$PWD") xcrun $*" >> "$CALLS"
S="$STUB"
case "$1 $2" in
"simctl list")
  [ "$3" = devices ] || { cat "$S/list.json"; exit; }
  # The Simulators of the runner, for simslim.
  L=; for u in $(cat "$S/made" 2>/dev/null); do s=Shutdown; [ -e "$S/on-$u" ] && s=Booted; L="$L${L:+,}{\"udid\":\"$u\",\"state\":\"$s\",\"isAvailable\":true}"; done
  echo "{\"devices\":{\"com.apple.CoreSimulator.SimRuntime.iOS-27-2\":[$L]}}";;
"simctl --set") exit 1;;
"simctl create") echo "UDID-$3" >> "$S/made"; echo "UDID-$3";;
"simctl boot") touch "$S/on-$3";;
"simctl shutdown") rm -f "$S/on-$3";;
"simctl spawn")
  [ "$5" = print-disabled ] && [ ! -e "$S/no-slim" ] && tr -d '\n' < "/private/var/tmp/com.apple.CoreSimulator.SimDevice.$3/disabled.plist" | sed 's/<key>/\n"/g; s/<\/key>[^<]*<true\/>/" => disabled/g; s/<\/key>[^<]*<false\/>/" => enabled/g';;
"simctl bootstatus") [ -e "$S/no-boot-$3" ] && exit 1; [ -e "$S/slow-boot" ] && sleep 0.3; exit 0;;
"simctl io")
  if [ "$4" = recordVideo ]; then echo "Recording started" >&2; trap 'echo film > "'"${@: -1}"'"; exit 0' INT; while :; do sleep 0.05; done; fi
  echo png > "$5";;
"xcresulttool get") cat "${@: -1}/tests.json";;
"xcresulttool export")
  o="${@: -1}"; mkdir -p "$o"; echo png > "$o/a.png"
  echo '[{"testIdentifier":"A/test_x()","attachments":[{"exportedFileName":"a.png"}]}]' > "$o/manifest.json";;
esac
exit 0
`

const stubXcodebuild = `#!/bin/bash
echo "$(basename "$PWD") xcodebuild $*" >> "$CALLS"
while [ $# -gt 0 ]; do case "$1" in -resultBundlePath) B="$2"; shift;; -destination) D="$2"; shift;; esac; shift; done
[ -e "$STUB/launch-fault" ] && { rm "$STUB/launch-fault"; F=1; }
[ -e "$STUB/hang-xctest" ] && sleep 60
if [ -e "$STUB/no-result" ]; then rm "$STUB/no-result"; echo "Early unexpected exit"; exit 65; fi
mkdir -p "$B"; X=Passed; case "$D" in *iphone*) [ -e "$STUB/fail-iphone" ] && X=Failed;; esac
M="66 was not found"; [ -n "$F" ] && { X=Failed; M="Failed to launch app.sample.ios: Timed out while launching application via Xcode."; }
cat > "$B/tests.json" <<J
{"testNodes":[{"nodeType":"Test Plan","children":[{"nodeType":"UI test bundle","name":"U","children":[
{"nodeType":"Test Suite","name":"A","children":[
 {"nodeType":"Test Case","nodeIdentifier":"A/test_x()","result":"$X","durationInSeconds":2.5,"children":[{"nodeType":"Failure Message","name":"$M"}]},
 {"nodeType":"Test Case","nodeIdentifier":"A/test_y()","result":"Passed","durationInSeconds":1}]},
{"nodeType":"Test Suite","name":"B","children":[{"nodeType":"Test Case","nodeIdentifier":"B/test_z()","result":"Passed","durationInSeconds":1}]}]}]}]}
J
[ $X = Passed ] || exit 65
`

const stubMaestro = `#!/bin/bash
echo "$(basename "$PWD") maestro $* home=$MAESTRO_OPTS" >> "$CALLS"
F="${@: -1}"; while [ $# -gt 0 ]; do [ "$1" = --test-output-dir ] && O="$2"; shift; done
if [ -e "$STUB/driver-stops" ]; then rm "$STUB/driver-stops"; echo "java.net.ConnectException: Connection refused"; exit 1; fi
mkdir -p "$O/run/flow/takeScreenshot"
grep -q gc-film-start "$F" && echo m > "$O/run/flow/takeScreenshot/gc-film-start.png"
sleep 0.1; echo s > "$O/run/flow/takeScreenshot/S01-ready.png"
echo "Tap on id: start... COMPLETED"
if [ -e "$STUB/fail-flow" ]; then echo 'Assert that "Stop" is visible... FAILED'; exit 1; fi
`

const listJSON = `{"devicetypes":[
{"name":"iPad Pro 13-inch (M4)","identifier":"t.pad4","productFamily":"iPad","modelIdentifier":"iPad16,5"},
{"name":"iPad Pro 13-inch (M5)","identifier":"t.pad5","productFamily":"iPad","modelIdentifier":"iPad17,3"},
{"name":"iPhone 17","identifier":"t.ph17","productFamily":"iPhone","modelIdentifier":"iPhone18,3"},
{"name":"iPhone 17 Pro","identifier":"t.ph17p","productFamily":"iPhone","modelIdentifier":"iPhone18,1"}],
"runtimes":[{"identifier":"com.apple.CoreSimulator.SimRuntime.iOS-27-2-iPhone19-4","version":"27.2","platform":"iOS","isAvailable":true,"supportedDeviceTypes":[
{"name":"iPhone Duo","identifier":"t.duo","productFamily":"iPhone"}]},
{"identifier":"com.apple.CoreSimulator.SimRuntime.iOS-26-0","version":"26.0","platform":"iOS","isAvailable":true,"supportedDeviceTypes":[]},
{"identifier":"com.apple.CoreSimulator.SimRuntime.iOS-27-2","version":"27.2","platform":"iOS","isAvailable":true,"supportedDeviceTypes":[
{"name":"iPad Pro 13-inch (M4)","identifier":"t.pad4","productFamily":"iPad"},{"name":"iPad Pro 13-inch (M5)","identifier":"t.pad5","productFamily":"iPad"},
{"name":"iPhone 17","identifier":"t.ph17","productFamily":"iPhone"},{"name":"iPhone 17 Pro","identifier":"t.ph17p","productFamily":"iPhone"}]}],
"devices":{"com.apple.CoreSimulator.SimRuntime.iOS-27-2":[
{"name":"gc-iphone-1","udid":"OLD-iphone-1","isAvailable":true,"deviceTypeIdentifier":"t.other"},
{"name":"iPhone 17","udid":"NOT-MINE","isAvailable":true,"deviceTypeIdentifier":"t.ph17"}]}}`

type fix struct {
	t                 *testing.T
	stub, calls, tool string
}

func newFix(t *testing.T) *fix {
	t.Helper()
	d := t.TempDir()
	f := &fix{t: t, stub: filepath.Join(d, "stub"), calls: filepath.Join(d, "calls"), tool: filepath.Join(d, "tools")}
	bin := filepath.Join(d, "bin")
	for _, x := range []string{f.stub, bin} {
		if err := os.MkdirAll(x, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{"xcrun": stubXcrun, "xcodebuild": stubXcodebuild, "maestro": stubMaestro,
		"plutil":    "#!/bin/sh\necho app.sample.ios\n",
		"sips":      "#!/bin/bash\nwhile [ $# -gt 0 ]; do [ \"$1\" = --out ] && O=\"$2\"; shift; done\necho jpeg > \"$O\"\n",
		"avconvert": "#!/bin/bash\necho \"$(basename \"$PWD\") avconvert $*\" >> \"$CALLS\"\nwhile [ $# -gt 0 ]; do [ \"$1\" = --output ] && O=\"$2\"; shift; done\nn=$(ls \"$STUB\"/no-convert* 2>/dev/null | head -1); [ -n \"$n\" ] && { rm \"$n\"; exit 205; }\necho video > \"$O\"\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(f.stub, "list.json"), []byte(listJSON), 0o644)
	t.Cleanup(func() { // simslim has a fixed folder for its lists
		old, _ := filepath.Glob("/private/var/tmp/com.apple.CoreSimulator.SimDevice.UDID-gc-*")
		for _, d := range old {
			os.RemoveAll(d)
		}
	})
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("CALLS", f.calls)
	t.Setenv("STUB", f.stub)
	t.Setenv("GC_TEST_MAESTRO", filepath.Join(bin, "maestro"))
	return f
}

func (f *fix) repo(name string) string {
	root := filepath.Join(f.t.TempDir(), name)
	os.MkdirAll(filepath.Join(root, "flows"), 0o755)
	os.MkdirAll(filepath.Join(root, ".git", "info"), 0o755)
	os.WriteFile(filepath.Join(root, "plan.yml"), []byte(planText), 0o644)
	for _, n := range []string{"main", "open", "phone"} {
		os.WriteFile(filepath.Join(root, "flows", n+".yaml"), []byte("appId: x\n"), 0o644)
	}
	return root
}

func (f *fix) on(name string) { os.WriteFile(filepath.Join(f.stub, name), nil, 0o644) }

func (f *fix) run(ctx context.Context, root string, more ...string) (int, *testplan.Results, string) {
	f.t.Helper()
	out := filepath.Join(root, "..", "out-"+filepath.Base(root))
	os.RemoveAll(out)
	var b bytes.Buffer
	code := run(ctx, append([]string{"--plan", "plan.yml", "--root", root, "--out", out, "--tools", f.tool}, more...), &b)
	r, err := testplan.ReadResults(filepath.Join(out, "results.json"))
	if err != nil {
		f.t.Fatalf("%v\n%s", err, b.String())
	}
	if _, err := os.Stat(filepath.Join(out, "report.html")); err != nil {
		f.t.Fatal(err)
	}
	return code, r, b.String()
}

func (f *fix) log() string { b, _ := os.ReadFile(f.calls); return string(b) }

func states(r *testplan.Results) (out []string) {
	for _, it := range r.Items {
		out = append(out, it.Device+" "+it.Entry+" "+it.State)
	}
	return
}

func TestAPlanPassesOnTwoDevices(t *testing.T) {
	f := newFix(t)
	root := f.repo("repo")
	code, r, out := f.run(context.Background(), root, "--lanes", "2")
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, out, f.log())
	}
	if len(r.Items) != 5 || slices.ContainsFunc(r.Items, func(i testplan.ItemResult) bool { return i.State != testplan.Passed }) {
		t.Fatalf("%v", states(r))
	}
	// The newest iPad Pro 13-inch, and the exact iPhone 17.
	if r.Devices[0].Model != "iPad Pro 13-inch (M5)" || r.Devices[1].Model != "iPhone 17" || r.Devices[1].IOS != "27.2" {
		t.Fatalf("%+v", r.Devices)
	}
	film := r.Items[3]
	if film.Entry != "flows/main.yaml" || film.Video != "videos/ipad-flows-main.mp4" || len(film.Shots) != 1 {
		t.Fatalf("the film: %+v", film)
	}
	log := f.log()
	if !regexp.MustCompile(`avconvert .*--start [0-9.]+`).MatchString(log) {
		t.Errorf("the video is not cut at the mark:\n%s", log)
	}
	// The old Simulator of this place with another model goes; no other one is touched.
	if !strings.Contains(log, "simctl delete OLD-iphone-1") {
		t.Error("the old Simulator of this place stays")
	}
	if strings.Contains(log, "NOT-MINE") || regexp.MustCompile(`simctl (shutdown|erase|delete) all`).MatchString(log) {
		t.Errorf("the runner touched other Simulators:\n%s", log)
	}
	for _, u := range []string{"UDID-gc-ipad-1", "UDID-gc-iphone-1"} {
		if !strings.Contains(log, "simctl shutdown "+u) {
			t.Errorf("%s was not shut down", u)
		}
	}
	b, _ := os.ReadFile(filepath.Join(root, ".git", "info", "exclude"))
	if !strings.Contains(string(b), "/.gc/") {
		t.Error("git sees the folder of the runner")
	}
}

func TestAFailureDoesNotStopTheOtherTests(t *testing.T) {
	f := newFix(t)
	root := f.repo("repo")
	f.on("fail-iphone")
	f.on("fail-flow")
	os.WriteFile(filepath.Join(root, "fail-lint"), nil, 0o644)
	code, r, out := f.run(context.Background(), root, "--lanes", "2")
	if code != testplan.ExitFailed {
		t.Fatalf("exit %d\n%s", code, out)
	}
	want := []string{"ipad U/A passed", "iphone U/A failed", "ipad U/B/test_z passed", "ipad flows/main.yaml failed", "iphone flows/phone.yaml failed"}
	if !slices.Equal(states(r), want) {
		t.Fatalf("%v", states(r))
	}
	a := r.Items[1]
	if !strings.Contains(a.Reason, "66 was not found") || a.Picture != "failures/iphone-A-test_x.jpg" {
		t.Fatalf("%+v", a)
	}
	if !strings.Contains(r.Items[3].Reason, `Assert that "Stop" is visible`) || r.Items[3].Repaired {
		t.Fatalf("%+v", r.Items[3])
	}
	// A failed test is not repeated.
	if n := strings.Count(f.log(), " maestro "); n != 2 {
		t.Fatalf("%d Maestro runs", n)
	}
	// What failed can run again alone: one method on one device.
	code, r, _ = f.run(context.Background(), root, "--select", `[{"entry":"U/A","device":"iphone","methods":["U/A/test_x"]}]`)
	if code != testplan.ExitFailed || !r.Partial || len(r.Items) != 1 || len(r.Items[0].Methods) != 1 {
		t.Fatalf("exit %d %+v", code, r.Items)
	}
}

func TestAToolFaultRunsOnlyThisTestAgain(t *testing.T) {
	f := newFix(t)
	f.on("driver-stops")
	f.on("no-result")
	code, r, out := f.run(context.Background(), f.repo("repo"), "--lanes", "1")
	if code != 0 {
		t.Fatalf("exit %d %v\n%s", code, states(r), out)
	}
	n := 0
	for _, it := range r.Items {
		if it.Repaired {
			n++
		}
	}
	// xcodebuild on the iPad gave no result (2 entries), and one flow.
	if n != 3 || len(r.Notes) != 2 {
		t.Fatalf("%d repaired, notes %q", n, r.Notes)
	}
}

func TestAnAppThatXcodeDidNotStartRunsAgain(t *testing.T) {
	f := newFix(t)
	f.on("launch-fault")
	code, r, out := f.run(context.Background(), f.repo("repo"))
	a := r.Items[0]
	if code != 0 || !a.Repaired || a.State != testplan.Passed || len(a.Methods) != 2 || a.Picture != "" {
		t.Fatalf("exit %d %+v\n%s", code, a, out)
	}
	// Only the method with the fault runs again.
	if n := strings.Count(f.log(), "-only-testing:U/A/test_x"); n != 1 || strings.Count(f.log(), "-only-testing:U/B/test_z") != 1 {
		t.Fatalf("%d\n%s", n, f.log())
	}
	if r.Items[2].Repaired {
		t.Fatal("a good test ran again")
	}
}

func TestTheRunnerWaitsForACalmSimulator(t *testing.T) {
	const ps = "  10 1 0.5 launchd_sim /Devices/UDID-1/data/launchd_bootstrap.plist\n 11 10 300.5 /x/PosterBoard\n 12 10 20.0 /x/apsd -a\n" +
		" 20 1 0.0 launchd_sim /Devices/UDID-2/data/launchd_bootstrap.plist\n 21 20 4.0 /x/apsd\n"
	if c, ok := simCPU(ps, "UDID-1"); !ok || c != 320.5 {
		t.Fatal(c, ok)
	}
	if c, ok := simCPU(ps, "UDID-2"); !ok || c != 4 {
		t.Fatal(c, ok)
	}
	if _, ok := simCPU(ps, "UDID-3"); ok {
		t.Fatal("a Simulator that is off")
	}
	old := calmStep
	calmStep = 10 * time.Millisecond
	defer func() { calmStep = old }()
	f := newFix(t)
	os.WriteFile(filepath.Join(f.tool+"/../bin", "ps"), []byte(`#!/bin/bash
case "$*" in *args=*) ;; *) exec /bin/ps "$@";; esac
n=$(cat "$STUB/n" 2>/dev/null || echo 0); echo $((n+1)) > "$STUB/n"; c=300; [ $n -gt 2 ] && c=5
for d in ipad iphone; do echo "1$d 1 0 launchd_sim /Devices/UDID-gc-$d-1/x"; echo "9 1$d $c /x/apsd"; done
`), 0o755)
	code, _, out := f.run(context.Background(), f.repo("repo"))
	if code != 0 || strings.Count(out, "still prepares itself after the start") != 1 || !strings.Contains(out, "gc-ipad-1 is ready after") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestTheBackgroundServicesOfASimulator(t *testing.T) {
	f := newFix(t)
	root := f.repo("repo")
	const store = "/private/var/tmp/com.apple.CoreSimulator.SimDevice.UDID-gc-ipad-1/disabled.plist"
	state := func(label string) string {
		b, _ := os.ReadFile(store)
		_, after, ok := strings.Cut(string(b), "<key>"+label+"</key>")
		if !ok {
			return "on"
		}
		return map[bool]string{true: "off", false: "on"}[strings.HasPrefix(strings.TrimSpace(after), "<true/>")]
	}
	check := func(what string, want map[string]string) {
		t.Helper()
		for l, w := range want {
			if got := state(l); got != w {
				t.Errorf("%s: %s is %s, want %s", what, l, got, w)
			}
		}
	}
	plan := func(more string) {
		os.WriteFile(filepath.Join(root, "plan.yml"), []byte(planText+more), 0o644)
	}
	code, r, out := f.run(context.Background(), root)
	if code != 0 || r.Devices[0].ServicesOff < 100 || r.Devices[1].ServicesOff != r.Devices[0].ServicesOff || len(r.Notes) != 0 {
		t.Fatalf("exit %d %+v %q\n%s", code, r.Devices, r.Notes, out)
	}
	check("default", map[string]string{"com.apple.PosterBoard": "off", "com.apple.healthd": "off", "com.apple.storekitd": "on", "com.apple.cloudd": "on",
		"com.apple.assetsd": "on", "com.apple.apsd": "off", "com.apple.liveactivitiesd": "on", "com.apple.corespeechd": "on"})
	// One start: the list is there before the first start.
	if n := strings.Count(f.log(), "simctl boot UDID-gc-ipad-1"); n != 1 {
		t.Errorf("%d starts", n)
	}
	// The next plan at this place needs a group more.
	plan("services: [health, store]\n")
	if code, _, out := f.run(context.Background(), root); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	check("health", map[string]string{"com.apple.PosterBoard": "off", "com.apple.healthd": "on", "com.apple.apsd": "on", "com.apple.storekitd": "on"})
	plan("services: [all]\n")
	if code, r, _ = f.run(context.Background(), root); code != 0 || r.Devices[0].ServicesOff != 0 {
		t.Fatalf("exit %d %+v", code, r.Devices)
	}
	check("all", map[string]string{"com.apple.PosterBoard": "on", "com.apple.healthd": "on"})
}

func TestAFilmThatDoesNotConvertStays(t *testing.T) {
	f := newFix(t)
	root := f.repo("repo")
	f.on("no-convert-1")
	code, r, _ := f.run(context.Background(), root)
	if code != 0 || r.Items[3].Video != "videos/ipad-flows-main.mp4" || len(r.Notes) != 0 {
		t.Fatalf("one fault: exit %d %+v %q", code, r.Items[3], r.Notes)
	}
	f.on("no-convert-1")
	f.on("no-convert-2")
	code, r, _ = f.run(context.Background(), root)
	if code != 0 || r.Items[3].Video != "videos/ipad-flows-main.mov" || len(r.Notes) != 1 {
		t.Fatalf("two faults: exit %d %+v %q", code, r.Items[3], r.Notes)
	}
	if b, err := os.ReadFile(filepath.Join(root, "..", "out-repo", r.Items[3].Video)); err != nil || string(b) != "film\n" {
		t.Fatalf("the film: %q %v", b, err)
	}
}

// A future iOS can ignore the list. Then the tests run on a Simulator as Apple
// makes it, and the report tells it.
func TestAnIOSThatIgnoresTheList(t *testing.T) {
	f := newFix(t)
	f.on("no-slim")
	code, r, out := f.run(context.Background(), f.repo("repo"))
	if code != 0 || r.Devices[0].ServicesOff != 0 || len(r.Notes) != 2 || !strings.Contains(r.Notes[0], "background services") {
		t.Fatalf("exit %d %+v %q\n%s", code, r.Devices, r.Notes, out)
	}
}

// The names that a plan can use are the names of simslim.
func TestTheServiceGroups(t *testing.T) {
	var have []string
	for _, c := range simslim.Categories {
		have = append(have, c.ID)
	}
	slices.Sort(have)
	if !slices.Equal(have, testplan.ServiceGroups) {
		t.Fatalf("simslim has %q, the plan has %q", have, testplan.ServiceGroups)
	}
	labels := simslim.SlimmableSet()
	for _, l := range keptLabels {
		if !labels[l] {
			t.Errorf("simslim does not know %s", l)
		}
	}
}

func TestTwoRuntimesOfTheSameIOS(t *testing.T) {
	var l simList
	if err := json.Unmarshal([]byte(listJSON), &l); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		rt, tp, err := l.pick(testplan.Device{Family: "iPhone", Model: "iPhone Duo"}, "")
		if err != nil || tp.ID != "t.duo" || !strings.HasSuffix(rt.ID, "iPhone19-4") {
			t.Fatal(rt.ID, tp, err)
		}
		rt, tp, err = l.pick(testplan.Device{Family: "iPhone"}, "27.2")
		if err != nil || tp.ID != "t.ph17" || !strings.HasSuffix(rt.ID, "iOS-27-2") {
			t.Fatal(rt.ID, tp, err)
		}
		slices.Reverse(l.Runtimes) // the order of the list is not fixed
	}
	if _, _, err := l.pick(testplan.Device{Family: "iPhone", Model: "iPhone 3"}, ""); err == nil || !strings.Contains(err.Error(), "iPhone 17, iPhone 17 Pro, iPhone Duo") {
		t.Fatal(err)
	}
	var te *toolError
	if _, _, err := l.pick(testplan.Device{Family: "iPad"}, "26"); !errors.As(err, &te) {
		t.Fatal("no models at all is a fault of the Simulator service:", err)
	}
}

func TestASimulatorThatDoesNotStart(t *testing.T) {
	f := newFix(t)
	f.on("no-boot-UDID-gc-ipad-1")
	code, r, _ := f.run(context.Background(), f.repo("repo"), "--lanes", "2")
	if code != testplan.ExitNoSimulator || !strings.Contains(r.Error, "gc-ipad-1") {
		t.Fatalf("exit %d %q", code, r.Error)
	}
	if !strings.Contains(f.log(), "simctl erase UDID-gc-ipad-1") {
		t.Error("the runner did not erase it")
	}
	for _, it := range r.Items {
		if it.State != testplan.NotRun {
			t.Fatalf("%v", states(r))
		}
	}
}

func TestABuildThatFails(t *testing.T) {
	f := newFix(t)
	root := f.repo("repo")
	os.WriteFile(filepath.Join(root, "fail-build"), nil, 0o644)
	code, r, _ := f.run(context.Background(), root)
	if code != testplan.ExitBuild || !strings.Contains(r.Error, "no such type") {
		t.Fatalf("exit %d %q", code, r.Error)
	}
	os.WriteFile(filepath.Join(root, "plan.yml"), []byte("version: 1\nretries: 2\n"), 0o644)
	if code, _, _ := f.run(context.Background(), root); code != testplan.ExitPlan {
		t.Fatalf("a bad plan: exit %d", code)
	}
}

func TestABuildWithNoTests(t *testing.T) {
	f := newFix(t)
	root := f.repo("repo")
	code, r, out := f.run(context.Background(), root, "--build-only", "--lanes", "2")
	if code != testplan.ExitPassed || !r.BuildOnly || len(r.Items) != 0 || len(r.Steps) != 3 {
		t.Fatalf("exit %d %+v\n%s", code, r, out)
	}
	log := f.log()
	// The same destinations as a full run, so the next run uses this build.
	if !strings.Contains(log, "-destination id=UDID-gc-ipad-1 -destination id=UDID-gc-iphone-1") {
		t.Errorf("the destinations of the build:\n%s", log)
	}
	for _, w := range []string{"simctl boot", "xcodebuild test", " maestro "} {
		if strings.Contains(log, w) {
			t.Errorf("a build with no tests must not call %q:\n%s", w, log)
		}
	}
	if !strings.Contains(out, "No test ran") || strings.Contains(out, "0 passed") {
		t.Errorf("the summary:\n%s", out)
	}
	b, _ := os.ReadFile(filepath.Join(root, "..", "out-repo", "report.html"))
	if !strings.Contains(string(b), "<h1>The build passed, no test ran</h1>") {
		t.Error("the title of the report")
	}

	os.WriteFile(filepath.Join(root, "fail-lint"), nil, 0o644)
	if code, _, _ := f.run(context.Background(), root, "--build-only"); code != testplan.ExitFailed {
		t.Fatalf("a failed check: exit %d", code)
	}
	os.WriteFile(filepath.Join(root, "fail-build"), nil, 0o644)
	code, r, _ = f.run(context.Background(), root, "--build-only")
	if code != testplan.ExitBuild || !strings.Contains(r.Error, "no such type") {
		t.Fatalf("a failed build: exit %d %q", code, r.Error)
	}
	b, _ = os.ReadFile(filepath.Join(root, "..", "out-repo", "report.html"))
	if !strings.Contains(string(b), "<h1>The build failed, no test ran</h1>") {
		t.Error("the title of the report of a failed build")
	}
}

func TestACancelTurnsTheSimulatorsOff(t *testing.T) {
	f := newFix(t)
	f.on("hang-xctest")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for !strings.Contains(f.log(), " xcodebuild ") {
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
	}()
	t0 := time.Now()
	code, r, _ := f.run(ctx, f.repo("repo"), "--lanes", "2")
	if code == 0 || time.Since(t0) > 15*time.Second {
		t.Fatalf("exit %d after %s", code, time.Since(t0))
	}
	if n, _, _ := r.Count(); n != 0 {
		t.Fatalf("%v", states(r))
	}
	log := f.log()
	if at := strings.LastIndex(log, "simctl shutdown UDID-gc-ipad-1"); at < strings.Index(log, " xcodebuild ") {
		t.Error("the Simulator stays on after a cancel")
	}
}

// Two plans in one VM: each one uses only its own Simulators, ports and
// folders, and they run at the same time.
func TestTwoPlansAtTheSameTime(t *testing.T) {
	f := newFix(t)
	f.on("slow-boot")
	var wg sync.WaitGroup
	codes := make([]int, 2)
	res := make([]*testplan.Results, 2)
	for i := range 2 {
		root := f.repo("repo" + string(rune('1'+i)))
		wg.Go(func() {
			codes[i], res[i], _ = f.run(context.Background(), root, "--lanes", "2", "--place", string(rune('1'+i)))
		})
	}
	wg.Wait()
	if codes[0] != 0 || codes[1] != 0 {
		t.Fatalf("exits %v", codes)
	}
	if res[0].Started.After(res[1].Ended) || res[1].Started.After(res[0].Ended) {
		t.Fatal("the plans did not run at the same time")
	}
	ports := map[string]string{}
	portRe := regexp.MustCompile(`--port (\d+) --device (\S+)`)
	for _, l := range strings.Split(strings.TrimSpace(f.log()), "\n") {
		for i, other := range []string{"2", "1"} {
			if strings.HasPrefix(l, "repo"+string(rune('1'+i))+" ") && regexp.MustCompile(`gc-(ipad|iphone)-`+other).MatchString(l) {
				t.Errorf("plan %d used a Simulator of the other plan: %s", i+1, l)
			}
		}
		if m := portRe.FindStringSubmatch(l); m != nil {
			if was := ports[m[1]]; was != "" && was != m[2] {
				t.Errorf("port %s is used for %s and %s", m[1], was, m[2])
			}
			ports[m[1]] = m[2]
		}
	}
	if len(ports) != 4 {
		t.Errorf("want 4 driver ports, got %v", ports)
	}
}

func TestMaestroReason(t *testing.T) {
	for in, want := range map[string]struct {
		text string
		tool bool
	}{
		"Tap on X... COMPLETED\nAssert that Y is visible... FAILED\nAssertion is false: Y is visible": {"Assert that Y is visible: failed", false},
		"IOSDriverTimeoutException: driver not ready":                                                 {"IOSDriverTimeout", true},
		// A failed step wins: the text of a page can have the words of a tool.
		"Assert that \"Connection refused\" is visible... FAILED": {"Assert that \"Connection refused\" is visible: failed", false},
		"something else": {"something else", false},
	} {
		text, tool := maestroReason(strings.Split(in, "\n"))
		if text != want.text || tool != want.tool {
			t.Errorf("%q: got %q %v", in, text, tool)
		}
	}
}

func TestLogMethodsWhenThereIsNoBundle(t *testing.T) {
	ms := logMethods([]string{
		"/a/b.swift:53: error: -[U.A test_x] : XCTAssertTrue failed",
		"Test Case '-[U.A test_x]' failed (12.5 seconds).",
		"Test Case '-[U.A test_y]' passed (0.002 seconds).",
	})
	if len(ms) != 2 || ms[0].State != testplan.Failed || ms[0].Reason != "XCTAssertTrue failed" || ms[0].ID != "U/A/test_x" || ms[1].State != testplan.Passed {
		t.Fatalf("%+v", ms)
	}
}
