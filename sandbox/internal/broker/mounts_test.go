package broker

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// noLinks resolves nothing: every path is its own real path.
func noLinks(p string) (string, error) { return p, nil }

func TestMountsEnvRoot(t *testing.T) {
	got, err := MountsFor(testKey, []string{"/work/ws/a/b/workdir/x"}, "/work", noLinks)
	if err != nil {
		t.Fatal(err)
	}
	want := []Mount{{SubPath: "ws/a/b", MountPath: "/work/ws/a/b"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestMountsClaudeDir(t *testing.T) {
	got, err := MountsFor(testKey, []string{"/work/claude/agent1/projects/p"}, "/work", noLinks)
	if err != nil {
		t.Fatal(err)
	}
	want := []Mount{{SubPath: "claude/agent1", MountPath: "/work/claude/agent1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestMountsDedupe(t *testing.T) {
	got, err := MountsFor(testKey, []string{
		"/work/ws/a/b/workdir", "/work/claude/z", "/work/ws/a/b/tmp", "/work/ws/a/b", "/work/claude/z/x",
	}, "/work", noLinks)
	if err != nil {
		t.Fatal(err)
	}
	want := []Mount{
		{SubPath: "claude/z", MountPath: "/work/claude/z"},
		{SubPath: "ws/a/b", MountPath: "/work/ws/a/b"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
}

func TestMountsDotDotEscape(t *testing.T) {
	if _, err := MountsFor(testKey, []string{"/work/ws/a/b/../../../etc"}, "/work", noLinks); err == nil {
		t.Fatal("want error")
	}
}

func TestMountsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	env := filepath.Join(root, "ws", "a", "b")
	if err := os.MkdirAll(env, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(env, "link")); err != nil {
		t.Fatal(err)
	}
	rroot, _ := filepath.EvalSymlinks(root)
	// The plain dir is fine (control).
	if _, err := MountsFor(testKey, []string{filepath.Join(rroot, "ws/a/b")}, rroot, filepath.EvalSymlinks); err != nil {
		t.Fatalf("control: %v", err)
	}
	if _, err := MountsFor(testKey, []string{filepath.Join(rroot, "ws/a/b/link/x")}, rroot, filepath.EvalSymlinks); err == nil {
		t.Fatal("want error for symlink that leaves root")
	}
}

func TestMountsSymlinkToOtherEnv(t *testing.T) {
	root := t.TempDir()
	rroot, _ := filepath.EvalSymlinks(root)
	for _, d := range []string{"ws/a/b", "ws/c/d"} {
		if err := os.MkdirAll(filepath.Join(rroot, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(rroot, "ws/c/d"), filepath.Join(rroot, "ws/a/b/link")); err != nil {
		t.Fatal(err)
	}
	if _, err := MountsFor(testKey, []string{filepath.Join(rroot, "ws/a/b/link")}, rroot, filepath.EvalSymlinks); err == nil {
		t.Fatal("want error for symlink into another env root")
	}
}

func TestMountsMissingPathIsAllowed(t *testing.T) {
	root := t.TempDir()
	rroot, _ := filepath.EvalSymlinks(root)
	got, err := MountsFor(testKey, []string{filepath.Join(rroot, "ws/a/b/not/yet")}, rroot, filepath.EvalSymlinks)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].SubPath != "ws/a/b" {
		t.Fatalf("got %+v", got)
	}
}

func TestMountsOutsideWork(t *testing.T) {
	for _, p := range []string{"/home/node/x", "/work/home/abc", "/work/ws/a", "/work/claude", "/work", "relative/ws/a/b", "/work/other/x"} {
		if _, err := MountsFor(testKey, []string{p}, "/work", noLinks); err == nil {
			t.Errorf("%s: want error", p)
		}
	}
}
