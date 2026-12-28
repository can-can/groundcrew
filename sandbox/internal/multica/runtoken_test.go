package multica

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
)

func TestRunTokenStoreAndRoutes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runs")
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	store := &RunTokenStore{
		Dir: dir,
		now: func() time.Time { return now },
	}

	// Put writes 0600, Get returns record, Delete removes it.
	rec := RunRecord{
		Token:       "mat_0123456789abcdef0123456789abcdef",
		WorkspaceID: "ws-1",
		AgentID:     "ag-1",
		Kind:        "issue",
		TaskID:      "iss-1",
	}
	if err := store.Put("run-1", rec); err != nil {
		t.Fatalf("Put: %v", err)
	}
	st, err := os.Stat(filepath.Join(dir, "run-1.json"))
	if err != nil {
		t.Fatalf("stat record: %v", err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("record mode = %o, want 0600", st.Mode().Perm())
	}
	got, ok := store.Get("run-1")
	if !ok || got.Token != rec.Token || got.WorkspaceID != "ws-1" || got.AgentID != "ag-1" || got.TaskID != "iss-1" {
		t.Fatalf("Get = %+v, ok=%t", got, ok)
	}
	if err := store.Put("../escape", rec); err == nil {
		t.Fatal("expected path traversal ID to fail")
	}

	// Expiry after 24 hours.
	now = now.Add(24*time.Hour + time.Minute)
	if _, ok := store.Get("run-1"); ok {
		t.Fatal("expired record should not be returned")
	}
	if _, err := os.Stat(filepath.Join(dir, "run-1.json")); !os.IsNotExist(err) {
		t.Fatalf("expired record was not deleted: %v", err)
	}

	// Sweep removes old files.
	if err := store.Put("run-old", rec); err != nil {
		t.Fatal(err)
	}
	now = now.Add(25 * time.Hour)
	store.Sweep(now)
	if _, err := os.Stat(filepath.Join(dir, "run-old.json")); !os.IsNotExist(err) {
		t.Fatalf("Sweep did not delete old record: %v", err)
	}

	// HTTP routes: switch off / broker feature off keep nothing on disk; both on saves record.
	var brokerFeature, wsEnabled bool
	connected := true
	mux := http.NewServeMux()
	passthrough := func(h http.HandlerFunc) http.HandlerFunc { return h }
	store.Routes(mux, passthrough, func(ws string) bool { return wsEnabled && ws == "ws-1" }, func() (bool, bool) { return brokerFeature && connected, connected })
	srv := httptest.NewServer(mux)
	defer srv.Close()

	putRun := func(id string, body map[string]string) (int, bool) {
		b, _ := json.Marshal(body)
		rq, _ := http.NewRequest(http.MethodPut, srv.URL+"/v1/multica/runs/"+id, bytes.NewReader(b))
		resp, err := http.DefaultClient.Do(rq)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			TaskTool bool `json:"task_tool"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out.TaskTool
	}
	payload := map[string]string{
		"token":        "mat_abcdef0123456789abcdef0123456789",
		"workspace_id": "ws-1",
		"agent_id":     "ag-1",
		"kind":         "issue",
		"task_id":      "iss-1",
	}

	// Switch off, broker feature on -> false, nothing stored.
	brokerFeature, wsEnabled = true, false
	if code, on := putRun("run-off", payload); code != 200 || on {
		t.Fatalf("switch off: code=%d on=%t", code, on)
	}
	if _, ok := store.Get("run-off"); ok {
		t.Fatal("record should not be stored when switch is off")
	}

	// Switch on, broker feature off (Decision N10: old broker) -> false, nothing stored.
	brokerFeature, wsEnabled = false, true
	if code, on := putRun("run-oldbroker", payload); code != 200 || on {
		t.Fatalf("broker feature off: code=%d on=%t", code, on)
	}
	if _, ok := store.Get("run-oldbroker"); ok {
		t.Fatal("record should not be stored when broker lacks task-tool feature")
	}

	// The broker starts again -> 503: the shim tries again. With the switch off there is
	// nothing to wait for.
	brokerFeature, wsEnabled, connected = true, true, false
	if code, on := putRun("run-wait", payload); code != http.StatusServiceUnavailable || on {
		t.Fatalf("broker away: code=%d on=%t", code, on)
	}
	wsEnabled = false
	if code, on := putRun("run-wait", payload); code != 200 || on {
		t.Fatalf("broker away and switch off: code=%d on=%t", code, on)
	}
	connected = true

	// Both on -> true, stored with 0600, DELETE removes it.
	brokerFeature, wsEnabled = true, true
	if code, on := putRun("run-on", payload); code != 200 || !on {
		t.Fatalf("both on: code=%d on=%t", code, on)
	}
	if got, ok := store.Get("run-on"); !ok || got.Token != payload["token"] {
		t.Fatalf("stored record = %+v, ok=%t", got, ok)
	}
	dq, _ := http.NewRequest(http.MethodDelete, srv.URL+"/v1/multica/runs/run-on", nil)
	dresp, err := http.DefaultClient.Do(dq)
	if err != nil {
		t.Fatal(err)
	}
	dresp.Body.Close()
	if dresp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE status = %d, want 204", dresp.StatusCode)
	}
	if _, ok := store.Get("run-on"); ok {
		t.Fatal("record still exists after DELETE")
	}
}

func TestSandboxesCardAndSettingsSwitch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/me":
			if bearer(r) == "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"id":"u-1"}`))
		case "/api/workspaces":
			_, _ = w.Write([]byte(`[{"id":"11111111-2222-3333-4444-555555555555","name":"Alpha"},{"id":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee","name":"Beta"}]`))
		case "/api/runtimes":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := newMulticaPage(t)
	f.srv.Close()
	f.srv = &multicaSrv{Server: srv}
	f.s.HTTP = throughName(t, f.srv)
	f.mp = New(f.s, "", "")
	f.mp.C.HTTP = throughName(t, f.srv)
	// Connect via page settings first.
	res := f.act("save", map[string]string{
		"address": "http://multica.test", "daemon_token": mulDaemon, "broker_token": mulBroker,
	}, "", false)
	if res.Error != "" {
		t.Fatalf("save tokens: %+v", res)
	}
	f.mp.Setup.look(context.Background())

	page, err := f.mp.Page(context.Background(), adapter.PageParams{})
	must(t, err)
	must(t, page.Check())

	var card adapter.Card
	found := false
	for _, c := range page.Cards {
		if c.ID == "sandboxes" {
			card, found = c, true
			break
		}
	}
	if !found {
		t.Fatalf("no sandboxes card in %+v", page.Cards)
	}
	if card.Title != "Agents use gc-task" {
		t.Errorf("card title = %q, want Agents use gc-task", card.Title)
	}
	if !cardHasText(card, "The sandbox of an agent has no Multica program and no Multica token. A change counts for the next run.") {
		t.Errorf("card lines missing expected text: %+v", card.Lines)
	}
	if len(card.Fields) != 2 || !card.Fields[0].Check || !card.Fields[1].Check {
		t.Fatalf("card fields = %+v, want 2 check fields", card.Fields)
	}
	if card.Fields[0].Value != "" || card.Fields[1].Value != "" {
		t.Errorf("switches should be off by default: %+v", card.Fields)
	}
	const alpha, beta = "11111111-2222-3333-4444-555555555555", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	file := filepath.Join(t.TempDir(), "sandboxes.json")
	f.mp.Switch.File = file
	if f.mp.Switch.On(alpha) {
		t.Fatal("the switch must be off by default")
	}
	settings, err := os.ReadFile(f.s.File)
	must(t, err)

	// Enable Alpha without bumping the daemon generation.
	genBefore := f.s.currentGeneration()
	actRes, err := f.mp.Act(context.Background(), adapter.ActParams{
		Card:   "sandboxes",
		Action: "save",
		Rev:    card.Rev,
		Fields: map[string]string{
			card.Fields[0].ID: "true",
			card.Fields[1].ID: "false",
		},
	})
	must(t, err)
	if actRes.Error != "" || actRes.Stale {
		t.Fatalf("sandboxes act: %+v", actRes)
	}
	if f.s.currentGeneration() != genBefore {
		t.Fatalf("daemon generation changed on sandboxes save")
	}
	if !f.mp.Switch.On(alpha) || f.mp.Switch.On(beta) {
		t.Fatalf("unexpected switch states after save")
	}

	// Stale rev is refused.
	staleRes, err := f.mp.Act(context.Background(), adapter.ActParams{
		Card: "sandboxes", Action: "save", Rev: card.Rev,
		Fields: map[string]string{card.Fields[0].ID: "false"},
	})
	must(t, err)
	if !staleRes.Stale {
		t.Fatalf("expected stale response, got %+v", staleRes)
	}

	// A new process reads the file. The settings of Multica are as before: an old version
	// of the adapter must be able to read them.
	next := &TaskToolSwitch{File: file}
	if !next.On(alpha) || next.On(beta) {
		t.Fatal("the switch did not survive a restart")
	}
	if now, err := os.ReadFile(f.s.File); err != nil || !bytes.Equal(now, settings) {
		t.Fatalf("the settings of Multica changed: %s %v", now, err)
	}

	// Off for Alpha. A workspace that is not on the card stays as it is.
	const gone = "99999999-2222-3333-4444-555555555555"
	_, err = f.mp.Switch.save("", map[string]bool{gone: true})
	must(t, err)
	res, err = f.mp.Act(context.Background(), adapter.ActParams{Card: "sandboxes", Action: "save", Fields: map[string]string{card.Fields[0].ID: "false"}})
	must(t, err)
	if next = (&TaskToolSwitch{File: file}); res.Error != "" || next.On(alpha) || !next.On(gone) {
		t.Fatalf("after off: res=%+v alpha=%t gone=%t", res, next.On(alpha), next.On(gone))
	}

	// A file that is not correct means off.
	must(t, os.WriteFile(file, []byte("{"), 0o600))
	if (&TaskToolSwitch{File: file}).On(gone) {
		t.Fatal("a bad file must mean off")
	}
}
