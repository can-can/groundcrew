package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	adapterToken = "ADAPTER-TOKEN-1"
	tokenOne     = "mul_1111111111111111111111111111111111111111"
	tokenTwo     = "mul_2222222222222222222222222222222222222222"
)

// fakeMultica stands in for the program multica. It records its arguments,
// its environment and the signals in $FAKE, and it prints the token that it
// reads from its configuration, as a careless program would.
const fakeMultica = `#!/bin/sh
echo "$*" >> "$FAKE/args"
env > "$FAKE/env"
echo "config: $(cat "$HOME/.multica/config.json")"
trap 'echo term >> "$FAKE/events"; exit 0' TERM
# A program of a task, which ignores nothing but records a SIGTERM.
if [ -f "$FAKE/spawn" ]; then
  sh -c 'trap "echo childterm >> \"$FAKE/events\"" TERM; while :; do sleep 0.02; done' &
  echo $! > "$FAKE/child"
fi
[ ! -f "$FAKE/ignore_term" ] || trap '' TERM
echo started >> "$FAKE/events"
if [ -f "$FAKE/fail" ]; then
  echo "Authorization: Bearer $(sed -n 's/.*"token": *"\([^"]*\)".*/\1/p' "$HOME/.multica/config.json") was refused"
  echo
  exit 1
fi
while [ ! -f "$FAKE/die" ]; do sleep 0.02; done
rm "$FAKE/die"
echo "the daemon dies"
exit 1
`

type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

type fixture struct {
	t    *testing.T
	s    *supervisor
	out  *buffer
	fake string

	mu      sync.Mutex
	set     settings
	health  string
	tasks   int // of the daemon
	outbox  int // the results that it did not report yet
	looks   int // the health checks
	down    bool
	reports []report
	stop    context.CancelFunc
	done    chan struct{}
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, out: &buffer{}, fake: t.TempDir(), health: "starting", done: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/multica/daemon", func(w http.ResponseWriter, r *http.Request) {
		if !f.allowed(w, r) {
			return
		}
		have, err := strconv.Atoi(r.URL.Query().Get("generation"))
		if err != nil {
			http.Error(w, "bad generation", http.StatusBadRequest)
			return
		}
		for i := 0; ; i++ {
			f.mu.Lock()
			set := f.set
			f.mu.Unlock()
			if set.Generation != have || i == 10 {
				_ = json.NewEncoder(w).Encode(set)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	mux.HandleFunc("POST /v1/multica/daemon", func(w http.ResponseWriter, r *http.Request) {
		if !f.allowed(w, r) {
			return
		}
		var rep report
		if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
			t.Errorf("report: %v", err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		// The adapter gets each report again after each answer.
		if len(f.reports) == 0 || f.reports[len(f.reports)-1] != rep {
			f.reports = append(f.reports, rep)
		}
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.looks++
		_ = json.NewEncoder(w).Encode(map[string]any{"status": f.health, "daemon_id": "daemon-1", "active_task_count": f.tasks, "pending_terminal_report_count": f.outbox})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	program := filepath.Join(dir, "multica")
	tokenFile := filepath.Join(dir, "adapter_token")
	write(t, program, fakeMultica, 0o755)
	write(t, tokenFile, adapterToken+"\n", 0o600)
	f.s = &supervisor{
		adapterURL: srv.URL, tokenFile: tokenFile, healthURL: srv.URL + "/health",
		home: t.TempDir(), program: program, idFile: filepath.Join(dir, "daemon_id"),
		env: []string{"PATH=" + os.Getenv("PATH"), "FAKE=" + f.fake, "MULTICA_SERVER_URL=http://stale:1", "MULTICA_APP_URL=http://stale:2"},
		out: f.out, client: srv.Client(),
		retry: 20 * time.Millisecond, restart: 100 * time.Millisecond, grace: 2 * time.Second,
		tick: 10 * time.Millisecond, watch: 20 * time.Millisecond,
	}
	f.s.env = append(f.s.env, "HOME="+f.s.home)
	return f
}

func (f *fixture) checks() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.looks
}

// again gives a fixture for the next process, with the same home and settings.
func (f *fixture) again() *fixture {
	g := newFixture(f.t)
	g.s.env = append(g.s.env, "HOME="+f.s.home)
	g.s.home, g.s.memDir, g.set, g.health = f.s.home, f.s.memDir, f.set, f.health
	return g
}

func (f *fixture) allowed(w http.ResponseWriter, r *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("X-GC-Token") != adapterToken || f.down {
		http.Error(w, "no", http.StatusServiceUnavailable)
		return false
	}
	return true
}

func (f *fixture) start() {
	ctx, cancel := context.WithCancel(context.Background())
	f.stop = cancel
	go func() {
		defer close(f.done)
		f.s.run(ctx)
	}()
	f.t.Cleanup(f.end)
}

func (f *fixture) end() {
	f.stop()
	select {
	case <-f.done:
	case <-time.After(10 * time.Second):
		f.t.Error("the supervisor does not end")
	}
}

func (f *fixture) change(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fixture) on(generation int, token string) {
	f.change(func() {
		f.set = settings{Generation: generation, On: true, Source: "page", URL: "http://multica.test:8080", AppURL: "http://multica.test:3000", Token: token}
	})
}

func (f *fixture) states() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.reports {
		out = append(out, r.State)
	}
	return out
}

func (f *fixture) last() report {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reports) == 0 {
		return report{}
	}
	return f.reports[len(f.reports)-1]
}

func (f *fixture) wait(what string, ok func() bool) {
	f.t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			f.t.Fatalf("no %s; reports %v, output:\n%s", what, f.states(), f.out)
		}
	}
}

func (f *fixture) waitState(state string) {
	f.t.Helper()
	f.wait("state "+state, func() bool { return f.last().State == state })
}

// lines gives the lines of a record of the fake program.
func (f *fixture) lines(name string) []string {
	b, _ := os.ReadFile(filepath.Join(f.fake, name))
	return strings.Fields(strings.ReplaceAll(string(b), " ", "_"))
}

func (f *fixture) waitEvents(want string) {
	f.t.Helper()
	f.wait("events "+want, func() bool { return strings.Join(f.lines("events"), ",") == want })
}

func (f *fixture) config() map[string]any {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.s.home, ".multica", "config.json"))
	if err != nil {
		f.t.Fatal(err)
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		f.t.Fatal(err)
	}
	return m
}

// noSecrets checks all texts that leave the supervisor.
func (f *fixture) noSecrets() {
	f.t.Helper()
	f.mu.Lock()
	reports, _ := json.Marshal(f.reports)
	f.mu.Unlock()
	args, _ := os.ReadFile(filepath.Join(f.fake, "args"))
	env, _ := os.ReadFile(filepath.Join(f.fake, "env"))
	for name, text := range map[string]string{"output": f.out.String(), "reports": string(reports), "arguments": string(args), "environment": string(env)} {
		for _, secret := range []string{tokenOne, tokenTwo, adapterToken} {
			if strings.Contains(text, secret) {
				f.t.Errorf("the %s of the daemon has a token:\n%s", name, text)
			}
		}
	}
}

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func TestWaitsForSettings(t *testing.T) {
	f := newFixture(t)
	f.start()
	f.waitState("waiting")
	time.Sleep(200 * time.Millisecond)
	if got := f.lines("args"); len(got) != 0 {
		t.Fatalf("a multica process: %v", got)
	}
	if _, err := os.Stat(filepath.Join(f.s.home, ".multica")); !os.IsNotExist(err) {
		t.Fatalf("a configuration: %v", err)
	}
}

func TestStartsTheDaemon(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.s.home, ".multica", "config.json"), `{"workspace_id":"w1","max_concurrent_tasks":7,"token":"old"}`, 0o644)
	f.on(1, tokenOne)
	f.start()
	f.waitState("starting")
	f.waitEvents("started")
	f.change(func() { f.health = "running" })
	f.waitState("running")
	if got := f.last(); got.DaemonID != "daemon-1" || got.Error != "" {
		t.Fatalf("report %+v", got)
	}
	if got := strings.Join(f.lines("args"), " "); got != "daemon_start_--foreground" {
		t.Fatalf("args %q", got)
	}
	c := f.config()
	if c["server_url"] != "http://multica.test:8080" || c["app_url"] != "http://multica.test:3000" || c["token"] != tokenOne ||
		c["workspace_id"] != "w1" || c["max_concurrent_tasks"] != 7.0 {
		t.Fatalf("config %v", c)
	}
	st, err := os.Stat(filepath.Join(f.s.home, ".multica", "config.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", st.Mode(), err)
	}
	if left, _ := filepath.Glob(filepath.Join(f.s.home, ".multica", "*.tmp*")); left != nil {
		t.Fatalf("temporary files %v", left)
	}
	env, _ := os.ReadFile(filepath.Join(f.fake, "env"))
	for _, want := range []string{"MULTICA_SERVER_URL=http://multica.test:8080\n", "MULTICA_APP_URL=http://multica.test:3000\n"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("environment has no %q", want)
		}
	}
	if strings.Contains(string(env), "stale") {
		t.Error("environment has an address of the compose file")
	}
	f.wait("output of the daemon", func() bool { return strings.Contains(f.out.String(), "config: ") })
	f.noSecrets()
}

// A new adapter process counts from a different number. A good daemon and its
// tasks stay.
func TestNewGenerationWithTheSameSettingsKeepsTheDaemon(t *testing.T) {
	f := newFixture(t)
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	f.change(func() { f.health = "running" })
	f.waitState("running")
	f.on(900, tokenOne)
	// A new process of the adapter has no report: it gets one.
	f.change(func() { f.reports = nil })
	f.waitState("running")
	time.Sleep(200 * time.Millisecond)
	if got := strings.Join(f.lines("events"), ","); got != "started" {
		t.Fatalf("events %s", got)
	}
	f.on(901, tokenTwo)
	f.waitEvents("started,term,started")
}

func TestNewGenerationStartsTheDaemonAgain(t *testing.T) {
	f := newFixture(t)
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	// The same answer again changes nothing.
	time.Sleep(300 * time.Millisecond)
	f.waitEvents("started")
	f.on(2, tokenTwo)
	f.waitEvents("started,term,started")
	f.wait("new token", func() bool { return f.config()["token"] == tokenTwo })
	f.noSecrets()
}

func TestOffStopsTheDaemon(t *testing.T) {
	f := newFixture(t)
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	f.change(func() { f.set = settings{Generation: 2} })
	f.waitEvents("started,term")
	f.waitState("waiting")
}

func TestDaemonEndsWithAnError(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.fake, "fail"), "", 0o600)
	f.on(1, tokenOne)
	f.start()
	f.waitState("failed")
	if got := f.last().Error; got != "Authorization: Bearer [REDACTED] was refused" {
		t.Fatalf("error %q", got)
	}
	f.waitEvents("started,started")
	f.noSecrets()
}

func TestSIGTERMGoesToTheDaemon(t *testing.T) {
	f := newFixture(t)
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	f.end()
	f.waitEvents("started,term")
}

func TestKillsADaemonThatIgnoresSIGTERM(t *testing.T) {
	f := newFixture(t)
	f.s.grace = 100 * time.Millisecond
	write(t, filepath.Join(f.fake, "ignore_term"), "", 0o600)
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	f.end()
}

func TestNoTokenFromTheAdapterKeepsTheSavedOne(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.s.home, ".multica", "config.json"), `{"token":"`+tokenOne+`"}`, 0o600)
	f.on(1, "")
	f.start()
	f.waitEvents("started")
	if got := f.config()["token"]; got != tokenOne {
		t.Fatalf("token %v", got)
	}
	f.noSecrets()
}

func TestNoTokenAtAll(t *testing.T) {
	f := newFixture(t)
	f.on(1, "")
	f.start()
	f.waitState("failed")
	if got := f.last().Error; got != "There is no token for the daemon." {
		t.Fatalf("error %q", got)
	}
	if got := f.lines("args"); len(got) != 0 {
		t.Fatalf("a multica process: %v", got)
	}
}

func TestDaemonIDFile(t *testing.T) {
	const id = "0190a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	for text, want := range map[string]string{id + "\n": id + "\n", "": "kept\n", "not an ID": "kept\n"} {
		f := newFixture(t)
		have := filepath.Join(f.s.home, ".multica", "daemon.id")
		write(t, have, "kept\n", 0o600)
		write(t, f.s.idFile, text, 0o600)
		f.on(1, tokenOne)
		f.start()
		f.waitEvents("started")
		if got, _ := os.ReadFile(have); string(got) != want {
			t.Errorf("file %q: daemon.id %q, want %q", text, got, want)
		}
		f.end()
	}
}

func TestAdapterGoesAwayAndComesBack(t *testing.T) {
	f := newFixture(t)
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	f.change(func() { f.down = true })
	time.Sleep(200 * time.Millisecond)
	f.waitEvents("started")
	// A new adapter process has no report, and a different generation for the
	// same settings. The daemon and its runs stay.
	f.change(func() { f.down, f.reports, f.set.Generation = false, nil, 1798012800000 })
	f.waitState("starting")
	time.Sleep(200 * time.Millisecond)
	f.waitEvents("started")
	f.noSecrets()
}

func TestLineWriter(t *testing.T) {
	var out bytes.Buffer
	l := &lineWriter{out: &out, secrets: []string{"a-secret"}}
	for _, p := range []string{"one a-sec", "ret\ntwo mat_abc123 ", "mdt_def456 moa_789abc mul_0a1b\n\n", strings.Repeat("é", 400)} {
		if _, err := io.WriteString(l, p); err != nil {
			t.Fatal(err)
		}
	}
	l.flush()
	want := "one [REDACTED]\ntwo [REDACTED] [REDACTED] [REDACTED] [REDACTED]\n\n" + strings.Repeat("é", 400) + "\n"
	if out.String() != want {
		t.Fatalf("output %q", out.String())
	}
	if last := l.lastLine(); last != strings.Repeat("é", 300) {
		t.Fatalf("last line %q", last)
	}
}

// saved writes the configuration of an earlier start. With mark, the token in
// it came from a setting of the page.
func (f *fixture) saved(config, mark string) {
	f.t.Helper()
	write(f.t, filepath.Join(f.s.home, ".multica", "config.json"), config, 0o600)
	if mark != "" {
		write(f.t, filepath.Join(f.s.home, ".multica", ".groundcrew-page-token"), hashOf(mark), 0o600)
	}
}

// mark gives the content of the mark file, or "".
func (f *fixture) mark() string {
	b, _ := os.ReadFile(filepath.Join(f.s.home, ".multica", ".groundcrew-page-token"))
	return strings.TrimSpace(string(b))
}

func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func TestWhichTokenTheDaemonGets(t *testing.T) {
	const app = "http://saved.test:3000"
	has := func(token string) string { return `{"token":"` + token + `","app_url":"` + app + `"}` }
	on := func(source, token, appURL string) settings {
		return settings{Generation: 1, On: true, Source: source, URL: "http://multica.test:8080", AppURL: appURL, Token: token}
	}
	off := settings{Generation: 1}
	for name, c := range map[string]struct {
		config, mark    string // before
		set             settings
		token, wantMark string // after; no token: the key is not there
		state, appURL   string
	}{
		"page replaces the token of the person": {has(tokenOne), "", on("page", tokenTwo, "http://a.test"), tokenTwo, hashOf(tokenTwo), "starting", "http://a.test"},
		"page with no web address":              {has(tokenOne), "", on("page", tokenTwo, ""), tokenTwo, hashOf(tokenTwo), "starting", ""},
		"file keeps the token of the person":    {has(tokenOne), "", on("file", tokenTwo, ""), tokenOne, "", "starting", app},
		"an old mark is of another token":       {has(tokenOne), tokenTwo, on("file", tokenTwo, "http://a.test"), tokenOne, "", "starting", "http://a.test"},
		"file with no saved token":              {`{"app_url":"` + app + `"}`, "", on("file", tokenTwo, ""), tokenTwo, "", "starting", app},
		"file replaces a token of the page":     {has(tokenOne), tokenOne, on("file", tokenTwo, ""), tokenTwo, "", "starting", app},
		"file with no token removes the page":   {has(tokenOne), tokenOne, on("file", "", ""), "", "", "failed", app},
		"off removes a token of the page":       {has(tokenOne), tokenOne, off, "", "", "waiting", app},
		"off keeps the token of the person":     {has(tokenOne), "", off, tokenOne, "", "waiting", app},
		"off removes an old mark only":          {has(tokenOne), tokenTwo, off, tokenOne, "", "waiting", app},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.saved(c.config, c.mark)
			f.set = c.set
			f.start()
			f.waitState(c.state)
			f.end()
			config := f.config()
			if token, _ := config["token"].(string); token != c.token {
				t.Errorf("token %q, want %q", token, c.token)
			}
			if _, there := config["token"]; there != (c.token != "") {
				t.Errorf("the key token: %v", there)
			}
			if got := f.mark(); got != c.wantMark {
				t.Errorf("mark %q, want %q", got, c.wantMark)
			}
			if config["app_url"] != c.appURL {
				t.Errorf("app_url %v, want %q", config["app_url"], c.appURL)
			}
			if c.state == "failed" && f.last().Error != "There is no token for the daemon." {
				t.Errorf("error %q", f.last().Error)
			}
			f.noSecrets()
		})
	}
}

// The mark stays with the token through a removal of the settings.
func TestSettingsOfThePageRemovedAndFileSettingsBack(t *testing.T) {
	f := newFixture(t)
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	if st, err := os.Stat(filepath.Join(f.s.home, ".multica", ".groundcrew-page-token")); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("mark %v", err)
	}
	f.change(func() { f.set = settings{Generation: 2} })
	f.waitState("waiting")
	if _, there := f.config()["token"]; there || f.mark() != "" {
		t.Fatalf("the token of the page stays: %v %q", f.config(), f.mark())
	}
}

// alive is true when the process of the record name runs.
func (f *fixture) alive(name string) bool {
	b, err := os.ReadFile(filepath.Join(f.fake, name))
	if err != nil {
		f.t.Fatal(err)
	}
	stat, err := os.ReadFile("/proc/" + strings.TrimSpace(string(b)) + "/stat")
	// An ended process that no parent took yet has the state Z.
	return err == nil && !strings.Contains(string(stat), ") Z ")
}

func TestSIGKILLGoesToTheGroupOfTheDaemon(t *testing.T) {
	f := newFixture(t)
	f.s.grace = 200 * time.Millisecond
	write(t, filepath.Join(f.fake, "spawn"), "", 0o600)
	write(t, filepath.Join(f.fake, "ignore_term"), "", 0o600)
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	f.wait("child", func() bool { _, err := os.Stat(filepath.Join(f.fake, "child")); return err == nil })
	began := time.Now()
	f.end()
	f.wait("end of the child", func() bool { return !f.alive("child") })
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("the stop took %s: a process of the daemon held its output", took)
	}
}

func TestSIGTERMGoesOnlyToTheDaemon(t *testing.T) {
	f := newFixture(t)
	write(t, filepath.Join(f.fake, "spawn"), "", 0o600)
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	f.wait("child", func() bool { _, err := os.Stat(filepath.Join(f.fake, "child")); return err == nil })
	pid, _ := os.ReadFile(filepath.Join(f.fake, "child"))
	t.Cleanup(func() {
		if n, err := strconv.Atoi(strings.TrimSpace(string(pid))); err == nil {
			_ = syscall.Kill(n, syscall.SIGKILL)
		}
	})
	f.s.client.CloseIdleConnections()
	f.stop()
	f.waitEvents("started,term")
	time.Sleep(200 * time.Millisecond)
	f.waitEvents("started,term")
}

func TestHealthPortStopsToAnswer(t *testing.T) {
	f := newFixture(t)
	f.health = "running"
	f.on(1, tokenOne)
	f.start()
	f.waitState("running")
	f.change(func() { f.health = "gone" })
	f.waitState("failed")
	if got := f.last().Error; got != "The daemon does not answer on its health port." {
		t.Fatalf("error %q", got)
	}
	// The process stays.
	time.Sleep(300 * time.Millisecond)
	f.waitEvents("started")
	f.change(func() { f.health = "running" })
	f.waitState("running")
	f.waitEvents("started")
}

func TestOneFailedHealthCheckChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.s.watch = 200 * time.Millisecond
	f.health = "running"
	f.on(1, tokenOne)
	f.start()
	f.waitState("running")
	f.change(func() { f.health = "gone" })
	time.Sleep(300 * time.Millisecond) // one or two checks
	f.change(func() { f.health = "running" })
	time.Sleep(500 * time.Millisecond)
	if got := strings.Join(f.states(), ","); got != "starting,running" {
		t.Fatalf("states %s", got)
	}
}

func TestProgramThatDoesNotStart(t *testing.T) {
	f := newFixture(t)
	program := f.s.program
	f.s.program = program + "-gone"
	f.on(1, tokenOne)
	f.start()
	f.waitState("failed")
	if got := f.last().Error; !strings.HasPrefix(got, "start the daemon: ") {
		t.Fatalf("error %q", got)
	}
	write(t, f.s.program, fakeMultica, 0o755)
	f.waitEvents("started")
	f.waitState("starting")
}

func TestDaemonEndsDuringAChangeOfTheSettings(t *testing.T) {
	f := newFixture(t)
	f.s.restart = time.Hour
	f.on(1, tokenOne)
	f.start()
	f.waitEvents("started")
	// The daemon ends by itself as the new settings arrive. Each order of the
	// two events gives one daemon with the new token.
	f.change(func() {
		write(t, filepath.Join(f.fake, "die"), "", 0o600)
		f.set.Generation, f.set.Token = 2, tokenTwo
	})
	f.wait("a daemon with the new token", func() bool {
		events := f.lines("events")
		return len(events) > 1 && events[len(events)-1] == "started" && f.config()["token"] == tokenTwo
	})
	// And while it waits for the next start after a failure. Only new settings
	// start a daemon before the hour ends.
	_ = os.Remove(filepath.Join(f.fake, "die"))
	write(t, filepath.Join(f.fake, "fail"), "", 0o600)
	f.on(3, tokenOne)
	// The daemon of generation 2 can have failed too (it can find "die").
	f.wait("a failure with the settings of generation 3", func() bool {
		return f.config()["token"] == tokenOne && f.last().State == "failed"
	})
	if err := os.Remove(filepath.Join(f.fake, "fail")); err != nil {
		t.Fatal(err)
	}
	f.on(4, tokenTwo)
	f.waitState("starting")
	f.noSecrets()
}
