package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// server is the address of the Multica server of this check.
var server = os.Getenv("MULTICA_SERVER_URL")

// ownerRules are the rules of an owner for an agent. They have traps for the translator:
// the headings of Multica with the text of the owner, a heading in a code block, and
// commands of Multica. In a line with no command each character must stay.
const ownerRules = `# The rules of the team

Write short answers.

## Available Commands

These are the commands of our own product. Keep this list.

- ` + "`acme build`" + ` makes the product.

## Skills

The skills of the owner. Keep this text.

` + "```md" + `
## Comment Formatting

A heading in a code block. Keep it.
` + "```" + `

Record each decision with ` + "`multica squad activity <issue-id> action --reason \"...\"`" + `, and set the
status with ` + "`multica issue status <issue-id> in_review`" + `. The tool multica-helper is ours, keep it.
`

// A platform is the throwaway Multica, as a person with a token sees it.
type platform struct {
	token     string
	workspace string
}

// cli runs the program multica and gives the ID of what it made.
func (p *platform) cli(args ...string) (string, error) {
	b, err := p.cliOutput(append(args, "--output", "json")...)
	if err != nil {
		return "", err
	}
	var v struct{ ID string }
	if err := json.Unmarshal(b, &v); err != nil || v.ID == "" {
		return "", fmt.Errorf("multica %s: no ID in the answer %.200s", strings.Join(args[:2], " "), b)
	}
	return v.ID, nil
}

func (p *platform) cliOutput(args ...string) ([]byte, error) {
	cmd := exec.Command("multica", args...)
	cmd.Env = append(os.Environ(), "MULTICA_WORKSPACE_ID="+p.workspace)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("multica %s: %w: %.400s", strings.Join(args[:2], " "), err, stderr.String())
	}
	return b, nil
}

// api makes a request for what the program multica does not have.
func (p *platform) api(method, path string, body, answer any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequest(method, server+path+"?workspace_id="+p.workspace, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("X-Workspace-ID", p.workspace)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err = io.ReadAll(res.Body)
	if err != nil || res.StatusCode >= 300 {
		return errors.Join(err, fmt.Errorf("%s %s: %s: %.300s", method, path, res.Status, b))
	}
	if answer == nil {
		return nil
	}
	return json.Unmarshal(b, answer)
}

type taskRun struct{ ID, Status string }

func (p *platform) runs(issue string) ([]taskRun, error) {
	b, err := p.cliOutput("issue", "runs", issue, "--output", "json")
	if err != nil {
		return nil, err
	}
	var all []taskRun
	return all, json.Unmarshal(b, &all)
}

// waitRuns waits until the issue has n runs and gives them, the newest first. With ended,
// all of them must be at their end.
func (p *platform) waitRuns(issue string, n int, ended bool) ([]taskRun, error) {
	var all []taskRun
	err := waitFor(2*time.Minute, func() (bool, error) {
		var err error
		if all, err = p.runs(issue); err != nil || len(all) < n {
			return false, err
		}
		if i := slices.IndexFunc(all, func(r taskRun) bool { return r.Status == "failed" || r.Status == "cancelled" }); i >= 0 {
			return false, fmt.Errorf("the run %s of the issue %s: %s", all[i].ID, issue, all[i].Status)
		}
		done := !slices.ContainsFunc(all, func(r taskRun) bool { return r.Status != "completed" })
		return done == ended && (ended || all[0].Status == "running"), nil
	})
	if err != nil {
		return nil, fmt.Errorf("waiting for %d runs of the issue %s (ended: %t): %w; now: %v", n, issue, ended, err, all)
	}
	return all, nil
}

func waitFor(limit time.Duration, ok func() (bool, error)) error {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(time.Second) {
		if good, err := ok(); good || err != nil {
			return err
		}
	}
	return errors.New("too long")
}

var programs = []struct{ provider, program, variable string }{
	{"claude", "claude", "MULTICA_CLAUDE_PATH"},
	{"codex", "codex", "MULTICA_CODEX_PATH"},
	{"antigravity", "agy", "MULTICA_ANTIGRAVITY_PATH"},
	{"grok", "grok", "MULTICA_GROK_PATH"},
}

func run() error {
	token, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	p := &platform{token: strings.TrimSpace(string(token))}
	if err := p.signIn(); err != nil {
		return err
	}
	if p.workspace, err = p.cli("workspace", "create", "--name", "Check", "--slug", "check", "--issue-prefix", "CHK",
		"--context", "The workspace makes a demo product."); err != nil {
		return err
	}
	if err := p.api("PUT", "/api/workspaces/"+p.workspace, object{"repos": []any{object{"url": "https://github.com/octocat/Hello-World", "description": "the demo"}}}, nil); err != nil {
		return err
	}
	stop, err := startDaemon()
	if err != nil {
		return err
	}
	defer stop()
	agents, err := p.makeAgents()
	if err != nil {
		return err
	}
	if err := p.makeTasks(agents); err != nil {
		return err
	}
	return checkAll(recordsDir, os.Stdout)
}

// signIn gives the token to the program multica and to its daemon.
func (p *platform) signIn() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(home, ".multica")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(object{"server_url": server, "token": p.token})
	return os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600)
}

// startDaemon starts the real daemon, with the recorder in place of each agent program.
func startDaemon() (stop func(), err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	bin, err := os.MkdirTemp("", "gc-bin-")
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("multica", "daemon", "start", "--foreground")
	cmd.Env = append(os.Environ(), "MULTICA_DAEMON_AUTO_UPDATE=false", "MULTICA_DAEMON_AUTO_RELOAD=false", "MULTICA_WARM_POOL=0", "MULTICA_DAEMON_DEVICE_NAME=gc-check")
	for _, a := range programs {
		link := filepath.Join(bin, a.program)
		if err := os.Symlink(self, link); err != nil {
			return nil, err
		}
		cmd.Env = append(cmd.Env, a.variable+"="+link)
	}
	log, err := os.Create(filepath.Join(recordsDir, "daemon.log"))
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() { cmd.Process.Kill(); cmd.Wait(); log.Close() }, nil
}

// makeAgents makes one agent for each program and gives their IDs by program.
func (p *platform) makeAgents() (map[string]string, error) {
	runtimes := map[string]string{}
	if err := waitFor(time.Minute, func() (bool, error) {
		b, err := p.cliOutput("runtime", "list", "--output", "json")
		if err != nil {
			return false, err
		}
		var all []struct{ ID, Provider, Status string }
		if err := json.Unmarshal(b, &all); err != nil {
			return false, err
		}
		for _, r := range all {
			if r.Status == "online" {
				runtimes[r.Provider] = r.ID
			}
		}
		return !slices.ContainsFunc(programs, func(a struct{ provider, program, variable string }) bool { return runtimes[a.provider] == "" }), nil
	}); err != nil {
		return nil, fmt.Errorf("the daemon has not all runtimes (%v): %w", runtimes, err)
	}
	agents := map[string]string{}
	for _, a := range programs {
		id, err := p.cli("agent", "create", "--name", "Rec-"+a.program, "--runtime-id", runtimes[a.provider], "--visibility", "workspace", "--instructions", ownerRules)
		if err != nil {
			return nil, err
		}
		agents[a.program] = id
	}
	// One agent has a skill of its own, so its section "Skills" stays.
	skill, err := p.cli("skill", "create", "--name", "team-notes", "--description", "The notes of the team", "--content", "# Notes\n\nRead the notes.")
	if err != nil {
		return nil, err
	}
	_, err = p.cliOutput("agent", "skills", "set", agents["codex"], "--skill-ids", skill)
	return agents, err
}

// makeTasks makes each kind of task that the shim translates, and waits for the runs.
func (p *platform) makeTasks(agents map[string]string) error {
	if _, err := p.cli("issue-status", "create", "--name", "Owner check", "--key", "owner_check", "--category", "started", "--color", "#3b82f6", "--description", "The owner looks at it"); err != nil {
		return err
	}
	kinds := map[string]string{} // the ID of a run: what it is
	issues := map[string]string{}
	for _, a := range programs {
		id, err := p.cli("issue", "create", "--title", "Check "+a.program, "--description", "Write an answer with a file.", "--status", "todo", "--assignee-id", agents[a.program])
		if err != nil {
			return err
		}
		issues[a.program] = id
	}
	for _, a := range programs {
		runs, err := p.waitRuns(issues[a.program], 1, true)
		if err != nil {
			return err
		}
		kinds[runs[0].ID] = "a new issue"
		if _, err := p.cli("issue", "comment", "add", issues[a.program], "--content", "A person says `multica issue comment add` is slow, and 1 < 2 && \"yes\"."); err != nil {
			return err
		}
	}
	for _, a := range programs {
		if _, err := p.waitRuns(issues[a.program], 2, false); err != nil {
			return err
		}
		time.Sleep(2 * time.Second) // the program must have its message
		if _, err := p.cliOutput("issue", "comment", "add", issues[a.program], "--content", "One more thing.", "--steer-active", "--output", "json"); err != nil {
			return err
		}
	}
	for _, a := range programs {
		runs, err := p.waitRuns(issues[a.program], 2, true)
		if err != nil {
			return err
		}
		for _, r := range runs {
			if kinds[r.ID] == "" {
				kinds[r.ID] = "a comment, and a second one in the run"
			}
		}
	}
	if err := p.makeSquadTasks(agents, kinds); err != nil {
		return err
	}
	if err := p.wakeUp(issues["claude"], agents["claude"], kinds); err != nil {
		return err
	}
	if err := p.chat(agents["claude"], kinds); err != nil {
		return err
	}
	b, _ := json.Marshal(kinds)
	return os.WriteFile(filepath.Join(recordsDir, kindsFile), b, 0o600)
}

func (p *platform) makeSquadTasks(agents, kinds map[string]string) error {
	squad, err := p.cli("squad", "create", "--name", "Check team", "--leader", agents["claude"], "--instructions", "Use the agent Rec-codex for code. Record with `multica squad activity <issue-id> action`.")
	if err != nil {
		return err
	}
	if _, err := p.cliOutput("squad", "member", "add", squad, "--member-id", agents["codex"], "--role", "Coder", "--output", "json"); err != nil {
		return err
	}
	issue, err := p.cli("issue", "create", "--title", "A task for a squad", "--description", "Make a small change.", "--status", "todo", "--assignee-id", squad)
	if err != nil {
		return err
	}
	runs, err := p.waitRuns(issue, 1, true)
	if err != nil {
		return err
	}
	kinds[runs[0].ID] = "the leader of a squad"
	if _, err := p.cli("issue", "comment", "add", issue, "--content", "[@Rec-codex](mention://agent/"+agents["codex"]+") please do it."); err != nil {
		return err
	}
	if runs, err = p.waitRuns(issue, 2, true); err != nil {
		return err
	}
	for _, r := range runs {
		if kinds[r.ID] == "" {
			kinds[r.ID] = "a member of a squad"
		}
	}
	child, err := p.cli("issue", "create", "--title", "A part", "--description", "Part one.", "--status", "todo", "--parent", issue, "--assignee-id", agents["claude"])
	if err != nil {
		return err
	}
	if runs, err = p.waitRuns(child, 1, true); err != nil {
		return err
	}
	kinds[runs[0].ID] = "a sub-issue"
	return nil
}

func (p *platform) wakeUp(issue, agent string, kinds map[string]string) error {
	before, err := p.runs(issue)
	if err != nil {
		return err
	}
	if _, err := p.cliOutput("issue", "wakeup", "create", issue, "--kind", "at", "--after", "5s", "--agent-id", agent, "--instruction", "Look at the checks again.", "--output", "json"); err != nil {
		return err
	}
	runs, err := p.waitRuns(issue, len(before)+1, true)
	if err != nil {
		return err
	}
	for _, r := range runs {
		if kinds[r.ID] == "" {
			kinds[r.ID] = "a wake-up"
		}
	}
	return nil
}

func (p *platform) chat(agent string, kinds map[string]string) error {
	var session struct{ ID string }
	if err := p.api("POST", "/api/chat/sessions", object{"agent_id": agent, "title": "Check"}, &session); err != nil {
		return err
	}
	var message struct {
		TaskID string `json:"task_id"`
	}
	if err := p.api("POST", "/api/chat/sessions/"+session.ID+"/messages", object{"content": "What is open?"}, &message); err != nil {
		return err
	}
	kinds[message.TaskID] = "a chat"
	return waitFor(time.Minute, func() (bool, error) {
		st, err := os.Stat(filepath.Join(recordsDir, "claude-"+message.TaskID, "stdin.ndjson"))
		return err == nil && st.Size() > 0, nil
	})
}
