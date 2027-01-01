package broker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
)

// Mobbin values.
const (
	mobbinMCP        = "https://api.mobbin.com/mcp"
	mobbinProtocol   = "2025-06-18"
	mobbinSignInTime = 10 * time.Minute
	maxMobbinAnswer  = 48 << 20
	maxMobbinImage   = 24 << 20
	maxMobbinURLs    = 5000
	maxMobbinCalls   = 4
)

// mobbinTools are the tools that agents can use. The other tools of Mobbin
// write to the owner's account or read it.
var mobbinTools = []string{"search_screens", "search_flows", "search_sections"}

// errCodeRe is an OAuth error code. Other texts of a server do not go to a log.
var errCodeRe = regexp.MustCompile(`^[a-z_]{1,40}$`)

// mobbinLogin is the content of File.
type mobbinLogin struct {
	Redirect  string    `json:"redirect,omitempty"` // of the registered client
	Issuer    string    `json:"issuer,omitempty"`
	ClientID  string    `json:"client_id,omitempty"`
	TokenURL  string    `json:"token_url,omitempty"`
	Access    string    `json:"access_token,omitempty"`
	Refresh   string    `json:"refresh_token,omitempty"`
	Expires   time.Time `json:"expires,omitzero"`
	Connected time.Time `json:"connected,omitzero"`
	Ended     bool      `json:"ended,omitempty"`
	Error     string    `json:"error,omitempty"`
}

type mobbinSignIn struct {
	state, verifier string
	login           mobbinLogin // client and token URL
	end             time.Time
}

// MobbinService searches Mobbin for the runs of some agents. The owner signs
// in on the broker page, and the login stays in the broker.
type MobbinService struct {
	Jobs      *JobService // knows the run of a token
	Agents    []string    // agent IDs; empty: off
	File      string      // the login, when there is no Store
	Store     *Secrets    // the secret store, which keeps the login; nil: File
	PageURL   string      // the broker page in a browser on this computer
	MCPURL    string      // default mobbinMCP
	AllowHTTP bool        // tests only
	Now       func() time.Time
	// Changed is called when the sign-in starts or stops to be good (nil: no
	// call). It must not wait, and it must not ask this service.
	Changed func()

	mu     sync.Mutex // the login; held during a refresh, because a refresh token works once
	loaded bool
	dirty  bool // the login is newer than File
	login  mobbinLogin
	signIn *mobbinSignIn

	viewMu sync.Mutex // shown, so that the page never waits for Mobbin
	shown  MobbinView

	sessMu  sync.Mutex
	session string
	ready   bool
	seq     int

	urlMu sync.Mutex
	urls  map[string]bool // URLs from results

	once  sync.Once
	calls chan struct{}
}

// MobbinView is the Mobbin sign-in on the page (no login data).
type MobbinView struct {
	State     string     `json:"state"` // off, none, ok, ended
	Error     string     `json:"error,omitempty"`
	Connected *time.Time `json:"connected,omitempty"`
	PageURL   string     `json:"page_url,omitempty"`
}

// On tells if an agent can use the service.
func (s *MobbinService) On() bool { return s != nil && len(s.Agents) > 0 }

// OnFor tells if this agent can search Mobbin now: it is in the list and the
// owner signed in.
func (s *MobbinService) OnFor(k key.Key) bool {
	return s.On() && listed(s.Agents, k) && s.view().State == "ok"
}

func (s *MobbinService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *MobbinService) mcpURL() string {
	if s.MCPURL != "" {
		return s.MCPURL
	}
	return mobbinMCP
}

// load reads File one time. Holds s.mu.
func (s *MobbinService) load() error {
	if s.loaded {
		return nil
	}
	var b []byte
	var err error
	if s.Store != nil {
		b, err = s.Store.Read(secretMobbin)
	} else {
		b, err = os.ReadFile(s.File)
	}
	if err == nil {
		err = json.Unmarshal(b, &s.login)
	} else if errors.Is(err, secretstore.ErrLocked) {
		return nil
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("read the Mobbin login: %w", err)
	}
	s.loaded = true
	s.show()
	return nil
}

// save writes the login. When the write fails, the login stays in memory and
// the next call writes it. Holds s.mu.
func (s *MobbinService) save() {
	s.show()
	b, err := json.Marshal(s.login)
	switch {
	case err != nil:
	case s.Store != nil:
		err = s.Store.Write(secretMobbin, b)
	default:
		err = filestore.Write(s.File, b)
	}
	s.dirty = err != nil
	if err != nil {
		log.Printf("mobbin: cannot write the login to the store: %v", err)
	}
}

// show sets what the page shows. Holds s.mu.
func (s *MobbinService) show() {
	v := MobbinView{State: "none", Error: s.login.Error, PageURL: s.PageURL}
	switch {
	case s.login.Ended:
		v.State = "ended"
	case s.login.Refresh != "" || s.login.Access != "":
		v.State = "ok"
		t := s.login.Connected
		v.Connected = &t
	}
	s.viewMu.Lock()
	old := s.shown.State // "": the first read
	s.shown = v
	s.viewMu.Unlock()
	if s.Changed != nil && old != "" && (old == "ok") != (v.State == "ok") {
		s.Changed()
	}
}

func (s *MobbinService) view() MobbinView {
	if !s.On() {
		return MobbinView{State: "off"}
	}
	if s.mu.TryLock() {
		if err := s.load(); err != nil {
			log.Print(err)
		}
		s.mu.Unlock()
	}
	s.viewMu.Lock()
	defer s.viewMu.Unlock()
	return s.shown
}

// Load reads the login now. The broker calls it at its start, so the first
// runs see the sign-in.
func (s *MobbinService) Load() { s.view() }

// Reset forgets the cached Mobbin login when the owner empties the secret store.
func (s *MobbinService) Reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.loaded = false
	s.dirty = false
	s.login = mobbinLogin{}
	s.signIn = nil
	s.show()
	s.mu.Unlock()
}

// --- Sign-in ---

// goodURL checks a URL from the sign-in metadata.
func (s *MobbinService) goodURL(v string) error {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && !(s.AllowHTTP && u.Scheme == "http")) {
		return errors.New("Mobbin gave a bad sign-in address")
	}
	return nil
}

// oauth sends one sign-in request and reads the JSON answer. It gives the
// status, and an error text with no secret data.
func (s *MobbinService) oauth(ctx context.Context, rq *http.Request, out any) (int, error) {
	if err := s.goodURL(rq.URL.String()); err != nil {
		return 0, err
	}
	rq.Header.Set("Accept", "application/json")
	c := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(rq.WithContext(ctx))
	if err != nil {
		return 0, errors.New("no answer from the Mobbin sign-in server")
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, errors.New("the answer of the Mobbin sign-in server was cut")
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		txt := fmt.Sprintf("the Mobbin sign-in server gave HTTP %d", resp.StatusCode)
		if json.Unmarshal(b, &e) == nil && errCodeRe.MatchString(e.Error) {
			txt += " " + e.Error
		}
		return resp.StatusCode, errors.New(txt)
	}
	if json.Unmarshal(b, out) != nil {
		return resp.StatusCode, errors.New("the answer of the Mobbin sign-in server is not JSON")
	}
	return resp.StatusCode, nil
}

// wellKnown puts a well-known name between the host and the path of v.
func wellKnown(v, name string) (string, error) {
	u, err := url.Parse(v)
	if err != nil {
		return "", err
	}
	u.Path = "/.well-known/" + name + strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func (s *MobbinService) getJSON(ctx context.Context, base, name string, out any) error {
	u, err := wellKnown(base, name)
	if err != nil {
		return err
	}
	rq, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	_, err = s.oauth(ctx, rq, out)
	return err
}

// Begin starts a sign-in and returns the Mobbin page for the browser.
func (s *MobbinService) Begin(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return "", err
	}
	var res struct {
		Servers []string `json:"authorization_servers"`
	}
	if err := s.getJSON(ctx, s.mcpURL(), "oauth-protected-resource", &res); err != nil {
		return "", err
	}
	if len(res.Servers) == 0 {
		return "", errors.New("Mobbin names no sign-in server")
	}
	var as struct {
		Authorize string   `json:"authorization_endpoint"`
		Token     string   `json:"token_endpoint"`
		Register  string   `json:"registration_endpoint"`
		Scopes    []string `json:"scopes_supported"`
	}
	if err := s.getJSON(ctx, res.Servers[0], "oauth-authorization-server", &as); err != nil {
		return "", err
	}
	for _, u := range []string{as.Authorize, as.Token} {
		if err := s.goodURL(u); err != nil {
			return "", err
		}
	}
	l := mobbinLogin{Issuer: res.Servers[0], Redirect: s.PageURL + "/mobbin/callback", TokenURL: as.Token}
	if s.login.Issuer == l.Issuer && s.login.Redirect == l.Redirect {
		l.ClientID = s.login.ClientID
	}
	if l.ClientID == "" {
		b, _ := json.Marshal(map[string]any{"client_name": "Agent broker", "redirect_uris": []string{l.Redirect}, "token_endpoint_auth_method": "none",
			"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}})
		rq, err := http.NewRequest(http.MethodPost, as.Register, bytes.NewReader(b))
		if err != nil {
			return "", err
		}
		rq.Header.Set("Content-Type", "application/json")
		var c struct {
			ClientID string `json:"client_id"`
		}
		if _, err := s.oauth(ctx, rq, &c); err != nil {
			return "", err
		}
		if c.ClientID == "" {
			return "", errors.New("Mobbin gave no client ID")
		}
		l.ClientID = c.ClientID
		// Keep the client, also when this sign-in does not end.
		s.login.Issuer, s.login.Redirect, s.login.ClientID = l.Issuer, l.Redirect, l.ClientID
		s.save()
	}
	in := &mobbinSignIn{state: rand.Text() + rand.Text(), verifier: rand.Text() + rand.Text(), login: l, end: s.now().Add(mobbinSignInTime)}
	sum := sha256.Sum256([]byte(in.verifier))
	scope := "openid"
	if slices.Contains(as.Scopes, "offline_access") {
		scope += " offline_access"
	}
	u, err := url.Parse(as.Authorize)
	if err != nil {
		return "", err
	}
	q := u.Query()
	for k, v := range map[string]string{"response_type": "code", "client_id": l.ClientID, "redirect_uri": l.Redirect, "scope": scope, "state": in.state,
		"code_challenge": base64.RawURLEncoding.EncodeToString(sum[:]), "code_challenge_method": "S256", "resource": s.mcpURL()} {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	s.signIn = in
	return u.String(), nil
}

// Finish ends a sign-in with the values of the callback. The state value
// proves that the owner started it on the broker page.
func (s *MobbinService) Finish(ctx context.Context, q url.Values) {
	s.mu.Lock()
	defer s.mu.Unlock()
	in := s.signIn
	if in == nil || !same(q.Get("state"), in.state) {
		log.Printf("mobbin: a sign-in callback with a wrong state was refused")
		return
	}
	s.signIn = nil
	fail := func(txt string) {
		log.Printf("mobbin: sign-in: %s", txt)
		s.login.Error = txt
		s.save()
	}
	if e := q.Get("error"); e != "" {
		if !errCodeRe.MatchString(e) {
			e = "error"
		}
		fail("Mobbin refused the sign-in: " + e)
		return
	}
	if s.now().After(in.end) {
		fail("the sign-in took more than 10 minutes")
		return
	}
	l := in.login
	if _, err := s.tokens(ctx, &l, url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "redirect_uri": {l.Redirect}, "code_verifier": {in.verifier}}); err != nil {
		fail(err.Error())
		return
	}
	l.Connected = s.now().UTC()
	s.login = l
	s.save()
	s.newSession("")
	log.Printf("mobbin: the owner signed in")
}

// Disconnect forgets the login. The client stays for the next sign-in.
func (s *MobbinService) Disconnect() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	s.signIn = nil
	s.login = mobbinLogin{Issuer: s.login.Issuer, Redirect: s.login.Redirect, ClientID: s.login.ClientID}
	s.save()
	s.newSession("")
	if s.dirty {
		return errors.New("the login is still on the disk; look at the log")
	}
	log.Printf("mobbin: the owner disconnected Mobbin")
	return nil
}

// tokens asks for new tokens and puts them in l.
func (s *MobbinService) tokens(ctx context.Context, l *mobbinLogin, form url.Values) (int, error) {
	form.Set("client_id", l.ClientID)
	form.Set("resource", s.mcpURL())
	rq, err := http.NewRequest(http.MethodPost, l.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, err
	}
	rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var t struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int    `json:"expires_in"`
	}
	// A run that ends must not drop the answer: the old token is dead then.
	status, err := s.oauth(context.WithoutCancel(ctx), rq, &t)
	if err != nil {
		return status, err
	}
	if t.Access == "" {
		return status, errors.New("Mobbin gave no access token")
	}
	l.Access, l.Error, l.Ended = t.Access, "", false
	if t.Refresh != "" {
		l.Refresh = t.Refresh
	}
	if t.Expires <= 0 {
		t.Expires = 3600
	}
	l.Expires = s.now().Add(time.Duration(t.Expires) * time.Second).UTC()
	return status, nil
}

var errMobbinSignIn = jobErr(http.StatusConflict, "Mobbin is not connected. The owner must select Connect on the broker page. Continue without Mobbin and say so")

// access returns a valid access token. bad is a token that Mobbin refused.
func (s *MobbinService) access(ctx context.Context, bad string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return "", err
	}
	if s.dirty {
		s.save()
	}
	l := s.login
	if l.Ended || l.Access == "" {
		return "", errMobbinSignIn
	}
	if l.Access != bad && s.now().Add(time.Minute).Before(l.Expires) {
		return l.Access, nil
	}
	status, err := 0, error(nil)
	if l.Refresh == "" {
		status, err = http.StatusUnauthorized, errors.New("the login has no refresh token")
	} else {
		status, err = s.tokens(ctx, &l, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {l.Refresh}})
	}
	if err != nil {
		log.Printf("mobbin: refresh: %v", err)
		if status == 400 || status == 401 || status == 403 {
			s.login.Access, s.login.Refresh, s.login.Ended, s.login.Error = "", "", true, err.Error()
			s.save()
			return "", errMobbinSignIn
		}
		return "", jobErr(http.StatusBadGateway, "%v", err)
	}
	s.login = l
	s.save()
	return l.Access, nil
}

// --- MCP client ---

// newSession forgets the MCP session old ("": any session).
func (s *MobbinService) newSession(old string) {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	if old == "" || old == s.session {
		s.session, s.ready = "", false
	}
}

// errHTTP is an HTTP status from the MCP server.
type errHTTP struct {
	status int
	text   string
}

func (e errHTTP) Error() string { return fmt.Sprintf("Mobbin: HTTP %d: %s", e.status, e.text) }

// send posts one JSON-RPC message and returns its result and the session ID.
func (s *MobbinService) send(ctx context.Context, tok, session string, id int, method string, params any) (json.RawMessage, string, error) {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id > 0 {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, "", err
	}
	rq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.mcpURL(), bytes.NewReader(b))
	if err != nil {
		return nil, "", err
	}
	rq.Header.Set("Authorization", "Bearer "+tok)
	rq.Header.Set("Content-Type", "application/json")
	rq.Header.Set("Accept", "application/json, text/event-stream")
	if method != "initialize" {
		rq.Header.Set("MCP-Protocol-Version", mobbinProtocol)
	}
	if session != "" {
		rq.Header.Set("Mcp-Session-Id", session)
	}
	resp, err := http.DefaultClient.Do(rq)
	if err != nil {
		return nil, "", fmt.Errorf("Mobbin: %w", err)
	}
	defer resp.Body.Close()
	body := io.LimitReader(resp.Body, maxMobbinAnswer)
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(body, 8<<10))
		e := errHTTP{resp.StatusCode, strings.ReplaceAll(safetext.Body(b), tok, "[REDACTED]")}
		if v := resp.Header.Get("Retry-After"); v != "" {
			e.text += " (try again after " + safetext.Cut(v, 40) + " s)"
		}
		return nil, "", e
	}
	session = resp.Header.Get("Mcp-Session-Id")
	if id == 0 {
		return nil, session, nil
	}
	var res json.RawMessage
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		res, err = readSSE(body, id)
	} else {
		var b []byte
		if b, err = io.ReadAll(body); err == nil {
			var ok bool
			if res, ok, err = rpcResult(b, id); err == nil && !ok {
				err = errors.New("Mobbin: the answer is for a different request")
			}
		}
	}
	return res, session, err
}

// rpcResult reads a JSON-RPC message. ok is false when it is not the answer to id.
func rpcResult(b []byte, id int) (res json.RawMessage, ok bool, err error) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, false, errors.New("Mobbin: the answer is not JSON")
	}
	if string(m.ID) != fmt.Sprint(id) {
		return nil, false, nil
	}
	if m.Error != nil {
		return nil, true, fmt.Errorf("Mobbin: %s", safetext.Body([]byte(m.Error.Message)))
	}
	return m.Result, true, nil
}

// readSSE reads events until the answer to id.
func readSSE(r io.Reader, id int) (json.RawMessage, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, maxMobbinAnswer)
	var data []byte
	for sc.Scan() {
		line := sc.Bytes()
		if v, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(v, []byte(" "))...)
			continue
		}
		if len(line) > 0 || len(data) == 0 {
			continue
		}
		res, ok, err := rpcResult(data, id)
		if ok || err != nil {
			return res, err
		}
		data = nil
	}
	if len(data) > 0 { // the stream ended with no empty line
		if res, ok, err := rpcResult(data, id); ok || err != nil {
			return res, err
		}
	}
	return nil, errors.New("Mobbin: the connection ended before the answer")
}

// open returns the MCP session, and makes one when there is none.
func (s *MobbinService) open(ctx context.Context, tok string) (string, int, error) {
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	if !s.ready {
		s.seq++
		_, sid, err := s.send(ctx, tok, "", s.seq, "initialize", map[string]any{"protocolVersion": mobbinProtocol, "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "agent-broker", "version": "1"}})
		if err != nil {
			return "", 0, err
		}
		if _, _, err := s.send(ctx, tok, sid, 0, "notifications/initialized", nil); err != nil {
			return "", 0, err
		}
		s.session, s.ready = sid, true
	}
	s.seq++
	return s.session, s.seq, nil
}

// rpc calls a method. It tries again one time with a new token (401) and one
// time with a new session (404).
func (s *MobbinService) rpc(ctx context.Context, method string, params any) (json.RawMessage, error) {
	s.once.Do(func() { s.calls = make(chan struct{}, maxMobbinCalls) })
	select {
	case s.calls <- struct{}{}:
		defer func() { <-s.calls }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	bad, newTok, newSess := "", false, false
	for {
		tok, err := s.access(ctx, bad)
		if err != nil {
			return nil, err
		}
		sid, id, err := s.open(ctx, tok)
		var res json.RawMessage
		if err == nil {
			res, _, err = s.send(ctx, tok, sid, id, method, params)
		}
		var he errHTTP
		switch {
		case err == nil:
			return res, nil
		case errors.As(err, &he) && he.status == http.StatusUnauthorized && !newTok:
			newTok, bad = true, tok
		case errors.As(err, &he) && he.status == http.StatusNotFound && !newSess:
			newSess = true
			s.newSession(sid)
		case errors.As(err, &he) && he.status == http.StatusTooManyRequests:
			return nil, jobErr(http.StatusTooManyRequests, "%v", err)
		default:
			return nil, jobErr(http.StatusBadGateway, "%v", err)
		}
	}
}

// --- API for the sandboxes ---

type mobbinTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func (s *MobbinService) tools(ctx context.Context) ([]mobbinTool, error) {
	res, err := s.rpc(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var l struct {
		Tools []mobbinTool `json:"tools"`
	}
	if err := json.Unmarshal(res, &l); err != nil {
		return nil, jobErr(http.StatusBadGateway, "Mobbin: the list of tools is not correct")
	}
	return slices.DeleteFunc(l.Tools, func(t mobbinTool) bool { return !slices.Contains(mobbinTools, t.Name) }), nil
}

type mobbinResult struct {
	Content    []json.RawMessage `json:"content"`
	IsError    bool              `json:"isError"`
	Structured json.RawMessage   `json:"structuredContent,omitempty"`
}

var urlRe = regexp.MustCompile(`https?://[^\s"'<>\\)\]}]+`)

func (s *MobbinService) call(ctx context.Context, tool string, args json.RawMessage) (*mobbinResult, error) {
	if !slices.Contains(mobbinTools, tool) {
		return nil, jobErr(http.StatusBadRequest, "tool %q is not allowed (use %s)", tool, strings.Join(mobbinTools, ", "))
	}
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	res, err := s.rpc(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return nil, err
	}
	var r mobbinResult
	if err := json.Unmarshal(res, &r); err != nil {
		return nil, jobErr(http.StatusBadGateway, "Mobbin: the result is not correct")
	}
	s.remember(res)
	return &r, nil
}

// remember keeps the URLs of a result, for image.
func (s *MobbinService) remember(res []byte) {
	// A text block can hold JSON, so a character can be escaped two times.
	txt := strings.NewReplacer(`\\u0026`, "&", `\u0026`, "&", `\\/`, "/", `\/`, "/").Replace(string(res))
	s.urlMu.Lock()
	defer s.urlMu.Unlock()
	if s.urls == nil || len(s.urls) > maxMobbinURLs {
		s.urls = map[string]bool{}
	}
	for _, u := range urlRe.FindAllString(txt, -1) {
		s.urls[u] = true
	}
}

// image gets one picture from a result. The login does not go with it.
func (s *MobbinService) image(ctx context.Context, u string) ([]byte, string, error) {
	s.urlMu.Lock()
	ok := s.urls[u]
	s.urlMu.Unlock()
	if !ok || s.goodURL(u) != nil {
		return nil, "", jobErr(http.StatusNotFound, "this URL is not from a search result. Search again and use the image_url of the result")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	rq, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", jobErr(http.StatusBadRequest, "the URL is not correct")
	}
	c := http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 {
			return errors.New("too many redirects")
		}
		return s.goodURL(r.URL.String())
	}}
	resp, err := c.Do(rq)
	if err != nil {
		return nil, "", jobErr(http.StatusBadGateway, "get the picture: no answer")
	}
	defer resp.Body.Close()
	typ := resp.Header.Get("Content-Type")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(typ, "image/") {
		return nil, "", jobErr(http.StatusBadGateway, "get the picture: HTTP %d, type %q", resp.StatusCode, safetext.Cut(typ, 60))
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxMobbinImage+1))
	if err != nil || len(b) == 0 || len(b) > maxMobbinImage {
		return nil, "", jobErr(http.StatusBadGateway, "get the picture: it has a bad size or the connection was lost")
	}
	return b, typ, nil
}

// routes adds the API to mux.
func (s *MobbinService) routes(mux *http.ServeMux) {
	h := func(f func(w http.ResponseWriter, r *http.Request, k key.Key) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			g, err := s.Jobs.GrantOf(bearer(r))
			if err == nil && !listed(s.Agents, g.Key) {
				err = jobErr(http.StatusForbidden, "this agent cannot use Mobbin (the owner must add its ID to the Mobbin agents of the broker)")
			}
			if err == nil {
				err = f(w, r, g.Key)
			}
			if err != nil {
				jobReply(w, nil, err)
			}
		}
	}
	mux.HandleFunc("GET /v1/mobbin/tools", h(func(w http.ResponseWriter, r *http.Request, _ key.Key) error {
		t, err := s.tools(r.Context())
		if err == nil {
			jobReply(w, map[string]any{"tools": t}, nil)
		}
		return err
	}))
	mux.HandleFunc("POST /v1/mobbin", h(func(w http.ResponseWriter, r *http.Request, k key.Key) error {
		var rq struct {
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&rq); err != nil {
			return jobErr(http.StatusBadRequest, "read request: %v", err)
		}
		res, err := s.call(r.Context(), rq.Tool, rq.Arguments)
		if err != nil {
			log.Printf("mobbin: %q for %s %s: %v", safetext.Cut(rq.Tool, 40), k.Kind, k.TaskID, err)
			return err
		}
		log.Printf("mobbin: %s for %s %s: %d parts", rq.Tool, k.Kind, k.TaskID, len(res.Content))
		jobReply(w, res, nil)
		return nil
	}))
	mux.HandleFunc("GET /v1/mobbin/image", h(func(w http.ResponseWriter, r *http.Request, _ key.Key) error {
		b, typ, err := s.image(r.Context(), r.URL.Query().Get("url"))
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", typ)
		_, _ = w.Write(b)
		return nil
	}))
}
