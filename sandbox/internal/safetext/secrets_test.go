package safetext

import (
	"strings"
	"testing"
)

func TestRedactCredentials(t *testing.T) {
	hex := strings.Repeat("0123456789abcdef", 4)
	for in, want := range map[string]string{
		"https://" + hex + "@github.com/a/b.git":   "https://[REDACTED]@github.com/a/b.git",
		"remote: https://me:p@ss@example.com/x":    "remote: https://[REDACTED]@example.com/x",
		"API_KEY=" + hex:                           "API_KEY=[REDACTED]",
		"SIGNING_KEY: '" + hex + "'":               "SIGNING_KEY: '[REDACTED]'",
		"MY_AUTH=" + hex:                           "MY_AUTH=[REDACTED]",
		`{"private_key":"` + hex + `"}`:            `{"private_key":"[REDACTED]"}`,
		"Authorization: Bearer abc.def+/g=":        "Authorization: Bearer [REDACTED]",
		"> Proxy-Authorization: Basic eDp0b2s=":    "> Proxy-Authorization: Basic [REDACTED]",
		`"authorization":"Bearer opaque-value-1"`:  `"authorization":"Bearer [REDACTED]"`,
		"Authorization: token opaque-value-1 done": "Authorization: token [REDACTED] done",
		// Harmless text stays.
		hex + "  file.txt": hex + "  file.txt",
		"commit " + hex:    "commit " + hex,
		"see https://example.com/a@b and mail me@example.com": "see https://example.com/a@b and mail me@example.com",
		"https://example.com?to=a@example.com":                "https://example.com?to=a@example.com",
	} {
		if got := Secrets(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
