package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/multica/brief"
)

// kindsFile has, for the ID of each run, what it is.
const kindsFile = "kinds.json"

// checkAll translates each record in dir as the shim does it, and says what is wrong. The
// translated files and messages go to a new folder in dir, for a person who reads them.
func checkAll(dir string, w io.Writer) error {
	b, err := os.ReadFile(filepath.Join(dir, kindsFile))
	if err != nil {
		return err
	}
	var kinds map[string]string
	if err := json.Unmarshal(b, &kinds); err != nil {
		return err
	}
	results, err := os.MkdirTemp(dir, "translated-")
	if err != nil {
		return err
	}
	var lines []string
	bad := 0
	for id, kind := range kinds {
		found, err := filepath.Glob(filepath.Join(dir, "*-"+id))
		if err != nil {
			return err
		}
		if len(found) != 1 {
			lines = append(lines, fmt.Sprintf("FAIL  %s: the run %s has no record", kind, id))
			bad++
			continue
		}
		program, _, _ := strings.Cut(filepath.Base(found[0]), "-")
		faults, err := checkRecord(found[0], program, filepath.Join(results, filepath.Base(found[0])))
		if err != nil {
			return fmt.Errorf("%s: %w", found[0], err)
		}
		if len(faults) == 0 {
			lines = append(lines, fmt.Sprintf("ok    %s, %s", kind, program))
			continue
		}
		bad++
		lines = append(lines, fmt.Sprintf("FAIL  %s, %s:\n        %s", kind, program, strings.Join(faults, "\n        ")))
	}
	slices.Sort(lines)
	fmt.Fprintf(w, "%s\nThe translated texts: %s\n", strings.Join(lines, "\n"), results)
	if bad > 0 {
		return fmt.Errorf("%d of %d runs have a fault. Change sandbox/internal/multica/brief before you use this version of Multica", bad, len(kinds))
	}
	return nil
}

// checkRecord translates one record from dir into the folder to, and gives the faults.
func checkRecord(dir, program, to string) ([]string, error) {
	work, home := filepath.Join(to, "work"), ""
	if err := os.CopyFS(work, os.DirFS(filepath.Join(dir, "work"))); err != nil {
		return nil, err
	}
	if program == "codex" {
		home = filepath.Join(to, "codex-home")
		if err := os.CopyFS(home, os.DirFS(filepath.Join(dir, "codex-home"))); err != nil {
			return nil, err
		}
	}
	missing, err := brief.WorkFolder(work, home, program)
	if err != nil {
		return nil, err
	}
	var faults []string
	for _, m := range missing {
		faults = append(faults, "section not found: "+m)
	}
	files, err := checkFiles(to)
	if err != nil {
		return nil, err
	}
	texts, err := messageTexts(dir, program)
	if err != nil {
		return nil, err
	}
	for _, t := range texts {
		for _, c := range brief.Leftover(t) {
			faults = append(faults, "in the message: "+c)
		}
		for _, l := range brief.SkillReferences(t) {
			faults = append(faults, "the message names a skill that is not in the sandbox: "+l)
		}
	}
	if err := os.WriteFile(filepath.Join(to, "messages.txt"), []byte(strings.Join(texts, "\n----\n")), 0o600); err != nil {
		return nil, err
	}
	return append(faults, files...), nil
}

// checkFiles looks at the translated files.
func checkFiles(dir string) ([]string, error) {
	var faults []string
	var all strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			if d.Name() == "multica-platform" {
				faults = append(faults, "the skill is still there: "+rel)
				return fs.SkipDir
			}
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		all.Write(b)
		for _, c := range brief.Leftover(string(b)) {
			faults = append(faults, rel+": "+c)
		}
		for _, l := range brief.SkillReferences(string(b)) {
			faults = append(faults, rel+" names a skill that is not in the sandbox: "+l)
		}
		if d.Name() == "hooks.json" && bytes.Contains(b, []byte("multica")) || d.Name() == "config.toml" && bytes.Contains(b, []byte("MULTICA_")) {
			faults = append(faults, rel+" still has a part of Multica")
		}
		if strings.HasPrefix(d.Name(), "multica-runtime-") && len(b) > 24000 {
			faults = append(faults, fmt.Sprintf("%s has %d bytes: Antigravity cuts a rule file after 24000", rel, len(b)))
		}
		if strings.HasPrefix(d.Name(), "multica-runtime-") && bytes.Contains(b, []byte("trigger: model_decision")) {
			faults = append(faults, rel+" still has trigger: model_decision")
		}
		return nil
	})
	if !strings.Contains(all.String(), strings.TrimSpace(brief.Notice)) {
		faults = append(faults, "no file has the new first section")
	}
	for line := range strings.Lines(ownerRules) {
		if !strings.Contains(line, "multica ") && !strings.Contains(all.String(), line) {
			faults = append(faults, fmt.Sprintf("a line of the owner is not there: %q", strings.TrimSpace(line)))
		}
	}
	return faults, err
}

// messageTexts gives each text that the program gets while it runs, translated.
func messageTexts(dir, program string) ([]string, error) {
	if program == "agy" { // its message is an argument
		b, err := os.ReadFile(filepath.Join(dir, "argv.json"))
		if err != nil {
			return nil, err
		}
		var args []string
		if err := json.Unmarshal(b, &args); err != nil {
			return nil, err
		}
		for i := range args {
			args[i] = brief.Message(args[i])
		}
		return args, nil
	}
	b, err := os.ReadFile(filepath.Join(dir, "stdin.ndjson"))
	if err != nil {
		return nil, err
	}
	if !bytes.Contains(b, []byte("Multica workspace")) {
		return nil, errors.New("the record has no message of Multica")
	}
	var texts []string
	dec := json.NewDecoder(brief.Stdin(bytes.NewReader(b)))
	for {
		var v any
		if err := dec.Decode(&v); err == io.EOF {
			return texts, nil
		} else if err != nil {
			return nil, err
		}
		texts = appendTexts(texts, v)
	}
}

func appendTexts(texts []string, v any) []string {
	switch v := v.(type) {
	case string:
		return append(texts, v)
	case []any:
		for _, x := range v {
			texts = appendTexts(texts, x)
		}
	case object:
		for _, x := range v {
			texts = appendTexts(texts, x)
		}
	}
	return texts
}
