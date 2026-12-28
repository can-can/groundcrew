package broker

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var macHash = strings.Repeat("0f", 32)

func macNames(l []MacSettings) string {
	var out []string
	for _, m := range l {
		out = append(out, m.Name)
	}
	return strings.Join(out, ",")
}

func TestMacStoreKeepsTheMacs(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings", "macs.json")
	s := &MacStore{File: file}
	if l := s.List(); len(l) != 0 {
		t.Fatalf("no file: %+v", l)
	}
	mini := MacSettings{Name: "mini", TokenSHA256: macHash, Agents: []string{"Leo", "all"}, CPU: 6, MemoryMB: 12288, DiskGB: 200, Jobs: 2, Plans: 3, Lanes: 2}
	must(t, s.Put(mini))
	must(t, s.Put(MacSettings{Name: "studio"}))
	st, err := os.Stat(file)
	must(t, err)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	if l, _ := os.ReadDir(filepath.Dir(file)); len(l) != 1 {
		t.Fatalf("a file of the write stayed: %v", l)
	}

	// The next broker reads the same values, in the same order.
	s = &MacStore{File: file}
	l := s.List()
	if macNames(l) != "mini,studio" || l[0].Added.IsZero() || time.Since(l[0].Added) > time.Minute {
		t.Fatalf("%+v", l)
	}
	mini.Added = l[0].Added
	if !reflect.DeepEqual(l[0], mini) {
		t.Fatalf("got %+v, want %+v", l[0], mini)
	}

	// A change of the list that List gave does not change the store.
	l[0].Agents[0] = "x"
	if s.List()[0].Agents[0] != "Leo" {
		t.Fatal("List gave the data of the store")
	}

	// A change of the limits comes from the page, which does not have the
	// token: the token and the time stay. The place in the list stays too.
	must(t, s.Put(MacSettings{Name: "mini", Jobs: 1}))
	l = s.List()
	if macNames(l) != "mini,studio" || l[0].TokenSHA256 != macHash || !l[0].Added.Equal(mini.Added) || l[0].Jobs != 1 || l[0].CPU != 0 || l[0].Agents != nil {
		t.Fatalf("%+v", l[0])
	}

	must(t, s.Remove("mini"))
	if err := s.Remove("mini"); !errors.Is(err, errNone) {
		t.Fatalf("remove a Mac that is not there: %v", err)
	}
	if l := (&MacStore{File: file}).List(); macNames(l) != "studio" {
		t.Fatalf("after the remove: %+v", l)
	}
}

// The settings go to the page as JSON. The hash of the token is not in it.
func TestMacSettingsJSONHasNoToken(t *testing.T) {
	b, err := json.Marshal(MacSettings{Name: "mini", TokenSHA256: macHash, MemoryMB: 8192})
	must(t, err)
	if strings.Contains(string(b), macHash) || strings.Contains(string(b), "oken") || !strings.Contains(string(b), `"memory_mb":8192`) {
		t.Fatalf("%s", b)
	}
}

func TestMacStoreRefusesBadValues(t *testing.T) {
	s := &MacStore{File: filepath.Join(t.TempDir(), "macs.json")}
	for _, m := range []MacSettings{
		{Name: ""}, {Name: "Mini"}, {Name: "../x"}, {Name: "-a"}, {Name: "a b"}, {Name: strings.Repeat("a", 32)},
		{Name: "a", TokenSHA256: "0f"}, {Name: "a", TokenSHA256: strings.Repeat("x", 64)},
		{Name: "a", CPU: -1}, {Name: "a", CPU: 100},
		{Name: "a", MemoryMB: 1000}, {Name: "a", MemoryMB: 1000000},
		{Name: "a", DiskGB: 19}, {Name: "a", DiskGB: 4001},
		{Name: "a", Jobs: 5}, {Name: "a", Jobs: -1}, {Name: "a", Plans: 5}, {Name: "a", Lanes: 3},
		{Name: "a", Agents: []string{"Leo", " "}},
	} {
		var bad errBadInput
		if err := s.Put(m); !errors.As(err, &bad) {
			t.Errorf("%+v: %v", m, err)
		}
	}
	if l := s.List(); len(l) != 0 {
		t.Fatalf("%+v", l)
	}
	if _, err := os.Stat(s.File); !os.IsNotExist(err) {
		t.Fatalf("a refused Mac made a file: %v", err)
	}
}

// A write that fails does not change the Macs that the broker uses.
func TestMacStoreWriteFails(t *testing.T) {
	d := t.TempDir()
	s := &MacStore{File: filepath.Join(d, "dir", "macs.json")}
	must(t, s.Put(MacSettings{Name: "mini"}))
	must(t, os.RemoveAll(filepath.Join(d, "dir")))
	must(t, os.WriteFile(filepath.Join(d, "dir"), nil, 0o600)) // no folder can be here
	if s.Put(MacSettings{Name: "studio"}) == nil || s.Remove("mini") == nil {
		t.Fatal("no error")
	}
	if l := s.List(); macNames(l) != "mini" {
		t.Fatalf("%+v", l)
	}
}

func captureLog(t *testing.T) *lockedBuf {
	t.Helper()
	b := &lockedBuf{}
	log.SetOutput(b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return b
}

func TestMacStoreUnreadableFile(t *testing.T) {
	logs := captureLog(t)
	file := filepath.Join(t.TempDir(), "macs.json")
	must(t, os.WriteFile(file, []byte(`{"macs":[{"name":"mini","token_sha256":"`+macHash), 0o600))
	s := &MacStore{File: file}
	if l := s.List(); len(l) != 0 {
		t.Fatalf("%+v", l)
	}
	// The next write does not destroy the old file.
	must(t, s.Put(MacSettings{Name: "studio"}))
	b, err := os.ReadFile(file + ".bad")
	must(t, err)
	if !strings.Contains(string(b), "mini") {
		t.Fatalf("%s", b)
	}
	out := logs.String()
	if !strings.Contains(out, file+".bad") || !strings.Contains(out, "a job that ran on one of them ends as failed") || strings.Contains(out, macHash) {
		t.Fatalf("log:\n%s", out)
	}
}

// One Mac with a bad value does not take the others away.
func TestMacStoreLeavesOutABadMac(t *testing.T) {
	logs := captureLog(t)
	file := filepath.Join(t.TempDir(), "macs.json")
	old := `{"macs":[{"name":"mini","jobs":9,"token_sha256":"` + macHash + `"},{"name":"studio"},{"name":"studio","jobs":2}]}`
	must(t, os.WriteFile(file, []byte(old), 0o600))
	s := &MacStore{File: file}
	if l := s.List(); macNames(l) != "studio" || l[0].Jobs != 0 {
		t.Fatalf("%+v", l)
	}
	out := logs.String()
	if !strings.Contains(out, "Mac mini: jobs: 9") || !strings.Contains(out, `"studio" is there twice`) || !strings.Contains(out, "a copy of the file is "+file+".bad") || strings.Contains(out, macHash) {
		t.Fatalf("log:\n%s", out)
	}
	// The next write does not have the Mac, but the copy has it.
	must(t, s.Put(MacSettings{Name: "air"}))
	b, err := os.ReadFile(file + ".bad")
	must(t, err)
	st, err := os.Stat(file + ".bad")
	must(t, err)
	if string(b) != old || st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v: %s", st.Mode(), b)
	}
}
