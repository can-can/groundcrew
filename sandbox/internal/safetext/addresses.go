package safetext

import (
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

const addressMark = "[address]"

var (
	webRe     = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>]*[^\s"'<>.,:;)]`)
	lookupRe  = regexp.MustCompile(`\blookup [^\s:\[]+(?: on (?:\[[^\]\s]*\]|[^\s:]+)(?::\d+)?)?(:|$)`)
	ip6PortRe = regexp.MustCompile(`\[[0-9A-Fa-f]*:[0-9A-Fa-f:.]*(?:%[\w.-]+)?\](?::\d+)?`)
	ip4Re     = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d+)?\b`)
	ip6Re     = regexp.MustCompile(`[0-9A-Fa-f]*:[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*`)
	hostRe    = regexp.MustCompile(`\b[A-Za-z0-9](?:[\w.-]*[A-Za-z0-9])?:\d{2,5}\b`)
	dottedRe  = regexp.MustCompile(`\b[A-Za-z0-9](?:[\w-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[\w-]*[A-Za-z0-9])?)*\.(?:[A-Za-z]{2,}|xn--[A-Za-z0-9-]+)\b`)

	// notHostRe finds names of files, and the first part of a time.
	notHostRe = regexp.MustCompile(`(?i)(\.(go|js|json|lock|log|md|pid|plist|py|sh|sock|swift|tmp|toml|txt|xcodeproj|xcresult|xctest|ya?ml)|^\d+|^\d{4}-\d\d-\d\dT\d\d)(:\d+)?$`)
)

// Addresses replaces the addresses in text: URLs, IP addresses, names with
// a port, names with a dot, and the hosts of own (URLs that are known).
func Addresses(text string, own ...string) string {
	text = webRe.ReplaceAllString(text, addressMark)
	text = lookupRe.ReplaceAllString(text, "lookup "+addressMark+"$1")
	text = ip6PortRe.ReplaceAllString(text, addressMark)
	text = ip4Re.ReplaceAllString(text, addressMark)
	text = ip6Re.ReplaceAllStringFunc(text, func(s string) string {
		ip := strings.TrimRight(s, ".")
		if _, err := netip.ParseAddr(ip); err != nil {
			ip = strings.TrimSuffix(ip, ":")
			if _, err := netip.ParseAddr(ip); err != nil {
				return s
			}
		}
		return addressMark + s[len(ip):]
	})
	host := func(s string) string {
		if notHostRe.MatchString(s) {
			return s
		}
		return addressMark
	}
	text = hostRe.ReplaceAllStringFunc(text, host)
	text = dottedRe.ReplaceAllStringFunc(text, host)
	for _, address := range own {
		u, err := url.Parse(address)
		// "multica" is a usual name of the service, and it is in all texts.
		if err != nil || u.Hostname() == "" || strings.EqualFold(u.Hostname(), "multica") {
			continue
		}
		text = regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(u.Hostname())+`\b`).ReplaceAllLiteralString(text, addressMark)
	}
	return text
}
