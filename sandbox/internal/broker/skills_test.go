package broker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/localrun"
	"github.com/can-can/groundcrew/sandbox/internal/toolskills"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// logLines keeps the log lines of a SkillService.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) log(format string, a ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, a...))
}

// skillReq is a local run of program with the configuration folder config.
func skillReq(program, config string) wire.RunRequest {
	return wire.RunRequest{
		Key:     key.Local("dev", "t1"),
		Program: program,
		Env:     localrun.Env(program, config),
	}
}

// skillsFix is a service with a work root and the configuration folder of a
// claude agent in it.
func skillsFix(t *testing.T) (s *SkillService, config string, logs *logLines) {
	t.Helper()
	root := t.TempDir()
	config = filepath.Join(root, "claude", "dev")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	logs = &logLines{}
	return &SkillService{WorkRoot: root, Log: logs.log}, config, logs
}

func skillFile(config, name string) string {
	return filepath.Join(config, "skills", name, "SKILL.md")
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestSkillsForAgent(t *testing.T) {
	webAll := &WebFetchService{Agents: []string{"all"}}
	signedIn := filepath.Join(t.TempDir(), "mobbin.json")
	writeTestFile(t, signedIn, `{"refresh_token":"r"}`)
	mac := func() (int, int, int) { return 1, 2, 8 }
	noMac := func() (int, int, int) { return 0, 0, 8 }
	yes := func(wire.RunRequest) bool { return true }
	no := func(wire.RunRequest) bool { return false }
	for _, c := range []struct {
		name string
		s    *SkillService
		want []string
	}{
		{"nothing", &SkillService{}, []string{"usage"}},
		{"web fetch all", &SkillService{WebFetch: webAll}, []string{"usage", "web-fetch"}},
		{"web fetch of this agent", &SkillService{WebFetch: &WebFetchService{Agents: []string{"dev"}}}, []string{"usage", "web-fetch"}},
		{"web fetch of an other agent", &SkillService{WebFetch: &WebFetchService{Agents: []string{"other"}}}, []string{"usage"}},
		{"connector", &SkillService{Connector: &ConnectorService{Agents: []string{"dev"}, BaseURL: "http://c", TokenFile: "f"}}, []string{"usage", "connector"}},
		{"connector with no URL", &SkillService{Connector: &ConnectorService{Agents: []string{"all"}, TokenFile: "f"}}, []string{"usage"}},
		{"audio", &SkillService{Audio: &AudioService{APIKey: "k", Agents: []string{"all"}}}, []string{"usage", "audio"}},
		{"audio with no key", &SkillService{Audio: &AudioService{Agents: []string{"all"}}}, []string{"usage"}},
		{"mobbin", &SkillService{Mobbin: &MobbinService{Agents: []string{"dev"}, File: signedIn}}, []string{"usage", "mobbin"}},
		{"mobbin not signed in", &SkillService{Mobbin: &MobbinService{Agents: []string{"all"}, File: filepath.Join(t.TempDir(), "none")}}, []string{"usage"}},
		{"mobbin of an other agent", &SkillService{Mobbin: &MobbinService{Agents: []string{"other"}, File: signedIn}}, []string{"usage"}},
		{"Mac, agent cannot send jobs", &SkillService{Macs: mac, CanSendJobs: no}, []string{"usage"}},
		{"no Mac, agent can send jobs", &SkillService{Macs: noMac, CanSendJobs: yes}, []string{"usage"}},
		{"Mac and jobs", &SkillService{Macs: mac, CanSendJobs: yes}, []string{"usage", "macos-run"}},
		{"all", &SkillService{WebFetch: webAll, Connector: &ConnectorService{Agents: []string{"all"}, BaseURL: "http://c", TokenFile: "f"},
			Macs: mac, CanSendJobs: yes, LinuxMachines: func() (int, int) { return 1, 1 }, CanSendLinuxJobs: yes, Audio: &AudioService{APIKey: "k", Agents: []string{"all"}},
			Mobbin:    &MobbinService{Agents: []string{"all"}, File: signedIn},
			Artifacts: &ArtifactService{Agents: []string{"all"}, URL: "http://a", InfoFile: "f", PageURL: "http://localhost:3200"}}, toolskills.Names},
	} {
		var got []string
		for _, sk := range c.s.ForRun(skillReq("claude", "/c"), false) {
			got = append(got, sk.Name)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// The values of the installation and the wake-up go into the text.
func TestSkillsForRunData(t *testing.T) {
	s := &SkillService{Macs: func() (int, int, int) { return 2, 3, 12 }, CanSendJobs: func(wire.RunRequest) bool { return true }}
	for _, wakes := range []bool{false, true} {
		want, err := toolskills.Render("macos-run", toolskills.Data{Macs: 2, Plans: 3, MemoryGB: 12, Wakes: wakes})
		if err != nil {
			t.Fatal(err)
		}
		got := s.ForRun(skillReq("claude", "/c"), wakes)
		if len(got) != 2 || got[1] != want {
			t.Errorf("wakes=%v: %+v", wakes, got)
		}
	}
}

func TestInstallClaudeAndCodex(t *testing.T) {
	s, claude, logs := skillsFix(t)
	codex := filepath.Join(s.WorkRoot, "ws", "local", "t1", ".codex-home")
	if err := os.MkdirAll(codex, 0o700); err != nil {
		t.Fatal(err)
	}
	want, err := toolskills.Render("usage", toolskills.Data{})
	if err != nil {
		t.Fatal(err)
	}
	for program, config := range map[string]string{"claude": claude, "codex": codex} {
		s.Install(skillReq(program, config))
		file := skillFile(config, "usage")
		if b, err := os.ReadFile(file); err != nil || string(b) != want.Content {
			t.Fatalf("%s: %v %q", program, err, b)
		}
		for path, mode := range map[string]os.FileMode{file: 0o644, filepath.Dir(file): 0o755, filepath.Join(config, "skills"): 0o755} {
			if st, err := os.Stat(path); err != nil || st.Mode().Perm() != mode {
				t.Errorf("%s: mode of %s: %v %v", program, path, st.Mode(), err)
			}
		}
		if got := dirNames(t, filepath.Dir(file)); !slices.Equal(got, []string{"SKILL.md"}) {
			t.Errorf("%s: files %q", program, got)
		}
		// The same content: no write.
		before, _ := os.Stat(file)
		s.Install(skillReq(program, config))
		if after, _ := os.Stat(file); !os.SameFile(before, after) {
			t.Errorf("%s: the file was written again", program)
		}
	}
	rq := skillReq("claude", claude)
	rq.Program = "agy"
	other := filepath.Join(s.WorkRoot, "claude", "agy")
	if err := os.MkdirAll(other, 0o700); err != nil {
		t.Fatal(err)
	}
	rq.Env = map[string]string{"CLAUDE_CONFIG_DIR": other, "CODEX_HOME": other}
	s.Install(rq)
	if got := dirNames(t, other); got != nil {
		t.Errorf("agy: wrote %q", got)
	}
	if logs.lines != nil {
		t.Errorf("log: %q", logs.lines)
	}
}

// An old text with the mark is replaced.
func TestInstallReplacesOldSkill(t *testing.T) {
	s, config, _ := skillsFix(t)
	writeTestFile(t, skillFile(config, "usage"), "old\n<!-- groundcrew tool skill: usage 0123456789ab -->\n")
	s.Install(skillReq("claude", config))
	if b, _ := os.ReadFile(skillFile(config, "usage")); strings.HasPrefix(string(b), "old") || !toolskills.Marked(string(b)) {
		t.Errorf("content %q", b)
	}
}

func TestInstallRemovesOnlyMarked(t *testing.T) {
	s, config, logs := skillsFix(t)
	web := &WebFetchService{Agents: []string{"all"}}
	s.WebFetch = web
	writeTestFile(t, filepath.Join(config, "skills", "my-skill", "SKILL.md"), "mine\n")
	s.Install(skillReq("claude", config))
	if _, err := os.Stat(skillFile(config, "web-fetch")); err != nil {
		t.Fatal(err)
	}
	s.WebFetch = nil
	s.Install(skillReq("claude", config))
	if got := dirNames(t, filepath.Join(config, "skills")); !slices.Equal(got, []string{"my-skill", "usage"}) {
		t.Errorf("after switch off: %q", got)
	}
	if logs.lines != nil {
		t.Errorf("log: %q", logs.lines)
	}

	// A skill of the person with the name of a tool skill stays.
	writeTestFile(t, skillFile(config, "web-fetch"), "mine\n")
	for _, on := range []*WebFetchService{web, nil} {
		logs.lines = nil
		s.WebFetch = on
		s.Install(skillReq("claude", config))
		if b, _ := os.ReadFile(skillFile(config, "web-fetch")); string(b) != "mine\n" {
			t.Errorf("on=%v: content %q", on != nil, b)
		}
		if len(logs.lines) != 1 || !strings.Contains(logs.lines[0], "web-fetch") {
			t.Errorf("on=%v: log %q", on != nil, logs.lines)
		}
	}
}

// A sandbox writes the folder: the broker removes only its SKILL.md, and the
// folder only when it is empty then.
func TestInstallKeepsOtherFiles(t *testing.T) {
	s, config, logs := skillsFix(t)
	s.WebFetch = &WebFetchService{Agents: []string{"all"}}
	s.Install(skillReq("claude", config))
	extra := filepath.Join(config, "skills", "web-fetch", "notes", "my.txt")
	writeTestFile(t, extra, "mine\n")
	s.WebFetch = nil
	for range 2 {
		s.Install(skillReq("claude", config))
		if _, err := os.Stat(skillFile(config, "web-fetch")); !os.IsNotExist(err) {
			t.Errorf("SKILL.md: %v", err)
		}
		if b, err := os.ReadFile(extra); err != nil || string(b) != "mine\n" {
			t.Errorf("extra file: %q %v", b, err)
		}
	}
	if logs.lines != nil {
		t.Errorf("log: %q", logs.lines)
	}
}

// A broker that stops in a write leaves a temporary file. The next write and
// the next removal take it away.
func TestInstallOldTemporaryFile(t *testing.T) {
	s, config, logs := skillsFix(t)
	dir := filepath.Join(config, "skills", "web-fetch")
	writeTestFile(t, filepath.Join(dir, ".SKILL.md.tmp"), "half")
	s.WebFetch = &WebFetchService{Agents: []string{"all"}}
	s.Install(skillReq("claude", config))
	if got := dirNames(t, dir); !slices.Equal(got, []string{"SKILL.md"}) {
		t.Errorf("after the write: %q", got)
	}
	writeTestFile(t, filepath.Join(dir, ".SKILL.md.tmp"), "half")
	s.WebFetch = nil
	s.Install(skillReq("claude", config))
	if got := dirNames(t, filepath.Dir(dir)); !slices.Equal(got, []string{"usage"}) {
		t.Errorf("after the removal: %q", got)
	}
	if logs.lines != nil {
		t.Errorf("log: %q", logs.lines)
	}
}

// installInTime is Install for a folder where a fault could make it wait.
func installInTime(t *testing.T, s *SkillService, rq wire.RunRequest) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		s.Install(rq)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Install waits at the FIFO")
	}
}

func TestInstallAtTheSameTime(t *testing.T) {
	s, config, logs := skillsFix(t)
	file := skillFile(config, "usage")
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if b, err := os.ReadFile(file); err == nil && !toolskills.Marked(string(b)) {
				t.Errorf("a part of the file: %q", b)
				return
			}
			if i%50 == 0 {
				_ = os.Remove(file) // so the runs write it again
			}
		}
	}()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 20 {
				s.Install(skillReq("claude", config))
			}
		})
	}
	wg.Wait()
	close(stop)
	<-done
	s.Install(skillReq("claude", config))
	if got := dirNames(t, filepath.Dir(file)); !slices.Equal(got, []string{"SKILL.md"}) {
		t.Errorf("files %q", got)
	}
	if logs.lines != nil {
		t.Errorf("log: %q", logs.lines)
	}
}

func TestInstallSymlink(t *testing.T) {
	for _, link := range []string{"skills", "skills/usage", "skills/usage/SKILL.md", "skills/mobbin"} {
		t.Run(link, func(t *testing.T) {
			s, config, logs := skillsFix(t)
			outside := t.TempDir()
			// A marked skill outside: the broker must not remove or change it.
			old := "old\n<!-- groundcrew tool skill: usage 0123456789ab -->\n"
			target := filepath.Join(outside, "SKILL.md")
			writeTestFile(t, target, old)
			writeTestFile(t, filepath.Join(outside, "usage", "SKILL.md"), old)
			writeTestFile(t, filepath.Join(outside, "mobbin", "SKILL.md"), old)
			to := outside
			if strings.HasSuffix(link, "SKILL.md") {
				to = target
			}
			path := filepath.Join(config, link)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(to, path); err != nil {
				t.Fatal(err)
			}
			s.Install(skillReq("claude", config))
			if got := dirNames(t, outside); !slices.Equal(got, []string{"SKILL.md", "mobbin", "usage"}) {
				t.Errorf("outside: %q", got)
			}
			for _, f := range []string{"SKILL.md", "usage/SKILL.md", "mobbin/SKILL.md"} {
				if b, err := os.ReadFile(filepath.Join(outside, f)); err != nil || string(b) != old {
					t.Errorf("outside %s: %q %v", f, b, err)
				}
			}
			if len(logs.lines) != 1 {
				t.Errorf("log: %q", logs.lines)
			}
		})
	}
}

// The configuration folder itself is a link: the broker does not follow it
// out of the work root.
func TestInstallConfigSymlink(t *testing.T) {
	s, config, logs := skillsFix(t)
	outside := t.TempDir()
	link := filepath.Join(filepath.Dir(config), "linked")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	s.Install(skillReq("claude", link))
	if got := dirNames(t, outside); got != nil || len(logs.lines) != 1 {
		t.Errorf("outside %q, log %q", got, logs.lines)
	}
}

// A FIFO from a sandbox must not stop the start of a run.
func TestInstallFIFO(t *testing.T) {
	s, config, logs := skillsFix(t)
	if err := os.MkdirAll(filepath.Dir(skillFile(config, "usage")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(skillFile(config, "usage"), 0o644); err != nil {
		t.Fatal(err)
	}
	installInTime(t, s, skillReq("claude", config))
	if len(logs.lines) != 1 {
		t.Errorf("log: %q", logs.lines)
	}
}

func TestInstallFault(t *testing.T) {
	s, config, logs := skillsFix(t)
	s.WebFetch = &WebFetchService{Agents: []string{"all"}}
	writeTestFile(t, filepath.Join(config, "skills"), "a file\n")
	s.Install(skillReq("claude", config))
	if len(logs.lines) != 1 || strings.Contains(logs.lines[0], "\n") {
		t.Errorf("log: %q", logs.lines)
	}
}

// A run of Multica gets its skills in the work folder of its task, for each program.
func TestInstallForEachProgramOfMultica(t *testing.T) {
	for program, rel := range map[string]string{"claude": "workdir/.claude/skills", "codex": "codex-home/skills", "agy": "workdir/.agents/skills", "grok": "workdir/.grok/skills"} {
		s, _, logs := skillsFix(t)
		s.WebFetch, s.CanWake = &WebFetchService{Agents: []string{"leo"}}, func(k key.Key) bool { return k.Kind == key.KindIssue }
		task := filepath.Join(s.WorkRoot, "ws", "ws1", "t1")
		must(t, os.MkdirAll(filepath.Join(task, "workdir"), 0o755))
		must(t, os.MkdirAll(filepath.Join(task, "codex-home"), 0o755))
		dir := wire.SkillsFolder(program, filepath.Join(task, "workdir"), filepath.Join(task, "codex-home"))
		if dir != filepath.Join(task, rel) {
			t.Fatalf("%s: the folder is %s", program, dir)
		}
		// The owner's own skill with the name of a tool skill stays, and an old one of a
		// tool that is off now goes.
		own := "my own way to read pages\n"
		writeTestFile(t, filepath.Join(dir, "web-fetch", "SKILL.md"), own)
		writeTestFile(t, filepath.Join(dir, "mobbin", "SKILL.md"), "old\n<!-- groundcrew tool skill: mobbin 0123456789ab -->\n")
		writeTestFile(t, filepath.Join(dir, "release-notes", "SKILL.md"), own)
		rq := wire.RunRequest{Key: agentKey(key.PlatformMultica, "ws1", "leo"), Program: program, SkillsDir: dir, Env: map[string]string{"CLAUDE_CONFIG_DIR": filepath.Join(s.WorkRoot, "claude", "dev")}}
		if got := s.Install(rq); !slices.Equal(got, []string{"usage"}) {
			t.Errorf("%s: names %q", program, got)
		}
		if got := dirNames(t, dir); !slices.Equal(got, []string{"release-notes", "usage", "web-fetch"}) {
			t.Errorf("%s: %q", program, got)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "web-fetch", "SKILL.md")); string(b) != own {
			t.Errorf("%s: the skill of the owner changed: %q", program, b)
		}
		if got := dirNames(t, filepath.Join(s.WorkRoot, "claude", "dev")); got != nil {
			t.Errorf("%s: wrote into the folder of the agent: %q", program, got)
		}
		if len(logs.lines) != 1 || !strings.Contains(logs.lines[0], "no mark") {
			t.Errorf("%s: log %q", program, logs.lines)
		}
	}
}

// The container of an older version names no folder. Its configuration folder is of all
// tasks of the agent, and Multica gave the agent its skills.
func TestInstallForAnOldContainerOfMultica(t *testing.T) {
	s, config, logs := skillsFix(t)
	rq := skillReq("claude", config)
	rq.Key.Platform, rq.Key.Scope = key.PlatformMultica, "ws1"
	if got := s.Install(rq); got != nil || dirNames(t, config) != nil || logs.lines != nil {
		t.Errorf("wrote %q %q, log %q", got, dirNames(t, config), logs.lines)
	}
}

// A run with only a prompt, for example of GitHub Issues, gets its skills too.
func TestInstallOfAnAdapterRun(t *testing.T) {
	s, _, logs := skillsFix(t)
	k := key.Key{Platform: "acme", Scope: "r", Agent: "bot", Kind: key.KindTask, TaskID: "7"}
	config := filepath.Join(s.WorkRoot, "ws", "p-acme", k.ID(), ".claude-config")
	must(t, os.MkdirAll(config, 0o755))
	rq := wire.RunRequest{Key: k, Program: "claude", Env: localrun.Env("claude", config)}
	if got := s.Install(rq); !slices.Equal(got, []string{"usage"}) || logs.lines != nil {
		t.Errorf("names %q, log %q", got, logs.lines)
	}
	if _, err := os.Stat(skillFile(config, "usage")); err != nil {
		t.Error(err)
	}
	// A platform cannot name a folder of another one.
	rq.SkillsDir = filepath.Join(s.WorkRoot, "ws", "ws1", "t1", ".claude", "skills")
	if got := s.Install(rq); got != nil || len(logs.lines) != 1 {
		t.Errorf("names %q, log %q", got, logs.lines)
	}
}

func TestInstallOutsideWorkRoot(t *testing.T) {
	s, config, logs := skillsFix(t)
	outside := t.TempDir()
	for _, folder := range []string{outside, "/etc", config + "/../../.."} {
		logs.lines = nil
		s.Install(skillReq("claude", folder))
		if len(logs.lines) != 1 {
			t.Errorf("%s: log %q", folder, logs.lines)
		}
	}
	if got := dirNames(t, outside); got != nil {
		t.Errorf("wrote %q", got)
	}
	if _, err := os.Stat("/etc/skills"); !os.IsNotExist(err) {
		t.Errorf("/etc/skills: %v", err)
	}
}

// A run gets its skills at its start, and a fault does not stop the start.
func TestStartRunInstallsSkills(t *testing.T) {
	for _, fault := range []bool{false, true} {
		s, config, logs := skillsFix(t)
		m, _ := newTestManager(t, &fakeSandboxes{})
		m.cfg.WorkRoot = s.WorkRoot
		m.Skills = s
		if fault {
			writeTestFile(t, filepath.Join(config, "skills"), "a file\n")
		}
		rq := skillReq("claude", config)
		rq.Argv, rq.Cwd, rq.Paths = []string{"-p", "hi"}, config, []string{config}
		run, err := m.StartRun(context.Background(), rq)
		if err != nil {
			t.Fatalf("fault=%v: %v", fault, err)
		}
		m.EndRun(run.ID)
		_, err = os.Stat(skillFile(config, "usage"))
		if fault && (err == nil || len(logs.lines) != 1) {
			t.Errorf("fault: %v, log %q", err, logs.lines)
		}
		if !fault && err != nil {
			t.Errorf("no skill: %v", err)
		}
	}
}

// A sandbox can put a FIFO where a folder goes: the start of a run must not
// wait for a writer of it.
func TestInstallFIFOAsFolder(t *testing.T) {
	for _, at := range []string{".codex-home", ".codex-home/skills", ".codex-home/skills/usage"} {
		t.Run(at, func(t *testing.T) {
			s, _, logs := skillsFix(t)
			work := filepath.Join(s.WorkRoot, "ws", "local", "t1")
			fifo := filepath.Join(work, at)
			if err := os.MkdirAll(filepath.Dir(fifo), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(fifo, 0o644); err != nil {
				t.Fatal(err)
			}
			installInTime(t, s, skillReq("codex", filepath.Join(work, ".codex-home")))
			if len(logs.lines) != 1 {
				t.Errorf("log: %q", logs.lines)
			}
		})
	}
}
