package broker

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
)

// testSecrets gives a secret store with the encrypted built-in store in a new
// folder. handDir is the secrets folder ("": no files by hand).
func testSecrets(t *testing.T, handDir string) *Secrets {
	t.Helper()
	st := &secretstore.Builtin{Dir: filepath.Join(t.TempDir(), "store"), Key: bytes.Repeat([]byte{7}, secretstore.KeyBytes)}
	return NewSecrets(st, handDir, "", nil)
}

// breakSecret makes name a secret that the store cannot read.
func breakSecret(t *testing.T, s *Secrets, name string) {
	t.Helper()
	must(t, s.Delete(name))
	must(t, os.MkdirAll(filepath.Join(s.Store.(*secretstore.Builtin).Dir, name), 0o700))
	s.Reload()
}

// putSecretAt saves value as name, as if the store got it at the time at.
func putSecretAt(t *testing.T, s *Secrets, name, value string, at time.Time) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	must(t, s.load())
	must(t, s.write(name, []byte(value), at))
}
