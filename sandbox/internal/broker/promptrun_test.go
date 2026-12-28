package broker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/fakeexecd"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

// newPromptGate is a gate with a real work folder.
func newPromptGate(t *testing.T) (f *gateFix, folder string) {
	f = newGate(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	f.m.cfg.WorkRoot, f.m.cfg.EvalSymlinks = root, filepath.EvalSymlinks
	return f, filepath.Join(root, "ws")
}

func TestPromptOfAnAdapter(t *testing.T) {
	f, folder := newPromptGate(t)
	writeCodexSecret(t, f.m)
	work := filepath.Join(folder, "p-acme", acmeBot.ID())
	run := func(change func(*wire.RunRequest)) Run {
		t.Helper()
		r := wire.RunRequest{Key: acmeBot, Prompt: "It's -broken"}
		change(&r)
		b, _ := json.Marshal(r)
		code, answer := f.do("POST", "/v1/runs", acmeToken, string(b))
		if code != 201 {
			t.Fatalf("HTTP %d %s", code, answer)
		}
		var res struct {
			ID string `json:"run_id"`
		}
		must(t, json.Unmarshal([]byte(answer), &res))
		return f.m.runs[res.ID].run
	}
	has := func(r Run, parts ...string) {
		t.Helper()
		for _, p := range parts {
			if !strings.Contains(r.Command, p) {
				t.Errorf("no %q in %s", p, r.Command)
			}
		}
	}
	r := run(func(r *wire.RunRequest) { r.Model = "sonnet" })
	has(r, "cd '"+work+"' && ", `exec claude '-p' '--dangerously-skip-permissions' '--model' 'sonnet' '--' 'It'\''s -broken'`)
	if env := f.fs.uploads[len(f.fs.uploads)-1].data; !strings.Contains(env, "CLAUDE_CONFIG_DIR='"+work+"/.claude-home'") {
		t.Errorf("env %s", env)
	}
	if got := f.fs.creates[0].Volumes; !slices.ContainsFunc(got, func(m Volume) bool { return m.SubPath == "ws/p-acme/"+acmeBot.ID() && m.MountPath == work }) {
		t.Errorf("mounts %+v", got)
	}
	if st, err := os.Stat(work); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("%v %v", st, err)
	}

	// The next run of the key continues the session. A different key has its own folder.
	session := filepath.Join(work, ".claude-home", "projects", "x")
	must(t, os.MkdirAll(session, 0o700))
	must(t, os.WriteFile(filepath.Join(session, "1.jsonl"), nil, 0o600))
	r = run(func(r *wire.RunRequest) { r.Repo = &wire.Repo{Name: "octo/app", Ref: "main"} })
	has(r, "cd '"+work+"/app' && ", "https://github.com/octo/app.git", " '--continue' ")
	second := acmeBot
	second.TaskID = "2"
	if r = run(func(r *wire.RunRequest) { r.Key = second }); strings.Contains(r.Command, "--continue") {
		t.Errorf("a new task continues a session: %s", r.Command)
	}
	r = run(func(r *wire.RunRequest) { r.Program = "codex" })
	has(r, "exec codex 'exec' '--dangerously-bypass-approvals-and-sandbox'")
	if _, err := os.Stat(filepath.Join(work, ".codex-home", "config.toml")); err != nil {
		t.Error(err)
	}

	before := len(f.m.runs)
	for text, change := range map[string]func(*wire.RunRequest){
		"cannot have argv":  func(r *wire.RunRequest) { r.Argv = []string{"-p"} },
		"cannot have argv,": func(r *wire.RunRequest) { r.Cwd = work },
		"argv, env":         func(r *wire.RunRequest) { r.Env = map[string]string{"A": "b"} },
		"cwd or paths":      func(r *wire.RunRequest) { r.Paths = []string{work} },
		"claude or codex":   func(r *wire.RunRequest) { r.Program = "grok" },
		"is empty":          func(r *wire.RunRequest) { r.Prompt = " \n" },
		"the prompt is":     func(r *wire.RunRequest) { r.Prompt, r.Model = "", "sonnet" },
		"20000 characters":  func(r *wire.RunRequest) { r.Prompt = strings.Repeat("ü", promptMax+1) },
		"owner/name":        func(r *wire.RunRequest) { r.Repo = &wire.Repo{Name: "octo/../x"} },
		"no kind":           func(r *wire.RunRequest) { r.Key.Kind = key.KindJob },
	} {
		r := wire.RunRequest{Key: acmeBot, Prompt: "x"}
		change(&r)
		b, _ := json.Marshal(r)
		if code, answer := f.do("POST", "/v1/runs", acmeToken, string(b)); code != 400 || !strings.Contains(answer, text) {
			t.Errorf("%s: HTTP %d %s", text, code, answer)
		}
	}
	b, _ := json.Marshal(wire.RunRequest{Key: multicaBot, Prompt: "x"})
	if code, answer := f.do("POST", "/v1/runs", masterToken, string(b)); code != 400 || !strings.Contains(answer, "needs argv") {
		t.Errorf("a prompt of Multica: HTTP %d %s", code, answer)
	}
	if len(f.m.runs) != before {
		t.Error("a refused request made a run")
	}
}

// The program of an earlier run leaves links that go out of its folder.
func TestAPromptFollowsNoLink(t *testing.T) {
	f, folder := newPromptGate(t)
	work, target := filepath.Join(folder, "p-acme", acmeBot.ID()), filepath.Join(folder, "p-other", otherBot.ID())
	must(t, os.MkdirAll(work, 0o700))
	must(t, os.MkdirAll(target, 0o700))
	must(t, os.Symlink(target, filepath.Join(work, ".codex-home")))
	must(t, os.Symlink(target, filepath.Join(work, "app")))
	for _, r := range []wire.RunRequest{{Program: "codex"}, {Repo: &wire.Repo{Name: "octo/app"}}} {
		r.Key, r.Prompt = acmeBot, "x"
		if _, err := f.m.StartRun(t.Context(), r); err == nil {
			t.Errorf("%+v: the run starts", r)
		}
	}
	if files, _ := os.ReadDir(target); len(files) != 0 || len(f.fs.creates) != 0 {
		t.Errorf("the other task has %v", files)
	}
}

func TestTheWorkFolderOfAPromptGoesAway(t *testing.T) {
	f, folder := newPromptGate(t)
	other := key.Key{Platform: "other", Scope: "s", Agent: "bot", Kind: key.KindTask, TaskID: "1"}
	for _, d := range []string{"a/b", "local/1", "p-acme/notes"} { // not a folder of a key of an adapter
		must(t, os.MkdirAll(filepath.Join(folder, d), 0o700))
	}
	task := func(k key.Key) string {
		r, err := f.m.StartRun(t.Context(), wire.RunRequest{Key: k, Prompt: "x"})
		must(t, err)
		f.m.EndRun(r.ID)
		dir := filepath.Join(folder, "p-"+k.Platform, k.ID())
		must(t, os.MkdirAll(filepath.Join(dir, "mod"), 0o500)) // as "go mod download"
		return dir
	}
	open, closed, again := acmeBot, acmeBot, acmeBot
	closed.TaskID, again.TaskID = "closed", "again"
	dirs := map[string]string{"open": task(open), "closed": task(closed), "again": task(again), "other": task(other)}
	there := func() string {
		var out []string
		for name, d := range dirs {
			if _, err := os.Stat(d); err == nil {
				out = append(out, name)
			}
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	now := time.Now()
	drop := func(k key.Key) { // the clean-up deleted the sandbox
		ks := f.m.keyState(k.ID())
		ks.primary = nil
	}
	drop(closed)
	drop(again)
	must(t, f.m.sweepWork(now))
	must(t, f.m.sweepWork(now.Add(workKeep-time.Hour)))
	if there() != "again closed open other" {
		t.Errorf("before the time: %s", there())
	}
	task(again) // a person opened it again
	drop(again)
	must(t, f.m.sweepWork(now.Add(workKeep-time.Hour))) // its time starts now
	note := dirs["again"] + workUnused
	must(t, os.Chtimes(note, now, now.Add(workKeep)))
	must(t, f.m.sweepWork(now.Add(workKeep+time.Hour)))
	if there() != "again open other" {
		t.Errorf("after the time: %s", there())
	}
	if notes, _ := filepath.Glob(filepath.Join(folder, "p-*", "*"+workUnused)); !slices.Equal(notes, []string{note}) {
		t.Errorf("notes %v", notes)
	}
	for _, d := range []string{"a/b", "local/1", "p-acme/notes"} {
		if _, err := os.Stat(filepath.Join(folder, d)); err != nil {
			t.Error(err)
		}
	}
}

// The full way of an adapter with its client.
func TestAnAdapterRunsAPrompt(t *testing.T) {
	f, _ := newPromptGate(t)
	ex := fakeexecd.New(t, func(p *fakeexecd.Proc) int {
		fmt.Fprint(p.Stdout, "Fixed.\n")
		return 3
	})
	f.fs.endpoint = Endpoint{Addr: ex.Addr()}
	c := &adapter.Client{URL: f.srv.URL, Platform: "acme", Token: func() (string, error) { return acmeToken, nil }}
	rc, err := c.Runs()
	must(t, err)
	body, _ := json.Marshal(wire.RunRequest{Key: acmeBot, Prompt: "Fix it", ExternalRunID: "7"})
	var out bytes.Buffer
	res, err := rc.Run(strings.NewReader(""), &out, os.Stderr, "/v1/runs", body, nil)
	if err != nil || res.ExitCode != 3 || out.String() != "Fixed.\n" {
		t.Errorf("%+v %v %q", res, err, out.String())
	}

	now := time.Now()
	f.server.Limits = &LimitService{File: filepath.Join(t.TempDir(), "limits.json"), Platforms: f.ps}
	f.server.Limits.Hit(acmeBot, "claude", "weekly limit", now.Add(time.Hour))
	var se *runclient.StatusError
	if _, err = rc.Run(strings.NewReader(""), &out, os.Stderr, "/v1/runs", body, nil); !errors.As(err, &se) || se.Limit() == nil || se.Limit().Until.Before(now) {
		t.Errorf("at the limit: %v", err)
	}
}

// The adapter has a fault while its run is active. Its program goes on, but not
// after the person took the platform away, and not without an end.
func TestARunWaitsForItsAdapter(t *testing.T) {
	for _, c := range []struct {
		name string
		k    key.Key
		most time.Duration
		off  bool
		ends bool
	}{
		{"a fault", acmeBot, time.Hour, false, false},
		{"too long", acmeBot, 100 * time.Millisecond, false, true},
		{"no platform any more", acmeBot, time.Hour, true, true},
		{"a client of Multica", multicaBot, time.Hour, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, folder := newPromptGate(t)
			ex := fakeexecd.New(t, untilSignal)
			f.fs.endpoint = Endpoint{Addr: ex.Addr()}
			f.server.Lease, f.server.AdapterLease = 50*time.Millisecond, c.most
			token, r := acmeToken, wire.RunRequest{Key: c.k, Prompt: "Fix it"}
			if c.k == multicaBot {
				dir := filepath.Join(folder, "a/b")
				must(t, os.MkdirAll(dir, 0o755))
				token, r = masterToken, wire.RunRequest{Key: c.k, Program: "claude", Argv: []string{"-p", "x"}, Cwd: dir, Paths: []string{dir}}
			}
			b, _ := json.Marshal(r)
			_, answer := f.do("POST", "/v1/runs", token, string(b))
			var run struct {
				ID string `json:"run_id"`
			}
			must(t, json.Unmarshal([]byte(answer), &run))
			d := ws.Dialer{Subprotocols: []string{wire.Subprotocol2}}
			conn, _, err := d.Dial("ws"+strings.TrimPrefix(f.srv.URL, "http")+"/v1/runs/"+run.ID+"/stream", http.Header{"X-GC-Token": {token}})
			must(t, err)
			eventually(t, "start", func() bool { return ex.Session(t).Starts() == 1 })
			conn.Close()
			if c.off {
				must(t, f.a.Of("acme").setOff(true, time.Now()))
			}
			if c.ends {
				eventually(t, "the end", func() bool { return len(ex.Session(t).Signals()) > 0 })
				return
			}
			time.Sleep(300 * time.Millisecond)
			if s := ex.Session(t).Signals(); len(s) != 0 {
				t.Fatalf("signals %v", s)
			}
		})
	}
}
