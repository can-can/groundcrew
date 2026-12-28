package broker

// What the broker reads from the output of a sign-in program: the sign-in
// link, the device code and (Claude) the token. The output of a terminal
// program has escape codes; they are removed first.

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// maxSignInOutput bounds the output that the broker keeps of one sign-in.
const maxSignInOutput = 512 << 10

var (
	// escRe finds one escape code: an OSC string (ends with BEL or ESC \), a
	// CSI code, or a short code of two bytes.
	escRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-9;:?<=>!]*[ -/]*[@-~]|\x1b[@-Z\\^_78=>]`)
	// osc8Re finds the target of a terminal hyperlink (OSC 8).
	osc8Re = regexp.MustCompile(`\x1b\]8;[^;\x07\x1b]*;([^\x07\x1b]+)(?:\x07|\x1b\\)`)
	// linkRe finds a link in the text. The white space after it shows that
	// the link is complete.
	linkRe = regexp.MustCompile(`(https://[^\s"'<>]+)\s`)
	// userCodeRe finds a device code: a line with only groups of capital
	// letters and digits, with "-" between them (ABCD-12345).
	userCodeRe = regexp.MustCompile(`(?m)^[ \t]*([A-Z0-9]{3,8}(?:-[A-Z0-9]{3,8}){1,2})[ \t]*\n`)
	// claudeTokenRe finds the long-lived token of `claude setup-token`. The
	// sign after it shows that the token is complete.
	claudeTokenRe = regexp.MustCompile(`(sk-ant-oat[0-9]{2}-[A-Za-z0-9_-]{40,})[^A-Za-z0-9_-]`)
	// oauthErrorRe finds the error that `claude setup-token` shows when the
	// service refused the code. The program then waits for the Enter key.
	oauthErrorRe = regexp.MustCompile(`OAuth error:([^\n]*?)(?:Press Enter to retry|\n)`)
	// secretRe finds text that can be a secret, for tail.
	secretRe = regexp.MustCompile(`[A-Za-z0-9_.~+/=-]{20,}`)
)

// plainText removes the escape codes and the carriage returns. A code that
// moves the cursor in the line becomes a space: a terminal program can use
// it between two words.
func plainText(raw []byte) string {
	s := escRe.ReplaceAllStringFunc(string(raw), func(m string) string {
		if len(m) > 2 && m[1] == '[' && strings.ContainsRune("GCH", rune(m[len(m)-1])) {
			return " "
		}
		return ""
	})
	return strings.ReplaceAll(s, "\r", "")
}

// signInOutput collects the output of one sign-in program.
type signInOutput struct {
	prog  string
	hosts []string // the hosts that the link can have
	raw   []byte

	link string // the sign-in link ("" until the program printed it)
	code string // the device code ("" until the program printed it)
}

// add takes the next part of the output and looks for the link and the code.
func (o *signInOutput) add(chunk []byte) {
	o.raw = append(o.raw, chunk...)
	if len(o.raw) > maxSignInOutput {
		o.raw = slices.Clone(o.raw[len(o.raw)-maxSignInOutput/2:])
	}
	if o.link != "" && o.code != "" {
		return
	}
	text := plainText(o.raw)
	if o.link == "" {
		var found []string
		for _, m := range osc8Re.FindAllSubmatch(o.raw, -1) {
			found = append(found, string(m[1]))
		}
		for _, m := range linkRe.FindAllStringSubmatch(text, -1) {
			found = append(found, m[1])
		}
		for _, l := range found {
			if o.linkOK(l) {
				o.link = l
				break
			}
		}
	}
	if o.code == "" && o.link != "" {
		if m := userCodeRe.FindStringSubmatch(text); m != nil {
			o.code = m[1]
		}
	}
}

// linkOK says if l is an HTTPS link to one of the sign-in hosts.
func (o *signInOutput) linkOK(l string) bool {
	u, err := url.Parse(l)
	return err == nil && len(l) <= 2000 && u.Scheme == "https" && u.User == nil && u.Port() == "" && slices.Contains(o.hosts, u.Hostname())
}

// token gives the Claude token in the output, or "".
func (o *signInOutput) token() string {
	if m := claudeTokenRe.FindStringSubmatch(plainText(o.raw)); m != nil {
		return m[1]
	}
	return ""
}

// refused gives the text of the program when the service refused the code
// of the owner, or "".
func (o *signInOutput) refused() string {
	m := oauthErrorRe.FindStringSubmatch(plainText(o.raw))
	if m == nil {
		return ""
	}
	if text := safeLine(strings.Join(strings.Fields(m[1]), " ")); text != "" {
		return text
	}
	return "no reason given"
}

// tail gives the last line of the output for an error text.
func (o *signInOutput) tail() string {
	lines := strings.Split(strings.TrimSpace(plainText(o.raw)), "\n")
	return safeLine(lines[len(lines)-1])
}

// safeLine makes a line of program output safe for an error text on the
// page and in the log: at most 200 characters of printable ASCII, and no
// text that can be a secret.
func safeLine(s string) string {
	s = secretRe.ReplaceAllString(strings.TrimSpace(s), "[hidden]")
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, s)
	if len(s) > 200 {
		s = s[:200]
	}
	return strings.TrimRight(s, ". ")
}
