package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

type upload struct {
	id, path string
	mode     os.FileMode
	data     string
}

type fakeSandboxes struct {
	mu      sync.Mutex
	n       int
	creates []CreateSpec
	deletes []string
	uploads []upload
	order   []string
	pauses  []string
	resumes []string
	list    []SandboxInfo
	// deleteErr and resumeErr, when set, make Delete and Resume fail.
	deleteErr, resumeErr error
	// endpoint, when Addr is non-empty, is returned by ExecdEndpoint.
	endpoint Endpoint
	// address, when set, runs before each answer of ExecdEndpoint.
	address func() error
}

func (f *fakeSandboxes) Create(ctx context.Context, s CreateSpec) (string, error) {
	time.Sleep(20 * time.Millisecond) // widen the race window
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	f.creates = append(f.creates, s)
	id := fmt.Sprintf("sb-%d", f.n)
	f.order = append(f.order, "create "+id)
	return id, nil
}
func (f *fakeSandboxes) Delete(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deletes = append(f.deletes, id)
	f.order = append(f.order, "delete "+id)
	return nil
}
func (f *fakeSandboxes) Pause(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pauses = append(f.pauses, id)
	return nil
}
func (f *fakeSandboxes) Resume(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumes = append(f.resumes, id)
	return f.resumeErr
}
func (f *fakeSandboxes) List(ctx context.Context) ([]SandboxInfo, error) {
	return f.list, nil
}
func (f *fakeSandboxes) ExecdEndpoint(ctx context.Context, id string) (Endpoint, error) {
	f.mu.Lock()
	address := f.address
	f.mu.Unlock()
	if address != nil {
		if err := address(); err != nil {
			return Endpoint{}, err
		}
	}
	if f.endpoint.Addr != "" {
		return f.endpoint, nil
	}
	return Endpoint{Addr: "execd-" + id}, nil
}
func (f *fakeSandboxes) UploadFile(ctx context.Context, id, path string, mode os.FileMode, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, upload{id, path, mode, string(data)})
	return nil
}

var testKey = key.Key{Platform: key.PlatformMultica, Scope: "ws1", Agent: "ag1", Kind: key.KindIssue, TaskID: "is1"}

func newTestManager(t *testing.T, fs *fakeSandboxes) (*Manager, string) {
	t.Helper()
	sec := t.TempDir()
	if err := os.WriteFile(filepath.Join(sec, "claude_oauth_token"), []byte("cc-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sec, "gh_pat_my-agent"), []byte("gh-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	m := NewManager(fs, Config{
		Image:        "img:1",
		Relay:        testRelay,
		SecretsDir:   sec,
		HomeRoot:     home,
		WorkRoot:     "/work",
		EvalSymlinks: noLinks,
	})
	return m, home
}

func req(paths ...string) wire.RunRequest {
	return wire.RunRequest{
		Key:       testKey,
		Argv:      []string{"-p", "hi"},
		Env:       map[string]string{"MULTICA_AGENT_NAME": "My Agent", "CLAUDE_CONFIG_DIR": "/work/claude/ag1"},
		Cwd:       paths[0],
		Paths:     paths,
		AgentName: "My Agent",
	}
}

func volumeMounts(s CreateSpec) []string {
	var out []string
	for _, v := range s.Volumes {
		out = append(out, v.SubPath+"@"+v.MountPath)
	}
	return out
}

func TestStartRunCreatesOnce(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	var wg sync.WaitGroup
	runs := make([]Run, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runs[i], errs[i] = m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
		}()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatal(errs)
	}
	if len(fs.creates) != 1 {
		t.Fatalf("creates=%d", len(fs.creates))
	}
	if runs[0].SandboxID != runs[1].SandboxID || runs[0].ID == runs[1].ID {
		t.Fatalf("runs %+v", runs)
	}
}

func TestStartRunReuses(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	r1, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	m.EndRun(r1.ID)
	r2, err := m.StartRun(context.Background(), req("/work/ws/a/b/other"))
	if err != nil {
		t.Fatal(err)
	}
	if len(fs.creates) != 1 || len(fs.deletes) != 0 || r1.SandboxID != r2.SandboxID {
		t.Fatalf("creates=%d deletes=%v", len(fs.creates), fs.deletes)
	}
}

func TestStartRunRecreatesWhenIdleAndMountsMissing(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	r1, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	m.EndRun(r1.ID)
	r2, err := m.StartRun(context.Background(), req("/work/ws/c/d/workdir", "/work/claude/ag1"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fs.order, []string{"create sb-1", "delete sb-1", "create sb-2"}) || r2.SandboxID != "sb-2" {
		t.Fatalf("order %v run %+v", fs.order, r2)
	}
	if fs.creates[0].Volumes[0] != fs.creates[1].Volumes[0] || fs.creates[1].Volumes[0].MountPath != "/home/sandbox" {
		t.Fatalf("home volume changed: %+v vs %+v", fs.creates[0].Volumes[0], fs.creates[1].Volumes[0])
	}
	got := volumeMounts(fs.creates[1])[1:]
	want := []string{"claude/ag1@/work/claude/ag1", "ws/a/b@/work/ws/a/b", "ws/c/d@/work/ws/c/d"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("union mounts %v", got)
	}
}

func TestStartRunExtraWhenBusy(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	r1, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := m.StartRun(context.Background(), req("/work/ws/c/d/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	if len(fs.creates) != 2 || len(fs.deletes) != 0 || r2.SandboxID == r1.SandboxID {
		t.Fatalf("creates=%d deletes=%v", len(fs.creates), fs.deletes)
	}
	if fs.creates[1].Metadata[MetaExtra] != "true" || fs.creates[0].Metadata[MetaExtra] != "" {
		t.Fatalf("extra metadata %v / %v", fs.creates[0].Metadata, fs.creates[1].Metadata)
	}
	if fs.creates[1].Volumes[0] != fs.creates[0].Volumes[0] {
		t.Fatal("extra must share the key home")
	}
	m.EndRun(r2.ID)
	if !reflect.DeepEqual(fs.deletes, []string{r2.SandboxID}) {
		t.Fatalf("deletes %v", fs.deletes)
	}
	// Primary still reused after the extra is gone.
	m.EndRun(r1.ID)
	r3, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil || r3.SandboxID != r1.SandboxID {
		t.Fatalf("r3 %+v err %v", r3, err)
	}
}

func TestCreateSpecMetadataPolicyAndHome(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	if _, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir")); err != nil {
		t.Fatal(err)
	}
	s := fs.creates[0]
	id := testKey.ID()
	if s.Image != "img:1" || s.CPU != "2" || s.Memory != "4Gi" || s.NetworkPolicy == nil || s.NetworkPolicy.DefaultAction != "deny" {
		t.Fatalf("spec %+v", s)
	}
	if s.Volumes[0] != (Volume{Name: "home", ClaimName: "groundcrew-key-homes", SubPath: id, MountPath: "/home/sandbox"}) {
		t.Fatalf("home %+v", s.Volumes[0])
	}
	if s.Metadata[MetaKey] != id {
		t.Fatalf("meta %v", s.Metadata)
	}
	kj, ok := GetMeta(s.Metadata, MetaKeyJSON)
	var k key.Key
	if !ok || json.Unmarshal(kj, &k) != nil || k != testKey {
		t.Fatalf("key_json %q", kj)
	}
	mj, ok := GetMeta(s.Metadata, MetaMounts)
	var ms []Mount
	if !ok || json.Unmarshal(mj, &ms) != nil || !reflect.DeepEqual(ms, []Mount{{"ws/a/b", "/work/ws/a/b"}}) {
		t.Fatalf("mounts %q", mj)
	}
	st, err := os.Stat(filepath.Join(home, id))
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Fatalf("home dir %v %v", st, err)
	}
}

func TestEnvFileHasTokensAndRelayURL(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	r := req("/work/ws/a/b/workdir")
	r.Env["MULTICA_SERVER_URL"] = "http://evil"
	r.Env["CLAUDE_CODE_OAUTH_TOKEN"] = "evil"
	run, err := m.StartRun(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	env := uploadsTo(fs, "/home/sandbox/.gc/"+run.ID+".env")
	if len(fs.uploads) != 2 || len(env) != 1 {
		t.Fatalf("uploads %v", fs.uploads)
	}
	u := env[0]
	if u.id != run.SandboxID || u.mode != 0o600 {
		t.Fatalf("upload %+v", u)
	}
	for _, line := range []string{
		"CLAUDE_CODE_OAUTH_TOKEN='cc-tok'",
		"GH_TOKEN='gh-tok'",
		"MULTICA_SERVER_URL='http://192.168.215.1:18080'",
		"MULTICA_AGENT_NAME='My Agent'",
		"CLAUDE_CONFIG_DIR='/work/claude/ag1'",
	} {
		if !strings.Contains("\n"+u.data, "\n"+line+"\n") {
			t.Errorf("env file lacks %q:\n%s", line, u.data)
		}
	}
	if strings.Contains(u.data, "evil") {
		t.Fatalf("request env overrode broker values:\n%s", u.data)
	}
	// The file is valid shell that sets exactly these values.
	out, err := exec.Command("sh", "-c", "set -a; . \"$0\"; set +a; printf '%s|%s' \"$MULTICA_AGENT_NAME\" \"$GH_TOKEN\"", writeTemp(t, u.data)).CombinedOutput()
	if err != nil || string(out) != "My Agent|gh-tok" {
		t.Fatalf("sourcing env file: %q %v", out, err)
	}
}

func writeTemp(t *testing.T, s string) string {
	p := filepath.Join(t.TempDir(), "f.env")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestMissingGHPatIsNotError(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	r := req("/work/ws/a/b/workdir")
	r.AgentName = "Other"
	if _, err := m.StartRun(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if env := envUpload(t, fs); strings.Contains(env, "GH_TOKEN") {
		t.Fatalf("unexpected GH_TOKEN:\n%s", env)
	}
}

func TestMissingClaudeTokenIsError(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	_ = os.Remove(filepath.Join(m.cfg.SecretsDir, "claude_oauth_token"))
	if _, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir")); err == nil {
		t.Fatal("want error")
	}
	if len(fs.creates) != 0 {
		t.Fatal("must not create a sandbox without a token")
	}
}

func TestStartRunMountErrorIsBadRequest(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	_, err := m.StartRun(context.Background(), req("/etc/passwd"))
	var bad *BadRequestError
	if !errors.As(err, &bad) {
		t.Fatalf("err %v", err)
	}
	if len(fs.creates) != 0 {
		t.Fatal("created on bad request")
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"My Agent": "my-agent", "--X__y--": "x-y", "a.b/c": "a-b-c", "!!!": "", "Bot42": "bot42"} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q)=%q want %q", in, got, want)
		}
	}
}

func TestCommandQuotesArgv(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	r := req("/work/ws/a/b/work dir")
	r.Argv = []string{"-p", "it's a test", "$HOME", "a\"b"}
	run, err := m.StartRun(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	file := "/home/sandbox/.gc/" + run.ID + ".env"
	want := "set -a; . '" + file + "'; rm -f '" + file + "'; set +a; cd '/work/ws/a/b/work dir' && exec claude '-p' 'it'\\''s a test' '$HOME' 'a\"b'"
	if run.Command != want {
		t.Fatalf("command\n got %s\nwant %s", run.Command, want)
	}
	// The quoted argv survives a real shell.
	out, err := exec.Command("sh", "-c", "printf '%s\\n' "+quoteArgs(r.Argv)).Output()
	if err != nil || string(out) != "-p\nit's a test\n$HOME\na\"b\n" {
		t.Fatalf("shell output %q %v", out, err)
	}
}

func TestTakeRunOnce(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	r, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := m.TakeRun(r.ID)
	if !ok || got.ID != r.ID || got.Endpoint.Addr != "execd-"+r.SandboxID {
		t.Fatalf("take %+v %v", got, ok)
	}
	if _, ok := m.TakeRun(r.ID); ok {
		t.Fatal("second take must fail")
	}
}

func TestStartRunRejectsInvalidKey(t *testing.T) {
	fs := &fakeSandboxes{}
	m, _ := newTestManager(t, fs)
	for _, k := range []key.Key{{}, {Platform: key.PlatformMultica, Scope: "w|a", Agent: "issue", Kind: "X", TaskID: "p"}, {Platform: key.PlatformMultica, Scope: "w", Agent: "a", Kind: key.KindIssue, TaskID: "X|p"}} {
		r := req("/work/ws/a/b/workdir")
		r.Key = k
		_, err := m.StartRun(context.Background(), r)
		var bad *BadRequestError
		if !errors.As(err, &bad) {
			t.Fatalf("%+v: err %v", k, err)
		}
	}
	if len(fs.creates) != 0 {
		t.Fatal("created for an invalid key")
	}
}

func envPath(home string, r Run) string {
	return filepath.Join(home, r.KeyID, ".gc", r.ID+".env")
}

// fakeEnvFile stands in for the file execd writes into the key home.
func fakeEnvFile(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("CLAUDE_CODE_OAUTH_TOKEN='x'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEndRunRemovesUnusedEnvFile(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	r, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	p := envPath(home, r)
	fakeEnvFile(t, p)
	m.EndRun(r.ID)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("env file still there: %v", err)
	}
}

func TestTakeTimeoutRemovesEnvFile(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	m.cfg.TakeTimeout = 50 * time.Millisecond
	r, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir"))
	if err != nil {
		t.Fatal(err)
	}
	p := envPath(home, r)
	fakeEnvFile(t, p)
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("env file not removed after take timeout")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, ok := m.TakeRun(r.ID); ok {
		t.Fatal("expired run must not be taken")
	}
}

func TestCreateRemovesStaleEnvFiles(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	stale := filepath.Join(home, testKey.ID(), ".gc", "old.env")
	fakeEnvFile(t, stale)
	if _, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale env file still there: %v", err)
	}
}

func TestCleanStaleEnvAtStartup(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	a := filepath.Join(home, "aaaa", ".gc", "r1.env")
	b := filepath.Join(home, "bbbb", ".gc", "r2.env")
	keep := filepath.Join(home, "bbbb", ".gc", "notes.txt")
	fakeEnvFile(t, a)
	fakeEnvFile(t, b)
	fakeEnvFile(t, keep)
	if err := m.CleanStaleEnv(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{a, b} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s still there", p)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("non-env file removed")
	}
}

func TestHomeSymlinkRefused(t *testing.T) {
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	if err := os.Symlink(t.TempDir(), filepath.Join(home, testKey.ID())); err != nil {
		t.Fatal(err)
	}
	if _, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir")); err == nil {
		t.Fatal("want error for symlinked key home")
	}
	if len(fs.creates) != 0 {
		t.Fatal("created with a symlinked home")
	}
}

func TestHomeOwnedBySandboxUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to chown")
	}
	fs := &fakeSandboxes{}
	m, home := newTestManager(t, fs)
	if _, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir")); err != nil {
		t.Fatal(err)
	}
	st, err := os.Lstat(filepath.Join(home, testKey.ID()))
	if err != nil {
		t.Fatal(err)
	}
	sys := st.Sys().(*syscall.Stat_t)
	if sys.Uid != 1000 || sys.Gid != 1000 || st.Mode().Perm() != 0o700 {
		t.Fatalf("home owner %d:%d mode %v", sys.Uid, sys.Gid, st.Mode())
	}
}

func testRelay(key.Key) (string, string) { return "http://192.168.215.1:18080", "MULTICA_SERVER_URL" }

func newHomeVolumeManager(t *testing.T, fs *fakeSandboxes, cfg Config) *Manager {
	t.Helper()
	cfg.Image = "img:1"
	cfg.Relay = testRelay
	cfg.SecretsDir = t.TempDir()
	cfg.HomeRoot = t.TempDir()
	cfg.WorkRoot = "/work"
	cfg.EvalSymlinks = noLinks
	if err := os.WriteFile(filepath.Join(cfg.SecretsDir, "claude_oauth_token"), []byte("cc-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return NewManager(fs, cfg)
}

func TestCreateUsesHomeVolume(t *testing.T) {
	fs := &fakeSandboxes{}
	m := newHomeVolumeManager(t, fs, Config{Volume: "wv", HomeVolume: "hv"})
	if _, err := m.StartRun(context.Background(), req("/work/ws/a/b/workdir")); err != nil {
		t.Fatal(err)
	}
	vols := fs.creates[0].Volumes
	if vols[0] != (Volume{Name: "home", ClaimName: "hv", SubPath: testKey.ID(), MountPath: "/home/sandbox"}) {
		t.Fatalf("home %+v", vols[0])
	}
	if len(vols) < 2 {
		t.Fatalf("no work mount: %+v", vols)
	}
	for _, v := range vols[1:] {
		if v.ClaimName != "wv" {
			t.Fatalf("work mount on %q: %+v", v.ClaimName, v)
		}
	}
}

func TestHomeVolumeDefault(t *testing.T) {
	m := newHomeVolumeManager(t, &fakeSandboxes{}, Config{})
	if m.cfg.HomeVolume != "groundcrew-key-homes" {
		t.Fatalf("default %q", m.cfg.HomeVolume)
	}
}

// flakyCreate is a Sandboxes whose Create fails some times.
type flakyCreate struct {
	Sandboxes
	errs  []error
	calls int
}

func (f *flakyCreate) Create(context.Context, CreateSpec) (string, error) {
	f.calls++
	if f.calls <= len(f.errs) {
		return "", f.errs[f.calls-1]
	}
	return "sb-ok", nil
}

func TestCreateSandboxTriesAgainWhenAContainerDidNotStart(t *testing.T) {
	old := createWait
	createWait = time.Millisecond
	defer func() { createWait = old }()
	start := &apiError{Status: 500, Body: `{"code":"DOCKER::SANDBOX_START_FAILED","message":"Egress sidecar container failed to start."}`}
	// Two failed starts, then a sandbox.
	f := &flakyCreate{errs: []error{start, start}}
	if id, err := createSandbox(context.Background(), f, CreateSpec{}); err != nil || id != "sb-ok" || f.calls != 3 {
		t.Fatalf("id %q, error %v, %d calls", id, err, f.calls)
	}
	// Three failed starts: the error goes to the run.
	f = &flakyCreate{errs: []error{start, start, start}}
	if _, err := createSandbox(context.Background(), f, CreateSpec{}); err == nil || f.calls != 3 {
		t.Fatalf("error %v, %d calls", err, f.calls)
	}
	// A different error gets no second try.
	f = &flakyCreate{errs: []error{&apiError{Status: 400, Body: "bad image"}}}
	if _, err := createSandbox(context.Background(), f, CreateSpec{}); err == nil || f.calls != 1 {
		t.Fatalf("error %v, %d calls", err, f.calls)
	}
}
