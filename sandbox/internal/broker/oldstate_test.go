package broker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// The files in testdata/oldstate were written by the code of the last version with no
// platform in a key. An update must read them, and after a
// return the old version must read the files of the new one. An error here loses
// runs or deletes the sandboxes of tasks that are open.

// oldKey is key.Key of that version.
type oldKey struct {
	WorkspaceID string `json:"workspace_id"`
	AgentID     string `json:"agent_id"`
	Kind        string `json:"kind"`
	ParentID    string `json:"parent_id"`
}

func (k oldKey) id() string {
	sum := sha256.Sum256([]byte("v1|" + k.WorkspaceID + "|" + k.AgentID + "|" + k.Kind + "|" + k.ParentID))
	return hex.EncodeToString(sum[:])[:16]
}

func oldState(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "oldstate", name))
	must(t, err)
	return b
}

// wantOldForm checks a file that the code of today wrote from the file old. It
// is equal to old, but each key has its platform too. And both versions get the
// same ID for each key. It gives the platforms.
func wantOldForm(t *testing.T, old, today []byte) (platforms map[string]int) {
	t.Helper()
	platforms = map[string]int{}
	var a, b any
	must(t, json.Unmarshal(old, &a))
	must(t, json.Unmarshal(today, &b))
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			if _, ok := v["parent_id"]; ok {
				p, _ := v["platform"].(string)
				platforms[p]++
				raw, _ := json.Marshal(v)
				var was oldKey
				var is key.Key
				must(t, json.Unmarshal(raw, &was))
				must(t, json.Unmarshal(raw, &is))
				if was.id() != is.ID() {
					t.Errorf("key %s: the old version has the ID %s, this one has %s", raw, was.id(), is.ID())
				}
				delete(v, "platform")
				return
			}
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(b)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("the file is not the old one:\n%s\nold:\n%s", today, old)
	}
	return platforms
}

func wantPlatforms(t *testing.T, got, want map[string]int) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("platforms %v, want %v", got, want)
	}
}

func TestOldStateOfTheRuns(t *testing.T) {
	old := oldState(t, "runs.json")
	m, _ := newTestManager(t, &fakeSandboxes{})
	m.cfg.RunsFile = filepath.Join(t.TempDir(), "runs.json")
	must(t, os.WriteFile(m.cfg.RunsFile, old, 0o600))
	m.list.gone = m.loadRuns()
	m.saveRuns()
	b, err := os.ReadFile(m.cfg.RunsFile)
	must(t, err)
	wantPlatforms(t, wantOldForm(t, old, b), map[string]int{"multica": 2, "local": 1, "groundcrew": 1})
	if len(m.list.gone) != 4 || m.list.gone[0].Key.ID() != "2599c9ccc9591b1c" {
		t.Errorf("runs: %+v", m.list.gone)
	}
}

func TestOldStateOfTheJobs(t *testing.T) {
	old := oldState(t, "jobs/state.json")
	var st savedState
	must(t, json.Unmarshal(old, &st))
	b, err := json.MarshalIndent(st, "", " ")
	must(t, err)
	wantPlatforms(t, wantOldForm(t, old, b), map[string]int{"multica": 4, "local": 1, "groundcrew": 1})

	// The other parts of the file name the run key by its ID.
	s := &JobService{}
	jr, err := s.load(st.Queue[0])
	must(t, err)
	if _, ok := st.LastStart[jr.owner]; !ok || st.Tries[0].Owner != jr.owner {
		t.Errorf("owner %s, last starts %v, tries %+v", jr.owner, st.LastStart, st.Tries)
	}
}

func TestOldStateOfTheLimits(t *testing.T) {
	old := oldState(t, "limits.json")
	l := &LimitService{File: filepath.Join(t.TempDir(), "limits.json")}
	must(t, os.WriteFile(l.File, old, 0o600))
	l.mu.Lock()
	l.load()
	l.save()
	l.mu.Unlock()
	b, err := os.ReadFile(l.File)
	must(t, err)
	wantPlatforms(t, wantOldForm(t, old, b), map[string]int{"multica": 2})
	for id, w := range l.st.Waits {
		if w.Key.ID() != id || w.KeyID != id {
			t.Errorf("the task %s waits with the key %+v (%s)", id, w.Key, w.Key.ID())
		}
	}
}

func TestOldStateOfTheVMs(t *testing.T) {
	for id, platform := range map[string]string{"3ac91652809d7084": "groundcrew", "2599c9ccc9591b1c": "multica"} {
		old := oldState(t, "vms/"+id+".json")
		var k key.Key
		must(t, json.Unmarshal(old, &k))
		if k.ID() != id {
			t.Errorf("the VM %s has a key with the ID %s", id, k.ID())
		}
		b, err := json.Marshal(k)
		must(t, err)
		wantPlatforms(t, wantOldForm(t, old, b), map[string]int{platform: 1})
	}
}

func TestOldStateOfTheSandboxes(t *testing.T) {
	var all []map[string]string
	must(t, json.Unmarshal(oldState(t, "sandboxes.json"), &all))
	var platforms []string
	for _, meta := range all {
		k, sb, ok := parseSandbox(SandboxInfo{ID: "sb", State: "Running", Metadata: meta})
		if k.Kind == key.KindSignIn {
			if ok {
				t.Error("a sandbox of a sign-in was adopted")
			}
			continue
		}
		if !ok || k.ID() != meta[MetaKey] || len(sb.mounts) != 1 {
			t.Fatalf("the sandbox of %+v (%s) was not adopted", k, meta[MetaKey])
		}
		platforms = append(platforms, k.Platform)

		oldJSON, _ := GetMeta(meta, MetaKeyJSON)
		kj, err := json.Marshal(k)
		must(t, err)
		again := map[string]string{}
		PutMeta(again, MetaKeyJSON, kj)
		read, ok := GetMeta(again, MetaKeyJSON)
		if !ok {
			t.Fatal("the metadata cannot be read")
		}
		wantOldForm(t, oldJSON, read)
	}
	if got := strings.Join(platforms, " "); got != "multica multica multica local groundcrew groundcrew" {
		t.Errorf("platforms %q", got)
	}
}

func TestOldStateOfTheArtifacts(t *testing.T) {
	var all []string
	must(t, json.Unmarshal(oldState(t, "artifact-sessions.json"), &all))
	for i, want := range []string{"2599c9ccc9591b1c", "d7e31186103d7335", "", "224f92e127b75294"} {
		k, ok := keyOfSession(all[i])
		if !ok || artifactSession(k) != all[i] || want != "" && k.ID() != want {
			t.Errorf("session %q: key %+v (%s), ok %v, session of today %q", all[i], k, k.ID(), ok, artifactSession(k))
		}
	}
}
