package multica

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
)

const ttDoc = "66666666-6666-6666-6666-666666666666"

// ttDocs is the part of Multica with the documents of a workspace.
type ttDocs struct {
	mu   sync.Mutex
	docs []map[string]any
	lose bool // the next change is done, but its answer does not come
	seen []string
}

func (d *ttDocs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seen = append(d.seen, r.Method+" "+r.URL.RequestURI())
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	fault := func(status int, body string) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
	answer := func(v any) {
		if r.Method != http.MethodGet && d.lose {
			d.lose = false
			panic(http.ErrAbortHandler)
		}
		_ = json.NewEncoder(w).Encode(v)
	}
	short := func(doc map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range doc {
			if k != "content" {
				out[k] = v
			}
		}
		return out
	}
	switch id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/docs/"), "/"); {
	case r.URL.Path == "/api/docs" && r.Method == http.MethodGet:
		list := []map[string]any{}
		for _, doc := range d.docs {
			list = append(list, short(doc))
		}
		answer(map[string]any{"docs": list, "folders": []map[string]any{
			{"id": "f-2", "title": "Prices", "parent_id": "f-1", "owner_id": "person-1"},
			{"id": "f-1", "title": "Plans", "parent_id": nil},
		}})
	case r.URL.Path == "/api/docs" && r.Method == http.MethodPost:
		if in["folder_id"] == "f-9" {
			fault(http.StatusBadRequest, `{"error":"folder_id: folder not found"}`)
			return
		}
		doc := map[string]any{
			"id": fmt.Sprintf("%08d-6666-6666-6666-666666666666", len(d.docs)), "title": in["title"], "content": in["content"], "folder_id": in["folder_id"],
			"visibility": "workspace", "created_by_type": "agent", "created_by_id": ttAgent, "revision": 1,
			"created_at": time.Now().UTC().Format(time.RFC3339), "updated_at": time.Now().UTC().Format(time.RFC3339),
		}
		d.docs = append(d.docs, doc)
		answer(doc)
	case r.URL.Path == "/api/docs/search":
		answer(map[string]any{"docs": []map[string]any{{
			"id": ttDoc, "title": "Prices", "visibility": "workspace", "owner_id": nil, "updated_at": "2026-12-26T09:00:00Z",
			"match_source": "content", "matched_snippet": "... costs 5 USD ...",
		}}})
	default:
		for _, doc := range d.docs {
			if doc["id"] != id {
				continue
			}
			if rest == "" && r.Method == http.MethodGet {
				answer(doc)
				return
			}
			if rest == "edits" && r.Method == http.MethodPost {
				edit := in["edits"].([]any)[0].(map[string]any)
				old, text := edit["old_text"].(string), doc["content"].(string)
				switch strings.Count(text, old) {
				case 1:
					doc["content"] = strings.Replace(text, old, edit["new_text"].(string), 1)
					doc["note"] = in["message"]
					answer(doc)
				case 0:
					fault(http.StatusConflict, `{"error":"old_text was not found in the doc","code":"doc_edit_failed","failure":{"reason":"not_found"},"content":"all of it"}`)
				default:
					fault(http.StatusConflict, `{"error":"old_text matches more than once; quote more context or set replace_all","code":"doc_edit_failed","failure":{"reason":"ambiguous"}}`)
				}
				return
			}
		}
		fault(http.StatusNotFound, `{"error":"doc not found"}`)
	}
}

func (d *ttDocs) text(i int) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.docs[i]["content"].(string)
}

func newTTDocs(t *testing.T, texts ...string) (*ttDocs, func(reqID string, argv ...string) (adapter.ToolResult, error), *ttFix) {
	d := &ttDocs{}
	for i, text := range texts {
		id := ttDoc
		if i > 0 {
			id = fmt.Sprintf("%08d-7777-7777-7777-777777777777", i)
		}
		d.docs = append(d.docs, map[string]any{
			"id": id, "title": fmt.Sprintf("Doc %d", i), "content": text, "folder_id": "f-2", "visibility": "workspace", "owner_id": nil,
			"created_by_type": "member", "created_by_id": "person-1", "created_at": "2026-12-01T09:00:00Z", "updated_at": "2026-12-26T09:00:00Z",
		})
	}
	f := newTTFix(t, d.ServeHTTP)
	return d, func(reqID string, argv ...string) (adapter.ToolResult, error) {
		t.Helper()
		return f.callCLI(f.defaultKey, ttExtRun, reqID, append([]string{"doc"}, argv...), nil)
	}, f
}

func TestReadDocuments(t *testing.T) {
	d, call, _ := newTTDocs(t, "It costs 5 USD.\n", "Other.")
	for _, c := range []struct {
		argv []string
		want string
	}{
		{[]string{"find"}, `{"docs":[` +
			`{"id":"` + ttDoc + `","title":"Doc 0","folder":"Plans/Prices","visibility":"workspace","updated_at":"2026-12-26T09:00:00Z"},` +
			`{"id":"00000001-7777-7777-7777-777777777777","title":"Doc 1","folder":"Plans/Prices","visibility":"workspace","updated_at":"2026-12-26T09:00:00Z"}],` +
			`"folders":[{"id":"f-1","path":"Plans"},{"id":"f-2","path":"Plans/Prices"}]}`},
		{[]string{"find", "5", "USD", "--limit", "3"}, `{"docs":[{"id":"` + ttDoc + `","title":"Prices","visibility":"workspace","updated_at":"2026-12-26T09:00:00Z","match":"... costs 5 USD ..."}]}`},
		{[]string{"get", strings.ToUpper(ttDoc)}, `{"id":"` + ttDoc + `","title":"Doc 0","visibility":"workspace","updated_at":"2026-12-26T09:00:00Z","content":"It costs 5 USD.\n"}`},
	} {
		res, err := call("", c.argv...)
		if err != nil || string(res.Result) != c.want {
			t.Errorf("%v:\ngot  %s %q %v\nwant %s", c.argv, res.Result, res.Refused, err, c.want)
		}
	}
	if s := strings.Join(d.seen, "\n"); !strings.Contains(s, "/api/docs/search?limit=3&q=5+USD") {
		t.Errorf("requests:\n%s", s)
	}
	res, err := call("", "find", "--limit", "1")
	if err != nil || strings.Contains(string(res.Result), "Doc 1") || !strings.Contains(string(res.Result), "Doc 0") {
		t.Errorf("with a limit: %s %v", res.Result, err)
	}
	for id, want := range map[string]string{
		"../issues":                            `"../issues" is not the ID of a document. Get the ID with gc-task doc find.`,
		"99999999-6666-6666-6666-666666666666": "There is no document 99999999-6666-6666-6666-666666666666 in this workspace.",
	} {
		if res, err := call("", "get", id); err != nil || res.Refused != want {
			t.Errorf("get %s: %q %v", id, res.Refused, err)
		}
	}
}

func TestEditADocument(t *testing.T) {
	d, call, _ := newTTDocs(t, "It costs 5 USD.\nNow 5 USD, later 6 USD.\nEnd.\n")
	res, err := call("e1", "edit", ttDoc, "--old", "costs 5 USD", "--new", "costs 7 USD", "--note", "new price")
	if err != nil || string(res.Result) != `{"id":"`+ttDoc+`","title":"Doc 0","visibility":"workspace","updated_at":"2026-12-26T09:00:00Z"}` {
		t.Fatalf("%s %q %v", res.Result, res.Refused, err)
	}
	if got := d.text(0); got != "It costs 7 USD.\nNow 5 USD, later 6 USD.\nEnd.\n" || d.docs[0]["note"] != "new price" {
		t.Fatalf("text %q, note %v", got, d.docs[0]["note"])
	}
	for _, c := range []struct{ old, want string }{
		{"USD", "more than one time"},
		{"8 USD", "is not in the document"},
		{"9 USD", "is not in the document"},
	} {
		text := "x y z"
		if c.old == "9 USD" {
			text = "7 USD" // it is there from the first edit
		}
		if res, err := call("", "edit", ttDoc, "--old", c.old, "--new", text); err != nil || !strings.Contains(res.Refused, c.want) || strings.Contains(res.Refused, "replace_all") {
			t.Errorf("old %q: %q %v", c.old, res.Refused, err)
		}
	}
	if res, err := call("e2", "edit", ttDoc, "--old", "End.\n", "--new", ""); err != nil || res.Refused != "" || strings.Contains(d.text(0), "End.") {
		t.Errorf("delete: %q %v, text %q", res.Refused, err, d.text(0))
	}
}

// Multica did the change, but its answer was lost, and the adapter started again. The
// second try must not do the change two times. The same answer must not hide a wrong old
// text, because the new text can be in the document for another reason.
func TestSecondTryOfADocument(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"other text":        {"5 USD", "7 USD", "It costs 7 USD.\n"},
		"text after a line": {"It costs 5 USD.\n", "It costs 5 USD.\nIt is new.\n", "It costs 5 USD.\nIt is new.\n"},
	} {
		d, call, f := newTTDocs(t, "It costs 5 USD.\n")
		d.lose = true
		if _, err := call("r1", "edit", ttDoc, "--old", c.old, "--new", c.new); err == nil {
			t.Fatalf("%s: the first try has no error", name)
		}
		f.p.answers = answers{}
		res, err := call("r1", "edit", ttDoc, "--old", c.old, "--new", c.new)
		if err != nil || !strings.Contains(res.Refused, "If this is a second try, the first try did the change.") || d.text(0) != c.want {
			t.Errorf("%s: %s %q %v, text %q", name, res.Result, res.Refused, err, d.text(0))
		}
	}

	d, _, f := newTTDocs(t)
	d.lose = true
	if _, err := f.createDoc("r1", "Plan", "Text.", ""); err == nil {
		t.Fatal("create: the first try has no error")
	}
	f.p.answers = answers{}
	res, err := f.createDoc("r1", "Plan", "Text.", "")
	if err != nil || len(d.docs) != 1 || !strings.Contains(string(res.Result), `"id":"00000000-6666-6666-6666-666666666666"`) {
		t.Errorf("create: %s %q %v, %d documents", res.Result, res.Refused, err, len(d.docs))
	}
}

// createDoc sends what gc-task sends: the text and not the name of the file.
func (f *ttFix) createDoc(reqID, title, text, folder string) (adapter.ToolResult, error) {
	args, _ := json.Marshal(map[string]any{"action": "create", "title": title, "text": text, "folder": folder, "note": "why"})
	return f.callRaw(adapter.ToolParams{Key: f.defaultKey, ExternalRunID: ttExtRun, RequestID: reqID, Op: "doc", Args: args})
}

func TestCreateADocument(t *testing.T) {
	d, _, f := newTTDocs(t)
	create := f.createDoc
	if res, err := create("c1", " Plan ", "Text.", "f-2"); err != nil || !strings.Contains(string(res.Result), `"title":"Plan"`) || strings.Contains(string(res.Result), "content") {
		t.Fatalf("%s %q %v", res.Result, res.Refused, err)
	}
	if doc := d.docs[0]; doc["folder_id"] != "f-2" || doc["content"] != "Text." {
		t.Fatalf("%v", doc)
	}
	// A different text with the same title is a different document.
	if _, err := create("c2", "Plan", "Other text.", ""); err != nil || len(d.docs) != 2 || d.docs[1]["folder_id"] != nil {
		t.Fatalf("%v %v", err, d.docs)
	}
	if res, err := create("c3", "Third", "Text.", "f-9"); err != nil || !strings.Contains(res.Refused, "folder not found") {
		t.Fatalf("%q %v", res.Refused, err)
	}
	if res, err := create("c4", "Plan", " ", ""); err != nil || res.Refused == "" {
		t.Fatalf("empty text: %q %v", res.Refused, err)
	}
}
