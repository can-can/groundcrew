package broker

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// maxLoginBytes is the largest login file the codecs accept.
const maxLoginBytes = 64 << 10

// maxJWTExp caps the JWT exp claim (end of year 9999), so a huge value cannot
// overflow the int64 seconds.
const maxJWTExp = 253402300799

// A renewal is due when the login ends sooner than these windows. Codex: the
// server gives earliest_refresh_at = 9 days, and the access token lives 10
// days (design 4.2 items 6 and 7).
const (
	grokRefreshWindow  = 30 * time.Minute
	codexAccessWindow  = 12 * time.Hour
	codexMaxRefreshAge = 9*24*time.Hour + time.Hour
	grokAuthModeOIDC   = "oidc"
	refreshTokenField  = "refresh_token"
)

// loginCodec knows the login file format of one managed program.
// No method does I/O. No error text holds a token or file content.
type loginCodec interface {
	Validate(login []byte) error                   // a full login with a refresh token
	Expiry(login []byte) (time.Time, error)        // grok: expires_at; codex: JWT exp of tokens.access_token
	Due(login []byte, now time.Time) (bool, error) // is a renewal due
	Access(login []byte) ([]byte, error)           // the access login: no refresh token
	Tokens(login []byte) (access, refresh string)  // empty: not there
}

var loginCodecs = map[string]loginCodec{wire.ProgramGrok: grokCodec{}, wire.ProgramCodex: codexCodec{}}

// newerLogin gives an error when next is not a renewal of cur: a complete login
// with other tokens. Next can have expired already, when the broker was off for
// a long time. It stays the only login that the provider can still renew.
func newerLogin(codec loginCodec, cur, next []byte) error {
	if err := codec.Validate(next); err != nil {
		return err
	}
	if _, err := codec.Expiry(next); err != nil {
		return err
	}
	a1, r1 := codec.Tokens(cur)
	a2, r2 := codec.Tokens(next)
	if a1 == a2 && r1 == r2 {
		return errors.New("the login has the same tokens")
	}
	return nil
}

type jsonObj = map[string]json.RawMessage

// parseObj reads a JSON object. The error never holds file content.
func parseObj(b []byte, what string) (jsonObj, error) {
	if len(b) > maxLoginBytes {
		return nil, fmt.Errorf("%s: too large", what)
	}
	var m jsonObj
	if err := json.Unmarshal(b, &m); err != nil || m == nil {
		return nil, fmt.Errorf("%s: not a JSON object", what)
	}
	return m, nil
}

// marshalObj writes an object without HTML escaping, so kept fields stay as they were.
func marshalObj(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, errors.New("cannot encode login")
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// strField reads a string field. An absent field gives "".
func strField(m jsonObj, name string) (string, error) {
	raw, ok := m[name]
	if !ok {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("%s: not a string", name)
	}
	return s, nil
}

// needStr reads a string field that must not be empty.
func needStr(m jsonObj, name string) (string, error) {
	s, err := strField(m, name)
	if err != nil {
		return "", err
	}
	if s == "" {
		return "", fmt.Errorf("%s: missing", name)
	}
	return s, nil
}

func setStr(m jsonObj, name, val string) error {
	b, err := marshalObj(val)
	if err != nil {
		return err
	}
	m[name] = b
	return nil
}

func timeField(m jsonObj, name string) (time.Time, error) {
	s, err := needStr(m, name)
	if err != nil {
		return time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: not an RFC 3339 time", name)
	}
	return t, nil
}

// ---- grok ----

type grokCodec struct{}

// grokParts splits a grok login into the top object, the scope name and the scope object.
func grokParts(login []byte) (jsonObj, string, jsonObj, error) {
	top, err := parseObj(login, "login")
	if err != nil {
		return nil, "", nil, err
	}
	if len(top) != 1 {
		return nil, "", nil, errors.New("login: want exactly one scope")
	}
	for scope, raw := range top {
		obj, err := parseObj(raw, "scope")
		if err != nil {
			return nil, "", nil, err
		}
		return top, scope, obj, nil
	}
	return nil, "", nil, errors.New("login: want exactly one scope")
}

func (grokCodec) Validate(login []byte) error {
	_, _, obj, err := grokParts(login)
	if err != nil {
		return err
	}
	mode, err := needStr(obj, "auth_mode")
	if err != nil {
		return err
	}
	if mode != grokAuthModeOIDC {
		return errors.New("auth_mode: want oidc")
	}
	for _, f := range []string{"key", refreshTokenField, "oidc_issuer", "oidc_client_id"} {
		if _, err := needStr(obj, f); err != nil {
			return err
		}
	}
	_, err = timeField(obj, "expires_at")
	return err
}

func (grokCodec) Expiry(login []byte) (time.Time, error) {
	_, _, obj, err := grokParts(login)
	if err != nil {
		return time.Time{}, err
	}
	return timeField(obj, "expires_at")
}

func (c grokCodec) Due(login []byte, now time.Time) (bool, error) {
	exp, err := c.Expiry(login)
	if err != nil {
		return false, err
	}
	return exp.Sub(now) < grokRefreshWindow, nil
}

// grokFillIdentity adds the fields that say whose login this is, from the
// claims of the access token, where the login has not got them. The Grok
// program does not use a login with no user_id or no create_time: it then
// offers only the browser sign-in, and the run fails ("unsupported
// authentication methods"). It reports if the login has both after the fill.
func grokFillIdentity(obj jsonObj) bool {
	has := func(name string) bool { v, err := needStr(obj, name); return err == nil && v != "" }
	key, _ := needStr(obj, "key")
	if c, err := jwtClaims(key); err == nil {
		for field, claim := range map[string]string{"user_id": "sub", "principal_id": "principal_id", "principal_type": "principal_type", "team_id": "team_id"} {
			if v, ok := c[claim].(string); ok && v != "" && !has(field) {
				_ = setStr(obj, field, v)
			}
		}
		if iat, ok := c["iat"].(float64); ok && iat > 0 && !has("create_time") {
			_ = setStr(obj, "create_time", time.Unix(int64(iat), 0).UTC().Format(time.RFC3339))
		}
	}
	return has("user_id") && has("create_time")
}

// grokPrepareLogin fills missing identity fields (user_id, create_time) on a
// copy of a Grok login, keeping its refresh token for renewal.
func grokPrepareLogin(login []byte) []byte {
	top, scope, obj, err := grokParts(login)
	if err != nil {
		return login
	}
	grokFillIdentity(obj)
	raw, err := marshalObj(obj)
	if err != nil {
		return login
	}
	top[scope] = raw
	out, err := marshalObj(top)
	if err != nil {
		return login
	}
	return out
}

func (grokCodec) Tokens(login []byte) (access, refresh string) {
	_, _, obj, err := grokParts(login)
	if err != nil {
		return "", ""
	}
	access, _ = strField(obj, "key")
	refresh, _ = strField(obj, refreshTokenField)
	return access, refresh
}

func (grokCodec) Access(login []byte) ([]byte, error) {
	top, scope, obj, err := grokParts(login)
	if err != nil {
		return nil, err
	}
	delete(obj, refreshTokenField)
	grokFillIdentity(obj) // repairs a login that the page sign-in wrote before 2026-12-09
	raw, err := marshalObj(obj)
	if err != nil {
		return nil, err
	}
	top[scope] = raw
	return marshalObj(top)
}

// ---- codex ----

type codexCodec struct{}

// codexParts splits a codex login into the top object and the tokens object.
func codexParts(login []byte) (jsonObj, jsonObj, error) {
	top, err := parseObj(login, "login")
	if err != nil {
		return nil, nil, err
	}
	raw, ok := top["tokens"]
	if !ok {
		return nil, nil, errors.New("tokens: missing")
	}
	tokens, err := parseObj(raw, "tokens")
	if err != nil {
		return nil, nil, err
	}
	return top, tokens, nil
}

// jwtExp reads the exp claim (seconds) of a JWT. It does not check the signature.
func jwtExp(token string) (time.Time, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, errors.New("access_token: not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, errors.New("access_token: JWT payload is not base64url")
	}
	var claims struct {
		Exp *float64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return time.Time{}, errors.New("access_token: JWT payload is not JSON")
	}
	if claims.Exp == nil || *claims.Exp <= 0 {
		return time.Time{}, errors.New("access_token: JWT has no exp")
	}
	return time.Unix(int64(min(*claims.Exp, maxJWTExp)), 0).UTC(), nil
}

func (codexCodec) Validate(login []byte) error {
	top, tokens, err := codexParts(login)
	if err != nil {
		return err
	}
	for _, f := range []string{"id_token", "access_token", refreshTokenField} {
		if _, err := needStr(tokens, f); err != nil {
			return fmt.Errorf("tokens.%w", err)
		}
	}
	access, _ := strField(tokens, "access_token")
	if _, err := jwtExp(access); err != nil {
		return err
	}
	_, err = timeField(top, "last_refresh")
	return err
}

func (codexCodec) Expiry(login []byte) (time.Time, error) {
	_, tokens, err := codexParts(login)
	if err != nil {
		return time.Time{}, err
	}
	access, err := needStr(tokens, "access_token")
	if err != nil {
		return time.Time{}, fmt.Errorf("tokens.%w", err)
	}
	return jwtExp(access)
}

func (c codexCodec) Due(login []byte, now time.Time) (bool, error) {
	top, _, err := codexParts(login)
	if err != nil {
		return false, err
	}
	last, err := timeField(top, "last_refresh")
	if err != nil {
		return false, err
	}
	exp, err := c.Expiry(login)
	if err != nil {
		return false, err
	}
	return now.Sub(last) > codexMaxRefreshAge || exp.Sub(now) < codexAccessWindow, nil
}

func (codexCodec) Tokens(login []byte) (access, refresh string) {
	_, tokens, err := codexParts(login)
	if err != nil {
		return "", ""
	}
	access, _ = strField(tokens, "access_token")
	refresh, _ = strField(tokens, refreshTokenField)
	return access, refresh
}

func (codexCodec) Access(login []byte) ([]byte, error) {
	top, tokens, err := codexParts(login)
	if err != nil {
		return nil, err
	}
	if err := setStr(tokens, refreshTokenField, ""); err != nil {
		return nil, err
	}
	raw, err := marshalObj(tokens)
	if err != nil {
		return nil, err
	}
	top["tokens"] = raw
	return marshalObj(top)
}
