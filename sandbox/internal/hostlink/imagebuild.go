package hostlink

import (
	"bufio"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// The scripts that build the VM image are in the host agent. The broker only
// asks for the build; it sends no script, no name and no setting.
//
//go:embed vmimage/build-image.sh vmimage/config.env vmimage/provision.sh
var imageScripts embed.FS

// The states of the VM image on a Mac.
const (
	ImageNone     = "none"     // there is no image, and no build ran
	ImageBuilding = "building" // the build runs
	ImageReady    = "ready"    // the image is there
	ImageFailed   = "failed"   // there is no image, and the last build failed
)

// ImageStatus is the answer to the verbs image-status and image-build.
type ImageStatus struct {
	State string `json:"state"`
	// Phase is the last line of the build output that starts with "== "
	// (building and failed).
	Phase string `json:"phase,omitempty"`
	// Started and Ended are the times of the last build of the host agent.
	// They are zero for an image that a person made.
	Started time.Time `json:"started,omitzero"`
	Ended   time.Time `json:"ended,omitzero"`
	// LastOutput is the time of the last output (building and failed).
	LastOutput time.Time `json:"last_output,omitzero"`
	Error      string    `json:"error,omitempty"` // the cause (failed)
}

// ImageBuilder is a Runner that can build the VM image of this Mac.
type ImageBuilder interface {
	ImageStatus(ctx context.Context) (ImageStatus, error)
	// ImageBuild starts the build and does not wait for its end. When a build
	// runs, or the image is there, it starts nothing.
	ImageBuild(ctx context.Context) (ImageStatus, error)
}

// imageWrap runs as: bash -c imageWrap <folder>. It keeps the exit code of the
// build in a file, because the host agent can start again during the build.
const imageWrap = `/bin/bash "$0/build-image.sh"; echo $? > "$0/exit.new" && mv "$0/exit.new" "$0/exit"`

// imageRun is the file run.json: the last build that a host agent started.
type imageRun struct {
	Pid     int       `json:"pid"`
	Started time.Time `json:"started"`
}

// imageDir has the scripts and the state of the last build.
func (t *Tart) imageDir() string { return filepath.Join(t.LogDir, "image-build") }
func (t *Tart) imageLog() string { return filepath.Join(t.LogDir, "image-build.log") }

// imageLock is the lock of build-image.sh: a folder with the process ID.
func (t *Tart) imageLock() string {
	store := os.Getenv("TART_HOME")
	if store == "" {
		home, _ := os.UserHomeDir()
		store = filepath.Join(home, ".tart")
	}
	return filepath.Join(store, t.base()+"-build.lock")
}

func (t *Tart) ImageStatus(ctx context.Context) (ImageStatus, error) {
	t.imageMu.Lock()
	defer t.imageMu.Unlock()
	return t.imageStatus(ctx)
}

func (t *Tart) ImageBuild(ctx context.Context) (ImageStatus, error) {
	t.imageMu.Lock()
	defer t.imageMu.Unlock()
	st, err := t.imageStatus(ctx)
	if err != nil || st.State == ImageBuilding || st.State == ImageReady {
		return st, err
	}
	if err := t.startImageBuild(); err != nil {
		return ImageStatus{}, fmt.Errorf("start the build of the VM image: %w", err)
	}
	t.logf("host agent: the build of the VM image %s started (output: %s)", t.base(), t.imageLog())
	return t.imageStatus(ctx)
}

func (t *Tart) imageStatus(ctx context.Context) (ImageStatus, error) {
	last, err := t.lastImageBuild()
	if err != nil {
		return last, err
	}
	if last.State == ImageBuilding {
		t.watchImageBuild()
		return last, nil
	}
	if st, err := t.imageByHand(); err != nil || st.State == ImageBuilding {
		return st, err
	}
	vms, _, err := t.states(ctx)
	if err != nil {
		return ImageStatus{}, err
	}
	there := vms[t.base()] != ""
	switch {
	case there && last.State == ImageReady:
		return last, nil
	case there:
		return ImageStatus{State: ImageReady}, nil
	case last.State == ImageReady: // the image was deleted after the build
		return ImageStatus{State: ImageNone}, nil
	}
	return last, nil
}

// imageByHand gives the state building when a person runs build-image.sh.
func (t *Tart) imageByHand() (ImageStatus, error) {
	p := filepath.Join(t.imageLock(), "pid")
	b, err := os.ReadFile(p)
	if err != nil { // no lock
		return ImageStatus{}, nil
	}
	pid := strings.TrimSpace(string(b))
	args, err := processArgs(pid)
	if err != nil || !strings.Contains(args, "build-image.sh") {
		return ImageStatus{}, err
	}
	st := ImageStatus{State: ImageBuilding, Phase: "== a build by hand runs on this Mac (process " + cleanText(pid, 10) + ")"}
	if fi, err := os.Stat(p); err == nil {
		st.Started = fi.ModTime().UTC()
	}
	return st, nil
}

// watchImageBuild stops the build when it gives no output for ImageSilence. A
// download of the source image writes a line for each percent, also into a
// file. The watcher counts its own ticks and does not compare clock times,
// because the build also stands still while the Mac sleeps.
func (t *Tart) watchImageBuild() {
	run, err := t.readImageRun()
	if err != nil || run == t.imageWatched {
		return
	}
	t.imageWatched = run
	const ticks = 120
	silence := or(t.ImageSilence, 2*time.Hour)
	go func() {
		tick := time.NewTicker(silence / ticks)
		defer tick.Stop()
		var last time.Time
		for quiet := 0; quiet < ticks; quiet++ {
			<-tick.C
			t.imageMu.Lock()
			st, err := t.lastImageBuild()
			t.imageMu.Unlock()
			if err != nil {
				continue
			}
			if st.State != ImageBuilding || !st.Started.Equal(run.Started) {
				return
			}
			if !st.LastOutput.Equal(last) {
				last, quiet = st.LastOutput, 0
			}
		}
		t.imageMu.Lock()
		defer t.imageMu.Unlock()
		if now, err := t.readImageRun(); err != nil || now != run {
			return
		}
		msg := fmt.Sprintf("the build gave no output for %s, so the host agent stopped it", silence)
		t.logf("host agent: VM image %s: %s", t.base(), msg)
		_ = os.WriteFile(filepath.Join(t.imageDir(), "stopped"), []byte(msg), 0o600)
		// The build is the leader of its process group. The script stops the VM
		// and removes its lock after TERM.
		_ = syscall.Kill(-run.Pid, syscall.SIGTERM)
		time.AfterFunc(time.Minute, func() { _ = syscall.Kill(-run.Pid, syscall.SIGKILL) })
	}()
}

// startImageBuild writes the scripts and starts them in their own session, so
// the build continues when the host agent stops.
func (t *Tart) startImageBuild() error {
	dir := t.imageDir()
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	files, err := imageScripts.ReadDir("vmimage")
	if err != nil {
		return err
	}
	for _, f := range files {
		b, err := imageScripts.ReadFile("vmimage/" + f.Name())
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, f.Name()), b, 0o600); err != nil {
			return err
		}
	}
	lf, err := os.OpenFile(t.imageLog(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer lf.Close()
	argv := append(t.runPrefix(), "/bin/bash", "-c", imageWrap, dir)
	// Not CommandContext: the build is longer than the request.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "BASE_IMAGE="+t.base(), "TART_BIN="+t.Bin)
	cmd.Stdout, cmd.Stderr = lf, lf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	run := imageRun{Started: time.Now().UTC().Truncate(time.Second)}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	run.Pid = cmd.Process.Pid
	b, _ := json.Marshal(run)
	if err := os.WriteFile(filepath.Join(dir, "run.json"), b, 0o600); err != nil {
		// A build that no status shows must not run.
		_ = syscall.Kill(-run.Pid, syscall.SIGTERM)
		return err
	}
	return nil
}

// readImageRun reads run.json. With no build, the process ID is 0.
func (t *Tart) readImageRun() (run imageRun, err error) {
	b, err := os.ReadFile(filepath.Join(t.imageDir(), "run.json"))
	if errors.Is(err, os.ErrNotExist) {
		return run, nil
	}
	if err != nil || json.Unmarshal(b, &run) != nil {
		return imageRun{}, err
	}
	return run, nil
}

// lastImageBuild gives the state of the last build from its files: building,
// ready (the build ended well), failed, or none (no build).
func (t *Tart) lastImageBuild() (ImageStatus, error) {
	run, err := t.readImageRun()
	if err != nil {
		return ImageStatus{}, err
	}
	if run.Pid <= 0 {
		return ImageStatus{State: ImageNone}, nil
	}
	st := ImageStatus{Started: run.Started}
	code, ended, ok := t.imageExit()
	if !ok {
		runs, err := t.imageBuildRuns(run.Pid)
		if err != nil {
			return ImageStatus{}, err
		}
		if !runs { // it can have ended after the first look
			code, ended, ok = t.imageExit()
		} else {
			st.State = ImageBuilding
		}
	}
	if ok && code == "0" {
		st.State, st.Ended = ImageReady, ended
		return st, nil
	}
	var out string
	lf, err := os.Open(t.imageLog())
	if err == nil {
		st.Phase, out = readImageLog(lf)
		if fi, err := lf.Stat(); err == nil {
			st.LastOutput = fi.ModTime().UTC()
		}
		lf.Close()
	}
	if st.State == ImageBuilding {
		return st, nil
	}
	st.State, st.Ended = ImageFailed, ended
	st.Error = "the build ended with exit code " + code
	if !ok {
		st.Ended = st.LastOutput
		st.Error = "the build stopped before its end (a restart of the Mac, for example)"
	}
	if b, err := os.ReadFile(filepath.Join(t.imageDir(), "stopped")); err == nil {
		st.Error = string(b)
	}
	if out != "" {
		st.Error += ": " + out
	}
	return st, nil
}

// imageExit reads the exit code of the last build and the time of its end.
func (t *Tart) imageExit() (code string, ended time.Time, ok bool) {
	p := filepath.Join(t.imageDir(), "exit")
	b, err := os.ReadFile(p)
	if err != nil {
		return "", time.Time{}, false
	}
	fi, err := os.Stat(p)
	if err != nil {
		return "", time.Time{}, false
	}
	return strings.TrimSpace(string(b)), fi.ModTime().UTC(), true
}

// imageBuildRuns reports if the process is the build. After a restart of the
// Mac a different process can have the same number, so the arguments must end
// with the folder of the build.
func (t *Tart) imageBuildRuns(pid int) (bool, error) {
	args, err := processArgs(strconv.Itoa(pid))
	return err == nil && strings.HasSuffix(args, t.imageDir()), err
}

// processArgs gives the program and the arguments of a process ("": there is
// no such process).
func processArgs(pid string) (string, error) {
	out, err := exec.Command("ps", "-ww", "-o", "args=", "-p", pid).Output()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) { // an exit code: no such process
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

const (
	maxPhase = 200 // characters
	maxTail  = 400 // characters
)

// readImageLog gives the last phase line ("== ...") and the end of the output
// that came after it.
func readImageLog(r io.Reader) (phase, tail string) {
	rd := bufio.NewReader(r)
	var line []byte
	var after []string
	end := func() {
		s := cleanText(string(line), maxTail)
		isPhase := strings.HasPrefix(string(line), "== ")
		line = line[:0]
		switch {
		case isPhase:
			phase, after = cleanText(s, maxPhase), nil
		case s != "":
			after = append(after, s)
			if len(after) > 20 {
				after = after[1:]
			}
		}
	}
	for {
		b, err := rd.ReadByte()
		if err != nil {
			break
		}
		if b == '\n' || b == '\r' { // a progress text uses \r
			end()
		} else if len(line) < 4096 {
			line = append(line, b)
		}
	}
	end()
	out := []rune(strings.Join(after, " "))
	return phase, strings.TrimSpace(string(out[max(0, len(out)-maxTail):]))
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// cleanText makes one line with no control characters, of at most n characters.
func cleanText(s string, n int) string {
	s = strings.Map(func(c rune) rune {
		switch {
		case c == '\n' || c == '\t':
			return ' '
		case c == unicode.ReplacementChar || !unicode.IsPrint(c):
			return -1
		}
		return c
	}, ansiRe.ReplaceAllString(s, ""))
	out := []rune(strings.TrimSpace(s))
	return strings.TrimSpace(string(out[:min(len(out), n)]))
}
