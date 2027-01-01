package broker

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
)

// The keys that Groundcrew makes for its own parts. The tokens between the containers
// are only in memory: key-holder (compose.yml) or the program that needs one makes it
// at each start of the computer. The keys below stay in the secret store.
//
// An older version reads files in secrets/. So these files stay, and nothing on the disk
// gets a new form, until the move of the master key is done (Moved): then the older
// version cannot open the secret store in any case.

const (
	// secretControlKey makes the control tokens of the sandboxes.
	secretControlKey = "sandbox-control-key"
	// adapterKeyPrefix and the name of a platform: the key for the files of its adapter.
	adapterKeyPrefix = "adapter-key-"
)

// adapterKeySecret is the name of the key of an adapter in the store.
func adapterKeySecret(platform string) string { return adapterKeyPrefix + platform }

// innerFiles are the files of an older version in secrets/ that hold the tokens between
// the containers. Nothing reads them after the move.
func innerFiles(dir string) (out []string) {
	if dir == "" {
		return nil
	}
	for _, n := range []string{"broker_token", "connector_admin_token", "connector_runtime_token", "opensandbox.env", "connector.env"} {
		if fi, err := os.Lstat(filepath.Join(dir, n)); err == nil && fi.Mode().IsRegular() {
			out = append(out, n)
		}
	}
	tokens, _ := filepath.Glob(filepath.Join(dir, "adapter_*_token"))
	for _, p := range tokens {
		out = append(out, filepath.Base(p))
	}
	slices.Sort(out)
	return out
}

// Moved tells if the move of the master key off the disk is done and the store is open.
// From then on no older version can use this installation.
func (l *LockService) Moved() bool {
	if l == nil || l.Locked() || l.plainLeft() {
		return false
	}
	switch l.Mode() {
	case KeyModeMacKeychain, KeyModeLinuxTPM, KeyModePassphrase, KeyModeEphemeral:
		return true
	}
	return false
}

// hostsCertFiles gives the names of the certificate that scripts/add-mac.sh made in
// secrets/, when the store has it (importHostsCert).
func (l *LockService) hostsCertFiles() []string {
	cert, key, pair := l.readHostsCert()
	if pair == nil {
		return nil
	}
	if b, err := l.Secrets.Read(secretMachinesCert); err != nil || !bytes.Equal(b, pair) {
		return nil
	}
	return []string{cert, key}
}

func (l *LockService) readHostsCert() (certName, keyName string, pair []byte) {
	certName, keyName = "hosts_cert.pem", "hosts_key.pem"
	if l.SecretsDir == "" || l.Secrets == nil {
		return certName, keyName, nil
	}
	c, err := os.ReadFile(filepath.Join(l.SecretsDir, certName))
	if err != nil {
		return certName, keyName, nil
	}
	k, err := os.ReadFile(filepath.Join(l.SecretsDir, keyName))
	if err != nil {
		return certName, keyName, nil
	}
	return certName, keyName, append(append(bytes.TrimRight(c, "\n"), '\n'), k...)
}

// importHostsCert takes the certificate of scripts/add-mac.sh into the store. The files
// have priority over the store while they are there (loadHostsCert), so the machines
// that joined know this certificate.
func (l *LockService) importHostsCert() error {
	_, _, pair := l.readHostsCert()
	if pair == nil {
		return nil
	}
	if _, err := tls.X509KeyPair(pair, pair); err != nil {
		log.Print("secret store: secrets/hosts_cert.pem and hosts_key.pem are not a certificate with its key: they stay") // the error can have parts of the key
		return nil
	}
	return l.Secrets.Write(secretMachinesCert, pair)
}

// ownKey gives the key name of the store and makes it the first time.
func (l *LockService) ownKey(name string) (string, error) {
	if l == nil || l.Secrets == nil {
		return "", errors.New("no secret store")
	}
	l.ownMu.Lock()
	defer l.ownMu.Unlock()
	if l.Locked() {
		return "", ErrStoreLocked
	}
	v, err := l.Secrets.Get(name)
	if err == nil {
		return v, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	k, err := secretstore.GenerateKey()
	if err != nil {
		return "", err
	}
	v = secretstore.FormatKeyHex(k)
	return v, l.Secrets.Set(name, v)
}

// AdapterKey gives the key for the files of the adapter of platform. seal tells the
// adapter to encrypt them now.
func (l *LockService) AdapterKey(platform string) (hexKey string, seal bool, err error) {
	if l.Locked() {
		return "", false, ErrStoreLocked
	}
	if hexKey, err = l.ownKey(adapterKeySecret(platform)); err != nil {
		return "", false, err
	}
	return hexKey, l.Moved(), nil
}

// ControlKey gives the key of the control tokens (controlToken). It is empty before the
// move, with no error: an older version reads the token from the label of the sandbox.
func (l *LockService) ControlKey() (string, error) {
	if l.Locked() {
		return "", ErrStoreLocked
	}
	if !l.Moved() {
		return "", nil
	}
	return l.ownKey(secretControlKey)
}

// controlID names a control key in the label of a sandbox: it tells nothing about it.
func controlID(controlKey string) string {
	if controlKey == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("groundcrew control key\n" + controlKey))
	return hex.EncodeToString(sum[:4])
}

// controlToken is the control token of the sandbox with nonce.
func controlToken(controlKey, nonce string) string {
	h := hmac.New(sha256.New, []byte(controlKey))
	h.Write([]byte("execd\n" + nonce))
	return hex.EncodeToString(h.Sum(nil))
}

// WaitToken reads the token in file. A different container makes it at its start, so
// this waits at most limit for it.
func WaitToken(ctx context.Context, file string, limit time.Duration) (string, error) {
	end, said := time.Now().Add(limit), false
	for {
		b, err := os.ReadFile(file)
		if t := strings.TrimSpace(string(b)); err == nil && t != "" {
			return t, nil
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if !time.Now().Before(end) {
			return "", fmt.Errorf("the file %s is not there or empty", file)
		}
		if !said {
			said = true
			log.Printf("waiting for %s", file)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// getKey gives an adapter the key for its files (adapter.SealKey).
func (a *Adapters) getKey(w http.ResponseWriter, _ *http.Request, p *remotePlatform) {
	if a.Key == nil {
		http.Error(w, "this broker has no key for the files of an adapter", http.StatusNotFound)
		return
	}
	k, seal, err := a.Key(p.name)
	switch {
	case errors.Is(err, ErrStoreLocked):
		http.Error(w, "the secret store is locked", http.StatusLocked)
	case err != nil:
		log.Printf("adapters: the key for the files of %s: %v", p.name, err)
		http.Error(w, "the secret store does not answer", http.StatusInternalServerError)
	default:
		w.Header().Set("Cache-Control", "no-store")
		writeTaskJSON(w, http.StatusOK, adapter.SealKey{Key: k, Seal: seal})
	}
}

// tokens gives the good tokens of a platform: the one that its adapter made in memory,
// and the file of an older version. A container of that version can still run: the
// Multica daemon gets its new container only when it has no task.
func (a *Adapters) tokens(platform string) (out []string) {
	if a == nil || !key.ValidPlatform(platform) {
		return nil
	}
	files := []string{filepath.Join(a.SecretsDir, "adapter_"+platform+"_token")}
	if a.TokenDir != "" {
		files = append(files, filepath.Join(a.TokenDir, platform, "token"))
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if t := strings.TrimSpace(string(b)); len(t) >= adapterTokenMin {
			out = append(out, t)
		}
	}
	return out
}

// added tells if the adapter of platform is a part of this installation.
func (a *Adapters) added(platform string) bool {
	if a.TokenDir != "" {
		if _, err := os.Stat(filepath.Join(a.TokenDir, platform)); err == nil {
			return true
		}
	}
	return len(a.tokens(platform)) > 0
}

// dropOldControl deletes the idle sandbox of a key whose control token this broker does
// not want: it is in the label of the sandbox, or its key is lost. The next run makes a
// new sandbox with the same folders.
func (m *Manager) dropOldControl(ctx context.Context, ks *keyState) error {
	want, ok := m.control()
	if !ok {
		return nil
	}
	ks.mu.Lock()
	defer ks.mu.Unlock()
	p := ks.primary
	if ks.active > 0 || p == nil || p.gone || p.control == want {
		return nil
	}
	if err := m.deleteSandbox(ctx, p.id); err != nil {
		return fmt.Errorf("delete sandbox %s: %w", p.id, err)
	}
	log.Printf("gc: deleted the idle sandbox %s: it had an old control token", p.id)
	p.gone = true
	return nil
}

// control gives the ID of the control key that a sandbox must have ("": the token is in
// its label). ok is false while nobody knows.
func (m *Manager) control() (id string, ok bool) {
	if m.ControlKey == nil {
		return "", true
	}
	k, err := m.ControlKey()
	return controlID(k), err == nil
}
