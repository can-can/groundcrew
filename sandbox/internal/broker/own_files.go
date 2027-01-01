package broker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// The files of an own agent: the results of its jobs, which it downloads, and the files
// of its artifacts, which it sends. Each request reaches only the folder of its key. All
// opens go through os.Root, so a name with "..", a link or a pipe does not lead out.

const (
	// ownKeep is how long the results of a job stay.
	ownKeep        = 7 * 24 * time.Hour
	ownFilesMax    = 5000 // names in the list of one job
	ownUploadTime  = 30 * time.Minute
	ownUploadStart = ".upload-"
)

// The limits of the files that an own agent sends, for one file and for all the
// artifacts of a task.
var ownUploadMax, ownFolderMax int64 = 512 << 20, 2 << 30

// ownNoWait is the answer to "wait" for an own agent.
const ownNoWait = "No comment of a page can start this agent, because it has no sandbox. Use the action read when the owner asks you to look at the comments."

// ownHarness is what the broker tells Open Artifacts about the own agents. There is no
// "wake" in it: then the page says that the agent sees a comment the next time it works.
var ownHarness = map[string]any{
	"harness": "own-agent",
	"caps":    map[string]any{"agentName": "Your coding agent", "tools": "native"},
	"profile": map[string]any{"title": "own agent", "agentName": "Your coding agent", "wakesIdle": false},
}

// jobFolder opens the results folder of a job of the caller.
func (o *OwnAPI) jobFolder(c ownCall, id string) (*os.Root, error) {
	if !jobIDRe.MatchString(id) {
		return nil, fs.ErrNotExist
	}
	work, err := openTaskFolder(c.grant.Key, c.grant.Workdir, o.WorkRoot)
	if err != nil {
		return nil, err
	}
	defer work.Close()
	return openFolderIn(work, filepath.Join(jobsDirName, id))
}

// savedJob reads the result of a job that the broker does not know any more.
func (o *OwnAPI) savedJob(c ownCall, id string) (Job, bool) {
	dir, err := o.jobFolder(c, id)
	if err != nil {
		return Job{}, false
	}
	defer dir.Close()
	var j Job
	if !readSmall(dir, "result.json", &j) || j.ID != id {
		return Job{}, false
	}
	if !j.done() {
		j.State, j.Error = JobFailed, "Groundcrew lost this job. Send it again."
	}
	return j, true
}

// OwnFile is one file in the list of a job.
type OwnFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// jobFile gives a file of a job, or the list of them when the path is empty.
func (o *OwnAPI) jobFile(w http.ResponseWriter, r *http.Request, c ownCall) {
	gone := func() {
		jobReply(w, nil, jobErr(404, "there is no such file of this job. Groundcrew keeps the files for 7 days. The list is at %s/v1/jobs/%s/files/", strings.TrimRight(o.PageURL, "/"), safeID(r.PathValue("id"))))
	}
	dir, err := o.jobFolder(c, r.PathValue("id"))
	if err != nil {
		gone()
		return
	}
	defer dir.Close()
	name := r.PathValue("path")
	if name == "" {
		files, more := listFiles(dir)
		jobReply(w, map[string]any{"files": files, "more": more}, nil)
		return
	}
	if !filepath.IsLocal(name) {
		gone()
		return
	}
	f, err := openRegular(dir, name)
	if err != nil {
		gone()
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		gone()
		return
	}
	// A film is large, and the read limit of the portal would end the download.
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	// The files come from the code of a job: a browser must not show one as a page.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment")
	http.ServeContent(w, r, "", st.ModTime(), f)
}

// safeID gives id for a text, or "ID" when it is not the ID of a job.
func safeID(id string) string {
	if jobIDRe.MatchString(id) {
		return id
	}
	return "ID"
}

// listFiles gives the regular files below dir. It follows no link.
func listFiles(dir *os.Root) (files []OwnFile, more bool) {
	files = []OwnFile{}
	_ = fs.WalkDir(dir.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if len(files) == ownFilesMax {
			more = true
			return fs.SkipAll
		}
		if fi, err := d.Info(); err == nil {
			files = append(files, OwnFile{p, fi.Size()})
		}
		return nil
	})
	return files, more
}

// putFile puts one file into the folder of the artifacts of the task. The path is from
// there, or the full path that an answer of the tool Artifact gives ("root").
func (o *OwnAPI) putFile(w http.ResponseWriter, r *http.Request, c ownCall) {
	fail := func(err error) {
		w.Header().Set("Connection", "close") // the server does not read the rest
		jobReply(w, nil, err)
	}
	if err := o.artifactsFor(c); err != nil {
		fail(err)
		return
	}
	space := o.Artifacts.workspace(c.grant.Key)
	name := r.PathValue("path")
	if rest, ok := strings.CutPrefix("/"+name, space+"/"); ok {
		name = rest
	}
	if !filepath.IsLocal(name) || name != path.Clean(name) || name == "." || strings.ContainsRune(name, 0) || strings.HasPrefix(path.Base(name), ownUploadStart) {
		fail(jobErr(400, "the path must be the name of a file below the folder %s", space))
		return
	}
	tooLarge := jobErr(413, "the file is too large: one file has %d MiB at most, and all artifacts of a task have %d MiB at most", ownUploadMax>>20, ownFolderMax>>20)
	if r.ContentLength > ownUploadMax {
		fail(tooLarge)
		return
	}
	if err := os.MkdirAll(space, 0o700); err != nil {
		fail(fmt.Errorf("make the artifact folder: %w", err))
		return
	}
	root, err := os.OpenRoot(space)
	if err != nil {
		fail(errors.New("the artifact folder does not open"))
		return
	}
	defer root.Close()
	free := min(ownUploadMax, ownFolderMax-folderSize(root))
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(ownUploadTime))
	n, err := storeFile(root, name, http.MaxBytesReader(w, r.Body, max(free, 0)))
	var large *http.MaxBytesError
	switch {
	case errors.As(err, &large):
		fail(tooLarge)
	case err != nil:
		log.Printf("own agents: key=%s put a file: %v", c.grant.Key.ID(), err)
		fail(jobErr(400, "the file was not stored: the way to it has a link or a file that is not a folder, or the transfer stopped"))
	default:
		jobReply(w, map[string]any{"path": filepath.Join(space, name), "size": n}, nil)
	}
}

// storeFile writes the file under a different name first, so the page of an artifact
// never shows a half of it. It does not write through a link.
func storeFile(root *os.Root, name string, from io.Reader) (n int64, err error) {
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return 0, err
		}
	}
	tmp := ownUploadStart + randomID()
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}
	n, err = io.Copy(f, from)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return n, err
}

// folderSize gives the bytes of the regular files below root.
func folderSize(root *os.Root) (n int64) {
	_ = fs.WalkDir(root.FS(), ".", func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// Run cleans up each interval until ctx ends.
func (o *OwnAPI) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if err := errors.Join(o.Agents.CleanUp(ctx, now), o.CleanUp(ctx, now)); err != nil {
				log.Printf("own agents: clean up: %v", err)
			}
		}
	}
}

// CleanUp removes the results of the jobs that ended more than 7 days ago, and the
// folders that have no result any more.
func (o *OwnAPI) CleanUp(_ context.Context, now time.Time) error {
	top := filepath.Join(cmp.Or(o.WorkRoot, "/work"), "ws", "p-"+key.PlatformOwn)
	works, err := os.ReadDir(top)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, d := range works {
		if d.IsDir() && keyIDRe.MatchString(d.Name()) {
			errs = append(errs, o.cleanWork(filepath.Join(top, d.Name()), now))
		}
	}
	return errors.Join(errs...)
}

func (o *OwnAPI) cleanWork(work string, now time.Time) error {
	jobs := filepath.Join(work, jobsDirName)
	ids, err := os.ReadDir(jobs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	o.folders.Lock()
	defer o.folders.Unlock()
	left := 0
	for _, d := range ids {
		st, err := os.Lstat(filepath.Join(jobs, d.Name(), "result.json"))
		if err != nil {
			st, err = d.Info()
		}
		j, known := o.Jobs.peek(d.Name())
		if err != nil || known && !j.done() || now.Sub(st.ModTime()) < ownKeep {
			left++
			continue
		}
		if err := removeTree(filepath.Join(jobs, d.Name())); err != nil {
			return err
		}
	}
	if left > 0 {
		return nil
	}
	return removeTree(work)
}
