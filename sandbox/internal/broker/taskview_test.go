package broker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
)

const (
	tvWorkspace = "11111111-1111-4111-8111-111111111111"
	tvIssue     = "22222222-2222-4222-8222-222222222222"
	tvRun       = "33333333-3333-4333-8333-333333333333"
)

func getJSON[T any](t *testing.T, f *pageFix, path string, status int) (v T) {
	t.Helper()
	r, b := f.do("GET", path, pageKey, "", false)
	if r.StatusCode != status {
		t.Fatalf("%s: %d %s", path, r.StatusCode, b)
	}
	must(t, json.Unmarshal([]byte(b), &v))
	return v
}

func saveJob(t *testing.T, workdir, folder, result string) {
	t.Helper()
	d := filepath.Join(workdir, jobsDirName, folder)
	must(t, os.MkdirAll(d, 0o755))
	must(t, os.WriteFile(filepath.Join(d, "result.json"), []byte(result), 0o644))
}

// The page shows the runs that the platform knows, and the results of the jobs that
// are in the work folders of the task.
func TestIssueTask(t *testing.T) {
	f := newPageFix(t)
	f.m.cfg.WorkRoot = t.TempDir()
	workdir := filepath.Join(f.m.cfg.WorkRoot, "ws", "demo", "t1", "workdir")
	saveJob(t, workdir, "487b4e19ded92b3e10bd344e3ad5537e", `{"id":"487b4e19ded92b3e10bd344e3ad5537e","state":"passed","host":"mini","cmd":"x","queued":"2026-12-25T10:00:10Z"}`)
	saveJob(t, workdir, "587b4e19ded92b3e10bd344e3ad5537e", `{"id":"587b4e19ded92b3e10bd344e3ad5537e","state":"running","host":"mini","cmd":"x","queued":"2026-12-25T10:00:20Z"}`)
	pl := newFakePlatform(key.PlatformMultica, allPlatformCaps(key.KindIssue))
	var fault error
	pl.task = func(k key.Key) (PlatformTask, error) {
		if want := (key.Key{Platform: key.PlatformMultica, Scope: tvWorkspace, Kind: key.KindIssue, TaskID: tvIssue}); k != want {
			t.Errorf("key %+v", k)
		}
		l := Label{Platform: key.PlatformMultica, Kind: "issue", Issue: "DEMO-7", IssueID: tvIssue}
		return PlatformTask{Label: l, Runs: []adapter.TaskRun{{ID: "r2", Agent: "Leo", Status: "running"}, {ID: "r1", Agent: "Mia"}}, WorkDirs: []string{workdir}}, fault
	}
	f.a.Platforms = NewPlatforms(pl)
	path := "/api/platforms/multica/tasks/" + tvWorkspace + "/" + tvIssue
	if r, _ := f.do("GET", path, "", "", false); r.StatusCode != 401 {
		t.Fatalf("no session: %d", r.StatusCode)
	}
	for _, fault = range []error{nil, taskFaultError("Multica does not have this issue now, so there is no transcript.")} {
		got := getJSON[IssueTask](t, f, path, 200)
		if got.Label.Issue != "DEMO-7" || len(got.Runs) != 2 || got.Runs[0].ID != "r2" || (got.Error != "") != (fault != nil) {
			t.Errorf("%+v", got)
		}
		if len(got.Jobs) != 2 || got.Jobs[0].State != "lost" || got.Jobs[1].State != "passed" || got.Jobs[1].Host != "mini" {
			t.Errorf("jobs: %+v", got.Jobs)
		}
	}
	if r, _ := f.do("GET", path+"/runs/"+tvRun+"?after=-1", pageKey, "", false); r.StatusCode != 400 {
		t.Errorf("a bad number: %d", r.StatusCode)
	}
	for _, p := range []string{"/api/platforms/multica/tasks/" + tvWorkspace + "/..%2f..%2fagents", path + "/runs/a%3Fb"} {
		if r, _ := f.do("GET", p, pageKey, "", false); r.StatusCode != 404 {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
	}
}

// An adapter knows the cause of a run from the first words of the wake-up.
func TestTheWordsOfAWakeUp(t *testing.T) {
	mac, linux := Job{ID: "j1", State: JobPassed}, Job{ID: "j2", State: JobPassed, OS: osLinux}
	for intro, jobs := range map[string][]Job{adapter.MacosWakeIntro: {mac}, adapter.JobsWakeIntro: {linux}} {
		var batch []pendingJob
		for _, j := range jobs {
			batch = append(batch, pendingJob{job: j})
		}
		if text := formatWakeInstruction(key.Key{}, "", batch, nil); !strings.HasPrefix(text, intro) {
			t.Errorf("%q does not start with %q", text, intro)
		}
	}
}

// The agent can write in the work folder.
func TestSavedJobsRefusesWhatIsNotAResult(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "ws", "a", "b")
	id := func(c string) string { return strings.Repeat(c, 32) }
	good := func(i string) string { return `{"id":"` + i + `","state":"passed"}` }
	saveJob(t, work, id("a"), good(id("a")))
	saveJob(t, work, id("b"), good(id("a")))                              // the ID of a different job
	saveJob(t, work, id("c"), good(id("c"))+strings.Repeat(" ", 300<<10)) // too large
	saveJob(t, work, "bad.name", good("bad.name"))
	outside := t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, "result.json"), []byte(good(id("d"))), 0o644))
	jobs := filepath.Join(work, jobsDirName)
	must(t, os.Symlink(outside, filepath.Join(jobs, id("d"))))
	must(t, os.Mkdir(filepath.Join(jobs, id("e")), 0o755))
	must(t, os.Symlink(filepath.Join(outside, "result.json"), filepath.Join(jobs, id("e"), "result.json")))
	must(t, os.Mkdir(filepath.Join(jobs, id("f")), 0o755))
	must(t, syscall.Mkfifo(filepath.Join(jobs, id("f"), "result.json"), 0o644))
	if got := savedJobs(root, work); len(got) != 1 || got[0].ID != id("a") {
		t.Errorf("%+v", got)
	}
	for _, d := range []string{"", "/etc", root, root + "/ws/../../x", outside, filepath.Join(root, "ws", "none")} {
		if got := savedJobs(root, d); got != nil {
			t.Errorf("%q: %+v", d, got)
		}
	}
	link := filepath.Join(root, "ws", "a", "c")
	must(t, os.Mkdir(link, 0o755))
	must(t, os.Symlink(jobs, filepath.Join(link, jobsDirName)))
	if got := savedJobs(root, link); got != nil {
		t.Errorf("a link to the jobs of another task: %+v", got)
	}
}

func TestTaskJobs(t *testing.T) {
	f := newPageFix(t)
	f.m.cfg.WorkRoot = t.TempDir()
	f.a.PageRuns = pageRuns(t, quick)
	v := startPage(t, f.a.PageRuns, PageRunSpec{Program: "claude", Prompt: "x", Repo: "o/app"})
	ended(t, f.a.PageRuns, v.Task)
	work := filepath.Join(f.m.cfg.WorkRoot, "ws", "local", v.Task)
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	saveJob(t, work, a, `{"id":"`+a+`","state":"failed","queued":"2026-12-25T10:00:00Z"}`)
	saveJob(t, filepath.Join(work, "app"), b, `{"id":"`+b+`","state":"passed","queued":"2026-12-25T11:00:00Z"}`)
	type answer struct{ Jobs []JobView }
	if got := getJSON[answer](t, f, "/api/tasks/"+v.Task+"/jobs", 200).Jobs; len(got) != 2 || got[0].ID != b || got[1].ID != a {
		t.Errorf("%+v", got)
	}
	if got := getJSON[answer](t, f, "/api/tasks/unknown/jobs", 200).Jobs; got == nil || len(got) != 0 {
		t.Errorf("an unknown task: %+v", got)
	}
}

func TestArtifactsHaveTheNameOfTheTask(t *testing.T) {
	k := key.Local("claude", "t1")
	if l := (*Platforms)(nil).Label(k); l.Task != "t1" {
		t.Fatalf("%+v", l)
	}
	s, _, _ := startArtifacts(t)
	a := &Admin{Artifacts: s}
	mux := http.NewServeMux()
	a.artifactRoutes(mux, func(h http.HandlerFunc) http.HandlerFunc { return h })
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/artifacts", nil))
	var got struct{ Artifacts []ArtifactView }
	must(t, json.Unmarshal(w.Body.Bytes(), &got))
	if len(got.Artifacts) != 2 || got.Artifacts[0].Label.Task != "t1" || got.Artifacts[1].Label != (Label{}) {
		t.Errorf("%s", w.Body)
	}
}
