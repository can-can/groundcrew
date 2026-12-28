package broker

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/localrun"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// The page of one task: what the state and the list of the artifacts do not
// have. That is the transcript of a task, which the broker reads from its
// platform at each request and does not keep, and the jobs that ended.

// IssueTask is the answer for one task of a platform.
type IssueTask struct {
	Label Label             `json:"label"`
	Runs  []adapter.TaskRun `json:"runs"` // newest first
	Jobs  []JobView         `json:"jobs"` // newest first
	// Error says why there are no runs. The jobs are there also then.
	Error string `json:"error,omitempty"`
}

const (
	// jobsOfTaskMax is the most ended jobs of a task on its page.
	jobsOfTaskMax = 50
	jobResultMax  = 256 << 10
	jobFoldersMax = 2000 // the most names that the broker reads in one folder
)

func (a *Admin) taskViewRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	resolve := func(w http.ResponseWriter, r *http.Request) (Platform, key.Key, bool) {
		plat, scope, task := r.PathValue("platform"), r.PathValue("scope"), r.PathValue("task")
		if !key.ValidPlatform(plat) || !key.ValidID(scope) || !key.ValidID(task) {
			adminFail(w, http.StatusNotFound, "There is no task with this address.")
			return nil, key.Key{}, false
		}
		pl, ok := a.Platforms.get(plat)
		if !ok {
			adminFail(w, http.StatusNotFound, "There is no task with this address.")
			return nil, key.Key{}, false
		}
		kind, ok := transcriptKind(pl)
		if !ok {
			adminFail(w, http.StatusNotFound, "There is no task with this address.")
			return nil, key.Key{}, false
		}
		return pl, key.Key{Platform: plat, Scope: scope, Kind: kind, TaskID: task}, true
	}
	mux.HandleFunc("GET /api/platforms/{platform}/tasks/{scope}/{task}", auth(func(w http.ResponseWriter, r *http.Request) {
		pl, k, ok := resolve(w, r)
		if !ok {
			return
		}
		pt, err := pl.Task(r.Context(), k)
		if errors.Is(err, errNone) {
			adminFail(w, http.StatusNotFound, "There is no task with this address.")
			return
		}
		out := IssueTask{Label: pt.Label, Runs: pt.Runs}
		if out.Runs == nil {
			out.Runs = []adapter.TaskRun{}
		}
		if out.Label.Kind == "" {
			out.Label = a.Platforms.Label(k)
		}
		if err != nil {
			out.Error = taskFault(pl, err)
		}
		out.Jobs = a.jobsOf(func(j key.Key) bool {
			return j.Platform == k.Platform && j.Kind == k.Kind && j.Scope == k.Scope && j.TaskID == k.TaskID
		}, pt.WorkDirs, Label{Platform: k.Platform, Kind: string(k.Kind)})
		adminReply(w, http.StatusOK, out)
	}))
	mux.HandleFunc("GET /api/platforms/{platform}/tasks/{scope}/{task}/runs/{run}", auth(func(w http.ResponseWriter, r *http.Request) {
		pl, k, ok := resolve(w, r)
		if !ok {
			return
		}
		run := r.PathValue("run")
		if !key.ValidID(run) {
			adminFail(w, http.StatusNotFound, "There is no task with this address.")
			return
		}
		after, err := strconv.Atoi(cmp.Or(r.URL.Query().Get("after"), "0"))
		if err != nil || after < 0 {
			adminFail(w, http.StatusBadRequest, "The value after must be a number: 0 or more.")
			return
		}
		steps, last, err := pl.Steps(r.Context(), k, run, after)
		if errors.Is(err, errNone) {
			adminFail(w, http.StatusNotFound, "There is no task with this address.")
			return
		}
		if err != nil {
			adminFail(w, http.StatusBadGateway, taskFault(pl, err))
			return
		}
		if steps == nil {
			steps = []adapter.Step{}
		}
		adminReply(w, http.StatusOK, map[string]any{"last": last, "steps": steps})
	}))
	mux.HandleFunc("GET /api/tasks/{task}/jobs", auth(func(w http.ResponseWriter, r *http.Request) {
		task := r.PathValue("task")
		var dirs []string
		if v, ok := a.PageRuns.known(task); ok {
			work, _ := localrun.Folders(a.M.cfg.WorkRoot, "", "", task)
			dirs = append(dirs, work)
			if v.Repo != "" {
				dirs = append(dirs, localrun.RepoDir(work, v.Repo))
			}
		}
		adminReply(w, http.StatusOK, map[string]any{"jobs": a.jobsOf(func(k key.Key) bool {
			return k.Platform == key.PlatformLocal && k.Kind == key.KindTask && k.TaskID == task
		}, dirs, Label{Platform: key.PlatformLocal, Kind: string(key.KindTask), Task: task})})
	}))
}

// known is Get, also when there is no service.
func (p *PageRuns) known(task string) (PageRunView, bool) {
	if p == nil {
		return PageRunView{}, false
	}
	return p.Get(task)
}

// taskFault is the text of err for the page. It never contains an address.
func taskFault(pl Platform, err error) string {
	var fe taskFaultError
	if errors.As(err, &fe) {
		return string(fe)
	}
	log.Printf("broker page: the transcript of a task of %s: %v", pl.Name(), err)
	return pl.Title() + " does not answer, so there is no transcript now."
}

// jobsOf gives the jobs of a task, the newest first: those that the broker
// knows, and those whose result is in one of the work folders. The broker
// forgets a job when it starts again, but its result stays in the folder.
func (a *Admin) jobsOf(is func(key.Key) bool, dirs []string, savedLabel Label) []JobView {
	out, have := []JobView{}, map[string]bool{}
	add := func(j Job, l Label) {
		j.Cmd = safetext.Cut(j.Cmd, 300)
		have[j.ID] = true
		out = append(out, JobView{j, l})
	}
	if a.Jobs != nil {
		for _, oj := range a.Jobs.all() {
			if is(oj.key) {
				add(oj.job, a.Platforms.Label(oj.key))
			}
		}
	}
	for _, d := range dirs {
		for _, j := range savedJobs(cmp.Or(a.M.cfg.WorkRoot, "/work"), d) {
			if !have[j.ID] {
				if !j.done() { // the broker lost it
					j.State = "lost"
				}
				add(j, savedLabel)
			}
		}
	}
	slices.SortStableFunc(out, func(x, y JobView) int { return y.Queued.Compare(x.Queued) })
	return out[:min(len(out), jobsOfTaskMax)]
}

// savedJobs reads the results of the jobs in the work folder dir. The agent can
// write there, so the broker does not follow a link out of the volume, does not
// open a FIFO, and reads a small file only.
func savedJobs(workRoot, dir string) []Job {
	rel, err := filepath.Rel(workRoot, dir)
	if err != nil || !filepath.IsLocal(rel) || !strings.HasPrefix(rel, "ws"+string(filepath.Separator)) {
		return nil
	}
	root, err := os.OpenRoot(workRoot)
	if err != nil {
		return nil
	}
	defer root.Close()
	rel = filepath.Join(rel, jobsDirName)
	folder := func(p string) bool { fi, err := root.Lstat(p); return err == nil && fi.IsDir() }
	if !folder(rel) {
		return nil
	}
	d, err := root.Open(rel)
	if err != nil {
		return nil
	}
	ids, _ := d.Readdirnames(jobFoldersMax)
	d.Close()
	var out []Job
	for _, id := range ids {
		if !jobIDRe.MatchString(id) || !folder(filepath.Join(rel, id)) {
			continue
		}
		var j Job
		if readSmall(root, filepath.Join(rel, id, "result.json"), &j) && j.ID == id {
			out = append(out, j)
		}
	}
	return out
}

func readSmall(root *os.Root, name string, v any) bool {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() > jobResultMax {
		return false
	}
	b, err := io.ReadAll(io.LimitReader(f, jobResultMax))
	return err == nil && json.Unmarshal(b, v) == nil
}
