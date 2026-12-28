package broker

import (
	"bytes"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// TestAccounts holds the tokens of the owner's test accounts at outside
// services. A macOS job gets one token, as TEST_ACCOUNT_TOKEN, when an allowed
// agent names the service.
type TestAccounts struct {
	Tokens map[string]string // service name -> token
	Agents []string          // agent IDs
}

var serviceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// minTestToken is the shortest token: a short one would make the log unreadable.
const minTestToken = 8

// ParseTestAccounts reads "name=token,name=token". bad is the number of entries
// that it ignored; the caller logs the number only, because an entry can hold a token.
func ParseTestAccounts(v string) (tokens map[string]string, bad int) {
	tokens = map[string]string{}
	for _, e := range strings.Split(v, ",") {
		if e = strings.TrimSpace(e); e == "" {
			continue
		}
		name, tok, _ := strings.Cut(e, "=")
		if !serviceRe.MatchString(name) || len(tok) < minTestToken || strings.ContainsAny(tok, "\r\n\x00") {
			bad++
			continue
		}
		tokens[name] = tok
	}
	return tokens, bad
}

func (a *TestAccounts) token(k key.Key, service string) (string, error) {
	if a == nil || k.Agent == "" || !listed(a.Agents, k) {
		return "", jobErr(403, "this agent cannot use test accounts (the owner must add its ID to the test account agents of the broker)")
	}
	tok, ok := a.Tokens[service]
	if !ok {
		return "", jobErr(404, "there is no test account for %q (the owner adds it to GC_TEST_ACCOUNTS in .env and restarts the broker)", service)
	}
	return tok, nil
}

// secretWriter replaces secret with [REDACTED], also when it comes in parts.
// It holds back only an end that can be the start of the secret.
type secretWriter struct {
	w      io.Writer
	secret []byte
	held   []byte
}

func (s *secretWriter) Write(p []byte) (int, error) {
	b := bytes.ReplaceAll(append(s.held, p...), s.secret, []byte("[REDACTED]"))
	keep := min(len(s.secret)-1, len(b))
	for keep > 0 && !bytes.HasSuffix(b, s.secret[:keep]) {
		keep--
	}
	_, err := s.w.Write(b[:len(b)-keep])
	s.held = slices.Clone(b[len(b)-keep:])
	return len(p), err
}

// Flush writes the end that Write held back.
func (s *secretWriter) Flush() {
	_, _ = s.w.Write(s.held)
	s.held = nil
}
