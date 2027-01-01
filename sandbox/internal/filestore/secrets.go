package filestore

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The secret store keeps the tokens that the owner gives on the page. Only the
// program can read its folder. The secrets folder stays as it is: a person puts
// files there, and no program writes them.

var secretNameRe = regexp.MustCompile(`^[a-z0-9_]{1,40}$`)

// GoodName tells if a store can have a secret with this name.
func GoodName(name string) bool { return secretNameRe.MatchString(name) }

// Secrets keeps one file for each secret in Dir. A nil *Secrets is an
// empty store.
type Secrets struct {
	Dir string
	// Cover changes a value on its way to the disk and back, for example seal.Box (nil:
	// the files have the plain values).
	Cover Cover
}

// Cover encrypts a value (Close) and gives it again (Open). A value that is encrypted
// already stays as it is at Close, and a plain one at Open.
type Cover interface {
	Close(name string, v []byte) ([]byte, error)
	Open(name string, v []byte) ([]byte, error)
}

func (s *Secrets) path(name string) (string, error) {
	if !GoodName(name) {
		return "", fmt.Errorf("secret store: %q is not a good name", name)
	}
	return filepath.Join(s.Dir, name), nil
}

// Set saves value as name.
func (s *Secrets) Set(name, value string) error {
	if s == nil {
		return errors.New("secret store: there is no store")
	}
	p, err := s.path(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	// MkdirAll does not change a folder that is there.
	if err := os.Chmod(s.Dir, 0o700); err != nil {
		return err
	}
	b := []byte(value)
	if s.Cover != nil {
		if b, err = s.Cover.Close(name, b); err != nil {
			return err
		}
	}
	return Write(p, b)
}

// CloseAll gives each value that is on the disk to the cover again: what is plain gets
// encrypted.
func (s *Secrets) CloseAll() error {
	if s == nil || s.Cover == nil {
		return nil
	}
	files, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	errs := []error{err}
	for _, f := range files {
		p, err := s.path(f.Name())
		if err != nil {
			continue // not a secret
		}
		old, err := os.ReadFile(p)
		if err == nil {
			var b []byte
			if b, err = s.Cover.Close(f.Name(), old); err == nil && !bytes.Equal(b, old) {
				err = Write(p, b)
			}
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Get gives the value of name without the space around it. The error is
// os.ErrNotExist when the store does not have the name.
func (s *Secrets) Get(name string) (string, error) {
	if s == nil {
		return "", os.ErrNotExist
	}
	p, err := s.path(name)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err == nil && s.Cover != nil {
		b, err = s.Cover.Open(name, b)
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// Delete removes name. It is not an error when the store does not have it.
func (s *Secrets) Delete(name string) error {
	if s == nil {
		return nil
	}
	p, err := s.path(name)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
