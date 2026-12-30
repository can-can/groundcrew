package broker

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
)

func TestTheHostsCertificateIsMadeOneTime(t *testing.T) {
	sec, dir := t.TempDir(), filepath.Join(t.TempDir(), "hosts")
	old, oldKey := filepath.Join(sec, "hosts_cert.pem"), filepath.Join(sec, "hosts_key.pem")
	load := func() (string, *x509.Certificate) {
		t.Helper()
		c, err := loadHostsCert(old, oldKey, dir, nil)
		must(t, err)
		leaf, err := x509.ParseCertificate(c.Certificate[0])
		must(t, err)
		sha, _ := CertPins(c.Certificate[0])
		return sha, leaf
	}
	first, leaf := load()
	if k, ok := leaf.PublicKey.(*ecdsa.PublicKey); !ok || k.Curve != elliptic.P256() {
		t.Fatalf("%T", leaf.PublicKey)
	}
	if y := time.Until(leaf.NotAfter).Hours() / 24; y < 3640 || y > 3660 || leaf.NotBefore.After(time.Now()) {
		t.Fatalf("good from %s to %s", leaf.NotBefore, leaf.NotAfter)
	}
	fi, err := os.Stat(filepath.Join(dir, "hosts_key.pem"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v %v", fi, err)
	}
	if again, _ := load(); again != first {
		t.Fatal("a second certificate")
	}

	// The files of scripts/add-mac.sh win.
	other := t.TempDir()
	if _, err := loadHostsCert(old, oldKey, other, nil); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{"hosts_cert.pem": old, "hosts_key.pem": oldKey} {
		b, err := os.ReadFile(filepath.Join(other, from))
		must(t, err)
		must(t, os.WriteFile(to, b, 0o600))
	}
	logs := captureLog(t)
	if sha, _ := load(); sha == first {
		t.Fatal("the certificate of the secrets folder is not used")
	}
	if !strings.Contains(logs.String(), "must join again") {
		t.Fatalf("log: %s", logs)
	}

	// A certificate with no key is a fault: the Macs know this certificate.
	must(t, os.Remove(oldKey))
	if _, err := loadHostsCert(old, oldKey, dir, nil); err == nil {
		t.Fatal("no error for a certificate with no key")
	}
}

func TestCertPins(t *testing.T) {
	c, err := loadHostsCert("", "", t.TempDir(), nil)
	must(t, err)
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	must(t, err)
	spki, err := x509.MarshalPKIXPublicKey(leaf.PublicKey)
	must(t, err)
	a, b := sha256.Sum256(c.Certificate[0]), sha256.Sum256(spki)
	if x, y := CertPins(c.Certificate[0]); x != hex.EncodeToString(a[:]) || y != base64.StdEncoding.EncodeToString(b[:]) {
		t.Fatalf("%s %s", x, y)
	}
	if x, y := CertPins([]byte("no certificate")); x != "" || y != "" {
		t.Fatalf("%q %q", x, y)
	}
}

// clock is a time that a test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.t = c.t.Add(d) }

func TestJoinCodes(t *testing.T) {
	c := &clock{t: time.Now()}
	codes := &JoinCodes{Now: c.now}
	form := regexp.MustCompile(`^[23456789ABCDEFGHJKMNPQRSTUVWXYZ]{4}-[23456789ABCDEFGHJKMNPQRSTUVWXYZ]{4}$`)
	code, until := codes.New("mini")
	if !form.MatchString(code) || !until.Equal(c.now().Add(30*time.Minute)) || !codes.Open() {
		t.Fatalf("until %s", until)
	}
	if name, ok := codes.Use(strings.ToLower(code), ""); !ok || name != "mini" {
		t.Fatalf("%q %t", name, ok)
	}
	if _, ok := codes.Use(code, ""); ok || codes.Open() {
		t.Fatal("the code works two times")
	}

	// One code for each Mac: a new one ends the one before.
	old, _ := codes.New("mini")
	code, _ = codes.New("mini")
	air, _ := codes.New("air")
	if _, ok := codes.Use(old, ""); ok {
		t.Fatal("the code before is good")
	}
	codes.End("air")
	if _, ok := codes.Use(air, ""); ok {
		t.Fatal("an ended code is good")
	}
	c.add(30*time.Minute - time.Second)
	if name, ok := codes.Use(code, ""); !ok || name != "mini" {
		t.Fatal("refused before its end")
	}
	code, _ = codes.New("mini")
	c.add(30 * time.Minute)
	if _, ok := codes.Use(code, ""); ok || codes.Open() {
		t.Fatal("the code is good after its end")
	}
}

func TestTenBadCodesEndTheOpenCodes(t *testing.T) {
	logs := captureLog(t)
	c := &clock{t: time.Now()}
	codes := &JoinCodes{Now: c.now}
	bad := func(n int) {
		for range n {
			if _, ok := codes.Use("2222-2222", "192.0.2.9:5"); ok {
				t.Fatal("a bad code is good")
			}
		}
	}
	mini, _ := codes.New("mini")
	bad(9)
	c.add(10*time.Minute + time.Second) // the 9 are too old to count
	bad(9)
	if _, ok := codes.Use(mini, ""); !ok {
		t.Fatal("9 bad codes ended the open code")
	}
	mini, _ = codes.New("mini")
	air, _ := codes.New("air")
	bad(1)
	for _, code := range []string{mini, air} {
		if _, ok := codes.Use(code, ""); ok || codes.Open() {
			t.Fatal("a code is good after 10 bad codes")
		}
	}
	// Each of the two times has the first bad code in the log, and the end.
	if n, m := strings.Count(logs.String(), "192.0.2.9"), strings.Count(logs.String(), "all open join codes end"); n != 2 || m != 1 {
		t.Fatalf("%d first ones, %d ends: %s", n, m, logs)
	}
	// A new code is good again.
	mini, _ = codes.New("mini")
	if _, ok := codes.Use(mini, ""); !ok {
		t.Fatal("a new code is refused")
	}
}

// A stranger who sends many bad codes cannot fill the log.
func TestManyBadCodesGiveTwoLogLines(t *testing.T) {
	logs := captureLog(t)
	c := &clock{t: time.Now()}
	codes := &JoinCodes{Now: c.now}
	for range 1000 {
		codes.Use("2222-2222", "192.0.2.9:5")
	}
	// The end of the codes is in the log when there was one.
	codes.New("mini")
	for range 1000 {
		codes.Use("2222-2222", "192.0.2.9:5")
	}
	if n := strings.Count(logs.String(), "\n"); n != 2 || codes.Open() {
		t.Fatalf("%d lines: %s", n, logs)
	}
	c.add(joinFailWindow)
	codes.Use("2222-2222", "192.0.2.9:5")
	if n := strings.Count(logs.String(), "\n"); n != 3 {
		t.Fatalf("%d lines after the time window: %s", n, logs)
	}
}

const testInstall = "#!/bin/bash\necho install\n"

// joinFix is a MacJoin with its own listener and the page.
type joinFix struct {
	*macFix
	t      *testing.T
	j      *MacJoin
	c      *clock
	page   *httptest.Server
	cookie *http.Cookie
	hc     *http.Client // it accepts each certificate
}

func newJoinFix(t *testing.T, env []MacSettings, file string) *joinFix {
	t.Helper()
	f := &joinFix{macFix: newMacFix(t, env, file), t: t, c: &clock{t: time.Now()}}
	files := t.TempDir()
	script, err := os.ReadFile("../../../macos/join.sh")
	must(t, err)
	must(t, os.WriteFile(filepath.Join(files, "join.sh"), script, 0o644))
	must(t, os.WriteFile(filepath.Join(files, "install-host-agent.sh"), []byte(testInstall), 0o644))
	must(t, os.WriteFile(filepath.Join(files, "gc-host"), bytes.Repeat([]byte("p"), 100_000), 0o755))
	f.j = &MacJoin{Macs: f.s, Listen: "127.0.0.1:0", Port: 8093, CertDir: filepath.Join(t.TempDir(), "hosts"), Files: files,
		Addresses: func() []string { return []string{"192.0.2.20", "192.0.2.21"} }, Now: f.c.now, Every: 5 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	f.j.Start(ctx)
	t.Cleanup(func() {
		cancel()
		waitUntil(t, "the listener closes with the broker", func() bool { return f.j.addr() == "" })
	})
	m, _ := newTestManager(t, &fakeSandboxes{})
	a := &Admin{M: m, Pool: f.s.Pool, MacJoin: f.j}
	f.page = httptest.NewServer(AdminHandler(a, false))
	f.cookie = &http.Cookie{Name: adminCookie, Value: a.Sessions.New("Test browser", adminSession)}
	t.Cleanup(f.page.Close)
	f.hc = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	t.Cleanup(f.hc.CloseIdleConnections)
	return f
}

// api sends a request of the page and gives the status and the answer.
func (f *joinFix) api(method, path, body string) (int, map[string]string) {
	f.t.Helper()
	rq, _ := http.NewRequest(method, f.page.URL+path, strings.NewReader(body))
	rq.AddCookie(f.cookie)
	rq.Header.Set("X-Broker-Page", "1")
	resp, err := http.DefaultClient.Do(rq)
	must(f.t, err)
	defer resp.Body.Close()
	v := map[string]string{}
	if b, _ := io.ReadAll(resp.Body); len(b) > 0 {
		must(f.t, json.Unmarshal(b, &v))
	}
	return resp.StatusCode, v
}

var commandRe = regexp.MustCompile(`^curl -q --noproxy '\*' -fsSk --pinnedpubkey 'sha256//([A-Za-z0-9+/]{43}=)' https://([^/ ]+)/join\.sh \| bash -s -- ([0-9A-Z]{4}-[0-9A-Z]{4})$`)

// code asks for a join command and gives the code of it. path is "" for a new
// Mac.
func (f *joinFix) code(name, address string) string {
	f.t.Helper()
	status, v := f.api("POST", "/api/macs", fmt.Sprintf(`{"name":%q,"agents":["Leo"],"address":%q}`, name, address))
	if status == http.StatusConflict {
		status, v = f.api("POST", "/api/macs/"+name+"/code", "")
	}
	m := commandRe.FindStringSubmatch(v["command"])
	if status != 200 || m == nil || v["name"] != name {
		f.t.Fatalf("%d %v", status, v)
	}
	return m[3]
}

// mac sends a request to the listener for the Macs.
func (f *joinFix) mac(method, path, body string) (int, string) {
	f.t.Helper()
	rq, _ := http.NewRequest(method, "https://"+f.j.addr()+path, strings.NewReader(body))
	resp, err := f.hc.Do(rq)
	must(f.t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

type joinAnswer struct {
	Name  string `json:"name"`
	Token string `json:"token"`
	Cert  string `json:"cert_sha256"`
}

func (f *joinFix) join(code string) joinAnswer {
	f.t.Helper()
	status, body := f.mac("POST", "/v1/join", `{"code":"`+code+`"}`)
	var v joinAnswer
	if status != 200 || json.Unmarshal([]byte(body), &v) != nil || len(v.Token) != 64 {
		f.t.Fatalf("join: %d", status)
	}
	return v
}

// agent connects a real host agent with the answer of a join.
func (f *joinFix) agent(v joinAnswer) (stop func()) {
	f.t.Helper()
	stop, _ = startHostAgentAt(f.t, f.s.Link, f.j.addr(), v.Cert, v.Name, v.Token)
	return stop
}

// The port for the Macs is open only while there is a Mac or an open code.
func TestTheListenerIsOpenOnlyWhenItIsNecessary(t *testing.T) {
	f := newJoinFix(t, nil, "")
	open := func(want bool, what string) {
		t.Helper()
		waitUntil(t, what, func() bool { return (f.j.addr() != "") == want })
		time.Sleep(20 * time.Millisecond) // some more looks of the loop change nothing
		if (f.j.addr() != "") != want {
			t.Fatal(what)
		}
	}
	open(false, "closed with no Mac and no code")
	f.code("air", "")
	addr := f.j.addr()
	open(true, "open with the first code")
	if c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12}); err == nil {
		c.Close()
		t.Fatal("the port accepts TLS 1.2")
	}
	f.c.add(31 * time.Minute)
	open(false, "closed when the code ends with no Mac")
	if c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true}); err == nil {
		c.Close()
		t.Fatal("the closed port answers")
	}
	f.join(f.code("air", ""))
	f.c.add(31 * time.Minute)
	open(true, "open with a Mac that joined")
	if status, v := f.api("DELETE", "/api/macs/air", ""); status != 204 {
		t.Fatalf("%d %v", status, v)
	}
	open(false, "closed after the last Mac is removed")
	// The end of the codes after 10 bad ones closes it also, and the caller
	// gets its answer first.
	f.code("air", "")
	for range 10 {
		if status, _ := f.mac("POST", "/v1/join", `{"code":"2222-2222"}`); status != 403 {
			t.Fatalf("%d", status)
		}
	}
	open(false, "closed after 10 bad codes")
}

// With Macs of .env, the port is open from the start, with the certificate of
// the secrets folder.
func TestTheListenerOfTheMacsOfTheEnvironment(t *testing.T) {
	old := t.TempDir()
	_, err := loadHostsCert("", "", old, nil)
	must(t, err)
	f := newMacFix(t, envMacs, "")
	j := &MacJoin{Macs: f.s, Listen: "127.0.0.1:0", CertFile: filepath.Join(old, "hosts_cert.pem"), KeyFile: filepath.Join(old, "hosts_key.pem"), CertDir: filepath.Join(t.TempDir(), "hosts")}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	j.Start(ctx)
	c, err := loadHostsCert("", "", old, nil)
	must(t, err)
	sha, _ := CertPins(c.Certificate[0])
	startHostAgentAt(t, f.s.Link, j.addr(), sha, "mini", "env-mini")
	if _, err := os.Stat(j.CertDir); !os.IsNotExist(err) {
		t.Fatalf("the broker made a certificate: %v", err)
	}
}

func TestAMacJoinsWithOneCommand(t *testing.T) {
	logs := captureLog(t)
	file := filepath.Join(t.TempDir(), "macs.json")
	f := newJoinFix(t, nil, file)
	status, v := f.api("POST", "/api/macs", `{"name":"air","agents":["Leo"," Max "],"address":"docker-host.local"}`)
	m := commandRe.FindStringSubmatch(v["command"])
	if status != 200 || m == nil || m[2] != "docker-host.local:8093" || v["name"] != "air" || v["address"] != "docker-host.local" {
		t.Fatalf("%d %v", status, v)
	}
	if until, err := time.Parse(time.RFC3339Nano, v["until"]); err != nil || !until.Equal(f.c.now().Add(30*time.Minute)) {
		t.Fatalf("until %q", v["until"])
	}
	c, err := loadHostsCert("", "", f.j.CertDir, nil)
	must(t, err)
	sha, pin := CertPins(c.Certificate[0])
	if m[1] != pin {
		t.Fatalf("pin %s", m[1])
	}

	// The files that the Mac gets with no token have the address that the Mac
	// used, and no code.
	code := m[3]
	status, script := f.mac("GET", "/join.sh", "")
	for _, want := range []string{"address='" + f.j.addr() + "'\n", "pin='" + pin + "'\n", "cert='" + sha + "'\n"} {
		if !strings.Contains(script, want) {
			t.Errorf("join.sh has no line %q", want)
		}
	}
	if status != 200 || strings.Contains(script, code) || strings.Contains(script, "__") {
		t.Fatalf("join.sh: %d", status)
	}
	if status, b := f.mac("GET", "/v1/join/install.sh", ""); status != 200 || b != testInstall {
		t.Fatalf("%d %q", status, b)
	}
	if status, b := f.mac("GET", "/v1/join/gc-host", ""); status != 200 || len(b) != 100_000 {
		t.Fatalf("%d, %d bytes", status, len(b))
	}
	for _, path := range []string{"/", "/v1/join", "/v1/join/join.sh", "/v1/join/../../etc/passwd", "/gc-test"} {
		if status, _ := f.mac("GET", path, ""); status == 200 {
			t.Errorf("GET %s: 200", path)
		}
	}
	if status, _ := f.mac("GET", hostlink.ControlPath+"?name=air", ""); status != 401 {
		t.Fatalf("the control connection with no token: %d", status)
	}

	a := f.join(code)
	if a.Name != "air" || a.Cert != sha {
		t.Fatalf("%s %s", a.Name, a.Cert)
	}
	f.agent(a)

	// A code that was used, a wrong one, and an old one get one text.
	old := f.code("studio", "")
	f.c.add(30 * time.Minute)
	texts := map[string]bool{}
	for _, body := range []string{`{"code":"` + code + `"}`, `{"code":"2222-2222"}`, `{"code":"` + old + `"}`, `{"code":1}`, ``} {
		status, text := f.mac("POST", "/v1/join", body)
		if status != 403 {
			t.Fatalf("%d", status)
		}
		texts[text] = true
	}
	if len(texts) != 1 {
		t.Fatalf("%d different texts", len(texts))
	}

	// Only the SHA-256 of the token is kept, and no log line has a secret.
	b, err := os.ReadFile(file)
	must(t, err)
	if !bytes.Contains(b, []byte(hashOf(a.Token))) || bytes.Contains(b, []byte(a.Token)) {
		t.Fatal("the file has the token, or it does not have its hash")
	}
	out := logs.String()
	for _, secret := range []string{code, old, a.Token, hashOf(a.Token)} {
		if strings.Contains(out, secret) || bytes.Contains(b, []byte(code)) {
			t.Fatal("a log line or the file has a code or a token")
		}
	}
	if !strings.Contains(out, "Mac air: joined") {
		t.Fatalf("log:\n%s", out)
	}
}

// A Mac that works joins again: its old host agent works until the new one
// connects, also when the broker starts again between the two.
func TestAMacJoinsAgain(t *testing.T) {
	file := filepath.Join(t.TempDir(), "macs.json")
	f := newJoinFix(t, nil, file)
	first := f.join(f.code("air", ""))
	stop := f.agent(first)
	second := f.join(f.code("air", ""))
	if first.Token == second.Token || !f.s.Link.Connected("air") {
		t.Fatal("the join cut the Mac that works")
	}
	// The Mac has only the new token now, and it can sleep before it connects.
	if m, _ := f.s.Store.get("air"); time.Until(m.NextTokenEnd) < 23*time.Hour || time.Until(m.NextTokenEnd) > 24*time.Hour {
		t.Fatalf("the new token ends at %v", m.NextTokenEnd)
	}
	// A page save keeps the two tokens.
	must(t, f.s.Put(MacSettings{Name: "air", Agents: []string{"Leo"}, Jobs: 2}))

	next := newMacFix(t, nil, file)
	stopOld, _ := startHostAgent(t, next.s.Link, next.ts, "air", first.Token)
	stopOld()
	waitUntil(t, "the old agent ends", func() bool { return !next.s.Link.Connected("air") })
	startHostAgent(t, next.s.Link, next.ts, "air", second.Token)
	m, _ := next.s.Store.get("air")
	if m.TokenSHA256 != hashOf(second.Token) || m.NextTokenSHA256 != "" || !m.NextTokenEnd.IsZero() || m.Jobs != 2 {
		t.Fatalf("%+v", m)
	}
	stop()

	// After the change, only the new token is good at a broker start.
	last := newMacFix(t, nil, file)
	startHostAgent(t, last.s.Link, last.ts, "air", second.Token)
	rq, _ := http.NewRequest("GET", last.ts.URL+hostlink.ControlPath+"?name=air", nil)
	rq.Header.Set("Authorization", "Bearer "+first.Token)
	resp, err := last.ts.Client().Do(rq)
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("the old token: %d", resp.StatusCode)
	}
}

// The first use of a new token can come late: after a later join, or after the
// Mac is removed and added again. Then it changes nothing.
func TestALateUseOfAnOldNewTokenChangesNothing(t *testing.T) {
	f := newJoinFix(t, nil, "")
	f.join(f.code("air", ""))
	second, third := f.join(f.code("air", "")), f.join(f.code("air", ""))
	before, _ := f.s.Store.get("air")
	f.s.newTokenUsed("air", hashOf(second.Token))
	if m, _ := f.s.Store.get("air"); m.TokenSHA256 != before.TokenSHA256 || m.NextTokenSHA256 != hashOf(third.Token) {
		t.Fatalf("%+v", m)
	}
	f.agent(third)
	must(t, f.s.Remove("air"))
	must(t, f.s.Add(MacSettings{Name: "air", Agents: []string{"Leo"}}))
	f.s.newTokenUsed("air", hashOf(third.Token))
	if m, _ := f.s.Store.get("air"); m.TokenSHA256 != "" {
		t.Fatalf("the token of the removed Mac is good again: %+v", m)
	}
}

// open makes a connection of a stranger to the listener and sends text. The
// second result is closed when the broker ends the connection.
func (f *joinFix) open(text string) (net.Conn, <-chan struct{}) {
	f.t.Helper()
	c, err := tls.Dial("tcp", f.j.addr(), &tls.Config{InsecureSkipVerify: true})
	must(f.t, err)
	f.t.Cleanup(func() { c.Close() })
	_, err = c.Write([]byte(text))
	must(f.t, err)
	end := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, c); close(end) }()
	return c, end
}

func portClosed(end <-chan struct{}) bool {
	select {
	case <-end:
		return true
	default:
		return false
	}
}

const halfBody = "POST /nothing HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\n{"

// A connection with no token ends at the time limits. A host agent, whose
// connection is much longer, does not, and a download can be longer than the
// limit for the request.
func TestStrangersHaveATimeLimit(t *testing.T) {
	logs := captureLog(t)
	f := newJoinFix(t, nil, "")
	f.j.limits = portLimits{header: 200 * time.Millisecond, read: 300 * time.Millisecond, write: 1500 * time.Millisecond, shut: time.Minute, strangers: 100}
	big := bytes.Repeat([]byte("p"), 40<<20)
	must(t, os.WriteFile(filepath.Join(f.j.Files, "gc-host"), big, 0o755))
	f.agent(f.join(f.code("air", "")))

	start := time.Now()
	_, half := f.open(halfBody)
	_, join := f.open(strings.Replace(halfBody, "/nothing", "/v1/join", 1))
	_, idle := f.open("")
	_, again := f.open("GET /nothing HTTP/1.1\r\nHost: x\r\n\r\n") // no second request on a connection
	for what, end := range map[string]<-chan struct{}{"unfinished body": half, "unfinished code": join, "no request": idle, "after the answer": again} {
		select {
		case <-end:
		case <-time.After(1200*time.Millisecond - time.Since(start)):
			t.Errorf("%s: the connection is open", what)
		}
	}

	// One request for each connection, also for a client that knows HTTP/2.
	c, err := tls.Dial("tcp", f.j.addr(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}})
	must(t, err)
	c.Close()
	resp, err := f.hc.Get("https://" + f.j.addr() + "/join.sh")
	must(t, err)
	resp.Body.Close()
	if p := c.ConnectionState().NegotiatedProtocol; p != "http/1.1" || !resp.Close {
		t.Errorf("protocol %q, the connection ends after the answer: %t", p, resp.Close)
	}

	download := func(pause time.Duration) int64 {
		resp, err := f.hc.Get("https://" + f.j.addr() + "/v1/join/gc-host")
		must(t, err)
		defer resp.Body.Close()
		time.Sleep(pause)
		n, _ := io.Copy(io.Discard, resp.Body)
		return n
	}
	if n := download(700 * time.Millisecond); n != int64(len(big)) {
		t.Errorf("a slow download has %d bytes", n)
	}
	if n := download(2500 * time.Millisecond); n >= int64(len(big)) {
		t.Error("a download that stalls has no end")
	}
	if !f.s.Link.Connected("air") {
		t.Fatal("the limits ended the connection of a host agent")
	}
	// The two sides write on the old connection, and a new one opens.
	if _, err := (&AgentGate{Link: f.s.Link, Host: "air"}).List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(logs.String(), "Mac air connected"); n != 1 {
		t.Fatalf("the host agent connected %d times", n)
	}
}

// Strangers can use all places for connections with no token. A Mac with a good
// token keeps its connection, and a Mac can still join and connect.
func TestStrangersCannotKeepAMacOut(t *testing.T) {
	logs := captureLog(t)
	f := newJoinFix(t, nil, "")
	f.j.limits = portLimits{header: time.Minute, read: time.Minute, write: time.Minute, shut: time.Minute, strangers: 5}
	f.agent(f.join(f.code("air", "")))
	code := f.code("mini", "")
	var ends []<-chan struct{}
	for range 30 {
		_, end := f.open(halfBody)
		ends = append(ends, end)
	}
	open := func() (n int) {
		for _, end := range ends {
			if !portClosed(end) {
				n++
			}
		}
		return n
	}
	waitUntil(t, "the oldest connections end", func() bool { return open() <= 5 })
	if open() != 5 || portClosed(ends[29]) {
		t.Fatalf("%d open; the newest one is closed: %t", open(), portClosed(ends[29]))
	}
	f.agent(f.join(code))
	if !f.s.Link.Connected("air") || !f.s.Link.Connected("mini") {
		t.Fatal("a Mac lost its connection")
	}
	// The connections of the Macs use no place.
	for range 5 {
		_, end := f.open(halfBody)
		ends = append(ends, end)
	}
	waitUntil(t, "5 places", func() bool { return open() == 5 })
	if _, err := (&AgentGate{Link: f.s.Link, Host: "air"}).List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(logs.String(), "connections with no token"); n != 1 {
		t.Fatalf("%d log lines about the limit", n)
	}
}

// After the port closes, the connections with no token end also.
func TestTheClosedPortEndsItsConnections(t *testing.T) {
	f := newJoinFix(t, nil, "")
	f.j.limits = portLimits{header: time.Minute, read: time.Minute, write: time.Minute, shut: 200 * time.Millisecond, strangers: 100}
	must(t, os.WriteFile(filepath.Join(f.j.Files, "gc-host"), bytes.Repeat([]byte("p"), 40<<20), 0o755))
	f.code("air", "")
	_, half := f.open(halfBody)
	resp, err := f.hc.Get("https://" + f.j.addr() + "/v1/join/gc-host")
	must(t, err)
	defer resp.Body.Close()
	f.c.add(31 * time.Minute)
	waitUntil(t, "the port closes", func() bool { return f.j.addr() == "" })
	waitUntil(t, "the unfinished request ends", func() bool { return portClosed(half) })
	time.Sleep(300 * time.Millisecond)
	if n, err := io.Copy(io.Discard, resp.Body); err == nil {
		t.Fatalf("a download gave all %d bytes after the close", n)
	}
}

// Each join has its own code and token; the page saves at the same time.
func TestJoinAndSaveAtTheSameTime(t *testing.T) {
	f := newMacFix(t, nil, filepath.Join(t.TempDir(), "macs.json"))
	must(t, f.s.Add(MacSettings{Name: "air", Agents: []string{"Leo"}}))
	var token string
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 20 {
			if err := f.s.Put(MacSettings{Name: "air", Agents: []string{"Leo"}, Jobs: 1 + i%2}); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Go(func() {
		for range 20 {
			var err error
			if token, err = f.s.Join("air"); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Wait()
	m, _ := f.s.Store.get("air")
	if m.NextTokenSHA256 != hashOf(token) || m.Jobs != 2 {
		t.Fatalf("%+v", m)
	}
	startHostAgent(t, f.s.Link, f.ts, "air", token)
}

func TestJoinScriptRefusesABadAddress(t *testing.T) {
	f := newJoinFix(t, nil, "")
	f.code("air", "")
	for host, want := range map[string]int{"192.0.2.20:8093": 200, "docker-host.local:443": 200, "docker-host.local": 200,
		"a'b:8093": 400, "$(id):8093": 400, "x:y": 400, "[::1]:8093": 400, "-a:8093": 400} {
		rq, _ := http.NewRequest("GET", "https://"+f.j.addr()+"/join.sh", nil)
		rq.Host = host
		rec := httptest.NewRecorder()
		f.s.Link.Handler().ServeHTTP(rec, rq)
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", host, rec.Code, want)
		}
		// With no port in the request, the Mac used the port of https.
		if host == "docker-host.local" && !strings.Contains(rec.Body.String(), "'docker-host.local:443'") {
			t.Errorf("%s", rec.Body)
		}
	}
}

func TestMacRoutes(t *testing.T) {
	f := newJoinFix(t, envMacs, "")
	for _, c := range []struct {
		method, path, body string
		status             int
		text               string
	}{
		{"POST", "/api/macs", `{"name":"Air","agents":["Leo"]}`, 400, "bad Mac name"},
		{"POST", "/api/macs", `{"name":"air","agents":[]}`, 400, "at least one agent"},
		{"POST", "/api/macs", `{"name":"air","agents":["Leo"],"address":"a b"}`, 400, "address"},
		{"POST", "/api/macs", `{"name":"air","agents":["Leo"],"address":"host:8093"}`, 400, "address"},
		{"POST", "/api/macs", `{`, 400, "bad request body"},
		{"POST", "/api/macs/air/code", ``, 404, "has no air"},
		{"POST", "/api/macs/mini/code", ``, 400, "GC_MACOS_HOSTS"},
		{"DELETE", "/api/macs/air", ``, 404, ""},
		{"DELETE", "/api/macs/mini", ``, 400, "GC_MACOS_HOSTS"},
		{"POST", "/api/macs", `{"name":"air","agents":["Leo"]}`, 200, ""},
		{"POST", "/api/macs", `{"name":"air","agents":["Max"]}`, 409, "air"},
		{"POST", "/api/macs/air/code", `{"address":"bad address"}`, 400, "address"},
	} {
		status, v := f.api(c.method, c.path, c.body)
		if status != c.status || !strings.Contains(v["error"], c.text) {
			t.Errorf("%s %s %s: %d %v", c.method, c.path, c.body, status, v)
		}
	}
	// With no address, the first one of the Docker host is used. A later code
	// has the address of the entry, or a new one.
	for _, c := range []struct{ body, want string }{ // the order is important
		{``, "192.0.2.20:8093"},
		{`{"address":"other.local"}`, "other.local:8093"},
		{``, "other.local:8093"},
	} {
		_, v := f.api("POST", "/api/macs/air/code", c.body)
		if m := commandRe.FindStringSubmatch(v["command"]); m == nil || m[2] != c.want {
			t.Errorf("%s: %v", c.body, v)
		}
	}
	if m, _ := f.s.Store.get("air"); m.Address != "other.local" || !slices.Equal(m.Agents, []string{"Leo"}) {
		t.Fatalf("%+v", m)
	}
	// A Mac of .env can join with a command: it gets an entry in the list, and
	// its old token stays good.
	a := f.join(f.code("mini", ""))
	c, err := loadHostsCert("", "", f.j.CertDir, nil)
	must(t, err)
	sha, _ := CertPins(c.Certificate[0])
	stop, _ := startHostAgentAt(t, f.s.Link, f.j.addr(), sha, "mini", "env-mini")
	stop()
	waitUntil(t, "the agent of .env ends", func() bool { return !f.s.Link.Connected("mini") })
	f.agent(a)

	for _, rq := range [][2]string{{"POST", "/api/macs"}, {"POST", "/api/macs/air/code"}, {"DELETE", "/api/macs/air"}} {
		r, _ := http.NewRequest(rq[0], f.page.URL+rq[1], strings.NewReader("{}"))
		r.Header.Set("X-Broker-Page", "1")
		resp, err := http.DefaultClient.Do(r)
		must(t, err)
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("%v with no session: %d", rq, resp.StatusCode)
		}
	}
}

// With no address at all, the person must give one, and no entry is made.
func TestAddAMacWithNoAddress(t *testing.T) {
	f := newJoinFix(t, nil, "")
	f.j.Addresses = nil
	if status, v := f.api("POST", "/api/macs", `{"name":"air","agents":["Leo"]}`); status != 400 || !strings.Contains(v["error"], "address") {
		t.Fatalf("%d %v", status, v)
	}
	f.j.Listen = ""
	if status, v := f.api("POST", "/api/macs", `{"name":"air","agents":["Leo"],"address":"a.local"}`); status != 409 || !strings.Contains(v["error"], "GC_HOSTS_LISTEN") {
		t.Fatalf("%d %v", status, v)
	}
	if l := f.s.Store.List(); len(l) != 0 {
		t.Fatalf("%+v", l)
	}
}
