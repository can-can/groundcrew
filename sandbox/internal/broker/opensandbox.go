package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// Sandboxes is the part of the OpenSandbox lifecycle and execd API the broker uses.
type Sandboxes interface {
	Create(ctx context.Context, spec CreateSpec) (string, error)
	Delete(ctx context.Context, id string) error
	Pause(ctx context.Context, id string) error
	Resume(ctx context.Context, id string) error
	List(ctx context.Context) ([]SandboxInfo, error)
	ExecdEndpoint(ctx context.Context, id string) (Endpoint, error)
	UploadFile(ctx context.Context, id, path string, mode os.FileMode, data []byte) error
}

// Volume is a PVC (Docker named volume) subPath mounted at MountPath.
type Volume struct {
	Name, ClaimName, SubPath, MountPath string
	ReadOnly                            bool
}

type NetworkRule struct {
	Action string `json:"action"`
	Target string `json:"target,omitempty"`
	Ports  []int  `json:"ports,omitempty"`
}

type NetworkPolicy struct {
	DefaultAction string        `json:"defaultAction"`
	Egress        []NetworkRule `json:"egress"`
}

type CreateSpec struct {
	Image         string
	Env           map[string]string
	Metadata      map[string]string
	Volumes       []Volume
	NetworkPolicy *NetworkPolicy
	CPU, Memory   string
}

type SandboxInfo struct {
	ID       string
	State    string
	Metadata map[string]string
	// CreatedAt is zero when the API gave no createdAt.
	CreatedAt time.Time
}

// Endpoint is an execd address as the lifecycle API returns it
// ("host:port/proxy/44772", no scheme) plus the headers execd needs.
type Endpoint struct {
	Addr   string
	Header http.Header
}

func (e Endpoint) HTTPURL(p string) string { return "http://" + e.Addr + p }
func (e Endpoint) WSURL(p string) string   { return "ws://" + e.Addr + p }

const execdPort = 44772

// DefaultNetworkPolicy denies all egress except the relay and the hosts claude, gh and npm need.
func DefaultNetworkPolicy(relayURL string) *NetworkPolicy {
	return NetworkPolicyFor(relayURL, wire.ProgramClaude)
}

// githubHosts are the hosts gh and git need, plus githubLogHosts.
// release-assets.githubusercontent.com is where GitHub sends a release asset
// download now (`gh release download`); objects.githubusercontent.com is the
// older host for it.
var githubHosts = append([]string{"github.com", "api.github.com", "codeload.github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com"}, githubLogHosts()...)

// githubLogHosts are the hosts that GitHub sends a CI log download to: the
// API answers "302" for run logs (results-receiver) and job logs (a storage
// account productionresultssa<N>, `gh run view --log-failed`). Without them an
// agent sees only the name of the failed step. A list of names, not a
// wildcard: *.blob.core.windows.net would open all Azure storage.
func githubLogHosts() []string {
	h := []string{"results-receiver.actions.githubusercontent.com", "pipelines.actions.githubusercontent.com"}
	for n := range githubLogAccounts {
		h = append(h, fmt.Sprintf("productionresultssa%d.blob.core.windows.net", n))
	}
	return h
}

// githubLogAccounts is how many productionresultssa<N> accounts are allowed (N
// from 0). GitHub picks N; seen on 2026-12-12: 3.
const githubLogAccounts = 32

// packageHosts are the hosts npm and pnpm need: web projects install, test and
// build in the sandbox.
var packageHosts = []string{"registry.npmjs.org"}

// modelHosts are the API hosts of each program. The Grok and Codex lists
// have no refresh host: these programs renew their login only in the sandbox
// of a renewal (renew.go).
var modelHosts = map[string][]string{
	wire.ProgramClaude: {"api.anthropic.com"},
	wire.ProgramCodex:  {"api.openai.com", "chatgpt.com"},
	wire.ProgramGrok:   {"api.x.ai", "cli-chat-proxy.grok.com"},
	wire.ProgramAgy:    {"cloudcode-pa.googleapis.com", "daily-cloudcode-pa.googleapis.com", "oauth2.googleapis.com", "www.googleapis.com", "generativelanguage.googleapis.com"},
}

// signInHosts are the hosts that the sign-in command of each program needs
// (`claude setup-token`, `codex login --device-auth`, `grok login
// --device-auth`). A sign-in sandbox can reach only these.
var signInHosts = map[string][]string{
	wire.ProgramClaude: {"platform.claude.com", "api.anthropic.com"},
	wire.ProgramCodex:  {"auth.openai.com"},
	wire.ProgramGrok:   {"auth.x.ai"},
	wire.ProgramAgy:    {"accounts.google.com", "oauth2.googleapis.com", "www.googleapis.com", "cloudcode-pa.googleapis.com", "antigravity.google"},
}

// SignInNetworkPolicy denies all egress except the sign-in hosts of prog.
// There is no relay, no GitHub and no package host in it.
func SignInNetworkPolicy(prog string) *NetworkPolicy { return onlyHosts(signInHosts[prog]) }

// onlyHosts denies all egress except hosts.
func onlyHosts(hosts []string) *NetworkPolicy {
	p := &NetworkPolicy{DefaultAction: "deny", Egress: []NetworkRule{}}
	for _, h := range hosts {
		p.Egress = append(p.Egress, NetworkRule{Action: "allow", Target: h})
	}
	return p
}

// NetworkPolicyFor denies all egress except the relay, the API hosts of
// prog, the GitHub hosts and the npm registry.
func NetworkPolicyFor(relayURL, prog string, extraURLs ...string) *NetworkPolicy {
	prog, _ = wire.ProgramOf(prog)
	p := &NetworkPolicy{DefaultAction: "deny"}
	// Allow each relay URL; URLs on the same IP share one rule with all ports.
	ipRule := map[string]int{} // IP -> index in p.Egress
	for _, raw := range append([]string{relayURL}, extraURLs...) {
		u, err := url.Parse(raw)
		if raw == "" || err != nil || u.Hostname() == "" {
			continue
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"https": "443"}[u.Scheme]
			if port == "" {
				port = "80"
			}
		}
		n, _ := strconv.Atoi(port)
		if net.ParseIP(u.Hostname()) != nil {
			if i, ok := ipRule[u.Hostname()]; ok {
				p.Egress[i].Ports = append(p.Egress[i].Ports, n)
				continue
			}
			ipRule[u.Hostname()] = len(p.Egress)
			p.Egress = append(p.Egress, NetworkRule{Action: "allow", Target: u.Hostname(), Ports: []int{n}})
		} else {
			// Domain rules cannot carry ports (lifecycle spec NetworkRule).
			p.Egress = append(p.Egress, NetworkRule{Action: "allow", Target: u.Hostname()})
		}
	}
	for _, h := range slices.Concat(modelHosts[prog], githubHosts, packageHosts) {
		p.Egress = append(p.Egress, NetworkRule{Action: "allow", Target: h})
	}
	return p
}

// Client calls the OpenSandbox lifecycle REST API (BaseURL ends in /v1) and execd.
type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client

	// ControlKey gives the key of the control tokens (LockService.ControlKey). With
	// nil or an empty key, the raw token of a new sandbox is in its metadata.
	ControlKey func() (string, error)

	mu     sync.Mutex
	tokens map[string]string // sandbox id -> raw execd token
	nonces map[string]string // sandbox id -> MetaExecdNonce
}

func NewClient(baseURL, apiKey string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), APIKey: apiKey, HTTP: http.DefaultClient, tokens: map[string]string{}, nonces: map[string]string{}}
}

type apiError struct {
	Status int
	Body   string
}

func (e *apiError) Error() string { return fmt.Sprintf("opensandbox: HTTP %d: %s", e.Status, e.Body) }

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	rq, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return err
	}
	rq.Header.Set("OPEN-SANDBOX-API-KEY", c.APIKey)
	if body != nil {
		rq.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(rq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return &apiError{resp.StatusCode, safetext.Body(b)}
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("opensandbox: decode %s %s: %w", method, path, err)
		}
	}
	return nil
}

// serverStart is how long a new run waits for a server that starts again: an
// update of Groundcrew can give the server a new container.
var serverStart = 30 * time.Second

// doSoon is do for a run that starts. While there is no connection to the
// server, it tries again: the server did not get the request.
func (c *Client) doSoon(ctx context.Context, method, path string, body any, out any) error {
	for end := time.Now().Add(serverStart); ; {
		err := c.do(ctx, method, path, body, out)
		var op *net.OpError
		if !errors.As(err, &op) || op.Op != "dial" || time.Now().After(end) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(500 * time.Millisecond):
		}
	}
}

type pvcJSON struct {
	ClaimName         string `json:"claimName"`
	CreateIfNotExists bool   `json:"createIfNotExists"`
}

type volumeJSON struct {
	Name      string  `json:"name"`
	PVC       pvcJSON `json:"pvc"`
	MountPath string  `json:"mountPath"`
	SubPath   string  `json:"subPath,omitempty"`
	ReadOnly  bool    `json:"readOnly,omitempty"`
}

type createJSON struct {
	Image struct {
		URI string `json:"uri"`
	} `json:"image"`
	Entrypoint     []string          `json:"entrypoint"`
	Env            map[string]string `json:"env"`
	Metadata       map[string]string `json:"metadata"`
	ResourceLimits map[string]string `json:"resourceLimits"`
	Volumes        []volumeJSON      `json:"volumes"`
	NetworkPolicy  *NetworkPolicy    `json:"networkPolicy"`
}

// createBody builds the POST /sandboxes body. It refuses a spec without a
// deny-by-default policy: a sandbox without one is not isolated (Task 3 V5).
func createBody(s CreateSpec, execdToken string) (*createJSON, error) {
	if s.NetworkPolicy == nil || s.NetworkPolicy.DefaultAction != "deny" {
		return nil, errors.New("opensandbox: create needs a networkPolicy with defaultAction deny")
	}
	b := &createJSON{
		Entrypoint:     []string{"tail", "-f", "/dev/null"},
		Env:            maps.Clone(s.Env),
		Metadata:       maps.Clone(s.Metadata),
		ResourceLimits: map[string]string{"cpu": s.CPU, "memory": s.Memory},
		NetworkPolicy:  s.NetworkPolicy,
	}
	if b.Env == nil {
		b.Env = map[string]string{}
	}
	if b.Metadata == nil {
		b.Metadata = map[string]string{}
	}
	b.Image.URI = s.Image
	b.Env[execdTokenEnv] = execdVerifier(execdToken)
	for _, v := range s.Volumes {
		b.Volumes = append(b.Volumes, volumeJSON{Name: v.Name, PVC: pvcJSON{ClaimName: v.ClaimName}, MountPath: v.MountPath, SubPath: v.SubPath, ReadOnly: v.ReadOnly})
	}
	return b, nil
}

func (c *Client) Create(ctx context.Context, s CreateSpec) (string, error) {
	key := ""
	if c.ControlKey != nil {
		var err error
		if key, err = c.ControlKey(); err != nil {
			return "", fmt.Errorf("the control token of the sandbox: %w", err)
		}
	}
	tok, label := newExecdToken(), MetaExecdToken
	value := tok
	if key != "" {
		label, value = MetaExecdNonce, newExecdToken()+"-"+controlID(key)
		tok = controlToken(key, value)
	}
	body, err := createBody(s, tok)
	if err != nil {
		return "", err
	}
	body.Metadata[label] = value
	var out struct {
		ID string `json:"id"`
	}
	if err := c.doSoon(ctx, http.MethodPost, "/sandboxes", body, &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", errors.New("opensandbox: create returned no id")
	}
	c.mu.Lock()
	c.tokens[out.ID] = tok
	c.mu.Unlock()
	return out.ID, nil
}

func (c *Client) Delete(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/sandboxes/"+url.PathEscape(id), nil, nil)
	if err == nil {
		c.mu.Lock()
		delete(c.tokens, id)
		delete(c.nonces, id)
		c.mu.Unlock()
	}
	return err
}

func (c *Client) Pause(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/sandboxes/"+url.PathEscape(id)+"/pause", nil, nil)
}

func (c *Client) Resume(ctx context.Context, id string) error {
	return c.doSoon(ctx, http.MethodPost, "/sandboxes/"+url.PathEscape(id)+"/resume", nil, nil)
}

// List returns all sandboxes and remembers what their metadata has for the control token.
func (c *Client) List(ctx context.Context) ([]SandboxInfo, error) {
	var out []SandboxInfo
	for page := 1; ; page++ {
		var r struct {
			Items []struct {
				ID     string `json:"id"`
				Status struct {
					State string `json:"state"`
				} `json:"status"`
				Metadata  map[string]string `json:"metadata"`
				CreatedAt string            `json:"createdAt"`
			} `json:"items"`
			Pagination struct {
				TotalItems int `json:"totalItems"`
			} `json:"pagination"`
		}
		if err := c.do(ctx, http.MethodGet, "/sandboxes?pageSize=100&page="+strconv.Itoa(page), nil, &r); err != nil {
			return nil, err
		}
		for _, it := range r.Items {
			out = append(out, SandboxInfo{ID: it.ID, State: it.Status.State, Metadata: it.Metadata, CreatedAt: parseTime(it.CreatedAt)})
			c.mu.Lock()
			if t := it.Metadata[MetaExecdToken]; t != "" {
				c.tokens[it.ID] = t
			} else if n := it.Metadata[MetaExecdNonce]; n != "" {
				c.nonces[it.ID] = n
			}
			c.mu.Unlock()
		}
		if len(r.Items) == 0 || len(out) >= r.Pagination.TotalItems {
			return out, nil
		}
	}
}

func (c *Client) ExecdEndpoint(ctx context.Context, id string) (Endpoint, error) {
	var r struct {
		Endpoint string `json:"endpoint"`
	}
	if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/sandboxes/%s/endpoints/%d", url.PathEscape(id), execdPort), nil, &r); err != nil {
		return Endpoint{}, err
	}
	if r.Endpoint == "" {
		return Endpoint{}, errors.New("opensandbox: empty execd endpoint")
	}
	c.mu.Lock()
	tok, nonce := c.tokens[id], c.nonces[id]
	c.mu.Unlock()
	if tok == "" && nonce != "" && c.ControlKey != nil {
		key, err := c.ControlKey()
		if err != nil {
			return Endpoint{}, fmt.Errorf("the control token of the sandbox: %w", err)
		}
		tok = controlToken(key, nonce)
	}
	return Endpoint{Addr: strings.TrimPrefix(r.Endpoint, "http://"), Header: execdHeader(tok)}, nil
}

// UploadFile writes data to path in the sandbox via execd POST /files/upload.
// execd creates missing parent dirs; mode is sent as octal digits (0600 -> 600).
func (c *Client) UploadFile(ctx context.Context, id, path string, mode os.FileMode, data []byte) error {
	ep, err := c.ExecdEndpoint(ctx, id)
	if err != nil {
		return err
	}
	meta, _ := json.Marshal(map[string]any{"path": path, "mode": octalDigits(mode)})
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, part := range []struct {
		name, ctype string
		data        []byte
	}{{"metadata", "application/json", meta}, {"file", "application/octet-stream", data}} {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, part.name, part.name))
		h.Set("Content-Type", part.ctype)
		w, err := mw.CreatePart(h)
		if err != nil {
			return err
		}
		_, _ = w.Write(part.data)
	}
	if err := mw.Close(); err != nil {
		return err
	}
	rq, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.HTTPURL("/files/upload"), &buf)
	if err != nil {
		return err
	}
	maps.Copy(rq.Header, ep.Header)
	rq.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.HTTP.Do(rq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("execd upload %s: HTTP %d: %s", path, resp.StatusCode, safetext.Body(b))
	}
	return nil
}

// maxDownload bounds a file that the broker reads from a sandbox.
const maxDownload = 1 << 20

// DownloadFile reads the file at path in the sandbox via execd GET
// /files/download. A file of more than maxDownload bytes is an error.
func (c *Client) DownloadFile(ctx context.Context, id, path string) ([]byte, error) {
	ep, err := c.ExecdEndpoint(ctx, id)
	if err != nil {
		return nil, err
	}
	rq, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.HTTPURL("/files/download?path="+url.QueryEscape(path)), nil)
	if err != nil {
		return nil, err
	}
	maps.Copy(rq.Header, ep.Header)
	resp, err := c.HTTP.Do(rq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// The body is not in the error: it can be a part of the file.
		return nil, fmt.Errorf("execd download %s: HTTP %d", path, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxDownload+1))
	if err != nil {
		return nil, fmt.Errorf("execd download %s: %w", path, err)
	}
	if len(b) > maxDownload {
		return nil, fmt.Errorf("execd download %s: the file has more than %d bytes", path, maxDownload)
	}
	return b, nil
}

func octalDigits(m os.FileMode) int {
	n, _ := strconv.Atoi(strconv.FormatUint(uint64(m.Perm()), 8))
	return n
}

// parseTime reads an RFC 3339 time; a bad or empty value gives the zero time.
func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}
