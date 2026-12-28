package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// The Settings page of the portal: the hosts that a sandbox can reach, and
// the versions of the three services.

const settingsMaxHosts = 100

// SettingsService keeps the settings that the owner changes in the portal.
type SettingsService struct {
	File string // the settings file ("" keeps no file)
	// Versions of the parts, for the page.
	BrokerVersion  string
	OpenSandboxURL string // lifecycle API base, for example http://opensandbox-server:8080/v1
	ConnectorURL   string // for example http://connector:3000; "": no connector
	HTTP           *http.Client
	// Check is optional: the daily check of the programs.
	Check *ProgramCheck

	mu         sync.Mutex
	loaded     bool
	hosts      []string
	downloaded *time.Time // the last download of the tool skills
}

type settingsFile struct {
	ExtraHosts       []string   `json:"extra_hosts"`
	SkillsDownloaded *time.Time `json:"skills_downloaded,omitempty"`
}

func (s *SettingsService) load() {
	if s.loaded {
		return
	}
	s.loaded = true
	if s.File == "" {
		return
	}
	b, err := os.ReadFile(s.File)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var f settingsFile
	if err == nil {
		err = json.Unmarshal(b, &f)
	}
	if err != nil {
		// The next write of the settings must not destroy what is in the file.
		setAside(s.File, err, log.Printf)
		return
	}
	s.downloaded = f.SkillsDownloaded
	for _, h := range f.ExtraHosts {
		if validHostRule(h) {
			s.hosts = append(s.hosts, h)
		}
	}
}

// ExtraHosts gives the hosts that the owner added. A new sandbox can reach
// them, in addition to the fixed hosts.
func (s *SettingsService) ExtraHosts() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return slices.Clone(s.hosts)
}

var hostRuleRe = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// validHostRule accepts a host name ("pypi.org") or all hosts below a name
// ("*.pythonhosted.org"). It refuses IP addresses, ports, paths and a rule
// for a whole top-level domain: a sandbox must not reach the local network.
func validHostRule(h string) bool {
	if len(h) > 253 || net.ParseIP(h) != nil || !hostRuleRe.MatchString(h) {
		return false
	}
	name := strings.TrimPrefix(h, "*.")
	return strings.Contains(name, ".") && !strings.HasSuffix(name, ".local") && !strings.HasSuffix(name, ".internal") && !strings.HasSuffix(name, ".localhost")
}

// SetExtraHosts replaces the hosts that the owner added.
func (s *SettingsService) SetExtraHosts(hosts []string) error {
	seen := map[string]bool{}
	var clean []string
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || seen[h] {
			continue
		}
		if !validHostRule(h) {
			return fmt.Errorf("%q is not a host name: use a name such as pypi.org or *.pythonhosted.org (no address, no port, no path)", h)
		}
		seen[h] = true
		clean = append(clean, h)
	}
	if len(clean) > settingsMaxHosts {
		return fmt.Errorf("there are more than %d hosts", settingsMaxHosts)
	}
	sort.Strings(clean)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	s.hosts = clean
	if err := s.save(); err != nil {
		return err
	}
	log.Printf("settings: the owner set %d added host(s)", len(clean))
	return nil
}

// save writes the settings file. The caller holds s.mu.
func (s *SettingsService) save() error {
	if s.File == "" {
		return nil
	}
	b, _ := json.MarshalIndent(settingsFile{ExtraHosts: s.hosts, SkillsDownloaded: s.downloaded}, "", "  ")
	if err := os.MkdirAll(filepath.Dir(s.File), 0o700); err != nil {
		return err
	}
	tmp := s.File + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.File)
}

// SkillsDownloaded gives the time of the last download of the tool skills
// (nil: none).
func (s *SettingsService) SkillsDownloaded() *time.Time {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return s.downloaded
}

// SetSkillsDownloaded keeps the time of a download of the tool skills.
func (s *SettingsService) SetSkillsDownloaded(at time.Time) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	s.downloaded = &at
	return s.save()
}

// SettingsView is the data of the Settings page.
type SettingsView struct {
	// FixedHosts are the hosts in the code: each program's model hosts, the
	// GitHub hosts and the package hosts.
	FixedHosts map[string][]string `json:"fixed_hosts"`
	ExtraHosts []string            `json:"extra_hosts"`
	Versions   []PartVersion       `json:"versions"`
	// ProgramCheck is the last daily check (nil: the check is off).
	ProgramCheck *ProgramCheckView `json:"program_check,omitempty"`
}

// PartVersion is one service of the product.
type PartVersion struct {
	Part    string `json:"part"`
	Version string `json:"version,omitempty"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
}

func (s *SettingsService) get(ctx context.Context, url string, out any) error {
	hc := s.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Second}
	}
	rq, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(rq)
	if err != nil {
		return errors.New(safetext.Cause(err))
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// View gives the data of the Settings page. It asks the two other services
// for their health.
func (s *SettingsService) View(ctx context.Context) *SettingsView {
	v := &SettingsView{FixedHosts: map[string][]string{"github": githubHosts, "packages": packageHosts}, ExtraHosts: s.ExtraHosts()}
	if v.ExtraHosts == nil {
		v.ExtraHosts = []string{}
	}
	if s.Check != nil {
		pc := s.Check.View()
		v.ProgramCheck = &pc
	}
	for prog, hosts := range modelHosts {
		v.FixedHosts[prog] = hosts
	}
	v.Versions = append(v.Versions, PartVersion{Part: "broker", Version: s.BrokerVersion, OK: true})
	if s.OpenSandboxURL != "" {
		base := strings.TrimSuffix(strings.TrimRight(s.OpenSandboxURL, "/"), "/v1")
		p := PartVersion{Part: "opensandbox"}
		var ver struct {
			Version string `json:"version"`
		}
		if err := s.get(ctx, base+"/health", nil); err != nil {
			p.Error = err.Error()
		} else {
			p.OK = true
			if s.get(ctx, base+"/version", &ver) == nil {
				p.Version = ver.Version
			}
		}
		v.Versions = append(v.Versions, p)
	}
	if s.ConnectorURL != "" {
		p := PartVersion{Part: "openconnector"}
		if err := s.get(ctx, strings.TrimRight(s.ConnectorURL, "/")+"/health", nil); err != nil {
			p.Error = err.Error()
		} else {
			p.OK = true
		}
		v.Versions = append(v.Versions, p)
	}
	return v
}

// routes adds the API of the Settings page to the page mux.
func (s *SettingsService) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("GET /api/settings", auth(func(w http.ResponseWriter, r *http.Request) {
		adminReply(w, http.StatusOK, s.View(r.Context()))
	}))
	mux.HandleFunc("POST /api/settings/hosts", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Hosts []string `json:"hosts"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in) != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return
		}
		if err := s.SetExtraHosts(in.Hosts); err != nil {
			adminFail(w, http.StatusBadRequest, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	// The owner starts a check now. The answer comes at once; the page reads
	// the result from GET /api/settings.
	mux.HandleFunc("POST /api/settings/check", auth(func(w http.ResponseWriter, r *http.Request) {
		if s.Check == nil {
			adminFail(w, http.StatusNotFound, "the daily check is off")
			return
		}
		if err := s.Check.M.ready(""); err != nil {
			adminFail(w, http.StatusConflict, err.Error())
			return
		}
		if !s.Check.Start(context.WithoutCancel(r.Context())) {
			adminFail(w, http.StatusConflict, "a check runs now")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
}
