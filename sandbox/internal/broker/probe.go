package broker

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/envpolicy"
	"github.com/can-can/groundcrew/sandbox/internal/key"
	"github.com/can-can/groundcrew/sandbox/internal/wire"
)

// probeCwd is the working directory of a model probe.
const probeCwd = "/tmp"

// maxProbeOutput caps stdout captured from an internal probe run.
const maxProbeOutput = 1 << 20

// StartProbe starts a model probe (agy models, grok agent stdio) in the
// probe sandbox of the program: the program login, no mounts, cwd /tmp and
// only the telemetry-off env (no daemon env, no GitHub, Claude or jobs token).
func (m *Manager) StartProbe(ctx context.Context, req wire.ProbeRequest) (Run, error) {
	if !wire.ProbeArgvOK(req.Program, req.Argv) {
		return Run{}, &BadRequestError{fmt.Errorf("not a model probe: %s %q", req.Program, req.Argv)}
	}
	rr := wire.RunRequest{
		Key:     key.ProbeKey(req.Program),
		Argv:    req.Argv,
		Cwd:     probeCwd,
		Program: req.Program,
	}
	return m.startRun(ctx, rr, nil, m.probeEnvFile(req.Program), false)
}

// probeEnvFile is the env file of a run in a probe sandbox, in the format of
// envFileFor: envpolicy.TelemetryOff and what the sign-in of prog needs. It has
// no token of GitHub, of the jobs or of the task platform.
func (m *Manager) probeEnvFile(prog string) []byte {
	env := maps.Clone(envpolicy.TelemetryOff)
	switch prog {
	case wire.ProgramClaude:
		env["CLAUDE_CODE_OAUTH_TOKEN"] = m.claudeToken()
	case wire.ProgramCodex:
		env[codexRefreshURLEnv] = codexRefreshURLOff
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(env)) {
		b.WriteString(k + "=" + shellQuote(env[k]) + "\n")
	}
	return []byte(b.String())
}
