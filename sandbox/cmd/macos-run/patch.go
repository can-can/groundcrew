package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

func gitOut(dir string, env []string, args ...string) (string, error) {
	x := exec.Command("git", append([]string{"-C", dir}, args...)...)
	x.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	x.Stderr = &stderr
	out, err := x.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

var ghURLRe = regexp.MustCompile(`^(?:https://(?:[^@/]+@)?github\.com/|git@github\.com:|ssh://git@github\.com/)([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+?)(?:\.git)?/?$`)

// gitRepo returns owner/name of the GitHub origin of the repo at dir.
func gitRepo(dir string) (string, error) {
	u, err := gitOut(dir, nil, "remote", "get-url", "origin")
	if err != nil {
		return "", fmt.Errorf("the repo has no origin remote: %v", err)
	}
	m := ghURLRe.FindStringSubmatch(u)
	if m == nil {
		return "", fmt.Errorf("origin %q is not a github.com repo", u)
	}
	return m[1] + "/" + m[2], nil
}

// gitBase returns the newest commit of HEAD that is on a remote branch: the
// parent of the oldest commit that is only local, or HEAD itself.
func gitBase(dir string) (string, error) {
	local, err := gitOut(dir, nil, "rev-list", "--topo-order", "HEAD", "--not", "--remotes")
	if err != nil {
		return "", err
	}
	if local == "" {
		return gitOut(dir, nil, "rev-parse", "HEAD")
	}
	lines := strings.Split(local, "\n")
	oldest := lines[len(lines)-1]
	base, err := gitOut(dir, nil, "rev-parse", "--verify", "--quiet", oldest+"^")
	if err != nil || base == "" {
		return "", fmt.Errorf("no commit of this branch is on GitHub: push the branch first (git push -u origin HEAD)")
	}
	return base, nil
}

// gitPatch returns one binary diff from base to the work tree, with local
// commits, changes and new files (not ignored ones). The real index is not
// changed.
func gitPatch(dir, base string) ([]byte, error) {
	tmp, err := os.CreateTemp("", "macos-run-index-*")
	if err != nil {
		return nil, err
	}
	tmp.Close()
	defer os.Remove(tmp.Name())
	env := []string{"GIT_INDEX_FILE=" + tmp.Name()}
	if _, err := gitOut(dir, env, "read-tree", "HEAD"); err != nil {
		return nil, err
	}
	if _, err := gitOut(dir, env, "add", "-A"); err != nil {
		return nil, err
	}
	x := exec.Command("git", "-C", dir, "diff", "--cached", "--binary", "--no-color", "--no-ext-diff", base)
	x.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	x.Stderr = &stderr
	out, err := x.Output()
	if err != nil {
		return nil, fmt.Errorf("git diff: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// checkArtifact refuses paths that leave the repo.
func checkArtifact(a string) error {
	c := filepath.Clean(a)
	if a == "" || filepath.IsAbs(a) || c == ".." || strings.HasPrefix(c, "../") {
		return fmt.Errorf("--artifact %q must be a path in the repo", a)
	}
	return nil
}
