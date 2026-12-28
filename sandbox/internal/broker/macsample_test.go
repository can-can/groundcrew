package broker

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The patch makes the same files in an empty folder that is no git clone.
func TestTheSampleAsAPatch(t *testing.T) {
	src := "../../../macos/sample"
	patch, err := LoadMacSample(src)
	must(t, err)
	dir := t.TempDir()
	x := exec.Command("git", "apply", "--binary", "--whitespace=nowarn", "-")
	x.Dir, x.Stdin = dir, bytes.NewReader(patch)
	if b, err := x.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	n := 0
	must(t, filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		n++
		rel, _ := filepath.Rel(src, p)
		want, _ := os.ReadFile(p)
		if got, err := os.ReadFile(filepath.Join(dir, "macos", "sample", rel)); err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: %v", rel, err)
		}
		return nil
	}))
	if n < 5 {
		t.Fatalf("%d files", n)
	}
}

func TestASampleThatIsNotCorrect(t *testing.T) {
	if _, err := LoadMacSample(filepath.Join(t.TempDir(), "no")); err == nil {
		t.Error("no folder")
	}
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo"), 0o644))
	if _, err := LoadMacSample(dir); err == nil {
		t.Error("no plan")
	}
	must(t, os.WriteFile(filepath.Join(dir, "plan.yml"), []byte("x\n"), 0o644))
	if p, err := LoadMacSample(dir); err != nil || !bytes.Contains(p, []byte("@@ -0,0 +1,2 @@\n+one\n+two\n\\ No newline at end of file\n")) {
		t.Errorf("%v\n%s", err, p)
	}
	must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "link")))
	if _, err := LoadMacSample(dir); err == nil {
		t.Error("a link")
	}
}
