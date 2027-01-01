package secretstore

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"filippo.io/age"
)

const (
	// MinPassphraseLen is the shortest passphrase accepted for locking the store key.
	MinPassphraseLen = 12
	// RecoveryCodeChars is the number of Base32 characters in a recovery code (130 bits).
	RecoveryCodeChars = 26
)

// recoveryAlphabet omits 0, 1, I and O so a person can type a code without
// mistaking look-alike characters. Its length is 32 (5 bits per character).
const recoveryAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

var (
	// ErrShortPassphrase is returned when a passphrase has fewer than 12 characters.
	ErrShortPassphrase = errors.New("Use 12 characters or more.")
	// ErrIncompleteRecoveryCode is returned when a recovery code does not have 26 characters.
	ErrIncompleteRecoveryCode = errors.New("This code is not complete. It has 26 characters.")
	// ErrBadRecoveryCode is returned when a recovery code has invalid characters or cannot open the file.
	ErrBadRecoveryCode = errors.New("This recovery code is not correct.")
	// ErrBadPassphrase is returned when a passphrase cannot open the key file.
	ErrBadPassphrase = errors.New("This passphrase is not correct.")
)

// ScryptWorkFactor controls the age scrypt cost for passphrases (18 by default;
// tests may lower it). RecoveryWorkFactor controls the cost for high-entropy
// 130-bit recovery codes (15 by default).
var (
	ScryptWorkFactor   = 18
	RecoveryWorkFactor = 15
)

// GenerateKey returns 32 random bytes for the built-in secret store.
func GenerateKey() ([]byte, error) {
	k := make([]byte, KeyBytes)
	if _, err := rand.Read(k); err != nil {
		return nil, fmt.Errorf("secret store: generate key: %w", err)
	}
	return k, nil
}

// ParseKeyHex decodes a 64-character hexadecimal store key. No part of s is
// ever placed in an error message.
func ParseKeyHex(s string) ([]byte, error) {
	k, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(k) != KeyBytes {
		return nil, errors.New("secret store: the key does not have 64 hex characters")
	}
	return k, nil
}

// FormatKeyHex encodes a 32-byte key as 64 lowercase hexadecimal characters.
func FormatKeyHex(key []byte) string {
	return hex.EncodeToString(key)
}

// ValidatePassphrase checks that a new passphrase meets the length rule.
func ValidatePassphrase(passphrase string) error {
	if utf8.RuneCountInString(passphrase) < MinPassphraseLen || strings.TrimSpace(passphrase) == "" {
		return ErrShortPassphrase
	}
	return nil
}

// WrapWithPassphrase encrypts key using age scrypt with passphrase.
func WrapWithPassphrase(key []byte, passphrase string) ([]byte, error) {
	if len(key) != KeyBytes {
		return nil, errors.New("secret store: the key is not 32 bytes")
	}
	if err := ValidatePassphrase(passphrase); err != nil {
		return nil, err
	}
	return ageSealScrypt(key, passphrase, ScryptWorkFactor)
}

// UnwrapWithPassphrase decrypts an age-encrypted store key using passphrase.
func UnwrapWithPassphrase(data []byte, passphrase string) ([]byte, error) {
	if passphrase == "" {
		return nil, ErrBadPassphrase
	}
	k, err := ageOpenScrypt(data, passphrase)
	if err != nil {
		return nil, ErrBadPassphrase
	}
	return k, nil
}

// GenerateRecoveryCode returns a random 26-character recovery code formatted
// in groups of 4 plus a final pair (XXXX-XXXX-XXXX-XXXX-XXXX-XXXX-XX).
func GenerateRecoveryCode() (string, error) {
	raw := make([]byte, RecoveryCodeChars)
	buf := make([]byte, RecoveryCodeChars)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("secret store: generate recovery code: %w", err)
	}
	for i, b := range buf {
		raw[i] = recoveryAlphabet[b&31]
	}
	return FormatRecoveryCode(string(raw)), nil
}

// FormatRecoveryCode formats a 26-character code with hyphens.
func FormatRecoveryCode(norm string) string {
	var b strings.Builder
	for i := 0; i < len(norm); i++ {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(norm[i])
	}
	return b.String()
}

// NormalizeRecoveryCode removes separators, uppercases, and checks length and alphabet.
func NormalizeRecoveryCode(input string) (string, error) {
	var b strings.Builder
	for _, r := range strings.ToUpper(input) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	s := b.String()
	if len(s) != RecoveryCodeChars {
		return "", ErrIncompleteRecoveryCode
	}
	for i := 0; i < len(s); i++ {
		if !strings.ContainsRune(recoveryAlphabet, rune(s[i])) {
			return "", ErrBadRecoveryCode
		}
	}
	return s, nil
}

// WrapWithRecoveryCode encrypts key using age scrypt with the normalized recovery code.
func WrapWithRecoveryCode(key []byte, code string) ([]byte, error) {
	if len(key) != KeyBytes {
		return nil, errors.New("secret store: the key is not 32 bytes")
	}
	norm, err := NormalizeRecoveryCode(code)
	if err != nil {
		return nil, err
	}
	return ageSealScrypt(key, norm, RecoveryWorkFactor)
}

// UnwrapWithRecoveryCode decrypts an age-encrypted store key using a recovery code.
func UnwrapWithRecoveryCode(data []byte, code string) ([]byte, error) {
	norm, err := NormalizeRecoveryCode(code)
	if err != nil {
		return nil, err
	}
	k, err := ageOpenScrypt(data, norm)
	if err != nil {
		return nil, ErrBadRecoveryCode
	}
	return k, nil
}

func ageSealScrypt(key []byte, secret string, workFactor int) ([]byte, error) {
	r, err := age.NewScryptRecipient(secret)
	if err != nil {
		return nil, fmt.Errorf("secret store: age recipient: %w", err)
	}
	if workFactor > 0 {
		r.SetWorkFactor(workFactor)
	}
	var out bytes.Buffer
	w, err := age.Encrypt(&out, r)
	if err != nil {
		return nil, fmt.Errorf("secret store: age encrypt: %w", err)
	}
	if _, err := io.WriteString(w, FormatKeyHex(key)+"\n"); err != nil {
		return nil, fmt.Errorf("secret store: age write: %w", err)
	}
	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("secret store: age close: %w", err)
	}
	return out.Bytes(), nil
}

func ageOpenScrypt(data []byte, secret string) ([]byte, error) {
	id, err := age.NewScryptIdentity(secret)
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(bytes.NewReader(data), id)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(r, 256))
	if err != nil {
		return nil, err
	}
	return ParseKeyHex(string(raw))
}
