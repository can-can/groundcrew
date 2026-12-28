package wire

import "github.com/can-can/groundcrew/sandbox/internal/key"

// FillLegacy sets AgentName and ExternalRunID from the env of a request of an
// old claude-shim. Only for the platform multica. A value that is set stays.
func (r *RunRequest) FillLegacy() {
	if r.Key.Platform != key.PlatformMultica {
		return
	}
	if r.AgentName == "" {
		r.AgentName = r.Env["MULTICA_AGENT_NAME"]
	}
	if r.ExternalRunID == "" {
		r.ExternalRunID = r.Env["MULTICA_TASK_ID"]
	}
}

// LegacyEnvPrefix returns the environment variable prefix that a platform from
// before adapters used, or "" for other platforms.
func LegacyEnvPrefix(k key.Key) string {
	if k.Platform == key.PlatformMultica {
		return "MULTICA_"
	}
	return ""
}
