package broker

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/toolskills"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// skillTemp is the name of the file that a write makes before the rename.
const skillTemp = ".SKILL.md.tmp"

// skillMaxRead is more than the size of each tool skill. A longer file is
// not one of them.
const skillMaxRead = 64 << 10

// SkillService gives each agent the skills of its tools. A nil service of a
// tool means that the tool is off.
type SkillService struct {
	WebFetch  *WebFetchService
	Connector *ConnectorService
	Audio     *AudioService
	Mobbin    *MobbinService
	Artifacts *ArtifactService
	// Macs gives the number of Macs that joined, the number of test plans that can run at
	// the same time and the memory of a build VM. nil: no Mac.
	Macs        func() (macs, plans, memoryGB int)
	CanSendJobs func(wire.RunRequest) bool // nil: no agent can send macOS jobs
	JobAgents   func() []string            // the agents that the owner named for macOS jobs, for the page (nil: none)
	// The same for the Linux machines: the number of them and of the jobs at the
	// same time, and the agents.
	LinuxMachines    func() (machines, jobs int)
	CanSendLinuxJobs func(wire.RunRequest) bool
	LinuxJobAgents   func() []string
	CanWake          func(key.Key) bool   // the broker wakes the agent of a key after a macOS job (nil: no agent)
	WorkRoot         string               // the folders of all tasks are below it ("": /work)
	Log              func(string, ...any) // nil: log.Printf

	// mu lets one run at a time write skills: the runs of one agent can share
	// a folder. The work is small: some short files.
	mu sync.Mutex
}

// ForRun gives the skills of the agent of req, in the order of
// toolskills.Names. With wakes, the broker wakes the agent after a macOS job.
func (s *SkillService) ForRun(req wire.RunRequest, wakes bool) []toolskills.Skill {
	d := s.data()
	d.Wakes = wakes
	rules := s.rules(d)
	var names []string
	for _, name := range toolskills.Names {
		if rules[name].gets(req) {
			names = append(names, name)
		}
	}
	return s.render(names, d)
}

// Render gives the tool skills of the agents of platform, in the order of req.
// It uses the same key and agent name as a run of each agent, with wakes on.
func (s *SkillService) Render(platform, version string, req adapter.SkillsRequest) adapter.SkillsAnswer {
	ans := adapter.SkillsAnswer{
		Version: version,
		Skills:  map[string]adapter.SkillText{},
		Agents:  make([][]string, len(req.Agents)),
	}
	kind := key.KindTask
	if platform == key.PlatformMultica {
		kind = key.KindIssue
	}
	for i, a := range req.Agents {
		names := []string{}
		if s != nil {
			run := wire.RunRequest{
				Key:       key.Key{Platform: platform, Scope: a.Scope, Agent: a.Agent, Kind: kind},
				AgentName: a.Name,
			}
			for _, sk := range s.ForRun(run, true) {
				ans.Skills[sk.Name] = adapter.SkillText{Description: sk.Description, Content: sk.Content}
				names = append(names, sk.Name)
			}
		}
		ans.Agents[i] = names
	}
	return ans
}

// data gives the values of the installation that the skill texts use.
func (s *SkillService) data() (d toolskills.Data) {
	if s.Macs != nil {
		d.Macs, d.Plans, d.MemoryGB = s.Macs()
	}
	if s.LinuxMachines != nil {
		d.LinuxMachines, d.LinuxJobs = s.LinuxMachines()
	}
	return d
}

// render gives the skills with these names. A fault of one skill is one log
// line.
func (s *SkillService) render(names []string, d toolskills.Data) []toolskills.Skill {
	var out []toolskills.Skill
	for _, name := range names {
		sk, err := toolskills.Render(name, d)
		if err != nil {
			s.logf("skills: %v", err)
			continue
		}
		out = append(out, sk)
	}
	return out
}

// skillRule is the rule of one tool skill. The runs and the page of the portal
// use the same rule, so they cannot differ.
type skillRule struct {
	agents []string                   // the agents that the owner named for the tool
	gets   func(wire.RunRequest) bool // the agent of this run gets the skill
	why    string                     // the reason when no agent of agents gets it
}

// rules gives the rule of each tool skill for the Macs and the machines of d.
func (s *SkillService) rules(d toolskills.Data) map[string]skillRule {
	tool := func(agents []string, onFor func(key.Key) bool, why string) skillRule {
		return skillRule{agents, func(req wire.RunRequest) bool { return onFor(req.Key) }, why}
	}
	var web, conn, audio, mobbin, jobs, linuxJobs, arts []string
	if s.JobAgents != nil {
		jobs = s.JobAgents()
	}
	if s.LinuxJobAgents != nil {
		linuxJobs = s.LinuxJobAgents()
	}
	audioWhy, mobbinWhy := "Audio is off.", "Mobbin is off."
	if s.WebFetch != nil {
		web = s.WebFetch.Agents
	}
	if s.Connector != nil {
		conn = s.Connector.Agents
	}
	if s.Artifacts != nil {
		arts = s.Artifacts.Agents
	}
	if s.Audio != nil {
		audio = s.Audio.Agents
		if s.Audio.APIKey == "" && len(audio) > 0 {
			audioWhy = "Audio has no key."
		}
	}
	if s.Mobbin.On() {
		mobbin, mobbinWhy = s.Mobbin.Agents, "Mobbin is not signed in."
	}
	jobsWhy := "No agent can send macOS jobs."
	if d.Macs == 0 {
		jobsWhy = "There is no Mac that joined."
	}
	linuxWhy := "No agent can send Linux jobs."
	if d.LinuxMachines == 0 {
		linuxWhy = "There is no Linux machine that joined."
	}
	return map[string]skillRule{
		"usage":     {[]string{"all"}, func(wire.RunRequest) bool { return true }, ""},
		"web-fetch": tool(web, s.WebFetch.OnFor, "Web fetch is off."),
		"connector": tool(conn, s.Connector.OnFor, "The connector is off."),
		"artifacts": tool(arts, s.Artifacts.OnFor, "Artifacts are off."),
		"macos-run": {jobs, func(req wire.RunRequest) bool {
			return d.Macs > 0 && s.CanSendJobs != nil && s.CanSendJobs(req)
		}, jobsWhy},
		"linux-run": {linuxJobs, func(req wire.RunRequest) bool {
			return d.LinuxMachines > 0 && s.CanSendLinuxJobs != nil && s.CanSendLinuxJobs(req)
		}, linuxWhy},
		"audio":  tool(audio, s.Audio.OnFor, audioWhy),
		"mobbin": tool(mobbin, s.Mobbin.OnFor, mobbinWhy),
	}
}

// Install writes the skills of the tools of a run into the folder in which its program
// looks for skills, and removes the tool skills that the agent does not have now. It
// gives the names of the skills that it wrote. A run of Multica names the folder; the
// container of an older version does not, and then its agent has the skills that Multica
// gives it. A fault does not stop the run: it is one log line.
func (s *SkillService) Install(req wire.RunRequest) []string {
	folder := req.SkillsDir
	if folder == "" && req.Key.Platform != key.PlatformMultica {
		config := ""
		switch prog, _ := wire.ProgramOf(req.Program); prog {
		case wire.ProgramClaude:
			config = req.Env["CLAUDE_CONFIG_DIR"]
		case wire.ProgramCodex:
			config = req.Env["CODEX_HOME"]
		}
		if config != "" {
			folder = filepath.Clean(config) + "/skills"
		}
	}
	if folder == "" {
		return nil
	}
	folder = filepath.Clean(folder)
	skills := s.ForRun(req, s.CanWake != nil && s.CanWake(req.Key))
	s.mu.Lock()
	defer s.mu.Unlock()
	names, err := s.install(req.Key, folder, skills)
	if err != nil {
		s.logf("skills of key %s in %s: %s", req.Key.ID(), folder, strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	return names
}

func (s *SkillService) install(k key.Key, folder string, skills []toolskills.Skill) (names []string, err error) {
	root, err := s.openFolder(k, filepath.Dir(folder))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	dir := filepath.Base(folder)
	if err := makeSkillDir(root, dir); err != nil {
		return nil, err
	}
	var faults []error
	for _, sk := range skills {
		if err := writeSkill(root, dir, sk); err != nil {
			faults = append(faults, err)
		} else {
			names = append(names, sk.Name)
		}
	}
	for _, name := range toolskills.Names {
		if !slices.ContainsFunc(skills, func(sk toolskills.Skill) bool { return sk.Name == name }) {
			faults = append(faults, removeSkill(root, dir, name))
		}
	}
	return names, errors.Join(faults...)
}

// openFolder opens the folder that has the folder of the skills. A sandbox
// writes there, so all access goes through the root that this gives: no link
// in the folder leads the broker out of it.
func (s *SkillService) openFolder(k key.Key, folder string) (*os.Root, error) {
	root, rel, err := taskRoot(k, folder, s.WorkRoot)
	if err != nil || rel == "." {
		return root, err
	}
	defer root.Close()
	// The work folder of a run of Multica has no folder of the program yet.
	if err := makeSkillDir(root, rel); err != nil {
		return nil, err
	}
	return openFolderIn(root, rel)
}

// makeSkillDir makes the folder dir if it is not there.
func makeSkillDir(root *os.Root, dir string) error {
	err := root.Mkdir(dir, 0o755)
	if err == nil {
		return root.Chmod(dir, 0o755) // not less because of the umask
	}
	if !errors.Is(err, fs.ErrExist) {
		return err
	}
	st, err := root.Stat(dir)
	if err == nil && !st.IsDir() {
		err = fmt.Errorf("%s is not a folder", dir)
	}
	return err
}

// readSkill reads a SKILL.md. A sandbox can put each type of file there: a
// FIFO does not block this, and only a regular file is read.
func readSkill(root *os.Root, file string) (string, error) {
	f, err := root.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", file)
	}
	b, err := io.ReadAll(io.LimitReader(f, skillMaxRead))
	return string(b), err
}

func noMark(file string) error {
	return fmt.Errorf("%s has no mark of Groundcrew; it stays", file)
}

// writeSkill writes the SKILL.md of sk. A program that reads it at the same
// time sees the old file or the new file, never a part.
func writeSkill(root *os.Root, in string, sk toolskills.Skill) error {
	dir := path.Join(in, sk.Name)
	if err := makeSkillDir(root, dir); err != nil {
		return err
	}
	file := path.Join(dir, "SKILL.md")
	old, err := readSkill(root, file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case old == sk.Content:
		return nil
	case !toolskills.Marked(old):
		return noMark(file)
	}
	tmp := path.Join(dir, skillTemp)
	// A broker that stopped in a write can leave it.
	if err := root.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(sk.Content)
	err = errors.Join(werr, f.Chmod(0o644), f.Close())
	if err == nil {
		err = root.Rename(tmp, file)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// removeSkill removes the SKILL.md of the tool skill name if Groundcrew wrote
// it, and then its folder if that is empty. A sandbox can put each tree there,
// so this does not go into the folder.
func removeSkill(root *os.Root, in, name string) error {
	dir := path.Join(in, name)
	file := path.Join(dir, "SKILL.md")
	old, err := readSkill(root, file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !toolskills.Marked(old):
		return noMark(file)
	}
	if err := root.Remove(file); err != nil {
		return err
	}
	if err := root.Remove(path.Join(dir, skillTemp)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := root.Remove(dir); err != nil && !errors.Is(err, syscall.ENOTEMPTY) {
		return err
	}
	return nil
}

func (s *SkillService) logf(format string, a ...any) {
	if s.Log != nil {
		s.Log(format, a...)
		return
	}
	log.Printf(format, a...)
}
