package broker

import (
	"net/http"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// UsageAPI gives the usage of the provider accounts to a run in a sandbox, so
// a squad leader can select a member by the usage limits. It is read-only. It
// gives the values that the broker page shows, with no token, no account name
// and no plan. It starts no checks of its own: View keeps the usual times.
type UsageAPI struct {
	Jobs  *JobService // knows the run of a token
	Usage *UsageService
}

// UsageProvider is the usage of one provider account in the answer of GET /v1/usage.
type UsageProvider struct {
	Name    string        `json:"name"`  // "claude", "codex", "antigravity", "grok"
	Known   bool          `json:"known"` // false: the broker has no value yet
	Limited bool          `json:"limited"`
	Windows []UsageWindow `json:"windows"`
	Checked *time.Time    `json:"checked,omitempty"`
	Error   string        `json:"error,omitempty"`
}

// UsageReply is the answer of GET /v1/usage.
type UsageReply struct {
	Providers []UsageProvider `json:"providers"`
}

// usageAPIProviders is the sequence of the answer: the name for the agents,
// then the program name of the broker.
var usageAPIProviders = [][2]string{
	{"claude", wire.ProgramClaude},
	{"codex", wire.ProgramCodex},
	{"antigravity", wire.ProgramAgy},
	{"grok", wire.ProgramGrok},
}

// On tells if the API has its data source.
func (a *UsageAPI) On() bool { return a != nil && a.Jobs != nil && a.Usage != nil }

func (a *UsageAPI) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/usage", func(w http.ResponseWriter, r *http.Request) {
		if _, err := a.Jobs.GrantOf(bearer(r)); err != nil {
			jobReply(w, nil, err)
			return
		}
		jobReply(w, a.reply(), nil)
	})
}

func (a *UsageAPI) reply() UsageReply {
	out := UsageReply{Providers: make([]UsageProvider, 0, len(usageAPIProviders))}
	for _, p := range usageAPIProviders {
		row := UsageProvider{Name: p[0], Windows: []UsageWindow{}}
		if v := cloneUsageView(a.Usage.View(p[1])); v != nil {
			checked := v.Checked
			row.Known, row.Limited, row.Checked, row.Error = true, v.Limited, &checked, v.Error
			if v.Windows != nil {
				row.Windows = v.Windows
			}
		}
		out.Providers = append(out.Providers, row)
	}
	return out
}
