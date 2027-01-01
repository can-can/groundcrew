package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"github.com/can-can/groundcrew/sandbox/internal/seal"
)

// The daemon keeps its token as plain text in ~/.multica/config.json, and it has no
// setting for a different place. When the adapter says so (settings.Memory), ~/.multica
// is a link to a folder in memory. The folder .multica.disk keeps what must stay: the ID
// of the daemon and the configuration. A token that the adapter gives is not in it: it
// comes again with the settings. A token of the person is encrypted there.
//
// Until the adapter says so, the files are as in an older version: that version can come
// back, and it cannot use the link.

const (
	configName   = "config.json"
	daemonIDName = "daemon.id"
	tokenField   = "daemon-token" // the name of the token for seal.Box
)

func (s *supervisor) diskDir() string { return filepath.Join(s.home, ".multica.disk") }

// inMemory tells if ~/.multica is the link.
func (s *supervisor) inMemory() bool {
	to, err := os.Readlink(s.dir())
	return err == nil && to == s.memDir
}

// prepare makes the folder of the daemon ready for set. The daemon does not run.
func (s *supervisor) prepare(set settings) error {
	if !s.inMemory() {
		if !set.Memory {
			return os.MkdirAll(s.dir(), 0o700)
		}
		if err := s.moveToMemory(set); err != nil {
			return fmt.Errorf("move the files of the daemon to the memory: %w", err)
		}
	}
	if err := os.MkdirAll(s.memDir, 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(s.memDir, configName)); err == nil {
		return nil
	}
	return s.load(set) // the container is new: its memory is empty
}

// moveToMemory changes the folder ~/.multica into the link. A stop at each point loses
// nothing: the configuration is the last file that it saves, and only a folder that is
// saved is deleted.
func (s *supervisor) moveToMemory(set settings) error {
	if fi, err := os.Lstat(s.dir()); err == nil && fi.IsDir() {
		if _, err := os.Stat(filepath.Join(s.diskDir(), configName)); errors.Is(err, fs.ErrNotExist) {
			if err := s.save(set, s.dir()); err != nil {
				return err
			}
		}
	}
	if err := os.RemoveAll(s.dir()); err != nil {
		return err
	}
	if err := os.Symlink(s.memDir, s.dir()); err != nil {
		return err
	}
	log.Print("the token of the daemon is only in memory now")
	return nil
}

func box(set settings) *seal.Box {
	b := &seal.Box{}
	if set.SealKey != "" {
		if err := b.Use(set.SealKey, true); err != nil {
			log.Print(err)
		}
	}
	return b
}

// load fills the folder in memory with what the disk has.
func (s *supervisor) load(set settings) error {
	for _, name := range []string{daemonIDName, pageMark} {
		b, err := os.ReadFile(filepath.Join(s.diskDir(), name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = writeFile(filepath.Join(s.memDir, name), b)
		}
		if err != nil {
			return err
		}
	}
	conf, err := readConfig(s.diskDir())
	if err != nil {
		return err
	}
	if v, _ := conf["token"].(string); v != "" {
		plain, err := box(set).Open(tokenField, []byte(v))
		switch {
		case errors.Is(err, seal.ErrNoKey):
			return err // the next settings of the adapter have the key
		case err != nil:
			log.Printf("the saved token of the daemon: %v", err)
			delete(conf, "token")
		default:
			conf["token"] = string(plain)
		}
	}
	return writeConfig(s.memDir, conf)
}

// forget removes the token of the page, when there are no settings any more.
func (s *supervisor) forget(set settings) error {
	if _, err := os.Lstat(s.dir()); errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(s.diskDir()); errors.Is(err, fs.ErrNotExist) {
			return nil // there never was a daemon
		}
	}
	if err := s.prepare(set); err != nil {
		return err
	}
	defer s.keep(set)
	return forgetPageToken(s.dir())
}

// keep saves the changes of the daemon and of a sign-in by hand, when the folder is in
// memory.
func (s *supervisor) keep(set settings) {
	if !s.inMemory() {
		return
	}
	if err := s.save(set, s.memDir); err != nil {
		log.Printf("save the files of the daemon: %v", err)
	}
}

// save writes what must stay of the folder from to the disk, if it changed.
func (s *supervisor) save(set settings, from string) error {
	conf, err := readConfig(from)
	if err != nil {
		return err
	}
	id, err := readOptional(filepath.Join(from, daemonIDName))
	if err != nil {
		return err
	}
	mark, err := readOptional(filepath.Join(from, pageMark))
	if err != nil {
		return err
	}
	plain, err := json.Marshal(conf)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(append(append(plain, id...), mark...))
	now := hex.EncodeToString(sum[:])
	if now == s.saved {
		return nil
	}
	if token, _ := conf["token"].(string); token != "" {
		if token == set.Token || isPageToken(from, token) {
			delete(conf, "token")
		} else {
			v, err := box(set).Close(tokenField, []byte(token))
			if err != nil {
				return err
			}
			if !seal.Sealed(v) {
				return errors.New("there is no key for the token of the daemon")
			}
			conf["token"] = string(v)
		}
	}
	if err := os.MkdirAll(s.diskDir(), 0o700); err != nil {
		return err
	}
	if len(id) > 0 {
		if err := writeFile(filepath.Join(s.diskDir(), daemonIDName), id); err != nil {
			return err
		}
	}
	if len(mark) > 0 {
		err = writeFile(filepath.Join(s.diskDir(), pageMark), mark)
	} else if err = os.Remove(filepath.Join(s.diskDir(), pageMark)); errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return err
	}
	if err := writeConfig(s.diskDir(), conf); err != nil {
		return err
	}
	s.saved = now
	return nil
}

func readOptional(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}
