package broker

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestRealMachine is the broker side of scripts/test/mac_real.sh and tpm_real.sh, which run
// the real join command on a real Mac and on a virtual Linux machine. It does what the
// files in the folder GC_REAL_DIR ask, and writes the state of the machine test-1 to the
// file "state". GC_REAL_ADDRESS is the address of this test as the machine sees it.
func TestRealMachine(t *testing.T) {
	dir, address, system := os.Getenv("GC_REAL_DIR"), os.Getenv("GC_REAL_ADDRESS"), os.Getenv("GC_REAL_OS")
	if dir == "" {
		t.Skip("scripts/test/mac_real.sh and tpm_real.sh run this")
	}
	f := newJoinFix(t, nil, "")
	f.j.Files, f.j.Listen, f.j.Port = filepath.Join(dir, "files"), "127.0.0.1:18093", 18093
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(dir, name)
		must(t, os.WriteFile(p+".new", []byte(text), 0o600))
		must(t, os.Rename(p+".new", p))
	}
	// asked is true one time for each file with this name.
	asked := func(name string) bool { return os.Remove(filepath.Join(dir, name)) == nil }
	for last, end := "", time.Now().Add(30*time.Minute); time.Now().Before(end) && !asked("stop"); time.Sleep(100 * time.Millisecond) {
		if asked("want-command") {
			f.c.add(time.Since(f.c.now())) // the life of a code
			status, v := f.api("POST", "/api/macs", `{"name":"test-1","os":"`+system+`","agents":["all"],"address":"`+address+`"}`)
			if status == 409 {
				status, v = f.api("POST", "/api/macs/test-1/code", "")
			}
			if status != 200 {
				t.Fatalf("%d %v", status, v)
			}
			write("command", v["command"]+"\n")
		}
		if asked("want-file") { // the join file of scripts/add-mac.sh
			cert, _, err := f.j.pins()
			must(t, err)
			token, err := f.s.Join("test-1")
			must(t, err)
			write("mac.join", strings.Join([]string{"name=test-1", "broker=" + address + ":18093", "cert_sha256=" + cert, "token=" + token}, "\n")+"\n")
		}
		if asks := f.asks("test-1"); len(asks) == 1 && asked("want-allow") {
			must(t, f.j.Allow("test-1", asks[0].ID))
		}
		if s := fmt.Sprintf("connected=%v disk=%v asks=%d\n", f.s.Link.Connected("test-1"), f.s.Link.TokenOnDisk("test-1"), len(f.asks("test-1"))); s != last {
			write("state", s)
			last = s
		}
	}
}
