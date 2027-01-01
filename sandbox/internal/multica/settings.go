package multica

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/seal"
)

// The Multica settings: the address of Multica and two tokens. The person
// saves them on the page, or they come from the environment and the secrets
// folder. The values of the page have priority, as a whole. All parts of the
// adapter ask Get for each use, so a change applies at once.
//
// Settings that are saved on the page but that the adapter cannot read or use
// are a fault, not "no settings": then there is no Multica, the file settings
// stay out of use, and nothing is deleted because of it.

// The names of the tokens in the secret store.
const (
	DaemonSecret = "multica_daemon_token"
	BrokerSecret = "multica_broker_token"
)

// The sources of the settings.
const (
	sourcePage = "page"
	sourceFile = "file"
)

const (
	// checkTime is the time for each request of the check.
	checkTime = 10 * time.Second
	// daemonWaitLimit is the time that a request of the daemon container
	// waits for a change.
	daemonWaitLimit = 30 * time.Second
	// readAgainAfter is the shortest time between two reads of settings that
	// cannot be used.
	readAgainAfter = 30 * time.Second
	// tokenStart starts each personal access token of Multica.
	tokenStart = "mul_"
)

// Config are the settings that are valid now.
type Config struct {
	BaseURL     string // the backend, with no "/" at the end
	AppURL      string // the web address, for links ("": no links)
	DaemonToken string // "" is possible for file settings
	BrokerToken string // "" is possible for file settings
	Source      string // "page" or "file"
}

// forDaemon gives the part that the Multica daemon uses. A change of it
// starts the daemon again, which ends the tasks of the daemon.
func (c Config) forDaemon() Config {
	c.BrokerToken = ""
	return c
}

// Env are the values of the environment and of the secrets folder. The
// adapter reads them at its start.
type Env struct {
	BaseURL, AppURL, DaemonToken, BrokerToken string
}

func (e Env) config() (Config, bool) {
	if e.BaseURL == "" {
		return Config{}, false
	}
	return Config{BaseURL: strings.TrimRight(e.BaseURL, "/"), AppURL: strings.TrimRight(e.AppURL, "/"),
		DaemonToken: e.DaemonToken, BrokerToken: e.BrokerToken, Source: sourceFile}, true
}

// Settings keeps the Multica settings. A nil *Settings has none.
type Settings struct {
	Store *filestore.Secrets // the tokens of the page
	Box   *seal.Box          // encrypts them (nil: they are plain)
	File  string             // the addresses of the page (JSON)
	Env   Env
	Relay string       // the address of multica-relay for the sandboxes ("": none)
	HTTP  *http.Client // for the check of new settings (nil: the default)
	// SetOff tells the broker that the person took the connection away, or that
	// there is one again (nil: nobody).
	SetOff func(ctx context.Context, off bool) error
	// Stopping closes when the adapter stops: the request of the daemon container
	// that waits for a change gets its answer then (nil: never).
	Stopping <-chan struct{}

	checkLimit, daemonLimit, readAgain time.Duration    // 0: the defaults; for tests
	now                                func() time.Time // nil: time.Now; for tests

	// saving lets one change at a time run. It is held during the check, so
	// it is not mu: Get never waits for the network.
	saving sync.Mutex

	mu     sync.Mutex
	page   *Config   // nil: no settings of the page
	fault  error     // the saved settings of the page cannot be used
	readAt time.Time // the last read of the settings of the page
	// daemonAt is the last change of the settings that the daemon uses (zero:
	// none in this process).
	daemonAt time.Time
	// generation changes with each change of the settings, and changed is
	// closed then (nil: the settings were not read).
	generation int64
	changed    chan struct{}
	report     *DaemonReport
}

// settingsFile is the form of File.
type settingsFile struct {
	Address string `json:"address"`
	AppURL  string `json:"app_url"`
	Tokens  string `json:"tokens"` // tokensSum of the tokens for this address
}

// tokensSum ties the tokens of the store to the address in File: a process
// that stops during a save must not send the new tokens to the old address.
func tokensSum(c Config) string {
	sum := sha256.Sum256([]byte(c.DaemonToken + "\n" + c.BrokerToken))
	return hex.EncodeToString(sum[:])
}

// load reads the settings of the page at the first use. When they cannot be
// used, it reads them again after a time: the fault can be a short one. s.mu
// is held.
func (s *Settings) load() {
	first := s.changed == nil
	wait := s.readAgain
	if wait == 0 {
		wait = readAgainAfter
	}
	if !first && (s.fault == nil || time.Since(s.readAt) < wait) {
		return
	}
	if first {
		s.changed = make(chan struct{})
		// The time makes the number of this process different from that of the
		// last one, so the daemon container gets an answer (and sends its
		// report) at once after a start of the adapter.
		s.generation = time.Now().UnixMilli()
	}
	page, err := s.read()
	s.readAt = time.Now()
	switch {
	case err != nil:
		if s.fault == nil || s.fault.Error() != err.Error() {
			log.Printf("multica: the settings of the page are saved, but they cannot be used: %v", err)
		}
		s.fault = err
	case first:
		s.page = page
		// The tokens with no file are left over from a remove that stopped.
		// This is only for the first read, which is before each save: a save
		// writes the tokens before the file.
		if page == nil && s.File != "" {
			if err := s.deleteTokens(); err != nil {
				log.Printf("multica: the tokens that are left over are not deleted: %v", err)
			}
		}
	default:
		log.Printf("multica: the fault of the settings of the page is over")
		s.put(page)
	}
}

// read gives the saved settings of the page, nil when there are none.
func (s *Settings) read() (*Config, error) {
	b, err := os.ReadFile(s.File)
	if s.File == "" || errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f settingsFile
	if json.Unmarshal(b, &f) != nil || f.Address == "" {
		return nil, fmt.Errorf("the file %s is not correct", s.File)
	}
	c := &Config{BaseURL: f.Address, AppURL: f.AppURL, Source: sourcePage}
	for name, to := range map[string]*string{DaemonSecret: &c.DaemonToken, BrokerSecret: &c.BrokerToken} {
		if *to, err = s.Store.Get(name); err != nil {
			return nil, fmt.Errorf("the token %s: %w", name, err)
		}
		if *to == "" {
			return nil, fmt.Errorf("the token %s is empty", name)
		}
	}
	if f.Tokens != tokensSum(*c) {
		return nil, errors.New("the saved tokens do not belong to the saved address")
	}
	return c, nil
}

// current gives the settings that are valid now. s.mu is held.
func (s *Settings) current() (Config, bool) {
	s.load()
	return s.valid()
}

// valid is current with no read. s.mu is held.
func (s *Settings) valid() (Config, bool) {
	switch {
	case s.fault != nil:
		return Config{}, false
	case s.page != nil:
		return *s.page, true
	}
	return s.Env.config()
}

// Get gives the settings that are valid now. ok is false when there is no
// Multica, or when the saved settings cannot be used. It uses no network. The
// tokens of file settings can be empty.
func (s *Settings) Get() (c Config, ok bool) {
	if s == nil {
		return Config{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current()
}

// View is what the page shows of the settings. It has no token.
type View struct {
	Source      string `json:"source"` // "page", "file" or "" (no Multica)
	Address     string `json:"address"`
	AppURL      string `json:"app_url"`
	DaemonToken bool   `json:"daemon_token"` // there is a token
	BrokerToken bool   `json:"broker_token"`
	// Fault tells why the saved settings of the page cannot be used. The
	// source is "page" then, and the other fields are empty.
	Fault string `json:"fault"`
}

// View gives the settings for the page.
func (s *Settings) View() View {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, _ := s.current()
	if s.fault != nil {
		return View{Source: sourcePage, Fault: s.fault.Error()}
	}
	return View{Source: c.Source, Address: c.BaseURL, AppURL: c.AppURL, DaemonToken: c.DaemonToken != "", BrokerToken: c.BrokerToken != ""}
}

func (s *Settings) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// daemonChanged gives the time of the last change of the settings that the
// daemon uses (zero: none since the start of the adapter). Such a change starts
// the daemon again, which ends its runs.
func (s *Settings) daemonChanged() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.daemonAt
}

// put makes page the settings of the page (nil: none), ends a fault, and
// tells the requests that wait for a change. s.mu is held.
func (s *Settings) put(page *Config) {
	old, _ := s.valid()
	s.page, s.fault = page, nil
	now, _ := s.valid()
	if now.forDaemon() != old.forDaemon() {
		s.report, s.daemonAt = nil, s.clock() // the report is about the old settings
	}
	s.generation++
	close(s.changed)
	s.changed = make(chan struct{})
}

// Input is the form of the page. An empty token keeps the token that
// was saved on the page, if the address is the same server.
type Input struct {
	Address     string `json:"address"`
	AppURL      string `json:"app_url"`
	DaemonToken string `json:"daemon_token"`
	BrokerToken string `json:"broker_token"`
	Force       bool   `json:"force"`
}

// Check is the result of a good check.
type Check struct {
	// DaemonUserSame: the two tokens belong to the same user.
	DaemonUserSame bool `json:"daemon_user_same"`
	// Workspaces is the number of workspaces that both users see.
	Workspaces int `json:"workspaces"`
}

// fieldError is a fault in one field of a form.
type fieldError struct{ Field, Text string }

func (e *fieldError) Error() string { return e.Text }

// Save checks the settings of the page with Multica, saves them and uses them
// at once. It saves nothing when a check fails. runs is the number of the active
// runs of Multica tasks.
func (s *Settings) Save(ctx context.Context, in Input, runs int) (Check, error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	next, err := s.next(in)
	if err != nil {
		return Check{}, err
	}
	res, err := s.check(ctx, next)
	if err != nil {
		return Check{}, err
	}
	if err := s.mayChangeRuns(next, in.Force, runs); err != nil {
		return Check{}, err
	}
	// Before the save: with a connection that is "off", the broker would delete the
	// sandboxes of open issues.
	if err := s.setOff(ctx, false); err != nil {
		return Check{}, err
	}
	if err := s.commit(next); err != nil {
		return Check{}, err
	}
	log.Printf("multica: the owner saved the settings (address %s)", next.BaseURL)
	return res, nil
}

func (s *Settings) setOff(ctx context.Context, off bool) error {
	if s.SetOff == nil {
		return nil
	}
	return s.SetOff(ctx, off)
}

func (s *Settings) currentGeneration() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return s.generation
}

// next makes the settings from the form.
func (s *Settings) next(in Input) (c Config, err error) {
	c.Source = sourcePage
	if c.BaseURL, err = CheckAddress(in.Address); err != nil {
		return c, &fieldError{"address", err.Error()}
	}
	if sameServer(c.BaseURL, s.Relay) {
		return c, &fieldError{"address", ownAddress}
	}
	if strings.TrimSpace(in.AppURL) != "" {
		// A browser opens this address, so it can be localhost.
		if c.AppURL, _, err = cleanAddress(in.AppURL); err != nil {
			return c, &fieldError{"app_url", err.Error()}
		}
	}
	saved, _ := s.Get()
	if saved.Source != sourcePage {
		saved = Config{}
	}
	// A saved token goes only to the server that it was saved for: the page
	// never shows it, so it must not go to an address with an error in it.
	if saved.BaseURL != "" && !sameOrigin(c.BaseURL, saved.BaseURL) {
		for _, f := range []struct{ field, typed string }{{"daemon_token", in.DaemonToken}, {"broker_token", in.BrokerToken}} {
			if strings.TrimSpace(f.typed) == "" {
				return c, &fieldError{f.field, otherServer}
			}
		}
	}
	if c.DaemonToken, err = nextToken(in.DaemonToken, saved.DaemonToken); err != nil {
		return c, &fieldError{"daemon_token", err.Error()}
	}
	if c.BrokerToken, err = nextToken(in.BrokerToken, saved.BrokerToken); err != nil {
		return c, &fieldError{"broker_token", err.Error()}
	}
	return c, nil
}

func nextToken(typed, saved string) (string, error) {
	if strings.TrimSpace(typed) == "" {
		if saved == "" {
			return "", errors.New("Give a token. There is no saved token.")
		}
		return saved, nil
	}
	token, err := safetext.Token(typed)
	if err != nil {
		return "", err
	}
	if len(token) == len(tokenStart) || !strings.HasPrefix(token, tokenStart) {
		return "", errors.New("This is not a personal access token. It starts with mul_.")
	}
	return token, nil
}

// mayChangeRuns refuses a change to next that ends active runs, if the person
// did not agree. A next with no address means: no Multica.
func (s *Settings) mayChangeRuns(next Config, force bool, runs int) error {
	s.mu.Lock()
	old, on := s.current()
	fault := s.fault
	s.mu.Unlock()
	// In a fault, the daemon can still run with the settings of before.
	same := fault == nil && (!on || next.forDaemon() == old.forDaemon())
	if force || same || runs <= 0 {
		return nil
	}
	if runs == 1 {
		return busyError("1 run of a Multica task is active. This change ends it.")
	}
	return busyError(fmt.Sprintf("%d runs of Multica tasks are active. This change ends them.", runs))
}

// commit saves c as the settings of the page. The file is the last part: a
// new process uses the tokens only with the file that belongs to them. s.saving
// is held.
func (s *Settings) commit(c Config) error {
	b, err := json.MarshalIndent(settingsFile{Address: c.BaseURL, AppURL: c.AppURL, Tokens: tokensSum(c)}, "", "  ")
	if err != nil {
		return err
	}
	back := s.savedTokens()
	if err = s.Store.Set(DaemonSecret, c.DaemonToken); err == nil {
		err = s.Store.Set(BrokerSecret, c.BrokerToken)
	}
	if err == nil {
		err = filestore.Write(s.File, b)
	}
	if err != nil {
		return errors.Join(err, back())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	s.put(&c)
	return nil
}

// savedTokens gives a function that puts the two tokens that are in the store
// now back into it. It cannot do this for a token that is not readable now.
func (s *Settings) savedTokens() (back func() error) {
	var steps []func() error
	for _, name := range []string{DaemonSecret, BrokerSecret} {
		v, err := s.Store.Get(name)
		switch {
		case err == nil:
			steps = append(steps, func() error { return s.Store.Set(name, v) })
		case errors.Is(err, os.ErrNotExist):
			steps = append(steps, func() error { return s.Store.Delete(name) })
		}
	}
	return func() error {
		var errs []error
		for _, step := range steps {
			errs = append(errs, step())
		}
		return errors.Join(errs...)
	}
}

func (s *Settings) deleteTokens() error {
	return errors.Join(s.Store.Delete(DaemonSecret), s.Store.Delete(BrokerSecret))
}

// Remove deletes the settings of the page. The values of the environment and
// of the secrets folder are then valid again. It is not an error when there
// are no settings of the page.
func (s *Settings) Remove(ctx context.Context, force bool, runs int) error {
	s.saving.Lock()
	defer s.saving.Unlock()
	saved := s.View().Source == sourcePage // also in a fault
	if saved {
		next, _ := s.Env.config()
		if err := s.mayChangeRuns(next, force, runs); err != nil {
			return err
		}
	}
	if err := os.Remove(s.File); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.mu.Lock()
	s.load()
	s.put(nil)
	s.mu.Unlock()
	if saved {
		log.Printf("multica: the owner removed the settings of the page")
	}
	if err := s.deleteTokens(); err != nil {
		return err
	}
	if c, _ := s.Get(); c.BrokerToken != "" {
		return nil
	}
	return s.setOff(ctx, true)
}

// check asks Multica at c.BaseURL if it answers and if it accepts the two
// tokens. The first request has no token, so a different server gets none. No
// error text has a token in it.
func (s *Settings) check(ctx context.Context, c Config) (Check, error) {
	noAnswer := func(cause string) error {
		return &fieldError{"address", "Multica does not answer at this address: " + cause + "."}
	}
	status, cause := s.ask(ctx, c.BaseURL, "/api/me", "", nil)
	if cause == "" && status != http.StatusUnauthorized {
		cause = notMultica(status)
	}
	if cause != "" {
		return Check{}, noAnswer(cause)
	}
	// who gives the user of the token and the workspaces that the user sees.
	who := func(field, token string) (string, map[string]bool, error) {
		var user struct {
			ID string `json:"id"`
		}
		var list []Workspace
		for _, q := range []struct {
			path string
			out  any
		}{{"/api/me", &user}, {"/api/workspaces", &list}} {
			status, cause := s.ask(ctx, c.BaseURL, q.path, token, q.out)
			switch {
			case cause != "":
				return "", nil, noAnswer(cause)
			case status == http.StatusUnauthorized, status == http.StatusForbidden:
				return "", nil, &fieldError{field, "Multica refused this token."}
			case status != http.StatusOK:
				return "", nil, noAnswer(notMultica(status))
			}
		}
		if user.ID == "" {
			return "", nil, noAnswer(notMultica(http.StatusOK))
		}
		ids := map[string]bool{}
		for _, w := range list {
			ids[w.ID] = true
		}
		return user.ID, ids, nil
	}
	daemon, daemonSees, err := who("daemon_token", c.DaemonToken)
	if err != nil {
		return Check{}, err
	}
	broker, brokerSees, err := who("broker_token", c.BrokerToken)
	if err != nil {
		return Check{}, err
	}
	res := Check{DaemonUserSame: daemon == broker}
	for id := range daemonSees {
		if brokerSees[id] {
			res.Workspaces++
		}
	}
	return res, nil
}

func notMultica(status int) string {
	return fmt.Sprintf("this is not the Multica backend (HTTP %d)", status)
}

// ask sends one GET request of the check and decodes a good answer into out.
// cause tells why there is no answer of Multica ("": there is one).
func (s *Settings) ask(ctx context.Context, base, path, token string, out any) (status int, cause string) {
	limit := s.checkLimit
	if limit == 0 {
		limit = checkTime
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	rq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return 0, "the address is not correct"
	}
	if token != "" {
		rq.Header.Set("Authorization", "Bearer "+token)
	}
	hc := http.Client{}
	if s.HTTP != nil {
		hc = *s.HTTP
	}
	// The adapter, the daemon and the sandboxes need the final address: a
	// redirect breaks each request that is not a GET.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(rq)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return 0, "no answer in " + limitText(limit)
		}
		return 0, safetext.Secrets(safetext.Cause(err))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode/100 == 3:
		if u, err := resp.Location(); err == nil && u.Host != "" {
			return resp.StatusCode, "it sends the request to " + u.Scheme + "://" + u.Host
		}
		return resp.StatusCode, notMultica(resp.StatusCode)
	case resp.StatusCode/100 == 5, resp.StatusCode == http.StatusTooManyRequests:
		return resp.StatusCode, fmt.Sprintf("HTTP %d", resp.StatusCode)
	case resp.StatusCode == http.StatusOK && out != nil:
		b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if errors.Is(err, context.DeadlineExceeded) {
			return resp.StatusCode, "no answer in " + limitText(limit)
		}
		if err != nil || json.Unmarshal(b, out) != nil {
			return resp.StatusCode, notMultica(resp.StatusCode)
		}
	}
	return resp.StatusCode, ""
}

func limitText(d time.Duration) string {
	if d%time.Second == 0 {
		return strconv.Itoa(int(d/time.Second)) + " seconds"
	}
	return d.String()
}

const ownAddress = "This is the address of Groundcrew. Give the address of the computer that runs Multica."

const otherServer = "This is a different server. Type the two tokens again."

// sameOrigin tells if two clean addresses have the same scheme, host and port.
func sameOrigin(a, b string) bool {
	scheme := func(text string) string { s, _, _ := strings.Cut(text, "://"); return s }
	return scheme(a) == scheme(b) && sameServer(a, b)
}

// sameServer tells if two addresses have the same host and port.
func sameServer(a, b string) bool {
	hostPort := func(text string) string {
		u, err := url.Parse(text)
		if err != nil || u.Host == "" {
			return ""
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		return net.JoinHostPort(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), port)
	}
	return hostPort(a) != "" && hostPort(a) == hostPort(b)
}

// CheckAddress gives the clean form of the address of the Multica backend
// that a person typed: scheme and host, with no "/" at the end. It refuses an
// address that only the computer of the person can use, and the names of
// Groundcrew itself: the requests would go round in a loop.
func CheckAddress(text string) (string, error) {
	addr, host, err := cleanAddress(text)
	if err != nil {
		return "", err
	}
	ip, err := netip.ParseAddr(host)
	local := err == nil && (ip.Unmap().IsLoopback() || ip.Unmap().IsUnspecified())
	name := strings.TrimSuffix(host, ".")
	if name == "broker" || name == "multica-adapter" || name == "multica-relay" {
		return "", errors.New(ownAddress)
	}
	if local || name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return "", errors.New("Groundcrew runs in a container. localhost is the container itself. Give the address of the computer that runs Multica.")
	}
	return addr, nil
}

var addressHostRe = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_.-]*[a-z0-9_])?\.?$`)

// cleanAddress gives the clean form of an address, and its host. No error text
// has a part of the address in it: a person can type a password there.
func cleanAddress(text string) (addr, host string, err error) {
	const example = " Example: http://multica.example.com:8080"
	text = strings.TrimSpace(text)
	if text == "" {
		return "", "", errors.New("Give the address." + example)
	}
	if !strings.Contains(text, "://") {
		text = "http://" + text
	}
	bad := errors.New("This is not an address. Give a host name or an IP address, with a port if necessary." + example)
	u, err := url.Parse(text)
	if err != nil || utf8.RuneCountInString(text) > 300 {
		return "", "", bad
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", "", errors.New("The address must start with http:// or https://.")
	}
	if u.User != nil {
		return "", "", errors.New("The address must have no user name and no password.")
	}
	if u.Path != "" && u.Path != "/" || strings.ContainsAny(text, "?#") {
		return "", "", errors.New("The address must have no path and no query." + example)
	}
	host = strings.ToLower(u.Hostname())
	if strings.HasPrefix(u.Host, "[") {
		if ip, err := netip.ParseAddr(host); err != nil || ip.Zone() != "" {
			return "", "", bad
		}
	} else if !addressHostRe.MatchString(host) {
		return "", "", bad
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "", "", bad
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return "", "", bad
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), host, nil
}
