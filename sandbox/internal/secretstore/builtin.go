package secretstore

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
)

// KeyBytes is the length of the key of the built-in store.
const KeyBytes = 32

// ErrNoKey: the secret is encrypted, and the store has no key, or a
// different key.
var ErrNoKey = errors.New("secret store: the key file of the store does not open this secret")

// Builtin is the built-in store: one file for each secret in Dir. With a Key,
// each file is encrypted (AES-256-GCM). When Locked is true and Key is nil,
// every read and write returns ErrLocked until Unlock supplies a valid key.
type Builtin struct {
	Dir    string
	Key    []byte // KeyBytes bytes, or nil
	Locked bool   // true: store requires a key before reads/writes succeed
	Now    func() time.Time

	mu sync.Mutex
	// prevKey is held in memory only while completing an interrupted key rotation.
	prevKey []byte
	// RotateHook runs after each secret file is re-encrypted (for crash tests).
	RotateHook func(name string, index int) error
	// old has, for a name, the plain files of an older version of the broker
	// (see KeepOld).
	old map[string][]string
}

// ReadKey reads the key file of the built-in store: 64 hex characters. A file
// that is not there gives a nil key and no error.
func ReadKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("secret store: the key file cannot be read: %w", err)
	}
	k, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(k) != KeyBytes {
		// No part of the file is in the text.
		return nil, errors.New("secret store: the key file does not have 64 hex characters")
	}
	return k, nil
}

// file is the content of the file of one secret.
type file struct {
	V       int       `json:"v"`
	Version string    `json:"version"`
	Time    time.Time `json:"time"`
	Alg     string    `json:"alg"` // algAES or algNone
	Nonce   []byte    `json:"nonce,omitempty"`
	Data    []byte    `json:"data"`
}

const (
	algAES       = "AES-256-GCM"
	algNone      = "none"
	keyCheckFile = ".keycheck"
	rotationFile = ".rotation"
	keyCheckText = "groundcrew-store-ok"
)

type sealedBlob struct {
	V     int    `json:"v"`
	Nonce []byte `json:"nonce"`
	Data  []byte `json:"data"`
}

func (b *Builtin) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

func (b *Builtin) isLockedLocked() bool {
	return b.Locked && len(b.Key) == 0
}

// IsLocked reports whether the store is waiting for its key.
func (b *Builtin) IsLocked() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.isLockedLocked()
}

// KeyCopy returns a copy of the active store key, or nil when locked/plain.
func (b *Builtin) KeyCopy() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return bytes.Clone(b.Key)
}

func (b *Builtin) path(name string) (string, error) {
	if !GoodName(name) {
		return "", ErrBadName
	}
	return filepath.Join(b.Dir, name), nil
}

// bound is the data that the encryption binds to the value: a file that was
// moved to a different name, or got a different version or time, does not open.
func bound(name string, f file) []byte {
	return []byte("gc-store|1|" + name + "|" + f.Version + "|" + f.Time.UTC().Format(time.RFC3339Nano))
}

func aeadFor(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("secret store: the key is not good")
	}
	return cipher.NewGCM(block)
}

func (b *Builtin) aead() (cipher.AEAD, error) {
	return aeadFor(b.Key)
}

func sealBlob(key, aad, plain []byte) ([]byte, error) {
	g, err := aeadFor(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	blob := sealedBlob{V: 1, Nonce: nonce, Data: g.Seal(nil, nonce, plain, aad)}
	return json.Marshal(blob)
}

func openBlob(key, aad, raw []byte) ([]byte, error) {
	var blob sealedBlob
	if json.Unmarshal(raw, &blob) != nil || blob.V != 1 || len(blob.Nonce) == 0 {
		return nil, ErrNoKey
	}
	g, err := aeadFor(key)
	if err != nil {
		return nil, err
	}
	plain, err := g.Open(nil, blob.Nonce, blob.Data, aad)
	if err != nil {
		return nil, ErrNoKey
	}
	return plain, nil
}

func openWithKey(name string, f file, key []byte) ([]byte, error) {
	if len(key) == 0 {
		return nil, ErrNoKey
	}
	g, err := aeadFor(key)
	if err != nil {
		return nil, err
	}
	v, err := g.Open(nil, f.Nonce, f.Data, bound(name, f))
	if err != nil {
		return nil, ErrNoKey
	}
	return v, nil
}

// read reads the file of name. b.mu is held.
func (b *Builtin) read(name string) (file, error) {
	var f file
	p, err := b.path(name)
	if err != nil {
		return f, err
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return f, ErrNotFound
	}
	if err != nil {
		return f, fmt.Errorf("secret store: %s cannot be read: %w", name, err)
	}
	if json.Unmarshal(raw, &f) != nil || f.V != 1 || f.Version == "" {
		return f, fmt.Errorf("secret store: the file of %s is not a file of the store", name)
	}
	return f, nil
}

// open gives the value of f.
func (b *Builtin) open(name string, f file) ([]byte, error) {
	if b.isLockedLocked() {
		return nil, ErrLocked
	}
	switch f.Alg {
	case algNone:
		return f.Data, nil
	case algAES:
		v, err := openWithKey(name, f, b.Key)
		if err == nil {
			return v, nil
		}
		if len(b.prevKey) > 0 {
			if pv, perr := openWithKey(name, f, b.prevKey); perr == nil {
				return pv, nil
			}
		}
		return nil, ErrNoKey
	}
	return nil, fmt.Errorf("secret store: the file of %s is not a file of the store", name)
}

// Get gives the value of name and its version.
func (b *Builtin) Get(name string) ([]byte, string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isLockedLocked() {
		return nil, "", ErrLocked
	}
	f, err := b.read(name)
	if err != nil {
		return nil, "", err
	}
	v, err := b.open(name, f)
	if err != nil {
		return nil, "", err
	}
	return v, f.Version, nil
}

// Put saves value as name.
func (b *Builtin) Put(name string, value []byte) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isLockedLocked() {
		return "", ErrLocked
	}
	return b.write(name, value, b.now())
}

// PutIf saves value as name when the store has the version ifVersion of it.
func (b *Builtin) PutIf(name string, value []byte, ifVersion string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isLockedLocked() {
		return "", ErrLocked
	}
	f, err := b.read(name)
	switch {
	case errors.Is(err, ErrNotFound):
		if ifVersion != "" {
			return "", ErrChanged
		}
	case err != nil:
		return "", err
	case f.Version != ifVersion:
		return "", ErrChanged
	}
	return b.write(name, value, b.now())
}

// PutAt is Put with the time at: for a secret that an older version of the
// broker kept in a plain file, the store keeps the time of that file.
func (b *Builtin) PutAt(name string, value []byte, at time.Time) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isLockedLocked() {
		return "", ErrLocked
	}
	return b.write(name, value, at)
}

// write writes the file of name. b.mu is held.
func (b *Builtin) write(name string, value []byte, at time.Time) (string, error) {
	p, err := b.path(name)
	if err != nil {
		return "", err
	}
	if len(value) > MaxValue {
		return "", ErrTooLarge
	}
	ver := make([]byte, 12)
	_, _ = rand.Read(ver) // it never gives an error
	f := file{V: 1, Version: hex.EncodeToString(ver), Time: at.UTC().Round(0), Alg: algNone, Data: value}
	if len(b.Key) > 0 {
		g, err := b.aead()
		if err != nil {
			return "", err
		}
		f.Alg, f.Nonce = algAES, make([]byte, g.NonceSize())
		_, _ = rand.Read(f.Nonce)
		f.Data = g.Seal(nil, f.Nonce, value, bound(name, f))
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		return "", fmt.Errorf("secret store: %w", err)
	}
	if err := filestore.Write(p, raw); err != nil {
		return "", fmt.Errorf("secret store: %s cannot be written: %w", name, err)
	}
	syncDir(b.Dir)
	// While the plain file of an older version is there, it gets the new value
	// too: that version can start again after an update that failed.
	if files := b.old[name]; len(files) == 1 {
		if _, err := os.Lstat(files[0]); err == nil {
			_ = filestore.Write(files[0], value)
		}
	}
	return f.Version, nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// Delete removes name, and the plain files of an older version for it.
func (b *Builtin) Delete(name string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isLockedLocked() {
		return ErrLocked
	}
	p, err := b.path(name)
	if err != nil {
		return err
	}
	for _, old := range b.old[name] {
		if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("secret store: %s cannot be removed: %w", name, err)
		}
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("secret store: %s cannot be removed: %w", name, err)
	}
	syncDir(b.Dir)
	return nil
}

// List gives the secrets of the store, sorted by name. It opens no value. A
// secret whose file cannot be read has no version.
func (b *Builtin) List() ([]Entry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.listLocked()
}

func (b *Builtin) listLocked() ([]Entry, error) {
	des, err := os.ReadDir(b.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("secret store: the store cannot be read: %w", err)
	}
	var out []Entry
	for _, de := range des {
		if !GoodName(de.Name()) {
			continue // a temporary or internal metadata file
		}
		// A file that cannot be read is in the list also: Get gives its error.
		// So a damaged secret is not the same as no secret.
		f, _ := b.read(de.Name())
		out = append(out, Entry{Name: de.Name(), Version: f.Version, Time: f.Time})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Describe tells where the secrets are.
func (b *Builtin) Describe() Info {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isLockedLocked() {
		return Info{Title: "built-in", Place: "On this computer, encrypted (locked).", Writable: false, Encrypted: true}
	}
	if len(b.Key) == 0 {
		return Info{Title: "built-in", Place: "On this computer, not encrypted: the key file of the store is not there.", Writable: true}
	}
	return Info{Title: "built-in", Place: "On this computer, encrypted.", Writable: true, Encrypted: true}
}

// Seal encrypts each secret that is not encrypted. It does nothing with no
// Key. It gives the number of secrets that it encrypted.
func (b *Builtin) Seal() (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sealLocked()
}

func (b *Builtin) sealLocked() (int, error) {
	if len(b.Key) == 0 {
		return 0, nil
	}
	es, err := b.listLocked()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range es {
		f, err := b.read(e.Name)
		if err != nil || f.Alg != algNone {
			continue
		}
		if _, err := b.write(e.Name, f.Data, f.Time); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// HasEncryptedData reports whether Dir contains a keycheck marker or any AES-encrypted secret.
func (b *Builtin) HasEncryptedData() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, err := os.Stat(filepath.Join(b.Dir, keyCheckFile)); err == nil {
		return true
	}
	es, err := b.listLocked()
	if err != nil {
		return false
	}
	for _, e := range es {
		if f, err := b.read(e.Name); err == nil && f.Alg == algAES {
			return true
		}
	}
	return false
}

// HasPendingRotation reports whether an interrupted key rotation marker is present.
func (b *Builtin) HasPendingRotation() bool {
	_, err := os.Stat(filepath.Join(b.Dir, rotationFile))
	return err == nil
}

func (b *Builtin) writeKeyCheckLocked() error {
	if len(b.Key) != KeyBytes {
		return errors.New("secret store: no key to write key check")
	}
	raw, err := sealBlob(b.Key, []byte("gc-store-check|1"), []byte(keyCheckText))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		return err
	}
	if err := filestore.Write(filepath.Join(b.Dir, keyCheckFile), raw); err != nil {
		return err
	}
	syncDir(b.Dir)
	return nil
}

// EnsureKeyCheck writes the key verification marker when unlocked and missing.
func (b *Builtin) EnsureKeyCheck() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.Key) != KeyBytes {
		return nil
	}
	if _, err := os.Stat(filepath.Join(b.Dir, keyCheckFile)); err == nil {
		return nil
	}
	return b.writeKeyCheckLocked()
}

func (b *Builtin) checkKeyCheckLocked(key []byte) (present bool, ok bool) {
	raw, err := os.ReadFile(filepath.Join(b.Dir, keyCheckFile))
	if errors.Is(err, os.ErrNotExist) {
		return false, true
	}
	if err != nil {
		return true, false
	}
	plain, err := openBlob(key, []byte("gc-store-check|1"), raw)
	return true, err == nil && string(plain) == keyCheckText
}

func (b *Builtin) openRotationLocked(key []byte) ([]byte, bool) {
	raw, err := os.ReadFile(filepath.Join(b.Dir, rotationFile))
	if err != nil {
		return nil, false
	}
	oldKey, err := openBlob(key, []byte("gc-store-rotation|1"), raw)
	if err != nil || (len(oldKey) != KeyBytes && len(oldKey) != 0) {
		return nil, false
	}
	return oldKey, true
}

// Unlock verifies key against the store, resumes any interrupted key rotation,
// seals unencrypted entries, and unlocks reads and writes.
func (b *Builtin) Unlock(key []byte) error {
	if len(key) != KeyBytes {
		return ErrNoKey
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	// Check if key is the target key of an interrupted rotation.
	if oldKey, resuming := b.openRotationLocked(key); resuming {
		es, err := b.listLocked()
		if err != nil {
			return err
		}
		if present, ok := b.checkKeyCheckLocked(key); present && !ok {
			if len(oldKey) == 0 {
				return ErrNoKey
			}
			if _, oldOK := b.checkKeyCheckLocked(oldKey); !oldOK {
				return ErrNoKey
			}
		}
		for _, e := range es {
			f, err := b.read(e.Name)
			if err != nil || f.Alg != algAES {
				continue
			}
			if _, err := openWithKey(e.Name, f, key); err != nil {
				if _, err2 := openWithKey(e.Name, f, oldKey); err2 != nil {
					return ErrNoKey
				}
			}
		}
		b.Key = bytes.Clone(key)
		b.prevKey = oldKey
		b.Locked = false
		if err := b.finishRotationLocked(); err != nil {
			return err
		}
		_, err = b.sealLocked()
		return err
	}

	// Normal unlock path: verify key against .keycheck and all encrypted entries.
	if present, ok := b.checkKeyCheckLocked(key); present && !ok {
		return ErrNoKey
	}
	es, err := b.listLocked()
	if err != nil {
		return err
	}
	for _, e := range es {
		f, err := b.read(e.Name)
		if err != nil || f.Alg != algAES {
			continue
		}
		if _, err := openWithKey(e.Name, f, key); err != nil {
			return ErrNoKey
		}
	}
	b.Key = bytes.Clone(key)
	b.prevKey = nil
	b.Locked = false
	// Any leftover .rotation that key did not open came from an aborted begin.
	_ = os.Remove(filepath.Join(b.Dir, rotationFile))
	if present, _ := b.checkKeyCheckLocked(key); !present {
		if err := b.writeKeyCheckLocked(); err != nil {
			return err
		}
	}
	_, err = b.sealLocked()
	return err
}

// BeginRotation generates a fresh 32-byte key and records the current key
// encrypted under the new key in .rotation. No secret file is modified yet,
// so the caller can persist the new key to system storage and verify read-back
// before calling CommitRotation.
func (b *Builtin) BeginRotation() ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isLockedLocked() {
		return nil, ErrLocked
	}
	if len(b.Key) != KeyBytes {
		return nil, ErrNoKey
	}
	newKey, err := GenerateKey()
	if err != nil {
		return nil, err
	}
	if err := b.beginRotationLocked(newKey); err != nil {
		return nil, err
	}
	return newKey, nil
}

// BeginRotationWithKey records the current key (or empty when migrating an
// unencrypted store) encrypted under caller-supplied newKey in .rotation
// without modifying any secret file yet.
func (b *Builtin) BeginRotationWithKey(newKey []byte) error {
	if len(newKey) != KeyBytes {
		return ErrNoKey
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.beginRotationLocked(newKey)
}

func (b *Builtin) beginRotationLocked(newKey []byte) error {
	if b.isLockedLocked() {
		return ErrLocked
	}
	// A new marker replaces the old one, which has the only copy of the key before.
	if len(b.prevKey) > 0 {
		if err := b.finishRotationLocked(); err != nil {
			return err
		}
	}
	if len(b.Key) != 0 && len(b.Key) != KeyBytes {
		return ErrNoKey
	}
	raw, err := sealBlob(newKey, []byte("gc-store-rotation|1"), b.Key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		return err
	}
	if err := filestore.Write(filepath.Join(b.Dir, rotationFile), raw); err != nil {
		return err
	}
	syncDir(b.Dir)
	return nil
}

// CommitRotation activates newKey (previously returned by BeginRotation),
// re-encrypts all secrets under newKey, updates .keycheck, and deletes .rotation.
// If interrupted mid-way, a later Unlock(newKey) opens every secret and finishes
// the remaining re-encryptions automatically.
func (b *Builtin) CommitRotation(newKey []byte) error {
	if len(newKey) != KeyBytes {
		return ErrNoKey
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	oldKey, ok := b.openRotationLocked(newKey)
	if !ok {
		return ErrNoKey
	}
	b.prevKey = oldKey
	b.Key = bytes.Clone(newKey)
	b.Locked = false
	return b.finishRotationLocked()
}

// FinishRotation does the rest of a rotation that stopped after a fault.
func (b *Builtin) FinishRotation() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.prevKey) == 0 {
		return nil
	}
	return b.finishRotationLocked()
}

// AbortRotation removes an uncommitted .rotation marker when the current key
// is still active.
func (b *Builtin) AbortRotation() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := os.Remove(filepath.Join(b.Dir, rotationFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	syncDir(b.Dir)
	return nil
}

// finishRotationLocked re-encrypts every entry not yet encrypted with b.Key,
// writes .keycheck, and removes .rotation. b.mu is held.
func (b *Builtin) finishRotationLocked() error {
	es, err := b.listLocked()
	if err != nil {
		return err
	}
	for i, e := range es {
		f, err := b.read(e.Name)
		if err != nil {
			return err
		}
		if f.Alg == algAES {
			if _, err := openWithKey(e.Name, f, b.Key); err == nil {
				continue // already re-encrypted under newKey
			}
		}
		plain, err := b.open(e.Name, f)
		if err != nil {
			return err
		}
		if _, err := b.write(e.Name, plain, f.Time); err != nil {
			return err
		}
		if b.RotateHook != nil {
			if err := b.RotateHook(e.Name, i); err != nil {
				return err
			}
		}
	}
	if err := b.writeKeyCheckLocked(); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(b.Dir, rotationFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	b.prevKey = nil
	syncDir(b.Dir)
	return nil
}

// VerifyAll checks that every secret file in the store can be decrypted with
// the current key.
func (b *Builtin) VerifyAll() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.isLockedLocked() {
		return ErrLocked
	}
	es, err := b.listLocked()
	if err != nil {
		return err
	}
	for _, e := range es {
		f, err := b.read(e.Name)
		if err != nil {
			return err
		}
		if _, err := b.open(e.Name, f); err != nil {
			return err
		}
	}
	return nil
}

// Reset removes every secret in the store and re-initializes it with newKey
// (or leaves it locked when newKey is nil). Used when the owner lost both the
// key and any recovery code and confirms starting with an empty store.
func (b *Builtin) Reset(newKey []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	es, err := b.listLocked()
	if err != nil {
		return err
	}
	for _, e := range es {
		if p, err := b.path(e.Name); err == nil {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	for _, files := range b.old {
		for _, p := range files {
			_ = os.Remove(p)
		}
	}
	for _, meta := range []string{keyCheckFile, rotationFile, oldSinceFile} {
		_ = os.Remove(filepath.Join(b.Dir, meta))
	}
	b.old = nil
	b.prevKey = nil
	b.Key = bytes.Clone(newKey)
	b.Locked = len(newKey) == 0
	if len(b.Key) == KeyBytes {
		if err := b.writeKeyCheckLocked(); err != nil {
			return err
		}
	}
	syncDir(b.Dir)
	return nil
}

// KeepOld takes the secret name from the plain files of an older version of
// the broker, when the store does not have the name. More than one file makes
// one value: the files one after the other. The files stay, and one file gets
// each new value of the secret, until DropOld: so the older version can start
// again after an update that failed. It tells if the store took the secret.
func (b *Builtin) KeepOld(name string, files ...string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !GoodName(name) {
		return false, ErrBadName
	}
	var value []byte
	var at time.Time
	for _, p := range files {
		fi, err := os.Stat(p)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil // nothing to take
		}
		if err != nil {
			return false, fmt.Errorf("secret store: the old file of %s cannot be read: %w", name, err)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return false, fmt.Errorf("secret store: the old file of %s cannot be read: %w", name, err)
		}
		value = append(value, raw...)
		if fi.ModTime().After(at) {
			at = fi.ModTime()
		}
	}
	if b.old == nil {
		b.old = map[string][]string{}
	}
	b.old[name] = files
	if len(bytes.TrimSpace(value)) == 0 {
		return false, nil
	}
	if f, err := b.read(name); err == nil {
		// The store took the files before. Only when the older version ran
		// again after that and wrote a newer value, the store takes it again.
		have, err := b.open(name, f)
		if err != nil || bytes.Equal(have, value) || !at.After(f.Time) {
			return false, err
		}
	} else if !errors.Is(err, ErrNotFound) {
		return false, err
	}
	if _, err := b.write(name, value, at); err != nil {
		return false, err
	}
	// The value in the store must be the value of the files.
	f, err := b.read(name)
	if err != nil {
		return false, err
	}
	if got, err := b.open(name, f); err != nil || !bytes.Equal(got, value) {
		return false, fmt.Errorf("secret store: %s was not the same after the write", name)
	}
	return true, nil
}

// oldSinceFile has the time when the store took the first plain file of an
// older version. It is not a name of a secret (GoodName), so List leaves it out.
const oldSinceFile = ".old-since"

// OldSince gives the time since which the store has the secrets of the plain
// files that KeepOld saw. fresh tells that the store took a file at this start:
// the older version ran before it, so the time starts now. ok is false when
// there are no plain files. With an error, the time is now.
func (b *Builtin) OldSince(fresh bool) (at time.Time, ok bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.old) == 0 {
		return at, false, nil
	}
	p := filepath.Join(b.Dir, oldSinceFile)
	if !fresh {
		raw, _ := os.ReadFile(p)
		if at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(raw))); err == nil {
			return at, true, nil
		}
	}
	at = b.now().UTC().Round(0)
	if err := filestore.Write(p, []byte(at.Format(time.RFC3339Nano)+"\n")); err != nil {
		return at, true, fmt.Errorf("secret store: the time of the old files was not saved: %w", err)
	}
	return at, true, nil
}

// DropOld removes the plain files of an older version for each secret that
// the store can give. A file whose secret the store cannot open (a different
// key file, or none) stays: it is the only copy that can be read. It gives the
// number of files that it removed.
func (b *Builtin) DropOld() (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	var errs []error
	for name, files := range b.old {
		f, err := b.read(name)
		if errors.Is(err, ErrNotFound) {
			continue // the store does not have it: the file is the only copy
		}
		if err == nil {
			_, err = b.open(name, f)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("secret store: the old file of %s stays: %w", name, err))
			continue
		}
		for _, p := range files {
			switch err := os.Remove(p); {
			case err == nil:
				n++
			case !errors.Is(err, os.ErrNotExist):
				errs = append(errs, fmt.Errorf("secret store: the old file of %s cannot be removed: %w", name, err))
			}
		}
		delete(b.old, name)
	}
	if len(b.old) == 0 && len(errs) == 0 {
		_ = os.Remove(filepath.Join(b.Dir, oldSinceFile))
	}
	return n, errors.Join(errs...)
}
