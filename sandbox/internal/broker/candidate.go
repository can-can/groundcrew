package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// checkCandidate has no task, home volume, tools, relay or job token. Never
// use the Claude usage question here: that would start a model turn.
func (m *Manager) checkCandidate(ctx context.Context, p string, startup bool) string {
	if !slices.Contains(checkPrograms, p) {
		return "failed"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	image := "groundcrew-sandbox:next"
	policy := &NetworkPolicy{DefaultAction: "deny", Egress: []NetworkRule{}}
	if startup {
		image = m.cfg.Image
	} else if p != wire.ProgramClaude {
		for _, host := range modelHosts[p] {
			policy.Egress = append(policy.Egress, NetworkRule{Action: "allow", Target: host})
		}
	}
	id, err := createSandbox(ctx, m.sb, CreateSpec{Image: image, Env: map[string]string{}, Metadata: map[string]string{MetaInstance: m.cfg.Instance, "gc.candidate": p}, NetworkPolicy: policy, CPU: m.cfg.CPU, Memory: m.cfg.Memory})
	if err != nil {
		return "failed"
	}
	defer func() {
		d, stop := context.WithTimeout(context.Background(), time.Minute)
		defer stop()
		_ = m.deleteSandbox(d, id)
	}()
	file := "/tmp/check.env"
	if m.upload(ctx, id, file, []byte{}) != nil {
		return "failed"
	}
	ep, err := m.sb.ExecdEndpoint(ctx, id)
	if err != nil {
		return "failed"
	}
	ask := func(cmd string, d *rpcDialog) ([]byte, bool) {
		c, e := dialExecdSession(ctx, &http.Client{Timeout: 30 * time.Second}, ep, cmd, false)
		if e != nil {
			return nil, false
		}
		defer c.Close()
		out, code, _, e := talkTo(ctx, &lockedConn{Conn: c}, d)
		// A server can need a signal after its last RPC answer.
		return out, e == nil && (code == 0 || d != nil && d.last() != nil)
	}
	// The pristine image must have no credentials before the single sign-in
	// is copied. No output, including error text from the vendor, goes to the page.
	cmd := `test ! -e /run/secrets && test ! -e /var/run/docker.sock && test ! -e "$HOME/.codex/auth.json" && test ! -e "$HOME/.grok/auth.json" && test ! -e "$HOME/.gemini/antigravity-cli/antigravity-oauth-token" && ! env | grep -Eq '^(GH_TOKEN|GITHUB_TOKEN|GC_JOBS_TOKEN|CLAUDE_CODE_OAUTH_TOKEN|OPENAI_API_KEY|ANTHROPIC_API_KEY)=' && timeout 30 ` + p + " --version"
	if _, ok := ask(cmd, nil); !ok {
		return "failed"
	}
	if startup {
		return "started"
	}
	if l, ok := loginFor(p); ok {
		data, e := m.loginData(ctx, l)
		var absent *NoSignInError
		if errors.As(e, &absent) {
			return "unsigned"
		}
		if e != nil || m.upload(ctx, id, l.sandboxPath(), data) != nil {
			return "failed"
		}
	} else if m.claudeToken() == "" {
		return "unsigned"
	}
	if m.upload(ctx, id, file, m.probeEnvFile(p)) != nil {
		return "failed"
	}
	if p == wire.ProgramClaude {
		out, ok := ask(programCommand(file, probeCwd, []string{"auth", "status"}, p, ""), nil)
		var status struct {
			LoggedIn bool `json:"loggedIn"`
		}
		if !ok || json.Unmarshal(out, &status) != nil || !status.LoggedIn || bytes.Contains(out, []byte(m.claudeToken())) {
			return "auth-failed"
		}
		return "local"
	}
	q := usageQuestions[p]
	var d *rpcDialog
	if len(q.Calls) > 0 {
		d = &rpcDialog{calls: q.Calls}
	}
	out, ok := ask(programCommand(file, probeCwd, q.Argv, p, ""), d)
	var last json.RawMessage
	if d != nil {
		last = d.last()
	}
	if !ok || q.Read(out, last) == nil {
		return "usage-failed"
	}
	return "signed"
}

type trialCount struct {
	running int
	failed  bool
}

func modelAnswer(p string, line []byte) bool {
	var v struct {
		Type, Method string
		IsError      bool `json:"is_error"`
		Error        json.RawMessage
		Params       struct{ Turn struct{ Status string } }
	}
	if json.Unmarshal(line, &v) != nil || v.IsError || len(v.Error) > 0 && string(v.Error) != "null" {
		return false
	}
	switch p {
	case wire.ProgramClaude:
		return v.Type == "assistant" || v.Type == "result"
	case wire.ProgramCodex:
		return v.Type == "turn.completed" || v.Method == "turn/completed" && v.Params.Turn.Status == "completed"
	}
	return false
}

func (w *runWatch) beginTrial() {
	h := w.s.Updates
	if h == nil || w.restored || !w.run.currentProgram {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.load()
	s := h.upgrades.Programs[w.run.Program]
	if s.State != "New" || s.Pending != "" {
		return
	}
	if h.trials == nil {
		h.trials = map[string]*trialCount{}
	}
	t := h.trials[w.run.Program]
	if t == nil {
		t = &trialCount{}
		h.trials[w.run.Program] = t
	}
	t.running++
	w.trial = t
	w.structured = w.run.Program == wire.ProgramClaude && strings.Contains(w.run.Command, "stream-json") || w.run.Program == wire.ProgramCodex && (strings.Contains(w.run.Command, "app-server") || strings.Contains(w.run.Command, "--json"))
}

func (w *runWatch) endTrial(code *int, cancelled bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.trial == nil {
		return
	}
	w.lines.flush(w.answerLine)
	hit, _, _, _ := w.usage.QuotaHit()
	h, p, t := w.s.Updates, w.run.Program, w.trial
	w.trial = nil
	h.mu.Lock()
	defer h.mu.Unlock()
	t.running--
	if t.running == 0 {
		delete(h.trials, p)
	}
	s := h.upgrades.Programs[p]
	if s.State != "New" || w.s.stopping() {
		return
	}
	if !cancelled && !hit && !w.tripped && code != nil && *code != 128 {
		switch {
		case w.answered || !w.structured && *code == 0 && w.output:
			s.State = "Works"
			s.Pending = "works"
		case w.structured || *code != 0:
			t.failed = true
		}
	}
	if s.State == "New" && t.failed && t.running == 0 {
		s.Pending = "return"
	}
	h.upgrades.Programs[p] = s
	h.saveUpdates()
	if s.Pending != "" {
		close(h.news)
		h.news = make(chan struct{})
	}
}

func (w *runWatch) answerLine(line []byte) {
	if w.structured && !w.answered {
		w.answered = modelAnswer(w.run.Program, line)
	}
}
