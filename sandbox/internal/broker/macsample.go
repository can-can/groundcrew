package broker

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
)

// macSampleDir is where the sample app has its place in the work folder of the
// check job. Its test plan has paths from the root of the repository.
const macSampleDir = "macos/sample"

// LoadMacSample reads the sample app of the check of a Mac from the folder dir
// and gives it as a git patch that makes its files. The patch goes to the Mac
// with the job, so the check needs no GitHub.
func LoadMacSample(dir string) ([]byte, error) {
	var out bytes.Buffer
	plan := false
	root := os.DirFS(dir)
	err := fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		to := path.Join(macSampleDir, name)
		if !d.Type().IsRegular() || strings.ContainsAny(to, " \t\r\n\"\\") {
			return fmt.Errorf("%q is not a file with a simple name", name)
		}
		b, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		if len(b) == 0 || bytes.IndexByte(b, 0) >= 0 {
			return fmt.Errorf("%q is empty or not a text", name)
		}
		plan = plan || to == macCheckPlan
		fmt.Fprintf(&out, "diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n", to, to, to)
		text, whole := strings.CutSuffix(string(b), "\n")
		lines := strings.Split(text, "\n")
		fmt.Fprintf(&out, "@@ -0,0 +1,%d @@\n+%s\n", len(lines), strings.Join(lines, "\n+"))
		if !whole {
			out.WriteString("\\ No newline at end of file\n")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !plan {
		return nil, errors.New("it has no plan.yml")
	}
	return out.Bytes(), nil
}
