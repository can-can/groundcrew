package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

func TestSendATestPlan(t *testing.T) {
	clone, _, _ := repoFixture(t)
	var got struct {
		Cmd  *string
		Test struct {
			Plan, Commit string
			Dirty        bool
			BuildOnly    bool   `json:"build_only"`
			FullBecause  string `json:"full_because"`
			Select       []testplan.Sel
		}
	}
	sent := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent++
		must(t, r.ParseMultipartForm(1<<20))
		got.Test.Select, got.Test.BuildOnly = nil, false
		must(t, json.Unmarshal([]byte(r.FormValue("spec")), &got))
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"0123456789abcdef","state":"queued","wake":true,"position":1,"dir":"/w"}`))
	}))
	defer srv.Close()
	t.Setenv("GC_JOBS_URL", srv.URL)
	t.Setenv("GC_JOBS_TOKEN", "tok")
	try := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		code := run(append([]string{"test", "-C", clone}, args...), &out, &errb)
		return code, errb.String()
	}
	// The example of plan-help is a good plan.
	must(t, os.MkdirAll(filepath.Join(clone, "maestro"), 0o755))
	must(t, os.WriteFile(filepath.Join(clone, "maestro", "quick.yaml"), nil, 0o644))
	_, text, _ := strings.Cut(planHelp, "\n\n")
	text, _, _ = strings.Cut(text, "\nOther fields")
	must(t, os.WriteFile(filepath.Join(clone, "plan.yml"), []byte(text), 0o644))
	if code, msg := try("plan.yml"); code == 0 || !strings.Contains(msg, "maestro/open.yaml") || sent != 0 {
		t.Fatalf("a missing flow must stop the plan here: %d %s", code, msg)
	}
	must(t, os.WriteFile(filepath.Join(clone, "maestro", "open.yaml"), nil, 0o644))
	code, msg := try("plan.yml")
	if code != 0 || got.Test.Plan != "plan.yml" || !got.Test.Dirty || got.Test.Commit != git(t, clone, "rev-parse", "HEAD") || got.Cmd != nil {
		t.Fatalf("exit %d %+v\n%s", code, got, msg)
	}
	if !strings.Contains(msg, "3 tests") || !strings.Contains(msg, "not evidence") {
		t.Fatalf("the note: %s", msg)
	}
	// Options can be after the plan. One method of an entry can run alone.
	if code, msg := try("plan.yml", "--only", "maestro/quick.yaml"); code != 0 || len(got.Test.Select) != 1 {
		t.Fatalf("exit %d %+v %s", code, got.Test, msg)
	}
	if code, msg := try("plan.yml", "--only", "nothing"); code == 0 || !strings.Contains(msg, `no test "nothing"`) {
		t.Fatalf("exit %d %s", code, msg)
	}
	// Only what failed in an earlier job of this issue.
	job := filepath.Join(filepath.Dir(clone), ".macos-jobs", "aaaabbbbccccdddd", "artifacts", "test")
	must(t, os.MkdirAll(job, 0o755))
	b, _ := json.Marshal(testplan.Results{Items: []testplan.ItemResult{
		{Entry: "maestro/quick.yaml", Device: "ipad", State: testplan.Passed},
		{Entry: "AppUITests/TempoUITests/test_oneTap", Device: "iphone", State: testplan.Failed}}})
	must(t, os.WriteFile(filepath.Join(job, "results.json"), b, 0o644))
	if code, msg := try("plan.yml", "--failed-of", "aaaabbbbccccdddd"); code != 0 || len(got.Test.Select) != 1 || got.Test.Select[0].Device != "iphone" {
		t.Fatalf("exit %d %+v %s", code, got.Test, msg)
	}
	if code, msg := try("plan.yml", "--failed-of", "../../etc"); code == 0 || !strings.Contains(msg, "not a job ID") {
		t.Fatalf("exit %d %s", code, msg)
	}
	// Only the build: no selection, and there is nothing to run again.
	if code, msg := try("plan.yml", "--build-only"); code != 0 || !got.Test.BuildOnly || !strings.Contains(msg, "no test runs") {
		t.Fatalf("exit %d %+v %s", code, got.Test, msg)
	}
	if code, _ := try("plan.yml", "--full-because", "a.yaml is not in the plan now"); code != 0 || got.Test.FullBecause != "a.yaml is not in the plan now" || len(got.Test.Select) != 0 {
		t.Errorf("a full run with a reason: %d %+v", code, got.Test)
	}
	if code, msg := try("plan.yml", "--full-because", "x", "--only", "maestro/quick.yaml"); code == 0 || !strings.Contains(msg, "--full-because") {
		t.Errorf("a reason with a part of the plan: %d %s", code, msg)
	}
	for _, more := range [][]string{{"--only", "maestro/quick.yaml"}, {"--failed-of", "aaaabbbbccccdddd"}} {
		if code, msg := try(append([]string{"plan.yml", "--build-only"}, more...)...); code == 0 || !strings.Contains(msg, "--build-only") {
			t.Fatalf("%v: exit %d %s", more, code, msg)
		}
	}
	b, _ = json.Marshal(testplan.Results{BuildOnly: true})
	must(t, os.WriteFile(filepath.Join(job, "results.json"), b, 0o644))
	if code, msg := try("plan.yml", "--failed-of", "aaaabbbbccccdddd"); code == 0 || !strings.Contains(msg, "ran no tests") {
		t.Fatalf("exit %d %s", code, msg)
	}
	must(t, os.MkdirAll(filepath.Join(clone, "build"), 0o755))
	must(t, os.WriteFile(filepath.Join(clone, "build", "plan.yml"), []byte(text), 0o644))
	if code, msg := try("build/plan.yml"); code == 0 || !strings.Contains(msg, "git ignores") {
		t.Fatalf("a plan that git ignores: %d %s", code, msg)
	}
}
