package broker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/hostlink"
)

const testAskKey = "aa112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

// joinLinux adds a Linux machine and does its join, with the key for a question.
func (f *joinFix) joinLinux(name string) joinAnswer {
	f.t.Helper()
	status, v := f.api("POST", "/api/macs", `{"name":"`+name+`","os":"linux","agents":["Leo"],"address":"192.0.2.20"}`)
	_, code, ok := strings.Cut(v["command"], "bash -s -- ")
	if status != 200 || !ok {
		f.t.Fatalf("%d %v", status, v)
	}
	status, body := f.mac("POST", "/v1/join", `{"code":"`+code+`","os":"linux","ask":"`+hashOf(testAskKey)+`"}`)
	var a joinAnswer
	if status != 200 || json.Unmarshal([]byte(body), &a) != nil || len(a.Token) != 64 {
		f.t.Fatalf("join: %d", status)
	}
	return a
}

func (f *joinFix) asks(name string) []MacAsk { return f.j.asks.of(name) }

// Scenario "a Linux machine with no TPM": after a restart it asks, the portal shows it,
// and one click brings it back.
func TestAMachineAsksAfterARestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "macs.json")
	f := newJoinFix(t, nil, file)
	v := f.joinLinux("tests-1")
	stop := f.agent(v)
	waitUntil(t, "the machine connects", func() bool { return f.s.Link.Connected("tests-1") })
	b, err := os.ReadFile(file)
	must(t, err)
	if strings.Contains(string(b), testAskKey) || strings.Contains(string(b), v.Token) {
		t.Fatal("the file of the machines has a key or a token")
	}

	stop()
	waitUntil(t, "the machine is away", func() bool { return !f.s.Link.Connected("tests-1") })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a := &hostlink.Agent{Name: "tests-1", BrokerAddr: f.j.addr(), CertSHA256: v.Cert, AskEvery: 5 * time.Millisecond, Logf: t.Logf}
	type result struct {
		token string
		err   error
	}
	got := make(chan result, 1)
	go func() { token, err := a.Ask(ctx, testAskKey); got <- result{token, err} }()
	waitUntil(t, "the question is there", func() bool { return len(f.asks("tests-1")) == 1 })
	var st AdminState
	(&Admin{Pool: f.s.Pool, MacJoin: f.j}).macViews(&st)
	if len(st.Macs) != 1 || len(st.Macs[0].Asks) != 1 || st.Macs[0].Asks[0].Code != strings.ToUpper(st.Macs[0].Asks[0].ID[:4]) {
		t.Fatalf("the page has %+v", st.Macs)
	}
	time.Sleep(50 * time.Millisecond)
	if len(got) != 0 || len(f.asks("tests-1")) != 1 {
		t.Fatal("the machine got an answer with no permission")
	}
	// A page that is old has a different question.
	if status, _ := f.api("POST", "/api/macs/tests-1/allow/"+strings.Repeat("0", 32), ""); status != 409 {
		t.Fatalf("a different question: %d", status)
	}
	if status, _ := f.api("POST", "/api/macs/other/allow/"+f.asks("tests-1")[0].ID, ""); status != 404 {
		t.Fatalf("a different machine: %d", status)
	}
	if status, _ := f.api("POST", "/api/macs/tests-1/allow/"+f.asks("tests-1")[0].ID, ""); status != 204 {
		t.Fatalf("Allow: %d", status)
	}
	r := <-got
	if r.err != nil || len(r.token) != 64 || r.token == v.Token {
		t.Fatalf("no new token: %v", r.err)
	}
	if len(f.asks("tests-1")) != 0 {
		t.Fatal("the page asks still")
	}
	f.agent(joinAnswer{Name: "tests-1", Token: r.token, Cert: v.Cert})
	waitUntil(t, "the machine connects again", func() bool { return f.s.Link.Connected("tests-1") })
	if m, _ := f.s.Store.get("tests-1"); m.TokenSHA256 != hashOf(r.token) || m.AskSHA256 != hashOf(testAskKey) {
		t.Fatal("the store has the old token, or no key")
	}

	// A save of the page keeps the key, and the next broker knows it.
	must(t, f.s.Put(MacSettings{Name: "tests-1", Agents: []string{"Leo"}, Jobs: 2}))
	next := &MacStore{File: file}
	if m, _ := next.get("tests-1"); m.AskSHA256 != hashOf(testAskKey) {
		t.Fatal("the next broker does not know the key")
	}
}

// A question with a wrong key, for a Mac, or for a machine that was removed gets
// nothing, and the page does not show it.
func TestABadQuestionIsRefused(t *testing.T) {
	f := newJoinFix(t, nil, "")
	v := f.joinLinux("tests-1")
	f.join(f.code("air", ""))
	logs := captureLog(t)
	id := strings.Repeat("ab", 16)
	for _, body := range []string{
		"", "{}", "x",
		`{"name":"tests-1","key":"` + v.Token + `","id":"` + id + `"}`,
		`{"name":"tests-1","key":"","id":"` + id + `"}`,
		`{"name":"tests-1","key":"` + testAskKey + `","id":"short"}`,
		`{"name":"air","key":"` + testAskKey + `","id":"` + id + `"}`,
		`{"name":"air","key":"","id":"` + id + `"}`,
		`{"name":"none","key":"` + testAskKey + `","id":"` + id + `"}`,
	} {
		if status, _ := f.mac("POST", hostlink.AskPath, body); status != 403 {
			t.Fatalf("%s: %d", body, status)
		}
	}
	if len(f.asks("tests-1"))+len(f.asks("air"))+len(f.asks("none")) != 0 {
		t.Fatal("the page shows a bad question")
	}
	if n := strings.Count(logs.String(), "was refused"); n != 1 || strings.Contains(logs.String(), testAskKey) {
		t.Fatalf("%d log lines", n)
	}
	must(t, f.j.Remove("tests-1"))
	a := &hostlink.Agent{Name: "tests-1", BrokerAddr: f.j.addr(), CertSHA256: v.Cert, Logf: t.Logf}
	if _, err := a.Ask(context.Background(), testAskKey); !errors.Is(err, hostlink.ErrCannotAsk) {
		t.Fatalf("a removed machine: %v", err)
	}
}

// Each question is for one start of one machine. It ends when the machine stops to ask,
// and the permission has an end too.
func TestTheLifeOfAQuestion(t *testing.T) {
	f := newJoinFix(t, nil, "")
	f.joinLinux("tests-1")
	ask := func(n int) int {
		status, _ := f.mac("POST", hostlink.AskPath, `{"name":"tests-1","key":"`+testAskKey+`","id":"`+strings.Repeat(string(rune('a'+n)), 32)+`"}`)
		return status
	}
	for n := range askMax {
		if ask(n) != 202 {
			t.Fatal("a good question")
		}
	}
	if ask(askMax) != 429 || len(f.asks("tests-1")) != askMax {
		t.Fatal("too many questions")
	}
	must(t, f.j.Allow("tests-1", strings.Repeat("a", 32)))
	if ask(1) != 202 || ask(0) != 200 || ask(0) != 200 {
		t.Fatal("the permission is only for the first one, also when the answer was lost")
	}
	f.c.add(askSeen + time.Second)
	if len(f.asks("tests-1")) != 0 || f.j.Allow("tests-1", strings.Repeat("b", 32)) == nil {
		t.Fatal("the questions do not end")
	}
	if ask(0) != 200 {
		t.Fatal("the permission ended too early")
	}
	f.c.add(askLife)
	if ask(0) != 202 {
		t.Fatal("the permission does not end")
	}
}

// The page tells which connected machines have their token in a file.
func TestTokenOnDisk(t *testing.T) {
	f := newJoinFix(t, nil, "")
	v := f.joinLinux("tests-1")
	if f.s.Link.TokenOnDisk("tests-1") {
		t.Fatal("nobody knows this before it connects")
	}
	start := func(store string) (stop func()) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		a := &hostlink.Agent{Name: "tests-1", BrokerAddr: f.j.addr(), CertSHA256: v.Cert, Token: v.Token, TokenStore: store, Runner: &hostlink.Linux{}, Logf: t.Logf}
		go func() { done <- a.Run(ctx) }()
		return func() { cancel(); <-done }
	}
	stop := start("")
	waitUntil(t, "the page tells it", func() bool { return f.s.Link.TokenOnDisk("tests-1") })
	stop()
	waitUntil(t, "the machine is away", func() bool { return !f.s.Link.Connected("tests-1") })
	defer start("memory")()
	waitUntil(t, "the machine connects", func() bool { _, err := f.s.Link.AgentInfo(context.Background(), "tests-1"); return err == nil })
	if f.s.Link.TokenOnDisk("tests-1") {
		t.Fatal("the token is in memory")
	}
}
