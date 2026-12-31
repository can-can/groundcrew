// Package wflint checks GitHub Actions workflow files for mistakes that YAML
// syntax checks do not catch:
//   - dynamic expressions interpolated directly into run: shell commands
//   - disallowed contexts (such as runner.temp or steps.*) in workflow/job env
//   - caller jobs missing permissions required by local reusable workflows
//   - stale cosign v2 trusted_root.json paths
package wflint

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Issue describes one problem found in a workflow file.
type Issue struct {
	File    string
	Line    int
	Message string
}

func (i Issue) String() string {
	if i.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", i.File, i.Line, i.Message)
	}
	return fmt.Sprintf("%s: %s", i.File, i.Message)
}

var (
	exprRe      = regexp.MustCompile(`\$\{\{([\s\S]*?)\}\}`)
	ctxIdentRe  = regexp.MustCompile(`\b([a-zA-Z_][a-zA-Z0-9_]*)\s*(?:\.|\[)`)
	singleQuote = regexp.MustCompile(`'[^']*'`)
)

const staleTrustedRoot = ".sigstore/root/targets/trusted_root.json"

type workflowDoc struct {
	Path     string
	Root     *yaml.Node
	Perms    map[string]string
	HasPerms bool
	Jobs     map[string]*jobDoc
	Raw      string
}

type jobDoc struct {
	Name     string
	Line     int
	Node     *yaml.Node
	Uses     string
	UsesLine int
	Perms    map[string]string
	HasPerms bool
	Env      *yaml.Node
	Steps    *yaml.Node
	Needs    []string
}

// CheckDir validates every .yml/.yaml workflow file in dir.
func CheckDir(dir string) ([]Issue, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(e.Name(), ".yml") || strings.HasSuffix(e.Name(), ".yaml") {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)

	docs := map[string]*workflowDoc{}
	var issues []Issue
	for _, name := range names {
		full := filepath.Join(dir, name)
		raw, err := os.ReadFile(full)
		if err != nil {
			return nil, err
		}
		doc, parseIssues := parseWorkflow(name, string(raw))
		issues = append(issues, parseIssues...)
		if doc != nil {
			docs[name] = doc
		}
	}

	for _, name := range names {
		doc := docs[name]
		if doc == nil {
			continue
		}
		issues = append(issues, checkWorkflow(doc, docs)...)
	}
	return issues, nil
}

func parseWorkflow(name, raw string) (*workflowDoc, []Issue) {
	var root yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &root); err != nil {
		return nil, []Issue{{File: name, Message: fmt.Sprintf("invalid YAML: %v", err)}}
	}
	if len(root.Content) == 0 || root.Content[0].Kind != yaml.MappingNode {
		return nil, []Issue{{File: name, Message: "workflow root must be a YAML mapping"}}
	}
	top := root.Content[0]
	doc := &workflowDoc{
		Path: name,
		Root: top,
		Jobs: map[string]*jobDoc{},
		Raw:  raw,
	}
	var issues []Issue

	if pNode := mapGet(top, "permissions"); pNode != nil {
		doc.HasPerms = true
		p, pErr := parsePermissions(pNode)
		if pErr != nil {
			issues = append(issues, Issue{File: name, Line: pNode.Line, Message: pErr.Error()})
		} else {
			doc.Perms = p
		}
	}

	jobsNode := mapGet(top, "jobs")
	if jobsNode == nil || jobsNode.Kind != yaml.MappingNode || len(jobsNode.Content) == 0 {
		issues = append(issues, Issue{File: name, Message: "workflow has no jobs"})
		return doc, issues
	}
	for i := 0; i+1 < len(jobsNode.Content); i += 2 {
		kNode, vNode := jobsNode.Content[i], jobsNode.Content[i+1]
		if vNode.Kind != yaml.MappingNode {
			issues = append(issues, Issue{File: name, Line: kNode.Line, Message: fmt.Sprintf("job %q must be a mapping", kNode.Value)})
			continue
		}
		jd := &jobDoc{
			Name:  kNode.Value,
			Line:  kNode.Line,
			Node:  vNode,
			Env:   mapGet(vNode, "env"),
			Steps: mapGet(vNode, "steps"),
		}
		if u := mapGet(vNode, "uses"); u != nil && u.Kind == yaml.ScalarNode {
			jd.Uses = u.Value
			jd.UsesLine = u.Line
		}
		if pNode := mapGet(vNode, "permissions"); pNode != nil {
			jd.HasPerms = true
			p, pErr := parsePermissions(pNode)
			if pErr != nil {
				issues = append(issues, Issue{File: name, Line: pNode.Line, Message: fmt.Sprintf("job %q: %v", jd.Name, pErr)})
			} else {
				jd.Perms = p
			}
		}
		if nNode := mapGet(vNode, "needs"); nNode != nil {
			switch nNode.Kind {
			case yaml.ScalarNode:
				jd.Needs = []string{nNode.Value}
			case yaml.SequenceNode:
				for _, item := range nNode.Content {
					if item.Kind == yaml.ScalarNode {
						jd.Needs = append(jd.Needs, item.Value)
					}
				}
			}
		}
		doc.Jobs[jd.Name] = jd
	}
	return doc, issues
}

func checkWorkflow(doc *workflowDoc, all map[string]*workflowDoc) []Issue {
	var issues []Issue

	// Rule 4: stale cosign v2 trusted_root.json path.
	for idx, line := range strings.Split(doc.Raw, "\n") {
		if strings.Contains(line, staleTrustedRoot) {
			issues = append(issues, Issue{
				File:    doc.Path,
				Line:    idx + 1,
				Message: "cosign 3 stores trusted_root.json under .sigstore/root/tuf-repo-cdn.sigstore.dev/targets/trusted_root.json, not .sigstore/root/targets/trusted_root.json",
			})
		}
	}

	// Rule 2 (workflow env): only github, vars, inputs are valid at workflow env level.
	if wEnv := mapGet(doc.Root, "env"); wEnv != nil {
		issues = append(issues, checkEnvContexts(doc.Path, "workflow env", wEnv, []string{"runner", "steps", "needs", "strategy", "matrix", "secrets", "job", "jobs"})...)
	}

	jobNames := make([]string, 0, len(doc.Jobs))
	for name := range doc.Jobs {
		jobNames = append(jobNames, name)
	}
	slices.Sort(jobNames)

	for _, name := range jobNames {
		j := doc.Jobs[name]

		// Verify job needs reference existing jobs.
		for _, dep := range j.Needs {
			if _, ok := doc.Jobs[dep]; !ok {
				issues = append(issues, Issue{
					File:    doc.Path,
					Line:    j.Line,
					Message: fmt.Sprintf("job %q needs unknown job %q", j.Name, dep),
				})
			}
		}

		// Rule 2 (job env): runner.* and steps.* are not available in job-level env.
		if j.Env != nil {
			issues = append(issues, checkEnvContexts(doc.Path, fmt.Sprintf("job %q env", j.Name), j.Env, []string{"runner", "steps", "job", "jobs"})...)
		}

		// Rule 3: local reusable workflow caller permissions must cover callee job permissions.
		if strings.HasPrefix(j.Uses, "./.github/workflows/") {
			targetName := strings.TrimPrefix(j.Uses, "./.github/workflows/")
			callee := all[targetName]
			if callee == nil {
				issues = append(issues, Issue{
					File:    doc.Path,
					Line:    j.UsesLine,
					Message: fmt.Sprintf("job %q calls missing local workflow %q", j.Name, j.Uses),
				})
			} else {
				req := requiredPermissions(callee, all, map[string]bool{callee.Path: true})
				callerPerms, explicit := effectiveCallerPerms(doc, j)
				if explicit {
					scopes := make([]string, 0, len(req))
					for s := range req {
						scopes = append(scopes, s)
					}
					slices.Sort(scopes)
					for _, scope := range scopes {
						want := req[scope]
						got := callerPerms[scope]
						if permRank(got) < permRank(want) {
							issues = append(issues, Issue{
								File: doc.Path,
								Line: j.UsesLine,
								Message: fmt.Sprintf(
									"job %q calls %s which requires permission %s: %s, but caller grants %s",
									j.Name, j.Uses, scope, want, displayPerm(got),
								),
							})
						}
					}
				}
			}
		}

		// Rule 1: no dynamic expressions interpolated directly into run: commands (only matrix.* allowed).
		if j.Steps != nil && j.Steps.Kind == yaml.SequenceNode {
			for idx, step := range j.Steps.Content {
				if step.Kind != yaml.MappingNode {
					continue
				}
				runNode := mapGet(step, "run")
				if runNode == nil || runNode.Kind != yaml.ScalarNode {
					continue
				}
				for _, m := range exprRe.FindAllStringSubmatch(runNode.Value, -1) {
					expr := strings.TrimSpace(m[1])
					for _, ctxName := range extractContexts(expr) {
						if ctxName != "matrix" {
							issues = append(issues, Issue{
								File: doc.Path,
								Line: runNode.Line,
								Message: fmt.Sprintf(
									"job %q step %d interpolates ${{ %s }} directly in run:; pass it via env: instead",
									j.Name, idx+1, expr,
								),
							})
							break
						}
					}
				}
			}
		}
	}

	return issues
}

func checkEnvContexts(file, where string, envNode *yaml.Node, forbidden []string) []Issue {
	if envNode.Kind != yaml.MappingNode {
		return nil
	}
	var issues []Issue
	for i := 0; i+1 < len(envNode.Content); i += 2 {
		kNode, vNode := envNode.Content[i], envNode.Content[i+1]
		if vNode.Kind != yaml.ScalarNode {
			continue
		}
		for _, m := range exprRe.FindAllStringSubmatch(vNode.Value, -1) {
			expr := strings.TrimSpace(m[1])
			for _, ctxName := range extractContexts(expr) {
				if slices.Contains(forbidden, ctxName) {
					issues = append(issues, Issue{
						File: file,
						Line: vNode.Line,
						Message: fmt.Sprintf(
							"%s variable %q uses context %q (${{ %s }}), which GitHub Actions rejects in %s",
							where, kNode.Value, ctxName, expr, where,
						),
					})
					break
				}
			}
		}
	}
	return issues
}

func extractContexts(expr string) []string {
	stripped := singleQuote.ReplaceAllString(expr, "''")
	var out []string
	for _, m := range ctxIdentRe.FindAllStringSubmatch(stripped, -1) {
		c := m[1]
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

func effectiveCallerPerms(doc *workflowDoc, j *jobDoc) (map[string]string, bool) {
	if j.HasPerms {
		return j.Perms, true
	}
	if doc.HasPerms {
		return doc.Perms, true
	}
	return nil, false
}

func requiredPermissions(doc *workflowDoc, all map[string]*workflowDoc, seen map[string]bool) map[string]string {
	req := map[string]string{}
	mergePerms(req, doc.Perms)
	for _, j := range doc.Jobs {
		mergePerms(req, j.Perms)
		if strings.HasPrefix(j.Uses, "./.github/workflows/") {
			target := strings.TrimPrefix(j.Uses, "./.github/workflows/")
			if sub := all[target]; sub != nil && !seen[target] {
				seen[target] = true
				mergePerms(req, requiredPermissions(sub, all, seen))
			}
		}
	}
	return req
}

func mergePerms(dst, src map[string]string) {
	for k, v := range src {
		if permRank(v) > permRank(dst[k]) {
			dst[k] = v
		}
	}
}

func parsePermissions(node *yaml.Node) (map[string]string, error) {
	out := map[string]string{}
	switch node.Kind {
	case yaml.ScalarNode:
		switch node.Value {
		case "read-all":
			for _, s := range allPermScopes {
				out[s] = "read"
			}
		case "write-all":
			for _, s := range allPermScopes {
				out[s] = "write"
			}
		default:
			return nil, fmt.Errorf("unknown permissions shorthand %q", node.Value)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			k, v := node.Content[i].Value, node.Content[i+1].Value
			if v != "none" && v != "read" && v != "write" {
				return nil, fmt.Errorf("invalid permission level %q for %q", v, k)
			}
			out[k] = v
		}
	default:
		return nil, fmt.Errorf("permissions must be a mapping or read-all/write-all")
	}
	return out, nil
}

var allPermScopes = []string{
	"actions", "attestations", "checks", "contents", "deployments",
	"discussions", "id-token", "issues", "models", "packages",
	"pages", "pull-requests", "repository-projects", "security-events", "statuses",
}

func permRank(level string) int {
	switch level {
	case "read":
		return 1
	case "write":
		return 2
	default:
		return 0
	}
}

func displayPerm(level string) string {
	if level == "" {
		return "none"
	}
	return level
}

func mapGet(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}
