package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// agyAuthRel is the agy token file under $HOME (file token storage).
const agyAuthRel = ".gemini/antigravity-cli/antigravity-oauth-token"

// loginMarker is the name of the SHA-256 marker that an older version wrote next
// to the login file in a key home.
const loginMarker = ".gc-auth.sha256"

// loginSpec says where the login of a program comes from and where it goes.
type loginSpec struct {
	Program string // wire program
	Secret  string // file in SecretsDir
	Rel     string // path under $HOME, e.g. ".grok/auth.json"
	Section string // name of the sign-in steps, for the page
}

var loginSpecs = map[string]loginSpec{
	wire.ProgramCodex: {wire.ProgramCodex, codexAuthSecret, ".codex/auth.json", "Codex"},
	wire.ProgramGrok:  {wire.ProgramGrok, "grok_auth.json", ".grok/auth.json", "Antigravity and Grok"},
	wire.ProgramAgy:   {wire.ProgramAgy, "agy_auth.json", agyAuthRel, "Antigravity and Grok"},
}

// loginFor gives the login spec of prog. Claude has none (its token is in
// the env file).
func loginFor(prog string) (loginSpec, bool) {
	s, ok := loginSpecs[prog]
	return s, ok
}

// sandboxPath is where the program looks for its login file in the sandbox.
func (s loginSpec) sandboxPath() string { return sandboxHome + "/" + s.Rel }

// markerRel is the path of the marker under $HOME.
func (s loginSpec) markerRel() string { return path.Join(path.Dir(s.Rel), loginMarker) }

// readLogin reads the login of s from the secret store.
func (m *Manager) readLogin(s loginSpec) ([]byte, error) {
	b, err := m.Store.Read(signInSecret(s.Program))
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		return nil, &NoSignInError{Program: s.Program}
	}
	return b, nil
}

// loginData gives the bytes that go into a key home or VM for s. A program
// that the LoginService manages gets its access login (no refresh token).
// Any other program gets its secret file.
func (m *Manager) loginData(ctx context.Context, s loginSpec) ([]byte, error) {
	if m.Logins != nil && m.Logins.Manages(s.Program) {
		return m.Logins.Access(ctx, s.Program)
	}
	return m.readLogin(s)
}

// freshLogin gives the login data to write now. The caller holds the login
// lock of the key (or of the VM). A managed program gets the current access
// login of the store, because a refresh can occur after the caller got data.
// Then an old login cannot land after a newer one. Any other program, or a
// store with no usable login, gets data.
func (m *Manager) freshLogin(s loginSpec, data []byte) []byte {
	if m.Logins != nil && m.Logins.Manages(s.Program) {
		if cur, ok := m.Logins.Current(s.Program); ok {
			return cur
		}
	}
	return data
}

// SyncHomeLogins is for the runs of an older version that are still active after
// an update: their login is a file in the key home (memlogin.go has the new
// place). It writes the current access login of each managed program into
// each key home that has the login file and an old marker. It never reads a
// login file in a key home. It writes through os.OpenRoot, so a symlink that
// the sandbox plants in its home cannot redirect the write. Errors of one
// home do not stop the others; the result joins them. It holds the login lock
// of each key while it writes that home, and reads the current login inside
// the lock, so a run start of the same key cannot mix its pair of writes
// with this one. When a run start holds the lock, the key is skipped in this
// pass (the sync loop never waits for a run start).
func (m *Manager) SyncHomeLogins() (wrote int, err error) {
	if m.Logins == nil {
		return 0, nil
	}
	var specs []loginSpec
	progs := make([]string, 0, len(m.Logins.Managed))
	for p := range m.Logins.Managed {
		progs = append(progs, p)
	}
	sort.Strings(progs)
	for _, p := range progs {
		spec, ok := loginFor(p)
		if !ok {
			continue
		}
		if _, ok := m.Logins.Current(p); !ok {
			continue
		}
		specs = append(specs, spec)
	}
	if len(specs) == 0 {
		return 0, nil
	}
	entries, rerr := os.ReadDir(m.cfg.HomeRoot)
	if rerr != nil {
		return 0, fmt.Errorf("read key homes: %w", rerr)
	}
	var errs []error
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || !keyIDRe.MatchString(id) {
			continue
		}
		// A run start of this key holds the lock during network calls with no
		// own time limit. Do not wait for it: skip the key in this pass. The
		// run start writes a login that it read inside the lock, and the next
		// pass repairs any gap.
		ks := m.keyState(id)
		if !ks.loginMu.TryLock() {
			continue
		}
		root, oerr := os.OpenRoot(filepath.Join(m.cfg.HomeRoot, id))
		if oerr != nil {
			ks.loginMu.Unlock()
			errs = append(errs, fmt.Errorf("key %s: %w", id, oerr))
			continue
		}
		for _, spec := range specs {
			data, ok := m.Logins.Current(spec.Program)
			if !ok {
				continue
			}
			sum := sha256.Sum256(data)
			did, serr := m.syncHomeLogin(root, id, spec, data, hex.EncodeToString(sum[:]))
			if did {
				wrote++
			}
			if serr != nil {
				errs = append(errs, fmt.Errorf("key %s %s login: %w", id, spec.Program, serr))
			}
		}
		ks.loginMu.Unlock()
		root.Close()
	}
	return wrote, errors.Join(errs...)
}

// syncHomeLogin does SyncHomeLogins for one program in one key home.
func (m *Manager) syncHomeLogin(root *os.Root, keyID string, s loginSpec, data []byte, want string) (bool, error) {
	skip := func() (bool, error) {
		m.Logins.LogOnce("home-"+keyID+"/"+s.Program, "key home login skipped: a link or a file of the wrong type is on the path")
		return false, nil
	}
	p := ""
	for _, part := range strings.Split(path.Dir(s.Rel), "/") {
		p = path.Join(p, part)
		st, err := root.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !st.IsDir() {
			return skip()
		}
	}
	st, err := root.Lstat(s.Rel)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if isMemLink(root, s) {
		return false, nil
	}
	if !st.Mode().IsRegular() {
		return skip()
	}
	if have := readHomeMarker(root, s.markerRel()); have == want {
		return false, nil
	}
	tmp := s.Rel + ".gc-tmp"
	_ = root.Remove(tmp) // a planted file or link at tmp must not be reused
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return false, err
	}
	if m.cfg.SandboxUID != 0 {
		_ = f.Chown(m.cfg.SandboxUID, m.cfg.SandboxGID)
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = root.Remove(tmp)
		return false, werr
	}
	if err := root.Rename(tmp, s.Rel); err != nil {
		_ = root.Remove(tmp)
		return false, err
	}
	mtmp := s.markerRel() + ".gc-tmp"
	_ = root.Remove(mtmp)
	mf, err := root.OpenFile(mtmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return true, err
	}
	if m.cfg.SandboxUID != 0 {
		_ = mf.Chown(m.cfg.SandboxUID, m.cfg.SandboxGID)
	}
	_, werr = mf.Write([]byte(want + "\n"))
	if cerr := mf.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = root.Rename(mtmp, s.markerRel())
	}
	if werr != nil {
		_ = root.Remove(mtmp)
		return true, werr
	}
	m.Logins.ClearLog("home-" + keyID + "/" + s.Program)
	return true, nil
}

// readHomeMarker reads the marker file in the home. It gives "" when the
// marker is missing or is not a regular file.
func readHomeMarker(root *os.Root, rel string) string {
	st, err := root.Lstat(rel)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 256))
	return strings.TrimSpace(string(b))
}
