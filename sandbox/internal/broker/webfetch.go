package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/key"
)

// Limits of the web fetch (design: broker-backed web-fetch tool).
const (
	webFetchTimeout   = 20 * time.Second
	webFetchMaxBody   = 2 << 20 // bytes read from the site
	webFetchMaxChars  = 65536   // bytes of text in one answer
	webFetchMaxCalls  = 8       // fetches at the same time, for all runs
	webFetchRedirects = 5
	// A usual browser name: many sites refuse a client with a program name.
	webFetchUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	webFetchAccept    = "text/html,application/xhtml+xml,application/json;q=0.9,text/plain;q=0.9,*/*;q=0.5"
)

// WebFetchLimit is the number of fetches for each issue in one broker run.
var WebFetchLimit = 60

// WebFetchRequest is the body of POST /v1/webfetch.
type WebFetchRequest struct {
	URL      string `json:"url"`
	Raw      bool   `json:"raw,omitempty"`       // true: the body as it is, also for HTML
	MaxChars int    `json:"max_chars,omitempty"` // 0: the maximum
}

// WebFetchResponse is the answer of POST /v1/webfetch.
type WebFetchResponse struct {
	URL         string `json:"url"`
	FinalURL    string `json:"final_url"`
	Status      int    `json:"status"` // the HTTP status of the site
	ContentType string `json:"content_type"`
	Title       string `json:"title"`
	Text        string `json:"text"`
	Truncated   bool   `json:"truncated"`
	Remaining   int    `json:"remaining"` // fetches left for this issue
}

// WebFetchService reads public web pages for the runs of some agents. A
// sandbox has no way to the internet; this is the one read-only way. It sends
// a GET with no cookie and no secret, and only to public addresses.
type WebFetchService struct {
	Jobs   *JobService // knows the run of a token
	Agents []string    // agent IDs, or "all"

	// Test hooks. Nil: the rule for production.
	allowIP func(netip.Addr) error // nil: publicAddr
	lookup  func(ctx context.Context, host string) ([]netip.Addr, error)
	anyPort bool // false: only the ports 80 and 443

	mu    sync.Mutex
	used  map[string]int
	once  sync.Once
	calls chan struct{}
	hc    *http.Client
}

// On tells if at least one agent can fetch.
func (s *WebFetchService) On() bool { return s != nil && len(s.Agents) > 0 }

// OnFor tells if this agent can fetch.
func (s *WebFetchService) OnFor(k key.Key) bool { return s.On() && listed(s.Agents, k) }

// errWebBlocked marks a URL or an address that the service does not fetch.
type errWebBlocked struct{ msg string }

func (e *errWebBlocked) Error() string { return e.msg }

func webBlocked(format string, a ...any) error {
	return &errWebBlocked{fmt.Sprintf(format, a...)}
}

// notPublic are the address ranges that are not on the public internet and
// that the netip methods do not name.
var notPublic = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8",       // "this network"
		"100.64.0.0/10",   // CGNAT, Tailscale
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // documentation
		"198.18.0.0/15",   // benchmark
		"198.51.100.0/24", // documentation
		"203.0.113.0/24",  // documentation
		"240.0.0.0/4",     // reserved, and the broadcast address
		"64:ff9b::/96",    // NAT64: an IPv4 address inside
		"64:ff9b:1::/48",  // local NAT64
		"2001::/32",       // Teredo: an IPv4 address inside
		"2001:db8::/32",   // documentation
		"2002::/16",       // 6to4: an IPv4 address inside
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// publicAddr returns an error if ip is not an address on the public internet.
func publicAddr(ip netip.Addr) error {
	if ip.Zone() != "" {
		return webBlocked("address %s has a zone", ip)
	}
	ip = ip.Unmap() // ::ffff:127.0.0.1 is 127.0.0.1
	switch {
	case !ip.IsValid(), ip.IsUnspecified(), ip.IsLoopback(), ip.IsPrivate(),
		ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast(), ip.IsMulticast():
		return webBlocked("address %s is not public", ip)
	}
	for _, p := range notPublic {
		if p.Contains(ip) {
			return webBlocked("address %s is not public", ip)
		}
	}
	return nil
}

// checkURL checks the parts of u that do not need the network.
func (s *WebFetchService) checkURL(u *url.URL) error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return webBlocked("the scheme %q is not http or https", u.Scheme)
	}
	if u.User != nil {
		return webBlocked("a URL with a user name or a password is not allowed")
	}
	host := u.Hostname()
	if host == "" {
		return webBlocked("the URL has no host")
	}
	if p := u.Port(); p != "" && p != "80" && p != "443" && !s.anyPort {
		return webBlocked("the port %s is not allowed (only 80 and 443)", p)
	}
	// An IP address in the URL: refuse it now, with a clear message.
	if ip, err := netip.ParseAddr(host); err == nil {
		return s.allow(ip)
	}
	return nil
}

func (s *WebFetchService) allow(ip netip.Addr) error {
	if s.allowIP != nil {
		return s.allowIP(ip)
	}
	return publicAddr(ip)
}

// dial resolves the host, checks each address, and connects to a checked
// address. The connection does not look the name up a second time, so a DNS
// answer that changes cannot move it to a private address.
func (s *WebFetchService) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if ip, perr := netip.ParseAddr(host); perr == nil {
		ips = []netip.Addr{ip}
	} else if s.lookup != nil {
		ips, err = s.lookup(ctx, host)
	} else {
		var as []net.IPAddr
		as, err = net.DefaultResolver.LookupIPAddr(ctx, host)
		for _, a := range as {
			if ip, ok := netip.AddrFromSlice(a.IP); ok {
				ips = append(ips, ip.WithZone(a.Zone))
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no address for %s", host)
	}
	// One private address makes the full name not allowed.
	for _, ip := range ips {
		if err := s.allow(ip); err != nil {
			return nil, err
		}
	}
	d := &net.Dialer{Timeout: 10 * time.Second}
	var last error
	for _, ip := range ips {
		c, err := d.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

func (s *WebFetchService) client() *http.Client {
	s.once.Do(func() {
		s.calls = make(chan struct{}, webFetchMaxCalls)
		s.hc = &http.Client{
			// No Proxy: a proxy would connect in place of dial, without the address check.
			Transport: &http.Transport{
				DialContext:           s.dial,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: webFetchTimeout,
				MaxIdleConns:          16,
				IdleConnTimeout:       30 * time.Second,
				ForceAttemptHTTP2:     true,
			},
			// No Jar: no cookie is kept or sent.
			CheckRedirect: func(rq *http.Request, via []*http.Request) error {
				if len(via) > webFetchRedirects {
					return webBlocked("more than %d redirects", webFetchRedirects)
				}
				return s.checkURL(rq.URL)
			},
		}
	})
	return s.hc
}

func (s *WebFetchService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g, err := s.Jobs.GrantOf(bearer(r))
	if err != nil {
		jobReply(w, nil, err)
		return
	}
	if !s.OnFor(g.Key) {
		jobReply(w, nil, jobErr(403, "this agent cannot fetch web pages (the owner must add it to GC_WEBFETCH_AGENTS in .env)"))
		return
	}
	var rq WebFetchRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rq); err != nil {
		jobReply(w, nil, jobErr(400, "read request: %v", err))
		return
	}
	out, err := s.fetch(r.Context(), g.Key, rq)
	jobReply(w, out, err)
}

// fetch does one GET for the run key k.
func (s *WebFetchService) fetch(ctx context.Context, k key.Key, rq WebFetchRequest) (*WebFetchResponse, error) {
	u, err := url.Parse(strings.TrimSpace(rq.URL))
	if err != nil {
		return nil, jobErr(400, "the URL is not valid")
	}
	if rq.MaxChars < 0 {
		return nil, jobErr(400, "max_chars must not be negative")
	}
	u.Fragment = ""
	// The log has the host and the path, not the query: a query can hold a token.
	where := u.Hostname() + u.EscapedPath()
	if err := s.checkURL(u); err != nil {
		log.Printf("webfetch: key=%s refused host=%s: %v", k.ID(), where, err)
		return nil, jobErr(400, "URL not allowed: %v", err)
	}
	left, err := s.count(k)
	if err != nil {
		return nil, err
	}
	hc := s.client()
	select {
	case s.calls <- struct{}{}:
		defer func() { <-s.calls }()
	case <-ctx.Done():
		return nil, jobErr(504, "no free place for the fetch")
	}
	ctx, cancel := context.WithTimeout(ctx, webFetchTimeout)
	defer cancel()
	hrq, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, jobErr(400, "the URL is not valid")
	}
	// These are the only headers: no cookie, no Authorization.
	hrq.Header.Set("User-Agent", webFetchUserAgent)
	hrq.Header.Set("Accept", webFetchAccept)
	hrq.Header.Set("Accept-Language", "en-US,en;q=0.8")
	resp, err := hc.Do(hrq)
	if err != nil {
		var be *errWebBlocked
		if errors.As(err, &be) {
			log.Printf("webfetch: key=%s refused host=%s: %v", k.ID(), where, be)
			return nil, jobErr(400, "URL not allowed: %v", be)
		}
		log.Printf("webfetch: key=%s failed host=%s: %v", k.ID(), where, webErrText(err))
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, jobErr(504, "the site did not answer in %s", webFetchTimeout)
		}
		return nil, jobErr(502, "fetch: %s", webErrText(err))
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, webFetchMaxBody+1))
	if rerr != nil && len(body) == 0 {
		log.Printf("webfetch: key=%s failed host=%s: read: %v", k.ID(), where, rerr)
		return nil, jobErr(502, "fetch: read the page: %s", webErrText(rerr))
	}
	cut := len(body) > webFetchMaxBody
	if cut {
		body = body[:webFetchMaxBody]
	}
	ctype := resp.Header.Get("Content-Type")
	media, params, _ := mime.ParseMediaType(ctype)
	if media == "" {
		ctype = http.DetectContentType(body)
		media, params, _ = mime.ParseMediaType(ctype)
	}
	if !webTextType(media) {
		log.Printf("webfetch: key=%s status=415 bytes=%d host=%s type=%s", k.ID(), len(body), where, media)
		return nil, jobErr(415, "the content type %q is not text (web-fetch reads HTML, JSON and plain text only)", media)
	}
	text := webToUTF8(body, params["charset"])
	out := &WebFetchResponse{URL: u.String(), FinalURL: resp.Request.URL.String(), Status: resp.StatusCode,
		ContentType: ctype, Remaining: left, Truncated: cut}
	if !rq.Raw && (media == "text/html" || media == "application/xhtml+xml") {
		out.Title, text = htmlToText(text)
	}
	limit := webFetchMaxChars
	if rq.MaxChars > 0 && rq.MaxChars < limit {
		limit = rq.MaxChars
	}
	if len(text) > limit {
		// Do not stop in the middle of a character.
		for limit > 0 && !utf8.RuneStart(text[limit]) {
			limit--
		}
		text = text[:limit]
		out.Truncated = true
	}
	out.Text = text
	log.Printf("webfetch: key=%s status=%d bytes=%d host=%s", k.ID(), resp.StatusCode, len(body), where)
	return out, nil
}

// webErrText is the text of a fetch error without the query of the URL.
func webErrText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}

// count adds one fetch to the use of the issue and returns what is left.
func (s *WebFetchService) count(k key.Key) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// All agents on one issue share its limit, so the agent is not in the name.
	name := taskRef(k)
	if s.used == nil {
		s.used = map[string]int{}
	}
	if s.used[name] >= WebFetchLimit {
		return 0, jobErr(429, "the web-fetch limit for this issue is %d pages; all are used. Ask the owner", WebFetchLimit)
	}
	s.used[name]++
	return WebFetchLimit - s.used[name], nil
}

// webTextType tells if a media type is text that an agent can read.
func webTextType(media string) bool {
	switch {
	case strings.HasPrefix(media, "text/"),
		strings.HasSuffix(media, "+json"), strings.HasSuffix(media, "+xml"):
		return true
	}
	return slices.Contains([]string{"application/json", "application/xml", "application/javascript",
		"application/x-ndjson", "application/ld+json", "application/x-yaml", "application/yaml"}, media)
}

// webToUTF8 makes valid UTF-8 text from a body.
func webToUTF8(b []byte, charset string) string {
	switch strings.ToLower(charset) {
	case "iso-8859-1", "latin1", "windows-1252", "us-ascii":
		if !utf8.Valid(b) {
			var sb strings.Builder
			for _, c := range b {
				sb.WriteRune(rune(c))
			}
			return sb.String()
		}
	}
	return strings.ToValidUTF8(string(b), "�")
}

// htmlSkip are the elements whose content is not page text. The menus of a
// site (nav) are in it: they are long, and they are not the subject of the page.
var htmlSkip = []string{"script", "style", "noscript", "svg", "template", "iframe", "canvas", "object", "select", "nav"}

// htmlBlock are the elements that start a new line.
var htmlBlock = map[string]bool{"p": true, "div": true, "br": true, "li": true, "tr": true, "table": true,
	"section": true, "article": true, "header": true, "footer": true, "main": true, "aside": true, "nav": true,
	"ul": true, "ol": true, "dl": true, "dt": true, "dd": true, "blockquote": true, "pre": true, "hr": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "form": true, "figure": true,
	"figcaption": true, "details": true, "summary": true, "body": true, "head": true, "html": true, "title": true}

// Marks in the text while htmlToText builds it: the end of a line, and the
// end of a paragraph (an empty line).
const (
	softBreak = '\x00'
	hardBreak = '\x01'
)

// htmlToText returns the title and the text of an HTML page that a person
// reads: no scripts, no styles, no tags.
func htmlToText(src string) (title, text string) {
	var sb strings.Builder
	src = strings.Map(func(r rune) rune {
		if r == softBreak || r == hardBreak {
			return ' '
		}
		return r
	}, src)
	pre := 0
	// A line end in HTML text is a space, but not in a <pre> block.
	write := func(t string) {
		if pre > 0 {
			t = strings.ReplaceAll(t, "\n", string(softBreak))
		} else {
			t = strings.ReplaceAll(t, "\n", " ")
		}
		sb.WriteString(t)
	}
	i := 0
	for i < len(src) {
		lt := strings.IndexByte(src[i:], '<')
		if lt < 0 {
			write(src[i:])
			break
		}
		write(src[i : i+lt])
		i += lt
		rest := src[i:]
		switch {
		case strings.HasPrefix(rest, "<!--"):
			end := strings.Index(rest, "-->")
			if end < 0 {
				i = len(src)
			} else {
				i += end + 3
			}
			continue
		case len(rest) < 2 || !(isTagStart(rest[1])):
			sb.WriteByte('<') // a "<" in text
			i++
			continue
		}
		gt := tagEnd(rest)
		if gt < 0 {
			break // a tag that does not end: the page stops here
		}
		tag := rest[1:gt]
		i += gt + 1
		closing := strings.HasPrefix(tag, "/")
		name := tagName(strings.TrimPrefix(tag, "/"))
		if !closing && name == "title" {
			end := indexFold(src[i:], "</title")
			if end < 0 {
				end = len(src) - i
			}
			if title == "" {
				title = oneLine(html.UnescapeString(src[i : i+end]))
			}
			i += end
			continue
		}
		if !closing && slices.Contains(htmlSkip, name) && !strings.HasSuffix(tag, "/") {
			end := indexFold(src[i:], "</"+name)
			if end < 0 {
				i = len(src)
			} else {
				i += end
			}
			continue
		}
		heading := len(name) == 2 && name[0] == 'h' && name[1] >= '1' && name[1] <= '6'
		switch {
		case name == "pre" && !closing:
			pre++
			sb.WriteRune(hardBreak)
		case name == "pre":
			pre = max(pre-1, 0)
			sb.WriteRune(hardBreak)
		case heading && !closing:
			sb.WriteString(string(hardBreak) + strings.Repeat("#", int(name[1]-'0')) + " ")
		case !closing && name == "li":
			sb.WriteString(string(softBreak) + "- ")
		case name == "td" || name == "th":
			if closing {
				sb.WriteString(" \t")
			}
		case name == "p" || heading:
			sb.WriteRune(hardBreak)
		case htmlBlock[name]:
			sb.WriteRune(softBreak)
		}
	}
	return title, tidyText(html.UnescapeString(sb.String()))
}

func isTagStart(c byte) bool {
	return c == '/' || c == '!' || c == '?' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// tagEnd returns the index of the ">" that ends the tag at the start of s. A
// ">" inside a quoted attribute value does not end it.
func tagEnd(s string) int {
	var quote byte
	for i := 1; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i
		}
	}
	return -1
}

func tagName(tag string) string {
	end := strings.IndexFunc(tag, func(r rune) bool { return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '/' })
	if end >= 0 {
		tag = tag[:end]
	}
	return strings.ToLower(tag)
}

// indexFold is strings.Index for an ASCII needle, without a difference
// between capital and small letters.
func indexFold(s, needle string) int {
	for i := 0; i+len(needle) <= len(s); i++ {
		if strings.EqualFold(s[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// tidyText makes the final text: one space for each group of spaces, one
// line end for each group of soft breaks, and one empty line where a
// paragraph ends.
func tidyText(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, string(hardBreak), "\n"+string(hardBreak)+"\n")
	s = strings.ReplaceAll(s, string(softBreak), "\n")
	var sb strings.Builder
	gap := false
	for line := range strings.SplitSeq(s, "\n") {
		if line == string(hardBreak) {
			gap = true
			continue
		}
		line = strings.Join(strings.FieldsFunc(line, func(r rune) bool {
			return r == ' ' || r == '\r' || r == '\f' || r == '\v' || r == '\u00a0'
		}), " ")
		line = strings.TrimRight(strings.ReplaceAll(line, " \t", "\t"), "\t ")
		if strings.Trim(line, "#- \t") == "" {
			continue
		}
		if sb.Len() > 0 {
			if gap {
				sb.WriteByte('\n')
			}
			sb.WriteByte('\n')
		}
		gap = false
		sb.WriteString(line)
	}
	return sb.String()
}
