package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
)

// Custody modes for the master key of the secret store.
const (
	KeyModeMacKeychain = "mac_keychain"
	KeyModeLinuxTPM    = "linux_tpm"
	KeyModePassphrase  = "passphrase"
	KeyModeDisk        = "disk"
	KeyModeNeedsSetup  = "needs_setup"
	KeyModeEphemeral   = "ephemeral"
	KeyModeUnencrypted = "unencrypted"
)

// Host unlock error codes reported by the host unlock service.
const (
	HostErrKeychainRefused = "keychain_refused"
	HostErrKeychainMissing = "keychain_missing"
	HostErrTPMFailed       = "tpm_failed"
)

const (
	unlockWaitTimeout   = 60 * time.Second
	unlockFailLimit     = 3
	unlockBaseBackoff   = time.Minute
	unlockMaxBackoff    = 15 * time.Minute
	custodyFileName     = ".custody.json"
	passphraseFileName  = ".key.age"
	recoveryFileName    = ".recovery.age"
	ramStoreKeyFileName = "store_key"
	// connectorKeyDiskFile is the key file of an installation from before the move.
	connectorKeyDiskFile = "connector_encryption_key"
	// connectorResetName is next to the RAM key of the connector (compose.yml).
	connectorResetName = "reset"
)

// Lock errors returned by LockService methods.
var (
	ErrAlreadyUnlocked = errors.New("the secret store is already unlocked")
	ErrStoreLocked     = errors.New("the secret store is locked")
	ErrNoPassphrase    = errors.New("this installation has no passphrase")
	ErrNoRecoveryCode  = errors.New("this installation has no recovery code")
	ErrBadRecoveryCode = errors.New("This code is not complete. It has 26 characters.")
	ErrPassphraseShort = errors.New("Use 12 characters or more.")
)

// UnlockWrongError reports a wrong passphrase or recovery code with how many
// attempts remain before the wait begins.
type UnlockWrongError struct {
	Kind         string // "passphrase" or "recovery"
	AttemptsLeft int
}

func (e *UnlockWrongError) Error() string {
	what := "passphrase"
	if e.Kind == "recovery" {
		what = "recovery code"
	}
	if e.AttemptsLeft == 1 {
		return "This " + what + " is not correct. 1 more try before a wait."
	}
	return fmt.Sprintf("This %s is not correct. %d more tries before a wait.", what, e.AttemptsLeft)
}

// UnlockCooldownError reports that wrong attempts triggered a rate-limit wait.
type UnlockCooldownError struct {
	RetryAfter time.Duration
}

func (e *UnlockCooldownError) Seconds() int {
	s := int(e.RetryAfter.Round(time.Second) / time.Second)
	if s < 1 {
		return 1
	}
	return s
}

func (e *UnlockCooldownError) Error() string {
	s := e.Seconds()
	if s == 1 {
		return "Too many wrong tries. Try again in 1 second."
	}
	return fmt.Sprintf("Too many wrong tries. Try again in %d seconds.", s)
}

// custodyMeta is stored in <StoreDir>/.custody.json (0600, contains no secrets).
type custodyMeta struct {
	Mode string `json:"mode"`
	// RotateTo is the new place of the key while a rotation runs. After a power
	// loss in the middle, the key must come from there.
	RotateTo string `json:"rotate_to,omitempty"`
	// HostSave: the owner typed the recovery code in the portal, so the secure
	// storage of this computer does not have the key yet.
	HostSave       bool       `json:"host_save,omitempty"`
	RecoveryAt     *time.Time `json:"recovery_at,omitempty"`
	RecoveryRemind bool       `json:"recovery_remind,omitempty"`
}

// unlockAttempts is stored in AttemptsFile (/work/home/.settings/unlock-attempts.json)
// so brute-force lockouts survive broker restarts.
type unlockAttempts struct {
	Fails               int       `json:"fails,omitempty"`
	LockedUntil         time.Time `json:"locked_until,omitzero"`
	RecoveryFails       int       `json:"recovery_fails,omitempty"`
	RecoveryLockedUntil time.Time `json:"recovery_locked_until,omitzero"`
}

// LockWait is a task queued while the broker is locked.
type LockWait struct {
	KeyID   string    `json:"key_id"`
	Key     key.Key   `json:"key"`
	Program string    `json:"program"`
	Since   time.Time `json:"since"`
}

// LockWaitView is a waiting task shown on the locked portal screen.
type LockWaitView struct {
	KeyID   string    `json:"key_id"`
	Program string    `json:"program"`
	Label   Label     `json:"label"`
	Since   time.Time `json:"since"`
}

// LockView is the lock state exposed to the portal and CLI.
type LockView struct {
	Locked     bool   `json:"locked"`
	NeedsSetup bool   `json:"needs_setup,omitempty"`
	Mode       string `json:"mode"`
	// OnDisk: a file with an old or a current key is still in secrets/.
	OnDisk bool `json:"on_disk,omitempty"`
	// HostSave: the unlock service must save the key on this computer.
	HostSave          bool           `json:"host_save,omitempty"`
	Since             *time.Time     `json:"since,omitempty"`
	TimedOut          bool           `json:"timed_out,omitempty"`
	HostError         string         `json:"host_error,omitempty"`
	HostErrorDetail   string         `json:"host_error_detail,omitempty"`
	CanTypeSecret     bool           `json:"can_type_secret"`
	HasRecovery       bool           `json:"has_recovery,omitempty"`
	RecoveryAt        *time.Time     `json:"recovery_at,omitempty"`
	RecoveryRemind    bool           `json:"recovery_remind,omitempty"`
	AttemptsLeft      int            `json:"attempts_left,omitempty"`
	RetryAfterSeconds int            `json:"retry_after_seconds,omitempty"`
	Command           string         `json:"command,omitempty"`
	SetupCommand      string         `json:"setup_command,omitempty"`
	Waits             []LockWaitView `json:"waits"`
}

// FinalizeResult summarizes Step 5 after migration verification.
type FinalizeResult struct {
	Verified   bool     `json:"verified"`
	DroppedOld int      `json:"dropped_old"`
	HandFiles  []string `json:"hand_files"`
}

// LockService manages the master key lifecycle of the built-in secret store:
// RAM-only tmpfs storage across broker restarts, host keychain/TPM unlock,
// passphrase unlock with persistent brute-force backoff, recovery codes,
// empty-store recovery, and task queuing while locked.
type LockService struct {
	Builtin          *secretstore.Builtin
	Secrets          *Secrets
	Logins           *LoginService
	KeyFile          string // legacy disk file: <secrets>/store_key
	KeyMemDir        string // tmpfs noswap dir: /run/gc-keys (empty in legacy tests)
	ConnectorKeyFile string // tmpfs noswap file: /run/gc-connector/encryption_key
	SecretsDir       string // <secrets> dir (for importing connector_encryption_key & hand files)
	LoginStore       string // login volume dir (for TakeOldSecrets)
	Managed          map[string]bool
	AttemptsFile     string // persistent brute-force lockout file
	Platforms        *Platforms
	Commands         Commands
	Now              func() time.Time
	// OnUnlock runs once whenever the store becomes unlocked (may be nil).
	OnUnlock func()
	// OnEmpty runs after the owner empties the secret store (may be nil).
	OnEmpty func()

	// tryMu lets one passphrase or code be tried at a time. Without it, requests
	// at the same time all pass the limit of tries before the first one counts.
	tryMu            sync.Mutex
	ownMu            sync.Mutex // one new key at a time (ownKey)
	mu               sync.Mutex
	meta             custodyMeta
	attemptsLoaded   bool
	attempts         unlockAttempts
	since            time.Time
	hostError        string
	hostErrorDetail  string
	waits            map[string]LockWait
	pendingRotateKey []byte
}

func (l *LockService) now() time.Time {
	if l != nil && l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func (l *LockService) storeDir() string {
	if l.Builtin != nil {
		return l.Builtin.Dir
	}
	return ""
}

func (l *LockService) ramKeyPath() string {
	if l.KeyMemDir == "" {
		return ""
	}
	return filepath.Join(l.KeyMemDir, ramStoreKeyFileName)
}

func (l *LockService) custodyPath() string {
	return filepath.Join(l.storeDir(), custodyFileName)
}

func (l *LockService) passphrasePath() string {
	return filepath.Join(l.storeDir(), passphraseFileName)
}

func (l *LockService) recoveryPath() string {
	return filepath.Join(l.storeDir(), recoveryFileName)
}

func fileExistsNonEmpty(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Size() > 0
}

// plainLeft reports whether secrets/ still has a file with a key: the files are the
// truth, also after a restart in the middle of the move.
func (l *LockService) plainLeft() bool {
	return len(l.PlainKeyFiles()) > 0
}

// PlainKeyFiles gives the names of the key files that are still in secrets/.
func (l *LockService) PlainKeyFiles() []string {
	if l == nil {
		return nil
	}
	var out []string
	if l.SecretsDir != "" && fileExistsNonEmpty(filepath.Join(l.SecretsDir, connectorKeyDiskFile)) {
		out = append(out, connectorKeyDiskFile)
	}
	if fileExistsNonEmpty(l.KeyFile) {
		out = append(out, filepath.Base(l.KeyFile))
	}
	return out
}

func hostMode(mode string) bool { return mode == KeyModeMacKeychain || mode == KeyModeLinuxTPM }

// Init opens or locks the built-in secret store at broker startup.
// Order of precedence:
//  1. RAM key file (<KeyMemDir>/store_key) — keeps broker unlocked across broker restarts/updates.
//  2. Passphrase wrapped key (.key.age) — start locked waiting for passphrase.
//  3. Host-managed custody (mac_keychain / linux_tpm with !on_disk) — start locked waiting for host unlock service.
//  4. Legacy disk key file (secrets/store_key) — unlock from disk with on_disk=true and mirror into RAM.
//  5. Existing encrypted data / pending rotation / .recovery.age with no key — start locked.
//  6. Fresh empty store with KeyMemDir configured — start locked in needs_setup mode.
//  7. Fresh empty store with no KeyMemDir (legacy tests) — unencrypted fallback.
func (l *LockService) Init() error {
	l.mu.Lock()
	if l.waits == nil {
		l.waits = map[string]LockWait{}
	}
	l.loadMetaLocked()
	l.loadAttemptsLocked()

	hasPassphrase := fileExistsNonEmpty(l.passphrasePath())
	hasRecovery := fileExistsNonEmpty(l.recoveryPath())
	hasDiskKey := fileExistsNonEmpty(l.KeyFile)

	// 1. RAM tmpfs key: survives broker updates/restarts without re-unlocking.
	if ramPath := l.ramKeyPath(); fileExistsNonEmpty(ramPath) {
		raw, err := os.ReadFile(ramPath)
		if err == nil {
			if k, perr := secretstore.ParseKeyHex(string(raw)); perr == nil {
				if uerr := l.openWith(k); uerr == nil {
					if l.meta.Mode == "" || l.meta.Mode == KeyModeNeedsSetup {
						switch {
						case hasPassphrase:
							l.meta.Mode = KeyModePassphrase
						case hasDiskKey:
							l.meta.Mode = KeyModeDisk
						default:
							l.meta.Mode = KeyModeMacKeychain
						}
					}
					if hasPassphrase && l.meta.Mode != KeyModePassphrase && !hostMode(l.meta.Mode) {
						// The move to a passphrase stopped before it changed a secret: the
						// old key opens all. So the file wraps a key that nothing uses.
						_ = os.Remove(l.passphrasePath())
					}
					l.meta.RotateTo = ""
					_ = l.Builtin.EnsureKeyCheck()
					l.saveMetaLocked()
					l.finishUnlockStartupLocked()
					l.mu.Unlock()
					l.runPostUnlock()
					return nil
				}
			}
		}
		// Corrupt or mismatched RAM file — remove it and fall through to normal unlock.
		_ = os.Remove(ramPath)
	}

	// 2. Passphrase wrapped key on disk: start locked in passphrase mode.
	if hasPassphrase {
		l.Builtin.Locked = true
		l.Builtin.Key = nil
		l.meta.Mode = KeyModePassphrase
		l.since = l.now().UTC()
		l.saveMetaLocked()
		l.mu.Unlock()
		log.Printf("secret store: locked (passphrase)")
		return nil
	}

	// 3. Host-managed key (macOS Keychain or Linux TPM) after migration off disk.
	// A key file that is still there has the old key, which opens nothing.
	if hostMode(l.meta.Mode) {
		l.Builtin.Locked = true
		l.Builtin.Key = nil
		l.since = l.now().UTC()
		l.mu.Unlock()
		log.Printf("secret store: locked (waiting for %s)", l.meta.Mode)
		return nil
	}

	// 4. Legacy disk key file (secrets/store_key).
	if hasDiskKey {
		k, err := secretstore.ReadKey(l.KeyFile)
		if err != nil {
			l.mu.Unlock()
			return err
		}
		err = l.openWith(k)
		if errors.Is(err, secretstore.ErrNoKey) {
			// The computer stopped in the middle of a rotation: some secrets have the
			// new key, which is in the secure storage. Start locked. An error here
			// would keep the broker down, and then nothing could give it the key.
			l.Builtin.Locked = true
			l.Builtin.Key = nil
			l.meta.Mode = l.meta.RotateTo
			if !hostMode(l.meta.Mode) {
				l.meta.Mode = KeyModeMacKeychain
			}
			l.since = l.now().UTC()
			l.saveMetaLocked()
			l.mu.Unlock()
			log.Printf("secret store: locked (the key file does not open it, waiting for %s)", l.Mode())
			return nil
		}
		if err != nil {
			l.mu.Unlock()
			return err
		}
		l.meta.Mode = KeyModeDisk
		l.meta.RotateTo = ""
		_ = l.Builtin.EnsureKeyCheck()
		l.writeRAMKeyLocked(k)
		l.saveMetaLocked()
		l.finishUnlockStartupLocked()
		l.mu.Unlock()
		l.runPostUnlock()
		return nil
	}

	// 5. Existing encrypted data or recovery file without a key: start locked.
	if l.Builtin.HasEncryptedData() || l.Builtin.HasPendingRotation() || hasRecovery {
		l.Builtin.Locked = true
		l.Builtin.Key = nil
		if l.meta.Mode == "" || l.meta.Mode == KeyModeNeedsSetup || l.meta.Mode == KeyModeDisk {
			l.meta.Mode = KeyModeMacKeychain
		}
		l.since = l.now().UTC()
		l.saveMetaLocked()
		l.mu.Unlock()
		log.Printf("secret store: locked (encrypted data present, waiting for key)")
		return nil
	}

	// 6. Fresh GC-8 installation with RAM key dir configured: wait for host setup or passphrase.
	if l.KeyMemDir != "" {
		l.Builtin.Locked = true
		l.Builtin.Key = nil
		l.meta.Mode = KeyModeNeedsSetup
		l.since = l.now().UTC()
		l.saveMetaLocked()
		l.mu.Unlock()
		log.Printf("secret store: locked (waiting for first-time key setup)")
		return nil
	}

	// 7. Legacy unencrypted fallback when no KeyMemDir and no key file (unit tests).
	l.Builtin.Locked = false
	l.Builtin.Key = nil
	l.meta.Mode = KeyModeUnencrypted
	l.mu.Unlock()
	log.Printf("secret store: the key file %s is not there, so the secrets are NOT encrypted. The command update of Groundcrew makes the file.", l.KeyFile)
	return nil
}

// finishUnlockStartupLocked takes old secrets (if any), seals any unencrypted
// files, reloads Secrets cache, and prepares connector key in RAM. l.mu is held.
func (l *LockService) finishUnlockStartupLocked() {
	if l.LoginStore != "" {
		took, err := TakeOldSecrets(l.Builtin, l.LoginStore, l.Managed)
		if err != nil {
			log.Printf("secret store: not all secrets of the older version were taken: %v", err)
		}
		if len(took) > 0 {
			log.Printf("secret store: took from the files of the older version: %s", strings.Join(took, ", "))
		}
		_, _, _ = l.Builtin.OldSince(len(took) > 0)
	}
	if n, err := l.Builtin.Seal(); err != nil {
		log.Printf("secret store: not all secrets were encrypted: %v", err)
	} else if n > 0 {
		log.Printf("secret store: encrypted %d secret(s) that were not encrypted", n)
	}
	if l.Secrets != nil {
		l.Secrets.Reload()
	}
	l.ensureConnectorKeyLocked()
}

// runPostUnlock executes deferred unlock hooks and wakes queued tasks without
// holding l.mu.
func (l *LockService) runPostUnlock() {
	l.mu.Lock()
	waits := make([]LockWait, 0, len(l.waits))
	for _, w := range l.waits {
		waits = append(waits, w)
	}
	l.waits = map[string]LockWait{}
	onUnlock := l.OnUnlock
	l.mu.Unlock()

	if onUnlock != nil {
		onUnlock()
	}
	if len(waits) == 0 || l.Platforms == nil {
		return
	}
	sort.Slice(waits, func(i, j int) bool { return waits[i].Since.Before(waits[j].Since) })
	go func() {
		for _, w := range waits {
			if !l.Platforms.Can(w.Key, adapter.CapWake) {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			ev := WakeEvent{
				ID:   wakeEventID(adapter.BrokerUnlocked, w.Key.ID(), w.Program, w.Since.UTC().Format(time.RFC3339Nano)),
				Type: adapter.BrokerUnlocked,
				Text: adapter.LockWakeIntro + "Continue this task.",
			}
			if err := l.Platforms.Of(w.Key).Wake(ctx, w.Key, ev); err != nil {
				log.Printf("lock: wake key %s after unlock: %v", w.KeyID, err)
			}
			cancel()
		}
	}()
}

// Locked reports whether the secret store is currently locked.
func (l *LockService) Locked() bool {
	if l == nil || l.Builtin == nil {
		return false
	}
	return l.Builtin.IsLocked()
}

// NeedsSetup reports whether the installation needs first-time key setup.
func (l *LockService) NeedsSetup() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Locked() && l.meta.Mode == KeyModeNeedsSetup
}

// OnDisk reports whether a key file is still in secrets/.
func (l *LockService) OnDisk() bool {
	return l != nil && l.plainLeft()
}

// openWith unlocks the store with k. A fault after k opened everything (for example a
// full disk while an interrupted rotation goes on) does not keep the store locked: the
// next unlock or Finalize does the rest.
func (l *LockService) openWith(k []byte) error {
	err := l.Builtin.Unlock(k)
	if err != nil && bytes.Equal(l.Builtin.KeyCopy(), k) {
		log.Printf("secret store: open, but a step after it failed: %v", err)
		return nil
	}
	return err
}

// HostKey gives the key of the open store to the unlock service of this computer,
// which saves it in the secure storage. Only the local socket can call it.
func (l *LockService) HostKey() (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.Builtin.IsLocked() {
		return "", ErrStoreLocked
	}
	k := l.Builtin.KeyCopy()
	if len(k) != secretstore.KeyBytes || (!hostMode(l.meta.Mode) && l.meta.Mode != KeyModeEphemeral) {
		return "", errors.New("the key of this store does not belong in the secure storage of this computer")
	}
	return secretstore.FormatKeyHex(k), nil
}

// Mode returns the current key custody mode.
func (l *LockService) Mode() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.meta.Mode
}

// Wait records that task k tried to run while the broker was locked.
// Returns true if k was already queued and supports async wake (so the caller
// should cancel duplicate refused runs).
func (l *LockService) Wait(k key.Key, prog string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waits == nil {
		l.waits = map[string]LockWait{}
	}
	if _, ok := l.waits[k.ID()]; ok {
		return l.Platforms != nil && l.Platforms.Can(k, adapter.CapWake)
	}
	if k.Validate() == nil {
		l.waits[k.ID()] = LockWait{KeyID: k.ID(), Key: k, Program: prog, Since: l.now().UTC()}
	}
	return false
}

// ReportHostStatus records the latest error (or clearance) from the host
// unlock service (e.g. keychain_refused).
func (l *LockService) ReportHostStatus(code, detail string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch code {
	case "", HostErrKeychainRefused, HostErrKeychainMissing, HostErrTPMFailed:
		l.hostError = code
	default:
		l.hostError = HostErrKeychainRefused
	}
	l.hostErrorDetail = safetext.Cut(safetext.Secrets(strings.TrimSpace(detail)), 200)
}

// UnlockWithKey unlocks (or initializes when init=true on an empty store) the
// built-in store with a raw 32-byte key supplied by the host unlock service
// over the local Unix socket.
func (l *LockService) UnlockWithKey(rawKey []byte, source string, initNew bool) error {
	if l == nil || l.Builtin == nil {
		return errors.New("lock service is not configured")
	}
	if len(rawKey) != 32 {
		return errors.New("key must be 32 bytes")
	}
	switch source {
	case "", KeyModeMacKeychain, KeyModeLinuxTPM, KeyModePassphrase:
	default:
		return fmt.Errorf("unknown key source %q", source)
	}

	l.mu.Lock()
	wasLocked := l.Builtin.IsLocked()
	if !wasLocked {
		// Idempotent: if the same key is sent again while already unlocked, succeed.
		cur := l.Builtin.KeyCopy()
		if len(cur) == 32 && bytes.Equal(cur, rawKey) {
			// The secure storage of this computer has the key now.
			l.hostError, l.hostErrorDetail = "", ""
			if hostMode(source) && (hostMode(l.meta.Mode) || l.meta.Mode == KeyModeEphemeral) {
				l.meta.Mode, l.meta.HostSave = source, false
				l.saveMetaLocked()
			}
			l.mu.Unlock()
			return nil
		}
		l.mu.Unlock()
		return ErrAlreadyUnlocked
	}
	if initNew && (l.Builtin.HasEncryptedData() || l.Builtin.HasPendingRotation()) {
		// Don't silently overwrite existing encrypted data with initNew; try normal Unlock.
		initNew = false
	}
	if initNew {
		if err := l.Builtin.Reset(rawKey); err != nil {
			l.mu.Unlock()
			return err
		}
	} else {
		if err := l.openWith(rawKey); err != nil {
			l.mu.Unlock()
			return err
		}
		_ = l.Builtin.EnsureKeyCheck()
	}
	if source != "" {
		l.meta.Mode = source
	} else if l.meta.Mode == "" || l.meta.Mode == KeyModeNeedsSetup {
		l.meta.Mode = KeyModeMacKeychain
	}
	l.meta.RotateTo, l.meta.HostSave = "", false
	if initNew && l.meta.RecoveryAt == nil {
		l.meta.RecoveryRemind = true
	}
	l.hostError, l.hostErrorDetail = "", ""
	l.since = time.Time{}
	l.resetAttemptsLocked()
	l.saveMetaLocked()
	l.writeRAMKeyLocked(rawKey)
	l.finishUnlockStartupLocked()
	l.mu.Unlock()

	log.Printf("secret store: unlocked (%s)", l.Mode())
	l.runPostUnlock()
	return nil
}

// UnlockWithPassphrase unlocks the store using the age-wrapped .key.age file
// and enforces persistent 3-fail exponential backoff (1m .. 15m).
func (l *LockService) UnlockWithPassphrase(passphrase string) error {
	l.tryMu.Lock()
	defer l.tryMu.Unlock()
	l.mu.Lock()
	if !l.Builtin.IsLocked() {
		l.mu.Unlock()
		return nil
	}
	l.loadAttemptsLocked()
	now := l.now()
	if now.Before(l.attempts.LockedUntil) {
		wait := l.attempts.LockedUntil.Sub(now)
		l.mu.Unlock()
		return &UnlockCooldownError{RetryAfter: wait}
	}
	blob, err := os.ReadFile(l.passphrasePath())
	if err != nil {
		l.mu.Unlock()
		if errors.Is(err, fs.ErrNotExist) {
			return ErrNoPassphrase
		}
		return err
	}
	l.mu.Unlock()

	// scrypt decryption can take ~100-300ms; run outside l.mu.
	k, err := secretstore.UnwrapWithPassphrase(blob, passphrase)

	l.mu.Lock()
	if err != nil {
		errOut := l.recordFailLocked(false)
		l.mu.Unlock()
		return errOut
	}
	if !l.Builtin.IsLocked() {
		l.mu.Unlock()
		return nil
	}
	if err := l.openWith(k); err != nil {
		errOut := l.recordFailLocked(false)
		l.mu.Unlock()
		return errOut
	}
	_ = l.Builtin.EnsureKeyCheck()
	l.meta.Mode, l.meta.RotateTo = KeyModePassphrase, ""
	l.hostError, l.hostErrorDetail = "", ""
	l.since = time.Time{}
	l.resetAttemptsLocked()
	l.saveMetaLocked()
	l.writeRAMKeyLocked(k)
	l.finishUnlockStartupLocked()
	l.mu.Unlock()

	log.Printf("secret store: unlocked (passphrase)")
	l.runPostUnlock()
	return nil
}

// SetupPassphrase creates or rotates to a passphrase-protected master key.
// Allowed when needs_setup (first-time install without host secure storage) or
// when the open store has its key on the disk or only in memory.
func (l *LockService) SetupPassphrase(passphrase string) error {
	if err := secretstore.ValidatePassphrase(passphrase); err != nil {
		return ErrPassphraseShort
	}
	newKey, err := secretstore.GenerateKey()
	if err != nil {
		return err
	}
	wrapped, err := secretstore.WrapWithPassphrase(newKey, passphrase)
	if err != nil {
		return err
	}

	l.mu.Lock()
	wasLocked := l.Builtin.IsLocked()
	switch {
	case wasLocked && l.meta.Mode == KeyModeNeedsSetup:
		// First the wrapped key: a store whose key nobody has cannot be opened.
		if err := filestore.Write(l.passphrasePath(), wrapped); err != nil {
			l.mu.Unlock()
			return err
		}
		if err := l.Builtin.Reset(newKey); err != nil {
			l.mu.Unlock()
			return err
		}
		l.meta.Mode = KeyModePassphrase
		if l.meta.RecoveryAt == nil {
			l.meta.RecoveryRemind = true
		}
		l.since = time.Time{}
		l.hostError, l.hostErrorDetail = "", ""
		l.resetAttemptsLocked()
		l.saveMetaLocked()
		l.writeRAMKeyLocked(newKey)
		l.finishUnlockStartupLocked()
		l.mu.Unlock()
		log.Printf("secret store: initialized with passphrase")
		l.runPostUnlock()
		return nil

	case !wasLocked && (l.meta.Mode == KeyModeEphemeral || l.meta.Mode == KeyModeDisk || l.meta.Mode == KeyModeUnencrypted):
		// Rotate existing store to newKey wrapped in .key.age.
		if err := l.Builtin.BeginRotationWithKey(newKey); err != nil {
			l.mu.Unlock()
			return err
		}
		if err := l.Builtin.VerifyAll(); err != nil {
			_ = l.Builtin.AbortRotation()
			l.mu.Unlock()
			return err
		}
		if err := filestore.Write(l.passphrasePath(), wrapped); err != nil {
			_ = l.Builtin.AbortRotation()
			l.mu.Unlock()
			return err
		}
		// The store uses the new key from here on, also after a fault in the middle. So
		// the record below is correct in the two cases.
		commitErr := l.Builtin.CommitRotation(newKey)
		if commitErr != nil && !bytes.Equal(l.Builtin.KeyCopy(), newKey) {
			_ = os.Remove(l.passphrasePath())
			l.mu.Unlock()
			return commitErr
		}
		// Master key changed: any old recovery blob is no longer valid.
		_ = os.Remove(l.recoveryPath())
		l.meta.RecoveryAt = nil
		l.meta.RecoveryRemind = true
		// The record before the RAM key: with the two in the other sequence, a stop
		// between them leaves a new key that the next start takes for the old one.
		l.meta.Mode, l.meta.RotateTo = KeyModePassphrase, ""
		l.saveMetaLocked()
		l.writeRAMKeyLocked(newKey)
		if l.Secrets != nil {
			l.Secrets.Reload()
		}
		l.ensureConnectorKeyLocked()
		l.mu.Unlock()
		log.Printf("secret store: rotated to passphrase")
		return commitErr

	default:
		l.mu.Unlock()
		return errors.New("passphrase setup is not available in the current state")
	}
}

// MakeRecoveryCode creates a new 26-character recovery code wrapping the active
// master key, saves .recovery.age, and returns the formatted code once.
func (l *LockService) MakeRecoveryCode() (code string, createdAt time.Time, err error) {
	l.mu.Lock()
	if l.Builtin.IsLocked() {
		l.mu.Unlock()
		return "", time.Time{}, ErrStoreLocked
	}
	curKey := l.Builtin.KeyCopy()
	l.mu.Unlock()
	if len(curKey) != 32 {
		return "", time.Time{}, errors.New("the secret store has no encryption key")
	}

	code, err = secretstore.GenerateRecoveryCode()
	if err != nil {
		return "", time.Time{}, err
	}
	blob, err := secretstore.WrapWithRecoveryCode(curKey, code)
	if err != nil {
		return "", time.Time{}, err
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := filestore.Write(l.recoveryPath(), blob); err != nil {
		return "", time.Time{}, err
	}
	now := l.now().UTC().Truncate(time.Second)
	l.meta.RecoveryAt = &now
	l.meta.RecoveryRemind = false
	l.saveMetaLocked()
	log.Printf("secret store: created a new recovery code")
	return code, now, nil
}

// DismissRecoveryRemind hides the one-time recovery code reminder on Now.
func (l *LockService) DismissRecoveryRemind() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.meta.RecoveryRemind = false
	l.saveMetaLocked()
}

// UnlockWithRecoveryCode unlocks the store using .recovery.age and returns the
// recovered 32-byte key (callers must ONLY expose it on the local Unix socket).
func (l *LockService) UnlockWithRecoveryCode(code string) ([]byte, error) {
	l.tryMu.Lock()
	defer l.tryMu.Unlock()
	if _, err := secretstore.NormalizeRecoveryCode(code); err != nil {
		return nil, ErrBadRecoveryCode
	}
	l.mu.Lock()
	l.loadAttemptsLocked()
	now := l.now()
	if now.Before(l.attempts.RecoveryLockedUntil) {
		wait := l.attempts.RecoveryLockedUntil.Sub(now)
		l.mu.Unlock()
		return nil, &UnlockCooldownError{RetryAfter: wait}
	}
	blob, err := os.ReadFile(l.recoveryPath())
	if err != nil {
		l.mu.Unlock()
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrNoRecoveryCode
		}
		return nil, err
	}
	l.mu.Unlock()

	k, err := secretstore.UnwrapWithRecoveryCode(blob, code)

	l.mu.Lock()
	if err != nil {
		errOut := l.recordFailLocked(true)
		l.mu.Unlock()
		return nil, errOut
	}
	if l.Builtin.IsLocked() {
		if err := l.openWith(k); err != nil {
			errOut := l.recordFailLocked(true)
			l.mu.Unlock()
			return nil, errOut
		}
		_ = l.Builtin.EnsureKeyCheck()
		l.meta.HostSave = hostMode(l.meta.Mode)
		l.hostError, l.hostErrorDetail = "", ""
		l.since = time.Time{}
		l.resetAttemptsLocked()
		l.saveMetaLocked()
		l.writeRAMKeyLocked(k)
		l.finishUnlockStartupLocked()
		l.mu.Unlock()
		log.Printf("secret store: unlocked with recovery code")
		l.runPostUnlock()
		return k, nil
	}
	l.resetAttemptsLocked()
	l.mu.Unlock()
	return k, nil
}

// EmptyStore deletes all encrypted secrets and wrapped keys and starts fresh
// with a new random key in RAM. Tasks, work folders, settings, sessions,
// passkeys, and artifacts are untouched.
func (l *LockService) EmptyStore() error {
	newKey, err := secretstore.GenerateKey()
	if err != nil {
		return err
	}
	l.mu.Lock()
	if !l.Builtin.IsLocked() {
		l.mu.Unlock()
		return ErrAlreadyUnlocked
	}
	if err := l.Builtin.Reset(newKey); err != nil {
		l.mu.Unlock()
		return err
	}
	_ = os.Remove(l.passphrasePath())
	_ = os.Remove(l.recoveryPath())
	l.meta = custodyMeta{Mode: KeyModeEphemeral}
	l.hostError, l.hostErrorDetail = "", ""
	l.since = time.Time{}
	l.resetAttemptsLocked()
	l.saveMetaLocked()
	l.writeRAMKeyLocked(newKey)
	if l.Secrets != nil {
		l.Secrets.Reload()
	}
	// A new key for the connector. What it has is encrypted with the lost key, and it
	// fails on each such row. So it must also start with empty data: it waits for the
	// key file, so the order to reset comes first.
	if l.ConnectorKeyFile != "" && l.Secrets != nil {
		if ck, err := secretstore.GenerateKey(); err == nil {
			l.writeConnectorReset()
			hexKey := secretstore.FormatKeyHex(ck)
			_ = l.Secrets.Set(secretConnectorKey, hexKey)
			l.writeConnectorKeyFile(hexKey)
		}
	}
	onEmpty := l.OnEmpty
	l.mu.Unlock()

	log.Printf("secret store: emptied by the owner")
	if onEmpty != nil {
		onEmpty()
	}
	l.runPostUnlock()
	return nil
}

// BeginRotation starts crash-safe re-encryption of the store to newKey, which source
// (the secure storage of this computer) has already.
func (l *LockService) BeginRotation(newKey []byte, source string) error {
	if !hostMode(source) {
		return fmt.Errorf("unknown key source %q", source)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.Builtin.IsLocked() {
		return ErrStoreLocked
	}
	if err := l.Builtin.BeginRotationWithKey(newKey); err != nil {
		return err
	}
	if err := l.Builtin.VerifyAll(); err != nil {
		_ = l.Builtin.AbortRotation()
		return err
	}
	l.pendingRotateKey = bytes.Clone(newKey)
	l.meta.RotateTo = source
	l.saveMetaLocked()
	return nil
}

// CommitRotation finishes a pending key rotation, updates RAM key, and records
// the new custody source.
func (l *LockService) CommitRotation(source string) error {
	switch source {
	case KeyModeMacKeychain, KeyModeLinuxTPM, KeyModePassphrase:
	default:
		return fmt.Errorf("unknown key source %q", source)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var commitErr error
	switch {
	case len(l.pendingRotateKey) == secretstore.KeyBytes:
		// After a fault in the middle, some secrets have the new key and some the old
		// one. Only the new key opens the two, and the secure storage has it. So the
		// record must change: with the old record, the next try would replace that key.
		commitErr = l.Builtin.CommitRotation(l.pendingRotateKey)
		if commitErr != nil && !bytes.Equal(l.Builtin.KeyCopy(), l.pendingRotateKey) {
			return commitErr
		}
		l.pendingRotateKey = nil
	case l.Builtin.HasPendingRotation():
		return errors.New("pending key rotation has no loaded key; unlock with the new key")
	case l.Builtin.IsLocked():
		return ErrStoreLocked
	}
	cur := l.Builtin.KeyCopy()
	// Old recovery code wrapped the previous master key; remove so no stale file stays.
	if source != KeyModePassphrase {
		_ = os.Remove(l.passphrasePath())
	}
	_ = os.Remove(l.recoveryPath())
	l.meta.RecoveryAt, l.meta.RecoveryRemind = nil, true
	l.meta.Mode, l.meta.RotateTo, l.meta.HostSave = source, "", false
	l.saveMetaLocked()
	l.writeRAMKeyLocked(cur)
	if l.Secrets != nil {
		l.Secrets.Reload()
	}
	log.Printf("secret store: rotated master key (%s)", source)
	return commitErr
}

// AbortRotation removes a pending rotation marker.
func (l *LockService) AbortRotation() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pendingRotateKey = nil
	l.meta.RotateTo = ""
	l.saveMetaLocked()
	return l.Builtin.AbortRotation()
}

// ConnectorKey returns the current OpenConnector encryption key from the secret
// store (for local-only rotation).
func (l *LockService) ConnectorKey() (string, error) {
	if l.Locked() {
		return "", ErrStoreLocked
	}
	l.mu.Lock()
	l.ensureConnectorKeyLocked()
	l.mu.Unlock()
	if l.Secrets == nil {
		return "", errors.New("no secret store")
	}
	return l.Secrets.Get(secretConnectorKey)
}

// NextConnectorKey gives the key for the rotation of OpenConnector, and keeps it in the
// store before anything uses it. The same key comes back until SetConnectorKey: when the
// rotation stops in the middle, the data has the old key or this one.
func (l *LockService) NextConnectorKey() (string, error) {
	if l.Locked() {
		return "", ErrStoreLocked
	}
	if v, err := l.Secrets.Get(secretConnectorKeyNext); err == nil && v != "" {
		return v, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	k, err := secretstore.GenerateKey()
	if err != nil {
		return "", err
	}
	v := secretstore.FormatKeyHex(k)
	return v, l.Secrets.Set(secretConnectorKeyNext, v)
}

// SetConnectorKey stores a new OpenConnector encryption key in the secret store
// and atomically updates the RAM-only connector key file.
func (l *LockService) SetConnectorKey(hexKey string) error {
	if l.Locked() {
		return ErrStoreLocked
	}
	if _, err := secretstore.ParseKeyHex(hexKey); err != nil {
		return err
	}
	clean := strings.ToLower(strings.TrimSpace(hexKey))
	if err := l.Secrets.Set(secretConnectorKey, clean); err != nil {
		return err
	}
	l.mu.Lock()
	l.writeConnectorKeyFile(clean)
	l.mu.Unlock()
	if err := l.Secrets.Delete(secretConnectorKeyNext); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// Finalize verifies every secret in the store opens cleanly, imports all hand
// files (including gh_pat_* and managed login seeds), drops legacy 24h plain
// files immediately, and returns verified hand files safe for
// the host script to delete from secrets/.
func (l *LockService) Finalize() (FinalizeResult, error) {
	l.mu.Lock()
	if l.Builtin.IsLocked() {
		l.mu.Unlock()
		return FinalizeResult{}, ErrStoreLocked
	}
	l.ensureConnectorKeyLocked()
	l.mu.Unlock()

	// Import all hand files into the encrypted store.
	if l.Secrets != nil {
		if _, err := l.Secrets.Entries(); err != nil {
			return FinalizeResult{}, err
		}
		if _, err := l.Secrets.ImportAgentTokens(); err != nil {
			return FinalizeResult{}, err
		}
	}
	if l.Logins != nil {
		l.Logins.ImportSeeds()
	}

	if err := l.importHostsCert(); err != nil {
		return FinalizeResult{}, err
	}

	if err := l.Builtin.FinishRotation(); err != nil {
		return FinalizeResult{}, fmt.Errorf("finish the key rotation: %w", err)
	}

	// Verify every secret decrypts cleanly before allowing host cleanup.
	if err := l.Builtin.VerifyAll(); err != nil {
		return FinalizeResult{}, fmt.Errorf("verify secrets: %w", err)
	}

	// Immediately remove pre-secretstore 24h plain files in the login volume.
	dropped, err := l.Builtin.DropOld()
	if err != nil {
		log.Printf("secret store: drop old plain files: %v", err)
	} else if dropped > 0 {
		log.Printf("secret store: removed %d plain file(s) of the older version", dropped)
	}

	var hand []string
	if l.Secrets != nil {
		hand = append(hand, l.Secrets.HandCopies()...)
	}
	if l.Logins != nil {
		hand = append(hand, l.Logins.SeededHandFiles()...)
	}
	hand = append(hand, l.hostsCertFiles()...)
	hand = append(hand, innerFiles(l.SecretsDir)...)
	slices.Sort(hand)
	hand = slices.Compact(hand)

	return FinalizeResult{Verified: true, DroppedOld: dropped, HandFiles: hand}, nil
}

// View returns the portal/CLI view of the lock state.
func (l *LockService) View(canTypeSecret bool, labelOf func(key.Key) Label) *LockView {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.loadAttemptsLocked()
	now := l.now()
	locked := l.Builtin != nil && l.Builtin.IsLocked()
	v := &LockView{
		Locked:          locked,
		NeedsSetup:      locked && l.meta.Mode == KeyModeNeedsSetup,
		Mode:            l.meta.Mode,
		OnDisk:          l.plainLeft(),
		HostSave:        !locked && (l.meta.HostSave || l.meta.Mode == KeyModeEphemeral),
		HostError:       l.hostError,
		HostErrorDetail: l.hostErrorDetail,
		CanTypeSecret:   canTypeSecret,
		HasRecovery:     fileExistsNonEmpty(l.recoveryPath()),
		RecoveryAt:      l.meta.RecoveryAt,
		RecoveryRemind:  !locked && l.meta.RecoveryRemind && !fileExistsNonEmpty(l.recoveryPath()),
		Command:         l.Commands.Unlock(),
		SetupCommand:    l.Commands.UnlockSetup(),
		Waits:           []LockWaitView{},
	}
	if locked && !l.since.IsZero() {
		s := l.since.UTC()
		v.Since = &s
		if hostMode(l.meta.Mode) &&
			(now.Sub(l.since) >= unlockWaitTimeout || l.hostError != "") {
			v.TimedOut = true
		}
	}
	if now.Before(l.attempts.LockedUntil) {
		sec := int(l.attempts.LockedUntil.Sub(now).Round(time.Second) / time.Second)
		if sec < 1 {
			sec = 1
		}
		v.RetryAfterSeconds = sec
	} else if l.attempts.Fails > 0 && l.attempts.Fails < unlockFailLimit {
		v.AttemptsLeft = unlockFailLimit - l.attempts.Fails
	}
	for _, w := range l.waits {
		var lbl Label
		if labelOf != nil {
			lbl = labelOf(w.Key)
		}
		v.Waits = append(v.Waits, LockWaitView{KeyID: w.KeyID, Program: w.Program, Label: lbl, Since: w.Since})
	}
	sort.Slice(v.Waits, func(i, j int) bool { return v.Waits[i].Since.Before(v.Waits[j].Since) })
	return v
}

// KeyStoreDetails fills the key custody and recovery fields on KeyStoreView.
func (l *LockService) KeyStoreDetails(canTypeSecret bool) (mode, place, tag string, hasRecovery bool, recoveryAt *time.Time, remind bool) {
	if l == nil {
		return "", "", "", false, nil, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	mode = l.meta.Mode
	switch mode {
	case KeyModeMacKeychain:
		tag = "Automatic"
		place = "In the keychain of this Mac. After a restart, Groundcrew opens the store by itself."
	case KeyModeLinuxTPM:
		tag = "Automatic"
		place = "Protected by the TPM of this computer. After a restart, Groundcrew opens the store by itself."
	case KeyModePassphrase:
		tag = "Passphrase"
		place = "Locked with your passphrase. Groundcrew asks for it after each restart of the computer."
	case KeyModeDisk:
		tag = "On disk"
		place = "In a file on the disk. Move it to your keychain, TPM or a passphrase."
	case KeyModeEphemeral:
		tag = "In memory"
		place = "Only in memory right now. Run groundcrew unlock --setup or choose a passphrase so it survives a restart."
	case KeyModeUnencrypted:
		tag = "Not encrypted"
		place = "No encryption key is set."
	}
	hasRecovery = fileExistsNonEmpty(l.recoveryPath())
	recoveryAt = l.meta.RecoveryAt
	remind = !l.Locked() && l.meta.RecoveryRemind && !hasRecovery
	return mode, place, tag, hasRecovery, recoveryAt, remind
}

// --- internal helpers (l.mu held) ---

func (l *LockService) loadMetaLocked() {
	b, err := os.ReadFile(l.custodyPath())
	if err != nil {
		return
	}
	var m custodyMeta
	if json.Unmarshal(b, &m) == nil {
		l.meta = m
	}
}

func (l *LockService) saveMetaLocked() {
	if l.storeDir() == "" {
		return
	}
	b, err := json.MarshalIndent(l.meta, "", "  ")
	if err != nil {
		return
	}
	if err := filestore.Write(l.custodyPath(), b); err != nil {
		log.Printf("lock: save custody metadata: %v", err)
	}
}

func (l *LockService) loadAttemptsLocked() {
	if l.attemptsLoaded {
		return
	}
	l.attemptsLoaded = true
	if l.AttemptsFile == "" {
		return
	}
	b, err := os.ReadFile(l.AttemptsFile)
	if err != nil {
		return
	}
	var st unlockAttempts
	if json.Unmarshal(b, &st) == nil {
		l.attempts = st
	}
}

func (l *LockService) saveAttemptsLocked() {
	if l.AttemptsFile == "" {
		return
	}
	b, err := json.MarshalIndent(l.attempts, "", "  ")
	if err != nil {
		return
	}
	if err := filestore.Write(l.AttemptsFile, b); err != nil {
		log.Printf("lock: save unlock attempts: %v", err)
	}
}

func (l *LockService) resetAttemptsLocked() {
	l.attempts = unlockAttempts{}
	l.saveAttemptsLocked()
}

func (l *LockService) recordFailLocked(recovery bool) error {
	now := l.now()
	var fails *int
	var until *time.Time
	kind := "passphrase"
	if recovery {
		fails = &l.attempts.RecoveryFails
		until = &l.attempts.RecoveryLockedUntil
		kind = "recovery"
	} else {
		fails = &l.attempts.Fails
		until = &l.attempts.LockedUntil
	}
	*fails++
	if *fails < unlockFailLimit {
		l.saveAttemptsLocked()
		return &UnlockWrongError{Kind: kind, AttemptsLeft: unlockFailLimit - *fails}
	}
	shift := min(*fails-unlockFailLimit, 10)
	wait := min(unlockBaseBackoff<<shift, unlockMaxBackoff)
	*until = now.Add(wait)
	l.saveAttemptsLocked()
	return &UnlockCooldownError{RetryAfter: wait}
}

func (l *LockService) writeRAMKeyLocked(k []byte) {
	p := l.ramKeyPath()
	if p == "" || len(k) != 32 {
		return
	}
	if err := filestore.Write(p, []byte(secretstore.FormatKeyHex(k)+"\n")); err != nil {
		log.Printf("lock: write RAM key: %v", err)
	}
}

func (l *LockService) writeConnectorKeyFile(hexKey string) {
	if l.ConnectorKeyFile == "" || hexKey == "" {
		return
	}
	if err := filestore.Write(l.ConnectorKeyFile, []byte(hexKey+"\n")); err != nil {
		log.Printf("lock: write RAM connector key: %v", err)
	}
}

// writeConnectorReset orders the connector to delete its data at its next start. Each
// order has a different text, so a later start does not do it again (compose.yml).
func (l *LockService) writeConnectorReset() {
	p := filepath.Join(filepath.Dir(l.ConnectorKeyFile), connectorResetName)
	if err := filestore.Write(p, []byte(l.now().UTC().Format("20060102T150405.000000000Z")+"\n")); err != nil {
		log.Printf("lock: write connector reset: %v", err)
	}
}

// ensureConnectorKeyLocked guarantees connector-encryption-key exists in the
// secret store (importing legacy secrets/connector_encryption_key or generating
// a new key on fresh installs) and writes it to ConnectorKeyFile (tmpfs noswap).
func (l *LockService) ensureConnectorKeyLocked() {
	if l.Secrets == nil || l.Builtin.IsLocked() {
		return
	}
	val, err := l.Secrets.Get(secretConnectorKey)
	if err == nil && val != "" {
		l.writeConnectorKeyFile(val)
		return
	}
	if !errors.Is(err, os.ErrNotExist) {
		return
	}
	// Pre-GC-8 upgrade: import existing secrets/connector_encryption_key so
	// existing encrypted OpenConnector connections keep working immediately.
	if l.SecretsDir != "" {
		if raw, rerr := os.ReadFile(filepath.Join(l.SecretsDir, connectorKeyDiskFile)); rerr == nil {
			if clean := strings.TrimSpace(string(raw)); clean != "" {
				if serr := l.Secrets.Set(secretConnectorKey, clean); serr == nil {
					l.writeConnectorKeyFile(clean)
					log.Printf("secret store: imported connector_encryption_key into secret store")
					return
				}
			}
		}
	}
	// Fresh install with tmpfs connector key delivery: generate a new key.
	if l.ConnectorKeyFile == "" {
		return
	}
	k, gerr := secretstore.GenerateKey()
	if gerr != nil {
		log.Printf("lock: generate connector key: %v", gerr)
		return
	}
	hexKey := secretstore.FormatKeyHex(k)
	if serr := l.Secrets.Set(secretConnectorKey, hexKey); serr != nil {
		log.Printf("lock: save connector key: %v", serr)
		return
	}
	l.writeConnectorKeyFile(hexKey)
}
