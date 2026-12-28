package broker

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

var lcNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

const (
	lcGrokScope   = "https://auth.x.ai::client-1"
	lcGrokRefresh = "fake-grok-refresh-token"
	lcGrokKey     = "fake-grok-access-key"
)

func lcGrokLogin(t *testing.T, mutate func(obj map[string]any)) []byte {
	t.Helper()
	obj := map[string]any{
		"key":            lcGrokKey,
		"auth_mode":      "oidc",
		"refresh_token":  lcGrokRefresh,
		"expires_at":     lcNow.Add(2 * time.Hour).Format(time.RFC3339Nano),
		"oidc_issuer":    "https://auth.x.ai",
		"oidc_client_id": "client-1",
		"team_id":        "team-9",
	}
	if mutate != nil {
		mutate(obj)
	}
	b, err := json.Marshal(map[string]any{lcGrokScope: obj})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func lcJWT(exp int64) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(fmt.Sprintf(`{"exp":%d,"sub":"u"}`, exp))) + "." + enc([]byte("sig"))
}

const (
	lcCodexRefresh = "fake-codex-refresh-token"
	lcCodexID      = "fake-codex-id-token"
)

func lcCodexLogin(t *testing.T, lastRefresh time.Time, exp time.Time, mutate func(top, tokens map[string]any)) []byte {
	t.Helper()
	tokens := map[string]any{
		"id_token":      lcCodexID,
		"access_token":  lcJWT(exp.Unix()),
		"refresh_token": lcCodexRefresh,
		"account_id":    "acct-1",
	}
	top := map[string]any{
		"OPENAI_API_KEY": nil,
		"auth_mode":      "chatgpt",
		"last_refresh":   lastRefresh.Format(time.RFC3339Nano),
	}
	if mutate != nil {
		mutate(top, tokens)
	}
	top["tokens"] = tokens
	b, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func lcObj(t *testing.T, b []byte) map[string]json.RawMessage {
	t.Helper()
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	return m
}

func lcStr(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("not a string: %v", err)
	}
	return s
}

func lcNoSecret(t *testing.T, err error, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("want error")
	}
	for _, s := range secrets {
		if strings.Contains(err.Error(), s) {
			t.Fatalf("error text holds a secret: %q", err.Error())
		}
	}
}

func TestLoginCodecsRegistered(t *testing.T) {
	if _, ok := loginCodecs["grok"].(grokCodec); !ok {
		t.Fatal("grok codec missing")
	}
	if _, ok := loginCodecs["codex"].(codexCodec); !ok {
		t.Fatal("codex codec missing")
	}
}

func TestGrokValidate(t *testing.T) {
	c := grokCodec{}
	if err := c.Validate(lcGrokLogin(t, nil)); err != nil {
		t.Fatalf("valid login: %v", err)
	}
	two := lcObj(t, lcGrokLogin(t, nil))
	two["other"] = two[lcGrokScope]
	twoB, _ := json.Marshal(two)
	cases := map[string][]byte{
		"not json":      []byte("not json " + lcGrokRefresh),
		"two scopes":    twoB,
		"api key mode":  lcGrokLogin(t, func(o map[string]any) { o["auth_mode"] = "api_key" }),
		"empty key":     lcGrokLogin(t, func(o map[string]any) { o["key"] = "" }),
		"no refresh":    lcGrokLogin(t, func(o map[string]any) { delete(o, "refresh_token") }),
		"bad expires":   lcGrokLogin(t, func(o map[string]any) { o["expires_at"] = "tomorrow" }),
		"no issuer":     lcGrokLogin(t, func(o map[string]any) { delete(o, "oidc_issuer") }),
		"no client id":  lcGrokLogin(t, func(o map[string]any) { delete(o, "oidc_client_id") }),
		"scope not obj": []byte(`{"` + lcGrokScope + `":"` + lcGrokRefresh + `"}`),
		"too big":       lcGrokLogin(t, func(o map[string]any) { o["pad"] = strings.Repeat("a", 65<<10) }),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			lcNoSecret(t, c.Validate(in), lcGrokRefresh, lcGrokKey)
		})
	}
}

func TestGrokDue(t *testing.T) {
	c := grokCodec{}
	for _, tc := range []struct {
		name string
		in   time.Duration
		want bool
	}{
		{"31m", 31 * time.Minute, false},
		{"29m", 29 * time.Minute, true},
		{"past", -time.Hour, true},
	} {
		login := lcGrokLogin(t, func(o map[string]any) { o["expires_at"] = lcNow.Add(tc.in).Format(time.RFC3339Nano) })
		got, err := c.Due(login, lcNow)
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	if _, err := c.Due([]byte("{}"), lcNow); err == nil {
		t.Fatal("want error for bad login")
	}
}

func TestGrokExpiry(t *testing.T) {
	want := lcNow.Add(2 * time.Hour)
	got, err := grokCodec{}.Expiry(lcGrokLogin(t, nil))
	if err != nil || !got.Equal(want) {
		t.Fatalf("got %v, %v; want %v", got, err, want)
	}
}

func TestGrokAccess(t *testing.T) {
	c := grokCodec{}
	in := lcGrokLogin(t, nil)
	out, err := c.Access(in)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte(lcGrokRefresh)) {
		t.Fatal("refresh token still in access login")
	}
	inScope := lcObj(t, lcObj(t, in)[lcGrokScope])
	top := lcObj(t, out)
	if len(top) != 1 {
		t.Fatalf("want one scope, got %d", len(top))
	}
	outScope := lcObj(t, top[lcGrokScope])
	if _, ok := outScope["refresh_token"]; ok {
		t.Fatal("refresh_token field present")
	}
	if len(outScope) != len(inScope)-1 {
		t.Fatalf("field count: in %d out %d", len(inScope), len(outScope))
	}
	for k, v := range outScope {
		if !bytes.Equal(v, inScope[k]) {
			t.Fatalf("field %s changed", k)
		}
	}
	again, err := c.Access(out)
	if err != nil || !bytes.Equal(again, out) {
		t.Fatalf("not idempotent: %v\n%s\n%s", err, out, again)
	}
}

func TestCodexValidate(t *testing.T) {
	c := codexCodec{}
	last, exp := lcNow, lcNow.Add(8*time.Hour)
	if err := c.Validate(lcCodexLogin(t, last, exp, nil)); err != nil {
		t.Fatalf("valid login: %v", err)
	}
	cases := map[string][]byte{
		"not json":       []byte("nope " + lcCodexRefresh),
		"no tokens":      []byte(`{"last_refresh":"` + last.Format(time.RFC3339) + `"}`),
		"no refresh":     lcCodexLogin(t, last, exp, func(_, tk map[string]any) { delete(tk, "refresh_token") }),
		"empty refresh":  lcCodexLogin(t, last, exp, func(_, tk map[string]any) { tk["refresh_token"] = "" }),
		"no access":      lcCodexLogin(t, last, exp, func(_, tk map[string]any) { delete(tk, "access_token") }),
		"no id token":    lcCodexLogin(t, last, exp, func(_, tk map[string]any) { delete(tk, "id_token") }),
		"access not jwt": lcCodexLogin(t, last, exp, func(_, tk map[string]any) { tk["access_token"] = "plain" }),
		"jwt no exp": lcCodexLogin(t, last, exp, func(_, tk map[string]any) {
			tk["access_token"] = "e30." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"u"}`)) + ".s"
		}),
		"bad last_refresh": lcCodexLogin(t, last, exp, func(top, _ map[string]any) { top["last_refresh"] = "yesterday" }),
		"no last_refresh":  lcCodexLogin(t, last, exp, func(top, _ map[string]any) { delete(top, "last_refresh") }),
		"too big":          lcCodexLogin(t, last, exp, func(top, _ map[string]any) { top["pad"] = strings.Repeat("a", 65<<10) }),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			lcNoSecret(t, c.Validate(in), lcCodexRefresh, lcCodexID)
		})
	}
}

func TestCodexExpiry(t *testing.T) {
	exp := lcNow.Add(3 * time.Hour)
	got, err := codexCodec{}.Expiry(lcCodexLogin(t, lcNow, exp, nil))
	if err != nil || !got.Equal(exp) {
		t.Fatalf("got %v, %v; want %v", got, err, exp)
	}
}

func TestCodexDue(t *testing.T) {
	c := codexCodec{}
	far := lcNow.Add(48 * time.Hour)
	for _, tc := range []struct {
		name      string
		last, exp time.Time
		want      bool
	}{
		// Due when last_refresh is more than 9 days and 1 hour old, or the
		// access token ends in less than 12 hours (design 5.4).
		{"7d1h", lcNow.Add(-(7*24 + 1) * time.Hour), far, false},
		{"9d", lcNow.Add(-9 * 24 * time.Hour), far, false},
		{"9d59m", lcNow.Add(-(9*24*time.Hour + 59*time.Minute)), far, false},
		{"9d1h1m", lcNow.Add(-(9*24*time.Hour + 61*time.Minute)), far, true},
		{"exp 11h59m", lcNow, lcNow.Add(11*time.Hour + 59*time.Minute), true},
		{"exp 12h1m", lcNow, lcNow.Add(12*time.Hour + time.Minute), false},
		{"exp 2h", lcNow, lcNow.Add(2 * time.Hour), true},
		{"exp past", lcNow, lcNow.Add(-time.Minute), true},
	} {
		got, err := c.Due(lcCodexLogin(t, tc.last, tc.exp, nil), lcNow)
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	if _, err := c.Due([]byte("{}"), lcNow); err == nil {
		t.Fatal("want error for bad login")
	}
}

func TestCodexAccess(t *testing.T) {
	c := codexCodec{}
	in := lcCodexLogin(t, lcNow, lcNow.Add(8*time.Hour), nil)
	out, err := c.Access(in)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte(lcCodexRefresh)) {
		t.Fatal("refresh token still in access login")
	}
	inTop, outTop := lcObj(t, in), lcObj(t, out)
	inTk, outTk := lcObj(t, inTop["tokens"]), lcObj(t, outTop["tokens"])
	rt, ok := outTk["refresh_token"]
	if !ok || lcStr(t, rt) != "" {
		t.Fatalf("refresh_token must stay as empty string: %s", out)
	}
	for k, v := range outTk {
		if k != "refresh_token" && !bytes.Equal(v, inTk[k]) {
			t.Fatalf("tokens.%s changed", k)
		}
	}
	for k, v := range outTop {
		if k != "tokens" && !bytes.Equal(v, inTop[k]) {
			t.Fatalf("%s changed", k)
		}
	}
	if len(outTop) != len(inTop) || len(outTk) != len(inTk) {
		t.Fatal("field count changed")
	}
	again, err := c.Access(out)
	if err != nil || !bytes.Equal(again, out) {
		t.Fatalf("not idempotent: %v\n%s\n%s", err, out, again)
	}
}

// A huge JWT exp is capped and does not overflow.
func TestJWTExpHuge(t *testing.T) {
	enc := base64.RawURLEncoding.EncodeToString
	tok := enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(`{"exp":1e300}`)) + "." + enc([]byte("sig"))
	got, err := jwtExp(tok)
	if err != nil {
		t.Fatal(err)
	}
	if got.Before(lcNow) || got.Year() > 9999 {
		t.Fatalf("exp %v", got)
	}
}

// Access gives the sandbox a login with user_id and create_time: the Grok
// program does not use a login that has not both. A login from the page
// sign-in before 2026-12-09 has not, so Access takes them from the token.
func TestGrokAccessFillsTheIdentity(t *testing.T) {
	enc := base64.RawURLEncoding.EncodeToString
	key := enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(`{"sub":"user-1","iat":1796802425,"principal_type":"User","team_id":"team-1"}`)) + ".sig"
	read := func(login []byte) map[string]any {
		t.Helper()
		out, err := grokCodec{}.Access(login)
		if err != nil {
			t.Fatal(err)
		}
		var top map[string]map[string]any
		if err := json.Unmarshal(out, &top); err != nil {
			t.Fatal(err)
		}
		return top[lcGrokScope]
	}
	got := read(lcGrokLogin(t, func(o map[string]any) { o["key"] = key }))
	if got["user_id"] != "user-1" || got["create_time"] != time.Unix(1796802425, 0).UTC().Format(time.RFC3339) || got["principal_type"] != "User" {
		t.Fatalf("not filled: %v %v %v", got["user_id"], got["create_time"], got["principal_type"])
	}
	if got["team_id"] != "team-9" {
		t.Fatalf("a field of the login must win: team_id %v", got["team_id"])
	}
	got = read(lcGrokLogin(t, func(o map[string]any) {
		o["key"], o["user_id"], o["create_time"] = key, "user-0", "2026-12-03T00:00:00Z"
	}))
	if got["user_id"] != "user-0" || got["create_time"] != "2026-12-03T00:00:00Z" {
		t.Fatalf("changed: %v %v", got["user_id"], got["create_time"])
	}
	got = read(lcGrokLogin(t, nil)) // a key that is not a JWT: no change, no error
	if _, ok := got["user_id"]; ok {
		t.Fatal("user_id from a key that is not a JWT")
	}
}

// newerLogin says if a program renewed a login: a complete login with other
// tokens. Its end time says nothing: the refresh token of an expired login is
// the only one that the provider still takes.
func TestNewerLogin(t *testing.T) {
	at := func(d time.Duration) string { return lcNow.Add(d).Format(time.RFC3339Nano) }
	grok := func(key, refresh string, end time.Duration) []byte {
		return lcGrokLogin(t, func(o map[string]any) { o["key"], o["refresh_token"], o["expires_at"] = key, refresh, at(end) })
	}
	codex := func(refresh string, end time.Duration) []byte {
		return lcCodexLogin(t, lcNow, lcNow.Add(end), func(_, tk map[string]any) { tk["refresh_token"] = refresh })
	}
	for name, tc := range map[string]struct {
		prog      string
		cur, next []byte
		want      bool
	}{
		"grok: new tokens":                {"grok", grok("a", "r1", time.Hour), grok("b", "r2", 6*time.Hour), true},
		"grok: the same refresh token":    {"grok", grok("a", "r1", time.Hour), grok("b", "r1", 6*time.Hour), true},
		"grok: shorter non-expired":       {"grok", grok("a", "r1", 2*time.Hour), grok("b", "r2", time.Hour), true},
		"grok: already expired":           {"grok", grok("a", "r1", time.Hour), grok("b", "r2", -time.Minute), true},
		"grok: the same login":            {"grok", grok("a", "r1", time.Hour), grok("a", "r1", time.Hour), false},
		"grok: the program took it out":   {"grok", grok("a", "r1", time.Hour), []byte("{}"), false},
		"codex: new tokens":               {"codex", codex("r1", time.Hour), codex("r2", 240*time.Hour), true},
		"codex: only a new refresh token": {"codex", codex("r1", time.Hour), codex("r2", time.Hour), true},
		"codex: the same login":           {"codex", codex("r1", time.Hour), codex("r1", time.Hour), false},
		"codex: no file":                  {"codex", codex("r1", time.Hour), nil, false},
	} {
		err := newerLogin(loginCodecs[tc.prog], tc.cur, tc.next)
		if (err == nil) != tc.want {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil {
			lcNoSecret(t, err, "r1", "r2")
		}
	}
}
