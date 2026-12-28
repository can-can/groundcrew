package key

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestKeyIDStable(t *testing.T) {
	a := Key{Platform: PlatformMultica, Scope: "w", Agent: "a", Kind: KindIssue, TaskID: "p1"}
	first, second := a.ID(), a.ID()
	if len(first) != 16 || first != second || strings.Trim(a.ID(), "0123456789abcdef") != "" {
		t.Fatalf("bad id %q", a.ID())
	}
	b := a
	b.TaskID = "p2"
	if a.ID() == b.ID() {
		t.Fatal("ids equal")
	}
}

func TestKeyIDStaysTheSame(t *testing.T) {
	cases := []struct {
		name string
		key  Key
		want string
	}{
		{"multica issue", Key{Platform: PlatformMultica, Scope: "ws-1", Agent: "agent-1", Kind: KindIssue, TaskID: "issue-1"}, "2599c9ccc9591b1c"},
		{"multica chat", Key{Platform: PlatformMultica, Scope: "ws-1", Agent: "agent-1", Kind: KindChat, TaskID: "chat-1"}, "8fb506c7d99fa127"},
		{"local task", Local("claude", "a1b2c3"), "224f92e127b75294"},
		{"probe agy", ProbeKey("agy"), "f1f9489ed85098d5"},
		{"build vm", BuildVM(), "3ac91652809d7084"},
		{"linear task", Key{Platform: "linear", Scope: "ws-1", Agent: "agent-1", Kind: KindTask, TaskID: "issue-1"}, "4ec698a3b1d5ef2a"},
	}
	for _, tc := range cases {
		if got := tc.key.ID(); got != tc.want {
			t.Errorf("%s: ID() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestKeyJSON(t *testing.T) {
	k := Key{Platform: PlatformMultica, Scope: "ws-1", Agent: "agent-1", Kind: KindIssue, TaskID: "issue-1"}
	b, err := json.Marshal(k)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	wantFields := map[string]string{
		"platform":     PlatformMultica,
		"workspace_id": "ws-1",
		"agent_id":     "agent-1",
		"kind":         "issue",
		"parent_id":    "issue-1",
	}
	if len(fields) != len(wantFields) {
		t.Fatalf("marshaled fields = %v, want %v", fields, wantFields)
	}
	for fk, fv := range wantFields {
		if fields[fk] != fv {
			t.Errorf("field %q = %q, want %q", fk, fields[fk], fv)
		}
	}

	// Input with no platform infers groundcrew, local, or multica.
	inferCases := []struct {
		name string
		raw  string
		want Key
	}{
		{"probe", `{"workspace_id":"probe","agent_id":"probe","kind":"probe","parent_id":"agy"}`, ProbeKey("agy")},
		{"signin", `{"workspace_id":"signin","agent_id":"signin","kind":"signin","parent_id":"claude"}`, SignInKey("claude")},
		{"build", `{"workspace_id":"macos","agent_id":"macos","kind":"build","parent_id":"macos"}`, BuildVM()},
		{"mac_check", `{"workspace_id":"macos","agent_id":"macos","kind":"mac_check","parent_id":"mini"}`, MacCheck("mini")},
		{"local", `{"workspace_id":"local","agent_id":"claude","kind":"task","parent_id":"a1b2c3"}`, Local("claude", "a1b2c3")},
		{"multica", `{"workspace_id":"ws-1","agent_id":"agent-1","kind":"issue","parent_id":"issue-1"}`, k},
		{"new names", `{"platform":"linear","scope":"team-1","agent":"dev","kind":"session","task_id":"t-1"}`, Key{Platform: "linear", Scope: "team-1", Agent: "dev", Kind: KindSession, TaskID: "t-1"}},
		{"new names local inferred", `{"scope":"local","agent":"claude","kind":"task","task_id":"t-2"}`, Local("claude", "t-2")},
		{"both old and new equal", `{"platform":"multica","workspace_id":"ws-1","scope":"ws-1","agent_id":"a","agent":"a","kind":"issue","parent_id":"i","task_id":"i"}`, Key{Platform: PlatformMultica, Scope: "ws-1", Agent: "a", Kind: KindIssue, TaskID: "i"}},
	}
	for _, tc := range inferCases {
		var got Key
		if err := json.Unmarshal([]byte(tc.raw), &got); err != nil {
			t.Errorf("%s: unmarshal: %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}

	// Conflicting old and new field names are rejected.
	for _, raw := range []string{
		`{"workspace_id":"ws-1","scope":"ws-2","agent_id":"a","kind":"issue","parent_id":"i"}`,
		`{"workspace_id":"ws-1","agent_id":"a1","agent":"a2","kind":"issue","parent_id":"i"}`,
		`{"workspace_id":"ws-1","agent_id":"a","kind":"issue","parent_id":"i1","task_id":"i2"}`,
		`{"workspace_id":"ws-1","scope":"","agent_id":"a","kind":"issue","parent_id":"i"}`,
	} {
		var got Key
		if err := json.Unmarshal([]byte(raw), &got); err == nil {
			t.Errorf("conflict %s: want error, got %+v", raw, got)
		}
	}

	// Round-trip equality for all key kinds.
	for _, orig := range []Key{
		k,
		Local("claude", "t1"),
		{Platform: "github-issues", Scope: "org-repo", Agent: "dev", Kind: KindJob, TaskID: "42"},
		ProbeKey("agy"),
		SignInKey("codex"),
		BuildVM(),
		MacCheck("studio"),
	} {
		data, err := json.Marshal(orig)
		if err != nil {
			t.Fatalf("marshal %+v: %v", orig, err)
		}
		var back Key
		if err := json.Unmarshal(data, &back); err != nil {
			t.Fatalf("unmarshal %+v: %v", orig, err)
		}
		if back != orig {
			t.Errorf("round-trip %+v -> %s -> %+v", orig, string(data), back)
		}
	}
}

func TestKeyValidatePlatform(t *testing.T) {
	good := []Key{
		{Platform: PlatformMultica, Scope: "ws-1", Agent: "ag_1", Kind: KindIssue, TaskID: "p-1"},
		{Platform: PlatformMultica, Scope: "ws-1", Agent: "ag_1", Kind: KindChat, TaskID: "c-1"},
		{Platform: PlatformMultica, Scope: "ws-1", Agent: "ag_1", Kind: KindAutopilot, TaskID: "a-1"},
		{Platform: PlatformMultica, Scope: "ws-1", Agent: "ag_1", Kind: KindTask, TaskID: "t-1"},
		Local("claude", "t-1"),
		{Platform: "linear", Scope: "team-1", Agent: "dev", Kind: KindTask, TaskID: "t-1"},
		{Platform: "linear", Scope: "team-1", Agent: "dev", Kind: KindSession, TaskID: "s-1"},
		{Platform: "linear", Scope: "team-1", Agent: "dev", Kind: KindJob, TaskID: "j-1"},
		{Platform: "a", Scope: "local", Agent: "dev", Kind: KindTask, TaskID: "t-1"},
		{Platform: "a" + strings.Repeat("b", 31), Scope: "s", Agent: "a", Kind: KindTask, TaskID: "t"},
	}
	for _, k := range good {
		if err := k.Validate(); err != nil {
			t.Errorf("good %+v: unexpected error: %v", k, err)
		}
	}

	bad := map[string]Key{
		"empty platform":        {Platform: "", Scope: "ws-1", Agent: "a", Kind: KindIssue, TaskID: "i"},
		"uppercase platform":    {Platform: "Linear", Scope: "ws-1", Agent: "a", Kind: KindTask, TaskID: "t"},
		"digit start platform":  {Platform: "1linear", Scope: "ws-1", Agent: "a", Kind: KindTask, TaskID: "t"},
		"underscore platform":   {Platform: "my_plat", Scope: "ws-1", Agent: "a", Kind: KindTask, TaskID: "t"},
		"too long platform":     {Platform: "a" + strings.Repeat("b", 32), Scope: "ws-1", Agent: "a", Kind: KindTask, TaskID: "t"},
		"groundcrew platform":   {Platform: PlatformCore, Scope: "ws-1", Agent: "a", Kind: KindTask, TaskID: "t"},
		"multica scope local":   {Platform: PlatformMultica, Scope: "local", Agent: "a", Kind: KindIssue, TaskID: "i"},
		"multica scope probe":   {Platform: PlatformMultica, Scope: "probe", Agent: "a", Kind: KindIssue, TaskID: "i"},
		"multica scope signin":  {Platform: PlatformMultica, Scope: "signin", Agent: "a", Kind: KindIssue, TaskID: "i"},
		"multica scope macos":   {Platform: PlatformMultica, Scope: "macos", Agent: "a", Kind: KindIssue, TaskID: "i"},
		"local non-local scope": {Platform: PlatformLocal, Scope: "ws-1", Agent: "claude", Kind: KindTask, TaskID: "t"},
		"local kind issue":      {Platform: PlatformLocal, Scope: "local", Agent: "claude", Kind: KindIssue, TaskID: "t"},
		"local kind session":    {Platform: PlatformLocal, Scope: "local", Agent: "claude", Kind: KindSession, TaskID: "t"},
		"local kind job":        {Platform: PlatformLocal, Scope: "local", Agent: "claude", Kind: KindJob, TaskID: "t"},
		"multica kind session":  {Platform: PlatformMultica, Scope: "ws-1", Agent: "a", Kind: KindSession, TaskID: "s"},
		"multica kind job":      {Platform: PlatformMultica, Scope: "ws-1", Agent: "a", Kind: KindJob, TaskID: "j"},
		"other kind issue":      {Platform: "linear", Scope: "team-1", Agent: "a", Kind: KindIssue, TaskID: "i"},
		"other kind chat":       {Platform: "linear", Scope: "team-1", Agent: "a", Kind: KindChat, TaskID: "c"},
		"other kind autopilot":  {Platform: "linear", Scope: "team-1", Agent: "a", Kind: KindAutopilot, TaskID: "a"},
		"other kind build":      {Platform: "linear", Scope: "team-1", Agent: "a", Kind: KindBuild, TaskID: "b"},
		"other kind probe":      {Platform: "linear", Scope: "team-1", Agent: "a", Kind: KindProbe, TaskID: "p"},
	}
	for name, k := range bad {
		if err := k.Validate(); err == nil {
			t.Errorf("%s (%+v): want error", name, k)
		}
	}
}

func TestValidate(t *testing.T) {
	good := Key{Platform: PlatformMultica, Scope: "11111111-2222-3333-4444-555555555555", Agent: "ag_1", Kind: KindIssue, TaskID: "p-1"}
	if err := good.Validate(); err != nil {
		t.Fatalf("good key: %v", err)
	}
	for _, k := range []Key{
		{},
		{Platform: PlatformMultica, Scope: "", Agent: "a", Kind: KindTask, TaskID: "p"},
		{Platform: PlatformMultica, Scope: "w", Agent: "", Kind: KindTask, TaskID: "p"},
		{Platform: PlatformMultica, Scope: "w", Agent: "a", Kind: KindTask, TaskID: ""},
		{Platform: PlatformMultica, Scope: "w", Agent: "a", Kind: "", TaskID: "p"},
		{Platform: PlatformMultica, Scope: "w", Agent: "a", Kind: "X", TaskID: "p"},
		{Platform: PlatformMultica, Scope: "w|a", Agent: "issue", Kind: "X", TaskID: "p"},
		{Platform: PlatformMultica, Scope: "w", Agent: "a", Kind: KindIssue, TaskID: "X|p"},
		{Platform: PlatformMultica, Scope: "w/x", Agent: "a", Kind: KindIssue, TaskID: "p"},
		{Platform: PlatformMultica, Scope: "w", Agent: "a b", Kind: KindIssue, TaskID: "p"},
		{Platform: PlatformMultica, Scope: strings.Repeat("a", 129), Agent: "a", Kind: KindIssue, TaskID: "p"},
	} {
		if err := k.Validate(); err == nil {
			t.Errorf("%+v: want error", k)
		}
	}
}

func TestProbeKeyRefusedByValidate(t *testing.T) {
	if err := ProbeKey("agy").Validate(); err == nil {
		t.Fatal("Validate must refuse the probe key")
	}
}

func TestValidateStoredProbe(t *testing.T) {
	for _, p := range []string{"agy", "claude", "codex", "grok"} {
		if err := ProbeKey(p).ValidateStored(); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
	bad := ProbeKey("agy")
	bad.Agent = "x"
	for name, k := range map[string]Key{
		"other":     ProbeKey("other"),
		"agent":     bad,
		"build":     {Platform: PlatformCore, Scope: "w", Agent: "a", Kind: KindBuild, TaskID: "p"},
		"emptykind": {Platform: PlatformCore, Scope: "probe", Agent: "probe", TaskID: "agy"},
	} {
		if k.ValidateStored() == nil {
			t.Fatalf("%s must fail", name)
		}
	}
	issue := Key{Platform: PlatformMultica, Scope: "w", Agent: "a", Kind: KindIssue, TaskID: "i"}
	if err := issue.ValidateStored(); err != nil {
		t.Fatal(err)
	}
}

func TestValidID(t *testing.T) {
	for _, good := range []string{"a", "ws-1", "task_99", "22222222-2222-4222-8222-222222222222", strings.Repeat("a", 128)} {
		if !ValidID(good) {
			t.Errorf("ValidID(%q) = false, want true", good)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b", "a.b", "a b", "a?b", strings.Repeat("a", 129)} {
		if ValidID(bad) {
			t.Errorf("ValidID(%q) = true, want false", bad)
		}
	}
}
