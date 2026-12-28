package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/testplan"
)

// node is a part of the answer of "xcresulttool get test-results tests".
type node struct {
	Name     string  `json:"name"`
	Type     string  `json:"nodeType"`
	ID       string  `json:"nodeIdentifier"`
	Result   string  `json:"result"`
	Seconds  float64 `json:"durationInSeconds"`
	Children []node  `json:"children"`
}

func (r *runner) path(p ...string) string { return filepath.Join(append([]string{r.root}, p...)...) }

func (r *runner) remove(p string) {
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.RemoveAll(p)
}

// xcresult reads the result of each test method from a result bundle.
func (r *runner) xcresult(ctx context.Context, bundle string) []testplan.MethodResult {
	if ctx.Err() != nil {
		return nil
	}
	if _, err := os.Stat(bundle); err != nil {
		return nil
	}
	out, err := r.xcrun(ctx, 3*time.Minute, "xcresulttool", "get", "test-results", "tests", "--compact", "--path", bundle)
	if err != nil {
		r.say("read %s: %s", filepath.Base(bundle), oneLine(err.Error(), 200))
		return nil
	}
	if i := strings.IndexByte(out, '{'); i > 0 {
		out = out[i:]
	}
	var top struct {
		Nodes []node `json:"testNodes"`
	}
	if err := json.NewDecoder(strings.NewReader(out)).Decode(&top); err != nil {
		return nil
	}
	var ms []testplan.MethodResult
	var walk func(n node, target string)
	walk = func(n node, target string) {
		if strings.HasSuffix(n.Type, "test bundle") {
			target = n.Name
		}
		if n.Type != "Test Case" {
			for _, c := range n.Children {
				walk(c, target)
			}
			return
		}
		m := testplan.MethodResult{ID: target + "/" + strings.TrimSuffix(n.ID, "()"), Seconds: n.Seconds, State: testplan.NotRun}
		switch n.Result {
		case "Passed", "Expected Failure":
			m.State = testplan.Passed
		case "Failed":
			m.State = testplan.Failed
		case "Skipped":
			m.State = testplan.Skipped
		}
		m.Reason = message(n)
		ms = append(ms, m)
	}
	for _, n := range top.Nodes {
		walk(n, "")
	}
	return ms
}

func message(n node) string {
	if n.Type == "Failure Message" {
		return n.Name
	}
	for _, c := range n.Children {
		if s := message(c); s != "" {
			return s
		}
	}
	return ""
}

var (
	caseRe  = regexp.MustCompile(`Test Case '-\[(\w+)\.(\w+) (\w+)\]' (passed|failed|skipped) \(([0-9.]+) seconds\)`)
	faultRe = regexp.MustCompile(`error: -\[(\w+)\.(\w+) (\w+)\] : (.*)`)
)

// logMethods reads the results of the test methods from an xcodebuild log.
func logMethods(ls []string) []testplan.MethodResult {
	why := map[string]string{}
	var out []testplan.MethodResult
	for _, l := range ls {
		if m := faultRe.FindStringSubmatch(l); m != nil {
			id := m[1] + "/" + m[2] + "/" + m[3]
			if why[id] == "" {
				why[id] = m[4]
			}
			continue
		}
		if m := caseRe.FindStringSubmatch(l); m != nil {
			s, _ := strconv.ParseFloat(m[5], 64)
			id := m[1] + "/" + m[2] + "/" + m[3]
			out = append(out, testplan.MethodResult{ID: id, State: m[4], Seconds: s, Reason: why[id]})
		}
	}
	return out
}

// failurePictures gets the picture at the failure of each failed method, and
// keeps the result bundle for the agent.
func (r *runner) failurePictures(ctx context.Context, bundle string, d *device) map[string]string {
	out := map[string]string{}
	dir := r.path(gcDir, "results", d.name+"-attachments")
	r.remove(dir)
	if _, err := r.xcrun(ctx, 3*time.Minute, "xcresulttool", "export", "attachments", "--only-failures", "--path", bundle, "--output-path", dir); err == nil {
		var man []struct {
			Test  string `json:"testIdentifier"`
			Files []struct {
				Name string `json:"exportedFileName"`
			} `json:"attachments"`
		}
		b, _ := os.ReadFile(filepath.Join(dir, "manifest.json"))
		_ = json.Unmarshal(b, &man)
		for _, t := range man {
			id := strings.TrimSuffix(t.Test, "()")
			for _, f := range t.Files {
				switch strings.ToLower(filepath.Ext(f.Name)) {
				case ".png", ".jpg", ".jpeg", ".heic":
				default:
					continue
				}
				if to := r.picture(ctx, filepath.Join(dir, filepath.Base(f.Name)), "failures/"+d.name+"-"+slug(id)); to != "" {
					// The manifest has no target name.
					for _, tg := range r.targets() {
						out[tg+"/"+id] = to
					}
					break
				}
			}
		}
	}
	to := filepath.Join(r.dir, "failures", filepath.Base(bundle))
	_ = os.MkdirAll(filepath.Dir(to), 0o755)
	_ = os.Rename(bundle, to)
	return out
}

// targets gives the test targets of the plan.
func (r *runner) targets() []string {
	var out []string
	for _, e := range r.plan.Tests {
		if e.XCTest != "" {
			t, _, _ := strings.Cut(e.XCTest, "/")
			out = append(out, t)
		}
	}
	return out
}

// picture copies a picture to the results as a JPEG (a PNG of an iPad screen
// is about 5 MB). name has no extension. It gives the path in the results.
func (r *runner) picture(ctx context.Context, from, name string) string {
	to := name + ".jpg"
	_ = os.MkdirAll(filepath.Dir(filepath.Join(r.dir, to)), 0o755)
	_, code, err := r.do(ctx, command{name: "sips", args: []string{"-s", "format", "jpeg", "-s", "formatOptions", "85", from, "--out", filepath.Join(r.dir, to)}})
	if err != nil || code != 0 {
		return ""
	}
	return to
}
