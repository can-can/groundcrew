package broker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/can-can/groundcrew/sandbox/internal/ws"
)

func jwtWith(claims map[string]any) string {
	enc := base64.RawURLEncoding.EncodeToString
	b, _ := json.Marshal(claims)
	return enc([]byte(`{"alg":"none"}`)) + "." + enc(b) + "." + enc([]byte("sig"))
}

// The values of the test sign-ins. They are not real.
const (
	siClaudeLink  = "https://claude.com/cai/oauth/authorize?code=true&client_id=test-client&response_type=code&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback&scope=user%3Ainference&code_challenge=test-challenge&code_challenge_method=S256&state=test-state"
	siClaudeToken = "sk-ant-oat01-TESTtestTESTtestTESTtestTESTtestTESTtestTESTtestTESTtest_-0123456789"
	siOwnerCode   = "owner-code-1234#owner-state-5678"
	siCodexLink   = "https://auth.openai.com/codex/device"
	siCodexCode   = "ABCD-12345"
	siGrokCode    = "WXYZ-6789"
	siGrokLink    = "https://accounts.x.ai/oauth2/device?user_code=" + siGrokCode
)

// siClaudeScreen is the start of `claude setup-token` in a terminal, as the
// real program prints it: cursor moves between the words, and the link as
// the target of a terminal hyperlink with a part of it as the text.
var siClaudeScreen = "\x1b7\x1b[r\x1b8\x1b[?25h\x1b[?25l\x1b[?2004h\x1b[31mWelcome\x1b[9Gto\x1b[12GClaude\x1b[19GCode\x1b[39m\r\r\n\r\r\n" +
	"\x1b[2G\x1b[37m\x1b[2mBrowser\x1b[10Gdidn't\x1b[17Gopen?\x1b[23GUse\x1b[27Gthe\x1b[31Gurl\x1b[35Gbelow\x1b[22m\x1b[39m\r\r\n\r\r\n" +
	"\x1b]8;id=abc;" + siClaudeLink + "\x07\x1b[37m\x1b[2mhttps://claude.com/cai/oauth/authorize?code=true&client_id=test-cl\x1b[22m\x1b[39m\x1b]8;;\x07\r\r\n" +
	"\x1b]8;id=abc;" + siClaudeLink + "\x07\x1b[37m\x1b[2mient&response_type=code\x1b[22m\x1b[39m\x1b]8;;\x07\r\r\n\r\r\n" +
	"\x1b[2GPaste\x1b[8Gcode\x1b[13Ghere\x1b[18Gif\x1b[21Gprompted\x1b[30G>\r\r\n"

const siCodexScreen = "\nWelcome to Codex [v\x1b[90m0.169.1\x1b[0m]\n\x1b[90mOpenAI's command-line coding agent\x1b[0m\n\n" +
	"Follow these steps to sign in with ChatGPT using device code authorization:\n\n" +
	"1. Open this link in your browser and sign in to your account\n   \x1b[94m" + siCodexLink + "\x1b[0m\n\n" +
	"2. Enter this one-time code \x1b[90m(expires in 15 minutes)\x1b[0m\n   \x1b[94m" + siCodexCode + "\x1b[0m\n\n" +
	"\x1b[90mContinue only if you started this login in Codex.\x1b[0m\n"

const siGrokScreen = "\nTo sign in, open this URL in your browser:\n\n  " + siGrokLink + "\n\nConfirm this code in your browser:\n\n  " + siGrokCode + "\n\n" +
	"\x1b[90mOnly continue with a code you requested.\x1b[0m\n\nWaiting for authorization...\n"

// siBoxes is the sandbox service of the sign-in tests: fakeSandboxes plus
// the file download.
type siBoxes struct {
	*fakeSandboxes
	mu          sync.Mutex
	files       map[string][]byte
	downloads   []string
	downloadErr error
	uploadErr   error
}

func (b *siBoxes) UploadFile(ctx context.Context, id, path string, mode os.FileMode, data []byte) error {
	b.mu.Lock()
	err := b.uploadErr
	b.mu.Unlock()
	if err != nil {
		return err
	}
	return b.fakeSandboxes.UploadFile(ctx, id, path, mode, data)
}

func (b *siBoxes) DownloadFile(_ context.Context, id, path string) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.downloads = append(b.downloads, id+" "+path)
	if b.downloadErr != nil {
		return nil, b.downloadErr
	}
	f, ok := b.files[path]
	if !ok {
		return nil, errors.New("execd download: HTTP 404")
	}
	return f, nil
}

func (b *siBoxes) counts() (creates, deletes int) {
	b.fakeSandboxes.mu.Lock()
	defer b.fakeSandboxes.mu.Unlock()
	return len(b.creates), len(b.deletes)
}

// lockedBuf is a log output that more than one goroutine can write.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *lockedBuf) Reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.Reset()
}

type siFix struct {
	t      *testing.T
	s      *SignInService
	boxes  *siBoxes
	logins *LoginService
	seen   *execdSeen
	store  string
	logs   *lockedBuf
}

// newSiFix makes a SignInService whose sandboxes run script as the sign-in
// program. script gets the server side of the execd WebSocket.
func newSiFix(t *testing.T, script func(c *ws.Conn)) *siFix {
	t.Helper()
	f := &siFix{t: t, seen: &execdSeen{gotFrame: make(chan string, 64)}, store: t.TempDir(), logs: &lockedBuf{}}
	log.SetOutput(f.logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	ex := fakeExecd(t, f.seen, script)
	f.boxes = &siBoxes{fakeSandboxes: &fakeSandboxes{endpoint: Endpoint{Addr: strings.TrimPrefix(ex.URL, "http://") + "/proxy/44772", Header: http.Header{"X-Execd-Access-Token": {"etok"}}}}, files: map[string][]byte{}}
	m := NewManager(f.boxes, Config{Image: "img:1", SecretsDir: t.TempDir(), HomeRoot: t.TempDir(), LoginStore: f.store, Instance: "main", EvalSymlinks: noLinks})
	f.logins = NewLoginService(f.store, m.cfg.SecretsDir, []string{wire.ProgramCodex, wire.ProgramGrok})
	f.logins.Now = func() time.Time { return lcNow }
	m.Store = testSecrets(t, m.cfg.SecretsDir)
	f.s = &SignInService{M: m, PageURL: "http://localhost:3200", Logins: f.logins, startPause: time.Millisecond, typePause: time.Millisecond, filePause: time.Millisecond}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		f.s.Stop(ctx)
	})
	return f
}

// wait polls until ok is true.
func (f *siFix) wait(what string, ok func() bool) {
	f.t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	f.t.Fatalf("no %s after 5 seconds", what)
}

// waitEnd waits until the sign-in of prog is closed and gives its error text.
func (f *siFix) waitEnd(prog string) string {
	f.t.Helper()
	var text string
	f.wait("end of the sign-in", func() bool {
		open, e := f.s.Status(prog)
		text = e
		return !open
	})
	return text
}

// oneSandbox checks that one sign-in sandbox was made and deleted.
func (f *siFix) oneSandbox() {
	f.t.Helper()
	if c, d := f.boxes.counts(); c != 1 || d != 1 {
		f.t.Fatalf("creates %d, deletes %d; want 1 and 1", c, d)
	}
	if f.boxes.deletes[0] != "sb-1" {
		f.t.Fatalf("deleted %q", f.boxes.deletes)
	}
}

func siOut(c *ws.Conn, kind byte, s string) {
	_ = c.WriteMessage(ws.BinaryMessage, append([]byte{kind}, s...))
}

func siExit(c *ws.Conn, code int) {
	b, _ := json.Marshal(map[string]any{"type": "exit", "exit_code": code})
	_ = c.WriteMessage(ws.TextMessage, b)
}

// siStdin reads the stdin frames until it has n bytes.
func siStdin(c *ws.Conn, n int) string {
	var got []byte
	for len(got) < n {
		mt, b, err := c.ReadMessage()
		if err != nil {
			break
		}
		if mt == ws.BinaryMessage && len(b) > 0 && b[0] == wire.Stdin {
			got = append(got, b[1:]...)
		}
	}
	return string(got)
}

func TestSignInClaude(t *testing.T) {
	typed := make(chan string, 1)
	f := newSiFix(t, func(c *ws.Conn) {
		// The screen comes in parts that cut the link and the escape codes.
		for s := siClaudeScreen; len(s) > 0; {
			n := min(37, len(s))
			siOut(c, wire.Stdout, s[:n])
			s = s[n:]
		}
		got := siStdin(c, len(siOwnerCode)+1)
		typed <- got
		siOut(c, wire.Stdout, "\x1b[2K\x1b[1A\x1b[32m\xe2\x9c\x93\x1b[39m\x1b[3GLong-lived\x1b[14Gauthentication\x1b[29Gtoken\x1b[35Gcreated\r\r\n\r\r\n\x1b[2G"+siClaudeToken[:40])
		time.Sleep(20 * time.Millisecond) // the token is not complete yet
		siOut(c, wire.Stdout, siClaudeToken[40:])
		siOut(c, wire.Stdout, "\r\r\n\r\r\n\x1b[2GStore\x1b[8Gthis\x1b[13Gtoken\x1b[19Gsecurely.\r\r\n")
		_, _, _ = c.ReadMessage() // the broker hangs up; the program does not have to end
	})
	admin := &Admin{M: f.s.M, SignIn: f.s}
	page := httptest.NewServer(AdminHandler(admin, true))
	defer page.Close()
	post := func(path, body string) (int, string) {
		t.Helper()
		rq, _ := http.NewRequest(http.MethodPost, page.URL+path, strings.NewReader(body))
		rq.Header.Set("X-Broker-Page", "1")
		resp, err := http.DefaultClient.Do(rq)
		must(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	state := func() string {
		t.Helper()
		resp, err := http.Get(page.URL + "/api/state")
		must(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	claude := func(body string) LoginView {
		t.Helper()
		var st struct {
			Logins []LoginView `json:"logins"`
		}
		must(t, json.Unmarshal([]byte(body), &st))
		for _, l := range st.Logins {
			if l.Program == wire.ProgramClaude {
				return l
			}
		}
		t.Fatalf("no claude login in %s", body)
		return LoginView{}
	}

	if l := claude(state()); !l.CanSignIn || l.SigningIn || !l.Device {
		t.Fatalf("before: %+v", l)
	}
	if code, body := post("/api/logins/claude/code", `{"code":"x"}`); code != http.StatusConflict {
		t.Fatalf("code with no sign-in: %d %s", code, body)
	}
	if code, body := post("/api/logins/claude/connect", `{}`); code != http.StatusNoContent {
		t.Fatalf("connect: %d %s", code, body)
	}
	f.wait("link", func() bool { return f.s.WantsCode(wire.ProgramClaude) })
	all := state()
	if l := claude(all); !l.SigningIn || l.SignInLink != siClaudeLink || !l.SignInPaste || l.SignInCode != "" {
		t.Fatalf("open: %+v", l)
	}
	for _, bad := range []string{`{"code":""}`, `{"code":"a b"}`, `{"code":"a\u001b[31m"}`, `{"code":"a\nb"}`, `not json`} {
		if code, body := post("/api/logins/claude/code", bad); code != http.StatusBadRequest {
			t.Fatalf("bad code %s: %d %s", bad, code, body)
		}
	}
	if code, body := post("/api/logins/claude/code", `{"code":" `+siOwnerCode+` "}`); code != http.StatusNoContent {
		t.Fatalf("send code: %d %s", code, body)
	}
	if got := <-typed; got != siOwnerCode+"\r" {
		t.Fatalf("the program got %q", got)
	}
	if e := f.waitEnd(wire.ProgramClaude); e != "" {
		t.Fatalf("sign-in error: %s", e)
	}
	b, err := f.s.M.Store.Read(signInSecret(wire.ProgramClaude))
	must(t, err)
	if string(b) != siClaudeToken+"\n" {
		t.Fatalf("the token in the secret store: %q", b)
	}
	if got := f.s.M.claudeToken(); got != siClaudeToken {
		t.Fatalf("the runs get the token %q", got)
	}
	f.oneSandbox()
	after := state()
	if l := claude(after); l.SigningIn || l.SignInLink != "" || l.SignInPaste || l.SignInError != "" || l.State != "ok" {
		t.Fatalf("after: %+v", l)
	}
	// No secret in a log line or in an answer of the API.
	for name, text := range map[string]string{"log": f.logs.String(), "state while open": all, "state after": after} {
		for _, secret := range []string{siClaudeToken, siClaudeToken[:30], siOwnerCode, "owner-code"} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s has the secret %q:\n%s", name, secret, text)
			}
		}
	}
	if !strings.Contains(f.logs.String(), "sign-in claude: the owner signed in") {
		t.Fatalf("log: %s", f.logs.String())
	}

	// The sandbox: a terminal, the official command, no volume, only the sign-in hosts.
	f.seen.mu.Lock()
	query, cmd := f.seen.query, f.seen.ptyBody["command"]
	f.seen.mu.Unlock()
	if strings.Contains(query, "pty=0") {
		t.Fatalf("claude needs a terminal; query %q", query)
	}
	if !strings.HasSuffix(cmd, "exec claude setup-token") || !strings.Contains(cmd, "export DISABLE_TELEMETRY='1'; ") {
		t.Fatalf("command %q", cmd)
	}
	spec := f.boxes.creates[0]
	if len(spec.Volumes) != 0 || len(spec.Env) != 0 || spec.Image != "img:1" {
		t.Fatalf("spec %+v", spec)
	}
	if spec.Metadata[MetaSignIn] != "claude" || spec.Metadata[MetaInstance] != "main" || spec.Metadata[MetaKey] != key.SignInKey("claude").ID() {
		t.Fatalf("metadata %v", spec.Metadata)
	}
	var hosts []string
	for _, r := range spec.NetworkPolicy.Egress {
		hosts = append(hosts, r.Action+" "+r.Target)
	}
	if spec.NetworkPolicy.DefaultAction != "deny" || strings.Join(hosts, ",") != "allow platform.claude.com,allow api.anthropic.com" {
		t.Fatalf("policy %s %v", spec.NetworkPolicy.DefaultAction, hosts)
	}
}

func TestSignInDevice(t *testing.T) {
	codex, _ := json.Marshal(map[string]any{"OPENAI_API_KEY": nil, "auth_mode": "chatgpt", "last_refresh": lcNow.Format(time.RFC3339),
		"tokens": map[string]any{"id_token": jwtWith(map[string]any{"exp": lcNow.Add(time.Hour).Unix()}), "access_token": jwtWith(map[string]any{"exp": lcNow.Add(240 * time.Hour).Unix()}),
			"refresh_token": "codex-refresh-secret", "account_id": "acct-7"}})
	for _, tc := range []struct {
		prog, screen, link, code, file, command, host string
		login                                         []byte
	}{
		{wire.ProgramCodex, siCodexScreen, siCodexLink, siCodexCode, loginBoxHome + "/.codex/auth.json", "exec codex login --device-auth", "auth.openai.com", codex},
		{wire.ProgramGrok, siGrokScreen, siGrokLink, siGrokCode, loginBoxHome + "/.grok/auth.json", "exec grok login --device-auth", "auth.x.ai", lcGrokLogin(t, nil)},
	} {
		t.Run(tc.prog, func(t *testing.T) {
			approve := make(chan struct{})
			f := newSiFix(t, func(c *ws.Conn) {
				siOut(c, wire.Stdout, tc.screen[:len(tc.screen)/2])
				siOut(c, wire.Stderr, tc.screen[len(tc.screen)/2:])
				<-approve
				siOut(c, wire.Stdout, "Successfully logged in\n")
				siExit(c, 0)
			})
			f.boxes.files[tc.file] = tc.login
			must(t, f.s.Begin(tc.prog))
			f.wait("code", func() bool { c, _ := f.s.DeviceCode(tc.prog); return c != "" })
			if code, link := f.s.DeviceCode(tc.prog); code != tc.code || link != tc.link {
				t.Fatalf("code %q link %q", code, link)
			}
			if f.s.WantsCode(tc.prog) {
				t.Fatal("a device sign-in has no code to paste")
			}
			if err := f.s.SendCode(tc.prog, "abc"); !errors.Is(err, errNoCodeWanted) {
				t.Fatalf("SendCode: %v", err)
			}
			if _, ok := f.logins.Current(tc.prog); ok {
				t.Fatal("a login before the owner approved")
			}
			close(approve)
			if e := f.waitEnd(tc.prog); e != "" {
				t.Fatalf("sign-in error: %s", e)
			}
			// The store has the login file of the program, as the program wrote it.
			stored, err := os.ReadFile(filepath.Join(f.store, tc.prog+".json"))
			must(t, err)
			if !bytes.Equal(stored, tc.login) {
				t.Fatalf("stored login %s", stored)
			}
			if _, ok := f.logins.Current(tc.prog); !ok {
				t.Fatal("the login service has no login after the sign-in")
			}
			if len(f.boxes.downloads) != 1 || f.boxes.downloads[0] != "sb-1 "+tc.file {
				t.Fatalf("downloads %q", f.boxes.downloads)
			}
			f.oneSandbox()
			f.seen.mu.Lock()
			query, cmd := f.seen.query, f.seen.ptyBody["command"]
			f.seen.mu.Unlock()
			if query != "pty=0" || !strings.HasSuffix(cmd, tc.command) {
				t.Fatalf("query %q command %q", query, cmd)
			}
			spec := f.boxes.creates[0]
			if len(spec.Volumes) != 0 || len(spec.NetworkPolicy.Egress) != 1 || spec.NetworkPolicy.Egress[0].Target != tc.host {
				t.Fatalf("spec %+v policy %+v", spec, spec.NetworkPolicy)
			}
			for _, secret := range []string{"codex-refresh-secret", lcGrokRefresh, tc.code} {
				if strings.Contains(f.logs.String(), secret) {
					t.Fatalf("the log has %q:\n%s", secret, f.logs.String())
				}
			}
		})
	}
}

func TestSignInProgramFails(t *testing.T) {
	f := newSiFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, siCodexScreen)
		siOut(c, wire.Stderr, "\x1b[31mError logging in with device code: device auth failed with token abcdefghijklmnopqrstuvwxyz0123456789\x1b[0m\n")
		siExit(c, 1)
	})
	must(t, f.s.Begin(wire.ProgramCodex))
	e := f.waitEnd(wire.ProgramCodex)
	if e != "the program ended with exit code 1: Error logging in with device code: device auth failed with token [hidden]" {
		t.Fatalf("error %q", e)
	}
	if len(f.boxes.downloads) != 0 {
		t.Fatalf("downloads %q", f.boxes.downloads)
	}
	f.oneSandbox()
	// A new sign-in clears the error.
	must(t, f.s.Begin(wire.ProgramCodex))
	if open, e := f.s.Status(wire.ProgramCodex); !open || e != "" {
		t.Fatalf("open %v error %q", open, e)
	}
}

func TestSignInBadLoginFile(t *testing.T) {
	f := newSiFix(t, func(c *ws.Conn) { siExit(c, 0) })
	f.boxes.files[loginBoxHome+"/.codex/auth.json"] = []byte(`{"tokens":{}}`)
	must(t, f.s.Begin(wire.ProgramCodex))
	if e := f.waitEnd(wire.ProgramCodex); !strings.HasPrefix(e, "the login was not saved: ") {
		t.Fatalf("error %q", e)
	}
	if _, err := os.Stat(filepath.Join(f.store, "codex.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a login file in the store: %v", err)
	}
	f.oneSandbox()
}

func TestSignInClaudeEndsWithNoToken(t *testing.T) {
	f := newSiFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, siClaudeScreen)
		siStdin(c, 4)
		siOut(c, wire.Stdout, "\x1b[31mOAuth\x1b[7Gerror\r\r\n")
		siExit(c, 1)
	})
	must(t, f.s.Begin(wire.ProgramClaude))
	f.wait("link", func() bool { return f.s.WantsCode(wire.ProgramClaude) })
	must(t, f.s.SendCode(wire.ProgramClaude, "bad"))
	if e := f.waitEnd(wire.ProgramClaude); e != "the program gave no token; the service did not accept the code" {
		t.Fatalf("error %q", e)
	}
	if _, err := f.s.M.Store.Read(signInSecret(wire.ProgramClaude)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a token in the secret store: %v", err)
	}
	f.oneSandbox()
}

// The real program stays open after a code that the service refused, and
// shows an error. The sign-in then ends with that error.
func TestSignInClaudeCodeRefused(t *testing.T) {
	f := newSiFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, siClaudeScreen)
		siStdin(c, len("wrong#code")+1)
		siOut(c, wire.Stdout, "\x1b[2G**********\r\r\n\x1b[3G\x1b[31mOAuth\x1b[9Gerror:\x1b[16GThat\x1b[21Gcode\x1b[26Gwasn't\x1b[33Gaccepted.\x1b[43GSign\x1b[48Gin")
		siOut(c, wire.Stdout, "\x1b[51Gagain.\x1b[39m\x1b[59GPress\x1b[65GEnter\x1b[71Gto\x1b[74Gretry.\r\r\n")
		_, _, _ = c.ReadMessage() // the program waits for the Enter key
	})
	must(t, f.s.Begin(wire.ProgramClaude))
	f.wait("link", func() bool { return f.s.WantsCode(wire.ProgramClaude) })
	must(t, f.s.SendCode(wire.ProgramClaude, "wrong#code"))
	if e := f.waitEnd(wire.ProgramClaude); e != "the service did not accept the code: That code wasn't accepted. Sign in again" {
		t.Fatalf("error %q", e)
	}
	if strings.Contains(f.logs.String(), "wrong#code") {
		t.Fatalf("the log has the code:\n%s", f.logs.String())
	}
	f.oneSandbox()
}

func TestSignInCancel(t *testing.T) {
	f := newSiFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, siCodexScreen)
		_, _, _ = c.ReadMessage() // waits for the owner
	})
	must(t, f.s.Begin(wire.ProgramCodex))
	f.wait("code", func() bool { c, _ := f.s.DeviceCode(wire.ProgramCodex); return c != "" })
	if c, d := f.boxes.counts(); c != 1 || d != 0 {
		t.Fatalf("while open: creates %d deletes %d", c, d)
	}
	// Cancel returns when the sandbox is deleted.
	f.s.Cancel(context.Background(), wire.ProgramCodex)
	f.oneSandbox()
	if open, e := f.s.Status(wire.ProgramCodex); open || e != "" {
		t.Fatalf("after cancel: open %v error %q", open, e)
	}
	if code, link := f.s.DeviceCode(wire.ProgramCodex); code != "" || link != "" {
		t.Fatalf("after cancel: code %q link %q", code, link)
	}
	f.s.Cancel(context.Background(), wire.ProgramCodex) // no sign-in: does nothing
	if _, d := f.boxes.counts(); d != 1 {
		t.Fatalf("deletes %d", d)
	}
}

func TestSignInTimeLimit(t *testing.T) {
	f := newSiFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, siCodexScreen)
		_, _, _ = c.ReadMessage()
	})
	f.s.Timeout = 150 * time.Millisecond
	must(t, f.s.Begin(wire.ProgramCodex))
	if e := f.waitEnd(wire.ProgramCodex); e != "the sign-in took more than 15 minutes" {
		t.Fatalf("error %q", e)
	}
	f.oneSandbox()
}

func TestSignInSecondBegin(t *testing.T) {
	f := newSiFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, siCodexScreen)
		_, _, _ = c.ReadMessage()
	})
	must(t, f.s.Begin(wire.ProgramCodex))
	must(t, f.s.Begin(wire.ProgramCodex)) // during the create of the sandbox
	f.wait("code", func() bool { c, _ := f.s.DeviceCode(wire.ProgramCodex); return c != "" })
	must(t, f.s.Begin(wire.ProgramCodex))
	if code, _ := f.s.DeviceCode(wire.ProgramCodex); code != siCodexCode {
		t.Fatalf("the open sign-in lost its code: %q", code)
	}
	if c, d := f.boxes.counts(); c != 1 || d != 0 {
		t.Fatalf("creates %d deletes %d; the second Begin must not make a sandbox", c, d)
	}
	// Stop (the broker stops) deletes the sandbox.
	f.s.Stop(context.Background())
	f.oneSandbox()
}

func TestSignInCan(t *testing.T) {
	f := newSiFix(t, func(*ws.Conn) {})
	for prog, want := range map[string]bool{wire.ProgramClaude: true, wire.ProgramCodex: true, wire.ProgramGrok: true, wire.ProgramAgy: true, "other": false} {
		if got := f.s.Can(prog); got != want {
			t.Errorf("Can(%s) = %v", prog, got)
		}
		if got := f.s.UsesDevice(prog); got != want {
			t.Errorf("UsesDevice(%s) = %v", prog, got)
		}
	}
	if err := f.s.Begin("other"); !errors.Is(err, errNone) {
		t.Fatalf("Begin(other): %v", err)
	}
	// With no login service only Claude can sign in.
	f.s.Logins = nil
	if !f.s.Can(wire.ProgramClaude) || f.s.Can(wire.ProgramCodex) || f.s.Can(wire.ProgramGrok) {
		t.Fatal("with no login service only claude can sign in")
	}
	var none *SignInService
	if open, e := none.Status("claude"); none.Can("claude") || none.WantsCode("claude") || open || e != "" {
		t.Fatal("a nil service must do nothing")
	}
	none.Stop(context.Background())
	if c, _ := f.boxes.counts(); c != 0 {
		t.Fatalf("creates %d", c)
	}
}

func TestSignInSandboxStartFails(t *testing.T) {
	f := newSiFix(t, func(*ws.Conn) {})
	f.s.M.sb = failCreate{f.boxes}
	must(t, f.s.Begin(wire.ProgramClaude))
	if e := f.waitEnd(wire.ProgramClaude); e != "the sign-in sandbox did not start: no room" {
		t.Fatalf("error %q", e)
	}
}

type failCreate struct{ Sandboxes }

func (failCreate) Create(context.Context, CreateSpec) (string, error) {
	return "", errors.New("no room")
}

// A sign-in sandbox of a broker that stopped: the next broker does not adopt
// it, and DeleteSignInSandboxes deletes it. Other sandboxes stay.
func TestDeleteSignInSandboxes(t *testing.T) {
	f := newSiFix(t, func(*ws.Conn) {})
	m := f.s.M
	box := func(id, instance, state string) SandboxInfo {
		k := key.SignInKey("codex")
		kj, _ := json.Marshal(k)
		meta := map[string]string{MetaKey: k.ID(), MetaInstance: instance, MetaSignIn: "codex"}
		PutMeta(meta, MetaKeyJSON, kj)
		return SandboxInfo{ID: id, State: state, Metadata: meta}
	}
	kj, _ := json.Marshal(testKey)
	task := map[string]string{MetaKey: testKey.ID(), MetaInstance: "main"}
	PutMeta(task, MetaKeyJSON, kj)
	PutMeta(task, MetaMounts, []byte("[]"))
	f.boxes.list = []SandboxInfo{box("si-old", "main", "Running"), box("si-open", "main", "Running"), box("si-smoke", "smoke", "Running"),
		box("si-gone", "main", "Terminating"), {ID: "task-1", State: "Running", Metadata: task}, {ID: "foreign", State: "Running"}}

	must(t, m.Rebuild(context.Background()))
	if len(m.keys) != 1 || m.keys[testKey.ID()] == nil {
		t.Fatalf("Rebuild must adopt only the task sandbox; keys %v", m.keys)
	}
	must(t, m.DeleteSignInSandboxes(context.Background(), func(id string) bool { return id == "si-open" }))
	if got := strings.Join(f.boxes.deletes, ","); got != "si-old" {
		t.Fatalf("deleted %q", got)
	}
	// At the start of the broker no sign-in is open: all of this instance go.
	f.boxes.deletes = nil
	must(t, m.DeleteSignInSandboxes(context.Background(), nil))
	if got := strings.Join(f.boxes.deletes, ","); got != "si-old,si-open" {
		t.Fatalf("deleted %q", got)
	}
	// The sweep of the service keeps the sandbox of an open sign-in.
	f.boxes.deletes = nil
	f.s.open = map[string]*signIn{"codex": {prog: "codex", sandbox: "si-open", cancel: func() {}, done: make(chan struct{})}}
	f.s.Sweep(context.Background())
	if got := strings.Join(f.boxes.deletes, ","); got != "si-old" {
		t.Fatalf("the sweep deleted %q", got)
	}
	close(f.s.open["codex"].done)
	f.s.open = nil
}

func TestSignInKeyIsNoRunKey(t *testing.T) {
	k := key.SignInKey("claude")
	if k.Validate() == nil || k.ValidateStored() == nil {
		t.Fatal("a run or a stored sandbox must not use the sign-in key")
	}
	m, _ := newTestManager(t, &fakeSandboxes{})
	if _, err := m.StartRun(context.Background(), wire.RunRequest{Key: k, Cwd: "/work/ws/a", Program: "claude"}); err == nil {
		t.Fatal("StartRun took the sign-in key")
	}
}

func TestSignInOutput(t *testing.T) {
	out := func(prog string, parts ...string) *signInOutput {
		o := &signInOutput{prog: prog, hosts: signInPrograms[prog].LinkHosts}
		for _, p := range parts {
			o.add([]byte(p))
		}
		return o
	}
	// The link of a terminal hyperlink is complete, the text of it is not.
	if o := out("claude", siClaudeScreen); o.link != siClaudeLink || o.code != "" {
		t.Fatalf("claude: link %q code %q", o.link, o.code)
	}
	// A hyperlink that ends with ESC \ and plain text with no hyperlink.
	if o := out("claude", "\x1b]8;;"+siClaudeLink+"\x1b\\link\x1b]8;;\x1b\\\n"); o.link != siClaudeLink {
		t.Fatalf("ST end: %q", o.link)
	}
	if o := out("claude", "open "+siClaudeLink+"\r\n"); o.link != siClaudeLink {
		t.Fatalf("plain: %q", o.link)
	}
	// A link that is not complete is not taken.
	o := out("codex", "open https://auth.openai.com/codex/dev")
	if o.link != "" {
		t.Fatalf("cut link taken: %q", o.link)
	}
	o.add([]byte("ice\ncode:\n  ABCD-12"))
	if o.link != siCodexLink || o.code != "" {
		t.Fatalf("link %q code %q", o.link, o.code)
	}
	o.add([]byte("345\n"))
	if o.code != siCodexCode {
		t.Fatalf("code %q", o.code)
	}
	// A link to another host never goes to the page.
	for _, bad := range []string{"https://evil.example/codex/device", "http://auth.openai.com/codex/device", "https://auth.openai.com.evil.example/x",
		"https://auth.openai.com@evil.example/x", "https://auth.openai.com:8443/x", "javascript:alert(1)"} {
		if o := out("codex", "open "+bad+" now\n  ABCD-12345\n"); o.link != "" || o.code != "" {
			t.Fatalf("%s: link %q code %q", bad, o.link, o.code)
		}
	}
	if o := out("grok", siGrokScreen); o.link != siGrokLink || o.code != siGrokCode {
		t.Fatalf("grok: link %q code %q", o.link, o.code)
	}

	// The token: only when it is complete, also after cursor moves.
	if tok := out("claude", "\x1b[2G"+siClaudeToken).token(); tok != "" {
		t.Fatalf("a token that can be cut was taken: %q", tok)
	}
	if tok := out("claude", "Your\x1b[6Gtoken:\r\r\n\x1b[2G\x1b[1m"+siClaudeToken[:50], siClaudeToken[50:]+"\x1b[22m\r\r\n").token(); tok != siClaudeToken {
		t.Fatalf("token %q", tok)
	}
	if tok := out("claude", "sk-ant-api03-notanoauthtokennotanoauthtokennotanoauthtoken\n").token(); tok != "" {
		t.Fatalf("not an OAuth token: %q", tok)
	}

	// The tail for an error text has no secret and no escape code.
	if got := out("codex", "line one\n\x1b[31mError: bad thing \x07 "+siClaudeToken+"\x1b[0m.\n\n").tail(); got != "Error: bad thing  [hidden]" {
		t.Fatalf("tail %q", got)
	}
	if got := out("codex").tail(); got != "" {
		t.Fatalf("empty tail %q", got)
	}
	// Much output: the broker keeps a bounded part.
	big := out("codex", siCodexScreen)
	for range 40 {
		big.add(bytes.Repeat([]byte("x"), 64<<10))
	}
	if len(big.raw) > maxSignInOutput || big.link != siCodexLink || big.code != siCodexCode {
		t.Fatalf("raw %d link %q code %q", len(big.raw), big.link, big.code)
	}
}

func TestSignInNetworkPolicy(t *testing.T) {
	for prog, want := range map[string]string{"claude": "platform.claude.com,api.anthropic.com", "codex": "auth.openai.com", "grok": "auth.x.ai", "agy": "accounts.google.com,oauth2.googleapis.com,www.googleapis.com,cloudcode-pa.googleapis.com,antigravity.google", "other": ""} {
		p := SignInNetworkPolicy(prog)
		var hosts []string
		for _, r := range p.Egress {
			if r.Action != "allow" || len(r.Ports) != 0 {
				t.Fatalf("%s: rule %+v", prog, r)
			}
			hosts = append(hosts, r.Target)
		}
		if p.DefaultAction != "deny" || strings.Join(hosts, ",") != want {
			t.Fatalf("%s: %s %v", prog, p.DefaultAction, hosts)
		}
		// No GitHub, no package host, no relay.
		if _, err := createBody(CreateSpec{Image: "i", NetworkPolicy: p}, "tok"); err != nil {
			t.Fatalf("%s: %v", prog, err)
		}
	}
}

func TestClientDownloadFile(t *testing.T) {
	var gotPath, gotToken string
	big := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/endpoints/44772"):
			_, _ = w.Write([]byte(`{"endpoint":"` + strings.TrimPrefix("http://"+r.Host, "http://") + `/proxy/44772"}`))
		case r.URL.Path == "/proxy/44772/files/download":
			gotPath, gotToken = r.URL.Query().Get("path"), r.Header.Get(execdTokenHeader)
			switch {
			case gotPath == "/missing":
				http.Error(w, `{"code":"FILE_NOT_FOUND","message":"secret-part-of-file"}`, http.StatusNotFound)
			case big:
				_, _ = w.Write(bytes.Repeat([]byte("x"), maxDownload+1))
			default:
				_, _ = w.Write([]byte(`{"a":1}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL+"/v1", "k3y")
	c.tokens["sb-1"] = "etok"
	b, err := c.DownloadFile(context.Background(), "sb-1", "/home/sandbox/.codex/auth.json")
	must(t, err)
	if string(b) != `{"a":1}` || gotPath != "/home/sandbox/.codex/auth.json" || gotToken != "etok" {
		t.Fatalf("data %q path %q token %q", b, gotPath, gotToken)
	}
	if _, err := c.DownloadFile(context.Background(), "sb-1", "/missing"); err == nil || strings.Contains(err.Error(), "secret-part") {
		t.Fatalf("missing file: %v", err)
	}
	big = true
	if _, err := c.DownloadFile(context.Background(), "sb-1", "/big"); err == nil {
		t.Fatal("a file over the limit must be an error")
	}
}

// Antigravity has no sign-in command. The program shows a menu, then a link,
// and takes a code; then it writes its login file and stays open. The broker
// chooses the first menu item, types the code, and takes the file.
func TestSignInAgy(t *testing.T) {
	const link = "https://accounts.google.com/o/oauth2/auth?client_id=x&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback"
	gotMenu, gotCode := make(chan string, 1), make(chan string, 1)
	f := newSiFix(t, func(c *ws.Conn) {
		siOut(c, wire.Stdout, "\x1b[2J Welcome to the Antigravity CLI. You are currently not signed in.\r\n Select login method:\r\n > 1. Google OAuth\r\n")
		gotMenu <- siStdin(c, 1)
		siOut(c, wire.Stdout, " Your browser should open automatically. If not:\r\n "+link+"\r\n paste the authorization code below:\r\n")
		gotCode <- siStdin(c, 5)
		_, _, _ = c.ReadMessage() // the program stays open
	})
	signed := make(chan string, 1)
	f.s.SignedIn = func(p string) { signed <- p }
	must(t, f.s.Begin(wire.ProgramAgy))
	f.wait("link", func() bool { return f.s.WantsCode(wire.ProgramAgy) })
	if _, l := f.s.DeviceCode(wire.ProgramAgy); l != link {
		t.Fatalf("link %q", l)
	}
	if got := <-gotMenu; got != "\r" {
		t.Fatalf("the menu got %q", got)
	}
	must(t, f.s.SendCode(wire.ProgramAgy, "4/ab"))
	if got := <-gotCode; got != "4/ab\r" {
		t.Fatalf("the program got %q", got)
	}
	// No file yet: the sign-in stays open.
	time.Sleep(20 * time.Millisecond)
	if open, _ := f.s.Status(wire.ProgramAgy); !open {
		t.Fatal("the sign-in ended before the login file")
	}
	login := []byte(`{"token":{"refresh_token":"agy-refresh-secret"}}`)
	f.boxes.mu.Lock()
	f.boxes.files[loginBoxHome+"/"+agyAuthRel] = login
	f.boxes.mu.Unlock()
	if e := f.waitEnd(wire.ProgramAgy); e != "" {
		t.Fatalf("error %q", e)
	}
	got, err := f.s.M.Store.Read(signInSecret(wire.ProgramAgy))
	if err != nil || string(got) != string(login) {
		t.Fatalf("the store: %q %v", got, err)
	}
	if p := <-signed; p != wire.ProgramAgy {
		t.Fatalf("SignedIn got %q", p)
	}
	// A run of Antigravity now finds the login.
	if b, err := f.s.M.readLogin(loginSpecs[wire.ProgramAgy]); err != nil || string(b) != string(login) {
		t.Fatalf("readLogin: %q %v", b, err)
	}
	if strings.Contains(f.logs.String(), "agy-refresh-secret") || strings.Contains(f.logs.String(), "4/ab") {
		t.Fatal("a secret is in the log")
	}
	f.oneSandbox()
}
