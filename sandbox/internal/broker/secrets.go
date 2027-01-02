package broker

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// The names of the secrets in the secret store. A name has lower-case
// letters, digits and hyphens.
const (
	secretGitHubToken   = "github-token"
	secretGitHubCA      = "github-proxy-ca"
	secretMobbin        = "mobbin-signin"
	secretAudioKey      = "elevenlabs-key"
	secretMachinesCert  = "machines-cert"
	secretConnectorKey  = "connector-encryption-key"
	secretAgentGHTokens = "github-agent-tokens"
	secretTunnelKey     = "tunnel-key"
	// The new key of OpenConnector while its rotation runs.
	secretConnectorKeyNext = "connector-encryption-key-next"
)

// signInSecret is the name of the sign-in of an agent program in the store.
func signInSecret(prog string) string { return "signin-" + prog }

// handFile is a file that a person put in the secrets folder by hand, and the
// secret that it is.
type handFile struct {
	File string // the name in the secrets folder
	Name string // the name in the store
	// PageWins is the rule at the first look, when the store has the secret
	// already: true keeps the secret of the store (the GitHub token), false
	// keeps the newer one of the two.
	PageWins bool
}

// handFiles are the files by hand that the store takes. The programs of
// managed have no entry: the LoginService takes their files.
func handFiles(managed map[string]bool) []handFile {
	out := []handFile{
		{File: "claude_oauth_token", Name: signInSecret(wire.ProgramClaude)},
		{File: "gh_pat", Name: secretGitHubToken, PageWins: true},
		{File: "elevenlabs_api_key", Name: secretAudioKey},
	}
	for prog, spec := range loginSpecs {
		if !managed[prog] {
			out = append(out, handFile{File: spec.Secret, Name: signInSecret(prog)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File < out[j].File })
	return out
}

// Secrets is the secret store as the parts of the broker use it. Behind it is
// one secretstore.Store: the built-in store, or a different one. It adds what
// is the same for each store:
//
//   - A copy in memory, so a read does not ask the store each time. Only the
//     broker writes to the store of an installation.
//   - The files that a person put in the secrets folder by hand: the store
//     takes a file when it is new or changed, or when the store does not have
//     the secret. The use of a secret reads only the store.
//
// A nil *Secrets is an empty store that cannot write.
type Secrets struct {
	Store secretstore.Store
	// HandDir is the secrets folder. "": no files by hand.
	HandDir string
	Hand    []handFile
	// MarkDir keeps, for each file by hand, the SHA-256 of the content that
	// the store took. "": only in memory.
	MarkDir string
	Now     func() time.Time

	mu      sync.Mutex
	loaded  bool
	entries map[string]secretstore.Entry
	values  map[string][]byte
	noHand  map[string]bool     // names whose file by hand a different part takes
	looked  map[string]handLook // by file: the file at the last look
	marks   map[string]string   // by file, when MarkDir is ""
}

type handLook struct {
	size  int64
	mtime time.Time
	had   bool // the store had the secret
}

// NewSecrets gives the secret store of a broker with the store st and the
// secrets folder handDir. The programs of managed are those of a LoginService.
func NewSecrets(st secretstore.Store, handDir, markDir string, managed map[string]bool) *Secrets {
	return &Secrets{Store: st, HandDir: handDir, MarkDir: markDir, Hand: handFiles(managed)}
}

func (s *Secrets) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// load reads the list of the store one time. s.mu is held.
func (s *Secrets) load() error {
	if s.loaded {
		return nil
	}
	es, err := s.Store.List()
	if err != nil {
		return err
	}
	s.entries, s.values = map[string]secretstore.Entry{}, map[string][]byte{}
	for _, e := range es {
		s.entries[e.Name] = e
	}
	s.loaded = true
	return nil
}

// Reload forgets the copy in memory: the next read asks the store.
func (s *Secrets) Reload() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.loaded, s.looked = false, nil
	s.mu.Unlock()
}

// Read gives the value of name as it was saved. The error is os.ErrNotExist
// when the store does not have the name.
func (s *Secrets) Read(name string) ([]byte, error) {
	if s == nil || s.Store == nil {
		return nil, os.ErrNotExist
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	s.takeHand(name)
	return s.read(name)
}

// read gives the value of name. s.mu is held, and the list is loaded.
func (s *Secrets) read(name string) ([]byte, error) {
	if !secretstore.GoodName(name) {
		return nil, secretstore.ErrBadName
	}
	if _, ok := s.entries[name]; !ok {
		return nil, os.ErrNotExist
	}
	if v, ok := s.values[name]; ok {
		return bytes.Clone(v), nil
	}
	v, ver, err := s.Store.Get(name)
	if errors.Is(err, secretstore.ErrNotFound) {
		delete(s.entries, name)
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	e := s.entries[name]
	e.Version = ver
	s.entries[name], s.values[name] = e, bytes.Clone(v)
	return v, nil
}

// Get gives the value of name with no space around it. An empty value is no
// value: the error is os.ErrNotExist.
func (s *Secrets) Get(name string) (string, error) {
	b, err := s.Read(name)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return "", os.ErrNotExist
	}
	return v, nil
}

// Write saves value as name.
func (s *Secrets) Write(name string, value []byte) error {
	if s == nil || s.Store == nil {
		return errors.New("secret store: there is no store")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	return s.write(name, value, time.Time{})
}

// write saves value as name. A zero at is now. s.mu is held, and the list is
// loaded.
func (s *Secrets) write(name string, value []byte, at time.Time) error {
	var ver string
	var err error
	timed, ok := s.Store.(interface {
		PutAt(string, []byte, time.Time) (string, error)
	})
	if at.IsZero() || !ok {
		at = s.now()
		ver, err = s.Store.Put(name, value)
	} else {
		ver, err = timed.PutAt(name, value, at)
	}
	if err != nil {
		return err
	}
	s.entries[name], s.values[name] = secretstore.Entry{Name: name, Version: ver, Time: at.UTC()}, bytes.Clone(value)
	return nil
}

// Set saves the text value as name. An empty value removes the name.
func (s *Secrets) Set(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return s.Delete(name)
	}
	return s.Write(name, []byte(value))
}

// Delete removes name. It is not an error when the store does not have it.
// A file by hand for the name that is in the secrets folder is taken again at
// the next read: to remove the secret, the person removes that file too.
func (s *Secrets) Delete(name string) error {
	if s == nil || s.Store == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	if err := s.Store.Delete(name); err != nil {
		return err
	}
	delete(s.entries, name)
	delete(s.values, name)
	return nil
}

// Time gives the time when name was saved. ok is false when the store does
// not have it.
func (s *Secrets) Time(name string) (at time.Time, ok bool) {
	if s == nil || s.Store == nil {
		return at, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.load() != nil {
		return at, false
	}
	s.takeHand(name)
	e, ok := s.entries[name]
	return e.Time, ok
}

// Entries gives the secrets of the store, sorted by name, with no value.
func (s *Secrets) Entries() ([]secretstore.Entry, error) {
	if s == nil || s.Store == nil {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	for _, h := range s.Hand {
		s.takeHand(h.Name)
	}
	out := make([]secretstore.Entry, 0, len(s.entries))
	for _, e := range s.entries {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Describe tells where the secrets are.
func (s *Secrets) Describe() secretstore.Info {
	if s == nil || s.Store == nil {
		return secretstore.Info{Title: "none", Place: "This broker has no secret store."}
	}
	return s.Store.Describe()
}

// AudioKey gives the key of ElevenLabs of the secret store, or "".
func (s *Secrets) AudioKey() string {
	v, _ := s.Get(secretAudioKey)
	return v
}

// leaveHandTo tells the store that a different part takes the file by hand of
// name.
func (s *Secrets) leaveHandTo(name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.noHand == nil {
		s.noHand = map[string]bool{}
	}
	s.noHand[name] = true
	s.mu.Unlock()
}

// FromHand tells if the secret name of the store is the content of its file
// by hand in the secrets folder.
func (s *Secrets) FromHand(name string) bool {
	if s == nil || s.Store == nil || s.HandDir == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.load() != nil || s.noHand[name] {
		return false
	}
	s.takeHand(name)
	have, err := s.read(name)
	if err != nil {
		return false
	}
	for _, h := range s.Hand {
		if h.Name != name {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.HandDir, h.File))
		if err == nil && len(bytes.TrimSpace(b)) > 0 && bytes.Equal(bytes.TrimSpace(b), bytes.TrimSpace(have)) {
			return true
		}
	}
	return false
}

// HandCopies gives the files of the secrets folder that the store looked at
// and does not need any more: it has their secret, from the file or newer.
// The person can delete them.
func (s *Secrets) HandCopies() []string {
	if s == nil || s.Store == nil || s.HandDir == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.load() != nil {
		return nil
	}
	var out []string
	for _, h := range s.Hand {
		if s.noHand[h.Name] {
			continue
		}
		s.takeHand(h.Name)
		b, err := os.ReadFile(filepath.Join(s.HandDir, h.File))
		if err != nil || len(bytes.TrimSpace(b)) == 0 {
			continue
		}
		if _, ok := s.entries[h.Name]; ok && s.mark(h.File) == sha256Hex(b) {
			out = append(out, h.File)
		}
	}
	if _, ok := s.entries[secretAgentGHTokens]; ok {
		files, _ := filepath.Glob(filepath.Join(s.HandDir, "gh_pat_*"))
		for _, p := range files {
			fi, err := os.Stat(p)
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			b, err := os.ReadFile(p)
			if err != nil || len(bytes.TrimSpace(b)) == 0 {
				continue
			}
			name := filepath.Base(p)
			if s.mark(name) == sha256Hex(b) {
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// AgentTokens gives the per-agent GitHub tokens imported from secrets/gh_pat_*
// into the secret store. It returns nil when none are stored or the store is
// locked.
func (s *Secrets) AgentTokens() map[string]string {
	b, err := s.Read(secretAgentGHTokens)
	if err != nil || len(b) == 0 {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return nil
	}
	return m
}

// ImportAgentTokens copies any non-empty secrets/gh_pat_* files into the secret
// store under secretAgentGHTokens, records their SHA-256 marks, and returns the
// file basenames that are verified in the store and safe to delete.
func (s *Secrets) ImportAgentTokens() ([]string, error) {
	if s == nil || s.Store == nil || s.HandDir == "" {
		return nil, nil
	}
	files, _ := filepath.Glob(filepath.Join(s.HandDir, "gh_pat_*"))
	if len(files) == 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	tokens := map[string]string{}
	if b, err := s.read(secretAgentGHTokens); err == nil && len(b) > 0 {
		_ = json.Unmarshal(b, &tokens)
	}
	changed := false
	type seenFile struct {
		base, sum string
	}
	var seen []seenFile
	for _, p := range files {
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil || len(bytes.TrimSpace(b)) == 0 {
			continue
		}
		base := filepath.Base(p)
		agent := strings.TrimPrefix(base, "gh_pat_")
		tok := strings.TrimSpace(string(b))
		if agent == "" || tok == "" {
			continue
		}
		sum := sha256Hex(b)
		if tokens[agent] != tok {
			tokens[agent] = tok
			changed = true
		}
		seen = append(seen, seenFile{base: base, sum: sum})
	}
	if len(seen) == 0 {
		return nil, nil
	}
	if changed || s.entries[secretAgentGHTokens].Name == "" {
		raw, err := json.Marshal(tokens)
		if err != nil {
			return nil, err
		}
		if len(raw) > secretstore.MaxValue {
			return nil, secretstore.ErrTooLarge
		}
		if err := s.write(secretAgentGHTokens, raw, time.Time{}); err != nil {
			return nil, err
		}
	}
	var imported []string
	for _, f := range seen {
		s.setMark(f.base, f.sum)
		imported = append(imported, f.base)
	}
	sort.Strings(imported)
	return imported, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// mark gives the SHA-256 of the content of file that the store took ("":
// none). s.mu is held.
func (s *Secrets) mark(file string) string {
	if s.MarkDir == "" {
		return s.marks[file]
	}
	b, _ := os.ReadFile(filepath.Join(s.MarkDir, file+".sha256"))
	return strings.TrimSpace(string(b))
}

// setMark keeps sum as the mark of file. s.mu is held.
func (s *Secrets) setMark(file, sum string) {
	if s.MarkDir == "" {
		if s.marks == nil {
			s.marks = map[string]string{}
		}
		s.marks[file] = sum
		return
	}
	if err := filestore.Write(filepath.Join(s.MarkDir, file+".sha256"), []byte(sum+"\n")); err != nil {
		log.Printf("secret store: the mark of the file %s was not saved, so the store takes the file again at the next start: %v", file, err)
	}
}

// takeHand copies the file by hand of name into the store, when the file is
// new or changed, or when the store does not have the secret. At the first
// look at a file, a secret that the store has can stay (see handFile). It
// logs a fault and gives no error: the read that follows gives what the store
// has. s.mu is held, and the list is loaded.
func (s *Secrets) takeHand(name string) {
	if s.HandDir == "" || s.noHand[name] {
		return
	}
	for _, h := range s.Hand {
		if h.Name != name {
			continue
		}
		fi, err := os.Stat(filepath.Join(s.HandDir, h.File))
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		have, had := s.entries[name]
		look := handLook{size: fi.Size(), mtime: fi.ModTime(), had: had}
		if s.looked[h.File] == look {
			continue
		}
		if s.looked == nil {
			s.looked = map[string]handLook{}
		}
		b, err := os.ReadFile(filepath.Join(s.HandDir, h.File))
		if err != nil || len(bytes.TrimSpace(b)) == 0 {
			continue // no value: the next look reads it again
		}
		s.looked[h.File] = look
		if len(b) > secretstore.MaxValue {
			log.Printf("secret store: the file %s of the secrets folder is larger than 24 KB: the store does not take it", h.File)
			continue
		}
		sum, mark := sha256Hex(b), s.mark(h.File)
		switch {
		case had && mark == sum:
			continue // the store took this content before
		case had && mark == "" && (h.PageWins || !fi.ModTime().After(have.Time)):
			// The first look: the secret of the store stays.
			s.setMark(h.File, sum)
			continue
		}
		if err := s.write(name, b, fi.ModTime()); err != nil {
			delete(s.looked, h.File)
			log.Printf("secret store: the file %s of the secrets folder was not taken: %v", h.File, err)
			continue
		}
		s.setMark(h.File, sum)
		s.looked[h.File] = handLook{size: fi.Size(), mtime: fi.ModTime(), had: true}
		log.Printf("secret store: took the file %s of the secrets folder", h.File)
	}
}

// oldSecretFiles are the plain files in which a broker before the secret store
// kept its secrets, in its login store.
func oldSecretFiles(loginStore string, managed map[string]bool) map[string][]string {
	in := func(parts ...string) string { return filepath.Join(append([]string{loginStore}, parts...)...) }
	out := map[string][]string{
		secretGitHubToken:                {in("secrets", "gh_pat")},
		secretGitHubCA:                   {in("secrets", "github_proxy_ca")},
		signInSecret(wire.ProgramClaude): {in(claudeTokenFile)},
		secretMobbin:                     {in("mobbin.json")},
		secretMachinesCert:               {in("hosts", "hosts_cert.pem"), in("hosts", "hosts_key.pem")},
	}
	for prog, spec := range loginSpecs {
		if managed[prog] {
			out[signInSecret(prog)] = []string{in(prog + ".json")}
		} else {
			out[signInSecret(prog)] = []string{in(spec.Secret)}
		}
	}
	return out
}

// TakeOldSecrets moves the secrets of a broker before the secret store into
// the built-in store st. The plain files stay until DropOld of st, so that the
// older version can start again after an update that failed. It gives the
// names that the store took.
func TakeOldSecrets(st *secretstore.Builtin, loginStore string, managed map[string]bool) ([]string, error) {
	var took []string
	var errs []error
	files := oldSecretFiles(loginStore, managed)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		ok, err := st.KeepOld(name, files[name]...)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
		if ok {
			took = append(took, name)
		}
	}
	return took, errors.Join(errs...)
}
