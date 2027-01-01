// Command multica-supervisor runs the Multica daemon of the container
// multica-agent. It waits until multica-adapter has Multica settings, writes them
// into the configuration of the daemon and starts the daemon. It
// starts the daemon again when the settings change or when the daemon ends.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// settings is the answer of GET /v1/multica/daemon. The adapter changes
// Generation with each change of the settings.
type settings struct {
	Generation int `json:"generation"`
	// Source tells where the settings come from: "page" or "file".
	Source string `json:"source"`
	On     bool   `json:"on"`
	URL    string `json:"url"`
	AppURL string `json:"app_url"`
	// Token can be empty for file settings. See configure for the token that
	// the daemon gets.
	Token string `json:"token"`
	// Memory tells that the token must not be on the disk (memory.go), and SealKey
	// encrypts a token of the person there.
	Memory  bool   `json:"memory"`
	SealKey string `json:"seal_key"`
}

// same tells if the daemon can stay for old. A new adapter process has a
// different generation for the same settings.
func (set settings) same(old settings) bool {
	set.Generation, set.Memory, set.SealKey = old.Generation, old.Memory, old.SealKey
	return set == old
}

// report is the body of POST /v1/multica/daemon.
type report struct {
	State    string `json:"state"`
	DaemonID string `json:"daemon_id"`
	Error    string `json:"error"`
}

const (
	stateWaiting  = "waiting"
	stateStarting = "starting"
	stateRunning  = "running"
	stateFailed   = "failed"

	// The adapter answers a GET after at most 30 seconds.
	pollTimeout = 45 * time.Second
	callTimeout = 10 * time.Second

	sourcePage = "page"
	sourceFile = "file"

	// pageMark is the file with the SHA-256 of the token that came from a
	// setting of the page. Each other saved token is a token of the person.
	pageMark = ".groundcrew-page-token"

	// maxMisses health checks with no answer, one after the other, make a
	// daemon failed.
	maxMisses = 3
	noAnswer  = "The daemon does not answer on its health port."

	// maxText is the most characters of one text of a report.
	maxText = 300
	// maxLine is the most bytes of output that wait for the end of a line.
	maxLine = 64 << 10
)

type supervisor struct {
	adapterURL, tokenFile, healthURL string
	// home has the folder .multica of the daemon.
	home, program, idFile string
	// memDir is the folder in memory for the files of the daemon, and saved is the sum
	// of what the disk has of them (memory.go).
	memDir, saved string
	env           []string
	// binDir gets the shim (see updateShim); imageShim is the one of the image.
	binDir, imageShim string
	// out gets the output of the daemon.
	out    io.Writer
	client *http.Client
	// retry is the wait after a failed call to the adapter, restart the wait
	// after the daemon ends, grace the time of the daemon to end after
	// SIGTERM, tick the time between two health checks of a daemon that
	// starts, and watch the time between two checks after that.
	retry, restart, grace, tick, watch time.Duration
}

// daemon is one process of the Multica daemon.
type daemon struct {
	cmd   *exec.Cmd
	lines *lineWriter
	done  chan struct{} // closed when the process ended
	err   error         // the result of the process, set before done closes
}

// run works until ctx ends. Then it stops the daemon.
func (s *supervisor) run(ctx context.Context) {
	answers := make(chan settings)
	go s.poll(ctx, answers)
	var (
		applied *settings
		d       *daemon
		again   <-chan time.Time // the next start after a failure
		check   <-chan time.Time // the next health check of d
		misses  int
		quiet   int // the checks one after the other in which the daemon has no task
		state   = report{State: stateWaiting}
	)
	start := func() {
		var err error
		if d, err = s.start(*applied); err != nil {
			log.Print(err)
			state, again = report{State: stateFailed, Error: cut(err.Error())}, time.After(s.restart)
			return
		}
		state, check, misses, quiet = report{State: stateStarting}, time.After(s.tick), 0, 0
	}
	for {
		var ended <-chan struct{}
		if d != nil {
			ended = d.done
		}
		select {
		case <-ctx.Done():
			s.stop(d)
			if applied != nil {
				s.keep(*applied)
			}
			return
		case set := <-answers:
			if applied != nil && set.same(*applied) {
				// The report goes again: a new adapter process has none. A daemon with a
				// task keeps its files until it has none (see the check below).
				applied = &set
				break
			}
			s.stop(d)
			if applied != nil {
				s.keep(*applied)
			}
			applied = &set
			d, again, check = nil, nil, nil
			if set.On {
				start()
			} else {
				if err := s.forget(set); err != nil {
					log.Printf("remove the token of the page: %v", err)
				}
				state = report{State: stateWaiting}
				log.Print("no Multica settings; the daemon waits")
			}
		case <-ended:
			last := d.lines.lastLine()
			if last == "" {
				last = cut(fmt.Sprintf("The daemon ended: %v", d.err))
			}
			log.Printf("the daemon ended (%v); new start in %s", d.err, s.restart)
			d, check = nil, nil
			state, again = report{State: stateFailed, Error: last}, time.After(s.restart)
		case <-again:
			again = nil
			start()
		case <-check:
			id, idle, ok := s.healthy(ctx)
			if ok {
				s.keep(*applied)
			}
			if quiet++; !ok || !idle || !applied.Memory || s.inMemory() {
				quiet = 0
			}
			// Two times in a row: a task can have a short time between two steps.
			if quiet == 2 {
				log.Print("the daemon has no task: it starts again, with its token only in memory")
				s.stop(d)
				d = nil
				start()
				break
			}
			next := s.watch
			if !ok && state.State == stateStarting {
				next = s.tick
			}
			check = time.After(next)
			switch {
			case ok:
				state, misses = report{State: stateRunning, DaemonID: cut(id)}, 0
			case state.State != stateRunning:
				continue
			default:
				if misses++; misses < maxMisses {
					continue
				}
				// The process stays: it can answer again.
				log.Print(noAnswer)
				state = report{State: stateFailed, DaemonID: state.DaemonID, Error: noAnswer}
			}
		}
		if err := s.call(ctx, callTimeout, http.MethodPost, "", state, nil); err != nil && ctx.Err() == nil {
			log.Printf("report to the adapter: %v", err)
		}
	}
}

// poll sends each answer of the adapter about the settings to answers.
func (s *supervisor) poll(ctx context.Context, answers chan<- settings) {
	// -1 is no generation of the adapter, so the first answer comes at once.
	generation, problem := -1, ""
	for ctx.Err() == nil {
		var set settings
		err := s.call(ctx, pollTimeout, http.MethodGet, "?generation="+strconv.Itoa(generation), nil, &set)
		if err != nil {
			if err.Error() != problem && ctx.Err() == nil {
				problem = err.Error()
				log.Printf("settings from the adapter: %v", err)
			}
			select {
			case <-ctx.Done():
			case <-time.After(s.retry):
			}
			continue
		}
		generation, problem = set.Generation, ""
		s.updateShim(ctx) // before the daemon starts: it looks at the shims then
		select {
		case <-ctx.Done():
		case answers <- set:
		}
	}
}

// call sends one request to the daemon endpoint of the adapter.
func (s *supervisor) call(ctx context.Context, timeout time.Duration, method, query string, in, out any) error {
	token, err := os.ReadFile(s.tokenFile)
	if err != nil {
		return fmt.Errorf("read the token of the adapter: %w", err)
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.adapterURL+"/v1/multica/daemon"+query, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-GC-Token", strings.TrimSpace(string(token)))
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return fmt.Errorf("the adapter answers %s", res.Status)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out)
}

// healthy asks the health port of the daemon. It gives the daemon ID when the
// daemon runs. idle tells that it has no task and no result to report.
func (s *supervisor) healthy(ctx context.Context) (id string, idle, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.healthURL, nil)
	if err != nil {
		return "", false, false
	}
	res, err := s.client.Do(req)
	if err != nil {
		return "", false, false
	}
	defer res.Body.Close()
	var h struct {
		Status   string `json:"status"`
		DaemonID string `json:"daemon_id"`
		Tasks    *int   `json:"active_task_count"`
		Reports  int    `json:"pending_terminal_report_count"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&h) != nil || h.Status != "running" {
		return "", false, false
	}
	return h.DaemonID, h.Tasks != nil && *h.Tasks == 0 && h.Reports == 0, true
}

// dir is the folder of the files of the daemon.
func (s *supervisor) dir() string { return filepath.Join(s.home, ".multica") }

// start writes the files of the daemon and starts it.
func (s *supervisor) start(set settings) (*daemon, error) {
	dir := s.dir()
	if err := s.prepare(set); err != nil {
		return nil, err
	}
	s.setDaemonID(filepath.Join(dir, daemonIDName))
	token, err := configure(dir, set)
	if err != nil {
		return nil, err
	}
	s.keep(set)
	lines := &lineWriter{out: s.out, secrets: []string{token}}
	cmd := exec.Command(s.program, "daemon", "start", "--foreground")
	// The addresses of the environment have priority over the configuration.
	cmd.Env = slices.DeleteFunc(slices.Clone(s.env), func(kv string) bool {
		return strings.HasPrefix(kv, "MULTICA_SERVER_URL=") || strings.HasPrefix(kv, "MULTICA_APP_URL=")
	})
	cmd.Env = append(cmd.Env, "MULTICA_SERVER_URL="+set.URL)
	if set.AppURL != "" {
		cmd.Env = append(cmd.Env, "MULTICA_APP_URL="+set.AppURL)
	}
	// Its own process group, so that a kill reaches the programs of its tasks.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stdout, cmd.Stderr = lines, lines
	// A process that the daemon leaves can keep the output open.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start the daemon: %w", err)
	}
	log.Printf("the daemon starts, Multica at %s", set.URL)
	d := &daemon{cmd: cmd, lines: lines, done: make(chan struct{})}
	go func() {
		d.err = cmd.Wait()
		lines.flush()
		close(d.done)
	}()
	return d, nil
}

// stop sends SIGTERM to the daemon, which ends its tasks itself, and waits
// until it ends. After the grace time it kills the process group.
func (s *supervisor) stop(d *daemon) {
	if d == nil {
		return
	}
	_ = d.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-d.done:
	case <-time.After(s.grace):
		log.Printf("the daemon did not end in %s; kill", s.grace)
		_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGKILL)
		<-d.done
	}
}

var daemonIDRe = regexp.MustCompile(`^[0-9a-fA-F-]{16,64}$`)

// setDaemonID gives the daemon the ID of the optional secret file. The
// runtimes of the agents are bound to this ID. With no file, the daemon keeps
// the ID that it has.
func (s *supervisor) setDaemonID(path string) {
	b, err := os.ReadFile(s.idFile)
	want := strings.TrimSpace(string(b))
	if errors.Is(err, fs.ErrNotExist) || err == nil && want == "" {
		return
	}
	if !daemonIDRe.MatchString(want) {
		log.Print("the daemon ID file has no ID (or cannot be read); no change")
		return
	}
	if have, _ := os.ReadFile(path); strings.TrimSpace(string(have)) == want {
		return
	}
	if err := writeFile(path, []byte(want+"\n")); err != nil {
		log.Printf("write the daemon ID: %v", err)
	}
}

// configure writes the address and the token into the configuration of the
// daemon and keeps the other keys. It gives the token that the daemon uses: a
// token of a page setting replaces the saved one, but a token of a file never
// replaces a token of the person (a sign-in by hand).
func configure(dir string, set settings) (string, error) {
	conf, err := readConfig(dir)
	if err != nil {
		return "", err
	}
	saved, _ := conf["token"].(string)
	mark := filepath.Join(dir, pageMark)
	token := set.Token
	switch {
	case set.Source == sourcePage && token != "":
		// The mark comes first: a stop between the two writes keeps the
		// saved token.
		if err := writeFile(mark, []byte(hash(token)+"\n")); err != nil {
			return "", err
		}
	case saved != "" && !isPageToken(dir, saved):
		token = saved
	}
	conf["server_url"] = set.URL
	if set.AppURL != "" || set.Source != sourceFile {
		conf["app_url"] = set.AppURL
	}
	if token == "" {
		delete(conf, "token")
	} else {
		conf["token"] = token
	}
	if err := writeConfig(dir, conf); err != nil {
		return "", err
	}
	if set.Source != sourcePage || set.Token == "" {
		if err := os.Remove(mark); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	if token == "" {
		return "", errors.New("There is no token for the daemon.")
	}
	return token, nil
}

// forgetPageToken removes the token of a page setting, when the settings are
// gone. A token of the person stays.
func forgetPageToken(dir string) error {
	mark := filepath.Join(dir, pageMark)
	if _, err := os.Stat(mark); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	conf, err := readConfig(dir)
	if err != nil {
		return err
	}
	if saved, _ := conf["token"].(string); isPageToken(dir, saved) {
		delete(conf, "token")
		if err := writeConfig(dir, conf); err != nil {
			return err
		}
	}
	return os.Remove(mark)
}

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func isPageToken(dir, token string) bool {
	b, err := os.ReadFile(filepath.Join(dir, pageMark))
	return err == nil && strings.TrimSpace(string(b)) == hash(token)
}

// readConfig gives the configuration of the daemon, empty when there is none.
func readConfig(dir string) (map[string]any, error) {
	conf := map[string]any{}
	path := filepath.Join(dir, configName)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return conf, nil
	}
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&conf) != nil || conf == nil {
		log.Printf("%s is not a JSON object; it is made again", path)
		conf = map[string]any{}
	}
	return conf, nil
}

func writeConfig(dir string, conf map[string]any) error {
	b, err := json.MarshalIndent(conf, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(dir, configName), b)
}

// writeFile replaces path in one step with a file of mode 0600.
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no effect after the rename
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// tokenKinds is wire.MulticaTokenKinds (see TestTokenKinds).
const tokenKinds = `(?:mul|mat|mdt|moa)`

// multicaTokenRe finds the tokens of Multica.
var multicaTokenRe = regexp.MustCompile(`\b` + tokenKinds + `_[A-Za-z0-9]+`)

// lineWriter passes the output of the daemon on, one line at a time, with no
// token, and keeps the last line that has text.
type lineWriter struct {
	out     io.Writer
	secrets []string
	rest    []byte
	last    string
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.rest = append(l.rest, p...)
	for {
		i := bytes.IndexByte(l.rest, '\n')
		if i < 0 {
			break
		}
		l.line(string(l.rest[:i]))
		l.rest = l.rest[i+1:]
	}
	if len(l.rest) > maxLine {
		l.flush()
	}
	return len(p), nil
}

// flush passes on a line that has no end.
func (l *lineWriter) flush() {
	if len(l.rest) > 0 {
		l.line(string(l.rest))
		l.rest = nil
	}
}

func (l *lineWriter) line(s string) {
	for _, secret := range l.secrets {
		s = strings.ReplaceAll(s, secret, "[REDACTED]")
	}
	s = multicaTokenRe.ReplaceAllString(s, "[REDACTED]")
	// A lost line of the log must not stop the daemon.
	_, _ = io.WriteString(l.out, s+"\n")
	if t := strings.TrimSpace(s); t != "" {
		l.last = cut(t)
	}
}

// lastLine is safe to call after the process ended.
func (l *lineWriter) lastLine() string { return l.last }

// cut gives at most maxText characters of s.
func cut(s string) string {
	if r := []rune(s); len(r) > maxText {
		return string(r[:maxText])
	}
	return s
}

func main() {
	log.SetPrefix("multica-supervisor: ")
	// The shims use GC_TOKEN_FILE also, with BROKER_URL: the token of the adapter is
	// good for the runs of Multica.
	adapterURL, tokenFile := os.Getenv("GC_ADAPTER_URL"), os.Getenv("GC_TOKEN_FILE")
	if adapterURL == "" || tokenFile == "" {
		log.Fatal("GC_ADAPTER_URL and GC_TOKEN_FILE are necessary")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	s := &supervisor{
		adapterURL: strings.TrimRight(adapterURL, "/"), tokenFile: tokenFile,
		healthURL: "http://127.0.0.1:19514/health",
		home:      home, program: "multica", idFile: os.Getenv("DAEMON_ID_FILE"), memDir: "/dev/shm/gc-multica",
		env: os.Environ(), out: os.Stdout, client: &http.Client{},
		binDir: filepath.Join(home, ".groundcrew", "bin"), imageShim: "/usr/local/bin/claude-shim",
		retry: 5 * time.Second, restart: 30 * time.Second, grace: 30 * time.Second,
		tick: time.Second, watch: 30 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	s.run(ctx)
}
