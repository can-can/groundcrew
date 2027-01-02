package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

type lockFix struct {
	t            *testing.T
	dir          string
	storeDir     string
	secretsDir   string
	loginStore   string
	keyMemDir    string
	connKeyFile  string
	attemptsFile string
	now          time.Time

	st      *secretstore.Builtin
	secrets *Secrets
	lock    *LockService
	m       *Manager
	a       *Admin
	api     *AdminAPI
	srv     *Server

	wakeMu sync.Mutex
	wakes  []WakeEvent
}

type fakeWakePlatform struct {
	noPlatform
	name string
	on   func(k key.Key, ev WakeEvent)
}

func (f *fakeWakePlatform) Name() string {
	return f.name
}

func (f *fakeWakePlatform) Title() string {
	return "Fake"
}

func (f *fakeWakePlatform) On() bool {
	return true
}

func (f *fakeWakePlatform) Label(k key.Key) Label {
	return Label{Issue: k.TaskID, Agent: k.Agent, Kind: string(k.Kind)}
}

func (f *fakeWakePlatform) Has(_ key.Kind, c adapter.Capability) bool {
	return c == adapter.CapWake || c == adapter.CapCancel
}

func (f *fakeWakePlatform) CancelRun(context.Context, key.Key, string) error {
	return nil
}

func (f *fakeWakePlatform) TaskState(context.Context, key.Key) (adapter.TaskState, error) {
	return adapter.TaskOpen, nil
}

func (f *fakeWakePlatform) Wake(_ context.Context, k key.Key, ev WakeEvent) error {
	if f.on != nil {
		f.on(k, ev)
	}
	if ev.Done != nil {
		ev.Done()
	}
	return nil
}

// quickPassphrases makes the work for a passphrase small: with the strength of the product,
// each try takes some seconds with the race detector. TestTheStrengthOfTheProduct in
// secretstore uses the real strength.
func quickPassphrases(t *testing.T) {
	t.Helper()
	old := secretstore.ScryptWorkFactor
	secretstore.ScryptWorkFactor = 10
	t.Cleanup(func() { secretstore.ScryptWorkFactor = old })
}

func newLockFix(t *testing.T, prep func(f *lockFix)) *lockFix {
	t.Helper()
	dir := t.TempDir()
	f := &lockFix{
		t:            t,
		dir:          dir,
		storeDir:     filepath.Join(dir, "logins", "store"),
		secretsDir:   filepath.Join(dir, "secrets"),
		loginStore:   filepath.Join(dir, "logins"),
		keyMemDir:    filepath.Join(dir, "ram-keys"),
		connKeyFile:  filepath.Join(dir, "ram-conn", "encryption_key"),
		attemptsFile: filepath.Join(dir, "settings", "unlock-attempts.json"),
		now:          time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC),
	}
	for _, d := range []string{f.secretsDir, f.loginStore, f.keyMemDir, filepath.Dir(f.connKeyFile)} {
		must(t, os.MkdirAll(d, 0o700))
	}
	if prep != nil {
		prep(f)
	}
	f.boot()
	return f
}

func (f *lockFix) boot() {
	f.t.Helper()
	f.st = &secretstore.Builtin{Dir: f.storeDir}
	f.secrets = NewSecrets(f.st, f.secretsDir, filepath.Join(f.loginStore, "hand"), nil)
	pl := NewPlatforms(&fakeWakePlatform{
		name: key.PlatformMultica,
		on: func(_ key.Key, ev WakeEvent) {
			f.wakeMu.Lock()
			f.wakes = append(f.wakes, ev)
			f.wakeMu.Unlock()
		},
	})
	f.lock = &LockService{
		Builtin:          f.st,
		Secrets:          f.secrets,
		KeyFile:          filepath.Join(f.secretsDir, "store_key"),
		KeyMemDir:        f.keyMemDir,
		ConnectorKeyFile: f.connKeyFile,
		SecretsDir:       f.secretsDir,
		LoginStore:       f.loginStore,
		AttemptsFile:     f.attemptsFile,
		Platforms:        pl,
		Commands:         NewCommands("groundcrew", "0.3.0"),
		Now:              func() time.Time { return f.now },
	}
	must(f.t, f.lock.Init())
	f.m = NewManager(NewClient("http://127.0.0.1:1", "k"), Config{SecretsDir: f.secretsDir, LoginStore: f.loginStore})
	f.m.Store = f.secrets
	f.a = &Admin{M: f.m, Lock: f.lock, Platforms: pl, Commands: f.lock.Commands}
	f.lock.OnEmpty = func() { f.m.Code.Reset() }
	f.api = NewAdminAPI(f.a, true)
	f.srv = NewServer(f.m, "broker-tok")
	f.srv.Lock = f.lock
	f.srv.Platforms = pl
}

func (f *lockFix) req(local bool, method, path, body, host string, https bool) (int, string, http.Header) {
	f.t.Helper()
	rq := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
	rq.Host = host
	rq.Header.Set("X-Broker-Page", "1")
	if https {
		rq.Header.Set("X-Forwarded-Proto", "https")
	}
	rr := httptest.NewRecorder()
	if local {
		f.api.LocalHandler().ServeHTTP(rr, rq)
	} else {
		f.api.Handler().ServeHTTP(rr, rq)
	}
	b, _ := io.ReadAll(rr.Body)
	return rr.Code, string(b), rr.Header()
}

func (f *lockFix) postRun(k key.Key) (int, string) {
	f.t.Helper()
	b, _ := json.Marshal(wire.RunRequest{Key: k, Program: wire.ProgramClaude, Argv: []string{"claude"}})
	rq := httptest.NewRequest(http.MethodPost, "/v1/runs", bytes.NewReader(b))
	rq.Header.Set("X-GC-Token", "broker-tok")
	rr := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rr, rq)
	return rr.Code, rr.Body.String()
}

// Scenario 1, 7, 8, 15, 24: Fresh install starts in needs_setup, queues runs
// while locked, unlocks via local socket (host keychain), generates connector
// key in RAM only, wakes queued tasks, and stays unlocked across broker restart.
func TestLockFreshNeedsSetupHostUnlockAndBrokerRestart(t *testing.T) {
	f := newLockFix(t, nil)
	if !f.lock.Locked() || !f.lock.NeedsSetup() || f.lock.Mode() != KeyModeNeedsSetup {
		t.Fatalf("initial lock state: locked=%t needs_setup=%t mode=%s", f.lock.Locked(), f.lock.NeedsSetup(), f.lock.Mode())
	}

	// While locked, a task run returns 503 LOCKED and queues in Waits (not a failure).
	taskKey := key.Key{Platform: key.PlatformMultica, Scope: "ws", Agent: "tim", Kind: key.KindTask, TaskID: "DEMO-12"}
	if code, body := f.postRun(taskKey); code != http.StatusServiceUnavailable || !strings.Contains(body, `"LOCKED"`) {
		t.Fatalf("postRun while locked: %d %s", code, body)
	}
	if v := f.lock.View(true, f.a.Platforms.Label); len(v.Waits) != 1 || v.Waits[0].Label.Issue != "DEMO-12" {
		t.Fatalf("waits while locked: %+v", v.Waits)
	}

	// Non-local TCP POST /api/unlock must be forbidden.
	rawKey, err := secretstore.GenerateKey()
	must(t, err)
	hexKey := secretstore.FormatKeyHex(rawKey)
	if code, _, _ := f.req(false, "POST", "/api/unlock", `{"key":"`+hexKey+`","source":"mac_keychain","init":true}`, "localhost:3200", false); code != http.StatusForbidden {
		t.Fatalf("TCP /api/unlock should be 403, got %d", code)
	}

	// Local Unix socket unlock initializes the store, writes RAM keys, and wakes tasks.
	if code, body, _ := f.req(true, "POST", "/api/unlock", `{"key":"`+hexKey+`","source":"mac_keychain","init":true}`, "broker", false); code != http.StatusOK {
		t.Fatalf("local /api/unlock: %d %s", code, body)
	}
	if f.lock.Locked() || f.lock.Mode() != KeyModeMacKeychain {
		t.Fatalf("after unlock: locked=%t mode=%s", f.lock.Locked(), f.lock.Mode())
	}
	// Connector encryption key is stored encrypted AND written to RAM tmpfs file.
	ck, err := os.ReadFile(f.connKeyFile)
	if err != nil || len(strings.TrimSpace(string(ck))) != 64 {
		t.Fatalf("RAM connector key file: %v %q", err, string(ck))
	}
	// Save a secret and verify no disk store_key exists.
	must(t, f.secrets.Set(secretGitHubToken, "ghp_test_master_secret"))
	if _, err := os.Stat(filepath.Join(f.secretsDir, "store_key")); !os.IsNotExist(err) {
		t.Fatalf("secrets/store_key must not exist on fresh install")
	}

	// Wait briefly for async task wake-up goroutine.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f.wakeMu.Lock()
		n := len(f.wakes)
		f.wakeMu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.wakeMu.Lock()
	if len(f.wakes) != 1 || f.wakes[0].Type != adapter.BrokerUnlocked {
		t.Fatalf("expected 1 broker.unlocked wake, got %+v", f.wakes)
	}
	f.wakeMu.Unlock()

	// Scenario 15: Broker restarts while RAM tmpfs (key-holder) keeps store_key -> unlocked immediately!
	f.boot()
	if f.lock.Locked() {
		t.Fatal("broker restart with RAM key should stay unlocked")
	}
	got, err := f.secrets.Get(secretGitHubToken)
	if err != nil || got != "ghp_test_master_secret" {
		t.Fatalf("secret after broker restart: %q, %v", got, err)
	}
}

// Scenarios 8, 9, 10, 16: Outer container / machine restart clears RAM tmpfs;
// broker starts locked waiting for Mac, times out after 60s, and reflects
// keychain_refused reported by host unlock service immediately.
func TestLockOuterRestartTimeoutAndHostError(t *testing.T) {
	f := newLockFix(t, nil)
	rawKey, _ := secretstore.GenerateKey()
	hexKey := secretstore.FormatKeyHex(rawKey)
	code, body, _ := f.req(true, "POST", "/api/unlock", `{"key":"`+hexKey+`","source":"mac_keychain","init":true}`, "broker", false)
	if code != 200 {
		t.Fatalf("init unlock: %d %s", code, body)
	}
	must(t, f.secrets.Set(secretGitHubToken, "ghp_after_reboot"))

	// Simulate outer container / Mac reboot: clear RAM tmpfs directories.
	must(t, os.Remove(filepath.Join(f.keyMemDir, "store_key")))
	must(t, os.Remove(f.connKeyFile))
	f.boot()

	if !f.lock.Locked() || f.lock.Mode() != KeyModeMacKeychain {
		t.Fatalf("after RAM clear: locked=%t mode=%s", f.lock.Locked(), f.lock.Mode())
	}
	v := f.lock.View(true, nil)
	if v.TimedOut || v.HostError != "" {
		t.Fatalf("immediately after boot should be waiting, not timed out: %+v", v)
	}

	// Host unlock service reports keychain_refused -> TimedOut & HostError set immediately.
	code, _, _ = f.req(true, "POST", "/api/unlock/host-status", `{"error":"keychain_refused","detail":"User interaction is not allowed"}`, "broker", false)
	if code != http.StatusNoContent {
		t.Fatalf("host-status: %d", code)
	}
	v = f.lock.View(true, nil)
	if !v.TimedOut || v.HostError != HostErrKeychainRefused {
		t.Fatalf("expected keychain_refused + timed_out: %+v", v)
	}

	// Clear host error, verify 60s timeout independently.
	f.lock.ReportHostStatus("", "")
	if f.lock.View(true, nil).TimedOut {
		t.Fatal("should not be timed out at t=0 after clearing host error")
	}
	f.now = f.now.Add(61 * time.Second)
	if !f.lock.View(true, nil).TimedOut {
		t.Fatal("should be timed out after 60s")
	}

	// Wrong key is rejected without unlocking.
	wrongKey, _ := secretstore.GenerateKey()
	if code, _, _ := f.req(true, "POST", "/api/unlock", `{"key":"`+secretstore.FormatKeyHex(wrongKey)+`","source":"mac_keychain"}`, "broker", false); code != http.StatusUnauthorized {
		t.Fatalf("wrong key should return 401, got %d", code)
	}
	// Right key unlocks and restores secrets + RAM connector key.
	if code, body, _ := f.req(true, "POST", "/api/unlock", `{"key":"`+hexKey+`","source":"mac_keychain"}`, "broker", false); code != 200 {
		t.Fatalf("re-unlock: %d %s", code, body)
	}
	got, err := f.secrets.Get(secretGitHubToken)
	if err != nil || got != "ghp_after_reboot" {
		t.Fatalf("secret after re-unlock: %q, %v", got, err)
	}
}

// Scenarios 11, 12, 13, 14: Passphrase length check, insecure HTTP refusal,
// exponential backoff (1m, 2m, 4m, 8m, 15m cap) persisted across broker restarts.
func TestLockPassphraseSetupBackoffAndInsecureHTTP(t *testing.T) {
	quickPassphrases(t)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	f := newLockFix(t, nil)

	// Scenario 13: Non-loopback plain HTTP cannot type secrets.
	code, body, _ := f.req(false, "GET", "/api/unlock/status", "", "192.168.1.20:3200", false)
	if code != 200 || !strings.Contains(body, `"can_type_secret":false`) {
		t.Fatalf("LAN HTTP status: %d %s", code, body)
	}
	if code, _, _ := f.req(false, "POST", "/api/unlock/passphrase/setup", `{"passphrase":"correct-horse-battery"}`, "192.168.1.20:3200", false); code != http.StatusForbidden {
		t.Fatalf("LAN HTTP setup must be 403, got %d", code)
	}

	// Scenario 14: Too short passphrase (< 12 chars) rejected on localhost.
	if code, body, _ := f.req(false, "POST", "/api/unlock/passphrase/setup", `{"passphrase":"short-pass"}`, "localhost:3200", false); code != http.StatusBadRequest || !strings.Contains(body, "12 characters") {
		t.Fatalf("short passphrase: %d %s", code, body)
	}

	// Setup valid passphrase over HTTPS on LAN.
	pass := "correct-horse-battery-staple"
	if code, body, _ := f.req(false, "POST", "/api/unlock/passphrase/setup", `{"passphrase":"`+pass+`"}`, "192.168.1.20:3200", true); code != 200 {
		t.Fatalf("HTTPS passphrase setup: %d %s", code, body)
	}
	must(t, f.secrets.Set(secretGitHubToken, "ghp_passphrase_secret"))

	// Clear RAM and reboot -> locked in passphrase mode.
	must(t, os.Remove(filepath.Join(f.keyMemDir, "store_key")))
	f.boot()
	if !f.lock.Locked() || f.lock.Mode() != KeyModePassphrase {
		t.Fatalf("after reboot: locked=%t mode=%s", f.lock.Locked(), f.lock.Mode())
	}

	// Scenario 13: LAN HTTP refused when locked.
	if code, _, _ := f.req(false, "POST", "/api/unlock/passphrase", `{"passphrase":"`+pass+`"}`, "192.168.1.20:3200", false); code != http.StatusForbidden {
		t.Fatalf("LAN HTTP unlock must be 403, got %d", code)
	}

	// Scenario 12: Wrong tries -> 2 left, 1 left, then 1m, 2m, 4m, 8m, 15m, 15m.
	code, body, _ = f.req(false, "POST", "/api/unlock/passphrase", `{"passphrase":"wrong-attempt-1"}`, "localhost:3200", false)
	if code != http.StatusUnauthorized || !strings.Contains(body, "2 more tries") {
		t.Fatalf("fail 1: %d %s", code, body)
	}
	code, body, _ = f.req(false, "POST", "/api/unlock/passphrase", `{"passphrase":"wrong-attempt-2"}`, "localhost:3200", false)
	if code != http.StatusUnauthorized || !strings.Contains(body, "1 more try") {
		t.Fatalf("fail 2: %d %s", code, body)
	}

	wantWaits := []int{60, 120, 240, 480, 900, 900}
	for i, wantSec := range wantWaits {
		code, body, hdr := f.req(false, "POST", "/api/unlock/passphrase", `{"passphrase":"wrong-attempt"}`, "localhost:3200", false)
		if code != http.StatusTooManyRequests || hdr.Get("Retry-After") == "" {
			t.Fatalf("backoff step %d: got %d %s", i, code, body)
		}
		var ans struct {
			RetryAfterSeconds int `json:"retry_after_seconds"`
		}
		must(t, json.Unmarshal([]byte(body), &ans))
		if ans.RetryAfterSeconds != wantSec {
			t.Fatalf("backoff step %d: got %ds, want %ds", i, ans.RetryAfterSeconds, wantSec)
		}
		// Simulate broker restart mid-lockout on step 0: lockout MUST persist!
		if i == 0 {
			f.boot()
			code2, _, _ := f.req(false, "POST", "/api/unlock/passphrase", `{"passphrase":"`+pass+`"}`, "localhost:3200", false)
			if code2 != http.StatusTooManyRequests {
				t.Fatalf("after restart during lockout, expected 429, got %d", code2)
			}
		}
		f.now = f.now.Add(time.Duration(wantSec+1) * time.Second)
	}

	// Scenario 11: Correct passphrase after cooldown unlocks and resets attempts.
	if code, body, _ := f.req(false, "POST", "/api/unlock/passphrase", `{"passphrase":"`+pass+`"}`, "localhost:3200", false); code != 200 {
		t.Fatalf("valid passphrase unlock: %d %s", code, body)
	}
	if f.lock.Locked() {
		t.Fatal("expected unlocked")
	}
	if strings.Contains(logs.String(), pass) || strings.Contains(logs.String(), "ghp_passphrase_secret") {
		t.Fatal("secret leaked into logs")
	}
}

// Scenarios 17 & 18: Recovery code creation, incomplete code check, restore on
// a new computer (returning raw key ONLY on local Unix socket), and empty store
// preserving work/settings while clearing old secrets.
func TestLockRecoveryCodeAndEmptyStore(t *testing.T) {
	f := newLockFix(t, nil)
	rawKey, _ := secretstore.GenerateKey()
	hexKey := secretstore.FormatKeyHex(rawKey)
	code, _, _ := f.req(true, "POST", "/api/unlock", `{"key":"`+hexKey+`","source":"mac_keychain","init":true}`, "broker", false)
	if code != 200 {
		t.Fatalf("init: %d", code)
	}
	must(t, f.secrets.Set(secretGitHubToken, "ghp_recoverable"))

	// Make a recovery code once.
	code, body, _ := f.req(false, "POST", "/api/unlock/recovery/make", `{}`, "localhost:3200", false)
	if code != 200 {
		t.Fatalf("make recovery: %d %s", code, body)
	}
	var made struct {
		Code string `json:"code"`
	}
	must(t, json.Unmarshal([]byte(body), &made))
	if len(strings.ReplaceAll(made.Code, "-", "")) != 26 {
		t.Fatalf("recovery code format: %q", made.Code)
	}

	// Simulate new computer: RAM cleared, no keychain.
	must(t, os.Remove(filepath.Join(f.keyMemDir, "store_key")))
	f.boot()
	if !f.lock.Locked() {
		t.Fatal("expected locked on new computer")
	}

	// Incomplete code rejected with 400.
	if code, body, _ := f.req(false, "POST", "/api/unlock/recovery", `{"code":"ABCD-1234"}`, "localhost:3200", false); code != http.StatusBadRequest || !strings.Contains(body, "26 characters") {
		t.Fatalf("short recovery code: %d %s", code, body)
	}

	// TCP recovery must NEVER return raw key even if return_key=true.
	code, body, _ = f.req(false, "POST", "/api/unlock/recovery", `{"code":"`+made.Code+`","return_key":true}`, "localhost:3200", false)
	if code != 200 || strings.Contains(body, hexKey) {
		t.Fatalf("TCP recovery: %d %s", code, body)
	}
	got, err := f.secrets.Get(secretGitHubToken)
	if err != nil || got != "ghp_recoverable" {
		t.Fatalf("recovered secret: %q, %v", got, err)
	}

	// Local socket recovery with return_key=true returns the key so new Mac keychain can save it.
	must(t, os.Remove(filepath.Join(f.keyMemDir, "store_key")))
	f.boot()
	code, body, _ = f.req(true, "POST", "/api/unlock/recovery", `{"code":"`+made.Code+`","return_key":true}`, "broker", false)
	if code != 200 || !strings.Contains(body, hexKey) {
		t.Fatalf("local recovery should return key: %d %s", code, body)
	}

	// Scenario 18: Empty the secret store when key is lost.
	must(t, os.Remove(filepath.Join(f.keyMemDir, "store_key")))
	f.boot()
	if code, _, _ := f.req(false, "POST", "/api/unlock/empty", `{"confirm":false}`, "localhost:3200", false); code != http.StatusBadRequest {
		t.Fatalf("empty without confirm should be 400, got %d", code)
	}
	if code, body, _ := f.req(false, "POST", "/api/unlock/empty", `{"confirm":true}`, "localhost:3200", false); code != 200 {
		t.Fatalf("empty with confirm: %d %s", code, body)
	}
	if f.lock.Locked() {
		t.Fatal("empty should unlock with fresh store")
	}
	if _, err := f.secrets.Get(secretGitHubToken); err == nil {
		t.Fatal("old secret should be gone after empty")
	}
}

// Scenarios 2, 3, 6: Legacy disk install starts unlocked with on_disk=true,
// rotates master key + connector key, recovers from interrupted rotation,
// imports gh_pat_* & hand files, and immediately drops legacy 24h plain files.
func TestLockDiskUpgradeRotationFinalizeAndInterruptedRecovery(t *testing.T) {
	oldKey, _ := secretstore.GenerateKey()
	oldHex := secretstore.FormatKeyHex(oldKey)
	oldConnKey, _ := secretstore.GenerateKey()
	oldConnHex := secretstore.FormatKeyHex(oldConnKey)

	f := newLockFix(t, func(f *lockFix) {
		must(t, os.WriteFile(filepath.Join(f.secretsDir, "store_key"), []byte(oldHex+"\n"), 0o600))
		must(t, os.WriteFile(filepath.Join(f.secretsDir, "connector_encryption_key"), []byte(oldConnHex+"\n"), 0o600))
		must(t, os.WriteFile(filepath.Join(f.secretsDir, "claude_oauth_token"), []byte("sk-ant-oat01-fake-upgrade\n"), 0o600))
		must(t, os.WriteFile(filepath.Join(f.secretsDir, "gh_pat"), []byte("ghp_shared_upgrade\n"), 0o600))
		must(t, os.WriteFile(filepath.Join(f.secretsDir, "gh_pat_my-agent"), []byte("ghp_agent_upgrade\n"), 0o600))
		must(t, os.WriteFile(filepath.Join(f.secretsDir, "elevenlabs_api_key"), []byte("el_fake_upgrade\n"), 0o600))
		// Legacy pre-secretstore plain file in login volume (normally kept 24h).
		must(t, os.MkdirAll(filepath.Join(f.loginStore, "secrets"), 0o700))
		must(t, os.WriteFile(filepath.Join(f.loginStore, "secrets", "gh_pat"), []byte("ghp_legacy_plain\n"), 0o600))
	})

	// Starts unlocked from disk with on_disk=true (Scenario 3).
	if f.lock.Locked() || !f.lock.OnDisk() || f.lock.Mode() != KeyModeDisk {
		t.Fatalf("legacy start: locked=%t on_disk=%t mode=%s", f.lock.Locked(), f.lock.OnDisk(), f.lock.Mode())
	}
	ck, err := f.lock.ConnectorKey()
	if err != nil || ck != oldConnHex {
		t.Fatalf("imported connector key: %q, %v", ck, err)
	}

	// Step 4: Rotate master key + simulate crash BEFORE CommitRotation (Scenario 6).
	newKey, _ := secretstore.GenerateKey()
	newHex := secretstore.FormatKeyHex(newKey)
	if code, body, _ := f.req(true, "POST", "/api/unlock/rotate/begin", `{"key":"`+newHex+`","source":"mac_keychain"}`, "broker", false); code != 200 {
		t.Fatalf("rotate begin: %d %s", code, body)
	}
	// Simulate power loss before commit: RAM cleared, legacy store_key deleted, unlock with new key.
	must(t, os.Remove(filepath.Join(f.keyMemDir, "store_key")))
	must(t, os.Remove(filepath.Join(f.secretsDir, "store_key")))
	f.boot()
	if !f.lock.Locked() {
		t.Fatal("expected locked after simulated power loss")
	}
	if code, body, _ := f.req(true, "POST", "/api/unlock", `{"key":"`+newHex+`","source":"mac_keychain"}`, "broker", false); code != 200 {
		t.Fatalf("unlock after interrupted rotation: %d %s", code, body)
	}
	if code, body, _ := f.req(true, "POST", "/api/unlock/rotate/commit", `{"source":"mac_keychain"}`, "broker", false); code != 200 {
		t.Fatalf("rotate commit: %d %s", code, body)
	}

	// Rotate connector key.
	newConnKey, _ := secretstore.GenerateKey()
	newConnHex := secretstore.FormatKeyHex(newConnKey)
	if code, body, _ := f.req(true, "POST", "/api/unlock/connector-key", `{"key":"`+newConnHex+`"}`, "broker", false); code != 200 {
		t.Fatalf("set connector key: %d %s", code, body)
	}
	ramConn, err := os.ReadFile(f.connKeyFile)
	if err != nil || strings.TrimSpace(string(ramConn)) != newConnHex {
		t.Fatalf("RAM connector key not updated: %q %v", string(ramConn), err)
	}

	// Step 5: Finalize verifies all secrets, imports gh_pat_*, drops legacy 24h plain files immediately.
	code, body, _ := f.req(true, "POST", "/api/unlock/finalize", `{}`, "broker", false)
	if code != 200 {
		t.Fatalf("finalize: %d %s", code, body)
	}
	var fin FinalizeResult
	must(t, json.Unmarshal([]byte(body), &fin))
	if !fin.Verified || fin.DroppedOld < 1 {
		t.Fatalf("finalize result: %+v", fin)
	}
	for _, want := range []string{"claude_oauth_token", "elevenlabs_api_key", "gh_pat", "gh_pat_my-agent"} {
		if !slices.Contains(fin.HandFiles, want) {
			t.Fatalf("hand_files %v missing %q", fin.HandFiles, want)
		}
	}
	// Legacy 24h plain file in login volume MUST already be deleted!
	if _, err := os.Stat(filepath.Join(f.loginStore, "secrets", "gh_pat")); !os.IsNotExist(err) {
		t.Fatal("legacy plain file in login volume was not deleted immediately by finalize")
	}

	// Delete secrets/gh_pat_my-agent from disk; agent token MUST still work from secret store!
	must(t, os.Remove(filepath.Join(f.secretsDir, "gh_pat_my-agent")))
	_, tok, err := f.m.Code.fileToken(key.Key{Platform: key.PlatformMultica, Scope: "ws", Agent: "my-agent", Kind: key.KindIssue, TaskID: "1"}, "my-agent")
	if err != nil || tok != "ghp_agent_upgrade" {
		t.Fatalf("agent token after disk file deletion: %q, %v", tok, err)
	}
	// Keys view shows the imported agent token as kept in "store", not "file".
	kv := f.a.Keys(context.Background())
	if kv.Store.KeyMode != KeyModeMacKeychain || kv.Store.KeyTag != "Automatic" {
		t.Fatalf("store details: %+v", kv.Store)
	}
	agentRow := keyOf(t, kv, "file:gh_pat_my-agent")
	if agentRow.Kept != keptStore {
		t.Fatalf("imported agent token kept = %q, want %q", agentRow.Kept, keptStore)
	}
}

const fakeOldHex = "1111111111111111111111111111111111111111111111111111111111111111"

func upgradeFix(t *testing.T) (*lockFix, string) {
	t.Helper()
	f := newLockFix(t, func(f *lockFix) {
		must(t, os.WriteFile(filepath.Join(f.secretsDir, "store_key"), []byte(fakeOldHex+"\n"), 0o600))
		must(t, os.WriteFile(filepath.Join(f.secretsDir, "connector_encryption_key"), []byte(fakeOldHex+"\n"), 0o600))
	})
	for _, n := range []string{"claude-signin", "github-token", "mobbin-signin"} {
		must(t, f.secrets.Set(n, "fake value of "+n))
	}
	k, err := secretstore.GenerateKey()
	must(t, err)
	return f, secretstore.FormatKeyHex(k)
}

func (f *lockFix) local(method, path, body string, want int) string {
	f.t.Helper()
	code, out, _ := f.req(true, method, path, body, "broker", false)
	if code != want {
		f.t.Fatalf("%s %s = %d %s, want %d", method, path, code, out, want)
	}
	return out
}

func (f *lockFix) allSecrets() {
	f.t.Helper()
	for _, n := range []string{"claude-signin", "github-token", "mobbin-signin"} {
		if v, err := f.secrets.Get(n); err != nil || v != "fake value of "+n {
			f.t.Fatalf("%s = %q, %v", n, v, err)
		}
	}
}

func (f *lockFix) powerLoss() {
	_ = os.Remove(filepath.Join(f.keyMemDir, "store_key"))
	_ = os.Remove(f.connKeyFile)
	f.boot()
}

// The scenario "a stop in the middle": some secrets have the new key and some the old
// one. The key file is there still. The broker must start, wait, and go on.
func TestLockStopInTheMiddleOfTheRotation(t *testing.T) {
	for _, power := range []bool{true, false} {
		f, newHex := upgradeFix(t)
		f.local("POST", "/api/unlock/rotate/begin", `{"key":"`+newHex+`","source":"linux_tpm"}`, 200)
		n := 0
		f.st.RotateHook = func(string, int) error {
			if n++; n == 2 {
				panic("the computer stops")
			}
			return nil
		}
		func() {
			defer func() { _ = recover() }()
			_ = f.st.CommitRotation(f.lock.pendingRotateKey)
		}()
		if power {
			f.powerLoss()
		} else {
			f.boot() // Only the broker stopped: the memory has the old key still.
		}
		if !f.lock.Locked() || f.lock.Mode() != KeyModeLinuxTPM {
			t.Fatalf("power=%t: locked=%t mode=%s", power, f.lock.Locked(), f.lock.Mode())
		}
		f.local("POST", "/api/unlock", `{"key":"`+fakeOldHex+`","source":"linux_tpm"}`, 401)
		f.local("POST", "/api/unlock", `{"key":"`+newHex+`","source":"linux_tpm"}`, 200)
		f.allSecrets()
		if f.st.HasPendingRotation() || !f.lock.OnDisk() {
			t.Fatal("the rotation did not end, or the old files are forgotten")
		}
	}
}

// The old files stay a task for the owner until they are gone, also after a restart.
func TestLockOldKeyFilesAreNotForgotten(t *testing.T) {
	f, newHex := upgradeFix(t)
	f.local("POST", "/api/unlock/rotate/begin", `{"key":"`+newHex+`","source":"mac_keychain"}`, 200)
	f.local("POST", "/api/unlock/rotate/commit", `{"source":"mac_keychain"}`, 200)
	for _, restart := range []func(){f.boot, f.powerLoss} {
		restart()
		if f.lock.Locked() {
			f.local("POST", "/api/unlock", `{"key":"`+newHex+`","source":"mac_keychain"}`, 200)
		}
		if v := f.lock.View(true, nil); !v.OnDisk || v.Mode != KeyModeMacKeychain {
			t.Fatalf("view = %+v", v)
		}
	}
	f.local("POST", "/api/unlock/finalize", "{}", 200)
	for _, n := range f.lock.PlainKeyFiles() {
		must(t, os.Remove(filepath.Join(f.secretsDir, n)))
	}
	if f.lock.OnDisk() {
		t.Fatal("on disk after the files are gone")
	}
	f.allSecrets()
}

// A full disk in the middle: the store stays open, and nothing asks for a third key.
func TestLockRotationFaultKeepsTheNewKey(t *testing.T) {
	f, newHex := upgradeFix(t)
	f.local("POST", "/api/unlock/rotate/begin", `{"key":"`+newHex+`","source":"mac_keychain"}`, 200)
	f.st.RotateHook = func(string, int) error { return os.ErrPermission }
	f.local("POST", "/api/unlock/rotate/commit", `{"source":"mac_keychain"}`, 500)
	if f.lock.Mode() != KeyModeMacKeychain {
		t.Fatalf("mode = %s: the next try would replace the only key", f.lock.Mode())
	}
	f.allSecrets()
	f.local("POST", "/api/unlock/finalize", "{}", 500)
	f.st.RotateHook = nil
	f.local("POST", "/api/unlock/finalize", "{}", 200)
	if f.st.HasPendingRotation() {
		t.Fatal("the rotation did not end")
	}
	f.powerLoss()
	f.local("POST", "/api/unlock", `{"key":"`+newHex+`","source":"mac_keychain"}`, 200)
	f.allSecrets()
}

// The move to a passphrase stopped before it changed a secret, and only the broker
// started again. The file with the wrapped key must not lock the store later.
func TestLockPassphraseMoveThatDidNotStart(t *testing.T) {
	quickPassphrases(t)
	f, _ := upgradeFix(t)
	other, err := secretstore.GenerateKey()
	must(t, err)
	blob, err := secretstore.WrapWithPassphrase(other, "a fake passphrase")
	must(t, err)
	must(t, f.st.BeginRotationWithKey(other))
	must(t, os.WriteFile(filepath.Join(f.storeDir, passphraseFileName), blob, 0o600))
	f.boot()
	f.allSecrets()
	f.powerLoss()
	if f.lock.Locked() {
		t.Fatal("locked with a passphrase that opens nothing")
	}
	f.allSecrets()
}

// Many requests at the same time do not get more tries than one after the other.
func TestLockTriesAtTheSameTime(t *testing.T) {
	quickPassphrases(t)
	f := newLockFix(t, nil)
	must(t, f.lock.SetupPassphrase("a fake passphrase"))
	f.powerLoss()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { _ = f.lock.UnlockWithPassphrase("a wrong passphrase") })
	}
	wg.Wait()
	if n := f.lock.attempts.Fails; n != unlockFailLimit {
		t.Fatalf("%d tries counted, want %d", n, unlockFailLimit)
	}
}

// A recovery code in the portal, or an empty store: the unlock service saves the key.
func TestLockTheComputerSavesTheKey(t *testing.T) {
	f, newHex := upgradeFix(t)
	f.local("GET", "/api/unlock/key", "", 409) // The key on the disk moves with a new key.
	f.local("POST", "/api/unlock/rotate/begin", `{"key":"`+newHex+`","source":"mac_keychain"}`, 200)
	f.local("POST", "/api/unlock/rotate/commit", `{"source":"mac_keychain"}`, 200)
	code, _, err := f.lock.MakeRecoveryCode()
	must(t, err)
	f.powerLoss()
	if st, body, _ := f.req(false, "POST", "/api/unlock/recovery", `{"code":"`+code+`","return_key":true}`, "localhost", false); strings.Contains(body, newHex) {
		t.Fatalf("the portal got the key: %d", st)
	}
	_, err = f.lock.UnlockWithRecoveryCode(code)
	must(t, err)
	if v := f.lock.View(true, nil); !v.HostSave {
		t.Fatalf("view = %+v", v)
	}
	if st, _, _ := f.req(false, "GET", "/api/unlock/key", "", "localhost", false); st == 200 {
		t.Fatal("the portal can read the key")
	}
	if got := f.local("GET", "/api/unlock/key", "", 200); !strings.Contains(got, newHex) {
		t.Fatal("not the key of the store")
	}
	f.local("POST", "/api/unlock", `{"key":"`+newHex+`","source":"linux_tpm"}`, 200)
	if v := f.lock.View(true, nil); v.HostSave || v.Mode != KeyModeLinuxTPM || !v.HasRecovery {
		t.Fatalf("after the save: %+v", v)
	}

	f.powerLoss()
	must(t, f.lock.EmptyStore())
	if v := f.lock.View(true, nil); !v.HostSave || v.Mode != KeyModeEphemeral {
		t.Fatalf("after empty: %+v", v)
	}
	// The connector starts with empty data: its old rows have the lost key.
	order, err := os.ReadFile(filepath.Join(filepath.Dir(f.connKeyFile), connectorResetName))
	if err != nil || len(bytes.TrimSpace(order)) == 0 {
		t.Fatalf("no order to reset the connector: %v", err)
	}
	var ans struct{ Key string }
	must(t, json.Unmarshal([]byte(f.local("GET", "/api/unlock/key", "", 200)), &ans))
	f.local("POST", "/api/unlock", `{"key":"`+ans.Key+`","source":"mac_keychain"}`, 200)
	must(t, f.secrets.Set("github-token", "a new fake token"))
	f.powerLoss()
	f.local("POST", "/api/unlock", `{"key":"`+ans.Key+`","source":"mac_keychain"}`, 200)
	if v, err := f.secrets.Get("github-token"); err != nil || v != "a new fake token" {
		t.Fatalf("after the restart: %q, %v", v, err)
	}
}

// The store keeps the new key of the connector before the data gets it.
func TestLockConnectorKeyRotation(t *testing.T) {
	f, _ := upgradeFix(t)
	next := f.local("POST", "/api/unlock/connector-key/next", "", 200)
	f.powerLoss()
	if again := f.local("POST", "/api/unlock/connector-key/next", "", 200); again != next {
		t.Fatal("a different key after a stop: the data with the first one is lost")
	}
	if old := f.local("GET", "/api/unlock/connector-key", "", 200); !strings.Contains(old, fakeOldHex) {
		t.Fatal("the old key is gone before the rotation ends")
	}
	f.local("POST", "/api/unlock/connector-key", next, 200)
	if now := f.local("GET", "/api/unlock/connector-key", "", 200); now != next {
		t.Fatal("not the new key")
	}
	if again := f.local("POST", "/api/unlock/connector-key/next", "", 200); again == next {
		t.Fatal("the key of the last rotation came again")
	}
}
