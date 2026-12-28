package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// calls are the answers to the questions of the broker.
func (a *app) calls() map[string]func(context.Context, json.RawMessage) (any, error) {
	return map[string]func(context.Context, json.RawMessage) (any, error){
		adapter.TaskStateMethod:   adapter.Method(a.taskState),
		adapter.TaskRepliedMethod: adapter.Method(a.taskReplied),
		adapter.TaskLabelsMethod:  adapter.Method(a.taskLabels),
		adapter.TaskRunsMethod:    adapter.Method(a.taskRuns),
		adapter.TaskStepsMethod:   adapter.Method(a.taskSteps),
		adapter.PageViewMethod:    adapter.Method(a.page),
		adapter.PageActionMethod:  adapter.Method(a.act),
	}
}

var errNotConnected = errors.New("no connection to GitHub")

// issueOf finds the repository and the number of a key. A repository that the person took
// away is not there (ok is false).
func (a *app) issueOf(k adapter.Key) (r repo, n int, ok bool, err error) {
	if a.st.github(a.api).token == "" {
		return r, 0, false, errNotConnected
	}
	scope, err1 := strconv.ParseInt(k.Scope, 10, 64)
	n, err2 := strconv.Atoi(k.TaskID)
	if err := errors.Join(err1, err2); err != nil {
		return r, 0, false, err
	}
	r, ok = a.st.repo(scope)
	return r, n, ok, nil
}

func (a *app) taskState(ctx context.Context, p adapter.TaskParams) (adapter.StateResult, error) {
	closed := adapter.StateResult{State: adapter.TaskClosed}
	r, n, ok, err := a.issueOf(p.Key)
	if err != nil || !ok {
		return closed, err
	}
	i, err := a.st.github(a.api).issue(ctx, r.Name, n)
	switch {
	case statusOf(err) == 410: // somebody deleted the issue
		return closed, nil
	case err != nil:
		return adapter.StateResult{}, err
	case i.Number != n || !i.worksOn(p.Key.Agent):
		return closed, nil
	}
	return adapter.StateResult{State: adapter.TaskOpen}, nil
}

func (a *app) taskReplied(ctx context.Context, p adapter.RepliedParams) (adapter.RepliedResult, error) {
	r, n, ok, err := a.issueOf(p.Key)
	if err != nil || !ok {
		return adapter.RepliedResult{}, err
	}
	list, err := a.st.github(a.api).comments(ctx, r.Name, n, p.Since)
	return adapter.RepliedResult{Replied: slices.ContainsFunc(list, func(c comment) bool {
		return c.forAgent() && c.Created.After(p.Since)
	})}, err
}

func (a *app) label(k adapter.Key) adapter.Label {
	l := adapter.Label{Name: "#" + k.TaskID, Agent: k.Agent}
	if id, err := strconv.ParseInt(k.Scope, 10, 64); err == nil {
		r, _ := a.st.repo(id)
		l.Scope = r.Name
	}
	a.st.read(func(st *state) {
		if t := st.Tasks[idOf(k)]; t != nil {
			l.Title, l.URL, l.Status = t.Title, t.URL, "closed"
			if t.Open {
				l.Status = "open"
			}
		}
	})
	return l
}

func (a *app) taskLabels(_ context.Context, p adapter.LabelsParams) (res adapter.LabelsResult, err error) {
	for _, k := range p.Keys {
		res.Labels = append(res.Labels, a.label(k))
	}
	return res, nil
}

func (a *app) taskRuns(_ context.Context, p adapter.TaskParams) (adapter.Task, error) {
	res := adapter.Task{Label: a.label(p.Key), Runs: []adapter.TaskRun{}}
	a.st.read(func(st *state) {
		t := st.Tasks[idOf(p.Key)]
		if t == nil {
			return
		}
		for _, r := range slices.Backward(t.Runs) {
			run := adapter.TaskRun{ID: strconv.Itoa(r.N), Agent: agents[t.Agent], Status: r.Status, From: r.From, Text: r.Text, Error: r.Error, Queued: r.Queued, Started: &r.Started}
			if !r.Ended.IsZero() {
				run.Ended = &r.Ended
			}
			res.Runs = append(res.Runs, run)
		}
	})
	return res, nil
}

// taskSteps gives the output of a run that ended: the answer, and after an error the
// other output.
func (a *app) taskSteps(_ context.Context, p adapter.StepsParams) (adapter.StepsResult, error) {
	res := adapter.StepsResult{Steps: []adapter.Step{}, Last: p.After}
	var r run
	a.st.read(func(st *state) {
		if t := st.Tasks[idOf(p.Key)]; t != nil {
			for _, x := range t.Runs {
				if strconv.Itoa(x.N) == p.Run {
					r = x
				}
			}
		}
	})
	if r.Ended.IsZero() || p.After > 0 {
		return res, nil
	}
	add := func(kind, file string) {
		if text := strings.TrimSpace(a.st.tail(idOf(p.Key), r.N, file, 100_000)); text != "" {
			res.Last++
			res.Steps = append(res.Steps, adapter.Step{N: res.Last, At: r.Ended, Kind: kind, Text: strings.ToValidUTF8(text, "")})
		}
	}
	if r.Status == failed {
		add("error", "err")
	}
	add("say", "out")
	return res, nil
}

// The cards.

const tokenPage = "https://github.com/settings/personal-access-tokens/new"

func (a *app) page(context.Context, adapter.PageParams) (adapter.Page, error) {
	var p adapter.Page
	for _, name := range agentNames() {
		p.Agents = append(p.Agents, adapter.PageAgent{ID: name, Name: agents[name]})
	}
	connect := adapter.Card{ID: "connect", Title: "Connect GitHub Issues", Who: "person", State: "todo"}
	first := adapter.Card{ID: "first_issue", Title: "Give an issue to an agent", Who: "person", State: "todo"}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.st.read(func(st *state) {
		connect.Rev = strconv.Itoa(st.Rev)
		var names []string
		for _, r := range st.Repos {
			names = append(names, r.Name)
			open := 0
			for _, t := range st.Tasks {
				if t.Repo == r.ID && t.Open {
					open++
				}
			}
			line := adapter.Line{Text: fmt.Sprintf("%s: open issues with an agent: %d", r.Name, open)}
			if f := a.faults[r.ID]; f != "" {
				line = adapter.Line{Text: r.Name + ": " + f, Kind: "error"}
				connect.State = "failed"
			}
			connect.Lines = append(connect.Lines, line)
		}
		secret := adapter.Field{ID: "token", Label: "GitHub token", Secret: true}
		save := adapter.Action{ID: "save", Text: "Connect", Look: "main", Form: true}
		if st.Token == "" {
			connect.Say = "Open the portal of Groundcrew and connect GitHub Issues there."
			connect.Lines = []adapter.Line{
				{Text: "On GitHub, make a fine-grained token for the repositories, with the permission Issues: Read and write.", Kind: "step"},
				{Text: "Copy the token into this form.", Kind: "step"},
				{Text: "Make the token on GitHub", URL: tokenPage},
			}
		} else {
			if connect.State != "failed" {
				connect.State = "done"
			}
			secret.Help, save.Text = "Empty: the token does not change.", "Save"
			connect.Actions = []adapter.Action{{ID: "disconnect", Text: "Disconnect", Look: "danger", EndsRuns: true,
				Confirm: "Groundcrew forgets the token and the repositories. The issues stay as they are."}}
		}
		connect.Fields = []adapter.Field{secret, {ID: "repos", Label: "Repositories", Help: "One or more, with a comma between them. Each gets the labels " + labelList() + ".", Placeholder: "owner/name, owner/name", Value: strings.Join(names, ", ")}}
		connect.Actions = append([]adapter.Action{save}, connect.Actions...)
		for _, t := range st.Tasks {
			for _, r := range t.Runs {
				switch {
				case r.Status == completed:
					first.State = "done"
				case r.Status == running && first.State != "done":
					first.State = "running"
				}
			}
		}
	})
	if first.State != "done" {
		first.Say = "Put the label " + labelOf(agentNames()[0]) + " on an issue in GitHub. The agent starts in one minute, and its answer becomes a comment."
		first.Lines = []adapter.Line{{Text: "Put the label " + strings.Join(labels(), " or ") + " on an issue.", Kind: "step"},
			{Text: "The agent starts in one minute. Its answer becomes a comment on the issue.", Kind: "step"},
			{Text: "To continue, write a comment. To stop, close the issue or remove the label.", Kind: "step"}}
	} else {
		first.Lines = []adapter.Line{{Text: "The first issue passed."}}
	}
	p.Cards = []adapter.Card{connect, first}
	return p, nil
}

func labels() (l []string) {
	for _, name := range agentNames() {
		l = append(l, labelOf(name))
	}
	return l
}

func labelList() string { return strings.Join(labels(), " and ") }

func (a *app) act(ctx context.Context, p adapter.ActParams) (adapter.ActResult, error) {
	rev := 0
	a.st.read(func(st *state) { rev = st.Rev })
	switch {
	case p.Card != "connect":
		return adapter.ActResult{Error: "This card has no actions."}, nil
	case p.Rev != strconv.Itoa(rev):
		return adapter.ActResult{Stale: true}, nil
	case p.Action == "save":
		return a.save(ctx, p.Fields["token"], p.Fields["repos"])
	case p.Action == "disconnect":
		return a.disconnect(ctx, p.Runs, p.Force)
	}
	return adapter.ActResult{Error: "This card has no such action."}, nil
}

// reposMax: a card has at most 30 lines and 4096 bytes in a field. Each repository has a
// line and up to 142 bytes in the field.
const reposMax = 25

// save checks the token with each repository before it keeps something.
func (a *app) save(ctx context.Context, token, repos string) (adapter.ActResult, error) {
	refuse := func(field, form string, args ...any) (adapter.ActResult, error) {
		return adapter.ActResult{Field: field, Error: fmt.Sprintf(form, args...)}, nil
	}
	g := a.st.github(a.api)
	if token = strings.TrimSpace(token); token != "" {
		g.token = token
	}
	if g.token == "" {
		return refuse("token", "Copy the token into this field.")
	}
	names := strings.FieldsFunc(repos, func(r rune) bool { return strings.ContainsRune(", \t\n", r) })
	if len(names) == 0 {
		return refuse("repos", "Write one repository or more: owner/name.")
	}
	if len(names) > reposMax {
		return refuse("repos", "%d repositories at most.", reposMax)
	}
	var list []repo
	for _, name := range names {
		name = strings.TrimSuffix(strings.TrimPrefix(name, "https://github.com/"), "/")
		if wire.RepoOK(&wire.Repo{Name: name}) != nil {
			return refuse("repos", "%s must have the form owner/name.", name)
		}
		r, err := g.repo(ctx, name)
		switch status := statusOf(err); {
		case status == 401:
			return refuse("token", "GitHub does not accept this token.")
		case status == 403, status == 404:
			return refuse("repos", "The token cannot read %s, or there is no such repository.", name)
		case err != nil:
			return refuse("", "GitHub gave no answer: %v", err)
		case !r.HasIssues || r.Archived:
			return refuse("repos", "%s has no issues, or it is archived.", name)
		}
		for _, agent := range agentNames() { // this also checks the right to write
			if err := g.addLabel(ctx, r.Name, agent); err != nil {
				return refuse("token", "The token cannot write issues of %s. It needs the permission Issues: Read and write.", r.Name)
			}
		}
		if !slices.ContainsFunc(list, func(x repo) bool { return x.ID == r.ID }) {
			list = append(list, repo{ID: r.ID, Name: r.Name})
		}
	}
	if err := a.setOff(ctx, false); err != nil {
		return adapter.ActResult{}, err
	}
	gone, err := a.settings(g.token, list)
	if err != nil {
		return adapter.ActResult{}, err
	}
	for _, id := range gone {
		if err := a.close(id); err != nil {
			return adapter.ActResult{}, err
		}
	}
	select {
	case a.pollNow <- struct{}{}:
	default:
	}
	return adapter.ActResult{Text: "GitHub Issues is connected. Put the label " + strings.Join(labels(), " or ") + " on an issue."}, nil
}

// settings saves the token and the repositories. It gives the open tasks of the
// repositories that are not there any more.
func (a *app) settings(token string, list []repo) (gone []string, err error) {
	err = a.st.change(func(st *state) {
		for i := range list {
			for _, old := range st.Repos {
				if old.ID == list[i].ID {
					list[i].Since = old.Since
				}
			}
		}
		st.Token, st.Repos = token, list
		st.Rev++
		for id, t := range st.Tasks {
			if t.Open && !slices.ContainsFunc(list, func(r repo) bool { return r.ID == t.Repo }) {
				gone = append(gone, id)
			}
		}
	})
	return gone, err
}

func (a *app) disconnect(ctx context.Context, runs int, force bool) (adapter.ActResult, error) {
	if runs > 0 && !force {
		return adapter.ActResult{Stale: true, Error: "A run started. Look at the card again."}, nil
	}
	gone, err := a.settings("", nil)
	if err != nil {
		return adapter.ActResult{}, err
	}
	for _, id := range gone {
		if err := a.close(id); err != nil {
			return adapter.ActResult{}, err
		}
	}
	return adapter.ActResult{Text: "GitHub Issues is not connected any more."}, a.setOff(ctx, true)
}
