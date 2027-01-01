package broker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// TestRunner is the program gc-test for macOS. The broker image has it, and
// the broker copies it to a build VM that does not have this version: the
// build VMs stay when the image is new.
type TestRunner struct {
	bin  []byte
	name string // gc-test-<hash>
}

// NewTestRunner makes the runner from the bytes of the program.
func NewTestRunner(bin []byte) *TestRunner {
	h := sha256.Sum256(bin)
	return &TestRunner{bin: bin, name: "gc-test-" + hex.EncodeToString(h[:6])}
}

// LoadTestRunner reads the program at path.
func LoadTestRunner(path string) (*TestRunner, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, fmt.Errorf("%s is empty", path)
	}
	return NewTestRunner(b), nil
}

const runnerDir = "gc-jobs/bin"

// install copies the runner to the VM when it is not there. The file gets its
// name last, so an incomplete copy is never used, and two jobs can install at
// the same time. Copies that no job used for 7 days go.
func (t *TestRunner) install(ctx context.Context, conn VMConn) error {
	if t == nil {
		return fmt.Errorf("the broker has no test runner")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	out, err := conn.Run(ctx, "test -x "+runnerDir+"/"+t.name+" && touch "+runnerDir+"/"+t.name+" && echo there || true", nil)
	if err != nil {
		return err
	}
	if strings.Contains(string(out), "there") {
		return nil
	}
	tmp := runnerDir + "/.new-" + randomID()
	// find has an error when a different job gives its new copy the last name just then.
	out, err = conn.Run(ctx, "mkdir -p "+runnerDir+" && cat > "+tmp+" && chmod 755 "+tmp+" && wc -c < "+tmp+" && mv "+tmp+" "+runnerDir+"/"+t.name+
		" && { find "+runnerDir+" -type f -mtime +7 -delete 2>/dev/null || true; }", bytes.NewReader(t.bin))
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(string(out)); got != fmt.Sprint(len(t.bin)) {
		_, _ = conn.Run(ctx, "rm -f "+runnerDir+"/"+t.name, nil)
		return fmt.Errorf("the copy has %s bytes, not %d", got, len(t.bin))
	}
	return nil
}

// command is the command of a test plan job (jobScript runs it in the clone).
func (t *TestRunner) command(jr *jobRun) string {
	sp := jr.spec.Test
	q := shellQuote
	c := `exec "$HOME/` + runnerDir + `/` + t.name + `" --plan ` + q(sp.Plan) +
		` --out "$HOME/gc-jobs/out/$GC_JOB_ID/test" --tools "$HOME/gc-jobs/tools" --job "$GC_JOB_ID"` +
		fmt.Sprintf(" --place %d --lanes %d --host %s", max(jr.slot, 1), max(jr.lanes, 1), q(jr.job.Host))
	if sp.Commit != "" {
		c += " --commit " + sp.Commit
	}
	if sp.Dirty {
		c += " --dirty"
	}
	if sp.BuildOnly {
		c += " --build-only"
	}
	if len(sp.Select) > 0 {
		b, _ := json.Marshal(sp.Select)
		c += " --select " + q(string(b))
	}
	return c
}

// readTestSummary gives the short result of a test plan in the results folder dir ("":
// there is none).
func readTestSummary(dir *os.Root) string {
	if dir == nil {
		return ""
	}
	f, err := openRegular(dir, "artifacts/test/summary.txt")
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 8<<10))
	return strings.TrimSpace(cleanWakeText(string(b)))
}
