package multica

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/multica/brief"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
	"github.com/can-can/groundcrew/sandbox/internal/tasktool"
)

const (
	toolAnswerMaxBytes    = 900 << 10 // stay under broker's 1 MiB adapterAnswerMax
	toolCommentsMaxBytes  = 200 << 10
	toolMaxFileBytes      = 50 << 20
	toolMaxRefusalRunes   = 1000
	toolReadBodyCap       = 8 << 20
	toolClientCaps        = "stable_attachment_urls,workspace-guests-v1"
	errUnknownRunRefused  = "This run ended, or the adapter does not know it."
	errChatNoTaskRefused  = "This run is a chat: it has no task."
	errTokenInvalidRefuse = "This run ended, or its Multica token is not valid."
)

var (
	issueKeyRe          = regexp.MustCompile(`^[A-Za-z0-9]+-[1-9][0-9]*$`)
	issueKeySearchRe    = regexp.MustCompile(`\b[A-Z][A-Z0-9]*-[1-9][0-9]*\b`)
	uuidSearchRe        = regexp.MustCompile(`\b[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}\b`)
	errDownloadTooLarge = errors.New("file is larger than 50 MB")
)

type refusedError string

func (e refusedError) Error() string { return string(e) }

// taskTool handles adapter.TaskToolMethod ("task.tool") for a run whose
// task-scoped Multica token is held by RunTokenStore.
func (p *Platform) taskTool(ctx context.Context, params adapter.ToolParams) (adapter.ToolResult, error) {
	if p.Runs == nil {
		return adapter.ToolResult{Refused: errUnknownRunRefused}, nil
	}
	rec, ok := p.Runs.Get(params.ExternalRunID)
	if !ok || !recordMatchesKey(rec, params.Key) {
		return adapter.ToolResult{Refused: errUnknownRunRefused}, nil
	}
	cfg, cfgOK := p.Set.Get()
	if !cfgOK || cfg.BaseURL == "" {
		return adapter.ToolResult{}, errNoSettings
	}

	var args map[string]any
	if len(bytes.TrimSpace(params.Args)) > 0 {
		if err := json.Unmarshal(params.Args, &args); err != nil {
			return adapter.ToolResult{Refused: "Bad operation arguments."}, nil
		}
	}
	if args == nil {
		args = map[string]any{}
	}

	tc := &toolClient{
		baseURL:       cfg.BaseURL,
		token:         rec.Token,
		workspaceID:   rec.WorkspaceID,
		agentID:       rec.AgentID,
		externalRunID: params.ExternalRunID,
		httpClient:    p.toolHTTP(),
		deleteRun:     func() { _ = p.Runs.Delete(params.ExternalRunID) },
		scrubTokens:   []string{rec.Token, cfg.BrokerToken, cfg.DaemonToken},
	}

	work := func(ctx context.Context) (adapter.ToolResult, error) {
		res, err := p.dispatchTool(ctx, tc, rec, params, args)
		var ref refusedError
		if errors.As(err, &ref) {
			res, err = adapter.ToolResult{Refused: ref.Error()}, nil
		}
		if err != nil && !errors.Is(err, adapter.ErrUnsupported) && ctx.Err() == nil {
			log.Printf("multica: gc-task %s: %s", params.Op, requestFault(err))
		}
		return scrubToolResult(res, tc.scrubTokens), err
	}
	if params.RequestID == "" || !changes(tasktool.Op(params.Op), args) {
		return work(ctx)
	}
	return p.answers.do(ctx, params.ExternalRunID+" "+params.RequestID, p.clock(), work)
}

// requestFault gives the text of err for the log, with no address: it has the words of the agent.
func requestFault(err error) string {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	return firstRunes(err.Error(), 300)
}

func (p *Platform) toolHTTP() *http.Client {
	if p.C != nil && p.C.HTTP != nil {
		return p.C.HTTP
	}
	return &http.Client{Timeout: requestLimit, CheckRedirect: redirect}
}

func recordMatchesKey(rec RunRecord, k adapter.Key) bool {
	if rec.WorkspaceID != k.Scope || rec.AgentID != k.Agent || rec.TaskID != k.TaskID {
		return false
	}
	return rec.Kind == "" || rec.Kind == string(k.Kind)
}

func (p *Platform) dispatchTool(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	op := tasktool.Op(params.Op)
	switch op {
	case tasktool.Show:
		return p.toolShow(ctx, tc, rec, params, args)
	case tasktool.Comments:
		return p.toolComments(ctx, tc, rec, params, args)
	case tasktool.Comment:
		return p.toolComment(ctx, tc, rec, params, args)
	case tasktool.Outcome:
		return p.toolOutcome(ctx, tc, rec, params, args)
	case tasktool.History:
		return p.toolHistory(ctx, tc, rec, params, args)
	case tasktool.Status:
		return p.toolStatus(ctx, tc, rec, params, args)
	case tasktool.Wake:
		switch strArg(args, tasktool.ArgAction) {
		case "list", "get":
			return p.toolWakeRead(ctx, tc, rec, params, args)
		case "off":
			return p.toolWakeOff(ctx, tc, rec, params, args)
		case "check":
			return p.toolWakeCheck(ctx, tc, rec, params, args)
		case "create":
			return p.toolWakeCreate(ctx, tc, rec, params, args)
		default:
			return adapter.ToolResult{}, adapter.ErrUnsupported
		}
	case tasktool.File:
		return p.toolFile(ctx, tc, args)
	case tasktool.Attach:
		return p.toolAttach(ctx, tc, rec, params)
	case tasktool.Find:
		return p.toolFind(ctx, tc, args)
	case tasktool.Ask:
		return p.toolAsk(ctx, tc, rec, params, args)
	case tasktool.People:
		return p.toolPeople(ctx, tc)
	case tasktool.Create:
		return p.toolCreate(ctx, tc, rec, params, args)
	case tasktool.Doc:
		return p.toolDoc(ctx, tc, args)
	default:
		return adapter.ToolResult{}, adapter.ErrUnsupported
	}
}

type toolClient struct {
	baseURL       string
	token         string
	workspaceID   string
	agentID       string
	externalRunID string
	httpClient    *http.Client
	deleteRun     func()
	scrubTokens   []string
}

func (tc *toolClient) setHeaders(rq *http.Request) {
	rq.Header.Set("Authorization", "Bearer "+tc.token)
	rq.Header.Set("X-Workspace-ID", tc.workspaceID)
	if tc.agentID != "" {
		rq.Header.Set("X-Agent-ID", tc.agentID)
	}
	if tc.externalRunID != "" {
		rq.Header.Set("X-Task-ID", tc.externalRunID)
	}
	rq.Header.Set("X-Client-Capabilities", toolClientCaps)
	rq.Header.Set("X-Client-Platform", "cli")
	rq.Header.Set("X-Client-Version", "groundcrew")
	rq.Header.Set("X-Client-OS", "linux")
}

func (tc *toolClient) doRaw(ctx context.Context, method, path string, extraHeaders map[string]string, in any) (int, http.Header, []byte, error) {
	var body io.Reader
	if in != nil {
		b, err := marshalPlainJSON(in)
		if err != nil {
			return 0, nil, nil, err
		}
		body = bytes.NewReader(b)
	}
	rq, err := http.NewRequestWithContext(ctx, method, tc.baseURL+path, body)
	if err != nil {
		return 0, nil, nil, err
	}
	tc.setHeaders(rq)
	if in != nil {
		rq.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		rq.Header.Set(k, v)
	}
	resp, err := tc.httpClient.Do(rq)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, toolReadBodyCap))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	return resp.StatusCode, resp.Header, raw, nil
}

func (tc *toolClient) doJSON(ctx context.Context, method, path string, extraHeaders map[string]string, in any, out any, notFoundTask string) (http.Header, error) {
	status, hdrs, raw, err := tc.doRaw(ctx, method, path, extraHeaders, in)
	if err != nil {
		return nil, err
	}
	if status/100 != 2 {
		return hdrs, tc.httpError(status, raw, notFoundTask)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return hdrs, fmt.Errorf("multica: bad JSON answer: %w", err)
		}
	}
	return hdrs, nil
}

func (tc *toolClient) httpError(status int, body []byte, notFoundTask string) error {
	switch {
	case status == http.StatusUnauthorized:
		if tc.deleteRun != nil {
			tc.deleteRun()
		}
		return refusedError(errTokenInvalidRefuse)
	case status == http.StatusNotFound && notFoundTask != "":
		return refusedError(fmt.Sprintf("There is no task %s in this workspace.", notFoundTask))
	case status == http.StatusTooManyRequests || status >= 500:
		return fmt.Errorf("multica: HTTP %d", status)
	case status >= 400 && status < 500:
		msg := extractMulticaError(body)
		if msg == "" {
			msg = fmt.Sprintf("Multica refused the request (HTTP %d).", status)
		}
		return refusedError(brief.Message(multicaOptions.Replace(msg)))
	default:
		return fmt.Errorf("multica: HTTP %d", status)
	}
}

// multicaOptions replaces the options of the multica program in a refusal.
var multicaOptions = strings.NewReplacer(
	"parent_id (--parent)", "--reply-to",
	" Set allow_duplicate=true or use --allow-duplicate to create another.", "",
)

func extractMulticaError(body []byte) string {
	var parsed struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		if s := strings.TrimSpace(cmp.Or(parsed.Error, parsed.Message)); s != "" {
			return s
		}
	}
	s := strings.ToValidUTF8(string(body), "")
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
}

// scrubToolResult passes every outgoing answer through one scrubber so neither
// Multica tokens nor the task token of the run can leave the adapter.
func scrubToolResult(res adapter.ToolResult, tokens []string) adapter.ToolResult {
	if len(res.Result) > 0 {
		res.Result = json.RawMessage(scrubText(string(res.Result), tokens))
	}
	if res.Refused != "" {
		s := scrubText(res.Refused, tokens)
		s = safetext.Secrets(s)
		res.Refused = firstRunes(strings.TrimSpace(s), toolMaxRefusalRunes)
	}
	return res
}

func scrubText(s string, tokens []string) string {
	for _, tok := range tokens {
		if tok != "" {
			s = strings.ReplaceAll(s, tok, "[REDACTED]")
		}
	}
	return tokenRe.ReplaceAllString(s, "[REDACTED]")
}

func marshalToolResult(op tasktool.Op, v any) (adapter.ToolResult, error) {
	b, err := marshalPlainJSON(v)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if len(b) > toolAnswerMaxBytes {
		return adapter.ToolResult{}, refusedError(tooLongRefusal(op))
	}
	return adapter.ToolResult{Result: b}, nil
}

func tooLongRefusal(op tasktool.Op) string {
	switch op {
	case tasktool.Show:
		return "This is too long for one answer. Use --fields LIST."
	case tasktool.History:
		return "This is too long for one answer. Use --run ID --since N."
	case tasktool.Find:
		return "This is too long for one answer. Use --limit N."
	default:
		return "This is too long for one answer."
	}
}

// resolveTaskTarget gives the issue reference (path segment) and display label
// for an issue-scoped operation. In a chat run with no TASK, it refuses.
func resolveTaskTarget(rec RunRecord, k adapter.Key, taskArg string) (pathRef, display string, err error) {
	trimmed := strings.TrimSpace(taskArg)
	if trimmed == "" {
		if k.Kind == key.KindChat || rec.Kind == string(key.KindChat) {
			return "", "", refusedError(errChatNoTaskRefused)
		}
		return rec.TaskID, rec.TaskID, nil
	}
	if issueIDRe.MatchString(strings.ToLower(trimmed)) {
		id := strings.ToLower(trimmed)
		return id, id, nil
	}
	if issueKeyRe.MatchString(trimmed) {
		dash := strings.LastIndex(trimmed, "-")
		n, _ := strconv.Atoi(trimmed[dash+1:])
		kstr := strings.ToUpper(trimmed[:dash]) + "-" + strconv.Itoa(n)
		return kstr, kstr, nil
	}
	return "", "", refusedError(fmt.Sprintf("Task %q is not a valid task key or UUID.", taskArg))
}

func (p *Platform) toolShow(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	pathRef, display, err := resolveTaskTarget(rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	fields := splitCSV(strArg(args, tasktool.ArgFields))
	wantChildren := boolArg(args, tasktool.ArgChildren)
	wantPinned := len(fields) == 0 || slices.Contains(fields, "pinned_comments")

	q := url.Values{}
	if wantPinned {
		q.Set("include", "pinned_comments")
	}
	if len(fields) > 0 {
		q.Set("fields", strings.Join(fields, ","))
	}
	path := "/api/issues/" + url.PathEscape(pathRef)
	if len(q) > 0 {
		path += "?" + q.Encode()
	}

	var issue map[string]any
	if _, err := tc.doJSON(ctx, http.MethodGet, path, nil, nil, &issue, display); err != nil {
		return adapter.ToolResult{}, err
	}
	if ws, _ := issue["workspace_id"].(string); ws != "" && ws != rec.WorkspaceID {
		return adapter.ToolResult{}, refusedError(fmt.Sprintf("There is no task %s in this workspace.", display))
	}
	issueID, _ := issue["id"].(string)
	if issueID == "" {
		issueID = pathRef
	}

	if wantPinned {
		pinned, ok := issue["pinned_comments"].([]any)
		if !ok {
			var fallback []any
			if _, ferr := tc.doJSON(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(issueID)+"/pinned-comments", nil, nil, &fallback, ""); ferr == nil {
				if fallback == nil {
					fallback = []any{}
				}
				pinned, ok = fallback, true
			}
		}
		if ok {
			for _, raw := range pinned {
				if m, isMap := raw.(map[string]any); isMap {
					delete(m, "reactions")
				}
			}
			issue["pinned_comments"] = pinned
		}
	}

	if wantChildren {
		var childResp struct {
			Issues []map[string]any `json:"issues"`
		}
		if _, err := tc.doJSON(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(pathRef)+"/children", nil, nil, &childResp, display); err != nil {
			return adapter.ToolResult{}, err
		}
		sortChildrenByStage(childResp.Issues)
		if childResp.Issues == nil {
			childResp.Issues = []map[string]any{}
		}
		issue["children"] = childResp.Issues
	}

	if len(fields) > 0 {
		keep := make(map[string]bool, len(fields)+1)
		for _, f := range fields {
			keep[f] = true
		}
		if wantChildren {
			keep["children"] = true
		}
		for k := range issue {
			if !keep[k] {
				delete(issue, k)
			}
		}
	}

	return marshalToolResult(tasktool.Show, issue)
}

func sortChildrenByStage(children []map[string]any) {
	stageOf := func(m map[string]any) (int, bool) {
		v, ok := m["stage"]
		if !ok || v == nil {
			return 0, false
		}
		if n, ok := v.(float64); ok {
			return int(n), true
		}
		return 0, false
	}
	sort.SliceStable(children, func(i, j int) bool {
		si, oki := stageOf(children[i])
		sj, okj := stageOf(children[j])
		if oki != okj {
			return oki
		}
		return si < sj
	})
}

func (p *Platform) toolComments(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	pathRef, display, err := resolveTaskTarget(rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	threads := boolArg(args, tasktool.ArgThreads)
	thread := strArg(args, tasktool.ArgThread)
	tail, hasTail := intArg(args, tasktool.ArgTail)
	recent, hasRecent := intArg(args, tasktool.ArgRecent)
	since := strArg(args, tasktool.ArgSince)
	before := strArg(args, tasktool.ArgBefore)
	full := boolArg(args, tasktool.ArgFull)

	q := url.Values{}
	if threads {
		q.Set("roots_only", "true")
		q.Set("summary", "true")
	}
	if thread != "" {
		q.Set("thread", thread)
	}
	if hasTail {
		q.Set("tail", strconv.Itoa(tail))
	}
	if hasRecent {
		q.Set("recent", strconv.Itoa(recent))
	}
	if since != "" {
		q.Set("since", since)
	}
	if before != "" {
		ts, id, hasID := strings.Cut(before, "|")
		q.Set("before", ts)
		if hasID && id != "" {
			q.Set("before_id", id)
			// Multica requires recent or thread+tail alongside composite cursors.
			if !hasRecent && !(thread != "" && hasTail) {
				if thread != "" {
					q.Set("tail", "50")
				} else {
					q.Set("recent", "50")
				}
			}
		}
	}
	if !threads && since == "" && !hasTail && !full {
		q.Set("fold", "true")
	}

	path := "/api/issues/" + url.PathEscape(pathRef) + "/comments"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}

	var comments []map[string]any
	hdrs, err := tc.doJSON(ctx, http.MethodGet, path, nil, nil, &comments, display)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if comments == nil {
		comments = []map[string]any{}
	}
	nextCursor := ""
	if nb, nbid := hdrs.Get("X-Multica-Next-Before"), hdrs.Get("X-Multica-Next-Before-Id"); nb != "" && nbid != "" {
		nextCursor = nb + "|" + nbid
	}

	b, err := capCommentsJSON(comments, nextCursor, toolCommentsMaxBytes)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return adapter.ToolResult{Result: b}, nil
}

// capCommentsJSON marshals comments (oldest first) within limit bytes, dropping
// the oldest entries first and setting next so the caller can page backward.
func capCommentsJSON(comments []map[string]any, headerNext string, limit int) ([]byte, error) {
	encode := func(slice []map[string]any, next string) ([]byte, error) {
		out := map[string]any{"comments": slice}
		if next != "" {
			out["next"] = next
		}
		return marshalPlainJSON(out)
	}
	b, err := encode(comments, headerNext)
	if err != nil || len(b) <= limit || len(comments) == 0 {
		return b, err
	}

	cursorOf := func(m map[string]any) string {
		ts, _ := m["created_at"].(string)
		id, _ := m["id"].(string)
		if ts != "" && id != "" {
			return ts + "|" + id
		}
		return cmp.Or(ts, id)
	}

	// Binary search the smallest start index lo in [1, len(comments)-1] that fits.
	lo, hi := 1, len(comments)-1
	best := len(comments) - 1
	var bestBytes []byte
	for lo <= hi {
		mid := (lo + hi) / 2
		cand := comments[mid:]
		cb, cerr := encode(cand, cursorOf(cand[0]))
		if cerr != nil {
			return nil, cerr
		}
		if len(cb) <= limit {
			best, bestBytes = mid, cb
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	if bestBytes != nil {
		return bestBytes, nil
	}

	// Even the single newest comment exceeds limit: trim its content text cleanly.
	newest := make(map[string]any, len(comments[best])+1)
	for k, v := range comments[best] {
		newest[k] = v
	}
	next := ""
	if best > 0 {
		next = cursorOf(newest)
	}
	if content, ok := newest["content"].(string); ok {
		newest["truncated"] = true
		for cut := len(content) / 2; cut >= 0; {
			newest["content"] = trimUTF8Bytes(content, cut)
			cb, cerr := encode([]map[string]any{newest}, next)
			if cerr != nil {
				return nil, cerr
			}
			if len(cb) <= limit || cut == 0 {
				return cb, nil
			}
			cut /= 2
		}
	}
	return encode([]map[string]any{newest}, next)
}

func trimUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func (p *Platform) toolHistory(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	if runID := strArg(args, tasktool.ArgRun); runID != "" {
		if !key.ValidID(runID) {
			return adapter.ToolResult{}, refusedError(fmt.Sprintf("Run ID %q is not valid.", runID))
		}
		path := "/api/tasks/" + url.PathEscape(runID) + "/messages"
		if since, ok := intArg(args, tasktool.ArgSince); ok && since > 0 {
			path += "?since=" + strconv.Itoa(since)
		}
		var msgs []map[string]any
		if _, err := tc.doJSON(ctx, http.MethodGet, path, nil, nil, &msgs, ""); err != nil {
			return adapter.ToolResult{}, err
		}
		if msgs == nil {
			msgs = []map[string]any{}
		}
		return marshalToolResult(tasktool.History, map[string]any{"messages": msgs})
	}

	pathRef, display, err := resolveTaskTarget(rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if boolArg(args, tasktool.ArgEvents) {
		var entries []map[string]any
		hdrs, err := tc.doJSON(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(pathRef)+"/timeline", nil, nil, &entries, display)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		if entries == nil {
			entries = []map[string]any{}
		}
		out := map[string]any{"events": entries}
		if trunc := hdrs.Get("X-Timeline-Truncated"); trunc != "" {
			out["truncated"] = trunc
		}
		return marshalToolResult(tasktool.History, out)
	}

	path := "/api/issues/" + url.PathEscape(pathRef) + "/task-runs"
	if boolArg(args, tasktool.ArgActive) {
		path += "?active=true"
	}
	var runs []map[string]any
	if _, err := tc.doJSON(ctx, http.MethodGet, path, nil, nil, &runs, display); err != nil {
		return adapter.ToolResult{}, err
	}
	if runs == nil {
		runs = []map[string]any{}
	}
	for _, r := range runs {
		dropEmails(r)
	}
	return marshalToolResult(tasktool.History, map[string]any{"runs": runs})
}

// dropEmails removes each e-mail address of a person: an agent has no use for it.
func dropEmails(v any) {
	switch v := v.(type) {
	case map[string]any:
		delete(v, "email")
		for _, x := range v {
			dropEmails(x)
		}
	case []any:
		for _, x := range v {
			dropEmails(x)
		}
	}
}

func (p *Platform) toolWakeRead(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	pathRef, display, err := resolveTaskTarget(rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	var rows []map[string]any
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(pathRef)+"/wakeups", nil, nil, &rows, display); err != nil {
		return adapter.ToolResult{}, err
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	if strArg(args, tasktool.ArgAction) == "get" {
		id := strArg(args, tasktool.ArgID)
		for _, r := range rows {
			if rid, _ := r["id"].(string); rid == id {
				return marshalToolResult(tasktool.Wake, r)
			}
		}
		return adapter.ToolResult{}, refusedError(fmt.Sprintf("There is no wake-up %s on this task.", id))
	}
	return marshalToolResult(tasktool.Wake, map[string]any{"wakeups": rows})
}

func (p *Platform) toolFile(ctx context.Context, tc *toolClient, args map[string]any) (adapter.ToolResult, error) {
	if p.Adapter == nil {
		return adapter.ToolResult{}, errors.New("adapter client is not configured")
	}
	id := strArg(args, tasktool.ArgID)
	if !key.ValidID(id) {
		return adapter.ToolResult{}, refusedError(fmt.Sprintf("File ID %q is not valid.", id))
	}
	var att struct {
		ID          string      `json:"id"`
		Filename    string      `json:"filename"`
		DownloadURL string      `json:"download_url"`
		SizeBytes   json.Number `json:"size_bytes"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/attachments/"+url.PathEscape(id), nil, nil, &att, ""); err != nil {
		var ref refusedError
		if errors.As(err, &ref) && strings.Contains(strings.ToLower(ref.Error()), "not found") {
			return adapter.ToolResult{}, refusedError(fmt.Sprintf("There is no file %s in this workspace.", id))
		}
		return adapter.ToolResult{}, err
	}
	if att.DownloadURL == "" {
		return adapter.ToolResult{}, refusedError(fmt.Sprintf("File %s has no download URL.", id))
	}
	if att.SizeBytes != "" {
		if n, err := att.SizeBytes.Int64(); err == nil && n > toolMaxFileBytes {
			return adapter.ToolResult{}, refusedError("The file is larger than 50 MB.")
		}
	}

	dlURL := att.DownloadURL
	isRelative := !strings.HasPrefix(dlURL, "http://") && !strings.HasPrefix(dlURL, "https://")
	if isRelative {
		dlURL = tc.baseURL + dlURL
	}
	rq, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return adapter.ToolResult{}, refusedError("The file download URL is not valid.")
	}
	// Send the Multica task token ONLY to the Multica backend origin.
	sendAuth := isRelative || sameOrigin(dlURL, tc.baseURL)
	if sendAuth {
		tc.setHeaders(rq)
	}

	dlClient := *tc.httpClient
	dlClient.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 || (next.URL.Scheme != "http" && next.URL.Scheme != "https") {
			return http.ErrUseLastResponse
		}
		prev := via[len(via)-1]
		if prev.URL.Scheme == "https" && next.URL.Scheme != "https" {
			return http.ErrUseLastResponse
		}
		if !sameOrigin(next.URL.String(), tc.baseURL) {
			next.Header.Del("Authorization")
			next.Header.Del("X-Workspace-ID")
			next.Header.Del("X-Agent-ID")
			next.Header.Del("X-Task-ID")
		}
		return nil
	}

	resp, err := dlClient.Do(rq)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusUnauthorized && !sendAuth {
			return adapter.ToolResult{}, refusedError("The file server refused the download.")
		}
		return adapter.ToolResult{}, tc.httpError(resp.StatusCode, raw, "")
	}
	if resp.ContentLength > toolMaxFileBytes {
		return adapter.ToolResult{}, refusedError("The file is larger than 50 MB.")
	}

	outID := randomToolHex32()
	// Stream directly from Multica / storage into the broker without buffering up to 50 MB in RAM.
	lc := &limitCounter{r: resp.Body, limit: toolMaxFileBytes}
	if err := p.Adapter.PutFile(ctx, outID, lc); err != nil {
		if errors.Is(lc.err, errDownloadTooLarge) {
			return adapter.ToolResult{}, refusedError("The file is larger than 50 MB.")
		}
		return adapter.ToolResult{}, err
	}

	name := filepath.Base(att.Filename)
	if name == "" || name == "." || name == ".." {
		name = id
	}
	resBytes, err := marshalPlainJSON(map[string]any{
		"id":   cmp.Or(att.ID, id),
		"name": name,
		"size": lc.n,
	})
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return adapter.ToolResult{
		Result: resBytes,
		Files:  []adapter.ToolFile{{ID: outID, Name: name, Size: lc.n}},
	}, nil
}

type limitCounter struct {
	r     io.Reader
	limit int64
	n     int64
	err   error
}

func (l *limitCounter) Read(p []byte) (int, error) {
	if l.n >= l.limit {
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			l.err = errDownloadTooLarge
			return 0, errDownloadTooLarge
		}
		return 0, err
	}
	rem := l.limit - l.n
	if int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := l.r.Read(p)
	l.n += int64(n)
	return n, err
}

func (p *Platform) toolFind(ctx context.Context, tc *toolClient, args map[string]any) (adapter.ToolResult, error) {
	if boolArg(args, tasktool.ArgProjects) {
		q := url.Values{"workspace_id": {tc.workspaceID}}
		var list struct {
			Projects []map[string]any `json:"projects"`
		}
		if _, err := tc.doJSON(ctx, http.MethodGet, "/api/projects?"+q.Encode(), nil, nil, &list, ""); err != nil {
			return adapter.ToolResult{}, err
		}
		if list.Projects == nil {
			list.Projects = []map[string]any{}
		}
		return marshalToolResult(tasktool.Find, map[string]any{"projects": list.Projects})
	}

	query := strArg(args, tasktool.ArgQuery)
	status := strArg(args, tasktool.ArgStatus)
	project := strArg(args, tasktool.ArgProject)
	closed := boolArg(args, tasktool.ArgClosed)
	limit, hasLimit := intArg(args, tasktool.ArgLimit)

	if query != "" {
		q := url.Values{"q": {query}}
		if closed {
			q.Set("include_closed", "true")
		}
		if hasLimit && limit > 0 {
			q.Set("limit", strconv.Itoa(limit))
		}
		if project != "" {
			q.Set("project_id", project)
		}
		var result map[string]any
		if _, err := tc.doJSON(ctx, http.MethodGet, "/api/issues/search?"+q.Encode(), nil, nil, &result, ""); err != nil {
			return adapter.ToolResult{}, err
		}
		if status != "" {
			want := splitCSV(status)
			if raw, ok := result["issues"].([]any); ok {
				var filtered []any
				for _, item := range raw {
					if m, isMap := item.(map[string]any); isMap {
						if st, _ := m["status"].(string); slices.Contains(want, st) {
							filtered = append(filtered, item)
						}
					}
				}
				if filtered == nil {
					filtered = []any{}
				}
				result["issues"] = filtered
			}
		}
		return marshalToolResult(tasktool.Find, result)
	}

	q := url.Values{"workspace_id": {tc.workspaceID}}
	if status != "" {
		q.Set("status", status)
	} else if !closed {
		q.Set("status_category", "unstarted,started,done")
	}
	if project != "" {
		q.Set("project_id", project)
	}
	if hasLimit && limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	} else {
		q.Set("limit", "50")
	}
	var result map[string]any
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/issues?"+q.Encode(), nil, nil, &result, ""); err != nil {
		return adapter.ToolResult{}, err
	}
	return marshalToolResult(tasktool.Find, result)
}

type personEntry struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	ID      string   `json:"id"`
	Mention string   `json:"mention"`
	Skills  []string `json:"skills,omitempty"`
	CanRun  *bool    `json:"can_run,omitempty"`
}

func (p *Platform) toolPeople(ctx context.Context, tc *toolClient) (adapter.ToolResult, error) {
	var agents []struct {
		ID         string  `json:"id"`
		Name       string  `json:"name"`
		Status     string  `json:"status"`
		RuntimeID  string  `json:"runtime_id"`
		ArchivedAt *string `json:"archived_at"`
		Skills     []struct {
			Name string `json:"name"`
		} `json:"skills"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/agents?workspace_id="+url.QueryEscape(tc.workspaceID), nil, nil, &agents, ""); err != nil {
		return adapter.ToolResult{}, err
	}

	var squads []struct {
		ID         string  `json:"id"`
		Name       string  `json:"name"`
		ArchivedAt *string `json:"archived_at"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/squads", nil, nil, &squads, ""); err != nil {
		return adapter.ToolResult{}, err
	}

	// Only decode user_id and name so email addresses are never included.
	var members []struct {
		UserID string `json:"user_id"`
		ID     string `json:"id"`
		Name   string `json:"name"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/workspaces/"+url.PathEscape(tc.workspaceID)+"/members", nil, nil, &members, ""); err != nil {
		return adapter.ToolResult{}, err
	}

	out := make([]personEntry, 0, len(agents)+len(squads)+len(members))
	for _, a := range agents {
		if a.ArchivedAt != nil && *a.ArchivedAt != "" {
			continue
		}
		var skills []string
		for _, sk := range a.Skills {
			if sk.Name != "" {
				skills = append(skills, sk.Name)
			}
		}
		canRun := a.Status != "offline" && a.Status != "error" && (a.Status == "idle" || a.Status == "working" || a.Status == "online" || a.RuntimeID != "")
		out = append(out, personEntry{
			Name:    a.Name,
			Kind:    "agent",
			ID:      a.ID,
			Mention: formatMention("agent", a.Name, a.ID),
			Skills:  skills,
			CanRun:  &canRun,
		})
	}
	for _, sq := range squads {
		if sq.ArchivedAt != nil && *sq.ArchivedAt != "" {
			continue
		}
		out = append(out, personEntry{
			Name:    sq.Name,
			Kind:    "squad",
			ID:      sq.ID,
			Mention: formatMention("squad", sq.Name, sq.ID),
		})
	}
	for _, m := range members {
		uid := cmp.Or(m.UserID, m.ID)
		if uid == "" {
			continue
		}
		out = append(out, personEntry{
			Name:    m.Name,
			Kind:    "member",
			ID:      uid,
			Mention: formatMention("member", m.Name, uid),
		})
	}
	return marshalToolResult(tasktool.People, map[string]any{"people": out})
}

func formatMention(kind, name, id string) string {
	clean := strings.NewReplacer("[", "", "]", "").Replace(strings.TrimSpace(name))
	if clean == "" {
		clean = id
	}
	return fmt.Sprintf("[@%s](mention://%s/%s)", clean, kind, id)
}

func strArg(args map[string]any, k string) string {
	s, _ := args[k].(string)
	return s
}

func boolArg(args map[string]any, k string) bool {
	b, _ := args[k].(bool)
	return b
}

func intArg(args map[string]any, k string) (int, bool) {
	v, ok := args[k]
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int:
		return n, true
	}
	return 0, false
}

func splitCSV(s string) []string {
	var out []string
	for part := range strings.SplitSeq(s, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func randomToolHex32() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func strSliceArg(args map[string]any, k string) []string {
	raw, ok := args[k]
	if !ok || raw == nil {
		return nil
	}
	switch s := raw.(type) {
	case []string:
		return s
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}

type mcAttachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	MarkdownURL string `json:"markdown_url"`
	URL         string `json:"url"`
	sent        string // the name that the agent gave
}

// uploadStreamToMultica streams a file from the broker into Multica's
// /api/upload-file without holding the file in adapter memory.
func (p *Platform) uploadStreamToMultica(ctx context.Context, tc *toolClient, file adapter.ToolFile, extraFields map[string]string) (mcAttachment, error) {
	if p.Adapter == nil {
		return mcAttachment{}, errors.New("adapter client is not configured")
	}
	rc, err := p.Adapter.GetFile(ctx, file.ID)
	if err != nil {
		return mcAttachment{}, err
	}
	baseName := filepath.Base(file.Name)
	if baseName == "" || baseName == "." || baseName == ".." {
		baseName = file.ID
	}
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	lc := &limitCounter{r: rc, limit: toolMaxFileBytes}
	writeErr := make(chan error, 1)
	go func() {
		defer rc.Close()
		var werr error
		part, err := mw.CreateFormFile("file", baseName)
		if err != nil {
			werr = err
		}
		if werr == nil {
			_, werr = io.Copy(part, lc)
		}
		for k, v := range extraFields {
			if werr == nil && v != "" {
				werr = mw.WriteField(k, v)
			}
		}
		if cerr := mw.Close(); werr == nil {
			werr = cerr
		}
		pw.CloseWithError(werr)
		writeErr <- werr
	}()

	rq, err := http.NewRequestWithContext(ctx, http.MethodPost, tc.baseURL+"/api/upload-file", pr)
	if err != nil {
		pr.Close()
		<-writeErr
		return mcAttachment{}, err
	}
	tc.setHeaders(rq)
	rq.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := tc.httpClient.Do(rq)
	pr.Close()
	werr := <-writeErr
	if errors.Is(lc.err, errDownloadTooLarge) {
		if resp != nil {
			resp.Body.Close()
		}
		return mcAttachment{}, refusedError("The file is larger than 50 MB.")
	}
	if err != nil {
		return mcAttachment{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, toolReadBodyCap))
	if err != nil {
		return mcAttachment{}, err
	}
	if werr != nil {
		return mcAttachment{}, werr
	}
	if resp.StatusCode/100 != 2 {
		return mcAttachment{}, tc.httpError(resp.StatusCode, raw, "")
	}
	var att mcAttachment
	if err := json.Unmarshal(raw, &att); err != nil {
		return mcAttachment{}, fmt.Errorf("multica: bad upload JSON: %w", err)
	}
	if att.ID == "" {
		return mcAttachment{}, errors.New("multica: upload returned no attachment id")
	}
	if att.Filename == "" {
		att.Filename = baseName
	}
	return att, nil
}

// uploadFiles gives the files of the run to Multica.
func (p *Platform) uploadFiles(ctx context.Context, tc *toolClient, params adapter.ToolParams, extraFields map[string]string) (list []mcAttachment, err error) {
	for _, f := range params.Files {
		id := params.ExternalRunID + " " + params.RequestID + " " + f.ID
		att, has := p.answers.file(id)
		if !has {
			if att, err = p.uploadStreamToMultica(ctx, tc, f, extraFields); err != nil {
				return nil, err
			}
			att.sent = filepath.Base(f.Name)
			p.answers.keepFile(id, att, p.clock())
		}
		list = append(list, att)
	}
	return list, nil
}

func attachmentIDs(files []mcAttachment) (ids []string) {
	for _, att := range files {
		ids = append(ids, att.ID)
	}
	return ids
}

// link gives the address of the file for a text.
func (att mcAttachment) link() string {
	return cmp.Or(att.MarkdownURL, att.URL, "/api/attachments/"+att.ID+"/download")
}

func (att mcAttachment) markdown() string {
	label := strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `(`, `\(`, `)`, `\)`).Replace(filepath.Base(att.Filename))
	if strings.HasPrefix(att.ContentType, "image/") {
		return fmt.Sprintf("![%s](%s)", label, att.link())
	}
	return fmt.Sprintf("!file[%s](%s)", label, att.link())
}

// linkFiles replaces the path of an attached file in a link with its address at Multica.
// An agent puts a picture at its place in the text with ![](./shot.png) and --attach
// shot.png. A name that two files have stays as it is.
func linkFiles(text string, files []mcAttachment) string {
	byName := map[string][]string{}
	for _, att := range files {
		byName[att.sent] = append(byName[att.sent], att.link())
	}
	if len(byName) == 0 {
		return text
	}
	return tasktool.ReplaceLinks(text, func(target string) string {
		if p, ok := tasktool.LocalPath(target); ok && len(byName[filepath.Base(p)]) == 1 {
			return byName[filepath.Base(p)][0]
		}
		return target
	})
}

func resolveIssueUUID(ctx context.Context, tc *toolClient, rec RunRecord, k adapter.Key, taskArg string) (id, display string, err error) {
	pathRef, display, err := resolveTaskTarget(rec, k, taskArg)
	if err != nil {
		return "", "", err
	}
	if issueIDRe.MatchString(pathRef) {
		return pathRef, display, nil
	}
	var iss struct {
		ID          string `json:"id"`
		WorkspaceID string `json:"workspace_id"`
		Identifier  string `json:"identifier"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(pathRef), nil, nil, &iss, display); err != nil {
		return "", "", err
	}
	if iss.WorkspaceID != "" && iss.WorkspaceID != rec.WorkspaceID {
		return "", "", refusedError(fmt.Sprintf("There is no task %s in this workspace.", display))
	}
	if iss.ID == "" {
		return "", "", refusedError(fmt.Sprintf("There is no task %s in this workspace.", display))
	}
	return iss.ID, cmp.Or(iss.Identifier, display), nil
}

func (p *Platform) toolComment(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	issueID, _, err := resolveIssueUUID(ctx, tc, rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	content := strArg(args, tasktool.ArgText)
	if strings.TrimSpace(content) == "" {
		return adapter.ToolResult{}, refusedError("Comment text is empty.")
	}
	replyTo := strArg(args, tasktool.ArgReplyTo)
	steerInputs := strSliceArg(args, tasktool.ArgSteer)
	steerActive := boolArg(args, tasktool.ArgSteerActive)

	// A second try can have a different body: a new upload has a new address, and a run
	// that --steer-active finds can be over. Multica refuses a known key with a
	// different body. So ask for the comment of the first try before.
	if params.RequestID != "" && (len(params.Files) > 0 || len(steerInputs) > 0 || steerActive) {
		path := "/api/issues/" + url.PathEscape(issueID) + "/comments/idempotent"
		if replyTo != "" {
			path += "?parent_id=" + url.QueryEscape(replyTo)
		}
		status, hdrs, raw, err := tc.doRaw(ctx, http.MethodGet, path, map[string]string{"Idempotency-Key": params.RequestID}, nil)
		if err == nil {
			switch {
			case status == http.StatusOK && hdrs.Get("Idempotent-Replayed") == "true":
				var saved map[string]any
				if json.Unmarshal(raw, &saved) == nil {
					return marshalToolResult(tasktool.Comment, formatCommentResult(saved, true))
				}
			case status == http.StatusUnauthorized, status == http.StatusConflict, status == http.StatusUnprocessableEntity:
				return adapter.ToolResult{}, tc.httpError(status, raw, "")
			}
		}
	}

	steerIDs, content, err := p.applySteer(ctx, tc, rec, params.ExternalRunID, issueID, content, steerInputs, steerActive)
	if err != nil {
		return adapter.ToolResult{}, err
	}

	files, err := p.uploadFiles(ctx, tc, params, nil)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	body := map[string]any{"content": linkFiles(content, files)}
	if replyTo != "" {
		body["parent_id"] = replyTo
	}
	if len(files) > 0 {
		body["attachment_ids"] = attachmentIDs(files)
	}
	if len(steerIDs) > 0 {
		body["steer_task_ids"] = steerIDs
	}
	if steerActive {
		body["steer"] = true
	}
	var hdrs map[string]string
	if params.RequestID != "" {
		hdrs = map[string]string{"Idempotency-Key": params.RequestID}
	}
	var result map[string]any
	respHdrs, err := tc.doJSON(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(issueID)+"/comments", hdrs, body, &result, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	return marshalToolResult(tasktool.Comment, formatCommentResult(result, respHdrs.Get("Idempotent-Replayed") == "true"))
}

func (p *Platform) applySteer(ctx context.Context, tc *toolClient, rec RunRecord, selfRunID, issueID, content string, steerInputs []string, steerActive bool) ([]string, string, error) {
	if len(steerInputs) == 0 && !steerActive {
		return nil, content, nil
	}
	var runs []struct {
		ID            string `json:"id"`
		AgentID       string `json:"agent_id"`
		CanSupplement bool   `json:"can_supplement"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(issueID)+"/task-runs", nil, nil, &runs, ""); err != nil {
		return nil, "", err
	}
	isSelf := func(id, agentID string) bool {
		return (selfRunID != "" && id == selfRunID) || (rec.AgentID != "" && agentID == rec.AgentID)
	}
	type target struct{ runID, agentID string }
	var targets []target
	seen := map[string]bool{}
	add := func(id, agentID string) {
		if !seen[id] {
			seen[id] = true
			targets = append(targets, target{id, agentID})
		}
	}
	for _, in := range steerInputs {
		var matched []target
		norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(in), "-", ""))
		for _, r := range runs {
			if r.ID == in || (len(norm) >= 4 && strings.HasPrefix(strings.ToLower(strings.ReplaceAll(r.ID, "-", "")), norm)) {
				matched = append(matched, target{r.ID, r.AgentID})
			}
		}
		if len(matched) == 0 {
			return nil, "", refusedError(fmt.Sprintf("Run %s is not a run of this task.", in))
		}
		if len(matched) > 1 {
			return nil, "", refusedError(fmt.Sprintf("Run prefix %s matches more than one run.", in))
		}
		if isSelf(matched[0].runID, matched[0].agentID) {
			return nil, "", refusedError("An agent cannot steer its own run.")
		}
		add(matched[0].runID, matched[0].agentID)
	}
	if steerActive {
		for _, r := range runs {
			if r.CanSupplement && !isSelf(r.ID, r.AgentID) {
				add(r.ID, r.AgentID)
			}
		}
	}
	var taskIDs []string
	var prefix []string
	mentioned := map[string]bool{}
	for _, t := range targets {
		taskIDs = append(taskIDs, t.runID)
		if t.agentID == "" || mentioned[t.agentID] || strings.Contains(content, "mention://agent/"+t.agentID+")") {
			continue
		}
		mentioned[t.agentID] = true
		name := "agent"
		var ag struct {
			Name string `json:"name"`
		}
		if _, err := tc.doJSON(ctx, http.MethodGet, "/api/agents/"+url.PathEscape(t.agentID), nil, nil, &ag, ""); err == nil && strings.TrimSpace(ag.Name) != "" {
			name = ag.Name
		}
		prefix = append(prefix, formatMention("agent", name, t.agentID))
	}
	if len(prefix) > 0 {
		content = strings.Join(prefix, " ") + " " + content
	}
	return taskIDs, content, nil
}

func formatCommentResult(raw map[string]any, replayed bool) map[string]any {
	id, _ := raw["id"].(string)
	out := map[string]any{
		"id":       id,
		"replayed": replayed,
	}
	if raw["no_agent_route"] == true {
		out["no_agent_route"] = true
	}
	if outcomes, ok := raw["trigger_outcomes"].([]any); ok && len(outcomes) > 0 {
		mentions := make([]map[string]any, 0, len(outcomes))
		for _, item := range outcomes {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			status, _ := m["status"].(string)
			started := status == "queued" || status == "steered"
			entry := map[string]any{
				"target_type": m["target_type"],
				"target_id":   m["target_id"],
				"status":      status,
				"started":     started,
			}
			if !started {
				if code, _ := m["reason_code"].(string); code != "" {
					entry["reason"] = blockedReasonText(code)
				} else if status != "" {
					entry["reason"] = status
				}
			}
			mentions = append(mentions, entry)
		}
		out["mentions"] = mentions
	}
	return out
}

func blockedReasonText(code string) string {
	text := map[string]string{
		"issue_in_triage":         "the task is in Triage",
		"agent_runtime_required":  "the agent has no runtime",
		"target_unavailable":      "the target is archived or gone",
		"runtime_offline":         "the agent's runtime is offline",
		"runtime_unusable":        "the agent program cannot run on its runtime",
		"runtime_profile_missing": "the runtime is missing a required profile",
		"runtime_access_denied":   "the owner cannot use the runtime",
		"invocation_not_allowed":  "you may not invoke this agent",
		"attribution_blocked":     "no responsible person could be resolved",
		"project_access_blocked":  "project access is blocked",
		"coalesced":               "a run that waits gets this comment, do not post it again",
		"deferred":                "a later run gets this comment, do not post it again",
		"already_active":          "the agent already has an active run on this task",
		"run_suppressed":          "suppressed by --no-start",
	}[code]
	if text == "" {
		return code
	}
	return text + " (" + code + ")"
}

func (p *Platform) toolAsk(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	issueID, _, err := resolveIssueUUID(ctx, tc, rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	content := strArg(args, tasktool.ArgText)
	if strings.TrimSpace(content) == "" {
		return adapter.ToolResult{}, refusedError("Question text is empty.")
	}
	qVal, ok := args[tasktool.ArgQuestions]
	if !ok || qVal == nil {
		return adapter.ToolResult{}, refusedError("Pass --questions PATH for ask.")
	}
	body := map[string]any{
		"content":  content,
		"question": qVal,
	}
	if replyTo := strArg(args, tasktool.ArgReplyTo); replyTo != "" {
		body["parent_id"] = replyTo
	}
	var hdrs map[string]string
	if params.RequestID != "" {
		hdrs = map[string]string{"Idempotency-Key": params.RequestID}
	}
	var result map[string]any
	respHdrs, err := tc.doJSON(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(issueID)+"/comments", hdrs, body, &result, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if _, hasQ := result["question"]; !hasQ {
		return adapter.ToolResult{}, refusedError("This Multica server does not support question cards.")
	}
	return marshalToolResult(tasktool.Ask, map[string]any{
		"id":          result["id"],
		"replayed":    respHdrs.Get("Idempotent-Replayed") == "true",
		"next_action": "end_turn",
		"question":    result["question"],
	})
}

func (p *Platform) toolOutcome(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	issueID, _, err := resolveIssueUUID(ctx, tc, rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	body := map[string]any{
		"outcome": strArg(args, tasktool.ArgOutcome),
		"reason":  strArg(args, tasktool.ArgReason),
	}
	// Decision N11: Multica makes a new record for each request. The answer of the first
	// try can be lost, and then the record of this run is in the events. With no events,
	// a second record is better than none.
	var events []map[string]any
	_, _ = tc.doJSON(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(issueID)+"/timeline", nil, nil, &events, params.Task)
	for _, e := range events {
		d, _ := e["details"].(map[string]any)
		if e["action"] == "squad_leader_evaluated" && d["task_id"] == params.ExternalRunID && d["outcome"] == body["outcome"] && d["reason"] == body["reason"] {
			return marshalToolResult(tasktool.Outcome, e)
		}
	}
	var result map[string]any
	if _, err := tc.doJSON(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(issueID)+"/squad-evaluated", nil, body, &result, params.Task); err != nil {
		return adapter.ToolResult{}, err
	}
	if result == nil {
		result = map[string]any{"ok": true}
	}
	return marshalToolResult(tasktool.Outcome, result)
}

func (p *Platform) toolStatus(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	issueID, display, err := resolveIssueUUID(ctx, tc, rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	newStatus := strArg(args, tasktool.ArgStatus)
	dupOf := strArg(args, tasktool.ArgDuplicateOf)
	noStart := boolArg(args, tasktool.ArgNoStart)
	if dupOf != "" && newStatus != "cancelled" {
		return adapter.ToolResult{}, refusedError(fmt.Sprintf("Option --duplicate-of cancels the task, so the status must be cancelled, not %q.", newStatus))
	}

	body := map[string]any{"status": newStatus}
	if dupOf != "" {
		origID, _, err := resolveIssueUUID(ctx, tc, rec, params.Key, dupOf)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		body["duplicate_of_issue_id"] = origID
	}
	if noStart {
		body["suppress_run"] = true
	}

	status, _, raw, err := tc.doRaw(ctx, http.MethodPut, "/api/issues/"+url.PathEscape(issueID), nil, body)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if status == http.StatusBadRequest || status == http.StatusUnprocessableEntity {
		msg := extractMulticaError(raw)
		if valid := p.validStatusKeys(ctx, tc); len(valid) > 0 {
			useLine := "Use one of: " + strings.Join(valid, ", ") + "."
			if msg == "" {
				msg = useLine
			} else {
				msg = strings.TrimRight(msg, ".") + ". " + useLine
			}
		}
		if msg == "" {
			msg = fmt.Sprintf("Status %q is not valid.", newStatus)
		}
		return adapter.ToolResult{}, refusedError(msg)
	}
	if status/100 != 2 {
		return adapter.ToolResult{}, tc.httpError(status, raw, display)
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		return adapter.ToolResult{}, fmt.Errorf("multica: bad status JSON: %w", err)
	}
	out := map[string]any{
		"id":         result["id"],
		"identifier": result["identifier"],
		"status":     result["status"],
	}
	if ro, ok := result["run_outcome"]; ok {
		out["run_outcome"] = ro
	}
	if dup, ok := result["duplicate_of"]; ok {
		out["duplicate_of"] = dup
	}
	return marshalToolResult(tasktool.Status, out)
}

func (p *Platform) validStatusKeys(ctx context.Context, tc *toolClient) []string {
	var resp struct {
		Statuses []struct {
			Key        string  `json:"key"`
			ArchivedAt *string `json:"archived_at"`
		} `json:"statuses"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/issue-statuses", nil, nil, &resp, ""); err != nil {
		return nil
	}
	var keys []string
	for _, s := range resp.Statuses {
		if s.Key != "" && (s.ArchivedAt == nil || *s.ArchivedAt == "") {
			keys = append(keys, s.Key)
		}
	}
	return keys
}

func (p *Platform) toolWakeOff(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	issueID, display, err := resolveIssueUUID(ctx, tc, rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	id := strArg(args, tasktool.ArgID)
	if !key.ValidID(id) {
		return adapter.ToolResult{}, refusedError(fmt.Sprintf("Wake-up ID %q is not valid.", id))
	}
	var row map[string]any
	if _, err := tc.doJSON(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(issueID)+"/wakeups/"+url.PathEscape(id)+"/disable", nil, map[string]any{}, &row, display); err != nil {
		return adapter.ToolResult{}, err
	}
	if row == nil {
		row = map[string]any{"id": id, "enabled": false}
	}
	return marshalToolResult(tasktool.Wake, row)
}

func (p *Platform) toolWakeCheck(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	issueID, display, err := resolveIssueUUID(ctx, tc, rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	id := strArg(args, tasktool.ArgID)
	if !key.ValidID(id) {
		return adapter.ToolResult{}, refusedError(fmt.Sprintf("Wake-up ID %q is not valid.", id))
	}
	note := strArg(args, tasktool.ArgNote)
	if _, err := tc.doJSON(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(issueID)+"/wakeups/"+url.PathEscape(id)+"/checkin", nil, map[string]any{"note": note}, nil, display); err != nil {
		return adapter.ToolResult{}, err
	}
	return marshalToolResult(tasktool.Wake, map[string]any{"id": id, "checked_in": true, "note": note})
}

func (p *Platform) toolWakeCreate(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	issueID, display, err := resolveIssueUUID(ctx, tc, rec, params.Key, params.Task)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	instruction := strArg(args, tasktool.ArgInstruction)
	if strings.TrimSpace(instruction) == "" {
		return adapter.ToolResult{}, refusedError("Wake-up instruction is empty.")
	}

	body := map[string]any{"instruction": instruction}
	switch {
	case strArg(args, tasktool.ArgAfter) != "":
		secs, err := parsePositiveSeconds(strArg(args, tasktool.ArgAfter), "--after")
		if err != nil {
			return adapter.ToolResult{}, err
		}
		body["kind"] = "at"
		body["after_seconds"] = secs
	case strArg(args, tasktool.ArgAt) != "":
		body["kind"] = "at"
		body["at"] = strArg(args, tasktool.ArgAt)
	case strArg(args, tasktool.ArgEvery) != "":
		secs, err := parsePositiveSeconds(strArg(args, tasktool.ArgEvery), "--every")
		if err != nil {
			return adapter.ToolResult{}, err
		}
		body["kind"] = "every"
		body["interval_seconds"] = secs
	case strArg(args, tasktool.ArgUntilPR) != "":
		ev := map[string]string{"checks": "checks_finished", "merged": "merged", "conflicts": "conflicts"}[strArg(args, tasktool.ArgUntilPR)]
		body["kind"] = "event"
		body["condition"] = map[string]any{"type": "pull_request", "event": ev}
	case strArg(args, tasktool.ArgUntilTask) != "":
		otherID, _, err := resolveIssueUUID(ctx, tc, rec, params.Key, strArg(args, tasktool.ArgUntilTask))
		if err != nil {
			return adapter.ToolResult{}, err
		}
		body["kind"] = "event"
		body["condition"] = map[string]any{"type": "other_issue", "issue_id": otherID, "state": "done"}
	case boolArg(args, tasktool.ArgUntilChildrenDone):
		body["kind"] = "event"
		body["condition"] = map[string]any{"type": "children_done"}
	}
	if replyTo := strArg(args, tasktool.ArgReplyTo); replyTo != "" {
		body["parent_comment_id"] = replyTo
	}
	if exp := strArg(args, tasktool.ArgExpiresIn); exp != "" {
		secs, err := parsePositiveSeconds(exp, "--expires-in")
		if err != nil {
			return adapter.ToolResult{}, err
		}
		body["expires_in_seconds"] = secs
	}
	if ot := strArg(args, tasktool.ArgOnTimeout); ot != "" {
		body["on_timeout"] = ot
	}

	// Decision N11. The adapter can start again between two tries, and then answers is empty.
	path := "/api/issues/" + url.PathEscape(issueID) + "/wakeups"
	var rows []map[string]any
	if _, err := tc.doJSON(ctx, http.MethodGet, path, nil, nil, &rows, display); err != nil {
		return adapter.ToolResult{}, err
	}
	for _, row := range rows {
		if isWakeOf(row, body, params.ExternalRunID, p.clock()) {
			return marshalToolResult(tasktool.Wake, row)
		}
	}

	status, _, raw, err := tc.doRaw(ctx, http.MethodPost, path, nil, body)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if status == http.StatusConflict && isWakeupBusyBody(raw) {
		t := time.NewTimer(250 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return adapter.ToolResult{}, ctx.Err()
		case <-t.C:
		}
		status, _, raw, err = tc.doRaw(ctx, http.MethodPost, path, nil, body)
		if err != nil {
			return adapter.ToolResult{}, err
		}
	}
	if status/100 != 2 {
		return adapter.ToolResult{}, tc.httpError(status, raw, display)
	}
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil {
		return adapter.ToolResult{}, fmt.Errorf("multica: bad wakeup JSON: %w", err)
	}
	return marshalToolResult(tasktool.Wake, row)
}

// isWakeOf tells if a wake-up of the task is the one that this run asked for in body. A
// wake-up that already came is a different one: a later run of the same agent can ask
// for the same again, and an old wake-up does not come a second time.
func isWakeOf(row, body map[string]any, runID string, now time.Time) bool {
	text := func(m map[string]any, k string) string { s, _ := m[k].(string); return strings.TrimSpace(s) }
	fired, _ := row["fire_count"].(float64)
	if runID == "" || text(row, "source_task_id") != runID || row["enabled"] != true || fired != 0 ||
		text(row, "instruction") != text(body, "instruction") || text(row, "kind") != text(body, "kind") {
		return false
	}
	switch text(body, "kind") {
	case "every":
		every, _ := row["interval_seconds"].(float64)
		return int64(every) == body["interval_seconds"]
	case "event":
		have, _ := row["condition"].(map[string]any)
		want, _ := body["condition"].(map[string]any)
		for k, v := range want {
			if have[k] != v {
				return false
			}
		}
		return true
	}
	next, err := parseTimestamp(text(row, "next_fire_at"))
	if err != nil {
		return false
	}
	if after, ok := body["after_seconds"].(int64); ok {
		late := now.Add(time.Duration(after) * time.Second).Sub(next)
		return late >= -time.Minute && late <= 3*time.Minute // gc-task tries for 100 seconds
	}
	at, err := parseTimestamp(text(body, "at"))
	return err == nil && at.Equal(next)
}

func isWakeupBusyBody(raw []byte) bool {
	var b struct {
		Code string `json:"code"`
	}
	return json.Unmarshal(raw, &b) == nil && b.Code == "wakeup_source_busy"
}

func parsePositiveSeconds(raw, flagName string) (int64, error) {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d <= 0 || d%time.Second != 0 {
		return 0, refusedError(fmt.Sprintf("Option %s requires a positive whole-second duration (for example 10m).", flagName))
	}
	return int64(d / time.Second), nil
}

func parseTimestamp(raw string) (time.Time, error) {
	if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return ts, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func (p *Platform) toolAttach(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams) (adapter.ToolResult, error) {
	if params.Key.Kind != key.KindChat && rec.Kind != string(key.KindChat) {
		return adapter.ToolResult{}, refusedError("Use gc-task comment --attach PATH.")
	}
	if len(params.Files) == 0 {
		return adapter.ToolResult{}, refusedError("Give one or more file paths.")
	}
	files, err := p.uploadFiles(ctx, tc, params, map[string]string{"task_id": params.ExternalRunID})
	if err != nil {
		return adapter.ToolResult{}, err
	}
	var out []map[string]any
	for _, att := range files {
		out = append(out, map[string]any{
			"id":           att.ID,
			"filename":     filepath.Base(att.Filename),
			"markdown_url": att.link(),
			"markdown":     att.markdown(),
		})
	}
	return marshalToolResult(tasktool.Attach, map[string]any{"files": out})
}

func (p *Platform) toolCreate(ctx context.Context, tc *toolClient, rec RunRecord, params adapter.ToolParams, args map[string]any) (adapter.ToolResult, error) {
	title := strArg(args, tasktool.ArgTitle)
	if strings.TrimSpace(title) == "" {
		return adapter.ToolResult{}, refusedError("Pass --title TEXT for create.")
	}
	body := map[string]any{"title": title}
	if st := strArg(args, tasktool.ArgStatus); st != "" {
		body["status"] = st
	}
	if pr := strArg(args, tasktool.ArgPriority); pr != "" {
		body["priority"] = pr
	}
	if parent := strArg(args, tasktool.ArgParent); parent != "" {
		pid, _, err := resolveIssueUUID(ctx, tc, rec, params.Key, parent)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		body["parent_issue_id"] = pid
	}
	if stage, ok := intArg(args, tasktool.ArgStage); ok && stage >= 1 {
		body["stage"] = stage
	}
	if proj := strArg(args, tasktool.ArgProject); proj != "" {
		body["project_id"] = proj
	}
	if blockers := strSliceArg(args, tasktool.ArgBlockedBy); len(blockers) > 0 {
		ids := make([]string, 0, len(blockers))
		for _, ref := range blockers {
			bid, _, err := resolveIssueUUID(ctx, tc, rec, params.Key, ref)
			if err != nil {
				return adapter.ToolResult{}, err
			}
			ids = append(ids, bid)
		}
		body["blocked_by"] = ids
	}
	if boolArg(args, tasktool.ArgNoStart) {
		body["suppress_run"] = true
	}

	if aid := strArg(args, tasktool.ArgAssigneeID); aid != "" {
		aType, aID, err := p.resolveAssigneeByID(ctx, tc, aid)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		body["assignee_type"] = aType
		body["assignee_id"] = aID
	} else if aName := strArg(args, tasktool.ArgAssignee); aName != "" {
		aType, aID, err := p.resolveAssigneeByName(ctx, tc, aName)
		if err != nil {
			return adapter.ToolResult{}, err
		}
		body["assignee_type"] = aType
		body["assignee_id"] = aID
	}

	files, err := p.uploadFiles(ctx, tc, params, nil)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	// A task shows only the files that its text names.
	desc := linkFiles(strArg(args, tasktool.ArgText), files)
	for _, att := range files {
		if !strings.Contains(desc, att.link()) {
			desc = strings.TrimLeft(strings.TrimRight(desc, "\n")+"\n\n"+att.markdown(), "\n")
		}
	}
	if desc != "" {
		body["description"] = desc
	}
	if len(files) > 0 {
		body["attachment_ids"] = attachmentIDs(files)
	}

	status, _, raw, err := tc.doRaw(ctx, http.MethodPost, "/api/issues", nil, body)
	if err != nil {
		return adapter.ToolResult{}, err
	}
	if status == http.StatusConflict {
		if existing, ok := p.findRecentDuplicateIssue(ctx, tc, rec, raw); ok {
			return marshalToolResult(tasktool.Create, existing)
		}
		return adapter.ToolResult{}, tc.httpError(status, raw, "")
	}
	if status/100 != 2 {
		return adapter.ToolResult{}, tc.httpError(status, raw, "")
	}
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil {
		return adapter.ToolResult{}, fmt.Errorf("multica: bad create JSON: %w", err)
	}
	return marshalToolResult(tasktool.Create, result)
}

// findRecentDuplicateIssue handles Decision N11: when Multica rejects a retry
// with 409 active_duplicate_issue naming a task this agent created within the
// last 10 minutes, return that task as if this try created it.
func (p *Platform) findRecentDuplicateIssue(ctx context.Context, tc *toolClient, rec RunRecord, conflictBody []byte) (map[string]any, bool) {
	var payload struct {
		Code             string `json:"code"`
		Error            string `json:"error"`
		ExistingIssueID  string `json:"existing_issue_id"`
		IssueID          string `json:"issue_id"`
		DuplicateIssueID string `json:"duplicate_issue_id"`
		ExistingIssue    struct {
			ID         string `json:"id"`
			Identifier string `json:"identifier"`
		} `json:"existing_issue"`
	}
	if json.Unmarshal(conflictBody, &payload) != nil || payload.Code != "active_duplicate_issue" {
		return nil, false
	}
	ref := cmp.Or(payload.ExistingIssueID, payload.DuplicateIssueID, payload.IssueID, payload.ExistingIssue.ID, payload.ExistingIssue.Identifier)
	if ref == "" {
		if m := issueKeySearchRe.FindString(payload.Error); m != "" {
			ref = m
		} else if m := uuidSearchRe.FindString(payload.Error); m != "" {
			ref = strings.ToLower(m)
		}
	}
	if ref == "" {
		return nil, false
	}
	var iss map[string]any
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(ref), nil, nil, &iss, ""); err != nil {
		return nil, false
	}
	if ws, _ := iss["workspace_id"].(string); ws != "" && ws != rec.WorkspaceID {
		return nil, false
	}
	creatorID, _ := iss["creator_id"].(string)
	if creatorID == "" {
		creatorID, _ = iss["created_by_id"].(string)
	}
	creatorType, _ := iss["creator_type"].(string)
	if creatorType == "" {
		creatorType, _ = iss["created_by_type"].(string)
	}
	if creatorID != rec.AgentID || (creatorType != "" && creatorType != "agent") {
		return nil, false
	}
	createdRaw, _ := iss["created_at"].(string)
	ts, err := parseTimestamp(createdRaw)
	if err != nil || p.clock().Sub(ts) > 10*time.Minute {
		return nil, false
	}
	return iss, true
}

func (p *Platform) resolveAssigneeByID(ctx context.Context, tc *toolClient, id string) (aType, aID string, err error) {
	list, err := p.loadAssignees(ctx, tc)
	if err != nil {
		return "", "", err
	}
	for _, c := range list {
		if c.ID == id {
			return c.Kind, c.ID, nil
		}
	}
	return "", "", refusedError(fmt.Sprintf("No agent, squad or member with ID %q in this workspace.", id))
}

func (p *Platform) resolveAssigneeByName(ctx context.Context, tc *toolClient, name string) (aType, aID string, err error) {
	want := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(name), "@＠"))
	if want == "" {
		return "", "", refusedError("Assignee name is empty.")
	}
	list, err := p.loadAssignees(ctx, tc)
	if err != nil {
		return "", "", err
	}
	var matches []personEntry
	for _, c := range list {
		if strings.EqualFold(strings.TrimSpace(c.Name), want) {
			matches = append(matches, c)
		}
	}
	switch len(matches) {
	case 0:
		return "", "", refusedError(fmt.Sprintf("No agent, squad or member named %q in this workspace.", name))
	case 1:
		return matches[0].Kind, matches[0].ID, nil
	default:
		return "", "", refusedError(fmt.Sprintf("More than one person is named %q. Pass --assignee-id ID.", name))
	}
}

func (p *Platform) loadAssignees(ctx context.Context, tc *toolClient) ([]personEntry, error) {
	var out []personEntry
	var agents []struct {
		ID         string  `json:"id"`
		Name       string  `json:"name"`
		ArchivedAt *string `json:"archived_at"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/agents?workspace_id="+url.QueryEscape(tc.workspaceID), nil, nil, &agents, ""); err != nil {
		return nil, err
	}
	for _, a := range agents {
		if a.ArchivedAt == nil || *a.ArchivedAt == "" {
			out = append(out, personEntry{Kind: "agent", ID: a.ID, Name: a.Name})
		}
	}
	var squads []struct {
		ID         string  `json:"id"`
		Name       string  `json:"name"`
		ArchivedAt *string `json:"archived_at"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/squads", nil, nil, &squads, ""); err == nil {
		for _, sq := range squads {
			if sq.ArchivedAt == nil || *sq.ArchivedAt == "" {
				out = append(out, personEntry{Kind: "squad", ID: sq.ID, Name: sq.Name})
			}
		}
	}
	var members []struct {
		UserID string `json:"user_id"`
		ID     string `json:"id"`
		Name   string `json:"name"`
	}
	if _, err := tc.doJSON(ctx, http.MethodGet, "/api/workspaces/"+url.PathEscape(tc.workspaceID)+"/members", nil, nil, &members, ""); err == nil {
		for _, m := range members {
			if uid := cmp.Or(m.UserID, m.ID); uid != "" {
				out = append(out, personEntry{Kind: "member", ID: uid, Name: m.Name})
			}
		}
	}
	return out, nil
}
