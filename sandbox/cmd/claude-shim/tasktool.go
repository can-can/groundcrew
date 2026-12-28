package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/multica/brief"
)

// A run whose agent uses gc-task: the adapter keeps the Multica token of the run, the
// sandbox gets nothing of Multica, and the texts of Multica name gc-task and not multica.

const (
	tokenTimeout = 5 * time.Second
	forgetTime   = 5 * time.Second
)

// The wait for an adapter that does not answer: an update stops it for some seconds.
// Tests make it short.
var (
	adapterWait  = time.Minute
	adapterPause = time.Second
)

// giveToken gives the token of the run to the adapter. taskTool means that the agent of
// this run uses gc-task. Without it, the run is as with an adapter that has no gc-task.
// has means that the adapter has the token, or can have it: its answer did not come.
func giveToken(env map[string]string, k key.Key, stderr io.Writer, sigs <-chan os.Signal) (taskTool, has bool, err error) {
	if k.Kind != key.KindIssue && k.Kind != key.KindChat || env["GC_ADAPTER_URL"] == "" || !key.ValidID(env["MULTICA_TASK_ID"]) {
		return false, false, nil
	}
	body, _ := json.Marshal(map[string]string{
		"token": env["MULTICA_TOKEN"], "workspace_id": k.Scope, "agent_id": k.Agent, "kind": string(k.Kind), "task_id": k.TaskID,
	})
	for end := time.Now().Add(adapterWait); ; {
		code, answer, err := adapterRequest(env, http.MethodPut, body, tokenTimeout)
		switch {
		case err == nil && code == http.StatusOK:
			var a struct {
				TaskTool bool `json:"task_tool"`
			}
			_ = json.Unmarshal(answer, &a)
			return a.TaskTool, a.TaskTool, nil
		case err == nil && code == http.StatusNotFound: // an old adapter
			return false, false, nil
		case err == nil && code < 500:
			err = fmt.Errorf("HTTP %d: %s", code, bytes.TrimSpace(answer))
			end = time.Time{}
		case err == nil:
			err, has = fmt.Errorf("HTTP %d", code), true
		default:
			has = true
		}
		if !time.Now().Before(end) {
			fmt.Fprintf(stderr, "claude-shim: the adapter does not take the run, so it has no gc-task: %v\n", err)
			return false, has, nil
		}
		select {
		case <-sigs:
			return false, has, errors.New("stopped during the wait for the adapter")
		case <-time.After(adapterPause):
		}
	}
}

// forgetToken tells the adapter that the run ended. Without it, the adapter deletes the
// token after 24 hours.
func forgetToken(env map[string]string) {
	if env["GC_ADAPTER_URL"] != "" && key.ValidID(env["MULTICA_TASK_ID"]) {
		_, _, _ = adapterRequest(env, http.MethodDelete, nil, forgetTime)
	}
}

func adapterRequest(env map[string]string, method string, body []byte, limit time.Duration) (int, []byte, error) {
	tok, err := os.ReadFile(env["GC_TOKEN_FILE"])
	if err != nil {
		return 0, nil, err
	}
	u := strings.TrimRight(env["GC_ADAPTER_URL"], "/") + "/v1/multica/runs/" + url.PathEscape(env["MULTICA_TASK_ID"])
	req, err := http.NewRequest(method, u, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("X-GC-Token", strings.TrimSpace(string(tok)))
	hc := &http.Client{Timeout: limit}
	defer hc.CloseIdleConnections()
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	return resp.StatusCode, b, err
}

// withoutMultica gives the environment for a sandbox with no Multica. GC_ADAPTER_URL,
// DAEMON_ID_FILE and the first folder are of the container of the daemon
// (adapters/multica/compose.yml), and the daemon makes the second folder for GH_CONFIG_DIR.
// A sandbox has neither of the two folders.
func withoutMultica(env map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		if !strings.HasPrefix(k, "MULTICA_") && k != "GC_ADAPTER_URL" && k != "DAEMON_ID_FILE" &&
			v != "/opt/multica-codex" && !strings.Contains(v, "/.multica-shims/") {
			out[k] = v
		}
	}
	return out
}

// taskToolRun changes the texts of Multica when the broker answered that the run has the
// task tool. An old broker, which is there again after an update that failed, does not say
// this: the run is then as before, with no change to the files of the daemon.
type taskToolRun struct {
	cwd, codexHome, program string
	before                  []byte // the request for an old broker
	stdin                   io.Reader
	stderr                  io.Writer

	known   chan struct{} // closed when stdin is the correct one
	changed bool          // the files name gc-task
}

// answer is for runclient.Client.Answer.
func (t *taskToolRun) answer(b []byte) ([]byte, error) {
	var a struct {
		TaskTool bool     `json:"task_tool"`
		Skills   []string `json:"skills"`
	}
	_ = json.Unmarshal(b, &a)
	select {
	case <-t.known: // the broker started again before the stream was open
		if !t.changed {
			return t.before, nil
		}
		if !a.TaskTool {
			return nil, errors.New("the broker went back to an old version during the start of the run")
		}
		return nil, nil
	default:
	}
	defer close(t.known)
	if !a.TaskTool {
		return t.before, nil
	}
	missing, err := brief.WorkFolder(t.cwd, t.codexHome, t.program, a.Skills...)
	if err != nil {
		return nil, fmt.Errorf("change the instructions of Multica: %w", err)
	}
	if len(missing) > 0 {
		fmt.Fprintf(t.stderr, "claude-shim: the instructions of Multica changed: %s\n", strings.Join(missing, ", "))
	}
	t.stdin, t.changed = brief.Stdin(t.stdin), true
	return nil, nil
}

// Read gives the input of the program. runclient reads it before the broker answered.
func (t *taskToolRun) Read(p []byte) (int, error) {
	<-t.known
	return t.stdin.Read(p)
}
