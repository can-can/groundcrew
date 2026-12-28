package broker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// lsStore puts a grok login in the store of e (no secret, no network).
func lsStore(t *testing.T, e *lsEnv, state string) []byte {
	t.Helper()
	login := e.grok(2 * time.Hour)
	must(t, os.MkdirAll(e.store, 0o700))
	must(t, os.WriteFile(filepath.Join(e.store, "grok.json"), login, 0o600))
	must(t, os.WriteFile(filepath.Join(e.store, "grok.state"), []byte(`{"status":"`+state+`"}`), 0o600))
	return login
}

func sumHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestStartRunUsesAccessLogin(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	e := newLsEnv(t, "grok")
	lsStore(t, e, "ok")
	m.Logins = e.svc
	os.Remove(filepath.Join(m.cfg.SecretsDir, "claude_oauth_token"))
	run, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramGrok))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	auth := uploadsTo(fs, "/home/sandbox/.grok/auth.json")
	if len(auth) != 1 {
		t.Fatalf("auth uploads %+v", auth)
	}
	lsHas(t, []byte(auth[0].data), "refresh_token", false)
	lsHas(t, []byte(auth[0].data), lcGrokKey, true)
	mk := uploadsTo(fs, "/home/sandbox/.grok/.gc-auth.sha256")
	if len(mk) != 1 || mk[0].data != sumHex([]byte(auth[0].data))+"\n" {
		t.Fatalf("marker uploads %+v", mk)
	}
}

func TestStartRunLoginEnded(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	e := newLsEnv(t, "grok")
	lsStore(t, e, "ended")
	m.Logins = e.svc
	_, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramGrok))
	if !errors.Is(err, ErrLoginEnded) || !strings.Contains(err.Error(), "the sign-in ended") {
		t.Fatalf("err=%v", err)
	}
	if len(fs.creates) != 0 {
		t.Fatal("sandbox made for an ended login")
	}
}

func TestStartRunAgyNotManaged(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	e := newLsEnv(t, "grok")
	lsStore(t, e, "ok")
	m.Logins = e.svc
	must(t, os.WriteFile(filepath.Join(m.cfg.SecretsDir, "agy_auth.json"), []byte(testAgyAuth), 0o600))
	os.Remove(filepath.Join(m.cfg.SecretsDir, "claude_oauth_token"))
	run, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramAgy))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	auth := uploadsTo(fs, "/home/sandbox/"+agyAuthRel)
	if len(auth) != 1 || auth[0].data != testAgyAuth {
		t.Fatalf("auth uploads %+v", auth)
	}
}

// syncHome makes a key home with a grok login file and a marker.
func syncHome(t *testing.T, root, id, content, marker string) string {
	t.Helper()
	dir := filepath.Join(root, id, ".grok")
	must(t, os.MkdirAll(dir, 0o700))
	must(t, os.WriteFile(filepath.Join(dir, "auth.json"), []byte(content), 0o600))
	if marker != "" {
		must(t, os.WriteFile(filepath.Join(dir, loginMarker), []byte(marker+"\n"), 0o600))
	}
	return dir
}

const (
	kA = "aaaaaaaaaaaaaaaa"
	kB = "bbbbbbbbbbbbbbbb"
	kC = "cccccccccccccccc"
)

func syncManager(t *testing.T, state string) (*Manager, string, []byte) {
	t.Helper()
	m, home := newTestManager(t, &fakeSandboxes{})
	e := newLsEnv(t, "grok")
	lsStore(t, e, state)
	m.Logins = e.svc
	access, _ := e.svc.Current("grok")
	if state == "ok" && access == nil {
		t.Fatal("no access login")
	}
	return m, home, access
}

func TestSyncHomeLoginsWrites(t *testing.T) {
	m, home, access := syncManager(t, "ok")
	a := syncHome(t, home, kA, "old", "deadbeef")
	b := syncHome(t, home, kB, "keep", sumHex(access))
	old := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(filepath.Join(b, "auth.json"), old, old))
	must(t, os.MkdirAll(filepath.Join(home, kC), 0o700))

	wrote, err := m.SyncHomeLogins()
	if err != nil || wrote != 1 {
		t.Fatalf("wrote=%d err=%v", wrote, err)
	}
	got, _ := os.ReadFile(filepath.Join(a, "auth.json"))
	if string(got) != string(access) {
		t.Fatalf("A has %q", got)
	}
	st, _ := os.Stat(filepath.Join(a, "auth.json"))
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	mk, _ := os.ReadFile(filepath.Join(a, loginMarker))
	if string(mk) != sumHex(access)+"\n" {
		t.Fatalf("marker %q", mk)
	}
	if _, err := os.Stat(filepath.Join(a, "auth.json.gc-tmp")); err == nil {
		t.Fatal("tmp file left")
	}
	bs, _ := os.Stat(filepath.Join(b, "auth.json"))
	if bs.ModTime().Sub(old).Abs() > time.Second {
		t.Fatalf("B changed: %v", bs.ModTime())
	}
	if c, _ := os.ReadFile(filepath.Join(b, "auth.json")); string(c) != "keep" {
		t.Fatalf("B content %q", c)
	}
	if _, err := os.Stat(filepath.Join(home, kC, ".grok")); err == nil {
		t.Fatal("C got a .grok dir")
	}
}

func TestSyncHomeLoginRefusesSymlink(t *testing.T) {
	m, home, _ := syncManager(t, "ok")
	outside := t.TempDir()
	target := filepath.Join(outside, "target.json")
	must(t, os.WriteFile(target, []byte("outside"), 0o600))

	// (a) the login file is a link to a file outside.
	dirA := filepath.Join(home, kA, ".grok")
	must(t, os.MkdirAll(dirA, 0o700))
	must(t, os.Symlink(target, filepath.Join(dirA, "auth.json")))
	// (b) the .grok dir is a link to a dir outside.
	outDir := filepath.Join(outside, "grokdir")
	must(t, os.MkdirAll(outDir, 0o700))
	must(t, os.WriteFile(filepath.Join(outDir, "auth.json"), []byte("outside-dir"), 0o600))
	must(t, os.MkdirAll(filepath.Join(home, kB), 0o700))
	must(t, os.Symlink(outDir, filepath.Join(home, kB, ".grok")))

	wrote, err := m.SyncHomeLogins()
	if err != nil || wrote != 0 {
		t.Fatalf("wrote=%d err=%v", wrote, err)
	}
	if b, _ := os.ReadFile(target); string(b) != "outside" {
		t.Fatalf("target changed: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(outDir, "auth.json")); string(b) != "outside-dir" {
		t.Fatalf("outside dir file changed: %q", b)
	}
	if _, err := os.Lstat(filepath.Join(outDir, loginMarker)); err == nil {
		t.Fatal("marker written outside")
	}
}

func TestSyncHomeLoginsSkipsOtherDirs(t *testing.T) {
	m, home, _ := syncManager(t, "ok")
	for _, name := range []string{".tart", "notakey"} {
		syncHome(t, home, name, "old", "")
	}
	wrote, err := m.SyncHomeLogins()
	if err != nil || wrote != 0 {
		t.Fatalf("wrote=%d err=%v", wrote, err)
	}
	for _, name := range []string{".tart", "notakey"} {
		if b, _ := os.ReadFile(filepath.Join(home, name, ".grok", "auth.json")); string(b) != "old" {
			t.Fatalf("%s changed: %q", name, b)
		}
	}
}

func TestSyncHomeLoginsEnded(t *testing.T) {
	m, home, _ := syncManager(t, "ended")
	a := syncHome(t, home, kA, "old", "deadbeef")
	wrote, err := m.SyncHomeLogins()
	if err != nil || wrote != 0 {
		t.Fatalf("wrote=%d err=%v", wrote, err)
	}
	if b, _ := os.ReadFile(filepath.Join(a, "auth.json")); string(b) != "old" {
		t.Fatalf("changed: %q", b)
	}
}

// homeSandboxes is fakeSandboxes that also writes each upload under
// /home/sandbox into the key home on the host, as execd does. before runs
// before the write and after runs after it.
type homeSandboxes struct {
	*fakeSandboxes
	home          string
	before, after func(path string)
}

func (h *homeSandboxes) UploadFile(ctx context.Context, id, p string, mode os.FileMode, data []byte) error {
	if h.before != nil {
		h.before(p)
	}
	if rel, ok := strings.CutPrefix(p, sandboxHome+"/"); ok {
		dst := filepath.Join(h.home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, mode); err != nil {
			return err
		}
	}
	err := h.fakeSandboxes.UploadFile(ctx, id, p, mode, data)
	if h.after != nil {
		h.after(p)
	}
	return err
}

// raceManager is a Manager with a grok login in the store and a homeSandboxes.
func raceManager(t *testing.T) (*Manager, *homeSandboxes, *lsEnv, string) {
	t.Helper()
	m, home := newTestManager(t, &fakeSandboxes{})
	e := newLsEnv(t, "grok")
	lsStore(t, e, "ok")
	m.Logins = e.svc
	os.Remove(filepath.Join(m.cfg.SecretsDir, "claude_oauth_token"))
	keyHome := filepath.Join(home, newCLIReq(wire.ProgramGrok).Key.ID())
	hs := &homeSandboxes{fakeSandboxes: &fakeSandboxes{}, home: keyHome}
	m.sb = hs
	return m, hs, e, keyHome
}

// putStore puts a new grok login (not due) into the store, as a refresh does.
func putStore(t *testing.T, e *lsEnv, exp time.Duration) []byte {
	t.Helper()
	must(t, os.WriteFile(filepath.Join(e.store, "grok.json"), e.grok(exp), 0o600))
	access, ok := e.svc.Current("grok")
	if !ok {
		t.Fatal("no current login")
	}
	return access
}

// homeAgrees checks that the key home has want and the marker of want.
func homeAgrees(t *testing.T, keyHome string, want []byte) {
	t.Helper()
	got, _ := os.ReadFile(filepath.Join(keyHome, ".grok", "auth.json"))
	mk, _ := os.ReadFile(filepath.Join(keyHome, ".grok", loginMarker))
	if string(got) != string(want) {
		t.Fatalf("home login is not the current login")
	}
	if string(mk) != sumHex(want)+"\n" {
		t.Fatalf("home marker is not the marker of the current login")
	}
}

// A refresh that occurs after the run start got its login, but before the
// install, must not put the old login into the key home.
func TestStartRunInstallsFreshLogin(t *testing.T) {
	m, hs, e, keyHome := raceManager(t)
	var once sync.Once
	var fresh []byte
	hs.before = func(p string) {
		if strings.HasPrefix(p, envDir+"/") {
			once.Do(func() { fresh = putStore(t, e, 3*time.Hour) })
		}
	}
	run, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramGrok))
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	homeAgrees(t, keyHome, fresh)
}

// A sandbox can plant a link at the temp file names in its home. The broker
// must not write through it, and must still write the login and the marker.
func TestSyncHomeLoginPlantedTempLink(t *testing.T) {
	m, home, access := syncManager(t, "ok")
	outside := t.TempDir()
	target := filepath.Join(outside, "target.json")
	mtarget := filepath.Join(outside, "marker")
	must(t, os.WriteFile(target, []byte("outside"), 0o600))
	must(t, os.WriteFile(mtarget, []byte("outside-marker"), 0o600))
	a := syncHome(t, home, kA, "old", "deadbeef")
	must(t, os.Symlink(target, filepath.Join(a, "auth.json.gc-tmp")))
	must(t, os.Symlink(mtarget, filepath.Join(a, loginMarker+".gc-tmp")))

	wrote, err := m.SyncHomeLogins()
	if err != nil || wrote != 1 {
		t.Fatalf("wrote=%d err=%v", wrote, err)
	}
	if b, _ := os.ReadFile(target); string(b) != "outside" {
		t.Fatal("login written through the planted link")
	}
	if b, _ := os.ReadFile(mtarget); string(b) != "outside-marker" {
		t.Fatal("marker written through the planted link")
	}
	st, err := os.Lstat(filepath.Join(a, "auth.json"))
	if err != nil || !st.Mode().IsRegular() {
		t.Fatalf("auth.json is not a regular file: %v", err)
	}
	homeAgrees(t, filepath.Join(home, kA), access)
	for _, tmp := range []string{"auth.json.gc-tmp", loginMarker + ".gc-tmp"} {
		if _, err := os.Lstat(filepath.Join(a, tmp)); err == nil {
			t.Fatalf("%s left", tmp)
		}
	}
}

// N-1: a run start that is stuck inside its install (execd does not answer)
// must not block the sync loop. The pass skips the busy key, writes the
// other keys, and returns at once. The next pass repairs the busy key.
func TestSyncSkipsKeyInRunInstall(t *testing.T) {
	m, hs, e, keyHome := raceManager(t)
	blocked, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	hs.after = func(p string) {
		if p == sandboxHome+"/.grok/auth.json" && first.CompareAndSwap(false, true) {
			close(blocked)
			<-release
		}
	}
	other := syncHome(t, filepath.Dir(keyHome), kB, "old", "deadbeef")
	runc := make(chan error, 1)
	go func() {
		run, err := m.StartRun(context.Background(), newCLIReq(wire.ProgramGrok))
		if err == nil {
			defer m.EndRun(run.ID)
		}
		runc <- err
	}()
	<-blocked
	current, _ := e.svc.Current("grok")
	syncc := make(chan error, 1)
	go func() { _, err := m.SyncHomeLogins(); syncc <- err }()
	select {
	case err := <-syncc:
		if err != nil {
			close(release)
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		<-syncc
		t.Fatal("sync waited for the stuck run start")
	}
	homeAgrees(t, filepath.Dir(other), current)
	if _, err := os.Lstat(filepath.Join(keyHome, ".grok", loginMarker)); err == nil {
		close(release)
		t.Fatal("sync wrote the key that a run start holds")
	}
	close(release)
	if err := <-runc; err != nil {
		t.Fatal(err)
	}
	newest := putStore(t, e, 4*time.Hour)
	if _, err := m.SyncHomeLogins(); err != nil {
		t.Fatal(err)
	}
	homeAgrees(t, keyHome, newest)
}

const testAgyAuth = `{"agy":"tok"}`
