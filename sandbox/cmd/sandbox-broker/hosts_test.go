package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/can-can/groundcrew/sandbox/internal/broker"
)

func TestHostLinkSettings(t *testing.T) {
	sec := t.TempDir()
	macs := []string{"mini"}
	// No Mac: no listener, and the other settings are not read.
	if l, err := hostLink(nil, "", "", sec); l != nil || err != nil {
		t.Fatalf("%v %v", l, err)
	}
	for _, c := range []struct{ listen, tokens, want string }{
		{"", "", "GC_HOSTS_LISTEN"},
		{":8093", "", "add-mac.sh"},
		{":8093", "studio " + strings.Repeat("0f", 32) + "\n", "no host agent token for the Mac mini"},
	} {
		if c.tokens != "" {
			if err := os.WriteFile(filepath.Join(sec, "hosts_tokens"), []byte(c.tokens), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		_, err := hostLink(macs, c.listen, "", sec)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}
	hash := strings.Repeat("0f", 32)
	if err := os.WriteFile(filepath.Join(sec, "hosts_tokens"), []byte("mini "+hash+"\nstudio "+hash+"\nair "+hash+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	l, err := hostLink(macs, ":8093", "", sec)
	if err != nil || l == nil {
		t.Fatalf("%v %v", l, err)
	}
	// A name that is only in the token table cannot connect.
	if _, ok := l.Tokens["mini"]; !ok || len(l.Tokens) != 1 {
		t.Fatalf("%d tokens, mini %t", len(l.Tokens), ok)
	}
	if out := logs.String(); !strings.Contains(out, "air, studio") || strings.Contains(out, "mini") || strings.Contains(out, hash) {
		t.Fatalf("log: %s", out)
	}
	// With each name in GC_MACOS_HOSTS, there is no log line.
	logs.Reset()
	if l, err := hostLink([]string{"mini", "studio", "air"}, ":8093", "", sec); err != nil || len(l.Tokens) != 3 || logs.Len() != 0 {
		t.Fatalf("%v %v, log: %s", l, err, logs.String())
	}
}

// Each value of .env comes to its Mac, and the order of the names stays.
func TestEnvMacs(t *testing.T) {
	one := func(n int) map[string]int { return map[string]int{"studio": n} }
	got := envMacs([]string{"studio", "mini"}, one(12288), one(250), one(2), one(3), one(4))
	want := []broker.MacSettings{{Name: "studio", MemoryMB: 12288, DiskGB: 250, Jobs: 2, Plans: 3, Lanes: 4}, {Name: "mini"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
	if got := envMacs(nil, nil, nil, nil, nil, nil); len(got) != 0 {
		t.Fatalf("no name: %+v", got)
	}
}
