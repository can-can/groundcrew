package wflint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestRepoWorkflowsPass(t *testing.T) {
	dir := filepath.Join("..", "..", "..", ".github", "workflows")
	issues, err := CheckDir(dir)
	if err != nil {
		t.Fatalf("CheckDir(%s): %v", dir, err)
	}
	if len(issues) > 0 {
		for _, iss := range issues {
			t.Errorf("%s", iss)
		}
	}
}

func TestRejectsInterpolatedRunExpression(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"bad.yml": `name: Bad
on: workflow_dispatch
permissions: {}
jobs:
  approve:
    runs-on: ubuntu-latest
    steps:
      - run: |
          echo "Reason: ${{ needs.gate.outputs.reason }}"
`,
	})
	issues, err := CheckDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) == 0 || !strings.Contains(issues[0].Message, "pass it via env:") {
		t.Fatalf("expected run interpolation error, got %v", issues)
	}
}

func TestRejectsRunnerTempInJobEnv(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"bad.yml": `name: Bad
on: workflow_dispatch
permissions: {}
jobs:
  images:
    runs-on: ubuntu-latest
    env:
      GC_DIGESTS_DIR: ${{ runner.temp }}/digests
    steps:
      - run: echo ok
`,
	})
	issues, err := CheckDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) == 0 || !strings.Contains(issues[0].Message, `context "runner"`) {
		t.Fatalf("expected job env runner.temp error, got %v", issues)
	}
}

func TestRejectsMissingReusableWorkflowPermission(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"gate.yml": `name: Gate
on: workflow_call
permissions: {}
jobs:
  evaluate:
    runs-on: ubuntu-latest
    permissions:
      contents: read
    steps:
      - run: echo ok
`,
		"caller.yml": `name: Caller
on: workflow_dispatch
permissions: {}
jobs:
  gate:
    uses: ./.github/workflows/gate.yml
`,
	})
	issues, err := CheckDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) == 0 || !strings.Contains(issues[0].Message, "requires permission contents: read") {
		t.Fatalf("expected missing reusable workflow permission error, got %v", issues)
	}
}

func TestAcceptsCallerWithRequiredPermission(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"gate.yml": `name: Gate
on: workflow_call
permissions: {}
jobs:
  evaluate:
    runs-on: ubuntu-latest
    permissions:
      contents: read
    steps:
      - run: echo ok
`,
		"caller.yml": `name: Caller
on: workflow_dispatch
permissions: {}
jobs:
  gate:
    permissions:
      contents: read
    uses: ./.github/workflows/gate.yml
`,
	})
	issues, err := CheckDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 {
		t.Fatalf("expected no issues, got %v", issues)
	}
}

func TestRejectsStaleCosignTrustedRootPath(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"bad.yml": `name: Bad
on: workflow_dispatch
permissions: {}
jobs:
  sign:
    runs-on: ubuntu-latest
    steps:
      - run: cosign verify-blob --trusted-root "$HOME/.sigstore/root/targets/trusted_root.json" release.env
`,
	})
	issues, err := CheckDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) == 0 || !strings.Contains(issues[0].Message, "tuf-repo-cdn.sigstore.dev") {
		t.Fatalf("expected stale trusted_root path error, got %v", issues)
	}
}

func TestRejectsMatrixOnlyAllowedInRun(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"ok.yml": `name: OK
on: workflow_dispatch
permissions: {}
jobs:
  test:
    runs-on: ubuntu-latest
    strategy:
      matrix:
        suite: [lint, scripts]
    steps:
      - run: bash scripts/test/suites.sh ${{ matrix.suite }}
`,
	})
	issues, err := CheckDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 {
		t.Fatalf("expected matrix in run to pass, got %v", issues)
	}
}
