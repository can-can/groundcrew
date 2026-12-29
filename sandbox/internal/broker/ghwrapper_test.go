package broker

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The wrapper of gh in a sandbox tells the proxy the repository of the command.
func TestTheWrapperOfGhGivesTheRepository(t *testing.T) {
	sh, err := exec.LookPath("sh")
	must(t, err)
	wrapper, err := filepath.Abs("../../gh-wrapper.sh")
	must(t, err)
	dir := t.TempDir()
	real := filepath.Join(dir, "gh")
	must(t, os.WriteFile(real, []byte("#!/bin/sh\nprintf '%s|%s|' \"$HTTPS_PROXY\" \"$SSL_CERT_FILE\"\nprintf '%s,' \"$@\"\n"), 0o755))
	repo := func(url string) string {
		d := t.TempDir()
		must(t, exec.Command("git", "init", "-q", d).Run())
		if url != "" {
			must(t, exec.Command("git", "-C", d, "remote", "add", "origin", url).Run())
		}
		return d
	}
	run := func(dir string, env []string, args ...string) string {
		cmd := exec.Command(sh, append([]string{wrapper}, args...)...)
		cmd.Dir = dir
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GC_GH_REAL=" + real}, env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	on := []string{"GC_GH_PROXY=http://x:abc123@10.0.0.2:8191", "GC_GH_CA=/ca.pem"}
	for _, c := range []struct {
		name, origin, want string
		env, args          []string
	}{
		{"the origin", "https://github.com/ada/tool.git", "ada%2Ftool", nil, []string{"pr", "list"}},
		{"the origin with ssh", "git@github.com:ada/my.tool.git", "ada%2Fmy.tool", nil, []string{"pr", "list"}},
		{"-R", "https://github.com/ada/tool", "acme%2Fshop", nil, []string{"pr", "list", "-R", "acme/shop"}},
		{"--repo with a host", "", "acme%2Fshop", nil, []string{"--repo=github.com/acme/shop", "pr", "list"}},
		{"GH_REPO", "https://github.com/ada/tool", "acme%2Fshop", []string{"GH_REPO=acme/shop"}, []string{"pr", "list"}},
		{"no repository", "", "x", nil, []string{"api", "user"}},
		{"not a name", "", "x", nil, []string{"-R", "a b|c/d&e", "api", "user"}},
		{"a folder", "/srv/git/tool.git", "x", nil, []string{"pr", "list"}},
		{name: "a text that looks like a flag", origin: "https://github.com/ada/tool.git", args: []string{"issue", "create", "--body", "-R", "--title", "-Rx/y"}, want: "ada%2Ftool"},
	} {
		want := "http://" + c.want + ":abc123@10.0.0.2:8191|/ca.pem|" + strings.Join(c.args, ",") + ","
		if got := run(repo(c.origin), append(c.env, on...), c.args...); got != want {
			t.Errorf("%s: %s, want %s", c.name, got, want)
		}
	}
	if got := run(repo("https://github.com/ada/tool"), nil, "pr", "list"); got != "||pr,list," {
		t.Errorf("with no proxy: %s", got)
	}
}
