package safetext

import "testing"

func TestAddresses(t *testing.T) {
	for in, want := range map[string]string{
		"dial tcp 192.0.2.7:8080: connect: connection refused":                         "dial tcp [address]: connect: connection refused",
		"dial tcp [2001:db8::7]:8080: i/o timeout":                                     "dial tcp [address]: i/o timeout",
		"route to 2001:db8::7 is not there":                                            "route to [address] is not there",
		`Get "https://user@m.example/api/me?x=1": EOF`:                                 `Get "[address]": EOF`,
		"dial ws://10.0.0.3/ws failed":                                                 "dial [address] failed",
		"dial tcp: lookup multica-private.invalid on 127.0.0.11:53: no such host":      "dial tcp: lookup [address]: no such host",
		"lookup backend: no such host":                                                 "lookup [address]: no such host",
		"backend:8080 is off":                                                          "[address] is off",
		"certificate is valid for a.example.com, not multica.example.com":              "certificate is valid for [address], not [address]",
		"cannot use private-host now, Private-Host is off":                             "cannot use [address] now, [address] is off",
		"12:34:56 daemon.go:123 read /home/a/.multica/config.json, version 0.17.1, d1": "12:34:56 daemon.go:123 read /home/a/.multica/config.json, version 0.17.1, d1",
		"2026-12-23T03:49:03.123456Z register: HTTP 403: registered to another user":   "2026-12-23T03:49:03.123456Z register: HTTP 403: registered to another user",
		"There is no token for the daemon.":                                            "There is no token for the daemon.",
	} {
		if got := Addresses(in, "http://private-host:8080", "", "http://multica:3000"); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	// The name "multica" is in all texts, so it is an address only with a port.
	if got := Addresses("Multica: multica:8080 and multica-agent", "http://multica:8080"); got != "Multica: [address] and multica-agent" {
		t.Errorf("%q", got)
	}
}
