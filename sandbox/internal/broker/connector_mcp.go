package broker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// The remote MCP servers of the owner. OpenConnector keeps the address, the key and the
// tools of each one, and it gives them to the agents as one more service. So the rules
// of a service are also good for an MCP server: who can use it, what agents can do with
// it, and the log of the calls. The broker keeps nothing about a server.

const mcpAPI = "/api/custom-mcp"

// NewMCP is an MCP server that the owner adds.
type NewMCP struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	Auth   string `json:"auth"`             // none, key or oauth
	Header string `json:"header,omitempty"` // for a key; "" is Authorization
	// Prefix is the text before the key in the header; nil is "Bearer " for
	// Authorization, and nothing for a different header.
	Prefix *string `json:"prefix,omitempty"`
	Key    string  `json:"key,omitempty"`
	// ClientID is for a server that does not make the OAuth app by itself.
	ClientID     string `json:"client_id,omitempty"`
	ClientSecret string `json:"client_secret,omitempty"`
}

// ConnectorMCP is what the page shows about an MCP server.
type ConnectorMCP struct {
	URL    string `json:"url"` // with no query: it can have a key
	Auth   string `json:"auth"`
	Header string `json:"header,omitempty"`
	// ReadAt is the time when the connector read the tools (zero: it did not).
	ReadAt time.Time `json:"read_at,omitzero"`
	Fault  bool      `json:"fault"` // the last read of the tools failed
}

type mcpHeader struct {
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
}

type mcpAuth struct {
	Type    string         `json:"type"` // none, headers or oauth2
	Headers []mcpHeader    `json:"headers,omitempty"`
	Client  *mcpAuthClient `json:"client,omitempty"`
}

type mcpAuthClient struct {
	ID     string `json:"clientId"`
	Secret string `json:"clientSecret,omitempty"`
}

// mcpServer is one MCP server in the form of the connector.
type mcpServer struct {
	Service   string            `json:"service"`
	Name      string            `json:"displayName"`
	Endpoint  string            `json:"endpoint"`
	Transport string            `json:"transport"`
	Auth      mcpAuth           `json:"auth"`
	SyncedAt  time.Time         `json:"syncedAt,omitzero"`
	SyncError string            `json:"syncError,omitempty"`
	Actions   []connectorAction `json:"actions,omitempty"`
}

func (m mcpServer) show() *ConnectorMCP {
	out := &ConnectorMCP{URL: m.Endpoint, Auth: "none", ReadAt: m.SyncedAt, Fault: m.SyncError != ""}
	if u, err := url.Parse(m.Endpoint); err == nil {
		u.RawQuery, u.User = "", nil
		out.URL = u.String()
	}
	switch m.Auth.Type {
	case "headers":
		out.Auth = "key"
		if len(m.Auth.Headers) > 0 {
			out.Header = m.Auth.Headers[0].Name
		}
	case "oauth2":
		out.Auth = "oauth"
	}
	return out
}

// mcpInput is a fault in one field of the form.
type mcpInput struct{ Field, Text string }

func (e *mcpInput) Error() string { return e.Text }

const mcpNoTools = "The server gave no tools. Make sure that the address is correct"

var (
	mcpHeaderRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	notMCPName  = regexp.MustCompile(`[^a-z0-9]+`)
)

// mcpServers gives the MCP servers of the owner by service. An old connector has none.
func (c *ConnectorAdmin) mcpServers(ctx context.Context) (map[string]mcpServer, error) {
	var list []mcpServer
	err := c.do(ctx, http.MethodGet, mcpAPI, nil, &list)
	var ue *upstreamError
	if errors.As(err, &ue) && ue.Status == http.StatusNotFound {
		return nil, nil
	}
	out := map[string]mcpServer{}
	for _, m := range list {
		out[m.Service] = m
	}
	return out, err
}

// forget makes the next request read the catalogue again.
func (c *ConnectorAdmin) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.catalog = nil
}

// mcpAddress checks the address of a server. The connector also takes http, but the
// key of the owner must not go through the internet as plain text.
func mcpAddress(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	switch {
	case err != nil || u.Host == "" || len(raw) > 2000:
		return "", &mcpInput{"url", "Give the full address of the server. It starts with https://"}
	case u.Scheme != "https":
		return "", &mcpInput{"url", "The address must start with https://"}
	case u.User != nil:
		return "", &mcpInput{"url", "The address must have no user name and no password. Give the key in its own field."}
	}
	u.Fragment = ""
	return u.String(), nil
}

// mcpService gives a service ID that no other service has: "deep_wiki".
func mcpService(name, address string, taken func(string) bool) string {
	slug := func(s string) string { return strings.Trim(notMCPName.ReplaceAllString(strings.ToLower(s), "_"), "_") }
	id := slug(name)
	if u, err := url.Parse(address); id == "" && err == nil {
		id = slug(u.Hostname()) // a name with no Latin letters
	}
	id = strings.TrimRight(id[:min(len(id), 60)], "_")
	for i, base := 1, id; taken(id); i++ {
		if id = base + "_mcp"; i > 1 {
			id = fmt.Sprintf("%s_mcp_%d", base, i)
		}
	}
	return id
}

// AddMCP adds an MCP server for nobody and with no right to change data. A server that
// gives no tools does not stay, so the owner can correct the form and try again. One
// with a sign-in stays: it gives its tools only after the sign-in.
func (c *ConnectorAdmin) AddMCP(ctx context.Context, in NewMCP) (service string, err error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || utf8.RuneCountInString(name) > 80 {
		return "", &mcpInput{"name", "Give a name with 1 to 80 characters."}
	}
	address, err := mcpAddress(in.URL)
	if err != nil {
		return "", err
	}
	m, key := mcpServer{Name: name, Endpoint: address, Transport: "streamable_http"}, strings.TrimSpace(in.Key)
	if u, err := url.Parse(address); err == nil && path.Base(u.Path) == "sse" {
		m.Transport = "sse" // the older form of MCP has this address
	}
	switch in.Auth {
	case "none":
		m.Auth.Type = "none"
	case "oauth":
		m.Auth.Type = "oauth2"
		if id := strings.TrimSpace(in.ClientID); id != "" {
			m.Auth.Client = &mcpAuthClient{ID: id, Secret: strings.TrimSpace(in.ClientSecret)}
		}
	case "key":
		h := mcpHeader{Name: cmp.Or(strings.TrimSpace(in.Header), "Authorization")}
		switch {
		case !mcpHeaderRe.MatchString(h.Name):
			return "", &mcpInput{"header", "The name of a header has only letters, digits and hyphens."}
		case in.Prefix != nil:
			h.Prefix = *in.Prefix
		case strings.EqualFold(h.Name, "Authorization"):
			h.Prefix = "Bearer "
		}
		if p := len(h.Prefix); p > 0 && len(key) >= p && strings.EqualFold(key[:p], h.Prefix) {
			key = strings.TrimSpace(key[p:]) // the owner copied the full value of the header
		}
		if key == "" {
			return "", &mcpInput{"key", "Give the key."}
		}
		m.Auth = mcpAuth{Type: "headers", Headers: []mcpHeader{h}}
	default:
		return "", &mcpInput{"auth", "Select how the server knows you."}
	}

	c.adding.Lock()
	defer c.adding.Unlock()
	if err := c.oldServices(ctx); err != nil {
		return "", err
	}
	c.forget()
	ps, err := c.providers(ctx)
	if err != nil {
		return "", err
	}
	same := func(p connectorProvider) bool { return strings.EqualFold(p.DisplayName, name) }
	if slices.ContainsFunc(ps, same) {
		return "", &mcpInput{"name", "There is a service with this name. Give a different name."}
	}
	m.Service = mcpService(name, address, func(id string) bool {
		return id == "log" || // GET /api/connectors/log is the log of the calls
			slices.ContainsFunc(ps, func(p connectorProvider) bool { return p.Service == id })
	})
	// The rules come first: a server with no key works at once.
	if err := c.resetRules(m.Service, &Access{}); err != nil {
		return "", err
	}
	defer c.forget()
	undo := func(cause error) (string, error) {
		// The person can close the page, and the server must not stay then.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		err := c.deleteMCP(ctx, m.Service)
		var ue *upstreamError
		if errors.As(err, &ue) && ue.Status == http.StatusNotFound { // the connector did not take it
			err = c.resetRules(m.Service, nil)
		}
		if err != nil {
			log.Printf("connectors: the MCP server %s, which gave no tools, stays in the connector: %v", m.Service, err)
		}
		return "", cause
	}
	var got mcpServer
	if err := c.do(ctx, http.MethodPost, mcpAPI, m, &got); err != nil {
		var ue *upstreamError
		if errors.As(err, &ue) && slices.Contains([]string{"invalid_input", "mcp_oauth_failed"}, ue.Code) {
			err = &mcpInput{"url", "The connector cannot use this server: " + ue.Msg}
		}
		return undo(err)
	}
	if in.Auth == "key" {
		if err := c.connect(ctx, m.Service, "custom_credential", map[string]string{m.Auth.Headers[0].Name: key}); err != nil {
			return undo(err)
		}
		if got, err = c.mcp(ctx, m.Service); err != nil {
			return undo(err)
		}
	}
	if in.Auth != "oauth" && (got.SyncError != "" || len(got.Actions) == 0) {
		if in.Auth == "key" {
			return undo(&mcpInput{"key", mcpNoTools + " and that the key is good."})
		}
		return undo(&mcpInput{"url", mcpNoTools + " and that the server needs no key."})
	}
	u, _ := url.Parse(address) // only the host: some addresses have a key in the path
	log.Printf("connectors: the owner added the MCP server %s (%s, %d tools)", m.Service, u.Host, len(got.Actions))
	return m.Service, nil
}

// mcp gives one MCP server.
func (c *ConnectorAdmin) mcp(ctx context.Context, service string) (m mcpServer, err error) {
	return m, c.do(ctx, http.MethodGet, mcpAPI+"/"+url.PathEscape(service), nil, &m)
}

// syncMCP reads the tools of a server again.
func (c *ConnectorAdmin) syncMCP(ctx context.Context, service string) error {
	defer c.forget()
	var m mcpServer
	if err := c.do(ctx, http.MethodPost, mcpAPI+"/"+url.PathEscape(service)+"/sync", struct{}{}, &m); err != nil {
		return notMCP(service, err)
	}
	if m.SyncError != "" {
		return &upstreamError{Status: http.StatusBadGateway, Msg: mcpNoTools + " and that the account is good."}
	}
	return nil
}

// notMCP is the text for a service of the catalogue in place of an MCP server.
func notMCP(service string, err error) error {
	var ue *upstreamError
	if errors.As(err, &ue) && ue.Status == http.StatusNotFound {
		return &upstreamError{Status: http.StatusNotFound, Msg: service + " is not an MCP server that you added"}
	}
	return err
}

// deleteMCP takes a server away, with its account, its rules and its list.
func (c *ConnectorAdmin) deleteMCP(ctx context.Context, service string) error {
	defer c.forget()
	if _, err := c.mcp(ctx, service); err != nil {
		return notMCP(service, err) // before the account goes
	}
	if err := c.remove(ctx, service, func(string) bool { return true }); err != nil {
		return err
	}
	if err := c.do(ctx, http.MethodDelete, mcpAPI+"/"+url.PathEscape(service), nil, nil); err != nil {
		return err
	}
	return c.resetRules(service, nil)
}

// resetRules makes a service read-only, and gives it the list a (nil: it has none).
func (c *ConnectorAdmin) resetRules(service string, a *Access) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.load()
	if _, ok := c.rules[service]; ok {
		delete(c.rules, service)
		c.save()
	}
	c.loadAccess()
	if c.access == nil {
		return nil
	}
	if delete(c.access, service); a != nil {
		c.access[service] = *a
	}
	if err := c.saveAccess(); err != nil {
		return fmt.Errorf("the broker cannot save the list of agents: %w", err)
	}
	return nil
}
