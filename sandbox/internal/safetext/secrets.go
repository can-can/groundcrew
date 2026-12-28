// Package safetext makes a text safe for a log or for the page of a person: it takes
// secrets, addresses and control characters out.
package safetext

import (
	"regexp"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// maxBody bounds the error body the broker logs or returns to the shim.
const maxBody = 512

// authRe is the value of an Authorization header after its scheme word. The
// word stays.
var authRe = regexp.MustCompile(`(?i)(authorization(?:\\?["'])?\s*[:=]\s*(?:\\?["'])?(?:bearer|basic|token)[ \t]+)[^"'\\,}\s]+`)

// namedRe is the JSON or label form of a secret-named field:
// "gc.execd_token": "...", "api_key":"...", token=...,
// X-EXECD-ACCESS-TOKEN: ...
var namedRe = regexp.MustCompile(`(?i)((?:\\?")?[a-z0-9_.-]*(?:token|secret|password|api[_-]?key|authorization)[a-z0-9_.-]*(?:\\?")?\s*[:=]\s*)(\\?"?)([^"\\,}\s]+)`)

var redactRes = []struct {
	re  *regexp.Regexp
	rep string
}{
	// The user part of a URL, for example the token of the GitHub proxy.
	{regexp.MustCompile(`://[^/\s'"\\?#]+@`), `://[REDACTED]@`},
	// 64 hex characters are a token only after a name of a credential. A
	// checksum stays.
	{regexp.MustCompile(`(?i)((?:token|key|secret|password|auth)[a-z0-9_.-]*(?:\\?["'])?\s*[:=]\s*(?:\\?["'])?)[0-9a-f]{64}\b`), `${1}[REDACTED]`},
	// execd verifier (sha256:<64 hex>) and raw execd tokens (32 hex).
	{regexp.MustCompile(`sha256:[0-9a-fA-F]{64}`), `sha256:[REDACTED]`},
	{regexp.MustCompile(`\b[0-9a-f]{32}\b`), `[REDACTED]`},
	// Token forms with no name: Claude, GitHub, OpenAI-style and JWT. The
	// start of an "sk-" key must not be in a word, as in "task-list".
	{regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]+`), `[REDACTED]`},
	{regexp.MustCompile(wire.MulticaTokenKinds + `_[0-9a-f]{20,}`), `[REDACTED]`}, // Multica
	{regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{10,}|github_pat_[A-Za-z0-9_]+`), `[REDACTED]`},
	{regexp.MustCompile(`(^|[^A-Za-z0-9]|\\[nrt])sk-[A-Za-z0-9_-]{20,}`), `${1}[REDACTED]`},
	{regexp.MustCompile(`eyJ[A-Za-z0-9_-]*\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`), `[REDACTED]`},
}

// Secrets replaces the secret values in s.
func Secrets(s string) string {
	s = authRe.ReplaceAllString(s, `${1}[REDACTED]`)
	s = namedRe.ReplaceAllStringFunc(s, func(m string) string {
		g := namedRe.FindStringSubmatch(m)
		// authRe redacted the value after the scheme word.
		word := strings.ToLower(g[3])
		if strings.Contains(strings.ToLower(g[1]), "authorization") && (word == "bearer" || word == "basic" || word == "token") {
			return m
		}
		return g[1] + g[2] + "[REDACTED]"
	})
	for _, r := range redactRes {
		s = r.re.ReplaceAllString(s, r.rep)
	}
	return s
}

// Body makes an OpenSandbox or execd error body safe to log: secret
// values are replaced and the body is cut to maxBody bytes. Key IDs (16
// hex) and sandbox IDs (UUIDs) stay.
func Body(b []byte) string {
	s := Secrets(strings.TrimSpace(string(b)))
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > maxBody {
		s = s[:maxBody] + "...(truncated)"
	}
	return s
}
