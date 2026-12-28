package filestore

import (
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
	return Write(p, []byte(value))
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
