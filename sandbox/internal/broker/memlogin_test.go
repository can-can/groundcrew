package broker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// memBoxes plays sandboxes with files: /home/sandbox is the key home of testKey on
// the disk of the test, and each sandbox has its own memory. The commands of the
// broker run in a real shell.
type memBoxes struct {
	*fakeSandboxes
	t         *testing.T
	home, mem string
	mu        sync.Mutex
	broken    bool // the commands do not run
	commands  int
	started   map[string]bool // the runs whose command took its env file
}

func newMemBoxes(t *testing.T) (*Manager, *memBoxes) {
	t.Helper()
	fs := &fakeSandboxes{}
	m, root := newTestManager(t, fs)
	b := &memBoxes{fakeSandboxes: fs, t: t, home: filepath.Join(root, testKey.ID()), mem: t.TempDir()}
	m.sb = b
	for name, data := range map[string]string{"grok_auth.json": testGrokAuth, "agy_auth.json": testAgyAuth, "codex_auth.json": testCodexAuth} {
		must(t, os.WriteFile(filepath.Join(m.cfg.SecretsDir, name), []byte(data), 0o600))
	}
	return m, b
}

// here gives text with the paths of this computer for the sandbox id.
func (b *memBoxes) here(id, text string) string {
	mem := filepath.Join(b.mem, id)
	must(b.t, os.MkdirAll(mem, 0o755))
	return strings.ReplaceAll(strings.ReplaceAll(text, memDir, mem), sandboxHome, b.home)
}

func (b *memBoxes) UploadFile(ctx context.Context, id, p string, mode os.FileMode, data []byte) error {
	dst := b.here(id, p)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, mode); err != nil {
		return err
	}
	return b.fakeSandboxes.UploadFile(ctx, id, p, mode, data)
}

func (b *memBoxes) RunCommand(ctx context.Context, id, command string) error {
	b.mu.Lock()
	b.commands++
	broken := b.broken
	b.mu.Unlock()
	if broken {
		return errors.New("execd does not answer")
	}
	_, err := b.shell(ctx, id, command)
	return err
}

func (b *memBoxes) shell(ctx context.Context, id, command string) (string, error) {
	c := exec.CommandContext(ctx, "bash", "-c", b.here(id, command))
	c.Env = append(os.Environ(), "HOME="+b.home, "CODEX_HOME=")
	out, err := c.CombinedOutput()
	return string(out), err
}

// program runs the command of a run up to its program, and then body in its place.
func (b *memBoxes) program(r Run, body string) string {
	b.t.Helper()
	head, _, ok := strings.Cut(strings.Replace(r.Command, "cd '/work/ws/a/b/workdir'", "cd /", 1), "exec "+r.Program)
	if !ok {
		b.t.Fatalf("command %q", r.Command)
	}
	if b.started == nil {
		b.started = map[string]bool{}
	}
	if b.started[r.ID] { // a later step of the same program: the file is gone
		_, head, _ = strings.Cut(head, "set +a; ")
	}
	b.started[r.ID] = true
	out, err := b.shell(context.Background(), r.SandboxID, head+"{ "+body+"; }")
	if err != nil {
		b.t.Fatalf("%v: %s", err, out)
	}
	return out
}

// onDisk gives the regular files under the key home that have text.
func (b *memBoxes) onDisk(text string) []string { return filesWith(b.t, b.home, text) }

func filesWith(t *testing.T, dir, text string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if data, err := os.ReadFile(p); err == nil && strings.Contains(string(data), text) {
			out = append(out, strings.TrimPrefix(p, dir+"/"))
		}
		return nil
	})
	return out
}

func (b *memBoxes) memory(id string) []string {
	es, _ := os.ReadDir(filepath.Join(b.mem, id))
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func (b *memBoxes) run(m *Manager, prog string) Run {
	b.t.Helper()
	r, err := m.StartRun(context.Background(), newCLIReq(prog))
	must(b.t, err)
	return r
}

const agyRenewed = `{"token":{"access_token":"RENEWED-ACCESS","refresh_token":"RENEWED-REFRESH"}}`

// agyTurn is a turn of Antigravity that renews its login in the middle, in the
// way of version 1.6.1: a new file, and then a rename.
const agyTurn = `cd "$HOME/.gemini/antigravity-cli" && cat antigravity-oauth-token && printf '` + agyRenewed + `' > tok.tmp && mv tok.tmp antigravity-oauth-token &&
echo "turn" >> conversations/c1.pb && echo db >> conversation_summaries.db && printf '{"mine":1}' > s.tmp && mv s.tmp settings.json && mkdir -p newdir && echo keep > newdir/f && echo note > new.txt`

// Scenario "a run ends": the login of an Antigravity run that was renewed in the
// middle is not in the memory after the run, it was never in the key home, and the
// next run has the conversation.
func TestAgyLoginOnlyInMemory(t *testing.T) {
	m, b := newMemBoxes(t)
	r := b.run(m, wire.ProgramAgy)
	if out := b.program(r, agyTurn); out != testAgyAuth {
		t.Fatalf("the program read the login %q", out)
	}
	if f := b.onDisk("RENEWED"); f != nil {
		t.Fatalf("the renewed login is on the disk in the run: %q", f)
	}
	if f := filesWith(t, filepath.Join(b.mem, r.SandboxID), "RENEWED-REFRESH"); len(f) != 1 {
		t.Fatalf("the renewed login is not in the memory: %q", f)
	}
	m.EndRun(r.ID)
	if f := append(b.onDisk("RENEWED"), b.onDisk(testAgyAuth)...); f != nil {
		t.Fatalf("a login is on the disk after the run: %q", f)
	}
	if f := b.memory(r.SandboxID); len(f) != 0 {
		t.Fatalf("the memory has files after the run: %q", f)
	}
	dir := filepath.Join(b.home, agyDirRel)
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() {
		t.Fatalf("the folder has not its normal name again: %v %v", st, err)
	}
	for name, want := range map[string]string{"conversations/c1.pb": "turn\n", "conversation_summaries.db": "db\n", "settings.json": `{"mine":1}`, "newdir/f": "keep\n", "new.txt": "note\n"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Errorf("%s has %q, %v", name, got, err)
		}
	}
	r = b.run(m, wire.ProgramAgy)
	if out := b.program(r, agyTurn+` && cat conversations/c1.pb`); out != testAgyAuth+"turn\nturn\n" {
		t.Fatalf("the next run read %q", out)
	}
	m.EndRun(r.ID)
}

// Two sandboxes of one key have the same home, and each its own login. The folder
// keeps the link until the last run of the key ends.
func TestAgyTwoSandboxesOneHome(t *testing.T) {
	m, b := newMemBoxes(t)
	r1 := b.run(m, wire.ProgramAgy)
	b.program(r1, agyTurn)
	other := newCLIReq(wire.ProgramAgy)
	other.Paths = append(other.Paths, "/work/ws/a/c/more")
	r2, err := m.StartRun(context.Background(), other)
	must(t, err)
	if r1.SandboxID == r2.SandboxID {
		t.Fatal("want a second sandbox")
	}
	if out := b.program(r2, `cat "$HOME/.gemini/antigravity-cli/antigravity-oauth-token" "$HOME/.gemini/antigravity-cli/conversations/c1.pb"`); out != testAgyAuth+"turn\n" {
		t.Fatalf("the second sandbox read %q", out)
	}
	m.EndRun(r2.ID)
	if out := b.program(r1, `cat "$HOME/.gemini/antigravity-cli/antigravity-oauth-token"`); out != agyRenewed {
		t.Fatalf("the first run lost its login: %q", out)
	}
	m.EndRun(r1.ID)
	if st, err := os.Lstat(filepath.Join(b.home, agyDirRel)); err != nil || !st.IsDir() {
		t.Fatalf("folder %v %v", st, err)
	}
}

func TestLinkedLoginOnlyInMemory(t *testing.T) {
	for prog, want := range map[string]string{wire.ProgramCodex: testCodexAuth, wire.ProgramGrok: testGrokAuth} {
		m, b := newMemBoxes(t)
		file := loginSpecs[prog].Rel
		r1, r2 := b.run(m, prog), b.run(m, prog)
		for _, r := range []Run{r1, r2} {
			if out := b.program(r, `cat "$HOME/`+file+`"`); out != want {
				t.Fatalf("%s read %q", prog, out)
			}
		}
		if n := len(uploadsTo(b.fakeSandboxes, loginSpecs[prog].memPath())); n != 1 {
			t.Fatalf("%s: %d uploads of the same login", prog, n)
		}
		m.EndRun(r1.ID)
		if out := b.program(r2, `cat "$HOME/`+file+`"`); out != want {
			t.Fatalf("%s: the end of one run took the login of the other: %q", prog, out)
		}
		m.EndRun(r2.ID)
		if f := b.onDisk(want); f != nil {
			t.Fatalf("%s: the login is on the disk: %q", prog, f)
		}
		if f := b.memory(r1.SandboxID); len(f) != 0 {
			t.Fatalf("%s: the memory has %q", prog, f)
		}
	}
}

// A run that never started has its tokens only in the memory, and they go too.
func TestEnvFileOnlyInMemory(t *testing.T) {
	m, b := newMemBoxes(t)
	m.cfg.TakeTimeout = 50 * time.Millisecond
	r := b.run(m, wire.ProgramClaude)
	if f := b.onDisk("cc-tok"); f != nil {
		t.Fatalf("the token is on the disk: %q", f)
	}
	for end := time.Now().Add(5 * time.Second); len(b.memory(r.SandboxID)) != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the memory has %q after the time limit", b.memory(r.SandboxID))
		}
	}
}

// Scenario "the broker stops in the middle of a run": a new broker does not know
// what the memory has. It cleans the sandbox before it pauses it.
func TestMemoryCleanedByTheNextBroker(t *testing.T) {
	m, b := newMemBoxes(t)
	r := b.run(m, wire.ProgramAgy)
	b.program(r, agyTurn)
	b.list = []SandboxInfo{{ID: r.SandboxID, State: "Running", Metadata: b.creates[0].Metadata}}

	m.cfg.WorkRoot = t.TempDir()
	next := NewManager(b, m.cfg)
	must(t, next.Rebuild(context.Background()))
	g := NewGC(next, NewPlatforms(), time.Nanosecond)
	if err := g.Tick(context.Background(), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if f := b.memory(r.SandboxID); len(f) != 0 {
		t.Fatalf("the memory has %q", f)
	}
	if len(b.pauses) != 1 {
		t.Fatalf("pauses %q", b.pauses)
	}
	must(t, next.TidyHomes())
	if got, err := os.ReadFile(filepath.Join(b.home, agyDirRel, "conversations/c1.pb")); err != nil || string(got) != "turn\n" {
		t.Fatalf("the conversation is lost: %q %v", got, err)
	}
	if f := b.onDisk("RENEWED"); f != nil {
		t.Fatalf("a login is on the disk: %q", f)
	}
}

// A sandbox whose memory cannot be cleaned is deleted, not paused.
func TestDirtySandboxIsNotPaused(t *testing.T) {
	m, b := newMemBoxes(t)
	r := b.run(m, wire.ProgramGrok)
	b.broken = true
	m.EndRun(r.ID)
	m.cfg.WorkRoot = t.TempDir()
	g := NewGC(m, NewPlatforms(), time.Nanosecond)
	must(t, g.Tick(context.Background(), time.Now().Add(time.Second)))
	if len(b.pauses) != 0 || len(b.deletes) != 1 {
		t.Fatalf("pauses %q, deletes %q", b.pauses, b.deletes)
	}
	b.broken, m.cfg.WorkRoot = false, "/work"
	r = b.run(m, wire.ProgramGrok) // a new sandbox with the same mounts
	if len(b.creates) != 2 {
		t.Fatalf("%d creates", len(b.creates))
	}
	m.EndRun(r.ID)
}

// An older version kept the logins in the key homes. The update removes them, and
// keeps the rest. The runs that are active keep theirs.
func TestTidyHomes(t *testing.T) {
	m, b := newMemBoxes(t)
	old := func(id string) string {
		home := filepath.Join(m.cfg.HomeRoot, id)
		for _, s := range loginSpecs {
			dir := filepath.Dir(filepath.Join(home, s.Rel))
			must(t, os.MkdirAll(dir, 0o700))
			must(t, os.WriteFile(filepath.Join(home, s.Rel), []byte("OLD-LOGIN"), 0o600))
			must(t, os.WriteFile(filepath.Join(home, s.markerRel()), []byte("x"), 0o600))
			must(t, os.WriteFile(filepath.Join(dir, "other"), []byte("keep"), 0o600))
		}
		return home
	}
	a, active := old(kA), old(kB)
	m.keyState(kB).active = 1
	outside := filepath.Join(t.TempDir(), "auth.json")
	must(t, os.WriteFile(outside, []byte("outside"), 0o600))
	must(t, os.MkdirAll(filepath.Join(m.cfg.HomeRoot, kC), 0o700))
	must(t, os.Symlink(filepath.Dir(outside), filepath.Join(m.cfg.HomeRoot, kC, ".codex")))
	must(t, m.TidyHomes())
	if f := filesWith(t, a, "OLD-LOGIN"); f != nil {
		t.Fatalf("the old logins stay: %q", f)
	}
	if n := len(filesWith(t, a, "keep")); n != 3 {
		t.Fatalf("%d of 3 other files stay", n)
	}
	if n := len(filesWith(t, active, "OLD-LOGIN")); n != 3 {
		t.Fatalf("an active run of the old version lost its login: %d of 3", n)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("the broker followed a link of the sandbox")
	}
	_ = b
}

// A run of the older version is active, with its login in the home. A new run of
// the key uses that file, and the sync keeps it new.
func TestRunNextToAnOldRun(t *testing.T) {
	m, b := newMemBoxes(t)
	ks := m.keyState(testKey.ID())
	ks.active = 1
	for _, s := range loginSpecs {
		p := filepath.Join(b.home, s.Rel)
		must(t, os.MkdirAll(filepath.Dir(p), 0o700))
		must(t, os.WriteFile(p, []byte("OLD-LOGIN"), 0o600))
	}
	for _, prog := range []string{wire.ProgramCodex, wire.ProgramGrok, wire.ProgramAgy} {
		r := b.run(m, prog)
		if out := b.program(r, `cat "$HOME/`+loginSpecs[prog].Rel+`"`); out != "OLD-LOGIN" {
			t.Fatalf("%s read %q", prog, out)
		}
		m.EndRun(r.ID)
	}
	if n := len(b.onDisk("OLD-LOGIN")); n != 3 {
		t.Fatalf("the old run lost a login: %d of 3", n)
	}
}

// A login that the broker renews goes to the sandbox of an active run, in one step.
func TestSyncRunLogins(t *testing.T) {
	m, b := newMemBoxes(t)
	e := newLsEnv(t, "grok")
	lsStore(t, e, "ok")
	m.Logins = e.svc
	r := b.run(m, wire.ProgramGrok)
	read := func() string { return b.program(r, `cat "$HOME/.grok/auth.json"`) }
	first := read()
	n := b.commands
	must(t, m.SyncRunLogins(context.Background()))
	if b.commands != n {
		t.Fatal("the same login went to the sandbox again")
	}
	must(t, os.WriteFile(filepath.Join(e.store, "grok.json"), e.grok(3*time.Hour), 0o600))
	want, _ := e.svc.Current("grok")
	must(t, m.SyncRunLogins(context.Background()))
	if got := read(); got == first || got != string(want) {
		t.Fatalf("the run has not the new login: %q", got)
	}
	m.EndRun(r.ID)
	n = len(b.uploads)
	must(t, m.SyncRunLogins(context.Background()))
	if len(b.uploads) != n {
		t.Fatal("a sandbox with no run got a login")
	}
}

// The folder that the version before the last one makes (a return to it, and then
// the update again) comes together with the folder on the disk.
func TestAgyFoldersComeTogether(t *testing.T) {
	m, b := newMemBoxes(t)
	for name, data := range map[string]string{agyDiskRel + "/conversations/old.pb": "old", agyDiskRel + "/settings.json": "old", agyDirRel + "/conversations/new.pb": "new", agyDirRel + "/settings.json": "new"} {
		p := filepath.Join(b.home, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o700))
		must(t, os.WriteFile(p, []byte(data), 0o600))
	}
	r := b.run(m, wire.ProgramAgy)
	if out := b.program(r, `cd "$HOME/.gemini/antigravity-cli" && cat conversations/*.pb settings.json`); out != "newoldnew" {
		t.Fatalf("read %q", out)
	}
	m.EndRun(r.ID)
}

// The sign-in and the renewal have their home folder in the memory. A sandbox of an
// older version has the login in its normal home.
func TestLoginBoxInMemory(t *testing.T) {
	b := &memBoxes{t: t, home: t.TempDir(), mem: t.TempDir()}
	for prog, s := range loginSpecs {
		out, err := b.shell(context.Background(), prog, loginBoxCommand(prog, `printf SECRET > "$HOME/`+s.Rel+`"; cat `+s.sandboxPath()))
		if err != nil || out != "SECRET" {
			t.Fatalf("%s: %q %v", prog, out, err)
		}
	}
	if f := b.onDisk("SECRET"); f != nil {
		t.Fatalf("on the disk: %q", f)
	}
	m, _ := newTestManager(t, &fakeSandboxes{})
	boxes := &siBoxes{fakeSandboxes: &fakeSandboxes{}, files: map[string][]byte{"/home/sandbox/.codex/auth.json": []byte("old place")}}
	m.sb = boxes
	if got, err := m.downloadLogin(context.Background(), "sb-1", loginSpecs[wire.ProgramCodex]); err != nil || string(got) != "old place" {
		t.Fatalf("%q %v", got, err)
	}
}
