package broker

// The logins of the programs and the env file of a run are in the memory of the
// sandbox, never in the key home and never on a disk. The memory is /dev/shm: a
// tmpfs that each container has. It is there while the sandbox is paused, and it
// is gone when the sandbox is deleted or the computer starts again.
//
// The files are there only while a run needs them. The broker removes them at
// the end of the run (cleanMemory). When it cannot, for example because it
// stopped, the next pass of GC does it before it pauses the sandbox.
//
//	/dev/shm/gc-<run>.env    the env file; the command of the run deletes it
//	/dev/shm/gc-codex.json   the login; ~/.codex/auth.json is a link to it
//	/dev/shm/gc-grok.json    the login; ~/.grok/auth.json is a link to it
//	/dev/shm/gc-agy/         the folder of Antigravity
//
// Codex and Grok keep the link, because their login has no refresh token and
// they do not write it. Antigravity renews its login itself: it writes a new file
// and renames it, and a link would become a real file on the disk. So its whole
// folder ~/.gemini/antigravity-cli is a link to memory during a run. All that is
// not a login (conversations, settings) stays on the disk, in the folder
// antigravity-cli.disk, and the memory has links to it.
//
// The two links to a file work with an older version of Groundcrew too: it writes
// the login through the link. The folder of Antigravity has its normal name again
// after the run (tidyHome).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

const (
	// memDir is the memory of a sandbox.
	memDir = "/dev/shm"
	// agyMem is the folder of Antigravity during a run. agyDirRel is its place
	// under $HOME, and agyDiskRel has its files that are not a login.
	agyMem     = memDir + "/gc-agy"
	agyDirRel  = ".gemini/antigravity-cli"
	agyDiskRel = agyDirRel + ".disk"
	// loginBoxHome is the home folder in the sandbox of a sign-in or a renewal.
	loginBoxHome = memDir + "/gc-home"
	// cleanTime limits the removal of the files of a run.
	cleanTime = 15 * time.Second
)

// commandRunner runs a shell command in a sandbox. The OpenSandbox client has it.
type commandRunner interface {
	RunCommand(ctx context.Context, id, command string) error
}

// RunCommand runs a shell command in the sandbox id and waits for its end. The
// error has no output of the command.
func (c *Client) RunCommand(ctx context.Context, id, command string) error {
	ep, err := c.ExecdEndpoint(ctx, id)
	if err != nil {
		return err
	}
	conn, err := dialExecdSession(ctx, c.HTTP, ep, command, false)
	if err != nil {
		return err
	}
	lc := &lockedConn{Conn: conn}
	defer lc.Close()
	_, code, exited, err := talkTo(ctx, lc, nil)
	switch {
	case err != nil:
		return err
	case !exited || code != 0:
		return fmt.Errorf("the command in the sandbox ended with exit code %d", code)
	}
	return nil
}

func (m *Manager) command(ctx context.Context, id, command string) error {
	r, ok := m.sb.(commandRunner)
	if !ok {
		return errors.New("this sandbox service runs no commands")
	}
	return r.RunCommand(ctx, id, command)
}

// runEnvFile is the env file of a run in its sandbox.
func runEnvFile(runID string) string { return memDir + "/gc-" + runID + ".env" }

// memPath is the path of the login file in the memory of a sandbox.
func (s loginSpec) memPath() string {
	if s.Program == wire.ProgramAgy {
		return agyMem + "/" + path.Base(s.Rel)
	}
	return memDir + "/gc-" + s.Program + ".json"
}

// loginLink makes the login in the memory the login of the program. It is shell
// text that runs before the program. A real login file in the home is from a run
// of an older version that is still active: it stays, and SyncHomeLogins keeps it
// new. tidyHome removes it.
func loginLink(prog string) string {
	s, ok := loginFor(prog)
	switch {
	case !ok:
		return ""
	case prog == wire.ProgramAgy:
		return agyStart + " && "
	}
	return `f="$HOME/` + s.Rel + `"; { [ -f "$f" ] && [ ! -L "$f" ]; } || { mkdir -p "${f%/*}" && ln -sfn ` + s.memPath() + ` "$f"; } && `
}

// agyStart puts the folder of Antigravity into the memory. Two sandboxes can have
// the same home, so it holds a lock. It moves the folder on the disk aside, one
// time, and makes a link in the memory for each file in it. A name in the first
// "for" can be new: the program then writes the file through the link.
const agyStart = `mkdir -p "$HOME/.gemini" && ( flock 9; g="$HOME/.gemini"; d="$g/antigravity-cli"; k="$d.disk"; m=` + agyMem + `
mkdir -p "$m" && chmod 700 "$m" || exit 1
if [ ! -L "$d" ] && [ -f "$d/antigravity-oauth-token" ]; then exit 0; fi
if [ ! -L "$d" ] && [ -d "$d" ]; then
if [ -d "$k" ]; then cp -a "$d/." "$k/" && rm -rf "$d"; else mv -T "$d" "$k"; fi || exit 1
fi
mkdir -p "$k/brain" "$k/conversations" "$k/cache" "$k/log" "$k/crashes" "$k/implicit" "$k/builtin" "$k/media_cas" || exit 1
rm -f "$k"/antigravity-oauth-token* "$k/` + loginMarker + `"
[ -e "$k/settings.json" ] || printf '{"telemetryEnabled": false}\n' > "$k/settings.json"
for n in conversation_summaries.db history.jsonl installation_id; do [ -e "$m/$n" ] || [ -L "$m/$n" ] || ln -s "$k/$n" "$m/$n"; done
for f in "$k"/* "$k"/.[!.]*; do n="${f##*/}"; [ ! -e "$f" ] || [ -e "$m/$n" ] || [ -L "$m/$n" ] || ln -s "$f" "$m/$n"; done
ln -sfn "$m" "$d" ) 9>"$HOME/.gemini/.gc-lock"`

// agyEnd takes the folder of Antigravity out of the memory. A program that stayed
// open would write its login again, so it ends first. A file that the program made
// in the memory goes to the disk, except a file with a token.
const agyEnd = `pkill -KILL -x agy; m=` + agyMem + `; k="$HOME/` + agyDiskRel + `"; [ -d "$k" ] || k="$HOME/` + agyDirRel + `"
if [ -d "$m" ] && [ -d "$k" ] && [ ! -L "$k" ]; then for f in "$m"/* "$m"/.[!.]*; do
if [ -L "$f" ] || [ ! -e "$f" ]; then continue; fi
case "${f##*/}" in antigravity-oauth-token*|*.tmp*|` + loginMarker + `) continue;; esac
if [ -d "$f" ]; then cp -a "$f" "$k/"; elif ! grep -qsE '(access|refresh)_?[tT]oken"' "$f"; then mv -f "$f" "$k/"; fi
done; fi; rm -rf "$m"`

// putLogin puts data into the memory of a sandbox as the login of s. The caller
// holds the login lock of the key. alone says that no other run in the sandbox
// has this program; else a program can read the file now, so the new file takes
// its place in one step. The same login goes there one time: Antigravity can have
// a newer one from its own renewal.
func (m *Manager) putLogin(ctx context.Context, sb *sandbox, s loginSpec, data []byte, alone bool) error {
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])
	if sb.logins[s.Program] == want {
		return nil
	}
	file := s.memPath()
	if alone {
		if err := m.upload(ctx, sb.id, file, data); err != nil {
			return fmt.Errorf("upload %s: %w", path.Base(s.Rel), err)
		}
	} else {
		if err := m.upload(ctx, sb.id, file+".new", data); err != nil {
			return fmt.Errorf("upload %s: %w", path.Base(s.Rel), err)
		}
		if err := m.command(ctx, sb.id, "mv -f "+file+".new "+file); err != nil {
			return fmt.Errorf("replace %s: %w", path.Base(s.Rel), err)
		}
	}
	if sb.logins == nil {
		sb.logins = map[string]string{}
	}
	sb.logins[s.Program] = want
	return nil
}

// SyncRunLogins gives the current access login of each managed program to the
// sandboxes that run it. A key whose login lock is in use is skipped: its run
// start reads the current login itself, and the next pass repairs a gap.
func (m *Manager) SyncRunLogins(ctx context.Context) error {
	if m.Logins == nil {
		return nil
	}
	m.mu.Lock()
	all := make(map[string]*keyState, len(m.keys))
	for id, ks := range m.keys {
		all[id] = ks
	}
	m.mu.Unlock()
	var errs []error
	for id, ks := range all {
		type target struct {
			sb   *sandbox
			spec loginSpec
		}
		var targets []target
		ks.mu.Lock()
		for _, sb := range ks.sandboxes() {
			for p, n := range sb.progs {
				if s, ok := loginFor(p); ok && n > 0 && !sb.paused && m.Logins.Manages(p) {
					targets = append(targets, target{sb, s})
				}
			}
		}
		ks.mu.Unlock()
		if len(targets) == 0 || !ks.loginMu.TryLock() {
			continue
		}
		for _, t := range targets {
			data, ok := m.Logins.Current(t.spec.Program)
			if !ok {
				continue
			}
			c, cancel := context.WithTimeout(ctx, cleanTime)
			err := m.putLogin(c, t.sb, t.spec, data, false)
			cancel()
			if err != nil {
				errs = append(errs, fmt.Errorf("key %s %s login: %w", id, t.spec.Program, err))
			}
		}
		ks.loginMu.Unlock()
	}
	return errors.Join(errs...)
}

// sandboxes gives the sandboxes of the key that exist. The caller holds ks.mu.
func (ks *keyState) sandboxes() []*sandbox {
	var out []*sandbox
	if ks.primary != nil && !ks.primary.gone {
		out = append(out, ks.primary)
	}
	return append(out, ks.extras...)
}

// cleanMemory removes the files of a run that ended (runID, prog), or of all runs
// when the sandbox has no run now. The caller holds ks.mu, so no run starts in
// between. After a fault the sandbox is dirty, and GC tries again.
func (m *Manager) cleanMemory(ks *keyState, sb *sandbox, runID, prog string) {
	var cmd string
	switch {
	case sb.active == 0:
		cmd = agyEnd + "; rm -rf " + memDir + "/gc-*"
	default:
		cmd = "rm -f " + runEnvFile(runID)
		if s, ok := loginFor(prog); ok && sb.progs[prog] == 0 {
			if prog == wire.ProgramAgy {
				cmd += "; " + agyEnd
			} else {
				cmd += " " + s.memPath() + " " + s.memPath() + ".new"
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), cleanTime)
	defer cancel()
	ks.loginMu.Lock()
	defer ks.loginMu.Unlock()
	if err := m.command(ctx, sb.id, cmd); err != nil {
		sb.dirty = true
		log.Printf("sandbox %s: its memory can have a login or a token still; the broker tries again: %v", sb.id, err)
		return
	}
	if sb.active == 0 {
		sb.logins, sb.dirty = nil, false
	} else if sb.progs[prog] == 0 {
		delete(sb.logins, prog)
	}
}

// tidyHome removes what an older version left in a key home (the login files and
// their markers), and gives the folder of Antigravity its normal name again. The
// key has no active run, and the caller holds ks.mu. It works through os.OpenRoot,
// so a link that the sandbox made cannot send it to a different folder.
func (m *Manager) tidyHome(keyID string) error {
	if !keyIDRe.MatchString(keyID) {
		return fmt.Errorf("invalid key ID %q", keyID)
	}
	home := filepath.Join(m.cfg.HomeRoot, keyID)
	if st, err := os.Lstat(home); err == nil && !st.IsDir() {
		return fmt.Errorf("%s is not a real directory", home)
	}
	root, err := os.OpenRoot(home)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	var errs []error
	if to, err := root.Readlink(agyDirRel); err == nil && path.Base(to) == path.Base(agyMem) {
		err = root.Remove(agyDirRel)
		if err == nil {
			err = root.Rename(agyDiskRel, agyDirRel)
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	for _, s := range loginSpecs {
		for _, rel := range []string{s.Rel, s.Rel + ".gc-tmp", s.markerRel(), s.markerRel() + ".gc-tmp"} {
			st, err := root.Lstat(rel)
			if err != nil || !st.Mode().IsRegular() {
				continue
			}
			if err := root.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// TidyHomes does tidyHome for each key home with no active run. Call it at the
// start, after RestoreRuns. An older version kept the logins in the homes.
func (m *Manager) TidyHomes() error {
	entries, err := os.ReadDir(m.cfg.HomeRoot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read key homes: %w", err)
	}
	var errs []error
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || !keyIDRe.MatchString(id) {
			continue
		}
		m.mu.Lock()
		ks := m.keys[id]
		m.mu.Unlock()
		if ks != nil {
			ks.mu.Lock()
		}
		if ks == nil || ks.active == 0 {
			if err := m.tidyHome(id); err != nil {
				errs = append(errs, fmt.Errorf("key %s: %w", id, err))
			}
		}
		if ks != nil {
			ks.mu.Unlock()
		}
	}
	return errors.Join(errs...)
}

// cleanDirty tries again to clean the idle sandboxes of a key (under ks.mu).
func (m *Manager) cleanDirty(ks *keyState) {
	ks.mu.Lock()
	defer ks.mu.Unlock()
	for _, sb := range ks.sandboxes() {
		if sb.dirty && sb.active == 0 && !sb.paused {
			m.cleanMemory(ks, sb, "", "")
		}
	}
}

// loginBoxCommand is the command of a program in the sandbox of a sign-in or a
// renewal. Its home folder is in the memory, so the login never is on a disk. An
// older broker, which can come back after an update that failed, looks for the
// login in the normal home folder and finds a link there.
func loginBoxCommand(prog, command string) string {
	cmd := "export HOME=" + loginBoxHome + `; mkdir -p "$HOME"; `
	if s, ok := loginFor(prog); ok {
		dir := path.Dir(s.Rel)
		cmd += "mkdir -p " + sandboxHome + "/" + dir + ` "$HOME/` + dir + `"; ln -sfn "$HOME/` + s.Rel + `" ` + s.sandboxPath() + "; "
	}
	return cmd + command
}

// boxPath is the login file in the sandbox of a sign-in or a renewal.
func (s loginSpec) boxPath() string { return loginBoxHome + "/" + s.Rel }

// downloadLogin reads the login file in the sandbox of a sign-in or a renewal. A
// sandbox of an older version has it in its normal home folder.
func (m *Manager) downloadLogin(ctx context.Context, id string, s loginSpec) ([]byte, error) {
	b, err := m.download(ctx, id, s.boxPath())
	if err != nil {
		if old, oerr := m.download(ctx, id, s.sandboxPath()); oerr == nil {
			return old, nil
		}
	}
	return b, err
}

// isMemLink says that a link in a key home is the one of loginLink.
func isMemLink(root *os.Root, s loginSpec) bool {
	to, err := root.Readlink(s.Rel)
	return err == nil && strings.HasPrefix(to, memDir+"/gc-")
}
