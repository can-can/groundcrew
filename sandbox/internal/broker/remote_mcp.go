package broker

import (
	"context"
	"crypto/subtle"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// What a remote agent sees: one path with MCP, and nothing else. A caller with no good key
// gets the same empty answers from each address, so it does not learn what this is.

// remoteListTime is the longest time of a tool that only tells something.
const remoteListTime = 10 * time.Second

type remoteAgentKey struct{}

// handler answers the requests from the internet.
func (e *RemoteEntry) handler() http.Handler {
	if e.schemas == nil {
		e.schemas = mcp.NewSchemaCache()
	}
	// With no session, an update of the broker does not end the connection of an agent.
	tools := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		a, _ := r.Context().Value(remoteAgentKey{}).(OwnAgent)
		return e.server(a)
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: remoteBody,
		// The name in the request is checked below.
		DisableLocalhostProtection: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		host := e.st.Host
		e.mu.Unlock()
		if r.URL.Path != remotePath || host == "" || hostName(r.Host) != host {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		token := ""
		if h := r.Header.Get("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
			token = strings.TrimSpace(h[7:])
		}
		if answer := e.answerCheck(token); answer != "" {
			_, _ = w.Write([]byte(answer))
			return
		}
		if !strings.HasPrefix(token, RemoteTokenHead) {
			token = ""
		}
		a, ok := e.Agents.Use(token)
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tools.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), remoteAgentKey{}, a)))
	})
}

// answerCheck gives the answer for the key of the broker itself (see ask), one time.
func (e *RemoteEntry) answerCheck(token string) string {
	if !strings.HasPrefix(token, remoteCheckHead) {
		return ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.check.key == "" || subtle.ConstantTimeCompare([]byte(token), []byte(e.check.key)) != 1 {
		return ""
	}
	answer := e.check.answer
	e.check = remoteCheck{}
	return answer
}

// RemoteUse is the answer of the tool what_can_i_use.
type RemoteUse struct {
	Agent     string       `json:"agent" jsonschema:"the name that the owner gave you"`
	Services  []OwnService `json:"services" jsonschema:"the connected services that you can use, each with its level"`
	Artifacts bool         `json:"artifacts" jsonschema:"true: you can make pages for the owner"`
	Note      string       `json:"note,omitempty" jsonschema:"what the owner must do first"`
}

const remoteNothing = "The owner has not turned on anything for you. The owner can do it in the portal of Groundcrew, on the page Tools. Tell the owner this. Do not try again until the owner did it."

// server makes the MCP server of one request, with the tools of its agent.
func (e *RemoteEntry) server(a OwnAgent) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "groundcrew", Title: "Groundcrew", Version: e.Version}, &mcp.ServerOptions{
		Instructions: "Groundcrew gives you the services that its owner turned on for you. Call what_can_i_use first.",
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		SchemaCache:  e.schemas,
	})
	no := false
	mcp.AddTool(s, &mcp.Tool{
		Name:        "what_can_i_use",
		Title:       "What can I use",
		Description: "Lists what the owner of this Groundcrew turned on for you: the connected services, the level of each one, and if you can make pages. It changes nothing. Call it before you tell the owner what you can do here.",
		Annotations: &mcp.ToolAnnotations{Title: "What can I use", ReadOnlyHint: true, IdempotentHint: true, DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, RemoteUse, error) {
		out := e.use(ctx, a)
		log.Printf("remote entry: %s called what_can_i_use", a.ID)
		return nil, out, nil
	})
	return s
}

// use tells what the agent can use now.
func (e *RemoteEntry) use(ctx context.Context, a OwnAgent) RemoteUse {
	ctx, cancel := context.WithTimeout(ctx, remoteListTime)
	defer cancel()
	out := RemoteUse{Agent: a.Name, Services: []OwnService{}, Artifacts: a.Artifacts}
	listed := e.Connectors.servicesOf(a.ref())
	if len(listed) > 0 {
		services, err := e.Connectors.connected(ctx, a.key(""))
		for _, s := range services {
			// "read" is the level of each remote agent, and also the lowest one of a service.
			s.Level = ConnectorRead
			out.Services = append(out.Services, s)
		}
		if err != nil {
			out.Note = "The list of the services is not complete: the connector does not answer now. Try again in a minute."
		}
	}
	if len(listed) == 0 && !a.Artifacts {
		out.Note = remoteNothing
	}
	return out
}
