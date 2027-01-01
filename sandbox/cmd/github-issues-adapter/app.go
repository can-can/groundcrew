package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/adapter"
	"github.com/can-can/groundcrew/sandbox/internal/runclient"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

const (
	platform = "github-issues"
	// overlap is the time before the newest change that a poll reads again: the
	// list of GitHub can get an issue some seconds late.
	overlap = 2 * time.Minute
	// limitPause comes after the end of a usage limit. The broker sends an event at the
	// end, so this is only for an event that did not come.
	limitPause = 5 * time.Minute
	limitGuess = 15 * time.Minute // when nobody knows the end
	closedKept = 30 * 24 * time.Hour
)

// agents are the programs that can work on an issue. The label agent:<name> selects one.
var agents = map[string]string{wire.ProgramClaude: "Claude Code", wire.ProgramCodex: "Codex"}

func agentNames() []string {
	return []string{wire.ProgramClaude, wire.ProgramCodex}
}

func labelOf(agent string) string { return "agent:" + agent }

type app struct {
	st  *store
	api string // of GitHub

	// The broker.
	start  func(runArgs) (runclient.Result, error)
	stop   func(id string) error
	setOff func(ctx context.Context, off bool) error

	slots   chan struct{} // the runs at the same time
	pollNow chan struct{}
	workers sync.WaitGroup
	on      bool // the broker knows that there is a connection; only for pollAll

	mu      sync.Mutex
	working map[string]bool // by task.id: it has a worker
	etags   map[int64]string
	faults  map[int64]string // of the last poll of a repository
}

func newApp(st *store, api string) *app {
	return &app{st: st, api: api, slots: make(chan struct{}, 4), pollNow: make(chan struct{}, 1),
		working: map[string]bool{}, etags: map[int64]string{}, faults: map[int64]string{}}
}

// poll reads the changes of the repositories until ctx ends.
func (a *app) poll(ctx context.Context, every time.Duration) {
	for {
		pause := time.NewTimer(max(every, time.Until(a.pollAll(ctx))))
		select {
		case <-ctx.Done():
			return
		case <-a.pollNow:
		case <-pause.C:
		}
	}
}

// pollAll gives the end of a rate limit, or zero.
func (a *app) pollAll(ctx context.Context) (until time.Time) {
	var repos []repo
	var ids []string
	a.st.read(func(st *state) {
		if st.Token != "" { // it can be lost with the key of the secret store
			repos = slices.Clone(st.Repos)
		}
		for id := range st.Tasks {
			ids = append(ids, id)
		}
	})
	for _, id := range ids {
		a.kick(ctx, id)
	}
	for _, r := range repos {
		err := a.pollRepo(ctx, r)
		text := ""
		if err != nil {
			text = err.Error()
		}
		a.mu.Lock()
		if text != a.faults[r.ID] && text != "" {
			log.Printf("%s: %s", r.Name, text)
		}
		a.faults[r.ID] = text
		a.mu.Unlock()
		if e := (*apiError)(nil); errors.As(err, &e) && !e.Until.IsZero() {
			until = e.Until
			break
		}
	}
	a.forgetOld()
	if len(repos) > 0 && !a.on { // it can be off from "onboard.sh platform remove"
		a.on = a.setOff(ctx, false) == nil
	}
	return until
}

func (a *app) pollRepo(ctx context.Context, r repo) error {
	g := a.st.github(a.api)
	var issues []issue
	newest, tag := r.Since, ""
	if r.Since.IsZero() {
		newest = time.Now().Add(-time.Hour)
		for _, agent := range agentNames() {
			list, err := g.openIssues(ctx, r.Name, agent)
			if err != nil {
				return err
			}
			issues = append(issues, list...)
		}
	} else {
		a.mu.Lock()
		tag = a.etags[r.ID]
		a.mu.Unlock()
		var err error
		if issues, tag, err = g.changedIssues(ctx, r.Name, r.Since.Add(-overlap), tag); err != nil {
			if statusOf(err) == 404 {
				_, _ = a.refreshRepo(ctx, g, r)
			}
			return err
		}
	}
	for _, i := range issues {
		if i.PullRequest != nil {
			continue
		}
		if err := a.sync(ctx, g, r, i); err != nil {
			return err
		}
	}
	for _, i := range issues {
		if i.Updated.After(newest) {
			newest = i.Updated
		}
	}
	// After an error, the next poll reads the same changes again.
	a.mu.Lock()
	a.etags[r.ID] = tag
	a.mu.Unlock()
	if newest.Equal(r.Since) {
		return nil
	}
	return a.st.change(func(st *state) {
		for i := range st.Repos {
			if st.Repos[i].ID == r.ID {
				st.Repos[i].Since = newest
			}
		}
	})
}

// sync gives the tasks of an issue what is new in it.
func (a *app) sync(ctx context.Context, g github, r repo, i issue) error {
	var fresh, works []string // the agents with a new task, and with something to read
	since, whole := i.Updated, false
	var closed []string
	a.st.read(func(st *state) {
		for _, agent := range agentNames() {
			t, has := st.Tasks[taskID(r.ID, i.Number, agent)], i.worksOn(agent)
			switch {
			case !has && t != nil && t.Open:
				closed = append(closed, t.id())
			case has && (t == nil || !t.Open):
				fresh = append(fresh, agent)
			case has && (!t.Updated.Equal(i.Updated) || t.Comments != i.Comments):
				works = append(works, agent)
				if t.Updated.Before(since) {
					since = t.Updated
				}
			}
		}
	})
	for _, id := range closed {
		if err := a.close(id); err != nil {
			return err
		}
	}
	for _, agent := range fresh {
		good, err := g.given(ctx, r.Name, i, agent)
		if err != nil {
			return err
		}
		if good {
			works, whole = append(works, agent), true
		} else {
			log.Printf("%s: no work: the author cannot write to the repository, and no other person gave it to the agent", taskID(r.ID, i.Number, agent))
		}
	}
	if len(works) == 0 {
		return nil
	}
	since = since.Add(-overlap)
	if whole {
		since = time.Time{}
	}
	comments, err := g.comments(ctx, r.Name, i.Number, since)
	if err != nil {
		return err
	}
	for _, agent := range works {
		id := taskID(r.ID, i.Number, agent)
		if err := a.st.change(func(st *state) {
			t := st.Tasks[id]
			if t == nil {
				t = &task{Repo: r.ID, Number: i.Number, Agent: agent}
				st.Tasks[id] = t
			}
			if t.Open {
				for _, c := range comments {
					if c.ID > t.Comment && c.forAgent() {
						t.add(message{From: "comment", Text: c.User.Login + " wrote:\n\n" + c.Body, Comment: c.ID})
					}
				}
			} else {
				t.Pending, t.Hold = nil, time.Time{}
				t.add(message{From: "issue", Text: issueText(i, comments)})
			}
			for _, c := range comments {
				t.Comment = max(t.Comment, c.ID)
			}
			t.Open, t.Title, t.URL, t.Updated, t.Comments = true, i.Title, i.URL, i.Updated, i.Comments
		}); err != nil {
			return err
		}
		a.kick(ctx, id)
	}
	return nil
}

// close ends the work on an issue: it is closed, or it has no label of the agent.
func (a *app) close(id string) error {
	runID := ""
	err := a.st.changeTask(id, func(t *task) {
		t.Open, t.Pending, t.Outbox = false, nil, nil
		if r := t.active(); r != nil {
			r.Stopping = true
			runID = r.ID
		}
	})
	if runID != "" {
		a.stopRun(id, runID)
	}
	return err
}

// stopRun stops a run of a task and does not wait for the end of it.
func (a *app) stopRun(id, runID string) {
	a.workers.Go(func() {
		if err := a.stop(runID); err != nil {
			log.Printf("%s: the run did not stop: %v", id, err)
		}
	})
}

// forgetOld deletes the tasks that are closed for a long time.
func (a *app) forgetOld() {
	var old []task
	a.st.read(func(st *state) {
		for _, t := range st.Tasks {
			if !t.Open && t.active() == nil && time.Since(t.Updated) > closedKept {
				old = append(old, *t)
			}
		}
	})
	for _, t := range old {
		for _, r := range t.Runs {
			a.st.deleteOutput(t.id(), r.N)
		}
		if err := a.st.change(func(st *state) { delete(st.Tasks, t.id()) }); err != nil {
			log.Print(err)
		}
	}
}

// event is a wake-up of the broker. The broker gets the ack after the state is on the disk.
func (a *app) event(ctx context.Context, e adapter.Event) error {
	id := idOf(e.Key)
	if err := a.st.changeTask(id, func(t *task) {
		if !t.Open {
			return
		}
		from := map[string]string{adapter.JobsCompleted: "macos", adapter.LimitReset: "limit", adapter.ArtifactCommented: "artifact", adapter.BrokerUnlocked: "unlock"}[e.Type]
		if e.Type == adapter.LimitReset || e.Type == adapter.BrokerUnlocked {
			t.Hold = time.Time{}
			if len(t.Pending) > 0 {
				return // the text of the run that waited
			}
		}
		t.add(message{From: from, Text: e.Text})
	}); err != nil {
		return err
	}
	a.kick(ctx, id)
	return nil
}

// kick starts a worker for a task when it has none. The worker ends when there is
// nothing to do now.
func (a *app) kick(ctx context.Context, id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.working[id] || a.next(id) == nil {
		return
	}
	a.working[id] = true
	a.workers.Go(func() {
		for {
			a.mu.Lock()
			do := a.next(id)
			if do == nil || ctx.Err() != nil {
				delete(a.working, id)
				a.mu.Unlock()
				return
			}
			a.mu.Unlock()
			if !do(ctx, id) { // the next poll tries it again
				a.mu.Lock()
				delete(a.working, id)
				a.mu.Unlock()
				return
			}
		}
	})
}

// next gives the next thing to do for a task, or nil. It is false when it must wait
// for the next poll.
func (a *app) next(id string) (do func(context.Context, string) bool) {
	a.st.read(func(st *state) {
		t := st.Tasks[id]
		switch {
		case t == nil:
		case t.active() != nil:
			do = a.follow
		case len(t.Outbox) > 0:
			do = a.write
		case t.Open && len(t.Pending) > 0 && !t.Stuck && time.Now().After(t.Hold):
			do = a.begin
		}
	})
	return do
}

// write sends the first comment that waits.
func (a *app) write(ctx context.Context, id string) bool {
	var t task
	var body string
	has := false
	a.st.read(func(st *state) {
		if cur := st.Tasks[id]; cur != nil && len(cur.Outbox) > 0 {
			t, body, has = *cur, cur.Outbox[0], true
		}
	})
	if !has {
		return true
	}
	r, ok := a.st.repo(t.Repo)
	if ok {
		g := a.st.github(a.api)
		err := g.addComment(ctx, r.Name, t.Number, body)
		switch statusOf(err) {
		case 0:
			if err != nil {
				log.Printf("%s: %v", id, err)
				return false
			}
		case 301, 302, 303:
			if changed, rerr := a.refreshRepo(ctx, g, r); rerr != nil || changed {
				return false
			}
			log.Printf("%s: a comment is lost: %v", id, err)
		case 404, 410, 422: // the issue is gone, or nobody can write on it
			log.Printf("%s: a comment is lost: %v", id, err)
		default:
			log.Printf("%s: %v", id, err)
			return false
		}
	}
	return a.saved(a.st.changeTask(id, func(t *task) {
		// close can clear Outbox while the comment request is in flight.
		if len(t.Outbox) > 0 && t.Outbox[0] == body {
			t.Outbox = t.Outbox[1:]
		}
	}))
}

func (a *app) saved(err error) bool {
	if err != nil {
		log.Print("the state is not on the disk: ", err)
	}
	return err == nil
}

// refreshRepo reads the repository by its immutable ID and updates its stored name when it was renamed.
func (a *app) refreshRepo(ctx context.Context, g github, r repo) (bool, error) {
	got, err := g.repoByID(ctx, r.ID)
	if err != nil || got.ID != r.ID || got.Name == r.Name || wire.RepoOK(&wire.Repo{Name: got.Name}) != nil {
		return false, err
	}
	if err := a.st.change(func(st *state) {
		for i := range st.Repos {
			if st.Repos[i].ID == r.ID {
				st.Repos[i].Name = got.Name
			}
		}
	}); err != nil {
		return false, err
	}
	a.mu.Lock()
	delete(a.etags, r.ID)
	a.mu.Unlock()
	return true, nil
}

// begin starts a run with all that is new for the agent.
func (a *app) begin(ctx context.Context, id string) bool {
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	case <-ctx.Done():
		return false
	}
	var t task
	a.st.read(func(st *state) { t = *st.Tasks[id]; t.Pending = slices.Clone(t.Pending) })
	r, ok := a.st.repo(t.Repo)
	if !ok || !t.Open || len(t.Pending) == 0 {
		return ok
	}
	// An agent that writes comments with no marker would start itself again and again.
	if len(t.Runs) == runsKept && time.Since(t.Runs[0].Started) < 24*time.Hour {
		end := t.Runs[0].Started.Add(24 * time.Hour)
		return a.saved(a.st.changeTask(id, func(t *task) {
			t.hold(end, fmt.Sprintf("%s had %d runs on this issue in 24 hours.", agents[t.Agent], runsKept))
		}))
	}
	n := 1
	if len(t.Runs) > 0 {
		n = t.Runs[len(t.Runs)-1].N + 1
	}
	text := joined(t.Pending)
	body, err := json.Marshal(wire.RunRequest{Key: t.key().Core(), Program: t.Agent, AgentName: t.Agent, ExternalRunID: fmt.Sprint(n),
		Prompt: promptOf(r, t, text), Repo: &wire.Repo{Name: r.Name}})
	if err != nil {
		log.Print(err)
		return false
	}
	return a.run(ctx, id, n, runArgs{body: body, started: func(brokerID string) {
		stopID := ""
		a.saved(a.st.changeTask(id, func(now *task) {
			if !now.Open {
				stopID = brokerID
			}
			if r := now.active(); r != nil { // the broker started again before the program ran
				r.ID = brokerID
				if !now.Open {
					r.Stopping = true
				}
				return
			}
			// close can clear Pending while the start request is in flight.
			if len(now.Pending) >= len(t.Pending) && slices.Equal(now.Pending[:len(t.Pending)], t.Pending) {
				now.Pending = now.Pending[len(t.Pending):]
			}
			now.Runs = append(now.Runs, run{N: n, ID: brokerID, Status: running, Stopping: !now.Open, From: t.Pending[0].From, Text: cut(text, 4000), Queued: t.Pending[0].At, Started: time.Now().UTC()})
			if len(now.Runs) > runsKept {
				a.st.deleteOutput(id, now.Runs[0].N)
				now.Runs = now.Runs[1:]
			}
		}))
		if stopID != "" {
			a.stopRun(id, stopID)
			return
		}
		a.workers.Go(func() { a.seen(ctx, r, t) })
	}})
}

// seen shows the person that the agent has the messages. It is not important.
func (a *app) seen(ctx context.Context, r repo, t task) {
	for _, m := range t.Pending {
		if m.From == "issue" || m.Comment != 0 {
			if err := a.st.github(a.api).eyes(ctx, r.Name, t.Number, m.Comment); err != nil {
				log.Printf("%s: the reaction: %v", t.id(), err)
			}
		}
	}
}

// follow continues with a run that started before this process.
func (a *app) follow(ctx context.Context, id string) bool {
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	case <-ctx.Done():
		return false
	}
	var r run
	open := false
	a.st.read(func(st *state) { r, open = *st.Tasks[id].active(), st.Tasks[id].Open })
	if !open || r.Stopping { // the stop of the last process did not get to the broker, or the run did not end yet
		a.stopRun(id, r.ID)
	}
	return a.run(ctx, id, r.N, runArgs{id: r.ID, started: func(string) {}})
}

// run waits for the end of a run and saves what comes of it.
func (a *app) run(ctx context.Context, id string, n int, args runArgs) bool {
	out, errs, pos, err := a.st.openOutput(id, n)
	if err != nil {
		log.Print(err)
		return false
	}
	args.out, args.err, args.pos, args.leave = out, errs, pos, ctx.Done()
	res, err := a.start(args)
	out.Close()
	errs.Close()
	if errors.Is(err, runclient.ErrLeft) {
		return false
	}
	again := true
	return a.saved(a.st.changeTask(id, func(t *task) {
		if r := t.active(); r != nil {
			a.ended(t, r, res, err)
		} else {
			again = t.refused(err)
		}
	})) && again
}

// ended is the end of a run whose program started.
func (a *app) ended(t *task, r *run, res runclient.Result, err error) {
	r.Ended, r.Status = time.Now().UTC(), failed
	answer := strings.TrimSpace(a.st.tail(t.id(), r.N, "out", 200_000))
	switch {
	case !t.Open || r.Stopping:
		r.Status = cancelled
	case err != nil:
		r.Error = err.Error()
		t.say("The connection to the run was lost, so there is no answer. Write a comment to continue.")
	case res.Limit != nil:
		r.Error = "usage limit"
		t.hold(limitUntil(*res.Limit), agents[t.Agent]+" is at its usage limit.")
		t.Pending = append([]message{{From: "limit", Text: "The usage limit ended. It stopped your last run. Look at the files and at the git status, then continue.", At: r.Ended}}, t.Pending...)
	case res.ExitCode != 0:
		r.Error = fmt.Sprintf("exit code %d", res.ExitCode)
		t.say(strings.TrimSpace(answer + fmt.Sprintf("\n\n%s stopped with an error (exit code %d). Its output is in the portal of Groundcrew. Write a comment to continue.", agents[t.Agent], res.ExitCode)))
	default:
		r.Status = completed
		if answer == "" {
			answer = agents[t.Agent] + " ended with no answer."
		}
		t.say(answer)
	}
}

// refused is a run that did not start. What was for the agent waits for the next one. It
// is false when the next poll must try it again.
func (t *task) refused(err error) bool {
	e := (*runclient.StatusError)(nil)
	if !errors.As(err, &e) || e.Code/100 != 4 {
		log.Printf("%s: the run did not start: %v", t.id(), err)
		return false
	}
	if l := e.Limit(); l != nil {
		t.hold(limitUntil(*l), agents[t.Agent]+" is at its usage limit.")
		return true
	}
	t.Stuck = true
	t.say(fmt.Sprintf("%s could not start: %s\n\nWrite a comment to try again.", agents[t.Agent], strings.TrimSpace(cut(string(e.Body), 500))))
	return true
}

// hold stops new runs until the time, and tells the person one time.
func (t *task) hold(until time.Time, why string) {
	if !t.Hold.After(time.Now()) {
		t.say(why + " It continues by itself at about " + until.UTC().Format("15:04 UTC on 2 January") + ".")
	}
	t.Hold = until
}

func limitUntil(l runclient.Limit) time.Time {
	if l.Until.Before(time.Now()) {
		return time.Now().Add(limitGuess)
	}
	return l.Until.Add(limitPause)
}

func (t *task) say(text string) { t.Outbox = append(t.Outbox, cut(text, 60_000)) }
