package adapter

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

func TestReadManifest(t *testing.T) {
	const good = `{"protocol":"gc-adapter.v1","platform":"acme","title":"Acme","kinds":{"task":["task_state","async_wake","human_reply","cancel_run","transcript"],"job":[]},"relay":{"from":"GC_ACME_URL","to":"ACME_URL"}}`
	m, err := ReadManifest([]byte(good))
	if err != nil || m.Platform != "acme" || len(m.Kinds[key.KindTask]) != 5 || m.Relay.From != "GC_ACME_URL" || m.Tools {
		t.Fatalf("%+v %v", m, err)
	}
	for _, c := range []struct {
		raw  string
		want bool
	}{
		{strings.TrimSuffix(good, "}") + `,"tools":true}`, true},
		{strings.TrimSuffix(good, "}") + `,"tools":false}`, false},
	} {
		m, err := ReadManifest([]byte(c.raw))
		if err != nil || m.Tools != c.want {
			t.Errorf("tools %t: %+v %v", c.want, m, err)
		}
	}
	for _, bad := range []string{`"yes"`, `1`, `[]`} {
		if _, err := ReadManifest([]byte(strings.TrimSuffix(good, "}") + `,"tools":` + bad + `}`)); err == nil {
			t.Errorf("tools %s: want error", bad)
		}
	}
	for name, c := range map[string][3]string{
		"protocol":         {`gc-adapter.v1`, `gc-adapter.v2`, "protocol"},
		"platform":         {`"acme"`, `"Acme Co"`, "platform"},
		"platform local":   {`"platform":"acme"`, `"platform":"local"`, "local"},
		"platform core":    {`"platform":"acme"`, `"platform":"groundcrew"`, "reserved"},
		"no title":         {`"title":"Acme"`, `"title":""`, "title"},
		"long title":       {`"title":"Acme"`, `"title":"` + strings.Repeat("a", 41) + `"`, "title"},
		"line in title":    {`"title":"Acme"`, `"title":"a\nb"`, "title"},
		"kind":             {`"job"`, `"issue"`, "kind"},
		"no kinds":         {`"kinds":{`, `"kinds":{},"x":{`, "x"},
		"capability":       {`"task_state"`, `"task_stat"`, `"task_stat"`},
		"relay from":       {`GC_ACME_URL`, `ACME_TOKEN`, "relay"},
		"relay to":         {`"to":"ACME_URL"`, `"to":"a b"`, "relay"},
		"wrong field name": {`"title"`, `"name"`, "name"},
	} {
		if !strings.Contains(good, c[0]) {
			t.Fatalf("%s: the test does not change the manifest", name)
		}
		if _, err := ReadManifest([]byte(strings.Replace(good, c[0], c[1], 1))); err == nil || !strings.Contains(err.Error(), c[2]) {
			t.Errorf("%s: error %v, want one with %q", name, err, c[2])
		}
	}
	if _, err := ReadManifest([]byte(`{"protocol":"gc-adapter.v1","platform":"acme","title":"Acme","kinds":{}}`)); err == nil {
		t.Error("a manifest with no kind is good")
	}
}

// An adapter in a different language reads these names.
func TestKeyOnTheWire(t *testing.T) {
	k := key.Key{Platform: "acme", Scope: "s1", Agent: "a1", Kind: key.KindTask, TaskID: "t1"}
	b, _ := json.Marshal(KeyOf(k))
	if want := `{"platform":"acme","scope":"s1","agent":"a1","kind":"task","task_id":"t1"}`; string(b) != want {
		t.Errorf("key %s, want %s", b, want)
	}
	// The run API takes a key with the same names.
	var back key.Key
	if err := json.Unmarshal(b, &back); err != nil || back != k || KeyOf(k).Core() != k {
		t.Errorf("back: %+v %v", back, err)
	}
}

func TestToolWireJSON(t *testing.T) {
	p := ToolParams{
		Key:           Key{Platform: "acme", Scope: "s1", Agent: "a1", Kind: key.KindTask, TaskID: "t1"},
		ExternalRunID: "run-9",
		RequestID:     "0123456789abcdef0123456789abcdef",
		Op:            "comment",
		Task:          "DEMO-7",
		Args:          json.RawMessage(`{"text":"hello"}`),
		Files:         []ToolFile{{ID: "fedcba9876543210fedcba9876543210", Name: "shot.png", Size: 42}},
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var p2 ToolParams
	if err := json.Unmarshal(b, &p2); err != nil {
		t.Fatal(err)
	}
	if p2.ExternalRunID != p.ExternalRunID || p2.RequestID != p.RequestID || p2.Op != "comment" || len(p2.Files) != 1 || p2.Files[0].Size != 42 {
		t.Fatalf("round-trip ToolParams: %+v", p2)
	}

	res := ToolResult{
		Result: json.RawMessage(`{"id":"c-1"}`),
		Files:  []ToolFile{{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "out.txt", Size: 5}},
	}
	rb, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rb), "refused") {
		t.Errorf("empty refused should be omitted: %s", rb)
	}
	var res2 ToolResult
	if err := json.Unmarshal(rb, &res2); err != nil || string(res2.Result) != `{"id":"c-1"}` || len(res2.Files) != 1 {
		t.Fatalf("round-trip ToolResult: %+v %v", res2, err)
	}
}
