package multica

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/agentstep"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

const (
	stepTextMax    = 20000 // bytes of one text of an agent
	stepToolMax    = 300   // bytes of the line of a tool call
	taskNamesLimit = 2 * time.Second
	labelsLimit    = 5 * time.Second // the broker waits 10 seconds
)

const noIssue = faultError("Multica does not have this issue.")

// faultError is a text for a person: the page of the task shows it.
type faultError string

func (e faultError) Error() string { return string(e) }

// issueIDRe is the form of the IDs in the paths of the requests to Multica.
var issueIDRe = regexp.MustCompile(`^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// Platform is Multica for the broker: it answers its calls and gives its events to
// Multica (protocol gc-adapter.v1).
type Platform struct {
	Set     *Settings
	C       *Client
	Setup   *Setup
	Agents  *AgentList
	Runs    *RunTokenStore
	Switch  TaskToolSwitch
	Adapter *adapter.Client
	names   *Names
	answers answers
	clean   *SkillCleanUp

	mu        sync.Mutex
	lastCheck *Check
	now       func() time.Time // nil: time.Now; for tests
}

func (p *Platform) clock() time.Time {
	if p != nil && p.now != nil {
		return p.now()
	}
	return time.Now()
}

// New makes the platform with the settings. setupFile keeps what the adapter knows
// about Multica, and cleanFile keeps the state of the clean-up of the old skills.
func New(set *Settings, setupFile, cleanFile string) *Platform {
	c := NewClient(set)
	setup := &Setup{Set: set, C: c, File: setupFile}
	// The container of the daemon can be older than this adapter, and then it does not
	// report to it. An update keeps that container until its tasks end.
	list := &AgentList{C: c, Daemon: func() string { return setup.kept().DaemonID }}
	return &Platform{Set: set, C: c, names: &Names{C: c}, Setup: setup, Agents: list, clean: &SkillCleanUp{List: list, File: cleanFile}}
}

// Run keeps the state of the cards and the list of the agents until ctx ends. After its
// return, no part of it works: the clean-up writes a file.
func (p *Platform) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { p.Agents.Run(ctx) })
	wg.Go(func() { p.clean.Run(ctx) })
	p.Setup.Run(ctx)
	wg.Wait()
}

// Calls has the handlers for adapter.Client.
func (p *Platform) Calls() map[string]func(context.Context, json.RawMessage) (any, error) {
	return map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskStateMethod:   adapter.Method(p.taskState),
		adapter.TaskRepliedMethod: adapter.Method(p.replied),
		adapter.TaskLabelsMethod:  adapter.Method(p.labels),
		adapter.TaskRunsMethod:    adapter.Method(p.task),
		adapter.TaskStepsMethod:   adapter.Method(p.steps),
		adapter.RunCancelMethod:   adapter.Method(p.cancel),
		adapter.PageViewMethod:    adapter.Method(p.Page),
		adapter.PageActionMethod:  adapter.Method(p.Act),
		adapter.TaskToolMethod:    adapter.Method(p.taskTool),
	}
}

// Event starts the agent of an issue again (adapter.Client.Event).
func (p *Platform) Event(ctx context.Context, e adapter.Event) error {
	return p.C.WakeIssue(ctx, e.Key.Scope, e.Key.TaskID, e.Key.Agent, e.Text)
}

func (p *Platform) checkNote() string {
	p.mu.Lock()
	c := p.lastCheck
	p.mu.Unlock()
	if c == nil {
		return ""
	}
	own := ""
	if !c.DaemonUserSame {
		own = "The two tokens belong to different users of Multica. "
	}
	if c.Workspaces == 0 {
		return own + "The two tokens have no workspace in common."
	}
	if own == "" {
		return ""
	}
	if c.Workspaces == 1 {
		return own + "They have 1 workspace in common."
	}
	return fmt.Sprintf("%sThey have %d workspaces in common.", own, c.Workspaces)
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// Page builds the cards of Multica (tokens, runtime, first_issue and sandboxes)
// from in-memory state. It never touches the network.
func (p *Platform) Page(_ context.Context, params adapter.PageParams) (adapter.Page, error) {
	view := p.Set.View()
	tokens, runtime := p.Setup.connection()

	const filesLine = "The files of this installation (.env and secrets/) set up Multica. Values that you save here are used in place of the files, all together: give the address and the two tokens. The files do not change, and they are valid again after “Remove” on the page Settings."
	const makeTokensLine = "Make two personal access tokens in the settings of your Multica. Each one starts with mul_."

	var tokenLines []adapter.Line
	switch {
	case view.Fault != "":
		tokenLines = append(tokenLines,
			adapter.Line{Text: tokens.Detail, Kind: "error"},
			adapter.Line{Text: "Give the address and the two tokens again, or remove the settings.", Kind: "sub"})
	case tokens.State == stepFailed:
		tokenLines = append(tokenLines,
			adapter.Line{Text: tokens.Detail, Kind: "error"},
			adapter.Line{Text: makeTokensLine, Kind: "sub"})
	case tokens.State == stepTodo:
		if tokens.Detail != "" {
			tokenLines = append(tokenLines, adapter.Line{Text: tokens.Detail, Kind: "error"})
		}
		if view.Source == sourceFile {
			tokenLines = append(tokenLines, adapter.Line{Text: filesLine, Kind: "sub"})
		}
		tokenLines = append(tokenLines, adapter.Line{Text: makeTokensLine, Kind: "sub"})
	default:
		if view.Address != "" {
			tokenLines = append(tokenLines, adapter.Line{Text: view.Address})
		}
		if view.AppURL != "" {
			tokenLines = append(tokenLines, adapter.Line{Text: "Web address: " + view.AppURL, Kind: "sub"})
		}
		if view.Source == sourceFile {
			tokenLines = append(tokenLines, adapter.Line{Text: filesLine, Kind: "sub"})
		}
		if note := p.checkNote(); note != "" {
			tokenLines = append(tokenLines, adapter.Line{Text: note, Kind: "sub"})
		}
	}

	tokenTag := ""
	switch {
	case view.Fault != "":
		tokenTag = "Not usable"
	case tokens.State == stepFailed:
	case view.Source == "":
		tokenTag = "Not connected"
	case view.Source == sourceFile && tokens.State == stepDone:
		tokenTag = "From files"
	case view.Source == sourcePage && tokens.State == stepDone:
		tokenTag = "Connected"
	}

	savedOnPage := view.Source == sourcePage && view.Fault == ""
	tokenHint := func(has bool) string {
		switch {
		case view.Fault != "":
			return "Type the token again"
		case savedOnPage && has:
			return "The saved token stays, if empty"
		default:
			return "mul_…"
		}
	}

	tokenActions := []adapter.Action{{
		ID: "save", Text: "Connect", Look: "main", Form: true, EndsRuns: view.Source != "",
	}}
	if view.Source == sourcePage {
		confirm := "Do you want to remove the settings of the page? The files of this installation are then valid again, if they have Multica settings. With no Multica, Groundcrew deletes the sandbox and the home folder of an issue after 24 hours with no run."
		if view.Fault != "" {
			confirm = "Do you want to remove the saved settings?"
		}
		tokenActions = append(tokenActions, adapter.Action{
			ID: "remove", Text: "Remove", Look: "danger", EndsRuns: true, Confirm: confirm,
		})
	}

	tokensCard := adapter.Card{
		ID: "tokens", Title: "Address and tokens", Who: "person",
		State: tokens.State, Tag: tokenTag, Say: tokens.Say,
		Rev:   strconv.FormatInt(p.Set.currentGeneration(), 10),
		Lines: tokenLines,
		Fields: []adapter.Field{
			{ID: "address", Label: "Address of the Multica backend", Help: "Groundcrew runs in a container: give the name or the IP address of the computer that runs Multica, not localhost.", Value: view.Address, Placeholder: "multica.example.com:8080"},
			{ID: "daemon_token", Label: "Token for the daemon", Help: "The runtime shows in the workspaces of the user of this token.", Secret: true, Placeholder: tokenHint(view.DaemonToken)},
			{ID: "broker_token", Label: "Token for the broker", Help: "The broker reads the issues and the agents, and answers in the issues.", Secret: true, Placeholder: tokenHint(view.BrokerToken)},
			{ID: "app_url", Label: "Web address of Multica (optional)", Help: "The portal uses it for the links to your issues.", Value: view.AppURL, Placeholder: "https://multica.example.com"},
		},
		Actions: tokenActions,
	}

	var runtimeLines []adapter.Line
	if runtime.Detail != "" {
		kind := ""
		if runtime.State == stepFailed {
			kind = "error"
		}
		runtimeLines = append(runtimeLines, adapter.Line{Text: runtime.Detail, Kind: kind})
	}
	if runtime.State == stepFailed && tokens.State == stepDone {
		runtimeLines = append(runtimeLines, adapter.Line{Text: "To give a different address or token, select “Change” in the step above.", Kind: "sub"})
	}
	runtimeCard := adapter.Card{
		ID: "runtime", Title: "Runtime online", Who: "groundcrew",
		State: runtime.State, Say: runtime.Say, Lines: runtimeLines,
	}

	issue := issueStep(params.FirstTask)
	var issueLines []adapter.Line
	switch issue.State {
	case stepDone, stepRunning:
		issueLines = append(issueLines, adapter.Line{Text: issue.Detail})
	case stepFailed:
		issueLines = append(issueLines,
			adapter.Line{Text: issue.Detail, Kind: "error"},
			adapter.Line{Text: "Correct the cause. Then let the agent try the issue again.", Kind: "sub"})
		if isHTTPURL(view.AppURL) {
			issueLines = append(issueLines, adapter.Line{Text: "Open Multica", URL: view.AppURL})
		}
	default:
		issueLines = append(issueLines,
			adapter.Line{Text: "In Multica, open the settings of an agent and select the runtime of Groundcrew.", Kind: "step"},
			adapter.Line{Text: "Give an issue to this agent. This row shows the result.", Kind: "step"})
		if isHTTPURL(view.AppURL) {
			issueLines = append(issueLines, adapter.Line{Text: "Open Multica", URL: view.AppURL})
		}
	}
	issueCard := adapter.Card{
		ID: "first_issue", Title: "First issue", Who: "person",
		State: issue.State, Say: issue.Say, Lines: issueLines,
	}

	page := adapter.Page{
		Cards:  []adapter.Card{tokensCard, runtimeCard, issueCard},
		Since:  p.Set.daemonChanged(),
		Agents: p.Agents.View(),
	}
	if view.Fault == "" && tokens.State == stepDone {
		if spaces := p.Setup.Workspaces(); len(spaces) > 0 {
			on, rev := p.Switch.state()
			page.Cards = append(page.Cards, sandboxesCard(spaces, on, rev))
		}
	}
	return page, nil
}

// Act does the actions of the cards tokens and sandboxes.
func (p *Platform) Act(ctx context.Context, in adapter.ActParams) (adapter.ActResult, error) {
	actErr := func(err error) (adapter.ActResult, error) {
		var fe *fieldError
		var busy busyError
		switch {
		case errors.As(err, &fe):
			return adapter.ActResult{Error: fe.Text, Field: fe.Field}, nil
		case errors.As(err, &busy):
			return adapter.ActResult{Stale: true, Error: busy.Error()}, nil
		default:
			return adapter.ActResult{}, err
		}
	}
	switch {
	case in.Card == "sandboxes":
		return p.actSandboxes(in)
	case in.Card != "tokens":
		return adapter.ActResult{Error: "unknown card"}, nil
	case in.Rev != "" && in.Rev != strconv.FormatInt(p.Set.currentGeneration(), 10):
		return adapter.ActResult{Stale: true, Error: "The Multica settings changed. Look at them again."}, nil
	}
	switch in.Action {
	case "save":
		res, err := p.Set.Save(ctx, Input{
			Address:     in.Fields["address"],
			AppURL:      in.Fields["app_url"],
			DaemonToken: in.Fields["daemon_token"],
			BrokerToken: in.Fields["broker_token"],
			Force:       in.Force,
		}, in.Runs)
		if err != nil {
			return actErr(err)
		}
		p.mu.Lock()
		p.lastCheck = &res
		p.mu.Unlock()
		return adapter.ActResult{Text: "The Multica settings are saved."}, nil
	case "remove":
		if err := p.Set.Remove(ctx, in.Force, in.Runs); err != nil {
			return actErr(err)
		}
		p.mu.Lock()
		p.lastCheck = nil
		p.mu.Unlock()
		return adapter.ActResult{Text: "The Multica settings are removed."}, nil
	default:
		return adapter.ActResult{Error: "unknown action"}, nil
	}
}

func (p *Platform) actSandboxes(in adapter.ActParams) (adapter.ActResult, error) {
	if in.Action != "save" {
		return adapter.ActResult{Error: "unknown action"}, nil
	}
	change := map[string]bool{}
	for _, w := range p.Setup.Workspaces() {
		if v, ok := in.Fields[switchField(w.ID)]; ok {
			change[w.ID] = v == "true"
		}
	}
	switch last, err := p.Switch.save(in.Rev, change); {
	case err != nil:
		return adapter.ActResult{Error: "Groundcrew cannot save this: " + err.Error()}, nil
	case !last:
		return adapter.ActResult{Stale: true, Error: "The sandbox settings changed. Look at them again."}, nil
	}
	return adapter.ActResult{Text: "Saved. The change counts for the next run."}, nil
}

func (p *Platform) taskState(ctx context.Context, in adapter.TaskParams) (adapter.StateResult, error) {
	status, err := p.C.Status(ctx, in.Key.Scope, in.Key.TaskID)
	if err != nil {
		return adapter.StateResult{}, err
	}
	switch status {
	case "done", "cancelled":
		return adapter.StateResult{State: adapter.TaskClosed}, nil
	case "backlog", "todo", "in_progress", "in_review", "blocked":
		return adapter.StateResult{State: adapter.TaskOpen}, nil
	}
	return adapter.StateResult{}, fmt.Errorf("unknown issue status %q", status)
}

func (p *Platform) replied(ctx context.Context, in adapter.RepliedParams) (adapter.RepliedResult, error) {
	yes, err := p.C.PersonReplied(ctx, in.Key.Scope, in.Key.TaskID, in.Since)
	return adapter.RepliedResult{Replied: yes}, err
}

func (p *Platform) cancel(ctx context.Context, in adapter.CancelParams) (struct{}, error) {
	return struct{}{}, p.C.CancelTask(ctx, in.Key.Scope, in.ExternalRunID)
}

func (p *Platform) labels(ctx context.Context, in adapter.LabelsParams) (adapter.LabelsResult, error) {
	for _, k := range in.Keys {
		p.names.Label(k.Core())
	}
	p.names.settle(ctx, labelsLimit)
	out := adapter.LabelsResult{Labels: make([]adapter.Label, len(in.Keys))}
	for i, k := range in.Keys {
		out.Labels[i] = p.names.Label(k.Core())
	}
	return out, nil
}

// faultText is the text of err for the page. It has no address.
func faultText(err error) string {
	var me *statusError
	switch {
	case errors.Is(err, errNoSettings):
		return "Multica is off, so there is no transcript."
	case errors.As(err, &me) && me.Status == http.StatusNotFound:
		return "Multica does not have this issue now, so there is no transcript."
	case errors.As(err, &me):
		return "Multica refused the request for the transcript: HTTP " + strconv.Itoa(me.Status) + "."
	}
	log.Printf("multica: the transcript of an issue: %v", err)
	return "Multica does not answer, so there is no transcript now."
}

// task reads the runs of an issue.
func (p *Platform) task(ctx context.Context, q adapter.TaskParams) (adapter.Task, error) {
	k := q.Key.Core()
	if !issueIDRe.MatchString(k.Scope) || !issueIDRe.MatchString(k.TaskID) {
		return adapter.Task{}, noIssue
	}
	p.names.Label(k)
	// A type with only the fields that the page can have: Multica also gives
	// the name and the e-mail of the person.
	var in []struct {
		ID        string     `json:"id"`
		AgentID   string     `json:"agent_id"`
		Status    string     `json:"status"`
		Summary   string     `json:"trigger_summary"`
		Note      string     `json:"handoff_note"`
		Error     string     `json:"error"`
		WorkDir   string     `json:"work_dir"`
		CreatedAt time.Time  `json:"created_at"`
		StartedAt *time.Time `json:"started_at"`
		EndedAt   *time.Time `json:"completed_at"`
	}
	if err := p.C.getUpTo(ctx, maxLong, k.Scope, "/api/issues/"+url.PathEscape(k.TaskID)+"/task-runs", "runs of an issue", &in); err != nil {
		return adapter.Task{}, faultError(faultText(err))
	}
	agent := func(id string) string {
		return p.names.Label(key.Key{Platform: key.PlatformMultica, Scope: k.Scope, Agent: id, Kind: key.KindIssue, TaskID: k.TaskID}).Agent
	}
	for _, r := range in {
		agent(r.AgentID)
	}
	p.names.settle(ctx, taskNamesLimit)
	out := adapter.Task{Label: p.names.Label(k), Runs: []adapter.TaskRun{}}
	for _, r := range in {
		v := adapter.TaskRun{
			ID: r.ID, Agent: agent(r.AgentID), Status: r.Status,
			Error: safetext.Cut(safetext.Secrets(r.Error), stepTextMax), Queued: r.CreatedAt, Started: r.StartedAt, Ended: r.EndedAt,
		}
		v.From, v.Text = runCause(r.Summary, r.Note)
		v.Text = safetext.Cut(safetext.Secrets(v.Text), stepTextMax)
		out.Runs = append(out.Runs, v)
		if r.WorkDir != "" && !slices.Contains(out.WorkDirs, r.WorkDir) {
			out.WorkDirs = append(out.WorkDirs, r.WorkDir)
		}
	}
	slices.SortStableFunc(out.Runs, func(x, y adapter.TaskRun) int { return y.Queued.Compare(x.Queued) })
	return out, nil
}

// steps reads the messages of a run that come after a number. StepsResult.Last is
// the number of the last message, also of one that is not a step.
func (p *Platform) steps(ctx context.Context, q adapter.StepsParams) (adapter.StepsResult, error) {
	k, run, after := q.Key, q.Run, q.After
	if !issueIDRe.MatchString(k.Scope) || !issueIDRe.MatchString(k.TaskID) || !issueIDRe.MatchString(run) {
		return adapter.StepsResult{}, noIssue
	}
	var in []struct {
		Seq     int            `json:"seq"`
		IssueID string         `json:"issue_id"`
		Type    string         `json:"type"`
		Tool    string         `json:"tool"`
		Content string         `json:"content"`
		Input   map[string]any `json:"input"`
		At      time.Time      `json:"created_at"`
	}
	path := "/api/tasks/" + url.PathEscape(run) + "/messages?since=" + strconv.Itoa(after)
	if err := p.C.getUpTo(ctx, maxLong, k.Scope, path, "messages of a run", &in); err != nil {
		return adapter.StepsResult{}, faultError(faultText(err))
	}
	out := adapter.StepsResult{Steps: []adapter.Step{}, Last: after}
	for _, m := range in {
		if m.IssueID != k.TaskID || m.Seq <= after {
			continue
		}
		out.Last = max(out.Last, m.Seq)
		s := adapter.Step{N: m.Seq, At: m.At, Tool: m.Tool}
		switch m.Type {
		case "text", "error":
			s.Kind, s.Text = map[string]string{"text": "say", "error": "error"}[m.Type], safetext.Cut(safetext.Secrets(strings.TrimSpace(m.Content)), stepTextMax)
			if s.Text == "" {
				continue
			}
		case "tool_use":
			s.Kind, s.Text = "tool", agentstep.ToolLine(m.Input, stepToolMax)
		default: // the thoughts, and the results of the tools
			continue
		}
		out.Steps = append(out.Steps, s)
	}
	return out, nil
}

// mentionRe is a mention in a comment of Multica: [@Mia](mention://agent/...).
var mentionRe = regexp.MustCompile(`\[(@[^\]\n]*)\]\(mention://[^)\s]*\)`)

// runCause gives the cause of a run and the words of it. summary is the start of
// the comment. note is the instruction of a wake-up.
func runCause(summary, note string) (from, text string) {
	if note == "" {
		if summary == "" {
			return "issue", ""
		}
		return "comment", mentionRe.ReplaceAllString(summary, "$1")
	}
	_, body, ok := strings.Cut(note, "Instruction:\n")
	if !ok {
		return "wakeup", note
	}
	if i := strings.LastIndex(body, "\nTrigger facts ("); i >= 0 {
		body = body[:i]
	}
	body = strings.TrimSpace(body)
	first, _, _ := strings.Cut(body, "\n")
	switch {
	case strings.HasPrefix(body, adapter.ArtifactIntro):
		return "artifact", adapter.ArtifactWords(body)
	case strings.HasPrefix(body, adapter.MacosWakeIntro), strings.HasPrefix(body, adapter.JobsWakeIntro):
		return "macos", first // the jobs are on the page
	case strings.HasPrefix(body, adapter.LimitWakeIntro):
		return "limit", first
	case strings.HasPrefix(body, adapter.LockWakeIntro):
		return "unlock", first
	}
	return "wakeup", body
}
