package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// The Maestro version that the runner uses. The VM image has the same version
// (internal/hostlink/vmimage/config.env).
const (
	maestroVersion = "2.14.0"
	maestroSHA     = "8ec4d45b57d8fe1cabac5063fba93fe8badd1b0768a01918be2c192b28b96500"
	maestroURL     = "https://github.com/mobile-dev-inc/Maestro/releases/download/cli-" + maestroVersion + "/maestro.zip"
)

// filmMark is the picture that Maestro takes between the setup flow and the
// filmed flow. The time of its file is the start of the video.
const filmMark = "gc-film-start"

// toolFaults are the texts of Maestro for a driver or a Simulator that
// stopped. All other failures are failures of the test.
var toolFaults = regexp.MustCompile(`(?i)(driver (did not|is not|not) (start|ready)|IOSDriverTimeout|driver to start|failed to connect|connection refused|connection reset|unable to (launch|start|install) .*driver|device .*(not (found|connected|booted)|was disconnected)|unable to boot|XCTestDriverUnreachable|channel is closed|socket.*closed)`)

// flow runs one Maestro flow. When a tool stopped, the runner starts the
// Simulator again and runs only this flow again, once. It reports if the
// Simulator is good for more tests.
func (r *runner) flow(ctx context.Context, d *device, item *testplan.Item, it *testplan.ItemResult) bool {
	fault := r.maestroRun(ctx, d, item.Entry, it, 1)
	if fault != "" && ctx.Err() == nil {
		if !r.restart(ctx, d, item.Entry.Name+": "+fault) {
			it.State, it.Reason = testplan.NotRun, "the Simulator stopped and did not start again: "+fault
			r.told(it)
			return false
		}
		if _, err := r.xcrun(ctx, 5*time.Minute, "simctl", "install", d.udid, r.app); err != nil {
			r.say("%v", err)
		}
		it.Repaired = true
		if fault = r.maestroRun(ctx, d, item.Entry, it, 2); fault != "" {
			it.State, it.Reason = testplan.NotRun, "a tool stopped two times: "+fault
		}
	}
	if ctx.Err() != nil {
		it.State, it.Reason = testplan.NotRun, "the job was stopped"
	}
	r.told(it)
	return true
}

// maestroRun runs a flow one time and fills it. It gives the fault text when
// a tool stopped, not the test.
func (r *runner) maestroRun(ctx context.Context, d *device, e *testplan.Entry, it *testplan.ItemResult, try int) (fault string) {
	t := time.Now()
	id := d.name + "-" + slug(e.Name)
	name := "maestro-" + id
	if try > 1 {
		name += "-" + strconv.Itoa(try)
	}
	dir := r.path(gcDir, "results", name)
	r.remove(dir)
	log := r.logPath(name + ".txt")
	file := r.path(e.Maestro)
	limit := e.Limit()
	if e.Setup != "" {
		file = r.path(gcDir, "flows", id+".yaml")
		if err := os.WriteFile(file, []byte(joinFlows(r.plan.App, e.Setup, e.Maestro)), 0o644); err != nil {
			return err.Error()
		}
		limit += 2 * time.Minute
	}
	args := []string{"--port", strconv.Itoa(d.port), "--device", d.udid, "test", "--test-output-dir", dir}
	for _, k := range sortedKeys(e.Env) {
		args = append(args, "-e", k+"="+e.Env[k])
	}
	args = append(args, file)

	raw := r.path(gcDir, "results", name+".mp4")
	var film *film
	if e.Film {
		film = r.record(ctx, d, raw)
	}
	_, code, err := r.do(ctx, command{name: r.maestro, args: args, env: r.maestroEnv(d.simName), log: log, limit: limit})
	if film != nil {
		film.stop()
	}
	it.Seconds = time.Since(t).Round(100 * time.Millisecond).Seconds()
	it.Log = "logs/" + name + ".txt"
	if ctx.Err() != nil {
		return ""
	}
	pics := findPictures(dir)
	it.Shots = nil
	for _, p := range pics.shots {
		if n := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)); n != filmMark {
			if to := r.picture(ctx, p, "shots/"+id+"-"+slug(n)); to != "" {
				it.Shots = append(it.Shots, to)
			}
		}
	}
	if film != nil {
		it.Video = r.cut(ctx, film, raw, "videos/"+id+".mp4", pics.mark, log)
	}
	if err == nil && code == 0 {
		it.State, it.Reason = testplan.Passed, ""
		return ""
	}
	reason, tool := maestroReason(lines(log))
	if err != nil {
		reason = err.Error() + ". " + reason
		tool = tool && errors.Is(err, errTimeout)
	}
	if tool {
		return oneLine(reason, 300)
	}
	it.State, it.Reason = testplan.Failed, reason
	if pics.last != "" {
		it.Picture = r.picture(ctx, pics.last, "failures/"+id)
	}
	if it.Picture == "" {
		shot := r.path(gcDir, "results", name+".png")
		if _, err := r.xcrun(ctx, time.Minute, "simctl", "io", d.udid, "screenshot", shot); err == nil {
			it.Picture = r.picture(ctx, shot, "failures/"+id)
		}
	}
	return ""
}

// joinFlows is a flow that runs setup, marks the start of the film, and runs
// the filmed flow. The file is in .gc/flows, two folders below the root.
func joinFlows(app, setup, flow string) string {
	q := strconv.Quote
	return "appId: " + app + "\n---\n- runFlow: " + q("../../"+setup) + "\n- takeScreenshot: " + filmMark + "\n- runFlow: " + q("../../"+flow) + "\n"
}

// maestroReason gives the failed step of a Maestro log, and tells if a tool
// stopped.
func maestroReason(ls []string) (reason string, tool bool) {
	failed := ""
	for _, l := range ls {
		if s := strings.TrimSpace(l); strings.HasSuffix(s, "FAILED") && failed == "" && !strings.HasPrefix(s, "Run ") {
			failed = strings.TrimSuffix(strings.TrimSpace(strings.TrimSuffix(s, "FAILED")), "...") + ": failed"
		}
	}
	end := strings.Join(ls[max(0, len(ls)-25):], "\n")
	if m := toolFaults.FindString(end); m != "" && failed == "" {
		return m, true
	}
	if failed != "" {
		return failed, false
	}
	return tail(end, 300), false
}

// pictures are the picture files of one Maestro run.
type pictures struct {
	shots []string  // takeScreenshot, in the order of time
	mark  time.Time // the start of the filmed flow
	last  string    // the newest picture that Maestro took by itself
}

func findPictures(dir string) (p pictures) {
	type file struct {
		path string
		at   time.Time
	}
	var shots, own []file
	_ = filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() || strings.ToLower(filepath.Ext(path)) != ".png" {
			return nil
		}
		fi, err := e.Info()
		if err != nil {
			return nil
		}
		if filepath.Base(filepath.Dir(path)) == "screenshots" {
			own = append(own, file{path, fi.ModTime()})
			return nil
		}
		shots = append(shots, file{path, fi.ModTime()})
		if strings.TrimSuffix(e.Name(), ".png") == filmMark {
			p.mark = fi.ModTime()
		}
		return nil
	})
	byTime := func(a, b file) int { return a.at.Compare(b.at) }
	slices.SortFunc(shots, byTime)
	slices.SortFunc(own, byTime)
	for _, s := range shots {
		p.shots = append(p.shots, s.path)
	}
	if len(own) > 0 {
		p.last = own[len(own)-1].path
	}
	return p
}

func sortedKeys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// maestroEnv gives each place and device its own home folder for Maestro:
// two Maestro programs that use one home folder can change each other's files.
func (r *runner) maestroEnv(name string) []string {
	home := filepath.Join(r.tools, "maestro-home", name)
	_ = os.MkdirAll(home, 0o755)
	env := []string{"MAESTRO_OPTS=-Duser.home=" + home, "MAESTRO_DISABLE_UPDATE_CHECK=true", "MAESTRO_CLI_NO_ANALYTICS=1",
		"MAESTRO_CLI_ANALYSIS_NOTIFICATION_DISABLED=true"}
	if r.java != "" {
		env = append(env, "JAVA_HOME="+r.java)
	}
	return env
}

// film is a recording of the screen of a Simulator.
type film struct {
	x     *exec.Cmd
	start time.Time
	end   time.Time
	done  chan error
}

// record starts a recording. It gives nil when the recording did not start.
func (r *runner) record(ctx context.Context, d *device, raw string) *film {
	_ = os.Remove(raw)
	log := raw + ".log"
	lf, err := os.Create(log)
	if err != nil {
		return nil
	}
	defer lf.Close()
	x := exec.Command("xcrun", "simctl", "io", d.udid, "recordVideo", "--codec", "h264", "--force", raw)
	x.Stdout, x.Stderr = lf, lf
	x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := x.Start(); err != nil {
		r.say("film: %v", err)
		return nil
	}
	f := &film{x: x, done: make(chan error, 1)}
	go func() { f.done <- x.Wait() }()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end) && ctx.Err() == nil; time.Sleep(100 * time.Millisecond) {
		if b, _ := os.ReadFile(log); strings.Contains(string(b), "Recording started") {
			break
		}
	}
	f.start = time.Now()
	return f
}

// stop ends the recording. simctl writes the end of the file after SIGINT.
func (f *film) stop() {
	f.end = time.Now()
	_ = syscall.Kill(-f.x.Process.Pid, syscall.SIGINT)
	select {
	case <-f.done:
	case <-time.After(40 * time.Second):
		_ = syscall.Kill(-f.x.Process.Pid, syscall.SIGKILL)
		<-f.done
	}
}

// cut makes the video from the raw film: 1280 x 720, from the mark of the
// setup flow. With no mark it keeps the whole film.
func (r *runner) cut(ctx context.Context, f *film, raw, name string, mark time.Time, log string) string {
	defer os.Remove(raw)
	defer os.Remove(raw + ".log")
	to := filepath.Join(r.dir, name)
	_ = os.MkdirAll(filepath.Dir(to), 0o755)
	args := []string{"--preset", "Preset1280x720", "--source", raw, "--output", to, "--replace"}
	if s := mark.Sub(f.start).Seconds(); !mark.IsZero() && s > 0 && f.end.After(mark) {
		args = append(args, "--start", fmt.Sprintf("%.1f", s))
	}
	why := ""
	for range 2 { // the decoder of a VM fails sometimes ("Cannot Decode")
		_, code, err := r.do(ctx, command{name: "avconvert", args: args, log: log, limit: 5 * time.Minute})
		if err == nil && code == 0 {
			return name
		}
		why = orText(errText(err), fmt.Sprintf("avconvert ended with %d", code))
		if ctx.Err() != nil {
			break
		}
	}
	// The film is evidence: keep it as it is.
	_ = os.Remove(to)
	whole := strings.TrimSuffix(name, ".mp4") + ".mov"
	if err := os.Rename(raw, filepath.Join(r.dir, whole)); err != nil {
		r.note("no video for %s (%s)", name, why)
		return ""
	}
	r.note("%s is the whole film, not cut and not made smaller (%s)", whole, why)
	return whole
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// findMaestro finds Java and the fixed Maestro version: the one of the VM image,
// or the one in the folder of the tools. It installs what is not there. Two
// plans can come here at the same time: a lock file makes the second one wait.
func (r *runner) findMaestro(ctx context.Context) error {
	if m := os.Getenv("GC_TEST_MAESTRO"); m != "" {
		r.maestro = m
		return nil
	}
	if err := os.MkdirAll(r.tools, 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(r.tools, "install.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if err := r.findJava(ctx); err != nil {
		return err
	}
	if r.maestro = r.imageMaestro(ctx); r.maestro != "" {
		return nil
	}
	dir := filepath.Join(r.tools, "maestro-"+maestroVersion)
	r.maestro = filepath.Join(dir, "bin", "maestro")
	if _, err := os.Stat(r.maestro); err == nil {
		return nil
	}
	t := time.Now()
	tmp := dir + ".tmp"
	_ = os.RemoveAll(tmp)
	defer os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	zipFile := filepath.Join(tmp, "maestro.zip")
	if err := download(ctx, maestroURL, zipFile, maestroSHA); err != nil {
		return fmt.Errorf("install Maestro %s: %w", maestroVersion, err)
	}
	if err := unzip(zipFile, tmp); err != nil {
		return fmt.Errorf("install Maestro %s: %w", maestroVersion, err)
	}
	if err := os.Rename(filepath.Join(tmp, "maestro"), dir); err != nil {
		return err
	}
	r.say("installed Maestro %s in %s", maestroVersion, time.Since(t).Round(time.Second))
	return nil
}

// imageMaestro gives the Maestro in the PATH when it has the right version ("":
// it does not).
func (r *runner) imageMaestro(ctx context.Context) string {
	p, err := exec.LookPath("maestro")
	if err != nil {
		return ""
	}
	out, code, err := r.do(ctx, command{name: p, args: []string{"--version"}, env: r.maestroEnv("version"), limit: time.Minute})
	if err != nil || code != 0 || !slices.Contains(strings.Fields(out), maestroVersion) {
		return ""
	}
	return p
}

func (r *runner) findJava(ctx context.Context) error {
	works := func(home string) bool {
		c := command{name: "java", args: []string{"-version"}, limit: time.Minute}
		if home != "" {
			c.name = filepath.Join(home, "bin", "java")
		}
		_, code, err := r.do(ctx, c)
		return err == nil && code == 0
	}
	if works("") {
		return nil
	}
	find := func() bool {
		ps, _ := filepath.Glob("/opt/homebrew/opt/openjdk*/libexec/openjdk.jdk/Contents/Home")
		for _, p := range ps {
			if works(p) {
				r.java = p
				return true
			}
		}
		return false
	}
	if find() {
		return nil
	}
	r.say("no Java in this VM: the runner installs openjdk@17")
	if _, code, err := r.do(ctx, command{name: "brew", args: []string{"install", "openjdk@17"}, log: r.logPath("install-java.txt"), limit: 15 * time.Minute}); err != nil || code != 0 {
		return fmt.Errorf("install openjdk@17: exit %d %s", code, errText(err))
	}
	if !find() {
		return errors.New("Java does not start after the installation of openjdk@17")
	}
	return nil
}

func download(ctx context.Context, url, to, sum string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	rq, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(to)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return fmt.Errorf("the file has the SHA-256 %s, not %s", got, sum)
	}
	return f.Close()
}

func unzip(from, to string) error {
	z, err := zip.OpenReader(from)
	if err != nil {
		return err
	}
	defer z.Close()
	for _, e := range z.File {
		if !filepath.IsLocal(e.Name) {
			return fmt.Errorf("bad name %q in the zip file", e.Name)
		}
		p := filepath.Join(to, e.Name)
		if e.FileInfo().IsDir() {
			if err := os.MkdirAll(p, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := unzipFile(e, p); err != nil {
			return err
		}
	}
	return nil
}

func unzipFile(e *zip.File, p string) error {
	in, err := e.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, e.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(f, in); err != nil {
		return err
	}
	return f.Close()
}
