package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// The page Tools of the portal. The broker calls the admin API of
// OpenConnector for the owner, so the owner does not open the OpenConnector
// page. The broker also keeps two things of its own: the write rule of each
// service, and the log of the actions that agents ran.

// Write levels of a service. The default is ConnectorRead.
const (
	ConnectorRead  = "read"  // agents can run only read actions
	ConnectorWrite = "write" // read and write actions
	ConnectorAll   = "all"   // read, write and destructive actions
)

const (
	connectorCatalogLife = 10 * time.Minute
	connectorLogMax      = 500
	connectorAdminMax    = 64 << 10
)

// ConnectorCall is one action that an agent ran, or that the broker refused.
// It has no input and no output of the action.
type ConnectorCall struct {
	At       time.Time `json:"at"`
	KeyID    string    `json:"key_id"`
	Agent    string    `json:"agent"`
	Action   string    `json:"action"`
	Op       string    `json:"op"`              // read, write, destructive, or "" (not known)
	Status   int       `json:"status"`          // HTTP status of the connector; 403 when refused
	Refused  bool      `json:"refused"`         // the write rule refused it
	Millis   int64     `json:"millis"`          // time of the call
	ErrorMsg string    `json:"error,omitempty"` // short cause when the broker refused it
}

type connectorAction struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Op          string `json:"operationType"`
}

type connectorProvider struct {
	Service     string            `json:"service"`
	DisplayName string            `json:"displayName"`
	Categories  []string          `json:"categories"`
	AuthTypes   []string          `json:"authTypes"`
	Auth        []json.RawMessage `json:"auth"`
	HomepageURL string            `json:"homepageUrl"`
	Actions     []connectorAction `json:"actions"`
}

type connectorConnection struct {
	ID       string `json:"id"`
	Service  string `json:"service"`
	Name     string `json:"connectionName"`
	AuthType string `json:"authType"`
	Virtual  bool   `json:"virtual"`
	Profile  struct {
		DisplayName string `json:"displayName"`
	} `json:"profile"`
}

// ConnectorAdmin is the service behind the page Tools.
type ConnectorAdmin struct {
	BaseURL        string // the connector, for example http://connector:3000
	AdminTokenFile string // file with the admin token of the connector
	PageURL        string // the portal in the browser of the owner
	StateFile      string // write rules and the call log ("" keeps no file)
	HTTP           *http.Client
	Now            func() time.Time

	mu        sync.Mutex
	loaded    bool
	rules     map[string]string // service -> level
	calls     []ConnectorCall   // newest last
	catalog   []connectorProvider
	ops       map[string]string // action ID -> operation type
	open      map[string]bool   // the services that need no account
	catalogAt time.Time

	accessLoaded bool
	access       map[string]Access // service -> who can use it (nil: see oldServices)

	adding sync.Mutex // one new MCP server at a time
}

type connectorState struct {
	Rules map[string]string `json:"rules"`
	Calls []ConnectorCall   `json:"calls"`
}

// On tells if the page Tools can work.
func (c *ConnectorAdmin) On() bool {
	return c != nil && c.BaseURL != "" && c.AdminTokenFile != ""
}

func (c *ConnectorAdmin) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// load reads the state file once. Call it with c.mu held.
func (c *ConnectorAdmin) load() {
	if c.loaded {
		return
	}
	c.loaded = true
	c.rules = map[string]string{}
	if c.StateFile == "" {
		return
	}
	b, err := os.ReadFile(c.StateFile)
	if err != nil {
		return
	}
	var st connectorState
	if json.Unmarshal(b, &st) != nil {
		log.Printf("connectors: the state file %s is not good JSON; all services are read-only", c.StateFile)
		return
	}
	if st.Rules != nil {
		c.rules = st.Rules
	}
	c.calls = st.Calls
}

// save writes the state file. Call it with c.mu held.
func (c *ConnectorAdmin) save() {
	if c.StateFile == "" {
		return
	}
	b, err := json.Marshal(connectorState{Rules: c.rules, Calls: c.calls})
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(c.StateFile), 0o700); err != nil {
		log.Printf("connectors: %v", err)
		return
	}
	tmp := c.StateFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("connectors: %v", err)
		return
	}
	if err := os.Rename(tmp, c.StateFile); err != nil {
		log.Printf("connectors: %v", err)
	}
}

// Level gives the write level of service.
func (c *ConnectorAdmin) Level(service string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	if l := c.rules[service]; l == ConnectorWrite || l == ConnectorAll {
		return l
	}
	return ConnectorRead
}

// SetLevel sets the write level of service.
func (c *ConnectorAdmin) SetLevel(service, level string) error {
	if level != ConnectorRead && level != ConnectorWrite && level != ConnectorAll {
		return fmt.Errorf("level must be %s, %s or %s", ConnectorRead, ConnectorWrite, ConnectorAll)
	}
	if !validService(service) {
		return errors.New("bad service name")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	if level == ConnectorRead {
		delete(c.rules, service)
	} else {
		c.rules[service] = level
	}
	c.save()
	log.Printf("connectors: the owner set %s to %s", service, level)
	return nil
}

// validService accepts the names that the connector uses for services.
func validService(s string) bool {
	if s == "" || len(s) > 96 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// serviceOfAction gives the service of an action ID ("github.create_issue").
func serviceOfAction(id string) string {
	s, _, _ := strings.Cut(id, ".")
	return s
}

// Allow tells if an agent can run the action now. For an action that the
// catalog does not know, the answer is as for a destructive action.
func (c *ConnectorAdmin) Allow(ctx context.Context, actionID string) (op string, ok bool, why string) {
	op = c.opOf(ctx, actionID)
	service := serviceOfAction(actionID)
	level := c.Level(service)
	switch {
	case op == "read":
		return op, true, ""
	case op == "write" && (level == ConnectorWrite || level == ConnectorAll):
		return op, true, ""
	case level == ConnectorAll:
		return op, true, ""
	}
	kind := op
	if kind == "" {
		kind = "not known"
	}
	return op, false, fmt.Sprintf("the action %s changes data (type: %s) and the owner did not turn that on for %s: the owner can do it in the portal, page Tools", actionID, kind, service)
}

// Record adds one call to the log.
func (c *ConnectorAdmin) Record(call ConnectorCall) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	c.calls = append(c.calls, call)
	if len(c.calls) > connectorLogMax {
		c.calls = append([]ConnectorCall(nil), c.calls[len(c.calls)-connectorLogMax:]...)
	}
	c.save()
}

// Calls gives the newest calls first.
func (c *ConnectorAdmin) Calls(limit int) []ConnectorCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	out := make([]ConnectorCall, 0, limit)
	for i := len(c.calls) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, c.calls[i])
	}
	return out
}

func (c *ConnectorAdmin) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// upstreamError is an answer of the connector that is not a success.
type upstreamError struct {
	Status int
	Msg    string
	Code   string // the connector gives it; "" when the fault is not from the connector
}

func (e *upstreamError) Error() string { return e.Msg }

// do sends one request to the admin API of the connector. The answer body is
// decoded into out when out is not nil.
func (c *ConnectorAdmin) do(ctx context.Context, method, path string, in, out any) error {
	tok, err := os.ReadFile(c.AdminTokenFile)
	if err != nil || strings.TrimSpace(string(tok)) == "" {
		return &upstreamError{Status: 503, Msg: "the connector is not set up: the broker has no admin token for it"}
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	rq, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, body)
	if err != nil {
		return err
	}
	rq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	rq.Header.Set("Accept", "application/json")
	if in != nil {
		rq.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client().Do(rq)
	if err != nil {
		return &upstreamError{Status: 502, Msg: "the connector does not answer: " + safetext.Cause(err)}
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		msg, code := connectorMessage(b, resp.StatusCode)
		return &upstreamError{resp.StatusCode, msg, code}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// connectorMessage takes the message and the code out of an error answer of the
// connector. It has two forms: {"error":{"message":..}} and {"message":..}.
func connectorMessage(b []byte, status int) (msg, code string) {
	var v struct {
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(b, &v)
	switch {
	case v.Error.Message != "":
		return v.Error.Message, v.Error.Code
	case v.Message != "":
		return v.Message, ""
	}
	return "the connector answered HTTP " + strconv.Itoa(status), ""
}

// providers gives the catalog of the connector. It is large (all actions of
// all services), so the broker keeps it for some minutes.
func (c *ConnectorAdmin) providers(ctx context.Context) ([]connectorProvider, error) {
	c.mu.Lock()
	if c.catalog != nil && c.now().Sub(c.catalogAt) < connectorCatalogLife {
		p := c.catalog
		c.mu.Unlock()
		return p, nil
	}
	c.mu.Unlock()
	var ps []connectorProvider
	if err := c.do(ctx, http.MethodGet, "/api/providers", nil, &ps); err != nil {
		return nil, err
	}
	ops, open := map[string]string{}, map[string]bool{}
	for _, p := range ps {
		open[p.Service] = wayOf(p.AuthTypes) == "ready"
		for _, a := range p.Actions {
			ops[a.ID] = a.Op
		}
	}
	c.mu.Lock()
	c.catalog, c.ops, c.open, c.catalogAt = ps, ops, open, c.now()
	c.mu.Unlock()
	return ps, nil
}

// opOf gives the operation type of an action; "" when it is not known.
func (c *ConnectorAdmin) opOf(ctx context.Context, actionID string) string {
	if _, err := c.providers(ctx); err != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.ops[actionID] // an old catalog is better than none
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ops[actionID]
}

// agentConnection is the connection of a service that the agents use: a run of
// an action names no connection, and OpenConnector takes this one then.
const agentConnection = "default"

// randomName is a name that older versions of the broker gave a connection. They
// saved a key with a route of OpenConnector that makes a new random name for each
// key, so no agent could use it.
var randomName = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// connect saves the account data of the owner for the agents.
func (c *ConnectorAdmin) connect(ctx context.Context, service, authType string, values map[string]string) error {
	undo, err := c.newService(ctx, service)
	if err != nil {
		return err
	}
	in := map[string]any{"authType": authType, "connectionName": agentConnection, "values": values}
	if err := c.do(ctx, http.MethodPut, "/api/connections/"+url.PathEscape(service), in, nil); err != nil {
		undo()
		return err
	}
	if err := c.remove(ctx, service, randomName.MatchString); err != nil {
		log.Printf("connectors: an old key of %s stays in the connector: %v", service, err)
	}
	return nil
}

// remove takes the connections of a service away whose name is one that which
// selects. A service with no account has a virtual connection: it stays.
func (c *ConnectorAdmin) remove(ctx context.Context, service string, which func(name string) bool) error {
	var conns []connectorConnection
	if err := c.do(ctx, http.MethodGet, "/api/connections", nil, &conns); err != nil {
		return err
	}
	for _, cn := range conns {
		if cn.Service != service || cn.Virtual || !which(cn.Name) {
			continue
		}
		path := "/api/connections/" + url.PathEscape(service) + "?connectionName=" + url.QueryEscape(cn.Name)
		if err := c.do(ctx, http.MethodDelete, path, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

// ConnectorRow is one service in the list of the page.
type ConnectorRow struct {
	Service    string   `json:"service"`
	Name       string   `json:"name"`
	Categories []string `json:"categories"`
	AuthTypes  []string `json:"auth_types"`
	Actions    int      `json:"actions"`
	Connected  bool     `json:"connected"`
	Account    string   `json:"account,omitempty"`
	// Way is how the owner connects it: "ready" (no account is necessary),
	// "key" (an API key or a token), "oauth_app" (the owner's own OAuth app).
	Way   string `json:"way"`
	Level string `json:"level"`
	// Access tells which agents can use it.
	Access Access `json:"access"`
	// MCP is for an MCP server that the owner added.
	MCP *ConnectorMCP `json:"mcp,omitempty"`
}

func wayOf(authTypes []string) string {
	has := func(t string) bool {
		for _, a := range authTypes {
			if a == t {
				return true
			}
		}
		return false
	}
	switch {
	case has("no_auth"):
		return "ready"
	case has("api_key") || has("custom_credential"):
		return "key"
	}
	return "oauth_app"
}

// List gives the services for the page. q is a text filter, way is "" or one
// of the Way values, connected keeps only the connected services.
func (c *ConnectorAdmin) List(ctx context.Context, q, way string, connected bool, limit, offset int) (int, []ConnectorRow, error) {
	ps, err := c.providers(ctx)
	if err != nil {
		return 0, nil, err
	}
	var conns []connectorConnection
	if err := c.do(ctx, http.MethodGet, "/api/connections", nil, &conns); err != nil {
		return 0, nil, err
	}
	servers, err := c.mcpServers(ctx)
	if err != nil {
		return 0, nil, err
	}
	byService := map[string]connectorConnection{}
	for _, cn := range conns {
		if cn.Name == agentConnection {
			byService[cn.Service] = cn
		}
	}
	q = strings.ToLower(strings.TrimSpace(q))
	var rows []ConnectorRow
	for _, p := range ps {
		r := ConnectorRow{Service: p.Service, Name: p.DisplayName, Categories: p.Categories, AuthTypes: p.AuthTypes, Actions: len(p.Actions), Way: wayOf(p.AuthTypes), Level: c.Level(p.Service), Access: c.AccessOf(ctx, p.Service)}
		if m, ok := servers[p.Service]; ok {
			r.MCP = m.show()
		}
		if cn, ok := byService[p.Service]; ok {
			r.Connected, r.Account = true, cn.Profile.DisplayName
		}
		// An MCP server that waits for its sign-in is in the list too: the owner added it.
		if connected && !r.Connected && r.MCP == nil {
			continue
		}
		if way != "" && r.Way != way {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(p.Service+" "+p.DisplayName+" "+strings.Join(p.Categories, " ")), q) {
			continue
		}
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Connected != rows[j].Connected {
			return rows[i].Connected
		}
		return strings.ToLower(rows[i].Name) < strings.ToLower(rows[j].Name)
	})
	total := len(rows)
	if offset > total {
		offset = total
	}
	rows = rows[offset:]
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	if rows == nil {
		rows = []ConnectorRow{}
	}
	return total, rows, nil
}

// ConnectorDetail is one service with what the owner needs to connect it.
type ConnectorDetail struct {
	ConnectorRow
	Homepage string            `json:"homepage,omitempty"`
	Auth     []json.RawMessage `json:"auth"` // the sign-in forms that the service has
	OAuth    *ConnectorOAuth   `json:"oauth,omitempty"`
	Items    []connectorAction `json:"action_list"`
}

// ConnectorOAuth is the state of the owner's OAuth app for a service.
type ConnectorOAuth struct {
	Configured  bool     `json:"configured"`
	ClientID    string   `json:"client_id,omitempty"`
	RedirectURI string   `json:"redirect_uri"` // the owner copies it into the OAuth app
	Missing     []string `json:"missing"`
	Scopes      []string `json:"scopes"`
	// NeedsSecret is false for a public client: the app has a client ID only.
	NeedsSecret bool `json:"needs_secret"`
	// Fields are more values of the app that the service needs (for example a
	// subdomain), in the form of the connector: key, label, inputType,
	// required, secret, placeholder, description, defaultValue.
	Fields json.RawMessage `json:"fields,omitempty"`
	// Extra has the saved values of the fields that are not secret.
	Extra map[string]string `json:"extra,omitempty"`
	// Setup has the steps of the service to make the app (docsUrl, steps).
	Setup json.RawMessage `json:"setup,omitempty"`
}

// Detail gives one service.
func (c *ConnectorAdmin) Detail(ctx context.Context, service string) (*ConnectorDetail, error) {
	_, rows, err := c.List(ctx, "", "", false, 0, 0)
	if err != nil {
		return nil, err
	}
	ps, _ := c.providers(ctx)
	for i, p := range ps {
		if p.Service != service {
			continue
		}
		d := &ConnectorDetail{Homepage: p.HomepageURL, Auth: p.Auth, Items: ps[i].Actions}
		for _, r := range rows {
			if r.Service == service {
				d.ConnectorRow = r
			}
		}
		for _, t := range p.AuthTypes {
			if t != "oauth2" {
				continue
			}
			var cfgs []struct {
				Service     string            `json:"service"`
				Configured  bool              `json:"configured"`
				ClientID    *string           `json:"clientId"`
				RedirectURI string            `json:"expectedRedirectUri"`
				Missing     []string          `json:"missingFields"`
				Scopes      []string          `json:"effectiveScopes"`
				Extra       map[string]string `json:"extra"`
				Auth        struct {
					Method string          `json:"tokenEndpointAuthMethod"`
					Fields json.RawMessage `json:"clientConfigFields"`
					Setup  json.RawMessage `json:"clientSetup"`
				} `json:"auth"`
			}
			if err := c.do(ctx, http.MethodGet, "/api/oauth/configs", nil, &cfgs); err != nil {
				return nil, err
			}
			for _, cf := range cfgs {
				if cf.Service == service {
					o := &ConnectorOAuth{Configured: cf.Configured, RedirectURI: cf.RedirectURI, Missing: cf.Missing, Scopes: cf.Scopes,
						NeedsSecret: cf.Auth.Method != "none", Fields: cf.Auth.Fields, Extra: cf.Extra, Setup: cf.Auth.Setup}
					if cf.ClientID != nil {
						o.ClientID = *cf.ClientID
					}
					d.OAuth = o
				}
			}
		}
		return d, nil
	}
	return nil, &upstreamError{Status: 404, Msg: "there is no service " + service}
}

// routes adds the API of the page Tools to the page mux. auth is the
// owner check of the page.
func (c *ConnectorAdmin) routes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	fail := func(w http.ResponseWriter, err error) {
		var in *mcpInput
		if errors.As(err, &in) {
			adminReply(w, http.StatusBadRequest, map[string]string{"error": in.Text, "field": in.Field})
			return
		}
		var ue *upstreamError
		if errors.As(err, &ue) {
			status := ue.Status
			if status == http.StatusUnauthorized {
				status = http.StatusBadGateway // not a sign-in problem of the portal
			}
			adminFail(w, status, ue.Msg)
			return
		}
		adminFail(w, http.StatusBadRequest, err.Error())
	}
	read := func(w http.ResponseWriter, r *http.Request, v any) bool {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, connectorAdminMax)).Decode(v); err != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return false
		}
		return true
	}
	service := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		s := r.PathValue("service")
		if !validService(s) {
			adminFail(w, http.StatusBadRequest, "bad service name")
			return "", false
		}
		return s, true
	}
	mux.HandleFunc("GET /api/connectors", auth(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		if limit <= 0 || limit > 200 {
			limit = 50
		}
		if offset < 0 {
			offset = 0
		}
		total, rows, err := c.List(r.Context(), q.Get("q"), q.Get("way"), q.Get("connected") == "1", limit, offset)
		if err != nil {
			fail(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]any{"total": total, "items": rows})
	}))
	// A new MCP server.
	mux.HandleFunc("POST /api/connectors", auth(func(w http.ResponseWriter, r *http.Request) {
		var in NewMCP
		if !read(w, r, &in) {
			return
		}
		s, err := c.AddMCP(r.Context(), in)
		if err != nil {
			fail(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]string{"service": s})
	}))
	for name, do := range map[string]func(context.Context, string) error{"sync": c.syncMCP, "delete": func(ctx context.Context, s string) error {
		err := c.deleteMCP(ctx, s)
		if err == nil {
			log.Printf("connectors: the owner deleted the MCP server %s", s)
		}
		return err
	}} {
		mux.HandleFunc("POST /api/connectors/{service}/"+name, auth(func(w http.ResponseWriter, r *http.Request) {
			s, ok := service(w, r)
			if !ok {
				return
			}
			if err := do(r.Context(), s); err != nil {
				fail(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
	}
	mux.HandleFunc("GET /api/connectors/log", auth(func(w http.ResponseWriter, r *http.Request) {
		adminReply(w, http.StatusOK, map[string]any{"calls": c.Calls(100)})
	}))
	mux.HandleFunc("GET /api/connectors/{service}", auth(func(w http.ResponseWriter, r *http.Request) {
		s, ok := service(w, r)
		if !ok {
			return
		}
		d, err := c.Detail(r.Context(), s)
		if err != nil {
			fail(w, err)
			return
		}
		adminReply(w, http.StatusOK, d)
	}))
	// An API key or a token of the owner. The broker passes it on and does
	// not keep it; the connector checks it and keeps it encrypted.
	mux.HandleFunc("POST /api/connectors/{service}/key", auth(func(w http.ResponseWriter, r *http.Request) {
		s, ok := service(w, r)
		if !ok {
			return
		}
		var in struct {
			APIKey string            `json:"api_key"`
			Extra  map[string]string `json:"extra,omitempty"`
		}
		if !read(w, r, &in) {
			return
		}
		if strings.TrimSpace(in.APIKey) == "" {
			adminFail(w, http.StatusBadRequest, "the key is empty")
			return
		}
		values := map[string]string{}
		for k, v := range in.Extra {
			values[k] = v
		}
		values["apiKey"] = strings.TrimSpace(in.APIKey)
		if err := c.connect(r.Context(), s, "api_key", values); err != nil {
			fail(w, err)
			return
		}
		log.Printf("connectors: the owner connected %s with a key", s)
		w.WriteHeader(http.StatusNoContent)
	}))
	// Account data in named fields (a "custom credential" of the connector,
	// for example a GitHub App installation). The broker passes the values on
	// and does not keep them.
	mux.HandleFunc("POST /api/connectors/{service}/credential", auth(func(w http.ResponseWriter, r *http.Request) {
		s, ok := service(w, r)
		if !ok {
			return
		}
		var in struct {
			Values map[string]string `json:"values"`
		}
		if !read(w, r, &in) {
			return
		}
		values := map[string]string{}
		for k, v := range in.Values {
			if k = strings.TrimSpace(k); k != "" && strings.TrimSpace(v) != "" {
				values[k] = strings.TrimSpace(v)
			}
		}
		if len(values) == 0 || len(values) > 32 {
			adminFail(w, http.StatusBadRequest, "fill in the fields")
			return
		}
		if err := c.connect(r.Context(), s, "custom_credential", values); err != nil {
			fail(w, err)
			return
		}
		log.Printf("connectors: the owner connected %s with account data (%d fields)", s, len(values))
		// The connector checks no key of an MCP server, and it reads the tools only
		// after the first one.
		var ue *upstreamError
		if err := c.syncMCP(r.Context(), s); err != nil && !(errors.As(err, &ue) && ue.Status == http.StatusNotFound) {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	// The owner's own OAuth app for a service (client ID and secret).
	mux.HandleFunc("POST /api/connectors/{service}/oauth-app", auth(func(w http.ResponseWriter, r *http.Request) {
		s, ok := service(w, r)
		if !ok {
			return
		}
		var in struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
			// More values of the app, by the field keys of the service.
			Extra       map[string]string `json:"extra"`
			SecretExtra map[string]string `json:"secret_extra"`
		}
		if !read(w, r, &in) {
			return
		}
		if strings.TrimSpace(in.ClientID) == "" {
			adminFail(w, http.StatusBadRequest, "the client ID is empty")
			return
		}
		body := map[string]any{"clientId": strings.TrimSpace(in.ClientID)}
		if strings.TrimSpace(in.ClientSecret) != "" {
			body["clientSecret"] = strings.TrimSpace(in.ClientSecret)
		}
		for name, m := range map[string]map[string]string{"extra": in.Extra, "secretExtra": in.SecretExtra} {
			vals := map[string]string{}
			for k, v := range m {
				if k = strings.TrimSpace(k); k != "" && strings.TrimSpace(v) != "" && len(vals) < 32 {
					vals[k] = strings.TrimSpace(v)
				}
			}
			if len(vals) > 0 {
				body[name] = vals
			}
		}
		if err := c.do(r.Context(), http.MethodPut, "/api/oauth/configs/"+url.PathEscape(s), body, nil); err != nil {
			fail(w, err)
			return
		}
		log.Printf("connectors: the owner set the OAuth app of %s", s)
		w.WriteHeader(http.StatusNoContent)
	}))
	// Start the OAuth sign-in at the service. The answer has the link that
	// the browser of the owner opens. After the sign-in the service sends the
	// browser back to the page of the service, or to the onboarding (from). An
	// address does not come from the request.
	mux.HandleFunc("POST /api/connectors/{service}/connect", auth(func(w http.ResponseWriter, r *http.Request) {
		s, ok := service(w, r)
		if !ok {
			return
		}
		var in struct {
			From string `json:"from"`
		}
		if r.ContentLength != 0 && !read(w, r, &in) {
			return
		}
		back := "/#tools/" + s
		switch in.From {
		case "":
		case "onboarding":
			back = "/#onboarding/tools/" + s
		default:
			adminFail(w, http.StatusBadRequest, `"from" can only be "onboarding"`)
			return
		}
		undo, err := c.newService(r.Context(), s)
		if err != nil {
			fail(w, err)
			return
		}
		var out struct {
			URL string `json:"authorizationUrl"`
		}
		body := map[string]any{"service": s, "connectionName": agentConnection, "returnUri": strings.TrimRight(c.PageURL, "/") + back}
		if err := c.do(r.Context(), http.MethodPost, "/api/oauth/connection-requests", body, &out); err != nil {
			undo()
			fail(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]string{"url": out.URL})
	}))
	mux.HandleFunc("POST /api/connectors/{service}/disconnect", auth(func(w http.ResponseWriter, r *http.Request) {
		s, ok := service(w, r)
		if !ok {
			return
		}
		if err := c.remove(r.Context(), s, func(string) bool { return true }); err != nil {
			fail(w, err)
			return
		}
		log.Printf("connectors: the owner disconnected %s", s)
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /api/connectors/{service}/level", auth(func(w http.ResponseWriter, r *http.Request) {
		s, ok := service(w, r)
		if !ok {
			return
		}
		var in struct {
			Level string `json:"level"`
		}
		if !read(w, r, &in) {
			return
		}
		if err := c.SetLevel(s, in.Level); err != nil {
			adminFail(w, http.StatusBadRequest, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /api/connectors/{service}/access", auth(func(w http.ResponseWriter, r *http.Request) {
		s, ok := service(w, r)
		if !ok {
			return
		}
		var in struct {
			Access
			Was *Access `json:"was"`
		}
		if !read(w, r, &in) {
			return
		}
		if err := c.oldServices(r.Context()); err != nil {
			fail(w, err)
			return
		}
		err := c.SetAccess(r.Context(), s, in.Access, in.Was)
		if errors.Is(err, errOldList) {
			adminFail(w, http.StatusConflict, err.Error())
			return
		}
		if err != nil {
			adminFail(w, http.StatusBadRequest, err.Error())
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	// The service sends the browser of the owner back to this path after an
	// OAuth sign-in. It has no owner check: it is a browser redirect from the
	// service, and the connector checks its state value. Only GET, only this
	// one path, and no header of the portal goes on.
	mux.Handle("GET /oauth/callback", c.callbackProxy())
}

func (c *ConnectorAdmin) callbackProxy() http.Handler {
	target, err := url.Parse(strings.TrimRight(c.BaseURL, "/"))
	if err != nil || target.Host == "" {
		return http.NotFoundHandler()
	}
	return &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Header = http.Header{"Accept": pr.In.Header.Values("Accept")}
			pr.Out.Host = pr.In.Host // the connector builds links from its ORIGIN setting
		},
		ModifyResponse: func(resp *http.Response) error {
			c.forget() // an MCP server gives its tools after the sign-in
			resp.Header.Del("Set-Cookie")
			return nil
		},
	}
}
