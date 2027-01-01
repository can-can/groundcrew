// Package seal encrypts the secrets that an adapter keeps in its own volume. The key is
// in the secret store of the broker, and the adapter has it only in memory.
//
// Before the broker tells the adapter to encrypt, all values are plain, as in an older
// version. After that, the adapter writes no plain value any more, also when it starts
// and has no key yet.
package seal

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"sync"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
)

// prefix starts each encrypted value. No token of a platform starts like this.
const prefix = "gcsealed1:"

var (
	// ErrNoKey tells that the key did not come from the broker yet.
	ErrNoKey = errors.New("the key for the saved tokens is not here yet")
	// ErrOtherKey tells that the value belongs to a different key: the owner emptied
	// the secret store.
	ErrOtherKey = errors.New("the saved token cannot be opened, because its key is lost: give the token again")
)

// Box opens and closes values. A nil *Box and a new one keep them plain.
type Box struct {
	// Mark is a file that says that the values are encrypted ("": only in memory).
	Mark string

	mu   sync.Mutex
	key  []byte
	on   bool
	read bool
}

// load looks for the mark one time. b.mu is held.
func (b *Box) load() {
	if b.read || b.Mark == "" {
		return
	}
	b.read = true
	if _, err := os.Stat(b.Mark); !errors.Is(err, os.ErrNotExist) {
		b.on = true
	}
}

// On tells if new values are encrypted.
func (b *Box) On() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.load()
	return b.on
}

// Ready tells if the box can open and close values now.
func (b *Box) Ready() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.load()
	return !b.on || b.key != nil
}

// Use gives the box its key, 64 hex characters. With on, it encrypts from now on, also
// after a new start of the program. It never goes back to plain values.
func (b *Box) Use(hexKey string, on bool) error {
	key, err := hex.DecodeString(strings.TrimSpace(hexKey))
	if err != nil || len(key) != 32 {
		return errors.New("the key for the saved tokens is not correct")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.load()
	b.key = key
	if !on || b.on {
		return nil
	}
	if b.Mark != "" {
		if err := filestore.Write(b.Mark, []byte("The tokens in this folder are encrypted.\n")); err != nil {
			return err
		}
	}
	b.on = true
	return nil
}

// Key gives a key for a different use, made from the key of the box ("": there is none).
func (b *Box) Key(use string) string {
	if b == nil {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.key == nil {
		return ""
	}
	h := hmac.New(sha256.New, b.key)
	h.Write([]byte(use))
	return hex.EncodeToString(h.Sum(nil))
}

// Sealed tells if v is an encrypted value.
func Sealed(v []byte) bool { return bytes.HasPrefix(v, []byte(prefix)) }

// Close gives v as it goes to the disk. name is a part of the check at Open, so a value
// cannot take the place of a different one.
func (b *Box) Close(name string, v []byte) ([]byte, error) {
	if !b.On() || Sealed(v) || len(v) == 0 {
		return v, nil
	}
	g, err := b.gcm()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return []byte(prefix + base64.RawStdEncoding.EncodeToString(g.Seal(nonce, nonce, v, []byte(name)))), nil
}

// Open gives the value that Close got. A plain value stays as it is.
func (b *Box) Open(name string, v []byte) ([]byte, error) {
	if !Sealed(v) {
		return v, nil
	}
	g, err := b.gcm()
	if err != nil {
		return nil, err
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimSpace(string(v[len(prefix):])))
	if err != nil || len(raw) < g.NonceSize() {
		return nil, ErrOtherKey
	}
	plain, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], []byte(name))
	if err != nil {
		return nil, ErrOtherKey
	}
	return plain, nil
}

func (b *Box) gcm() (cipher.AEAD, error) {
	if b == nil {
		return nil, ErrNoKey
	}
	b.mu.Lock()
	key := b.key
	b.mu.Unlock()
	if key == nil {
		return nil, ErrNoKey
	}
	c, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(c)
}
