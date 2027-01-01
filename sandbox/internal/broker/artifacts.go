package broker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
	"github.com/coder/websocket"
)

// ArtifactService connects the agents to Open Artifacts
// (github.com/openartifactsai/open-artifacts): pages, documents, slides and
// boards that the owner opens in a browser. The broker is one app ("harness")
// of its daemon. It has two directions:
//
//   - An agent in a sandbox calls the three tools of the daemon through the
//     sandbox API. The broker names the caller: the key of the run. An agent
//     cannot name a different one.
//   - The owner writes a comment or a request on the page ("Ask Groundcrew").
//     The daemon gives it to the broker, and the broker continues the task that
//     made the artifact, in its sandbox. No other agent program takes part.
//
// The daemon and the sandboxes have the same folder: WorkRoot/artifacts/<key
// ID>. So an agent writes the files of an artifact directly, and the page shows
// them at once. The daemon refuses each path that is not in the folder of the
// caller. The daemon has no sign-in; artifactGate is in front of its pages.
type ArtifactService struct {
	Jobs     *JobService // knows the run of a token
	Agents   []string    // agent IDs, or "all"
	URL      string      // the daemon, for example http://artifacts:4801
	InfoFile string      // daemon.json of the daemon: it has the port and the token
	WorkRoot string      // "": /work
	PageURL  string      // where the browser of the owner finds the artifacts, for example http://localhost:3200

	// Own is set for the connection of the own agents. They have no sandbox, so no
	// comment of a page can wake them: the page must not say that it does.
	Own *OwnAgents

	// Active tells if the broker has a run of the key.
	Active func(k key.Key) bool
	// StartTask starts a run of a task of the broker (PageRuns.Start).
	StartTask func(PageRunSpec) (PageRunView, error)
	// Platforms wakes an outside task platform when a page comment arrives.
	Platforms *Platforms

	HTTP *http.Client
	Now  func() time.Time // nil: time.Now
	Log  func(string, ...any)

	mu       sync.Mutex
	conn     *harnessConn
	port     string                 // of the daemon; it is in the addresses that it gives
	attached map[string]bool        // sessions that the daemon knows in this connection
	asks     map[string][]time.Time // the runs that pages started, by key ID
}

const (
	artifactsPrefix  = "/v1/artifacts/"
	artifactsMaxBody = 8 << 20
	artifactsHarness = "groundcrew"
	// artifactRunsMax is the most runs that the pages of one task start in one
	// hour. An owner does not come near it; a faulty page could.
	artifactRunsMax = 20
	artifactTimeout = 90 * time.Second
	// artifactWait is how long the broker tries to start the next run of a task
	// whose last run ends now.
	artifactWait = 30 * time.Second
)

// artifactTools are the tools of the daemon, with the actions that no agent can
// use through the broker and the reason.
var artifactTools = map[string]map[string]string{
	"Artifact": {
		"share":  "Only the owner shares an artifact, with Share on its page.",
		"import": "The artifact service has no internet access. Get the files yourself and write them into the root folder.",
	},
	"ArtifactData": {},
	"ArtifactComments": {
		"wait": "Do not wait. End your turn: when the owner writes a comment, the broker continues your task with it.",
	},
}

// On tells if at least one agent can use artifacts.
func (s *ArtifactService) On() bool {
	return s != nil && (len(s.Agents) > 0 || s.Own != nil) && s.URL != "" && s.InfoFile != "" && s.PageURL != ""
}

// OnFor tells if this agent can use artifacts.
func (s *ArtifactService) OnFor(k key.Key) bool {
	if s != nil && s.Own != nil {
		a, ok := s.Own.Get(k.Agent)
		return s.On() && k.Platform == key.PlatformOwn && ok && a.Artifacts
	}
	return s.On() && listed(s.Agents, k)
}

func (s *ArtifactService) routes(mux *http.ServeMux) {
	mux.Handle("POST "+artifactsPrefix+"{tool}", s)
}

func (s *ArtifactService) logf(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
		return
	}
	log.Printf(format, args...)
}

func (s *ArtifactService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// folder is the part of the work volume that has the artifacts of a key.
func (s *ArtifactService) folder(k key.Key) string { return filepath.Join("artifacts", k.ID()) }

// workspace is that folder as the daemon and the sandbox see it.
func (s *ArtifactService) workspace(k key.Key) string {
	return filepath.Join(cmp.Or(s.WorkRoot, "/work"), s.folder(k))
}

// Mount makes the folder of the artifacts of the key and gives its mount.
func (s *ArtifactService) Mount(k key.Key) (Mount, error) {
	dir := s.workspace(k)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Mount{}, fmt.Errorf("make the artifact folder: %w", err)
	}
	return Mount{SubPath: s.folder(k), MountPath: dir}, nil
}

// has tells if the key made an artifact. A run with no artifact needs no work
// at its start and end.
func (s *ArtifactService) has(k key.Key) bool {
	d, err := os.ReadDir(s.workspace(k))
	return err == nil && len(d) > 0
}

// A session of the daemon is one key. Its name has all parts of the key, so the
// broker needs no table after a start. The parts have no dot. Built-in short
// platforms keep the 4-part form so an old broker can still read them; other
// platforms put the platform first (5 parts).
func artifactSession(k key.Key) string {
	if shortNames(k.Platform) {
		return strings.Join([]string{string(k.Kind), k.Scope, k.Agent, k.TaskID}, ".")
	}
	return strings.Join([]string{k.Platform, string(k.Kind), k.Scope, k.Agent, k.TaskID}, ".")
}

func keyOfSession(session string) (key.Key, bool) {
	p := strings.Split(session, ".")
	var k key.Key
	switch len(p) {
	case 4:
		// Old 4-part session with no platform field: Key.UnmarshalJSON infers it.
		b, _ := json.Marshal(struct {
			Kind   string `json:"kind"`
			Scope  string `json:"scope"`
			Agent  string `json:"agent"`
			TaskID string `json:"task_id"`
		}{p[0], p[1], p[2], p[3]})
		_ = json.Unmarshal(b, &k)
	case 5:
		k = key.Key{Platform: p[0], Kind: key.Kind(p[1]), Scope: p[2], Agent: p[3], TaskID: p[4]}
	default:
		return key.Key{}, false
	}
	return k, k.Validate() == nil
}

type artifactSessionRef struct {
	Session   string `json:"session"`
	Workspace string `json:"workspace"`
}

func (s *ArtifactService) ref(k key.Key) artifactSessionRef {
	return artifactSessionRef{artifactSession(k), s.workspace(k)}
}

// public changes the addresses of the daemon into those that work in the
// browser of the owner.
func (s *ArtifactService) public(b []byte) []byte {
	s.mu.Lock()
	port := s.port
	s.mu.Unlock()
	if port == "" {
		return b
	}
	return bytes.ReplaceAll(b, []byte("http://127.0.0.1:"+port), []byte(strings.TrimRight(s.PageURL, "/")))
}

// ServeHTTP runs one tool call of an agent. The path names the tool and the
// body has its arguments.
func (s *ArtifactService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g, err := s.Jobs.GrantOf(bearer(r))
	if err != nil {
		jobReply(w, nil, err)
		return
	}
	if !s.OnFor(g.Key) {
		jobReply(w, nil, jobErr(403, "this agent cannot use artifacts (the owner must add it to GC_ARTIFACTS_AGENTS in .env)"))
		return
	}
	tool := r.PathValue("tool")
	refused, ok := artifactTools[tool]
	if !ok {
		jobReply(w, nil, jobErr(404, "there is no tool %q: use Artifact, ArtifactData or ArtifactComments", tool))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, artifactsMaxBody))
	if err != nil {
		jobReply(w, nil, jobErr(413, "the request is too large (the limit is 8 MiB): write large files into the root folder of the artifact"))
		return
	}
	var args map[string]any
	if json.Unmarshal(body, &args) != nil || args == nil {
		jobReply(w, nil, jobErr(400, "the body must be a JSON object with the arguments of the tool"))
		return
	}
	action, _ := args["action"].(string)
	if tool == "Artifact" && (action == "" || action == "publish") {
		args["open"] = "never" // there is no browser near the daemon
	}
	if why := refused[action]; why != "" {
		if s.Own != nil && action == "wait" {
			why = ownNoWait
		}
		jobReply(w, nil, jobErr(403, "%s", why))
		return
	}
	if err := os.MkdirAll(s.workspace(g.Key), 0o700); err != nil {
		jobReply(w, nil, fmt.Errorf("make the artifact folder: %w", err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), artifactTimeout)
	defer cancel()
	if s.Own == nil {
		// A call comes only from a run.
		if err := s.status(ctx, g.Key, "running"); err != nil {
			jobReply(w, nil, s.callErr(err))
			return
		}
		// The daemon adds the messages that wait to the answer of a tool and counts
		// them as handled. An agent that cuts the answer would lose the words of the
		// owner. So they wait in the daemon until the run ends (deliverWaiting). An own
		// agent has no such end: it gets them in the answer.
		defer s.keepWaiting(ctx, g.Key)()
	}
	var out json.RawMessage
	err = s.call(ctx, "tools.call", map[string]any{"name": tool, "arguments": args, "caller": s.ref(g.Key)}, &out)
	if err != nil {
		jobReply(w, nil, s.callErr(err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(append(s.public(out), '\n'))
}

// keepWaiting takes the messages of the key that wait out of the daemon. The
// function that it gives puts them back.
func (s *ArtifactService) keepWaiting(ctx context.Context, k key.Key) func() {
	var out inboxMessages
	if err := s.call(ctx, "inbox.take", s.ref(k), &out); err != nil {
		return func() {}
	}
	return func() { s.putBack(k, out.Messages) }
}

type inboxMessages struct {
	Messages []json.RawMessage `json:"messages"`
}

// putBack gives messages back to the daemon, also after the agent left.
func (s *ArtifactService) putBack(k key.Key, messages []json.RawMessage) {
	if len(messages) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ref := s.ref(k)
	if err := s.call(ctx, "inbox.return", map[string]any{"session": ref.Session, "workspace": ref.Workspace, "messages": messages}, nil); err != nil {
		s.logf("artifacts: %d message(s) of key %s are lost: %v", len(messages), k.ID(), err)
	}
}

var errNoArtifacts = errors.New("the artifact service does not answer")

func (s *ArtifactService) callErr(err error) error {
	var re *rpcError
	if errors.As(err, &re) {
		return jobErr(400, "%s", re.Message)
	}
	s.logf("artifacts: %v", err)
	return jobErr(502, "the artifact service does not answer now. Try again one time, then write it in your report")
}

// status tells the daemon that the session of the key works or not. The page of
// an artifact shows it. The first time, it makes the session known.
func (s *ArtifactService) status(ctx context.Context, k key.Key, state string) error {
	ref := s.ref(k)
	s.mu.Lock()
	known := s.attached[ref.Session]
	s.mu.Unlock()
	params := map[string]any{"session": ref.Session, "workspace": ref.Workspace, "status": state}
	if known {
		return s.call(ctx, "session.status", params, nil)
	}
	params["title"] = k.TaskID
	var out struct {
		Inbox []json.RawMessage `json:"inbox"`
	}
	if err := s.call(ctx, "session.attach", params, &out); err != nil {
		return err
	}
	s.mu.Lock()
	if s.attached != nil {
		s.attached[ref.Session] = true
	}
	s.mu.Unlock()
	// The attach took the waiting messages out. They wait for the end of the run.
	s.putBack(k, out.Inbox)
	return nil
}

// RunStarted and RunEnded follow the runs of the broker. They return at once.
func (s *ArtifactService) RunStarted(k key.Key) {
	if s.OnFor(k) && s.has(k) {
		go s.setStatus(k, "running")
	}
}

func (s *ArtifactService) RunEnded(k key.Key) {
	if s.OnFor(k) && s.has(k) {
		go func() {
			if s.active(k) { // a different run of the key
				return
			}
			s.setStatus(k, "idle")
			s.deliverWaiting(k)
		}()
	}
}

func (s *ArtifactService) active(k key.Key) bool { return s.Active != nil && s.Active(k) }

func (s *ArtifactService) setStatus(k key.Key, state string) {
	ctx, cancel := context.WithTimeout(context.Background(), artifactTimeout)
	defer cancel()
	if err := s.status(ctx, k, state); err != nil && !errors.Is(err, errNoArtifacts) {
		s.logf("artifacts: status of key %s: %v", k.ID(), err)
	}
}

// artifactMessage is a comment or a request of a page.
type artifactMessage struct {
	Session string `json:"session"`
	Text    string `json:"text"` // written for the agent
	Source  struct {
		Reason string `json:"reason"` // comment, request or task
		From   struct {
			Kind string `json:"kind"`
		} `json:"from"`
	} `json:"source"`
}

// fromOwner tells if the owner wrote the message. The end of a background action
// or the words of a different person start no run.
func (m artifactMessage) fromOwner() bool {
	return m.Source.From.Kind == "owner" && (m.Source.Reason == "comment" || m.Source.Reason == "request")
}

// wake gets a message of a page. "held" and "failed" keep it with the daemon.
func (s *ArtifactService) wake(m artifactMessage) string {
	k, ok := keyOfSession(m.Session)
	if !ok || s.Own != nil || !s.OnFor(k) || !m.fromOwner() {
		return "held"
	}
	// RunEnded starts one more run with it.
	if s.active(k) {
		return "held"
	}
	if err := s.start(k, m.Text); err != nil {
		var busy errBusy
		if errors.As(err, &busy) {
			go s.deliverWaiting(k)
			return "held"
		}
		s.logf("artifacts: a page of key %s could not start a run: %v", k.ID(), err)
		return "failed"
	}
	return "resumed"
}

// deliverWaiting starts a run with the messages that came while the last run
// was active.
func (s *ArtifactService) deliverWaiting(k key.Key) {
	ctx, cancel := context.WithTimeout(context.Background(), artifactTimeout)
	defer cancel()
	var out inboxMessages
	if err := s.call(ctx, "inbox.take", s.ref(k), &out); err != nil || len(out.Messages) == 0 {
		return
	}
	var texts []string
	for _, raw := range out.Messages {
		var m artifactMessage
		if json.Unmarshal(raw, &m) == nil && m.fromOwner() {
			texts = append(texts, m.Text)
		}
	}
	err := error(nil)
	if len(texts) > 0 {
		// The task ends a moment after its run.
		for end := time.Now().Add(artifactWait); ; time.Sleep(300 * time.Millisecond) {
			err = s.start(k, strings.Join(texts, "\n\n"))
			var busy errBusy
			if !errors.As(err, &busy) || time.Now().After(end) || s.active(k) {
				break
			}
		}
		if err == nil {
			return
		}
		s.logf("artifacts: %d message(s) of a page of key %s wait: %v", len(texts), k.ID(), err)
	}
	s.putBack(k, out.Messages)
}

const artifactIntro = adapter.ArtifactIntro + "\n\n"

// start continues the task of the key with text.
func (s *ArtifactService) start(k key.Key, text string) error {
	if !s.permit(k) {
		return fmt.Errorf("the pages of this task started %d runs in one hour", artifactRunsMax)
	}
	text = artifactIntro + string(s.public([]byte(text)))
	var err error
	switch {
	case k.Platform == key.PlatformLocal && k.Kind == key.KindTask && s.StartTask != nil:
		_, err = s.StartTask(PageRunSpec{Task: k.TaskID, Prompt: text, Continue: true, From: fromArtifact})
		if errors.Is(err, errNoTask) && (k.Agent == wire.ProgramClaude || k.Agent == wire.ProgramCodex) {
			// The broker keeps the last tasks only. The key and the folders of
			// an older one are the same.
			_, err = s.StartTask(PageRunSpec{Task: k.TaskID, Program: k.Agent, Prompt: text, Resume: true, From: fromArtifact})
		}
	case s.Platforms.Can(k, adapter.CapWake):
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		err = s.Platforms.Of(k).Wake(ctx, k, WakeEvent{
			ID:   randomID(),
			Type: adapter.ArtifactCommented,
			Text: text,
		})
	default:
		err = fmt.Errorf("a run of the kind %q cannot continue from a page", k.Kind)
	}
	if err == nil {
		s.logf("artifacts: a page continues key %s", k.ID())
		s.mu.Lock()
		s.asks[k.ID()] = append(s.asks[k.ID()], s.now())
		s.mu.Unlock()
	}
	return err
}

// permit tells if the pages of the key can start one more run.
func (s *ArtifactService) permit(k key.Key) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asks == nil {
		s.asks = map[string][]time.Time{}
	}
	old := s.now().Add(-time.Hour)
	kept := slices.DeleteFunc(s.asks[k.ID()], func(t time.Time) bool { return t.Before(old) })
	s.asks[k.ID()] = kept
	return len(kept) < artifactRunsMax
}

// ---- the connection to the daemon ----

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    struct {
		Fix string `json:"fix"`
	} `json:"data"`
}

func (e *rpcError) Error() string { return e.Message }

type rpcMessage struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// harnessConn is one connection. Both sides call.
type harnessConn struct {
	ws   *websocket.Conn
	ctx  context.Context
	mu   sync.Mutex
	next int
	wait map[string]chan rpcMessage
}

func (c *harnessConn) send(ctx context.Context, m rpcMessage) error {
	m.Version = "2.0"
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return c.ws.Write(ctx, websocket.MessageText, b)
}

func (c *harnessConn) call(ctx context.Context, method string, params, out any) error {
	p, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ch := make(chan rpcMessage, 1)
	c.mu.Lock()
	c.next++
	id := fmt.Sprint(c.next)
	c.wait[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.wait, id)
		c.mu.Unlock()
	}()
	if err := c.send(ctx, rpcMessage{ID: json.RawMessage(id), Method: method, Params: p}); err != nil {
		return fmt.Errorf("%w: %v", errNoArtifacts, err)
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return m.Error
		}
		if out != nil {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	case <-c.ctx.Done():
		return errNoArtifacts
	case <-ctx.Done():
		return fmt.Errorf("%s: %w", method, ctx.Err())
	}
}

func (s *ArtifactService) call(ctx context.Context, method string, params, out any) error {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c == nil {
		return errNoArtifacts
	}
	return c.call(ctx, method, params, out)
}

// Run keeps the connection to the daemon until ctx ends.
func (s *ArtifactService) Run(ctx context.Context) {
	if !s.On() {
		return
	}
	last := ""
	for ctx.Err() == nil {
		err := s.connect(ctx)
		if ctx.Err() != nil {
			return
		}
		if t := fmt.Sprint(err); t != last {
			last = t
			s.logf("artifacts: no connection to the service: %v", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

type daemonInfo struct {
	Port  int    `json:"port"`
	Token string `json:"token"`
}

func (s *ArtifactService) info() (daemonInfo, error) {
	var d daemonInfo
	b, err := os.ReadFile(s.InfoFile)
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(b, &d); err != nil || d.Port == 0 || d.Token == "" {
		return d, errors.New("daemon.json is not complete")
	}
	return d, nil
}

// connect makes one connection and reads it until it ends.
func (s *ArtifactService) connect(ctx context.Context) error {
	d, err := s.info()
	if err != nil {
		return err
	}
	u, err := url.Parse(strings.TrimRight(s.URL, "/"))
	if err != nil {
		return err
	}
	u.Scheme, u.Path = "ws", "/__harness"
	dctx, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	// The daemon answers only to its own local names.
	ws, _, err := websocket.Dial(dctx, u.String(), &websocket.DialOptions{HTTPClient: s.HTTP, Subprotocols: []string{"open-artifacts-harness"}, Host: fmt.Sprintf("127.0.0.1:%d", d.Port)})
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(64 << 20)
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := &harnessConn{ws: ws, ctx: rctx, wait: map[string]chan rpcMessage{}}
	fail := make(chan error, 1)
	go func() {
		defer cancel()
		fail <- s.read(c)
	}()
	var hello struct {
		Daemon string `json:"daemon"`
	}
	me := map[string]any{
		"harness": artifactsHarness, "token": d.Token, "protocols": map[string]int{"min": 1, "max": 1},
		// resume: the broker can continue a task that has no run.
		"caps": map[string]any{"agentName": "Groundcrew", "tools": "native", "wake": map[string]bool{"resume": true}},
	}
	if s.Own != nil {
		maps.Copy(me, ownHarness)
	}
	err = c.call(dctx, "hello", me, &hello)
	if err != nil {
		return fmt.Errorf("hello: %w", err)
	}
	s.mu.Lock()
	s.conn, s.port, s.attached = c, fmt.Sprint(d.Port), map[string]bool{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.conn, s.attached = nil, nil
		s.mu.Unlock()
	}()
	s.logf("artifacts: connected to Open Artifacts %s", hello.Daemon)
	return <-fail
}

// read takes the messages of the daemon until the connection ends.
func (s *ArtifactService) read(c *harnessConn) error {
	for {
		_, b, err := c.ws.Read(c.ctx)
		if err != nil {
			return err
		}
		var m rpcMessage
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		if m.Method == "" {
			c.mu.Lock()
			ch := c.wait[string(m.ID)]
			delete(c.wait, string(m.ID))
			c.mu.Unlock()
			if ch != nil {
				ch <- m
			}
			continue
		}
		if len(m.ID) == 0 { // a notification
			continue
		}
		go func() {
			answer := rpcMessage{ID: m.ID}
			if m.Method != "wake.deliver" {
				answer.Error = &rpcError{Code: -32601, Message: "method not found"}
			} else {
				var p artifactMessage
				state := "failed"
				if json.Unmarshal(m.Params, &p) == nil {
					state = s.wake(p)
				}
				answer.Result, _ = json.Marshal(map[string]string{"status": state})
			}
			ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
			defer cancel()
			_ = c.send(ctx, answer)
		}()
	}
}

// ---- the page Artifacts of the portal ----

// ArtifactView is one artifact in the portal.
type ArtifactView struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Type    string    `json:"type"`
	URL     string    `json:"url"`
	Task    string    `json:"task"` // the task, or the issue
	Kind    string    `json:"kind"` // of the key
	Agent   string    `json:"agent"`
	Working bool      `json:"working"`
	Waiting int       `json:"waiting"` // requests of the owner that no run took
	Changed time.Time `json:"changed"`
	Label   Label     `json:"label"` // of the task; the page Artifacts sets it
	key     key.Key
}

// List gives the artifacts, the newest change first.
func (s *ArtifactService) List(ctx context.Context) ([]ArtifactView, error) {
	d, err := s.info()
	if err != nil {
		return nil, errNoArtifacts
	}
	rq, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.URL, "/")+"/api/open-artifacts.artifacts", nil)
	if err != nil {
		return nil, err
	}
	rq.Host = fmt.Sprintf("127.0.0.1:%d", d.Port)
	rq.Header.Set("Authorization", "Bearer "+d.Token)
	hc := s.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := hc.Do(rq)
	if err != nil {
		return nil, errNoArtifacts
	}
	defer resp.Body.Close()
	var in struct {
		Artifacts []struct {
			ID        string    `json:"id"`
			Title     string    `json:"title"`
			Type      string    `json:"type"`
			UpdatedAt time.Time `json:"updatedAt"`
			ContentAt time.Time `json:"contentAt"`
			Owner     *struct {
				Session string `json:"session"`
				Working bool   `json:"working"`
			} `json:"owner"`
			Requests []struct {
				State string `json:"state"`
			} `json:"requests"`
		} `json:"artifacts"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&in) != nil {
		return nil, errNoArtifacts
	}
	out := []ArtifactView{}
	for _, a := range in.Artifacts {
		v := ArtifactView{ID: a.ID, Title: a.Title, Type: a.Type, URL: strings.TrimRight(s.PageURL, "/") + "/a/" + url.PathEscape(a.ID), Changed: a.UpdatedAt}
		if a.ContentAt.After(v.Changed) {
			v.Changed = a.ContentAt
		}
		if a.Owner != nil {
			if k, ok := keyOfSession(a.Owner.Session); ok {
				v.Task, v.Kind, v.Agent, v.key = k.TaskID, string(k.Kind), k.Agent, k
			}
			v.Working = a.Owner.Working
		}
		for _, r := range a.Requests {
			if r.State == "waiting" {
				v.Waiting++
			}
		}
		out = append(out, v)
	}
	slices.SortStableFunc(out, func(a, b ArtifactView) int { return b.Changed.Compare(a.Changed) })
	return out, nil
}
