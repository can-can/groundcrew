package broker

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
)

// MacSettings are the values of one Mac. A number that is 0 is not set: the
// value of .env or the default is used (MacService).
type MacSettings struct {
	Name string `json:"name"`
	// OS is osLinux for a Linux machine, and "" for a Mac. It does not change: a
	// Linux machine has no VM, so it has no size and no test plans.
	OS string `json:"os,omitempty"`
	// TokenSHA256 is the SHA-256 of the token of the host agent, in hex ("":
	// the Mac did not join). It is not in the JSON, so no API answer has it.
	TokenSHA256 string `json:"-"`
	// NextTokenSHA256 is the token of a join after the first one. It takes the
	// place of TokenSHA256 when a host agent connects with it before
	// NextTokenEnd.
	NextTokenSHA256 string    `json:"-"`
	NextTokenEnd    time.Time `json:"-"`
	// AskSHA256 is the SHA-256 of the key with which a Linux machine can ask for a new
	// token after a restart, in hex ("": it cannot ask). See MacAsks.
	AskSHA256 string `json:"-"`
	// Address is the host name or the address of the broker as this Mac sees
	// it, with no port. It is for the join command ("": not known).
	Address string `json:"address,omitempty"`
	// Agents are the names of the agents that can send macOS jobs, or "all".
	Agents []string `json:"agents"`
	// The size of a new build VM.
	CPU      int `json:"cpu"`
	MemoryMB int `json:"memory_mb"`
	DiskGB   int `json:"disk_gb"`
	// The limits of TartHost.
	Jobs  int       `json:"jobs"`
	Plans int       `json:"plans"`
	Lanes int       `json:"lanes"`
	Added time.Time `json:"added"`
}

var (
	tokenHashRe = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// macAddressRe is a host name or an IPv4 address: the host agent uses IPv4.
	// The text goes into a shell command, so no other character is good.
	macAddressRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

// check gives an errBadInput when a value is not good. The limits of the build
// VM are those of the host agent.
func (m MacSettings) check() error {
	if !hostNameRe.MatchString(m.Name) {
		return errBadInput(fmt.Sprintf("bad Mac name %q: use a-z, 0-9 and -, 31 characters at most", m.Name))
	}
	if m.OS != "" && m.OS != osLinux {
		return errBadInput(fmt.Sprintf("%s: the system must be linux, or empty for a Mac", m.Name))
	}
	for _, h := range []string{m.TokenSHA256, m.NextTokenSHA256, m.AskSHA256} {
		if h != "" && !tokenHashRe.MatchString(h) {
			return errBadInput("Mac " + m.Name + ": the token is not a SHA-256 in hex")
		}
	}
	if m.Address != "" && !macAddressRe.MatchString(m.Address) {
		return errBadInput("The address must be the name or the IPv4 address of the Docker host as the Mac sees it, with no port.")
	}
	for _, a := range m.Agents {
		if nameRef(splitAgent(a)) == "" {
			return errBadInput(fmt.Sprintf("Mac %s: bad agent name %q", m.Name, a))
		}
	}
	for _, v := range []struct {
		what          string
		n, least, top int
	}{
		{"CPUs", m.CPU, 1, 99},
		{"memory in MB", m.MemoryMB, 1024, 999999},
		{"disk in GB", m.DiskGB, 20, 4000},
		{"jobs", m.Jobs, 1, MaxHostJobs},
		{"test plans", m.Plans, 1, MaxHostPlans},
		{"devices of one test plan", m.Lanes, 1, MaxHostLanes},
	} {
		if v.n != 0 && (v.n < v.least || v.n > v.top) {
			return errBadInput(fmt.Sprintf("Mac %s: %s: %d is not from %d to %d", m.Name, v.what, v.n, v.least, v.top))
		}
	}
	return nil
}

// MacStore keeps the Macs that a person added on the page.
type MacStore struct {
	File string // "": the Macs are only in memory

	mu     sync.Mutex
	loaded bool
	macs   []MacSettings // in the order in which they were added
}

type macsFile struct {
	Macs []savedMac `json:"macs"`
}

type savedMac struct {
	MacSettings
	TokenSHA256     string    `json:"token_sha256,omitempty"`
	NextTokenSHA256 string    `json:"next_token_sha256,omitempty"`
	NextTokenEnd    time.Time `json:"next_token_end,omitzero"`
	AskSHA256       string    `json:"ask_sha256,omitempty"`
}

// load reads the file once, at the first use. s.mu is held.
func (s *MacStore) load() {
	if s.loaded {
		return
	}
	s.loaded = true
	if s.File == "" {
		return
	}
	var f macsFile
	b, err := os.ReadFile(s.File)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(b, &f)
	}
	if err != nil {
		setAside(s.File, err, log.Printf)
		log.Printf("Macs: the broker does not know the Macs that were added on the page now: they cannot connect, and a job that ran on one of them ends as failed. Repair %s.bad, give it the name %s and start the broker again, or add the Macs again", s.File, s.File)
		return
	}
	left := false
	for _, r := range f.Macs {
		m := r.MacSettings
		m.TokenSHA256, m.NextTokenSHA256, m.NextTokenEnd = r.TokenSHA256, r.NextTokenSHA256, r.NextTokenEnd
		m.AskSHA256 = r.AskSHA256
		err := m.check()
		if err == nil && s.index(m.Name) >= 0 {
			err = fmt.Errorf("the name %q is there twice", m.Name)
		}
		if err != nil {
			log.Printf("Macs: the broker does not use a Mac of %s: %v", s.File, err)
			left = true
			continue
		}
		s.macs = append(s.macs, m)
	}
	if !left {
		return
	}
	// The next write does not have the Macs that were left out.
	if err := filestore.Write(s.File+".bad", b); err != nil {
		log.Printf("Macs: no copy of %s was made (%v); the next change on the page removes the Macs that the broker does not use from the file", s.File, err)
		return
	}
	log.Printf("Macs: a copy of the file is %s.bad; the next change on the page removes the Macs that the broker does not use from %s", s.File, s.File)
}

// index gives the place of the Mac in s.macs, or -1. s.mu is held.
func (s *MacStore) index(name string) int {
	return slices.IndexFunc(s.macs, func(m MacSettings) bool { return m.Name == name })
}

// write makes macs the list, in the file and in memory. s.mu is held.
func (s *MacStore) write(macs []MacSettings) error {
	if s.File != "" {
		f := macsFile{Macs: []savedMac{}}
		for _, m := range macs {
			f.Macs = append(f.Macs, savedMac{m, m.TokenSHA256, m.NextTokenSHA256, m.NextTokenEnd, m.AskSHA256})
		}
		b, err := json.MarshalIndent(f, "", "  ")
		if err != nil {
			return err
		}
		if err := filestore.Write(s.File, b); err != nil {
			return fmt.Errorf("save the Macs: %w", err)
		}
	}
	s.macs = macs
	return nil
}

// List gives the Macs in the order in which they were added.
func (s *MacStore) List() []MacSettings {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	out := slices.Clone(s.macs)
	for i := range out {
		out[i].Agents = slices.Clone(out[i].Agents)
	}
	return out
}

// get gives the Mac with this name (false: it is not in the store).
func (s *MacStore) get(name string) (MacSettings, bool) {
	for _, m := range s.List() {
		if m.Name == name {
			return m, true
		}
	}
	return MacSettings{}, false
}

// Put adds a Mac or replaces its values. For a Mac that is there, the system
// stays, and an empty token, an empty address and a zero time keep the saved ones:
// the page does not have the token.
func (s *MacStore) Put(m MacSettings) error {
	if err := m.check(); err != nil {
		return err
	}
	m.Agents = slices.Clone(m.Agents)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	macs := slices.Clone(s.macs)
	i := s.index(m.Name)
	if i < 0 {
		if m.Added.IsZero() {
			m.Added = time.Now().UTC()
		}
		return s.write(append(macs, m))
	}
	if m.TokenSHA256 == "" {
		m.TokenSHA256, m.NextTokenSHA256, m.NextTokenEnd = macs[i].TokenSHA256, macs[i].NextTokenSHA256, macs[i].NextTokenEnd
	}
	if m.AskSHA256 == "" {
		m.AskSHA256 = macs[i].AskSHA256
	}
	if m.Address == "" {
		m.Address = macs[i].Address
	}
	m.OS = macs[i].OS
	if m.Added.IsZero() {
		m.Added = macs[i].Added
	}
	macs[i] = m
	return s.write(macs)
}

// update changes the values of one Mac in one step, and gives the new ones. The
// error is errNone when the Mac is not there.
func (s *MacStore) update(name string, change func(m *MacSettings)) (MacSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	i := s.index(name)
	if i < 0 {
		return MacSettings{}, errNone
	}
	macs := slices.Clone(s.macs)
	change(&macs[i])
	if err := macs[i].check(); err != nil {
		return MacSettings{}, err
	}
	return macs[i], s.write(macs)
}

// Remove takes a Mac out of the store. The error is errNone when it is not there.
func (s *MacStore) Remove(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	i := s.index(name)
	if i < 0 {
		return errNone
	}
	return s.write(slices.Delete(slices.Clone(s.macs), i, i+1))
}
