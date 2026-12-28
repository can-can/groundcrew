package brief

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

const (
	agyRuleMaxBytes = 23000
	agyRulePrefix   = "multica-runtime-"
	agyHookMarker   = "__multica_antigravity_hook"

	agyCommandsHeader = "---\n" +
		"trigger: always_on\n" +
		"description: \"The commands of gc-task, the program for the task platform. Read in full before starting.\"\n" +
		"---\n" +
		agyRuleMarker + "\n"

	codexShellEnvBegin = "# BEGIN multica-managed shell-environment"
	codexShellEnvEnd   = "# END multica-managed shell-environment"
)

var codexIncludeOnlyRe = regexp.MustCompile(`(?ms)^(include_only\s*=\s*\[)(.*?)(\])`)
var tomlStringItemRe = regexp.MustCompile(`'[^']*'|"[^"]*"`)

// WorkFolder translates the instruction files of program in dir, and removes the hook of
// Antigravity and the skill multica-platform. home is CODEX_HOME for codex, else "".
// skills: see Instructions.
func WorkFolder(dir, home, program string, skills ...string) (missing []string, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	switch program {
	case "claude":
		if missing, err = translateFile(root, "CLAUDE.md", skills); err != nil {
			return nil, err
		}
		if err = removeDirIfPresent(root, ".claude/skills/multica-platform"); err != nil {
			return nil, err
		}
	case "codex":
		if missing, err = translateFile(root, "AGENTS.md", skills); err != nil {
			return nil, err
		}
		if home != "" {
			if err = cleanCodexHome(home); err != nil {
				return nil, err
			}
		}
	case "grok":
		if missing, err = translateFile(root, "AGENTS.md", skills); err != nil {
			return nil, err
		}
		if err = removeDirIfPresent(root, ".grok/skills/multica-platform"); err != nil {
			return nil, err
		}
	case "agy", "antigravity":
		if missing, err = translateAgyRules(root, skills); err != nil {
			return nil, err
		}
		if err = cleanAgyHooks(root); err != nil {
			return nil, err
		}
		if err = removeDirIfPresent(root, ".agents/skills/multica-platform"); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unknown program %q", program)
	}
	return missing, nil
}

func translateFile(root *os.Root, rel string, skills []string) ([]string, error) {
	rel, err := followLinks(root, rel)
	if err != nil {
		return nil, err
	}
	data, mode, ok, err := readRegular(root, rel)
	if err != nil || !ok {
		return nil, err
	}
	out, missing := Instructions(string(data), skills...)
	if out == string(data) {
		return missing, nil
	}
	return missing, writeAtomic(root, rel, []byte(out), mode)
}

// followLinks gives the file that rel names. Some repositories have AGENTS.md as a link to
// CLAUDE.md, and the daemon writes through the link. root refuses a link out of the folder.
func followLinks(root *os.Root, rel string) (string, error) {
	for range 8 {
		target, err := root.Readlink(rel)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EINVAL) { // no file, or no link
			return rel, nil
		}
		if err != nil {
			return "", err
		}
		if path.IsAbs(target) {
			return "", fmt.Errorf("%s is a link out of the work folder", rel)
		}
		rel = path.Join(path.Dir(rel), target)
	}
	return "", fmt.Errorf("%s has too many links", rel)
}

type agyRuleGroup struct {
	header string
	mode   fs.FileMode
	bodies []string
}

func translateAgyRules(root *os.Root, skills []string) ([]string, error) {
	rulesDir, err := root.OpenRoot(".agents/rules")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer rulesDir.Close()

	f, err := rulesDir.Open(".")
	if err != nil {
		return nil, err
	}
	entries, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, agyRulePrefix) && strings.HasSuffix(name, ".md") {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	var managed []string
	var groups []agyRuleGroup
	for _, name := range names {
		data, mode, ok, err := readRegular(rulesDir, name)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		hdr, body, isManaged := splitAgyRuleHeader(string(data))
		if !isManaged {
			continue
		}
		managed = append(managed, name)
		if len(groups) > 0 && groups[len(groups)-1].header == hdr {
			groups[len(groups)-1].bodies = append(groups[len(groups)-1].bodies, body)
		} else {
			groups = append(groups, agyRuleGroup{header: hdr, mode: mode, bodies: []string{body}})
		}
	}
	if len(managed) == 0 {
		return nil, nil
	}
	if alreadyTranslated(strings.Join(groups[0].bodies, "")) {
		return nil, nil
	}

	seenAll := map[string]bool{}
	seenPerGroup := make([]map[string]bool, len(groups))
	translated := make([]string, len(groups))
	for i, g := range groups {
		joined := strings.Join(g.bodies, "")
		out, seen := translateBodyOnly(joined, skills)
		translated[i] = out
		seenPerGroup[i] = seen
		for k := range seen {
			seenAll[k] = true
		}
	}
	missing := missingMandatory(seenAll)
	if len(missing) > 0 {
		for i, g := range groups {
			joined := strings.Join(g.bodies, "")
			if i == 0 {
				translated[i] = fallbackTranslate(joined, skills)
			} else {
				translated[i] = replaceAllCommands(joined)
			}
		}
	} else {
		for i, seen := range seenPerGroup {
			if seen["## Available Commands"] && !seen["# Multica Agent Runtime"] {
				groups[i].header = agyCommandsHeader
			}
		}
	}

	type outFile struct {
		content string
		mode    fs.FileMode
	}
	var files []outFile
	for i, g := range groups {
		body := strings.TrimSpace(translated[i])
		if body == "" {
			continue
		}
		limit := agyRuleMaxBytes - len(g.header) - 1
		for _, part := range splitRuleBody(body+"\n", limit) {
			files = append(files, outFile{content: g.header + part, mode: g.mode})
		}
	}
	prefix := agyRuleFilePrefix(managed[0])
	managedSet := map[string]bool{}
	for _, old := range managed {
		managedSet[old] = true
	}
	keepSet := map[string]bool{}
	for i, of := range files {
		name := fmt.Sprintf("%s%02d.md", prefix, i+1)
		// Never overwrite an unmanaged file that happens to share the name.
		if !managedSet[name] {
			if _, err := rulesDir.Lstat(name); err == nil {
				return nil, fmt.Errorf("refusing to overwrite unmanaged rule file %s", name)
			}
		}
		if err := writeAtomic(rulesDir, name, []byte(of.content), of.mode); err != nil {
			return nil, err
		}
		keepSet[name] = true
	}
	for _, old := range managed {
		if !keepSet[old] {
			if err := rulesDir.Remove(old); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
		}
	}
	return missing, nil
}

// agyRuleFilePrefix returns the prefix before the trailing NN.md digits
// (e.g. "multica-runtime-" or "multica-runtime-1-").
func agyRuleFilePrefix(name string) string {
	base := strings.TrimSuffix(name, ".md")
	if idx := strings.LastIndexByte(base, '-'); idx >= 0 {
		return base[:idx+1]
	}
	return agyRulePrefix
}

// splitRuleBody splits s into UTF-8 chunks of at most limit bytes on paragraph or line boundaries.
func splitRuleBody(s string, limit int) []string {
	if limit <= 0 || len(s) <= limit {
		return []string{s}
	}
	var parts []string
	for len(s) > limit {
		cut := strings.LastIndex(s[:limit], "\n\n")
		if cut > 0 {
			cut += 2
		} else if nl := strings.LastIndexByte(s[:limit], '\n'); nl > 0 {
			cut = nl + 1
		} else {
			cut = limit
			for cut > 0 && !utf8.RuneStart(s[cut]) {
				cut--
			}
			if cut == 0 {
				cut = limit
			}
		}
		parts = append(parts, s[:cut])
		s = s[cut:]
	}
	if s != "" {
		parts = append(parts, s)
	}
	return parts
}

func cleanAgyHooks(root *os.Root) error {
	const rel = ".agents/hooks.json"
	data, mode, ok, err := readRegular(root, rel)
	if err != nil || !ok {
		return err
	}
	if !bytes.Contains(data, []byte(agyHookMarker)) {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	removed := filterHooksMap(doc)
	if !removed {
		return nil
	}
	if len(doc) == 0 {
		if err := root.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(root, rel, append(out, '\n'), mode)
}

func filterHooksMap(m map[string]any) bool {
	removed := false
	for k, v := range m {
		switch x := v.(type) {
		case map[string]any:
			if filterHooksMap(x) {
				removed = true
				if len(x) == 0 {
					delete(m, k)
				}
			}
		case []any:
			kept := make([]any, 0, len(x))
			sliceChanged := false
			for _, item := range x {
				if entry, ok := item.(map[string]any); ok {
					if cmd, ok := entry["command"].(string); ok && strings.Contains(cmd, agyHookMarker) {
						sliceChanged = true
						continue
					}
					if filterHooksMap(entry) {
						sliceChanged = true
					}
				}
				kept = append(kept, item)
			}
			if sliceChanged {
				removed = true
				if len(kept) == 0 {
					delete(m, k)
				} else {
					m[k] = kept
				}
			}
		}
	}
	return removed
}

func cleanCodexHome(home string) error {
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()

	if err := removeDirIfPresent(root, "skills/multica-platform"); err != nil {
		return err
	}
	data, mode, ok, err := readRegular(root, "config.toml")
	if err != nil || !ok {
		return err
	}
	out, changed := stripCodexMulticaEnv(string(data))
	if !changed {
		return nil
	}
	return writeAtomic(root, "config.toml", []byte(out), mode)
}

func stripCodexMulticaEnv(src string) (string, bool) {
	b := strings.Index(src, codexShellEnvBegin)
	if b < 0 {
		return src, false
	}
	e := strings.Index(src[b:], codexShellEnvEnd)
	if e < 0 {
		return src, false
	}
	block := src[b : b+e]
	m := codexIncludeOnlyRe.FindStringSubmatchIndex(block)
	if m == nil {
		return src, false
	}
	rawItems := block[m[4]:m[5]]
	tokens := tomlStringItemRe.FindAllString(rawItems, -1)
	var kept []string
	changed := false
	for _, tok := range tokens {
		name := strings.Trim(tok, `"'`)
		if strings.HasPrefix(strings.ToUpper(name), "MULTICA_") {
			changed = true
			continue
		}
		kept = append(kept, tok)
	}
	if !changed {
		return src, false
	}
	newBlock := block[:m[4]] + strings.Join(kept, ", ") + block[m[5]:]
	return src[:b] + newBlock + src[b+e:], true
}

func readRegular(root *os.Root, rel string) ([]byte, fs.FileMode, bool, error) {
	st, err := root.Lstat(rel)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, 0, false, nil
		}
		return nil, 0, false, err
	}
	if st.Mode()&fs.ModeSymlink != 0 {
		return nil, 0, false, fmt.Errorf("%s is a symlink", rel)
	}
	if !st.Mode().IsRegular() {
		return nil, 0, false, nil
	}
	b, err := root.ReadFile(rel)
	if err != nil {
		return nil, 0, false, err
	}
	return b, st.Mode().Perm(), true, nil
}

func writeAtomic(root *os.Root, rel string, data []byte, mode fs.FileMode) error {
	dir, base := path.Split(rel)
	tmp := path.Join(dir, "."+base+".gc-brief.tmp")
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	err = errors.Join(werr, f.Chmod(mode), f.Close())
	if err == nil {
		err = root.Rename(tmp, rel)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

func removeDirIfPresent(root *os.Root, rel string) error {
	err := root.RemoveAll(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
