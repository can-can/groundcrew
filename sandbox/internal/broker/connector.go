package broker

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// ConnectorService gives the agents in the sandboxes the HTTP API of the
// owner's OpenConnector (github.com/oomol-lab/open-connector): the accounts
// that the owner connected there, and the actions on them. A sandbox has no
// way to the connector and never gets its token: the broker adds the runtime
// token and sends only the paths of connectorAllowed. So an agent can find and
// run actions, but it cannot make, change or read a connection.
type ConnectorService struct {
	Jobs      *JobService // knows the run of a token
	Agents    []string    // agent IDs, or "all"
	BaseURL   string      // the connector, for example http://host.docker.internal:3300
	TokenFile string      // file with the runtime token of the connector
	// Admin is optional. With it, the write rule of the owner applies (an
	// agent runs only read actions until the owner permits more for a
	// service), and each run of an action goes to the call log.
	Admin *ConnectorAdmin
	HTTP  *http.Client
}

const (
	connectorPrefix  = "/v1/connector"
	connectorMaxBody = 1 << 20
	connectorMaxResp = 4 << 20
	connectorTimeout = 120 * time.Second
)

// On tells if at least one agent can use the connector.
func (s *ConnectorService) On() bool {
	return s != nil && len(s.Agents) > 0 && s.BaseURL != "" && s.TokenFile != ""
}

// OnFor tells if this agent can use the connector.
func (s *ConnectorService) OnFor(k key.Key) bool {
	// An own agent needs its name in the list of each service, so the broker must have the lists.
	return s.On() && (listed(s.Agents, k) || k.Platform == key.PlatformOwn && s.Admin.On())
}

func (s *ConnectorService) routes(mux *http.ServeMux) {
	mux.Handle(connectorPrefix+"/", s)
}

// connectorAllowed tells if an agent can send method to path (a path of the
// connector, for example /v1/actions/search). Read: the catalog and the list
// of connected accounts. Write: only "run one action". Not allowed: the
// connection API (/v1/connections), the raw provider proxy (/v1/proxy),
// triggers, MCP and all of the admin API (/api).
func connectorAllowed(method, path string) bool {
	seg := strings.Split(strings.Trim(path, "/"), "/")
	if len(seg) < 2 || seg[0] != "v1" || slices.Contains(seg, "..") || slices.Contains(seg, "") {
		return false
	}
	switch seg[1] {
	case "health", "providers":
		return method == http.MethodGet && len(seg) == 2
	case "apps":
		if method != http.MethodGet {
			return false
		}
		return len(seg) == 2 || (len(seg) == 3 && seg[2] == "authenticated") || (len(seg) == 4 && seg[2] == "services")
	case "actions":
		switch len(seg) {
		case 2:
			return method == http.MethodGet
		case 3: // /v1/actions/search, or one action: GET its guide, POST to run it
			if seg[2] == "search" {
				return method == http.MethodGet
			}
			return method == http.MethodGet || method == http.MethodPost
		}
	}
	return false
}

// The connector gives 10 actions for a search with no limit, and 50 at most.
const (
	searchDefault = 10
	searchMost    = 50
)

// searchLimit gives the number of actions that the agent wants, and the query for the
// connector. The broker takes the services out that the agent cannot use, so it asks for
// the most: the first 10 can all be of these services. A limit that is not good goes to
// the connector as it is, for its error.
func searchLimit(q url.Values) (want int, query string) {
	want = searchDefault
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > searchMost {
			return 0, q.Encode()
		}
		want = n
	}
	q.Set("limit", strconv.Itoa(searchMost))
	return want, q.Encode()
}

func (s *ConnectorService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g, err := s.Jobs.GrantOf(bearer(r))
	if err != nil {
		jobReply(w, nil, err)
		return
	}
	if !s.OnFor(g.Key) {
		jobReply(w, nil, jobErr(403, "this agent cannot use the connector (the owner must add it to GC_CONNECTOR_AGENTS in .env)"))
		return
	}
	path := strings.TrimPrefix(r.URL.Path, connectorPrefix)
	if !connectorAllowed(r.Method, path) {
		jobReply(w, nil, jobErr(403, "%s %s is not allowed through the broker: you can list and search (GET /v1/apps, /v1/providers, /v1/actions, /v1/actions/search), read one action (GET /v1/actions/<id>) and run it (POST /v1/actions/<id>). Only the owner connects accounts, in the portal, page Tools", r.Method, path))
		return
	}
	action, op := "", ""
	if one := strings.TrimPrefix(path, "/v1/actions/"); s.Admin != nil && one != path && one != "search" {
		service := serviceOfAction(one)
		access, listed := s.Admin.accessOf(r.Context(), service)
		run := r.Method == http.MethodPost
		if !access.serves(g.Key) && (listed || run) {
			why := notForAgent(service)
			if run {
				s.Admin.Record(ConnectorCall{At: time.Now().UTC(), KeyID: g.Key.ID(), Agent: g.Key.Agent, Action: one, Op: s.Admin.opOf(r.Context(), one), Status: 403, Refused: true, ErrorMsg: "the agent is not in the list of this service"})
				log.Printf("connector: key=%s run %s refused: the agent is not in the list of %s", g.Key.ID(), one, service)
			}
			jobReply(w, nil, jobErr(403, "%s", why))
			return
		}
	}
	if r.Method == http.MethodPost {
		action = strings.TrimPrefix(path, "/v1/actions/")
		if s.Admin != nil {
			var ok bool
			var why string
			if op, ok, why = s.Admin.Allow(r.Context(), action); !ok {
				s.Admin.Record(ConnectorCall{At: time.Now().UTC(), KeyID: g.Key.ID(), Agent: g.Key.Agent, Action: action, Op: op, Status: 403, Refused: true, ErrorMsg: "the write rule of the owner"})
				log.Printf("connector: key=%s run %s refused by the write rule (type %q)", g.Key.ID(), action, op)
				jobReply(w, nil, jobErr(403, "%s", why))
				return
			}
		}
	}
	tok, err := os.ReadFile(s.TokenFile)
	if err != nil || strings.TrimSpace(string(tok)) == "" {
		jobReply(w, nil, jobErr(503, "the connector is not set up: the broker has no runtime token for it (ask the admin)"))
		return
	}
	base, err := url.Parse(strings.TrimRight(s.BaseURL, "/"))
	if err != nil || base.Host == "" {
		jobReply(w, nil, jobErr(503, "the connector is not set up: its URL is not valid (ask the admin)"))
		return
	}
	u := *base
	u.Path, u.RawQuery = base.Path+path, r.URL.RawQuery
	limit := 0
	if s.Admin != nil && path == "/v1/actions/search" {
		limit, u.RawQuery = searchLimit(r.URL.Query())
	}
	rq, err := http.NewRequestWithContext(r.Context(), r.Method, u.String(), http.MaxBytesReader(w, r.Body, connectorMaxBody))
	if err != nil {
		jobReply(w, nil, jobErr(400, "bad request"))
		return
	}
	// Only these headers go on: nothing from the sandbox that names a user or a token.
	if ct := r.Header.Get("Content-Type"); ct != "" {
		rq.Header.Set("Content-Type", ct)
	}
	if ik := r.Header.Get("Idempotency-Key"); ik != "" {
		rq.Header.Set("Idempotency-Key", ik)
	}
	rq.Header.Set("Accept", "application/json")
	rq.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	hc := s.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: connectorTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	start := time.Now()
	resp, err := hc.Do(rq)
	if err != nil {
		log.Printf("connector: key=%s %s %s failed: %v", g.Key.ID(), r.Method, path, safetext.Cause(err))
		jobReply(w, nil, jobErr(502, "the connector does not answer (ask the admin: is open-connector running?)"))
		return
	}
	defer resp.Body.Close()
	if r.Method == http.MethodPost {
		// The record of each action that an agent ran. No input and no output.
		log.Printf("connector: key=%s run %s status=%d in %s", g.Key.ID(), action, resp.StatusCode, time.Since(start).Round(time.Millisecond))
		if s.Admin != nil {
			s.Admin.Record(ConnectorCall{At: time.Now().UTC(), KeyID: g.Key.ID(), Agent: g.Key.Agent, Action: action, Op: op, Status: resp.StatusCode, Millis: time.Since(start).Milliseconds()})
		}
	}
	out := io.LimitReader(resp.Body, connectorMaxResp)
	if s.Admin != nil && r.Method == http.MethodGet && resp.StatusCode == http.StatusOK {
		// The agent does not see the services that the owner did not give it.
		b, err := io.ReadAll(out)
		if err == nil {
			b, err = s.Admin.visible(r.Context(), g.Key, strings.HasPrefix(path, "/v1/apps"), limit, b)
		}
		if err != nil {
			log.Printf("connector: key=%s %s: the answer is not readable: %v", g.Key.ID(), path, safetext.Cause(err))
			jobReply(w, nil, jobErr(502, "the answer of the connector is too large or not readable: ask for one service (?service=<name>) or search"))
			return
		}
		out = bytes.NewReader(b)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, out)
}
