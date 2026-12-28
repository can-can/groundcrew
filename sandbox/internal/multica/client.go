package multica

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// Workspace is one workspace returned by GET /api/workspaces.
type Workspace struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// Runtime is one runtime returned by GET /api/runtimes.
type Runtime struct {
	ID         string `json:"id"`
	DaemonID   string `json:"daemon_id"`
	Provider   string `json:"provider"`
	Status     string `json:"status"`
	Visibility string `json:"visibility"`
	OwnerID    string `json:"owner_id"` // the user of the daemon token
	// DeviceInfo is "<name of the device> · <version of the daemon>".
	DeviceInfo string `json:"device_info"`
}

// Agent is one agent returned by GET /api/agents or PUT /api/agents/{id}.
type Agent struct {
	ID            string  `json:"id"`
	WorkspaceID   string  `json:"workspace_id"`
	Name          string  `json:"name"`
	RuntimeID     string  `json:"runtime_id"`
	Model         string  `json:"model"`
	ThinkingLevel string  `json:"thinking_level"`
	ServiceTier   string  `json:"service_tier"`
	ArchivedAt    *string `json:"archived_at"`
	OwnerID       string  `json:"owner_id"`
	Skills        []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"skills"` // also the skills that the token cannot open
}

// Skill is one skill of a workspace. ListSkills gives it with no
// Content, no Revision and no Files.
type Skill struct {
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Description string      `json:"description"`
	Content     string      `json:"content"` // the SKILL.md
	Revision    int64       `json:"revision"`
	CreatedBy   string      `json:"created_by"` // a user ID; empty: the user is gone
	Files       []SkillFile `json:"files"`
}

// SkillFile is a file of a skill, other than the SKILL.md.
type SkillFile struct {
	Path string `json:"path"`
}

// statusError is an answer of Multica that says no.
type statusError struct {
	What   string // the name of the request
	Status int
	Body   string // ": " and the start of the body, or empty; it has no token
}

func (e *statusError) Error() string {
	return fmt.Sprintf("multica: %s: HTTP %d%s", e.What, e.Status, e.Body)
}

// AgentRuntimeUpdate is the body of PUT /api/agents/{id}. Empty strings are
// sent explicitly because Multica treats thinking_level and service_tier as
// tri-state fields (omitted = preserve, "" = clear).
type AgentRuntimeUpdate struct {
	RuntimeID     string `json:"runtime_id"`
	Model         string `json:"model"`
	ThinkingLevel string `json:"thinking_level"`
	ServiceTier   string `json:"service_tier"`
}

// Client reads issues from the Multica backend with a bot PAT. It takes
// the address and the PAT of each request from the settings.
// Route and headers follow multica v0.13.0: GET /api/issues/{id} with
// "Authorization: Bearer mul_..." and "X-Workspace-ID" (server/cmd/server/router.go:2297,
// server/internal/cli/client.go:229-232).
type Client struct {
	from *Settings
	HTTP *http.Client
}

// NewClient makes a client that always uses the settings that are valid.
func NewClient(s *Settings) *Client {
	return &Client{from: s, HTTP: &http.Client{Timeout: requestLimit, CheckRedirect: redirect}}
}

// requestLimit is the time for one request of a Client.
const requestLimit = 30 * time.Second

// redirect permits a redirect only for a read, only to the same host
// name, and not from https to http. Without this rule, a write becomes a GET
// that does nothing and gives no error (301), or it goes with the token to a
// different place (307). A refused redirect is an error with its HTTP status.
func redirect(next *http.Request, via []*http.Request) error {
	first, last := via[0], via[len(via)-1]
	read := first.Method == http.MethodGet || first.Method == http.MethodHead
	if !read || len(via) >= 10 || !strings.EqualFold(next.URL.Hostname(), first.URL.Hostname()) ||
		last.URL.Scheme == "https" && next.URL.Scheme != "https" {
		return http.ErrUseLastResponse
	}
	return nil
}

// errNoSettings is the error of a request with no Multica settings.
var errNoSettings = errors.New("multica: there are no settings with a token for the broker")

// settings gives the settings for one request. ok is false when there is no
// Multica, or no token for the broker.
func (c *Client) settings() (cfg Config, ok bool) {
	if c == nil {
		return Config{}, false
	}
	cfg, ok = c.from.Get()
	return cfg, ok && cfg.BrokerToken != ""
}

// On tells if the client can make requests now.
func (c *Client) On() bool {
	_, ok := c.settings()
	return ok
}

// Status returns the lifecycle status of the issue: the legacy wire category
// status_category when the server sends it (a custom status maps to one of
// todo, in_progress, done, cancelled, ...), else the status key
// (server/internal/handler/issue.go:48-52). Errors never contain the PAT.
func (c *Client) Status(ctx context.Context, workspaceID, issueID string) (string, error) {
	var out struct {
		Status         string `json:"status"`
		StatusCategory string `json:"status_category"`
	}
	if err := c.get(ctx, workspaceID, "/api/issues/"+url.PathEscape(issueID), "issue status", &out); err != nil {
		return "", err
	}
	switch {
	case out.StatusCategory != "":
		return out.StatusCategory, nil
	case out.Status != "":
		return out.Status, nil
	}
	return "", errors.New("multica: issue has no status")
}

// maxBody is the most bytes of an answer that the broker reads.
const maxBody = 4 << 20

// maxLong is the same for the long answers: all agents with their
// instructions, and a full skill (Multica permits 9 MiB of text in it).
const maxLong = 32 << 20

// get reads the JSON at path into out. what names the data in errors.
func (c *Client) get(ctx context.Context, workspaceID, path, what string, out any) error {
	return c.getUpTo(ctx, maxBody, workspaceID, path, what, out)
}

// getUpTo is get for an answer of limit bytes at most.
func (c *Client) getUpTo(ctx context.Context, limit int64, workspaceID, path, what string, out any) error {
	cfg, ok := c.settings()
	if !ok {
		return errNoSettings
	}
	rq, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.BaseURL+path, nil)
	if err != nil {
		return errors.New("multica: bad request")
	}
	rq.Header.Set("Authorization", "Bearer "+cfg.BrokerToken)
	if workspaceID != "" {
		rq.Header.Set("X-Workspace-ID", workspaceID)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(rq)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("multica: %s request: %w", what, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return fmt.Errorf("multica: read %s: %w", what, err)
	}
	if resp.StatusCode != http.StatusOK {
		return &statusError{What: what, Status: resp.StatusCode}
	}
	if json.Unmarshal(body, out) != nil {
		return fmt.Errorf("multica: bad %s JSON", what)
	}
	return nil
}

// WakeIssue creates a one-shot event wakeup on issueID for agentID and triggers
// it immediately. The rule is NOT deleted after triggering because DELETE
// withdraws queued runs. Errors never contain the PAT.
func (c *Client) WakeIssue(ctx context.Context, workspaceID, issueID, agentID, instruction string) error {
	createReq := struct {
		AgentID          string   `json:"agent_id"`
		EventTypes       []string `json:"event_types"`
		ExpiresInSeconds int      `json:"expires_in_seconds"`
		Instruction      string   `json:"instruction"`
		Kind             string   `json:"kind"`
		Mode             string   `json:"mode"`
		Timezone         string   `json:"timezone"`
	}{
		AgentID:          agentID,
		EventTypes:       []string{"issue.metadata_changed"},
		ExpiresInSeconds: 300,
		Instruction:      instruction,
		Kind:             "event",
		Mode:             "once",
		Timezone:         "UTC",
	}
	var created struct {
		ID string `json:"id"`
	}
	issuePath := "/api/issues/" + url.PathEscape(issueID) + "/wakeups"
	if err := c.post(ctx, workspaceID, issuePath, "create wakeup", createReq, &created); err != nil {
		return err
	}
	if created.ID == "" {
		return errors.New("multica: create wakeup returned no id")
	}
	triggerPath := issuePath + "/" + url.PathEscape(created.ID) + "/trigger"
	return c.post(ctx, workspaceID, triggerPath, "trigger wakeup", struct{}{}, nil)
}

// CancelTask cancels the run taskID in workspaceID. A run that ended stays as it
// is.
func (c *Client) CancelTask(ctx context.Context, workspaceID, taskID string) error {
	return c.post(ctx, workspaceID, "/api/tasks/"+url.PathEscape(taskID)+"/cancel", "cancel run", struct{}{}, nil)
}

// PersonReplied tells if a person, not an agent, wrote a comment on the issue
// after since.
func (c *Client) PersonReplied(ctx context.Context, workspaceID, issueID string, since time.Time) (bool, error) {
	var out []struct {
		AuthorType string    `json:"author_type"`
		Type       string    `json:"type"`
		CreatedAt  time.Time `json:"created_at"`
		DeletedAt  *string   `json:"deleted_at"`
	}
	path := "/api/issues/" + url.PathEscape(issueID) + "/comments?summary=true&since=" + url.QueryEscape(since.UTC().Format(time.RFC3339Nano))
	if err := c.get(ctx, workspaceID, path, "comments", &out); err != nil {
		return false, err
	}
	for _, m := range out {
		if m.AuthorType == "member" && m.Type == "comment" && m.DeletedAt == nil && m.CreatedAt.After(since) {
			return true, nil
		}
	}
	return false, nil
}

// ListWorkspaces returns the workspaces visible to the bot PAT.
func (c *Client) ListWorkspaces(ctx context.Context) ([]Workspace, error) {
	var out []Workspace
	if err := c.get(ctx, "", "/api/workspaces", "workspaces", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListRuntimes returns the runtimes registered in workspaceID.
func (c *Client) ListRuntimes(ctx context.Context, workspaceID string) ([]Runtime, error) {
	var out []Runtime
	if err := c.get(ctx, workspaceID, "/api/runtimes", "runtimes", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListAgents returns the agents in workspaceID.
func (c *Client) ListAgents(ctx context.Context, workspaceID string) ([]Agent, error) {
	var out []Agent
	if err := c.getUpTo(ctx, maxLong, workspaceID, "/api/agents", "agents", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetAgent returns one agent in workspaceID.
func (c *Client) GetAgent(ctx context.Context, workspaceID, agentID string) (Agent, error) {
	var out Agent
	if err := c.get(ctx, workspaceID, "/api/agents/"+url.PathEscape(agentID), "agent", &out); err != nil {
		return Agent{}, err
	}
	return out, nil
}

// UpdateAgentRuntime updates an agent's runtime, model, thinking_level, and
// service_tier via PUT /api/agents/{id}.
func (c *Client) UpdateAgentRuntime(ctx context.Context, workspaceID, agentID string, upd AgentRuntimeUpdate) (Agent, error) {
	var out Agent
	if err := c.sendJSON(ctx, http.MethodPut, workspaceID, "/api/agents/"+url.PathEscape(agentID), "update agent", upd, &out); err != nil {
		return Agent{}, err
	}
	return out, nil
}

// ListAllAgents returns the agents in workspaceID that the token sees, the
// archived ones too.
func (c *Client) ListAllAgents(ctx context.Context, workspaceID string) ([]Agent, error) {
	var out []Agent
	if err := c.getUpTo(ctx, maxLong, workspaceID, "/api/agents?include_archived=true", "agents", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// UserID returns the user of the token.
func (c *Client) UserID(ctx context.Context) (string, error) {
	var out struct {
		ID string `json:"id"`
	}
	if err := c.get(ctx, "", "/api/me", "user", &out); err != nil {
		return "", err
	}
	if out.ID == "" {
		return "", errors.New("multica: the user has no id")
	}
	return out.ID, nil
}

// Role returns the role of a user in workspaceID: owner, admin, member or
// guest ("": the list does not have the user).
func (c *Client) Role(ctx context.Context, workspaceID, userID string) (string, error) {
	var out []struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
	}
	if err := c.get(ctx, workspaceID, "/api/workspaces/"+url.PathEscape(workspaceID)+"/members", "members", &out); err != nil {
		return "", err
	}
	for _, m := range out {
		if m.UserID == userID {
			return m.Role, nil
		}
	}
	return "", nil
}

// ListSkills returns the skills in workspaceID that the token sees, with no
// content and no revision.
func (c *Client) ListSkills(ctx context.Context, workspaceID string) ([]Skill, error) {
	var out []Skill
	if err := c.get(ctx, workspaceID, "/api/skills", "skills", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetSkill returns one skill with its content, its revision and its files.
func (c *Client) GetSkill(ctx context.Context, workspaceID, skillID string) (Skill, error) {
	var out Skill
	if err := c.getUpTo(ctx, maxLong, workspaceID, "/api/skills/"+url.PathEscape(skillID), "skill", &out); err != nil {
		return Skill{}, err
	}
	return out, nil
}

// DeleteSkill deletes a skill and takes it from all agents. Multica checks no
// revision here, so read the skill immediately before.
func (c *Client) DeleteSkill(ctx context.Context, workspaceID, skillID string) error {
	return c.sendJSON(ctx, http.MethodDelete, workspaceID, "/api/skills/"+url.PathEscape(skillID), "delete skill", nil, nil)
}

// RemoveAgentSkill takes one skill from an agent.
func (c *Client) RemoveAgentSkill(ctx context.Context, workspaceID, agentID, skillID string) error {
	return c.sendJSON(ctx, http.MethodDelete, workspaceID, "/api/agents/"+url.PathEscape(agentID)+"/skills/"+url.PathEscape(skillID), "remove skill", nil, nil)
}

// post sends in as JSON to path and decodes JSON into out (when non-nil).
// Errors never contain the PAT.
func (c *Client) post(ctx context.Context, workspaceID, path, what string, in, out any) error {
	return c.sendJSON(ctx, http.MethodPost, workspaceID, path, what, in, out)
}

// sendJSON sends in (nil: no body) with method, as post.
func (c *Client) sendJSON(ctx context.Context, method, workspaceID, path, what string, in, out any) error {
	cfg, ok := c.settings()
	if !ok {
		return errNoSettings
	}
	var payload []byte
	if in != nil {
		var err error
		if payload, err = marshalPlainJSON(in); err != nil {
			return fmt.Errorf("multica: encode %s: %w", what, err)
		}
	}
	rq, err := http.NewRequestWithContext(ctx, method, cfg.BaseURL+path, bytes.NewReader(payload))
	if err != nil {
		return errors.New("multica: bad request")
	}
	rq.Header.Set("Authorization", "Bearer "+cfg.BrokerToken)
	if workspaceID != "" {
		rq.Header.Set("X-Workspace-ID", workspaceID)
	}
	rq.Header.Set("Content-Type", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(rq)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("multica: %s request: %w", what, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return fmt.Errorf("multica: read %s: %w", what, err)
	}
	if resp.StatusCode/100 != 2 {
		return &statusError{What: what, Status: resp.StatusCode, Body: errBody(body, cfg.BrokerToken)}
	}
	if out != nil && json.Unmarshal(body, out) != nil {
		return fmt.Errorf("multica: bad %s JSON", what)
	}
	return nil
}

// marshalPlainJSON encodes v as JSON and does not change <, > and & to
// \u003c, \u003e and \u0026. That change makes each of these bytes 6 bytes,
// and the server refuses a wakeup body of more than 32768 bytes (multica
// v0.14.1 server/internal/handler/issue_wakeup.go:209).
func marshalPlainJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// maxErrBody is the most bytes of a response body that an error shows.
const maxErrBody = 200

// errBody gives the start of an error response body as one line
// (": <text>"), so the log shows why the server refused the request. It gives
// "" for an empty body. The PAT and other secret values are never in the text.
func errBody(body []byte, pat string) string {
	s := strings.ToValidUTF8(string(body), "")
	s = strings.ReplaceAll(s, pat, "[REDACTED]")
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if s == "" {
		return ""
	}
	return ": " + safetext.Cut(safetext.Body([]byte(s)), maxErrBody)
}
