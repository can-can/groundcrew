package localrun

import (
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

func TestArgvClaude(t *testing.T) {
	for _, c := range []struct {
		model string
		cont  bool
		want  []string
	}{
		{"", false, []string{"-p", "--dangerously-skip-permissions", "--", "do it"}},
		{"sonnet", false, []string{"-p", "--dangerously-skip-permissions", "--model", "sonnet", "--", "do it"}},
		{"sonnet", true, []string{"-p", "--dangerously-skip-permissions", "--continue", "--model", "sonnet", "--", "Continue the task."}},
	} {
		if got := Argv("claude", c.model, prompt(c.cont), c.cont); !reflect.DeepEqual(got, c.want) {
			t.Errorf("model=%q cont=%v: got %q, want %q", c.model, c.cont, got, c.want)
		}
	}
}

func TestArgvCodexContinue(t *testing.T) {
	for _, c := range []struct {
		model string
		cont  bool
		want  []string
	}{
		{"", false, []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--", "do it"}},
		{"gpt-5", false, []string{"exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--model", "gpt-5", "--", "do it"}},
		{"", true, []string{"exec", "resume", "--last", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--", "Continue the task."}},
	} {
		if got := Argv("codex", c.model, prompt(c.cont), c.cont); !reflect.DeepEqual(got, c.want) {
			t.Errorf("model=%q cont=%v: got %q, want %q", c.model, c.cont, got, c.want)
		}
	}
}

func TestFoldersClaudeAndCodex(t *testing.T) {
	root := "/work"
	work, config := Folders(root, "claude", "claude", "t1")
	if work != filepath.Join(root, "ws", "local", "t1") || config != filepath.Join(root, "claude", "claude") {
		t.Errorf("claude: work=%q config=%q", work, config)
	}
	work, config = Folders(root, "codex", "dev", "t2")
	if work != filepath.Join(root, "ws", "local", "t2") || config != filepath.Join(work, ".codex-home") {
		t.Errorf("codex: work=%q config=%q", work, config)
	}
}

// Each task of the task service has its own config folder, below its work folder.
func TestTaskFolders(t *testing.T) {
	root := t.TempDir()
	for program, name := range map[string]string{"claude": ".claude-home", "codex": ".codex-home"} {
		work, config := TaskFolders(root, program, "t1")
		if work != filepath.Join(root, "ws", "local", "t1") || config != filepath.Join(work, name) {
			t.Errorf("%s: work=%q config=%q", program, work, config)
		}
	}
}

func TestHasSession(t *testing.T) {
	config := filepath.Join(t.TempDir(), ".claude-home")
	project := filepath.Join(config, "projects", "-work-ws-local-t1")
	if HasSession("claude", config) {
		t.Error("a folder that is not there has a session")
	}
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "memory.md"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The program in the sandbox can put a FIFO there. It must not block.
	if err := syscall.Mkfifo(filepath.Join(config, "projects", "a"), 0o600); err != nil {
		t.Fatal(err)
	}
	if HasSession("claude", config) {
		t.Error("a folder with no session file has a session")
	}
	if err := os.WriteFile(filepath.Join(project, "7c1f.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasSession("claude", config) {
		t.Error("the session is not found")
	}

	codex := filepath.Join(t.TempDir(), ".codex-home")
	day := filepath.Join(codex, "sessions", "2026", "12", "26")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	if HasSession("codex", codex) {
		t.Error("an empty folder is a session of Codex")
	}
	if err := os.WriteFile(filepath.Join(day, "rollout-1.jsonl.zst"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasSession("codex", codex) {
		t.Error("the session of Codex is not found")
	}
}

func TestEnv(t *testing.T) {
	if got := Env("claude", "/c"); !reflect.DeepEqual(got, map[string]string{"CLAUDE_CONFIG_DIR": "/c"}) {
		t.Errorf("claude: %v", got)
	}
	if got := Env("codex", "/c"); !reflect.DeepEqual(got, map[string]string{"CODEX_HOME": "/c"}) {
		t.Errorf("codex: %v", got)
	}
}

func TestNewTaskID(t *testing.T) {
	a, b := NewTaskID(), NewTaskID()
	if len(a) != 12 || a == b {
		t.Errorf("ids %q %q", a, b)
	}
}

func TestArgvContinueKeepsThePrompt(t *testing.T) {
	for program, want := range map[string][]string{
		"claude": {"-p", "--dangerously-skip-permissions", "--continue", "--", "Do more"},
		"codex":  {"exec", "resume", "--last", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", "--", "Do more"},
	} {
		if got := Argv(program, "", "Do more", true); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q, want %q", program, got, want)
		}
	}
	if ContinuePrompt != "Continue the task." {
		t.Errorf("ContinuePrompt %q", ContinuePrompt)
	}
}

func TestRepoDir(t *testing.T) {
	if got := RepoDir("/work/ws/local/t1", "octo/app.js"); got != filepath.Join("/work/ws/local/t1", "app.js") {
		t.Errorf("RepoDir = %q", got)
	}
}

func TestPrepareCodexHome(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.toml")
	if err := PrepareCodexHome(dir); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil || string(b) != "[shell_environment_policy]\nignore_default_excludes = true\n" {
		t.Fatalf("config.toml = %q, %v", b, err)
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode: %v %v", st.Mode(), err)
	}
	if err := os.WriteFile(file, []byte("model = \"x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareCodexHome(dir); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); string(b) != "model = \"x\"\n" {
		t.Fatalf("a file that is there changed: %q", b)
	}
	if err := PrepareCodexHome(filepath.Join(dir, "gone")); err == nil {
		t.Fatal("no error for a folder that is not there")
	}
}

// prompt is the prompt of a first run or of a run after a usage limit.
func prompt(cont bool) string {
	if cont {
		return ContinuePrompt
	}
	return "do it"
}

func TestMakeFolders(t *testing.T) {
	out := t.TempDir()
	for _, program := range []string{"claude", "codex"} {
		work := filepath.Join(t.TempDir(), "ws", "p-acme", "0123456789abcdef")
		config, cwd := ConfigIn(work, program), filepath.Join(work, "app")
		for range 2 {
			if err := MakeFolders(program, work, config, cwd); err != nil {
				t.Fatal(err)
			}
		}
		for _, d := range []string{filepath.Dir(work), work, config, cwd} {
			if st, err := os.Lstat(d); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
				t.Errorf("%s: %v %v", d, st, err)
			}
		}
		if _, err := os.Stat(filepath.Join(config, "config.toml")); (err == nil) != (program == "codex") {
			t.Errorf("%s: config.toml: %v", program, err)
		}
		// The program makes links that go out of its folder.
		for _, d := range []string{config, cwd} {
			if err := os.RemoveAll(d); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(out, d); err != nil {
				t.Fatal(err)
			}
			if err := MakeFolders(program, work, config, cwd); err == nil && program == "codex" && d == config {
				t.Errorf("%s: the config goes to a folder out of the task", program)
			}
		}
	}
	if files, _ := os.ReadDir(out); len(files) != 0 {
		t.Errorf("the broker wrote %v out of the task", files)
	}
}
