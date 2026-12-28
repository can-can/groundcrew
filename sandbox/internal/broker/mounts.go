// Package broker runs claude inside per-key OpenSandbox sandboxes for claude-shim.
package broker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// Mount is one subPath of the work volume mounted at MountPath in a sandbox.
type Mount struct {
	SubPath   string `json:"sub_path"`
	MountPath string `json:"mount_path"`
}

// MountsFor maps the paths of a request for k to env-root mounts under root (envRoot).
// Any other path, or a path whose resolved form leaves root or its env root, is an error.
func MountsFor(k key.Key, paths []string, root string, evalSymlinks func(string) (string, error)) ([]Mount, error) {
	root = filepath.Clean(root)
	seen := map[string]Mount{}
	for _, p := range paths {
		m, err := mountFor(k, p, root, evalSymlinks)
		if err != nil {
			return nil, err
		}
		seen[m.SubPath] = m
	}
	out := make([]Mount, 0, len(seen))
	for _, m := range seen {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SubPath < out[j].SubPath })
	return out, nil
}

func mountFor(k key.Key, p, root string, evalSymlinks func(string) (string, error)) (Mount, error) {
	if !filepath.IsAbs(p) {
		return Mount{}, fmt.Errorf("path %q is not absolute", p)
	}
	c := filepath.Clean(p)
	sub, ok := envRoot(k, c, root)
	if !ok {
		return Mount{}, fmt.Errorf("path %q is not in a folder of the platform %s: %s", p, k.Platform, strings.ReplaceAll(foldersOf(k), "/work/", root+"/"))
	}
	env := filepath.Join(root, sub)
	resolved, err := resolveExisting(c, evalSymlinks)
	if err != nil {
		return Mount{}, fmt.Errorf("resolve %q: %w", p, err)
	}
	if !within(resolved, env) {
		return Mount{}, fmt.Errorf("path %q resolves to %q, outside %s", p, resolved, env)
	}
	return Mount{SubPath: sub, MountPath: env}, nil
}

// foldersOf names the folders that a task of k can use, for the text of an error.
func foldersOf(k key.Key) string {
	switch k.Platform {
	case key.PlatformMultica:
		return "/work/ws/<a>/<b> (<a> is not local, and does not start with p-) or /work/claude/<agent>"
	case key.PlatformLocal:
		return "/work/ws/local/<task> or /work/claude/<agent>"
	}
	return "/work/ws/p-" + k.Platform + "/" + k.ID()
}

// envRoot returns the env-root subPath (relative to root) of the clean path c. A
// platform has no path into the folders of another one.
func envRoot(k key.Key, c, root string) (string, bool) {
	rel, err := filepath.Rel(root, c)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	ok := false
	n := 3
	switch {
	case !shortNames(k.Platform):
		ok = len(parts) >= n && parts[0] == "ws" && parts[1] == "p-"+k.Platform && parts[2] == k.ID()
	case parts[0] == "claude":
		n = 2
		ok = len(parts) >= n
	case parts[0] == "ws" && len(parts) >= n:
		ok = !strings.HasPrefix(parts[1], "p-") && (parts[1] == key.PlatformLocal) == (k.Platform == key.PlatformLocal)
	}
	if !ok {
		return "", false
	}
	return filepath.Join(parts[:n]...), true
}

// resolveExisting resolves symlinks in the longest existing prefix of p and
// appends the rest (paths may not exist yet).
func resolveExisting(p string, evalSymlinks func(string) (string, error)) (string, error) {
	rest := ""
	cur := p
	for {
		r, err := evalSymlinks(cur)
		if err == nil {
			return filepath.Join(r, rest), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}
