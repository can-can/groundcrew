package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// newProbeManager is newTestManager with the agy and grok logins present.
func newProbeManager(t *testing.T, fs *fakeSandboxes) *Manager {
	t.Helper()
	m, _ := newTestManager(t, fs)
	for _, s := range []string{"agy_auth.json", "grok_auth.json"} {
		if err := os.WriteFile(filepath.Join(m.cfg.SecretsDir, s), []byte(testGrokAuth), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func agyProbe() wire.ProbeRequest {
	return wire.ProbeRequest{Program: wire.ProgramAgy, Argv: []string{"models"}}
}

func TestStartProbeRefusesBadArgv(t *testing.T) {
	fs := &fakeSandboxes{}
	m := newProbeManager(t, fs)
	for _, r := range []wire.ProbeRequest{
		{Program: wire.ProgramAgy, Argv: []string{"--version"}},
		{Program: wire.ProgramAgy, Argv: []string{"models", "--json"}},
		{Program: wire.ProgramClaude, Argv: []string{"models"}},
		{Program: wire.ProgramGrok, Argv: []string{"models"}},
	} {
		_, err := m.StartProbe(context.Background(), r)
		var bad *BadRequestError
		if !errors.As(err, &bad) {
			t.Fatalf("%+v: err %v, want BadRequestError", r, err)
		}
	}
	if len(fs.creates) != 0 {
		t.Fatalf("sandbox created for a bad probe: %d", len(fs.creates))
	}
}

func TestStartProbeSandbox(t *testing.T) {
	fs := &fakeSandboxes{}
	m := newProbeManager(t, fs)
	run, err := m.StartProbe(context.Background(), agyProbe())
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	pk := key.ProbeKey(wire.ProgramAgy)
	if len(fs.creates) != 1 {
		t.Fatalf("creates %d", len(fs.creates))
	}
	c := fs.creates[0]
	if len(c.Volumes) != 1 || c.Volumes[0].Name != "home" || c.Volumes[0].ClaimName != "groundcrew-key-homes" || c.Volumes[0].SubPath != pk.ID() || c.Volumes[0].MountPath != sandboxHome {
		t.Fatalf("volumes %+v", c.Volumes)
	}
	kj, ok := GetMeta(c.Metadata, MetaKeyJSON)
	var got key.Key
	if !ok || json.Unmarshal(kj, &got) != nil || got != pk || c.Metadata[MetaKey] != pk.ID() {
		t.Fatalf("metadata %v", c.Metadata)
	}
	if run.KeyID != pk.ID() || !strings.HasSuffix(run.Command, "cd '/tmp' && exec agy 'models'") {
		t.Fatalf("run %+v", run)
	}
	if a := uploadsTo(fs, "/home/sandbox/.gemini/antigravity-cli/antigravity-oauth-token"); len(a) != 1 || a[0].data != testGrokAuth {
		t.Fatalf("agy login uploads %+v", a)
	}
	if s := uploadsTo(fs, agySettingsPath); len(s) != 1 {
		t.Fatalf("agy settings uploads %+v", s)
	}
	// Only the agy login: no grok login in the agy probe sandbox.
	for _, u := range fs.uploads {
		if strings.Contains(u.path, "/.grok/") {
			t.Fatalf("agy probe sandbox got a grok upload: %s", u.path)
		}
	}
}

func TestStartProbeGrok(t *testing.T) {
	fs := &fakeSandboxes{}
	m := newProbeManager(t, fs)
	argv := []string{"--no-auto-update", "agent", "--always-approve", "stdio"}
	run, err := m.StartProbe(context.Background(), wire.ProbeRequest{Program: wire.ProgramGrok, Argv: argv})
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	if run.KeyID != key.ProbeKey(wire.ProgramGrok).ID() || !strings.HasSuffix(run.Command, "cd '/tmp' && exec grok '--no-auto-update' 'agent' '--always-approve' 'stdio'") {
		t.Fatalf("run %+v", run)
	}
	if a := uploadsTo(fs, "/home/sandbox/.grok/auth.json"); len(a) != 1 {
		t.Fatalf("grok login uploads %+v", a)
	}
	// Only the grok login: no agy login or agy settings in the grok probe sandbox.
	for _, u := range fs.uploads {
		if strings.Contains(u.path, "/.gemini/") {
			t.Fatalf("grok probe sandbox got an agy upload: %s", u.path)
		}
	}
}

func TestProbeEnvHasNoGHToken(t *testing.T) {
	fs := &fakeSandboxes{}
	m := newProbeManager(t, fs)
	// gh_pat_my-agent and claude_oauth_token are there; add the shared gh_pat.
	if err := os.WriteFile(filepath.Join(m.cfg.SecretsDir, "gh_pat"), []byte("gh-shared\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Jobs on for every agent: a probe must still get no job token.
	m.cfg.JobsURL = "http://192.168.215.1:18081"
	m.Jobs = &JobService{}
	m.JobAgents = func(wire.RunRequest) bool { return true }
	run, err := m.StartProbe(context.Background(), agyProbe())
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	env := uploadsTo(fs, envDir+"/"+run.ID+".env")
	if len(env) != 1 {
		t.Fatalf("env uploads %+v", env)
	}
	if env[0].data != string(m.probeEnvFile(wire.ProgramAgy)) {
		t.Fatalf("env file\n%s\nwant\n%s", env[0].data, m.probeEnvFile(wire.ProgramAgy))
	}
	for _, line := range strings.Split(env[0].data, "\n") {
		for _, bad := range []string{"GH_TOKEN=", "CLAUDE_CODE_OAUTH_TOKEN=", "GC_JOBS_TOKEN=", "GC_JOBS_URL=", "MULTICA_"} {
			if strings.HasPrefix(line, bad) {
				t.Fatalf("probe env has %q:\n%s", bad, env[0].data)
			}
		}
	}
	if !strings.Contains(env[0].data, "AGY_CLI_DISABLE_AUTO_UPDATE='1'\n") {
		t.Fatalf("no telemetry-off values:\n%s", env[0].data)
	}
}

func TestStartRunRefusesProbeKey(t *testing.T) {
	fs := &fakeSandboxes{}
	m := newProbeManager(t, fs)
	r := newCLIReq(wire.ProgramAgy)
	r.Key = key.ProbeKey(wire.ProgramAgy)
	_, err := m.StartRun(context.Background(), r)
	var bad *BadRequestError
	if !errors.As(err, &bad) {
		t.Fatalf("err %v, want BadRequestError", err)
	}
	if len(fs.creates) != 0 {
		t.Fatalf("sandbox created: %d", len(fs.creates))
	}
}

func TestRebuildAdoptsProbeSandbox(t *testing.T) {
	fs := &fakeSandboxes{}
	m := newProbeManager(t, fs)
	pk := key.ProbeKey(wire.ProgramAgy)
	kj, _ := json.Marshal(pk)
	mj, _ := json.Marshal([]Mount(nil))
	meta := map[string]string{MetaKey: pk.ID(), MetaInstance: "main", MetaSpec: specID(m.cfg.Image, m.networkPolicy(wire.RunRequest{Program: wire.ProgramAgy}), "")}
	PutMeta(meta, MetaKeyJSON, kj)
	PutMeta(meta, MetaMounts, mj)
	fs.list = []SandboxInfo{{ID: "probe-1", State: "Running", Metadata: meta}}
	if err := m.Rebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	ks := m.keys[pk.ID()]
	if ks == nil || ks.primary == nil || ks.primary.id != "probe-1" || ks.key != pk {
		t.Fatalf("key state %+v", ks)
	}
	run, err := m.StartProbe(context.Background(), agyProbe())
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	if run.SandboxID != "probe-1" || len(fs.creates) != 0 {
		t.Fatalf("run %+v creates %d", run, len(fs.creates))
	}
}

func TestGCKeepsIdleProbeKey(t *testing.T) {
	fs := &fakeSandboxes{}
	m := newProbeManager(t, fs)
	useWorkRoot(t, m, "ws")
	run, err := m.StartProbe(context.Background(), agyProbe())
	if err != nil {
		t.Fatal(err)
	}
	m.EndRun(run.ID)
	st := &fakeStatus{err: errors.New("must not be called")}
	g := newGC(m, st)
	now := time.Now()
	if err := g.Tick(context.Background(), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fs.pauses, []string{run.SandboxID}) || len(fs.deletes) != 0 {
		t.Fatalf("1h: pauses %v deletes %v", fs.pauses, fs.deletes)
	}
	if err := g.Tick(context.Background(), now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(fs.deletes, []string{run.SandboxID}) || st.calls != 0 {
		t.Fatalf("25h: deletes %v status calls %d", fs.deletes, st.calls)
	}
}

// probeSvc is a RunService whose StartProbe returns err (or a run).
type probeSvc struct {
	fakeRuns
	got wire.ProbeRequest
	err error
}

func (p *probeSvc) StartProbe(ctx context.Context, r wire.ProbeRequest) (Run, error) {
	p.got = r
	if p.err != nil {
		return Run{}, p.err
	}
	return Run{ID: "p1"}, nil
}

func postProbe(t *testing.T, url, token string, body []byte) (*http.Response, []byte) {
	t.Helper()
	rq, _ := http.NewRequest("POST", url+"/v1/probes", bytes.NewReader(body))
	if token != "" {
		rq.Header.Set("X-GC-Token", token)
	}
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	_, _ = b.ReadFrom(resp.Body)
	return resp, b.Bytes()
}

func TestServerProbeRoute(t *testing.T) {
	svc := &probeSvc{}
	srv := httptest.NewServer(NewServer(svc, testToken).Handler())
	defer srv.Close()
	good, _ := json.Marshal(agyProbe())

	if resp, _ := postProbe(t, srv.URL, "", good); resp.StatusCode != 401 {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	if resp, _ := postProbe(t, srv.URL, testToken, []byte("{not json")); resp.StatusCode != 400 {
		t.Fatalf("bad json: %d", resp.StatusCode)
	}
	big := []byte(fmt.Sprintf(`{"program":"agy","argv":["%s"]}`, strings.Repeat("a", 70<<10)))
	if resp, _ := postProbe(t, srv.URL, testToken, big); resp.StatusCode != 400 {
		t.Fatalf("body over 64 KiB: %d", resp.StatusCode)
	}
	svc.err = &BadRequestError{errors.New("not a model probe")}
	if resp, _ := postProbe(t, srv.URL, testToken, good); resp.StatusCode != 400 {
		t.Fatalf("bad request error: %d", resp.StatusCode)
	}
	svc.err = nil
	resp, body := postProbe(t, srv.URL, testToken, good)
	var out map[string]string
	if resp.StatusCode != 201 || json.Unmarshal(body, &out) != nil || out["run_id"] != "p1" {
		t.Fatalf("success: %d %s", resp.StatusCode, body)
	}
	if !reflect.DeepEqual(svc.got, agyProbe()) {
		t.Fatalf("service got %+v", svc.got)
	}
}

// blockingSandboxes is fakeSandboxes whose first Create (or Resume) blocks
// until release is closed. Then it fails with the context error if its
// context is cancelled, as the HTTP client does: OpenSandbox can have made
// (or resumed) the sandbox, but the broker gets no ID.
type blockingSandboxes struct {
	*fakeSandboxes
	block   string // "create" or "resume"
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingSandboxes) wait(ctx context.Context, op string) error {
	if op != b.block {
		return nil
	}
	first := false
	b.once.Do(func() { first = true })
	if !first {
		return nil
	}
	close(b.entered)
	<-b.release
	return ctx.Err()
}

func (b *blockingSandboxes) Create(ctx context.Context, s CreateSpec) (string, error) {
	err := b.wait(ctx, "create")
	id, cerr := b.fakeSandboxes.Create(ctx, s)
	if err != nil {
		return "", err
	}
	return id, cerr
}

func (b *blockingSandboxes) Resume(ctx context.Context, id string) error {
	err := b.wait(ctx, "resume")
	if rerr := b.fakeSandboxes.Resume(ctx, id); rerr != nil {
		return rerr
	}
	return err
}

// postProbeCancelled sends an agy probe to the server handler and cancels
// the request context while the blocking sandbox call runs (the daemon
// kills the shim). It returns the HTTP status.
func postProbeCancelled(t *testing.T, m *Manager, b *blockingSandboxes) int {
	t.Helper()
	body, _ := json.Marshal(agyProbe())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rq := httptest.NewRequest("POST", "/v1/probes", bytes.NewReader(body)).WithContext(ctx)
	rq.Header.Set("X-GC-Token", testToken)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		NewServer(m, testToken).Handler().ServeHTTP(rec, rq)
		close(done)
	}()
	select {
	case <-b.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("blocking sandbox call not reached")
	}
	cancel()
	close(b.release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("probe handler did not return")
	}
	return rec.Code
}

func TestProbeCreateSurvivesRequestCancel(t *testing.T) {
	fs := &fakeSandboxes{}
	b := &blockingSandboxes{fakeSandboxes: fs, block: "create", entered: make(chan struct{}), release: make(chan struct{})}
	m := newProbeManager(t, fs)
	m.sb = b
	if code := postProbeCancelled(t, m, b); code != http.StatusCreated {
		t.Fatalf("status %d, want 201", code)
	}
	pk := key.ProbeKey(wire.ProgramAgy)
	ks := m.keys[pk.ID()]
	if ks == nil || ks.primary == nil || ks.primary.id != "sb-1" || ks.primary.paused {
		t.Fatalf("probe sandbox not recorded: %+v", ks)
	}
	run, err := m.StartProbe(context.Background(), agyProbe())
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run.ID)
	if run.SandboxID != "sb-1" || len(fs.creates) != 1 {
		t.Fatalf("next probe: run %+v creates %d", run, len(fs.creates))
	}
}

func TestProbeResumeSurvivesRequestCancel(t *testing.T) {
	fs := &fakeSandboxes{}
	b := &blockingSandboxes{fakeSandboxes: fs, block: "resume", entered: make(chan struct{}), release: make(chan struct{})}
	m := newProbeManager(t, fs)
	m.sb = b
	run, err := m.StartProbe(context.Background(), agyProbe())
	if err != nil {
		t.Fatal(err)
	}
	m.EndRun(run.ID)
	pk := key.ProbeKey(wire.ProgramAgy)
	ks := m.keys[pk.ID()]
	ks.primary.paused = true // GC paused the idle probe sandbox
	if code := postProbeCancelled(t, m, b); code != http.StatusCreated {
		t.Fatalf("status %d, want 201", code)
	}
	if ks.primary == nil || ks.primary.id != "sb-1" || ks.primary.paused {
		t.Fatalf("probe sandbox after resume: %+v", ks.primary)
	}
	run2, err := m.StartProbe(context.Background(), agyProbe())
	if err != nil {
		t.Fatal(err)
	}
	defer m.EndRun(run2.ID)
	if run2.SandboxID != "sb-1" || len(fs.creates) != 1 || len(fs.resumes) != 1 {
		t.Fatalf("next probe: run %+v creates %d resumes %v", run2, len(fs.creates), fs.resumes)
	}
}
