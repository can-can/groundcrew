package secretstore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fastScrypt(t *testing.T) {
	t.Helper()
	oldP, oldR := ScryptWorkFactor, RecoveryWorkFactor
	ScryptWorkFactor, RecoveryWorkFactor = 10, 10
	t.Cleanup(func() {
		ScryptWorkFactor, RecoveryWorkFactor = oldP, oldR
	})
}

// The other tests make the work small. This one has the strength that a person gets.
func TestTheStrengthOfTheProduct(t *testing.T) {
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	code, err := GenerateRecoveryCode()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, secret, factor string
		wrap                 func([]byte, string) ([]byte, error)
		unwrap               func([]byte, string) ([]byte, error)
	}{
		{"passphrase", "correct horse battery", "18", WrapWithPassphrase, UnwrapWithPassphrase},
		{"recovery code", code, "15", WrapWithRecoveryCode, UnwrapWithRecoveryCode},
	} {
		wrapped, err := c.wrap(key, c.secret)
		if err != nil {
			t.Fatal(err)
		}
		// The second line of an age file: "-> scrypt <salt> <work factor>".
		head := strings.Fields(strings.SplitN(string(wrapped), "\n", 3)[1])
		if len(head) != 4 || head[1] != "scrypt" || head[3] != c.factor {
			t.Errorf("%s: the file says %q, want the work factor %s", c.name, head, c.factor)
		}
		if got, err := c.unwrap(wrapped, c.secret); err != nil || !bytes.Equal(got, key) {
			t.Errorf("%s: unwrap = %v, match=%t", c.name, err, bytes.Equal(got, key))
		}
	}
}

func TestPassphraseWrapAndValidation(t *testing.T) {
	fastScrypt(t)
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "short", "12345678901", "            "} {
		if _, err := WrapWithPassphrase(key, bad); !errors.Is(err, ErrShortPassphrase) {
			t.Errorf("passphrase %q: got %v, want ErrShortPassphrase", bad, err)
		}
	}
	wrapped, err := WrapWithPassphrase(key, "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(wrapped, []byte(FormatKeyHex(key))) {
		t.Fatal("wrapped file contains plaintext key")
	}
	got, err := UnwrapWithPassphrase(wrapped, "correct horse battery")
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("Unwrap = %v, match=%t", err, bytes.Equal(got, key))
	}
	if _, err := UnwrapWithPassphrase(wrapped, "wrong passphrase here"); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("wrong passphrase: got %v, want ErrBadPassphrase", err)
	}
}

func TestRecoveryCodeWrapAndFormat(t *testing.T) {
	fastScrypt(t)
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	code, err := GenerateRecoveryCode()
	if err != nil {
		t.Fatal(err)
	}
	// Format: XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XX
	parts := strings.Split(code, "-")
	if len(parts) != 7 || len(parts[6]) != 2 {
		t.Fatalf("unexpected recovery code format: %q", code)
	}
	wrapped, err := WrapWithRecoveryCode(key, code)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(wrapped, []byte(FormatKeyHex(key))) {
		t.Fatal("recovery file contains plaintext key")
	}
	// Accepts lowercase and missing hyphens.
	got, err := UnwrapWithRecoveryCode(wrapped, strings.ToLower(strings.ReplaceAll(code, "-", " ")))
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("UnwrapWithRecoveryCode = %v, match=%t", err, bytes.Equal(got, key))
	}
	if _, err := UnwrapWithRecoveryCode(wrapped, "SHORT-CODE"); !errors.Is(err, ErrIncompleteRecoveryCode) {
		t.Fatalf("short code: got %v, want ErrIncompleteRecoveryCode", err)
	}
	other, _ := GenerateRecoveryCode()
	if _, err := UnwrapWithRecoveryCode(wrapped, other); !errors.Is(err, ErrBadRecoveryCode) {
		t.Fatalf("wrong code: got %v, want ErrBadRecoveryCode", err)
	}
}

// Scenario: interrupted re-encryption ("搬迁中断")
// Given re-encryption stops halfway (simulated power cut).
// When the broker starts again with the new key.
// Then every secret opens and the remaining secrets finish re-encryption.
func TestBuiltinInterruptedRotationRecoversCleanly(t *testing.T) {
	dir := t.TempDir()
	oldKey, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	st := &Builtin{Dir: dir, Key: oldKey, Now: func() time.Time { return t0 }}
	secrets := map[string]string{
		"alpha": "secret-alpha-value",
		"beta":  "secret-beta-value",
		"gamma": "secret-gamma-value",
		"delta": "secret-delta-value",
	}
	for k, v := range secrets {
		if _, err := st.Put(k, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.EnsureKeyCheck(); err != nil {
		t.Fatal(err)
	}

	newKey, err := st.BeginRotation()
	if err != nil {
		t.Fatal(err)
	}
	if !st.HasPendingRotation() {
		t.Fatal("expected pending rotation marker")
	}
	// Make sure .rotation does not contain plaintext oldKey.
	rotRaw, err := os.ReadFile(filepath.Join(dir, rotationFile))
	if err != nil || bytes.Contains(rotRaw, oldKey) || bytes.Contains(rotRaw, []byte(FormatKeyHex(oldKey))) {
		t.Fatalf(".rotation contains plaintext key or unreadable: %v", err)
	}

	// Simulate power loss after re-encrypting 2 of 4 secrets.
	crashErr := errors.New("simulated power loss")
	st.RotateHook = func(_ string, idx int) error {
		if idx == 1 {
			return crashErr
		}
		return nil
	}
	if err := st.CommitRotation(newKey); !errors.Is(err, crashErr) {
		t.Fatalf("CommitRotation = %v, want crashErr", err)
	}
	if !st.HasPendingRotation() {
		t.Fatal(".rotation disappeared after interrupted rotation")
	}

	// Restart fresh Builtin in locked mode and unlock with newKey.
	restarted := &Builtin{Dir: dir, Locked: true}
	if _, _, err := restarted.Get("alpha"); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked Get = %v, want ErrLocked", err)
	}
	if err := restarted.Unlock(oldKey); !errors.Is(err, ErrNoKey) {
		// Half the files are already encrypted with newKey, so oldKey alone cannot unlock.
		t.Fatalf("Unlock(oldKey) after half-rotation = %v, want ErrNoKey", err)
	}
	if err := restarted.Unlock(newKey); err != nil {
		t.Fatalf("Unlock(newKey) after interrupted rotation failed: %v", err)
	}
	if restarted.HasPendingRotation() {
		t.Fatal(".rotation should be removed once recovery completes")
	}
	for k, want := range secrets {
		got, _, err := restarted.Get(k)
		if err != nil || string(got) != want {
			t.Fatalf("secret %s = %q, %v; want %q", k, got, err, want)
		}
		// Check original timestamp preserved.
		f, err := restarted.read(k)
		if err != nil || !f.Time.Equal(t0) {
			t.Fatalf("secret %s time = %v, want %v", k, f.Time, t0)
		}
	}
	// Verify old key can no longer open any secret.
	oldOnly := &Builtin{Dir: dir, Locked: true}
	if err := oldOnly.Unlock(oldKey); !errors.Is(err, ErrNoKey) {
		t.Fatalf("old key still opens rotated store: %v", err)
	}
}

func TestBuiltinLockedAndReset(t *testing.T) {
	dir := t.TempDir()
	k1, _ := GenerateKey()
	st := &Builtin{Dir: dir, Key: k1}
	if _, err := st.Put("signin-claude", []byte("tok-1")); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureKeyCheck(); err != nil {
		t.Fatal(err)
	}

	// Restart locked.
	locked := &Builtin{Dir: dir, Locked: true}
	if !locked.IsLocked() || !locked.HasEncryptedData() {
		t.Fatal("expected locked encrypted store")
	}
	if d := locked.Describe(); d.Writable || !d.Encrypted {
		t.Fatalf("locked Describe = %+v", d)
	}
	if _, err := locked.Put("x", []byte("y")); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked Put = %v, want ErrLocked", err)
	}
	if err := locked.Delete("signin-claude"); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked Delete = %v, want ErrLocked", err)
	}
	wrongKey, _ := GenerateKey()
	if err := locked.Unlock(wrongKey); !errors.Is(err, ErrNoKey) {
		t.Fatalf("Unlock(wrongKey) = %v, want ErrNoKey", err)
	}

	// Empty the secret store with a fresh key (Scenario: no recovery code).
	k2, _ := GenerateKey()
	if err := locked.Reset(k2); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if locked.IsLocked() {
		t.Fatal("store still locked after Reset(k2)")
	}
	es, err := locked.List()
	if err != nil || len(es) != 0 {
		t.Fatalf("entries after Reset = %+v, %v", es, err)
	}
	if _, err := locked.Put("signin-claude", []byte("tok-2")); err != nil {
		t.Fatal(err)
	}
	got, _, err := locked.Get("signin-claude")
	if err != nil || string(got) != "tok-2" {
		t.Fatalf("after Reset Get = %q, %v", got, err)
	}
}
