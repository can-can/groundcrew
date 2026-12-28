package main

// The commands of the task API of the broker (docs/api.md, "Tasks"). The broker
// runs the task and keeps its output; this command only sends requests.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// localBrokerURL is the broker address in the broker container.
	localBrokerURL = "http://127.0.0.1:8090"
	// stateRunning is the state of a task with an active run.
	stateRunning = "running"

	// followEvery is the time between two reads of a task.
	followEvery = time.Second
	// followFault is how long a follow tries again when the broker does not
	// answer, for example when it starts again.
	followFault = time.Minute
	// requestTimeout is the most time of one request. The broker does not wait
	// for the end of a run.
	requestTimeout = 30 * time.Second
	// stopTimeout is the most time of the stop request after Ctrl-C.
	stopTimeout = 5 * time.Second
	// statusLines is the number of output lines that "status TASK" prints.
	statusLines = 20

	// exitNoAnswer: the follow lost the broker. The task can still run.
	exitNoAnswer = 3
	// exitStopped is the exit code after Ctrl-C or SIGTERM.
	exitStopped = 130
)

// brokerTokenFile is the token file of the broker container. It is a variable
// so that the tests can replace it.
var brokerTokenFile = defaultTokenFile

// taskIDRe is the form of a task ID. A different text must not go into the path
// of a request.
var taskIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

const noTask = "there is no task with this ID"

// taskRequest is the body of POST /v1/tasks.
type taskRequest struct {
	Program  string `json:"program"`
	Prompt   string `json:"prompt"`
	Repo     string `json:"repo,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Task     string `json:"task,omitempty"`
	Continue bool   `json:"continue,omitempty"`
}

// taskView has the values of a task that this command reads.
type taskView struct {
	Task      string   `json:"task"`
	Program   string   `json:"program"`
	Repo      string   `json:"repo"`
	State     string   `json:"state"`
	Seconds   int      `json:"seconds"`
	ExitCode  *int     `json:"exit_code"`
	Error     string   `json:"error"`
	Output    []string `json:"output"`
	FirstLine int      `json:"first_line"` // the number of Output[0]
	Lines     int      `json:"lines"`      // the number of the last complete line
}

// apiError is an answer of the broker that is not a success.
type apiError struct {
	status int
	text   string
}

func (e *apiError) Error() string { return e.text }

// refused reports if the broker did not accept the request as it is.
func refused(err error) bool {
	var e *apiError
	return errors.As(err, &e) &&
		(e.status == http.StatusBadRequest || e.status == http.StatusNotFound || e.status == http.StatusConflict)
}

// mayPass reports if the same request can be good later: the broker did not
// answer, or it had a fault of its own.
func mayPass(err error) bool {
	var e *apiError
	return !errors.As(err, &e) || e.status >= http.StatusInternalServerError
}

// requestFail writes err and gives the exit code of a command that ends with it.
func requestFail(stderr io.Writer, err error) int {
	if errors.Is(err, context.Canceled) {
		fail(stderr, errStopped)
		return exitStopped
	}
	fail(stderr, err)
	if refused(err) {
		return exitUsage
	}
	return exitFailure
}

var errStopped = errors.New("stopped")

// startFail writes the error of the POST that starts a run. Without an answer
// that says no, the broker can have started the run: the person must not give
// the task a second time before a look.
func startFail(stderr io.Writer, err error) int {
	if !mayPass(err) {
		return requestFail(stderr, err)
	}
	code := exitFailure
	if errors.Is(err, context.Canceled) {
		err, code = errStopped, exitStopped
	}
	fail(stderr, fmt.Errorf("%s. The task can have started. Look with: groundcrew status", strings.TrimSuffix(err.Error(), ".")))
	return code
}

// signalContext gives a context that ends at Ctrl-C or SIGTERM. A signal that
// came before the call ends it at once.
func signalContext(sigs <-chan os.Signal) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	select {
	case <-sigs:
		cancel()
	default:
		go func() {
			select {
			case <-sigs:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	return ctx, cancel
}

type taskClient struct {
	// ctx is the context of each request.
	ctx        context.Context
	url, token string
}

// taskBrokerURL gives the broker address of the task commands. Without
// BROKER_URL, a token file says that this is the broker container.
func taskBrokerURL(env map[string]string) string {
	if u := env["BROKER_URL"]; u != "" {
		return u
	}
	if _, err := os.Stat(brokerTokenFile); err == nil {
		return localBrokerURL
	}
	return defaultBrokerURL
}

func newTaskClient(ctx context.Context, env map[string]string) (taskClient, error) {
	token, err := readToken(env)
	return taskClient{ctx: ctx, url: strings.TrimRight(taskBrokerURL(env), "/"), token: token}, err
}

// do sends one request. in is the body, or nil. out gets the answer, or is nil.
func (c taskClient) do(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(c.ctx, method, c.url+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("X-GC-Token", c.token)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := (&http.Client{Timeout: requestTimeout}).Do(req)
	if err != nil {
		return fmt.Errorf("no answer from the broker: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode >= http.StatusMultipleChoices {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		var v struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &v) != nil || v.Error == "" {
			v.Error = strings.TrimSpace("broker returned " + res.Status + ": " + string(b))
		}
		return &apiError{res.StatusCode, v.Error}
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return fmt.Errorf("read the answer of the broker: %w", err)
	}
	return nil
}

func taskPath(task string) string { return "/v1/tasks/" + url.PathEscape(task) }

// giveTask starts a run of a task. Without --no-follow it shows the output until
// the run ends.
func giveTask(ctx context.Context, o options, env map[string]string, stdout, stderr io.Writer) int {
	c, err := newTaskClient(ctx, env)
	if err != nil {
		return fail(stderr, err)
	}
	in := taskRequest{Program: o.program, Prompt: o.prompt, Repo: o.repo, Ref: o.ref, Task: o.task, Continue: o.task != ""}
	// seen is the number of the last line that this command does not show.
	seen := 0
	if in.Continue && !o.noFollow {
		if !taskIDRe.MatchString(o.task) {
			return requestFail(stderr, &apiError{http.StatusNotFound, noTask})
		}
		// The lines of the earlier runs are not new.
		var before taskView
		if err := c.do(http.MethodGet, taskPath(o.task), nil, &before); err != nil {
			return requestFail(stderr, err)
		}
		seen = before.Lines
	}
	// Ctrl-C before the request starts no task.
	if err := c.ctx.Err(); err != nil {
		return requestFail(stderr, err)
	}
	var v taskView
	// No second try: the first request can have started the task.
	if err := c.do(http.MethodPost, "/v1/tasks", in, &v); err != nil {
		return startFail(stderr, err)
	}
	fmt.Fprintf(stderr, "task %s\n", v.Task)
	if o.noFollow {
		return 0
	}
	if seen > 0 {
		// scripts/groundcrew counts from here when the broker container is new.
		fmt.Fprintf(stderr, "groundcrew: the output starts after line %d.\n", seen)
	}
	return c.follow(v.Task, seen, true, stdout, stderr)
}

// followCommand is "groundcrew follow TASK [LINE]".
func followCommand(ctx context.Context, args []string, env map[string]string, stdout, stderr io.Writer) int {
	if len(args) < 1 || len(args) > 2 {
		return usageError(stderr, errors.New("follow needs a task ID, and takes a line number"))
	}
	seen := 0
	if len(args) == 2 {
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 0 {
			return usageError(stderr, errors.New("the line number must be 0 or more"))
		}
		seen = n
	}
	if !taskIDRe.MatchString(args[0]) {
		return requestFail(stderr, &apiError{http.StatusNotFound, noTask})
	}
	c, err := newTaskClient(ctx, env)
	if err != nil {
		return fail(stderr, err)
	}
	return c.follow(args[0], seen, false, stdout, stderr)
}

// follow shows the new output of the task each second until its run ends. With
// owner, Ctrl-C stops the task.
func (c taskClient) follow(task string, seen int, owner bool, stdout, stderr io.Writer) int {
	// faultSince is the time of the first request with no answer.
	var faultSince time.Time
	for {
		if c.ctx.Err() != nil {
			if !owner {
				return exitStopped
			}
			return c.interrupt(task, stderr)
		}
		start := now()
		var v taskView
		err := c.do(http.MethodGet, fmt.Sprintf("%s?after=%d", taskPath(task), seen), nil, &v)
		switch {
		case c.ctx.Err() != nil:
			continue
		case err == nil:
			faultSince = time.Time{}
			seen = show(v, seen, stdout, stderr)
			if v.State != stateRunning {
				return endCode(v, stderr)
			}
		case !mayPass(err):
			return requestFail(stderr, err)
		case faultSince.IsZero():
			faultSince = start
			fmt.Fprintf(stderr, "groundcrew: %v. The command tries again for %d seconds.\n", err, int(followFault.Seconds()))
		case now().Sub(faultSince) >= followFault:
			fmt.Fprintf(stderr, "groundcrew: no answer from the broker for %d seconds. The task can still run. To see it again: groundcrew status %s\n", int(followFault.Seconds()), task)
			return exitNoAnswer
		}
		select {
		case <-c.ctx.Done():
		case <-after(followEvery):
		}
	}
}

// show prints the lines of v that come after the line seen, and gives the
// number of the last line that is shown. A line with no end comes again, so it
// is shown only when the run ended.
func show(v taskView, seen int, stdout, stderr io.Writer) int {
	if lost := v.FirstLine - seen - 1; lost > 0 {
		fmt.Fprintf(stderr, "[... %d lines are not shown ...]\n", lost)
		seen += lost
	}
	for i, line := range v.Output {
		n := v.FirstLine + i
		if n <= seen {
			continue
		}
		if n > v.Lines && v.State == stateRunning {
			break
		}
		fmt.Fprintln(stdout, line)
		seen = n
	}
	return seen
}

// endCode gives the exit code for a task whose run ended.
func endCode(v taskView, stderr io.Writer) int {
	if v.Error != "" {
		fmt.Fprintf(stderr, "groundcrew: %s\n", v.Error)
	}
	switch {
	case v.State == "done":
		return 0
	case v.ExitCode != nil && *v.ExitCode != 0:
		return *v.ExitCode
	}
	return exitFailure
}

func (c taskClient) stop(task string, stderr io.Writer) error {
	if !taskIDRe.MatchString(task) {
		return &apiError{http.StatusNotFound, noTask}
	}
	if err := c.do(http.MethodPost, taskPath(task)+"/stop", nil, nil); err != nil {
		return err
	}
	fmt.Fprintf(stderr, "task %s stops\n", task)
	return nil
}

// interrupt stops the task after Ctrl-C or SIGTERM.
func (c taskClient) interrupt(task string, stderr io.Writer) int {
	// The context of the command ended with the signal.
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	c.ctx = ctx
	if err := c.stop(task, stderr); err != nil {
		fmt.Fprintf(stderr, "groundcrew: the task %s did not get the stop: %v. Stop it with: groundcrew stop %s\n", task, err, task)
	}
	return exitStopped
}

// stopCommand is "groundcrew stop TASK".
func stopCommand(ctx context.Context, args []string, env map[string]string, stderr io.Writer) int {
	if len(args) != 1 {
		return usageError(stderr, errors.New("stop needs one task ID"))
	}
	c, err := newTaskClient(ctx, env)
	if err != nil {
		return fail(stderr, err)
	}
	if err := c.stop(args[0], stderr); err != nil {
		return requestFail(stderr, err)
	}
	return 0
}

// statusCommand is "groundcrew status [TASK]".
func statusCommand(ctx context.Context, args []string, env map[string]string, stdout, stderr io.Writer) int {
	if len(args) > 1 {
		return usageError(stderr, errors.New("status takes at most one task ID"))
	}
	c, err := newTaskClient(ctx, env)
	if err != nil {
		return fail(stderr, err)
	}
	if len(args) == 0 {
		var list struct {
			Tasks []taskView `json:"tasks"`
		}
		if err := c.do(http.MethodGet, "/v1/tasks", nil, &list); err != nil {
			return requestFail(stderr, err)
		}
		if len(list.Tasks) == 0 {
			fmt.Fprintln(stderr, "There are no tasks.")
		}
		for _, v := range list.Tasks {
			fmt.Fprintln(stdout, stateLine(v))
		}
		return 0
	}
	if !taskIDRe.MatchString(args[0]) {
		return requestFail(stderr, &apiError{http.StatusNotFound, noTask})
	}
	var v taskView
	if err := c.do(http.MethodGet, taskPath(args[0]), nil, &v); err != nil {
		return requestFail(stderr, err)
	}
	fmt.Fprintln(stdout, stateLine(v))
	for _, line := range v.Output[max(0, len(v.Output)-statusLines):] {
		fmt.Fprintln(stdout, line)
	}
	if v.Error != "" {
		fmt.Fprintf(stderr, "groundcrew: %s\n", v.Error)
	}
	return 0
}

// stateLine is "<task> <state> <program> <repo> <seconds> s", with "-" for a
// task with no repository.
func stateLine(v taskView) string {
	repo := v.Repo
	if repo == "" {
		repo = "-"
	}
	return fmt.Sprintf("%s %s %s %s %d s", v.Task, v.State, v.Program, repo, v.Seconds)
}

// reportClient is "groundcrew report-client": the wrapper on the computer of the
// person tells the broker which command and which skill are there.
func reportClient(ctx context.Context, args []string, env map[string]string, stderr io.Writer) int {
	var in struct {
		CLI          string `json:"cli"`
		Skill        string `json:"skill"`
		SkillCurrent string `json:"skill_current"`
	}
	fs := flag.NewFlagSet("groundcrew report-client", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&in.CLI, "cli", "", "")
	fs.StringVar(&in.Skill, "skill", "", "")
	fs.StringVar(&in.SkillCurrent, "skill-current", "", "")
	if err := fs.Parse(args); err != nil {
		return usageError(stderr, err)
	}
	if fs.NArg() > 0 {
		return usageError(stderr, fmt.Errorf("report-client takes only flags, not %q", fs.Arg(0)))
	}
	c, err := newTaskClient(ctx, env)
	if err != nil {
		return fail(stderr, err)
	}
	if err := c.do(http.MethodPost, "/v1/client", in, nil); err != nil {
		return requestFail(stderr, err)
	}
	return 0
}
