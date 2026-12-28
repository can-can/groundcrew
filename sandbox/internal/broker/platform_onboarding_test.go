package broker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

func TestOnboardingGenericPlatformPartAndCards(t *testing.T) {
	var mu sync.Mutex
	cards := []adapter.Card{
		{
			ID: "tokens", Title: "Address and secret", Who: "person", State: "todo",
			Say:    "Give the Acme token.",
			Lines:  []adapter.Line{{Text: "Make a token in Acme.", Kind: "sub"}},
			Fields: []adapter.Field{{ID: "tok", Label: "Token", Secret: true}},
		},
		{
			ID: "runtime", Title: "Runtime online", Who: "groundcrew", State: "running",
			Say:   "Wait for Acme.",
			Lines: []adapter.Line{{Text: "Acme worker starts."}},
		},
	}
	var failPage bool
	acme := &fakePager{
		fakePlatform: newFakePlatform("acme", allPlatformCaps(key.KindTask)),
		pageFn: func(context.Context, adapter.PageParams) (adapter.Page, error) {
			mu.Lock()
			defer mu.Unlock()
			if failPage {
				return adapter.Page{}, errors.New("connection refused")
			}
			out := make([]adapter.Card, len(cards))
			copy(out, cards)
			return adapter.Page{Cards: out}, nil
		},
	}
	f := newOnboardingFix(t, checkGood)
	f.a.Platforms = NewPlatforms(acme)
	f.a.platformPages().refreshNow("acme", acme)
	f.coreDone()

	// The adapter is installed, so there is no question. Each card is a step
	// <platform>_<card> with its Say and Detail.
	v := f.view()
	wantParts(t, v, "acme/acme done, acme/acme_tokens todo, acme/acme_runtime running, macos/macos ask")
	wantNext(t, v, "acme_tokens")
	if s := stepOf(t, v, "acme"); s.Detail != "The adapter of Acme is installed." || s.Say != "" {
		t.Errorf("the part: %+v", s)
	}
	if s := stepOf(t, v, "acme_tokens"); s.Who != "person" || s.Say != "Give the Acme token." || s.Detail != "" {
		t.Errorf("tokens step: %+v", s)
	}
	if s := stepOf(t, v, "acme_runtime"); s.Who != "groundcrew" || s.Say != "Wait for Acme." || s.Detail != "Acme worker starts." {
		t.Errorf("runtime step: %+v", s)
	}
	var partDone errPartDone
	if err := f.s.SetPart("acme", "no"); !errors.As(err, &partDone) || err.Error() != "The adapter of Acme is installed." {
		t.Errorf("no for an installed adapter: %v", err)
	}

	// The address line of a card with fields that is done is not in its Detail.
	mu.Lock()
	cards[0].State = "done"
	cards[0].Lines = []adapter.Line{{Text: "https://192.0.2.99:8443"}}
	mu.Unlock()
	f.a.platformPages().refreshNow("acme", acme)
	if s := stepOf(t, f.view(), "acme_tokens"); s.State != "done" || s.Detail != "" {
		t.Errorf("done card with fields leaked detail: %+v", s)
	}

	// When the platform is away, one failed step <platform> replaces its cards.
	mu.Lock()
	failPage = true
	mu.Unlock()
	f.a.platformPages().refreshNow("acme", acme)
	v = f.view()
	wantParts(t, v, "acme/acme failed, macos/macos ask")
	s := stepOf(t, v, "acme")
	if s.Who != "groundcrew" || !strings.Contains(s.Detail, "The adapter of Acme does not answer since ") || !strings.Contains(s.Detail, "The tasks continue.") || !strings.Contains(s.Say, "docker compose logs") {
		t.Errorf("away step: %+v", s)
	}
}

// The adapter of a platform is only a folder at first. The command of its one step
// makes the token, and then the part has the cards of the adapter. No broker starts
// again for this.
func TestOnboardingOfAnAdapterThatIsNotInstalled(t *testing.T) {
	f := newOnboardingFix(t, checkGood)
	manifests := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(manifests, "acme"), 0o755))
	must(t, os.WriteFile(filepath.Join(manifests, "acme", "manifest.json"),
		[]byte(`{"protocol":"gc-adapter.v1","platform":"acme","title":"The Acme","kinds":{"task":["task_state"]}}`), 0o644))
	gate := &Adapters{ManifestDir: manifests, SecretsDir: f.secrets, Dir: t.TempDir(), Removed: f.s.ForgetPart}
	multica := &fakePager{fakePlatform: newFakePlatform("multica", nil)}
	f.a.Platforms = NewPlatforms(append(gate.Load(), multica)...)
	f.a.platformPages().refreshNow("multica", multica)
	wantParts(t, f.view(), "multica/multica done") // the questions come after the core part
	f.coreDone()
	wantParts(t, f.view(), "multica/multica done, acme/acme ask, macos/macos ask")
	if n := len(f.a.Platforms.All()); n != 1 {
		t.Errorf("%d platforms on the page, want only the installed one", n)
	}

	must(t, f.s.SetPart("acme", "yes"))
	v := f.view()
	wantParts(t, v, "multica/multica done, acme/acme done, acme/acme_add todo, macos/macos ask")
	wantNext(t, v, "acme_add")
	want := StepView{ID: "acme_add", Part: "acme", Who: "terminal", State: "todo", Where: "the Docker host",
		Do: "sh scripts/onboard.sh platform add acme", Detail: "This starts the adapter of The Acme. Then the next steps come here."}
	if s := stepOf(t, v, "acme_add"); s != want {
		t.Errorf("the step %+v\nwant %+v", s, want)
	}
	must(t, f.s.SetPart("acme", "no"))
	wantParts(t, f.view(), "multica/multica done, acme/acme skipped, macos/macos ask")
	must(t, f.s.SetPart("acme", "yes"))

	// "platform add" makes the token. The adapter does not answer in this test.
	token := filepath.Join(f.secrets, "adapter_acme_token")
	must(t, os.WriteFile(token, []byte(acmeToken+"\n"), 0o600))
	pl, _ := f.a.Platforms.get("acme")
	f.a.platformPages().refreshNow("acme", pl.(Pager))
	v = f.view()
	wantParts(t, v, "acme/acme failed, multica/multica done, macos/macos ask")
	var done errPartDone
	if err := f.s.SetPart("acme", "no"); !errors.As(err, &done) || err.Error() != "The adapter of The Acme is installed." {
		t.Errorf("no for an installed adapter: %v", err)
	}

	// "platform remove": the question comes again, not the command.
	w := httptest.NewRecorder()
	gate.putOff(w, httptest.NewRequest("PUT", "/", strings.NewReader(`{"off":true}`)), pl.(*remotePlatform))
	must(t, os.Remove(token))
	if w.Code != 204 {
		t.Errorf("off: HTTP %d", w.Code)
	}
	wantParts(t, f.view(), "multica/multica done, acme/acme ask, macos/macos ask")
}

func TestOnboardingGenericFirstTask(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var mu sync.Mutex
	var pageSince time.Time
	acme := &fakePager{
		fakePlatform: newFakePlatform("acme", allPlatformCaps(key.KindTask)),
		pageFn: func(context.Context, adapter.PageParams) (adapter.Page, error) {
			mu.Lock()
			s := pageSince
			mu.Unlock()
			return adapter.Page{
				Since: s,
				Cards: []adapter.Card{{ID: "conn", Title: "Connect", Who: "person", State: "done"}},
			}, nil
		},
	}
	f := newOnboardingFix(t, checkGood)
	f.s.Now = func() time.Time { return now }
	f.a.Platforms = NewPlatforms(acme)
	f.a.platformPages().refreshNow("acme", acme)

	// No record yet.
	if got := f.s.FirstTask("acme"); got != (adapter.FirstTask{}) {
		t.Fatalf("initial first_task = %+v, want empty", got)
	}

	// Non-task_state kind is ignored.
	f.s.RunEnded(key.Key{Platform: "acme", Scope: "s1", Agent: "a1", Kind: key.KindChat, TaskID: "c1"}, "claude", 0)
	if got := f.s.FirstTask("acme"); got != (adapter.FirstTask{}) {
		t.Fatalf("chat kind should be ignored: %+v", got)
	}

	// StartFailed records not_started.
	f.s.StartFailed(acmeKey("t1"))
	if got := f.s.FirstTask("acme"); got != (adapter.FirstTask{State: "not_started"}) {
		t.Fatalf("after StartFailed = %+v", got)
	}

	// RunEnded with non-zero exit records failed + exit code.
	now = now.Add(time.Minute)
	f.s.RunEnded(acmeKey("t1"), "claude", 2)
	if got := f.s.FirstTask("acme"); got != (adapter.FirstTask{State: "failed", Exit: 2}) {
		t.Fatalf("after exit 2 = %+v", got)
	}

	acmeDir := filepath.Join("/work/ws/p-acme", acmeKey("t2").ID(), "workdir")
	// Active run reports running while not yet passed.
	run, err := f.svc.StartRun(context.Background(), wire.RunRequest{Key: acmeKey("t2"), Program: "claude", Cwd: acmeDir, Paths: []string{acmeDir}})
	must(t, err)
	if got := f.s.FirstTask("acme"); got != (adapter.FirstTask{State: "running"}) {
		t.Fatalf("while active = %+v", got)
	}

	// RunEnded with exit 0 records passed, and later failures do not undo it.
	now = now.Add(time.Minute)
	f.s.RunEnded(acmeKey("t2"), "claude", 0)
	f.svc.EndRun(run.ID)
	if got := f.s.FirstTask("acme"); got != (adapter.FirstTask{State: "passed"}) {
		t.Fatalf("after exit 0 = %+v", got)
	}
	f.s.RunEnded(acmeKey("t3"), "claude", 1)
	f.s.StartFailed(acmeKey("t4"))
	if got := f.s.FirstTask("acme"); got != (adapter.FirstTask{State: "passed"}) {
		t.Fatalf("passed must stick: %+v", got)
	}

	// Advancing Page.Since invalidates old results and ignores active runs started before Since.
	oldDir := filepath.Join("/work/ws/p-acme", acmeKey("t5").ID(), "workdir")
	oldRun, err := f.svc.StartRun(context.Background(), wire.RunRequest{Key: acmeKey("t5"), Program: "claude", Cwd: oldDir, Paths: []string{oldDir}})
	must(t, err)
	now = now.Add(5 * time.Minute)
	mu.Lock()
	pageSince = now
	mu.Unlock()
	f.a.platformPages().refreshNow("acme", acme)
	if got := f.s.FirstTask("acme"); got != (adapter.FirstTask{}) {
		t.Fatalf("after Page.Since advanced = %+v, want empty", got)
	}
	// Ending the old run (started before Page.Since) must be ignored.
	f.s.RunEnded(acmeKey("t5"), "claude", 143)
	f.svc.EndRun(oldRun.ID)
	if got := f.s.FirstTask("acme"); got != (adapter.FirstTask{}) {
		t.Fatalf("old run end should be ignored: %+v", got)
	}

	// No record + existing sandbox (with zero Since) counts as passed (generic issueFound).
	f2 := newOnboardingFix(t, checkGood)
	f2.a.Platforms = NewPlatforms(acme)
	old1Dir := filepath.Join("/work/ws/p-acme", acmeKey("old1").ID(), "workdir")
	r2, err := f2.svc.StartRun(context.Background(), wire.RunRequest{Key: acmeKey("old1"), Program: "claude", Cwd: old1Dir, Paths: []string{old1Dir}})
	must(t, err)
	f2.svc.EndRun(r2.ID)
	if got := f2.s.FirstTask("acme"); got != (adapter.FirstTask{State: "passed"}) {
		t.Fatalf("existing sandbox with no record = %+v, want passed", got)
	}
}

func TestOnboardingStateMigrationAndWayBack(t *testing.T) {
	// Old onboarding.json with the legacy "multica" field is readable.
	f := newOnboardingFix(t, checkGood)
	f.a.Platforms = NewPlatforms(newFakePlatform(key.PlatformMultica, allPlatformCaps(key.KindIssue)))
	must(t, os.MkdirAll(filepath.Dir(f.s.File), 0o700))
	oldJSON := `{
  "github_skipped": true,
  "parts": {"multica": "yes"},
  "multica": {"address": "http://m.example", "daemon_id": "d1", "online": true, "issue": "passed"}
}`
	must(t, os.WriteFile(f.s.File, []byte(oldJSON), 0o600))

	if got := f.s.FirstTask(key.PlatformMultica); got != (adapter.FirstTask{State: "passed"}) {
		t.Fatalf("migrated first_task = %+v, want passed", got)
	}

	// The state of the old broker stays in the file as it is: the adapter reads it
	// when it is installed, and a return to the old broker needs it.
	must(t, f.s.SkipGitHub(true))
	saved, err := os.ReadFile(f.s.File)
	must(t, err)
	var got struct {
		Multica    map[string]any            `json:"multica"`
		FirstTasks map[string]firstTaskState `json:"first_tasks"`
		Parts      map[string]string         `json:"parts"`
	}
	must(t, json.Unmarshal(saved, &got))
	if m := got.Multica; m["address"] != "http://m.example" || m["daemon_id"] != "d1" || m["online"] != true || m["issue"] != "passed" || len(m) != 4 {
		t.Errorf("the old state changed: %v", m)
	}
	if got.FirstTasks[key.PlatformMultica].State != "passed" || got.Parts["multica"] != "yes" {
		t.Errorf("saved %s", saved)
	}

	// The result of the old broker counts only one time: later results have priority.
	for name, c := range map[string]struct {
		old  string
		want adapter.FirstTask
	}{
		"it found a sandbox": {`{"multica":{"issue":"found"}}`, adapter.FirstTask{State: "passed"}},
		"failed":             {`{"multica":{"issue":"failed","exit":7}}`, adapter.FirstTask{State: "failed", Exit: 7}},
		"not started":        {`{"multica":{"issue":"not_started"}}`, adapter.FirstTask{State: "not_started"}},
		"nothing":            {`{"multica":{"address":"x"}}`, adapter.FirstTask{}},
		"no object":          {`{"multica":[1]}`, adapter.FirstTask{}},
		"a later result":     {`{"multica":{"issue":"failed","exit":7},"first_tasks":{"multica":{"state":"passed"}}}`, adapter.FirstTask{State: "passed"}},
	} {
		f := newOnboardingFix(t, checkGood)
		f.a.Platforms = NewPlatforms(newFakePlatform(key.PlatformMultica, allPlatformCaps(key.KindIssue)))
		must(t, os.MkdirAll(filepath.Dir(f.s.File), 0o700))
		must(t, os.WriteFile(f.s.File, []byte(c.old), 0o600))
		if got := f.s.FirstTask(key.PlatformMultica); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}
