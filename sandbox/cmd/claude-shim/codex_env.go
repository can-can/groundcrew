package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// brokerShellEnv are env names that the broker adds in the sandbox (GH_TOKEN
// from its secret files; GC_JOBS_URL and GC_JOBS_TOKEN for macos-run).
// The daemon cannot know them, so its Codex shell allow list
// (shell_environment_policy.include_only in codex-home/config.toml) does not
// have them, and Codex removes them from the commands it runs.
var brokerShellEnv = []string{"GH_TOKEN", "GC_JOBS_URL", "GC_JOBS_TOKEN",
	// The GitHub proxy (githubProxyEnv in the broker).
	"GC_GH_PROXY", "GC_GH_CA", "GIT_CONFIG_COUNT",
	"GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_CONFIG_KEY_1", "GIT_CONFIG_VALUE_1",
	// The author of the commits (gitidentity.go in the broker).
	"GIT_CONFIG_SYSTEM"}

const (
	shellEnvBegin = "# BEGIN multica-managed shell-environment"
	shellEnvEnd   = "# END multica-managed shell-environment"
)

var includeOnlyRe = regexp.MustCompile(`(?m)^(include_only\s*=\s*\[)(.*)\]\s*$`)

// addBrokerShellEnv adds brokerShellEnv to the include_only list in the
// daemon-managed block of src. It returns src unchanged when there is no
// block or no list (then Codex has no allow list, or the format is unknown).
func addBrokerShellEnv(src string) (string, bool) {
	b := strings.Index(src, shellEnvBegin)
	if b < 0 {
		return src, false
	}
	e := strings.Index(src[b:], shellEnvEnd)
	if e < 0 {
		return src, false
	}
	block := src[b : b+e]
	m := includeOnlyRe.FindStringSubmatchIndex(block)
	if m == nil {
		return src, false
	}
	items := block[m[4]:m[5]]
	var add []string
	for _, n := range brokerShellEnv {
		if !regexp.MustCompile(`['"]` + n + `['"]`).MatchString(items) {
			add = append(add, "'"+n+"'")
		}
	}
	if len(add) == 0 {
		return src, true
	}
	sep := ", "
	if strings.TrimSpace(items) == "" {
		sep = ""
	}
	newItems := strings.TrimRight(items, " ") + sep + strings.Join(add, ", ")
	newBlock := block[:m[4]] + newItems + block[m[5]:]
	return src[:b] + newBlock + src[b+e:], true
}

// patchCodexShellEnv applies addBrokerShellEnv to codexHome/config.toml. A
// failure is a warning only: the run works, but gh has no token.
func patchCodexShellEnv(codexHome string, stderr io.Writer) {
	p := filepath.Join(filepath.Clean(codexHome), "config.toml")
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		return
	}
	b, err := os.ReadFile(p)
	if err != nil {
		fmt.Fprintf(stderr, "codex-shim: warning: read %s: %v\n", p, err)
		return
	}
	out, ok := addBrokerShellEnv(string(b))
	if !ok {
		if strings.Contains(string(b), shellEnvBegin) {
			fmt.Fprintf(stderr, "codex-shim: warning: unknown shell_environment_policy format in %s; GH_TOKEN and the macos-run env stay hidden from Codex commands\n", p)
		}
		return
	}
	if out == string(b) {
		return
	}
	if err := os.WriteFile(p, []byte(out), st.Mode().Perm()); err != nil {
		fmt.Fprintf(stderr, "codex-shim: warning: write %s: %v\n", p, err)
	}
}
