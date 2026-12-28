package broker

import (
	"archive/zip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/toolskills"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// skillsPage is the page of a broker with the skill service s.
func skillsPage(t *testing.T, s *SkillService, settingsFile string) *pageFix {
	t.Helper()
	f := &pageFix{t: t, a: &Admin{Version: "abc1234", Skills: s, Settings: &SettingsService{File: settingsFile}}}
	f.a.M, _ = newTestManager(t, &fakeSandboxes{})
	srv := httptest.NewServer(AdminHandler(f.a, pageKey))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

// jobSkills is a skill service with the Macs and the job agents that are
// given.
func jobSkills(macs int, agents ...string) *SkillService {
	return &SkillService{
		Macs:        func() (int, int, int) { return macs, macs * 2, 8 },
		JobAgents:   func() []string { return agents },
		CanSendJobs: AgentSet(agents),
	}
}

func getSkills(t *testing.T, f *pageFix) (out SkillsView) {
	t.Helper()
	r, body := f.do("GET", "/api/skills", pageKey, "", false)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/skills: %d %s", r.StatusCode, body)
	}
	must(t, json.Unmarshal([]byte(body), &out))
	return out
}

func TestSkillsAPI(t *testing.T) {
	signedIn := filepath.Join(t.TempDir(), "mobbin.json")
	writeTestFile(t, signedIn, `{"refresh_token":"r"}`)
	notSignedIn := filepath.Join(t.TempDir(), "none")
	type row struct {
		on     bool
		agents string
		why    string
	}
	all := row{on: true, agents: "all"}
	off := func(why string) row { return row{why: why} }
	noLinux := off("There is no Linux machine that joined.")
	with := func(s *SkillService, change func(*SkillService)) *SkillService {
		change(s)
		return s
	}
	for _, c := range []struct {
		name string
		s    *SkillService
		want []row // in the order of toolskills.Names
	}{
		{"nothing", &SkillService{}, []row{all, off("Web fetch is off."), off("The connector is off."), off("Artifacts are off."), off("There is no Mac that joined."), noLinux, off("Audio is off."), off("Mobbin is off.")}},
		{"all on", with(jobSkills(1, "all"), func(s *SkillService) {
			s.WebFetch = &WebFetchService{Agents: []string{"a1", "all"}}
			s.Connector = &ConnectorService{Agents: []string{"a1", "a2"}, BaseURL: "http://c", TokenFile: "f"}
			s.Audio = &AudioService{APIKey: "sample-key", Agents: []string{"a1"}}
			s.Mobbin = &MobbinService{Agents: []string{"all"}, File: signedIn}
		}), []row{all, all, {on: true, agents: "a1,a2"}, off("Artifacts are off."), all, noLinux, {on: true, agents: "a1"}, all}},
		{"no key, not signed in, no job agent", with(jobSkills(1, ""), func(s *SkillService) {
			s.Connector = &ConnectorService{Agents: []string{"all"}, TokenFile: "f"} // no URL
			s.Audio = &AudioService{Agents: []string{"all"}}
			s.Mobbin = &MobbinService{Agents: []string{"all"}, File: notSignedIn}
		}), []row{all, off("Web fetch is off."), off("The connector is off."), off("Artifacts are off."), off("No agent can send macOS jobs."), noLinux, off("Audio has no key."), off("Mobbin is not signed in.")}},
		{"job agents by name, no audio agent", with(jobSkills(2, "Dev Agent", " qa"), func(s *SkillService) {
			s.Audio = &AudioService{APIKey: "sample-key"}
		}), []row{all, off("Web fetch is off."), off("The connector is off."), off("Artifacts are off."), {on: true, agents: "Dev Agent,qa"}, noLinux, off("Audio is off."), off("Mobbin is off.")}},
		{"job agents, no Mac", jobSkills(0, "all"), []row{all, off("Web fetch is off."), off("The connector is off."), off("Artifacts are off."), off("There is no Mac that joined."), noLinux, off("Audio is off."), off("Mobbin is off.")}},
	} {
		f := skillsPage(t, c.s, "")
		r, body := f.do("GET", "/api/skills", pageKey, "", false)
		if r.StatusCode != http.StatusOK || strings.Contains(body, "sample-key") || strings.Contains(body, `"agents":null`) || !strings.Contains(body, `"downloaded":null`) {
			t.Fatalf("%s: %d %s", c.name, r.StatusCode, body)
		}
		v := getSkills(t, f)
		if v.Version != "abc1234" || len(v.Skills) != len(toolskills.Names) {
			t.Fatalf("%s: %+v", c.name, v)
		}
		for i, got := range v.Skills {
			want := c.want[i]
			if got.Name != toolskills.Names[i] || got.Description == "" || got.On != want.on || strings.Join(got.Agents, ",") != want.agents || got.Why != want.why {
				t.Errorf("%s: %s: on=%v agents=%q why=%q, want %+v", c.name, got.Name, got.On, got.Agents, got.Why, want)
			}
		}
	}
	f := skillsPage(t, &SkillService{}, "")
	if r, _ := f.do("GET", "/api/skills", "", "", false); r.StatusCode != http.StatusUnauthorized {
		t.Errorf("no session: %d", r.StatusCode)
	}
}

// The page and a run use one rule: a skill is on for the page when a run of a
// named agent gets it.
func TestSkillsPageAgreesWithRun(t *testing.T) {
	s := jobSkills(1, "dev")
	s.WebFetch = &WebFetchService{Agents: []string{"dev"}}
	f := skillsPage(t, s, "")
	var run, page []string
	for _, sk := range s.ForRun(skillReq("claude", "/c"), false) {
		run = append(run, sk.Name)
	}
	for _, sk := range getSkills(t, f).Skills {
		if sk.On && (slices.Contains(sk.Agents, "dev") || slices.Contains(sk.Agents, "all")) {
			page = append(page, sk.Name)
		}
	}
	if !slices.Equal(run, page) {
		t.Errorf("run %q, page %q", run, page)
	}
}

func zipFiles(t *testing.T, body string) map[string]string {
	t.Helper()
	z, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	must(t, err)
	out := map[string]string{}
	for _, file := range z.File {
		r, err := file.Open()
		must(t, err)
		b, err := io.ReadAll(r)
		must(t, err)
		must(t, r.Close())
		out[file.Name] = string(b)
	}
	return out
}

func TestSkillsZip(t *testing.T) {
	s := jobSkills(2, "dev")
	s.WebFetch = &WebFetchService{Agents: []string{"a1"}}
	s.CanSendJobs = AgentSet([]string{"dev"})
	settingsFile := filepath.Join(t.TempDir(), "settings.json")
	f := skillsPage(t, s, settingsFile)
	must(t, f.a.Settings.SetExtraHosts([]string{"pypi.org"}))

	if r, _ := f.do("GET", "/api/skills.zip", "", "", false); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no session: %d", r.StatusCode)
	}
	if v := getSkills(t, f); v.Downloaded != nil {
		t.Fatalf("downloaded before a download: %v", v.Downloaded)
	}
	r, body := f.do("GET", "/api/skills.zip", pageKey, "", false)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
	for header, want := range map[string]string{"Content-Type": "application/zip", "Content-Disposition": `attachment; filename="groundcrew-skills.zip"`, "Cache-Control": "no-store"} {
		if got := r.Header.Get(header); got != want {
			t.Errorf("%s: %q", header, got)
		}
	}
	files := zipFiles(t, body)
	var names []string
	for name, content := range files {
		names = append(names, name)
		if !toolskills.Marked(content) {
			t.Errorf("%s has no mark", name)
		}
	}
	slices.Sort(names)
	if want := []string{"macos-run/SKILL.md", "usage/SKILL.md", "web-fetch/SKILL.md"}; !slices.Equal(names, want) {
		t.Fatalf("files %q, want %q", names, want)
	}
	// The data of the broker, and no wake-up.
	want, err := toolskills.Render("macos-run", toolskills.Data{Macs: 2, Plans: 4, MemoryGB: 8})
	must(t, err)
	if files["macos-run/SKILL.md"] != want.Content {
		t.Errorf("macos-run: %s", files["macos-run/SKILL.md"])
	}

	first := getSkills(t, f).Downloaded
	if first == nil {
		t.Fatal("no download time")
	}
	// The time and the hosts stay through a restart, and a save of the hosts
	// keeps the time.
	again := skillsPage(t, s, settingsFile)
	if v := getSkills(t, again); v.Downloaded == nil || !v.Downloaded.Equal(*first) {
		t.Errorf("after the restart: %v, want %v", v.Downloaded, first)
	}
	if got := again.a.Settings.ExtraHosts(); !slices.Equal(got, []string{"pypi.org"}) {
		t.Errorf("hosts %q", got)
	}
	must(t, again.a.Settings.SetExtraHosts([]string{"crates.io"}))
	if got := getSkills(t, skillsPage(t, s, settingsFile)).Downloaded; got == nil || !got.Equal(*first) {
		t.Errorf("after a save of the hosts: %v", got)
	}
}

// A settings file that the broker cannot write does not stop the download.
func TestSkillsZipSettingsFault(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "file")
	writeTestFile(t, dir, "a file\n")
	logs := &logLines{}
	s := &SkillService{Log: logs.log, CanSendJobs: func(wire.RunRequest) bool { return false }}
	f := skillsPage(t, s, filepath.Join(dir, "settings.json"))
	r, body := f.do("GET", "/api/skills.zip", pageKey, "", false)
	if r.StatusCode != http.StatusOK || len(zipFiles(t, body)) != 1 || len(logs.lines) != 1 {
		t.Errorf("%d, log %q", r.StatusCode, logs.lines)
	}
}

// With no skill service there are no routes.
func TestSkillsAPIOff(t *testing.T) {
	f := newPageFix(t)
	for _, path := range []string{"/api/skills", "/api/skills.zip"} {
		if r, _ := f.do("GET", path, pageKey, "", false); r.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d", path, r.StatusCode)
		}
	}
}

// A settings file that is not good JSON stays as <file>.bad: the write of the
// download time does not destroy it.
func TestSkillsZipKeepsBadSettingsFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	bad := `{"extra_hosts":["pypi.org",]}`
	writeTestFile(t, file, bad)
	f := skillsPage(t, &SkillService{}, file)
	if r, body := f.do("GET", "/api/skills.zip", pageKey, "", false); r.StatusCode != http.StatusOK {
		t.Fatalf("%d %s", r.StatusCode, body)
	}
	if b, err := os.ReadFile(file + ".bad"); err != nil || string(b) != bad {
		t.Errorf("the bad file: %q %v", b, err)
	}
	if (&SettingsService{File: file}).SkillsDownloaded() == nil {
		t.Error("no download time in the new file")
	}
}
