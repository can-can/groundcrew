package hostcmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
)

const (
	tokenA = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	tokenB = "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
)

func setGoos(t *testing.T, to string) {
	was, p, w := goos, tokenPause, tpmWait
	t.Cleanup(func() { goos, tokenPause, tpmWait = was, p, w })
	goos, tokenPause, tpmWait = to, 5*time.Millisecond, 100*time.Millisecond
}

func TestTokenStores(t *testing.T) {
	d := t.TempDir()
	cfg, tart := filepath.Join(d, "config.json"), filepath.Join(d, "tart")
	write(t, tart, "#!/bin/sh\n", 0o755)
	base := `{"name":"box","broker_addr":"studio.local:8093","tart_bin":"` + tart + `","cert_sha256":"` + strings.Repeat("ab", 32) + `",`
	for _, c := range []struct {
		system, more string
		good         bool
	}{
		{"darwin", `"token_store":"keychain","keychain":"/k"}`, true},
		{"darwin", `"token_store":"keychain"}`, false},
		{"linux", `"token_store":"keychain","keychain":"/k"}`, false},
		{"linux", `"token_store":"memory","token_file":"/run/t","ask_file":"/a"}`, true},
		{"linux", `"token_store":"tpm","token_file":"/run/t","ask_file":"/a"}`, true},
		{"linux", `"token_store":"memory","token_file":"/run/t"}`, false},
		{"darwin", `"token_store":"memory","token_file":"/run/t","ask_file":"/a"}`, false},
		{"linux", `"token_store":"cloud"}`, false},
	} {
		setGoos(t, c.system)
		write(t, cfg, base+c.more, 0o600)
		if _, token, err := loadConfig(cfg); (err == nil) != c.good || token != "" {
			t.Errorf("%s %s: %v", c.system, c.more, err)
		}
	}
}

// fakeMac puts a program security and a program osascript in the place of the real ones.
// The keychain is a folder: state has its state, and token the token.
func fakeMac(t *testing.T) (chain string) {
	setGoos(t, "darwin")
	d := t.TempDir()
	s, o := securityBin, osascriptBin
	t.Cleanup(func() { securityBin, osascriptBin = s, o })
	securityBin, osascriptBin = filepath.Join(d, "security"), filepath.Join(d, "osascript")
	write(t, osascriptBin, "#!/bin/sh\ncat \"$GC_KEYCHAIN/state\"\n", 0o755)
	write(t, securityBin, `#!/bin/sh
[ "$*" = "find-generic-password -s dev.groundcrew.host-token -a mini -w $7" ] || exit 2
echo asked >> "$7/asked"
[ "$(cat "$7/state")" != locked ] || exit 36
[ -f "$7/token" ] || exit 44
cat "$7/token"
`, 0o755)
	return d
}

// Scenario "a different Mac starts again": the host agent waits until the person signs
// in, and it asks the keychain nothing before that (macOS would show a question).
func TestTheTokenComesFromTheKeychain(t *testing.T) {
	chain := fakeMac(t)
	write(t, filepath.Join(chain, "state"), "locked\n", 0o600)
	write(t, filepath.Join(chain, "token"), tokenA+"\n", 0o600)
	c := config{Name: "mini", TokenStore: storeKeychain, Keychain: chain}
	got := make(chan string, 1)
	go func() {
		token, err := c.getToken(context.Background(), nil)
		if err != nil {
			token = err.Error()
		}
		got <- token
	}()
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(chain, "asked")); err == nil || len(got) != 0 {
		t.Fatal("it asked a keychain that is locked")
	}
	write(t, filepath.Join(chain, "state.new"), "unlocked\n", 0o600)
	if err := os.Rename(filepath.Join(chain, "state.new"), filepath.Join(chain, "state")); err != nil {
		t.Fatal(err)
	}
	if token := <-got; token != tokenA {
		t.Fatal("not the token of the keychain")
	}

	if err := os.Remove(filepath.Join(chain, "token")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.getToken(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no token of this Mac") {
		t.Fatalf("no item: %v", err)
	}
	write(t, filepath.Join(chain, "token"), "not a token\n", 0o600)
	if _, err := c.getToken(context.Background(), nil); err == nil || strings.Contains(err.Error(), "not a token") {
		t.Fatalf("a bad token: %v", err)
	}
}

// fakeBroker knows one token, and permits a question when allow is set.
type fakeBroker struct {
	*httptest.Server
	link  *hostlink.Server
	allow atomic.Bool
	asked atomic.Int32
}

func newBroker(t *testing.T, token string) (*fakeBroker, *hostlink.Agent) {
	b := &fakeBroker{link: &hostlink.Server{}}
	b.link.Routes = func(mux *http.ServeMux) {
		mux.HandleFunc("POST "+hostlink.AskPath, func(w http.ResponseWriter, r *http.Request) {
			var q hostlink.AskRequest
			_ = json.NewDecoder(r.Body).Decode(&q)
			b.asked.Add(1)
			switch {
			case q.Key != "the-key" || q.Name != "box" || len(q.ID) != 32:
				w.WriteHeader(http.StatusForbidden)
			case !b.allow.Load():
				w.WriteHeader(http.StatusAccepted)
			default:
				sum := hostlink.TokenHash(tokenB)
				b.link.SetToken("box", hex.EncodeToString(sum[:]))
				_ = json.NewEncoder(w).Encode(hostlink.AskAnswer{Token: tokenB})
			}
		})
	}
	sum := hostlink.TokenHash(token)
	b.link.SetToken("box", hex.EncodeToString(sum[:]))
	b.Server = httptest.NewTLSServer(b.link.Handler())
	t.Cleanup(b.Close)
	cert := sha256.Sum256(b.Certificate().Raw)
	return b, &hostlink.Agent{Name: "box", BrokerAddr: b.Listener.Addr().String(), CertSHA256: hex.EncodeToString(cert[:]),
		Runner: &hostlink.Linux{}, AskEvery: 5 * time.Millisecond, MinBackoff: 5 * time.Millisecond, Logf: t.Logf}
}

func until(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !f(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timeout: %s", what)
		}
	}
}

// run starts the agent as the program does. stop ends it and gives its error.
func run(c config, a *hostlink.Agent) (stop func() error, done chan error) {
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan error, 1)
	go func() { done <- c.runAgent(ctx, a) }()
	return func() error { cancel(); return <-done }, done
}

func TestAMachineWithTheTokenInMemory(t *testing.T) {
	setGoos(t, "linux")
	b, a := newBroker(t, tokenA)
	d := t.TempDir()
	c := config{Name: "box", TokenStore: storeMemory, TokenFile: filepath.Join(d, "run", "gc-host", "token"), AskFile: filepath.Join(d, "ask")}
	write(t, c.AskFile, "the-key", 0o600)
	if err := os.MkdirAll(filepath.Dir(c.TokenFile), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, c.TokenFile, tokenA+"\n", 0o600)
	stop, _ := run(c, a)
	until(t, "it connects", func() bool { return b.link.Connected("box") })
	if err := stop(); err != nil || b.asked.Load() != 0 {
		t.Fatalf("a start with a token: %v, %d questions", err, b.asked.Load())
	}
	until(t, "it is away", func() bool { return !b.link.Connected("box") })

	// The machine starts again: its memory is empty.
	if err := os.RemoveAll(filepath.Join(d, "run")); err != nil {
		t.Fatal(err)
	}
	stop, _ = run(c, a)
	until(t, "it asks", func() bool { return b.asked.Load() > 2 })
	if b.link.Connected("box") {
		t.Fatal("connected with no permission")
	}
	b.allow.Store(true)
	until(t, "it connects after the permission", func() bool { return b.link.Connected("box") })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(c.TokenFile)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the token for the next start of the program: %v %v", st, err)
	}
	asked := b.asked.Load()
	until(t, "it is away", func() bool { return !b.link.Connected("box") })
	stop, _ = run(c, a)
	until(t, "it connects", func() bool { return b.link.Connected("box") })
	if err := stop(); err != nil || b.asked.Load() != asked {
		t.Fatalf("a new start of the program: %v", err)
	}

	// The token is not good any more: it asks again.
	until(t, "it is away", func() bool { return !b.link.Connected("box") })
	sum := hostlink.TokenHash(tokenA)
	b.link.SetToken("box", hex.EncodeToString(sum[:]))
	stop, _ = run(c, a)
	until(t, "it connects with a new token", func() bool { return b.link.Connected("box") })
	if err := stop(); err != nil || b.asked.Load() == asked {
		t.Fatalf("a token that is not good: %v", err)
	}

	// The machine was removed from the list.
	write(t, c.AskFile, "a different key", 0o600)
	if err := os.Remove(c.TokenFile); err != nil {
		t.Fatal(err)
	}
	_, done := run(c, a)
	if err := <-done; !errors.Is(err, hostlink.ErrCannotAsk) {
		t.Fatalf("a removed machine: %v", err)
	}
}

// With a TPM, the token comes a moment after the start of the machine. When it does not
// come, the machine asks.
func TestAMachineWithATPM(t *testing.T) {
	setGoos(t, "linux")
	b, a := newBroker(t, tokenA)
	d := t.TempDir()
	c := config{Name: "box", TokenStore: storeTPM, TokenFile: filepath.Join(d, "token"), AskFile: filepath.Join(d, "ask")}
	write(t, c.AskFile, "the-key", 0o600)
	tpmWait = 10 * time.Second
	stop, _ := run(c, a)
	time.Sleep(30 * time.Millisecond)
	write(t, c.TokenFile+".new", tokenA+"\n", 0o600)
	if err := os.Rename(c.TokenFile+".new", c.TokenFile); err != nil {
		t.Fatal(err)
	}
	until(t, "it connects", func() bool { return b.link.Connected("box") })
	if err := stop(); err != nil || b.asked.Load() != 0 {
		t.Fatalf("%v, %d questions", err, b.asked.Load())
	}
	until(t, "it is away", func() bool { return !b.link.Connected("box") })
	if err := os.Remove(c.TokenFile); err != nil {
		t.Fatal(err)
	}
	tpmWait = 20 * time.Millisecond
	b.allow.Store(true)
	stop, _ = run(c, a)
	until(t, "it connects after a question", func() bool { return b.link.Connected("box") })
	if err := stop(); err != nil {
		t.Fatal(err)
	}
}
