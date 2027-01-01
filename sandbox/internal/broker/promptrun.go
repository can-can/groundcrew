package broker

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The work folder of a key of an adapter is /work/ws/p-<platform>/<key ID>. An
// adapter needs no access to the work volume: the broker makes the folder at the first
// run with a prompt, and deletes it some days after the last sandbox of the key.

const (
	// workKeep is the time for a person to open a closed task again.
	workKeep = 7 * 24 * time.Hour
	// workUnused is the end of the name of a file next to a work folder. Its time is
	// the first clean-up that found no sandbox for the folder. No sandbox can write there.
	workUnused = ".unused"
)

func (m *Manager) workOf(k key.Key) string {
	return filepath.Join(m.cfg.WorkRoot, "ws", "p-"+k.Platform, k.ID())
}

// promptRun gives a request with a prompt its folders, argv and env. The key has one
// folder, so a run continues the session of the last one.
func (m *Manager) promptRun(req wire.RunRequest) (wire.RunRequest, error) {
	bad := func(form string, a ...any) (wire.RunRequest, error) {
		return req, &BadRequestError{fmt.Errorf(form, a...)}
	}
	prog, _ := wire.ProgramOf(req.Program)
	switch {
	case shortNames(req.Key.Platform):
		return bad("a run of the platform %s needs argv, not a prompt", req.Key.Platform)
	case len(req.Argv)+len(req.Env)+len(req.Paths) > 0 || req.Cwd != "":
		return bad("a run with a prompt cannot have argv, env, cwd or paths")
	case prog != wire.ProgramClaude && prog != wire.ProgramCodex:
		return bad("a prompt is possible only with the program claude or codex")
	case strings.TrimSpace(req.Prompt) == "":
		return bad("the prompt is empty")
	case utf8.RuneCountInString(req.Prompt) > promptMax:
		return bad("the prompt has more than %d characters", promptMax)
	}
	if err := m.useWork(req.Key); err != nil {
		return req, err
	}
	run, _, err := promptRequest(m.workOf(req.Key), prog, req.Model, req.Prompt, req.Repo, true)
	if err != nil {
		return req, err
	}
	req.Argv, req.Env, req.Cwd, req.Paths = run.Argv, run.Env, run.Cwd, run.Paths
	return req, nil
}

// useWork stops the time after which sweepWork deletes the work folder of k.
func (m *Manager) useWork(k key.Key) error {
	ks := m.keyState(k.ID())
	ks.mu.Lock() // not while sweepWork deletes the folder
	defer ks.mu.Unlock()
	return removeFile(m.workOf(k) + workUnused)
}

// sweepWork deletes the work folders that have no sandbox for workKeep.
func (m *Manager) sweepWork(now time.Time) error {
	folders, _ := filepath.Glob(filepath.Join(m.cfg.WorkRoot, "ws", "p-*", "*"))
	var errs []error
	for _, work := range folders {
		if filepath.Base(filepath.Dir(work)) == "p-"+key.PlatformOwn {
			continue // no sandbox uses these: OwnAPI.CleanUp removes the old results
		}
		if id := filepath.Base(work); keyIDRe.MatchString(id) {
			errs = append(errs, m.sweepOne(work, m.keyState(id), now))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) sweepOne(work string, ks *keyState, now time.Time) error {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	note := work + workUnused
	if ks.active > 0 || ks.primary != nil || len(ks.extras) > 0 {
		return removeFile(note)
	}
	st, err := os.Lstat(note)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return os.WriteFile(note, nil, 0o600)
	case err != nil || now.Sub(st.ModTime()) < workKeep:
		return err
	}
	if err := removeTree(work); err != nil {
		return err
	}
	log.Printf("gc: deleted the work folder %s", work)
	return removeFile(note)
}

// removeFile is good also when the file is not there.
func removeFile(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
