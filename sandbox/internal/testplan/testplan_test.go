package testplan

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const good = `
version: 1
app: app.sample.ios
prepare: scripts/prepare.sh
checks:
  - { name: lint, run: scripts/lint.sh }
build: scripts/build.sh
devices:
  iphone: { family: iPhone, model: "iPhone 17" }
  ipad:   { family: iPad }
tests:
  - xctest: AppTests/ModelTests
    on: [ipad]
  - xctest: AppUITests/TempoUITests/test_oneTap
    scenarios: ["One tap"]
  - maestro: flows/quick.yaml
    on: [ipad]
    scenarios: ["One tap", "Hold"]
    film: true
    setup: flows/open.yaml
    env: { LEVEL: "3" }
`

func TestParseGoodPlan(t *testing.T) {
	p, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if got := p.DeviceNames(); !reflect.DeepEqual(got, []string{"ipad", "iphone"}) {
		t.Fatalf("devices %v", got)
	}
	items, err := p.Items(nil)
	if err != nil {
		t.Fatal(err)
	}
	// An entry with no "on" runs on all devices.
	var got []string
	for _, it := range items {
		got = append(got, it.Entry.Name+"@"+it.Device)
	}
	want := []string{"AppTests/ModelTests@ipad", "AppUITests/TempoUITests/test_oneTap@ipad", "AppUITests/TempoUITests/test_oneTap@iphone", "flows/quick.yaml@ipad"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("items %v", got)
	}
}

func TestParseTellsEachFault(t *testing.T) {
	for in, want := range map[string]string{
		"":                                   "empty",
		good + "services: [health, sirri]\n": `services: "sirri" must be all or one of apps, `,
		good + "retries: 3\n":                "retries",
		strings.Replace(good, "version: 1", "version: 2", 1):                                        "version must be 1",
		strings.Replace(good, "family: iPad", "family: Vision", 1):                                  `family "Vision"`,
		strings.Replace(good, "family: iPad", "family: iPhone", 1):                                  "one iPad and one iPhone at most",
		strings.Replace(good, `model: "iPhone 17"`, `model: "iPad Air"`, 1):                         "is not an iPhone",
		strings.Replace(good, "on: [ipad]", "on: [watch]", 1):                                       `"watch" is not in devices`,
		strings.Replace(good, "AppTests/ModelTests", "App Tests", 1):                                "Target/Class/method",
		strings.Replace(good, "maestro: flows/quick.yaml", "maestro: ../x.yaml", 1):                 "stay in it",
		strings.Replace(good, "    film: true\n", "", 1):                                            "setup is only for a filmed flow",
		strings.Replace(good, "xctest: AppTests/ModelTests", "xctest: A/B\n    maestro: a.yaml", 1): "one of xctest and maestro",
		strings.Replace(good, "AppUITests/TempoUITests/test_oneTap", "AppTests/ModelTests", 1):      "used twice",
		strings.Replace(good, "build: scripts/build.sh", "", 1):                                     "build is empty",
	} {
		_, err := Parse([]byte(in))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error with %q, got %v", want, err)
		}
	}
}

func TestLoadChecksTheFlowFiles(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "flows"), 0o755)
	os.WriteFile(filepath.Join(root, "plan.yml"), []byte(good), 0o644)
	os.WriteFile(filepath.Join(root, "flows/quick.yaml"), nil, 0o644)
	if _, err := Load(root, "plan.yml"); err == nil || !strings.Contains(err.Error(), "flows/open.yaml") {
		t.Fatalf("a missing setup flow: %v", err)
	}
	os.WriteFile(filepath.Join(root, "flows/open.yaml"), nil, 0o644)
	if _, err := Load(root, "plan.yml"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(root, "../plan.yml"); err == nil {
		t.Fatal("a path out of the repository: want an error")
	}
}

func sample() *Results {
	return &Results{Plan: "plan.yml", Items: []ItemResult{
		{Entry: "U/A", Kind: "xctest", Device: "ipad", State: Passed, Scenarios: []string{"One tap"}},
		{Entry: "U/A", Kind: "xctest", Device: "iphone", State: Failed, Scenarios: []string{"One tap"}, Reason: "1 of 2 failed",
			Methods: []MethodResult{{ID: "U/A/test_x", State: Failed, Reason: "not found"}, {ID: "U/A/test_y", State: Passed}}},
		{Entry: "f.yaml", Kind: "maestro", Device: "ipad", State: NotRun, Reason: "the Simulator stopped"},
		{Entry: "g.yaml", Kind: "maestro", Device: "ipad", State: Passed},
	}}
}

func TestABuildOnlyRunIsNoEvidence(t *testing.T) {
	r := &Results{Plan: "plan.yml", BuildOnly: true, Steps: []StepResult{{Kind: "build", State: Passed}}}
	if r.ExitCode() != ExitPassed {
		t.Fatal("a good build: want 0")
	}
	if !strings.Contains(r.NotEvidence(), "no test ran") {
		t.Fatalf("got %q", r.NotEvidence())
	}
	r.Steps = append(r.Steps, StepResult{Kind: "check", Name: "lint", State: Failed})
	if r.ExitCode() != ExitFailed {
		t.Fatal("a failed check: want 1")
	}
}

func TestSelectWhatFailed(t *testing.T) {
	want := []Sel{{Entry: "U/A", Device: "iphone", Methods: []string{"U/A/test_x"}}, {Entry: "f.yaml", Device: "ipad"}}
	if got := sample().FailedSel(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	p, _ := Parse([]byte(good))
	items, err := p.Items([]Sel{{Entry: "AppUITests/TempoUITests/test_oneTap", Device: "iphone"}})
	if err != nil || len(items) != 1 || items[0].Device != "iphone" {
		t.Fatalf("%v %v", items, err)
	}
	if _, err := p.Items([]Sel{{Entry: "nothing"}}); err == nil {
		t.Fatal("an unknown test: want an error")
	}
}

func TestScenariosExitCodeAndSummary(t *testing.T) {
	r := sample()
	sc := r.Scenarios()
	if len(sc) != 3 || sc[0].Name != "One tap" || sc[0].State != Failed || sc[1].State != NotRun || sc[2].State != Passed {
		t.Fatalf("%+v", sc)
	}
	if r.ExitCode() != ExitFailed {
		t.Fatal("a failed test: want 1")
	}
	s := r.Summary()
	for _, w := range []string{"2 passed, 1 failed, 1 not run", "failed on iphone: U/A", "U/A/test_x: not found", "not run on ipad: f.yaml"} {
		if !strings.Contains(s, w) {
			t.Errorf("no %q in\n%s", w, s)
		}
	}
	r.Items = append(r.Items[:1], r.Items[2:]...)
	if r.ExitCode() != ExitNotRun {
		t.Fatal("a test that did not run: want 4")
	}
	r.Items = r.Items[:1]
	if r.ExitCode() != ExitPassed {
		t.Fatal("all passed: want 0")
	}
	r.Steps = []StepResult{{Kind: "check", Name: "lint", State: Failed}}
	if r.ExitCode() != ExitFailed {
		t.Fatal("a failed check: want 1")
	}
	// No test at all is not a pass.
	if (&Results{}).ExitCode() == ExitPassed {
		t.Fatal("no items: must not pass")
	}
	if (&Results{Dirty: true, Partial: true}).NotEvidence() == "" {
		t.Fatal("a partial run is not evidence")
	}
}
