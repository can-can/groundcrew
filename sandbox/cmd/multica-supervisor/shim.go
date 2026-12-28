package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The shim is the program that the daemon starts for each task. It comes from
// the adapter, so that a new version of the adapter does not need a new container
// of the daemon, which would end its tasks. A shim that is active continues: it
// keeps its old file.

const (
	shimName = "claude-shim"
	maxShim  = 100 << 20
)

// shimLinks are the other names of the shim: the name selects the program.
var shimLinks = []string{"codex-shim", "agy-shim", "grok-shim"}

// errNoShim: the adapter answers, but it is a version that gives no shim.
var errNoShim = errors.New("the adapter has no shim")

// updateShim puts the shim of the adapter into s.binDir. When there is none, it
// uses the shim of the image. A fault changes nothing.
func (s *supervisor) updateShim(ctx context.Context) {
	if s.binDir == "" {
		return
	}
	have := fileSum(filepath.Join(s.binDir, shimName))
	b, err := s.fetchShim(ctx, have)
	if errors.Is(err, errNoShim) || err != nil && have == "" {
		log.Printf("the shim of the image is used: %v", err)
		if b, err = os.ReadFile(s.imageShim); err == nil && sum(b) == have {
			b = nil
		}
	}
	if err == nil && b != nil {
		err = s.installShim(b)
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("the shim is not updated: %v", err)
	}
}

// fetchShim gets the shim of the adapter, or nil when it has the sum have.
func (s *supervisor) fetchShim(ctx context.Context, have string) ([]byte, error) {
	token, err := os.ReadFile(s.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("read the token of the adapter: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, pollTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.adapterURL+"/v1/shim", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-GC-Token", strings.TrimSpace(string(token)))
	if have != "" {
		req.Header.Set("If-None-Match", `"`+have+`"`)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified:
		return nil, nil
	case http.StatusNotFound:
		return nil, errNoShim
	default:
		return nil, fmt.Errorf("the adapter answers %s", res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxShim))
	if err != nil {
		return nil, err
	}
	if want := strings.Trim(res.Header.Get("ETag"), `"`); sum(b) != want {
		return nil, errors.New("the file from the adapter has a wrong checksum")
	}
	return b, nil
}

// installShim checks the program b and replaces the shim in one step.
func (s *supervisor) installShim(b []byte) error {
	if err := os.MkdirAll(s.binDir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(s.binDir, ".new-"+shimName)
	defer os.Remove(tmp) // no effect after the rename
	if err := os.WriteFile(tmp, b, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, tmp, "--shim-check").CombinedOutput(); err != nil {
		return fmt.Errorf("the new shim does not start: %v %s", err, cut(string(out)))
	}
	if err := os.Rename(tmp, filepath.Join(s.binDir, shimName)); err != nil {
		return err
	}
	for _, name := range shimLinks {
		link := filepath.Join(s.binDir, name)
		if to, _ := os.Readlink(link); to == shimName {
			continue
		}
		if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := os.Symlink(shimName, link); err != nil {
			return err
		}
	}
	log.Printf("the shim %.12s is used for the next tasks", sum(b))
	return nil
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// fileSum gives the SHA-256 of the file, or "" when it cannot be read.
func fileSum(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return sum(b)
}
