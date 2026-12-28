// Package filestore writes files that a program must not lose: with no half file after
// a stop, and tokens in a folder that only the program can read.
package filestore

import (
	"os"
	"path/filepath"
)

// Write writes a private file (mode 0600) through a temporary file,
// which it syncs before the rename. It makes a folder that is not there with
// mode 0700. The "." at the start keeps a temporary file apart from all secret
// names.
func Write(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
