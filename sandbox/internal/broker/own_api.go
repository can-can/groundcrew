package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

// OwnAPI is the HTTP API for the own agents (see OwnAgent), at /v1/ of the address of
// the portal. It checks the caller, and then gives the request to the same services
// that the sandboxes use. No sandbox and no run starts.
//
// A service knows its caller from a job token. For each request, this API makes a job
// token with the rights that the agent has now, and ends it after the request. So a
// change of the owner is good for the next request, and the token of an own agent is
// good only here, not on the API of the sandboxes.
type OwnAPI struct {
	Agents    *OwnAgents
	Jobs      *JobService
	Connector *ConnectorService
	Artifacts *ArtifactService // the one with Own set, not the one of the sandboxes
	PageURL   string           // of the portal
	WorkRoot  string           // "": /work
	UID, GID  int              // of the files of the jobs
	// Machines gives the number of Macs and of Linux machines that are connected.
	Machines func() (macs, linux int)
	// Stopping ends when the broker stops: a request that waits gives its answer then.
	Stopping <-chan struct{}

	pairs PairCodes
	// folders: CleanUp removes no folder while a job gets its results folder.
	folders sync.RWMutex
}

const (
	// ownTaskHeader has the name of the task of a request.
	ownTaskHeader = "X-Groundcrew-Task"
	ownTaskMax    = 200
	// ownWaitMax is the longest wait for the end of a job in one request.
	ownWaitMax = 300 * time.Second
)

// gate gives the requests to /v1/ to this API, and all others to next. The names
// *.type.localhost and *.frame.localhost are of the artifacts, not of the portal.
func (o *OwnAPI) gate(next http.Handler) http.Handler {
	api := o.handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := hostName(r.Host)
		if r.URL.Path != "/v1" && !strings.HasPrefix(r.URL.Path, "/v1/") || strings.HasSuffix(host, ".type.localhost") || strings.HasSuffix(host, ".frame.localhost") {
			next.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		switch {
		// A web site can give its own name the address of this computer (DNS rebinding).
		case host != "localhost" && host != "127.0.0.1" && host != "::1":
			jobReply(w, nil, jobErr(421, "this API answers only on the computer of the owner, at the name localhost"))
		// Only a browser sends these headers. No page calls this API, also not the portal.
		case r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "":
			jobReply(w, nil, jobErr(403, "a web page cannot call this API"))
		default:
			api.ServeHTTP(w, r)
		}
	})
}

// hostName gives the name in a Host header, without the port.
func hostName(hostport string) string {
	h, _, err := net.SplitHostPort(hostport)
	if err != nil {
		h = strings.Trim(hostport, "[]")
	}
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

// ownCall is a request of an own agent that has access.
type ownCall struct {
	agent OwnAgent
	task  string
	grant JobGrant
	token string // the job token of this request
}

func (o *OwnAPI) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/access", o.access)
	mux.HandleFunc("GET /v1/me", o.as(o.me))
	mux.HandleFunc("/v1/connector/", o.as(o.connector))
	mux.HandleFunc("POST /v1/jobs", o.as(o.submit))
	mux.HandleFunc("GET /v1/jobs", o.as(o.list))
	mux.HandleFunc("GET /v1/jobs/{id}", o.as(o.job))
	mux.HandleFunc("POST /v1/jobs/{id}/cancel", o.as(o.cancel))
	mux.HandleFunc("GET /v1/jobs/{id}/files/{path...}", o.as(o.jobFile))
	mux.HandleFunc("POST /v1/artifacts/{tool}", o.as(o.artifact))
	mux.HandleFunc("PUT /v1/artifacts/files/{path...}", o.as(o.putFile))
	mux.HandleFunc("/", o.as(func(w http.ResponseWriter, r *http.Request, _ ownCall) {
		jobReply(w, nil, jobErr(404, "there is no %s %s in this API", r.Method, r.URL.Path))
	}))
	return mux
}

// as finds the agent of the request and makes its job token.
func (o *OwnAPI) as(f func(http.ResponseWriter, *http.Request, ownCall)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, ok := o.Agents.Use(bearer(r))
		if !ok {
			w.Header().Set("Connection", "close") // the server does not read a large body
			jobReply(w, nil, jobErr(401, "this agent is not connected to Groundcrew: it has no token, the owner removed its access, or it made no request for 30 days. Ask for a connection with: api.sh connect"))
			return
		}
		if o.nothing(a) {
			w.Header().Set("Connection", "close")
			jobReply(w, nil, jobErr(403, "the owner permitted nothing for this agent. The owner can turn on services and artifacts in the portal on the page Tools (%s), and macOS and Linux jobs on the page Machines (%s)", o.page("tools"), o.page("machines")))
			return
		}
		given := r.Header.Get(ownTaskHeader)
		task := strings.TrimSpace(safetext.Line(given, ownTaskMax))
		if task == "" || !utf8.ValidString(given) || len(given) > ownTaskMax {
			w.Header().Set("Connection", "close")
			jobReply(w, nil, jobErr(400, "the header %s must have the name of the task (%d bytes at most), for example the repository and the branch", ownTaskHeader, ownTaskMax))
			return
		}
		o.Agents.note(a, task)
		c := ownCall{agent: a, task: task}
		k := a.key(task)
		c.grant = JobGrant{Key: k, AgentName: a.Name, Workdir: ownWorkdir(o.WorkRoot, k), UID: o.UID, GID: o.GID, NoMacOS: !a.MacOS, Linux: a.Linux}
		c.token = o.Jobs.Grant(c.grant)
		defer o.Jobs.Revoke(c.token)
		f(w, r, c)
	}
}

func (o *OwnAPI) page(parts string) string { return strings.TrimRight(o.PageURL, "/") + "/#" + parts }

// nothing tells if the owner turned on nothing for the agent.
func (o *OwnAPI) nothing(a OwnAgent) bool {
	return a.OwnRights == OwnRights{} && len(o.connectors().servicesOf(a.ref())) == 0
}

func (o *OwnAPI) connectors() *ConnectorAdmin {
	if o.Connector == nil {
		return nil
	}
	return o.Connector.Admin
}

// passOn gives the request to a service of the sandboxes, with the job token.
func (c ownCall) passOn(h http.Handler, w http.ResponseWriter, r *http.Request) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+c.token)
	h.ServeHTTP(w, r)
}

// access is the way to a token. Without a secret, the agent gets a code for the owner
// and a secret. With the secret, it asks if the owner decided. The answer after Allow
// has the token, one time.
func (o *OwnAPI) access(w http.ResponseWriter, r *http.Request) {
	if t, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); t != "application/json" {
		jobReply(w, nil, jobErr(415, "the body must be JSON, with the header Content-Type: application/json"))
		return
	}
	var in struct {
		Agent  string `json:"agent"`
		Secret string `json:"secret"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil {
		jobReply(w, nil, jobErr(400, `the body must be a JSON object, for example {"agent":"Claude Code"}`))
		return
	}
	if in.Secret == "" {
		code, secret, ok := o.pairs.Request(ownAgentName(in.Agent), "")
		if !ok {
			w.Header().Set("Retry-After", "300")
			jobReply(w, nil, jobErr(429, "too many agents wait for the owner. Try again in 5 minutes"))
			return
		}
		jobReply(w, map[string]any{"code": code, "secret": secret, "page": o.page("connect"), "expires_in": int(pairLife / time.Second)}, nil)
		return
	}
	state, id := o.pairs.Poll(in.Secret)
	if state != pairSignedIn {
		jobReply(w, map[string]string{"state": state}, nil)
		return
	}
	token, err := o.Agents.Mint(id)
	if err != nil {
		log.Printf("own agents: no token for %s: %v", id, err)
		jobReply(w, map[string]string{"state": pairExpired}, nil)
		return
	}
	log.Printf("own agents: %s is connected", id)
	jobReply(w, map[string]string{"state": "allowed", "token": token}, nil)
}

// OwnService is a service of the connector that the agent can use.
type OwnService struct {
	Service string `json:"service"`
	Name    string `json:"name"`
	Level   string `json:"level"` // read, write or all: which actions it can run
}

// me tells the agent what it can use now.
func (o *OwnAPI) me(w http.ResponseWriter, r *http.Request, c ownCall) {
	macs, linux := 0, 0
	if o.Machines != nil {
		macs, linux = o.Machines()
	}
	out := struct {
		Agent    string       `json:"agent"`
		Task     string       `json:"task"`
		Ends     time.Time    `json:"ends"` // without a request until then, the access ends
		Services []OwnService `json:"services"`
		// Fault tells why the list of the services is not complete.
		Fault     string `json:"services_error,omitempty"`
		MacOSJobs bool   `json:"macos_jobs"`
		Macs      int    `json:"macs"`
		LinuxJobs bool   `json:"linux_jobs"`
		Linux     int    `json:"linux_machines"`
		Artifacts bool   `json:"artifacts"`
		// Folder is where PUT /v1/artifacts/files/ puts the files of this task.
		Folder string `json:"artifact_folder,omitempty"`
	}{Agent: c.agent.Name, Task: c.task, Ends: c.agent.ends(), Services: []OwnService{},
		MacOSJobs: c.agent.MacOS, Macs: macs, LinuxJobs: c.agent.Linux, Linux: linux}
	if o.Artifacts.OnFor(c.grant.Key) {
		out.Artifacts, out.Folder = true, o.Artifacts.workspace(c.grant.Key)
	}
	if o.Connector.On() && o.connectors().On() {
		_, rows, err := o.connectors().List(r.Context(), "", "", true, 0, 0)
		if err != nil {
			out.Fault = "the connector does not answer now"
		}
		for _, row := range rows {
			if row.Connected && row.Access.serves(c.grant.Key) {
				out.Services = append(out.Services, OwnService{row.Service, row.Name, row.Level})
			}
		}
	}
	jobReply(w, out, nil)
}

func (o *OwnAPI) connector(w http.ResponseWriter, r *http.Request, c ownCall) {
	// Without the admin part, the broker has no list of agents and no write rule.
	if !o.Connector.On() || !o.connectors().On() {
		jobReply(w, nil, jobErr(503, "the connector is not set up in this Groundcrew"))
		return
	}
	c.passOn(o.Connector, w, r)
}

func (o *OwnAPI) submit(w http.ResponseWriter, r *http.Request, c ownCall) {
	locked := false
	defer func() {
		if locked {
			o.folders.RUnlock()
		}
	}()
	submitJob(o.Jobs, w, r, c.token, func(sp JobSpec) error {
		macs, linux := 1, 1
		if o.Machines != nil {
			macs, linux = o.Machines()
		}
		switch {
		case sp.OS == osLinux && !c.agent.Linux:
			return jobErr(403, "the owner did not permit Linux jobs for this agent. The owner can turn them on in the portal, page Machines (%s)", o.page("machines"))
		case sp.OS == "" && !c.agent.MacOS:
			return jobErr(403, "the owner did not permit macOS jobs for this agent. The owner can turn them on in the portal, page Machines (%s)", o.page("machines"))
		case sp.OS == osLinux && linux == 0:
			return jobErr(409, "no Linux machine is connected. The owner can add one in the portal, page Machines (%s)", o.page("machines"))
		case sp.OS == "" && macs == 0:
			return jobErr(409, "no Mac is connected. The owner can add one in the portal, page Machines (%s)", o.page("machines"))
		}
		o.folders.RLock()
		locked = true
		if err := os.MkdirAll(c.grant.Workdir, 0o755); err != nil {
			return fmt.Errorf("make the folder of the task: %w", err)
		}
		return nil
	})
}

func (o *OwnAPI) list(w http.ResponseWriter, _ *http.Request, c ownCall) {
	js, err := o.Jobs.List(c.token)
	if js == nil {
		js = []Job{}
	}
	jobReply(w, js, err)
}

// job gives the state of a job. With wait=N it answers at the end of the job, or after
// N seconds. An own agent gets no wake-up, so it must be able to wait.
func (o *OwnAPI) job(w http.ResponseWriter, r *http.Request, c ownCall) {
	wait := time.Duration(0)
	if v := r.URL.Query().Get("wait"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			jobReply(w, nil, jobErr(400, "wait must be seconds, 300 at most"))
			return
		}
		wait = min(time.Duration(min(n, 3600))*time.Second, ownWaitMax)
	}
	// The read limit of the portal (30 s) would end the wait.
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go func() {
		select {
		case <-o.Stopping: // the job continues, and the agent asks the next broker
			cancel()
		case <-ctx.Done():
		}
	}()
	j, err := o.Jobs.Wait(ctx, c.token, r.PathValue("id"), wait)
	var je *JobError
	if errors.As(err, &je) && je.Status == 404 {
		// The broker forgets the jobs that ended when it starts again. Their results stay.
		if old, ok := o.savedJob(c, r.PathValue("id")); ok {
			j, err = old, nil
		} else {
			err = jobErr(404, "there is no job %q of the task %q. Groundcrew keeps the results for 7 days", r.PathValue("id"), c.task)
		}
	}
	jobReply(w, j, err)
}

func (o *OwnAPI) cancel(w http.ResponseWriter, r *http.Request, c ownCall) {
	j, err := o.Jobs.Cancel(c.token, r.PathValue("id"))
	jobReply(w, j, err)
}

func (o *OwnAPI) artifact(w http.ResponseWriter, r *http.Request, c ownCall) {
	if err := o.artifactsFor(c); err != nil {
		jobReply(w, nil, err)
		return
	}
	c.passOn(o.Artifacts, w, r)
}

func (o *OwnAPI) artifactsFor(c ownCall) error {
	switch {
	case !o.Artifacts.On():
		return jobErr(503, "artifacts are not set up in this Groundcrew")
	case !o.Artifacts.OnFor(c.grant.Key):
		return jobErr(403, "the owner did not permit artifacts for this agent. The owner can turn them on in the portal, page Tools (%s)", o.page("tools"))
	}
	return nil
}
