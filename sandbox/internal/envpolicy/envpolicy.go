// Package envpolicy decides which env keys of the daemon child go into the
// sandbox. claude-shim and sandbox-broker use the same rules, so the broker
// drops a denied key even if a shim sends it.
package envpolicy

import (
	"regexp"
	"strings"
)

// TelemetryOff are the telemetry-off values of sandbox.Dockerfile,
// sandbox.Dockerfile and docker-compose.telemetry-off.yml. The request env
// cannot change them: the shim and the broker drop them from the request,
// and the broker writes these values.
var TelemetryOff = map[string]string{
	"DO_NOT_TRACK":                                         "1",
	"DISABLE_TELEMETRY":                                    "1",
	"DISABLE_ERROR_REPORTING":                              "1",
	"DISABLE_AUTOUPDATER":                                  "1",
	"DISABLE_UPDATES":                                      "1",
	"DISABLE_FEEDBACK_COMMAND":                             "1",
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":             "1",
	"CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY":                  "1",
	"CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL": "1",
	"GH_TELEMETRY":                                         "false",
	"GH_NO_UPDATE_NOTIFIER":                                "1",
	"GH_NO_EXTENSION_UPDATE_NOTIFIER":                      "1",
	"NPM_CONFIG_UPDATE_NOTIFIER":                           "false",
	"NPM_CONFIG_FUND":                                      "false",
	"NPM_CONFIG_AUDIT":                                     "false",
	// Grok and Antigravity (sandbox.Dockerfile)
	"GROK_TELEMETRY_ENABLED":          "0",
	"GROK_TELEMETRY_MIXPANEL_ENABLED": "0",
	"GROK_TELEMETRY_TRACE_UPLOAD":     "0",
	"GROK_ERROR_REPORTING":            "0",
	"GROK_FEEDBACK_ENABLED":           "0",
	"GROK_DISABLE_AUTOUPDATER":        "1",
	"GROK_AUTO_UPDATE":                "0",
	"GROK_DISABLE_EXPERIMENTS":        "1",
	"AGY_CLI_DISABLE_AUTO_UPDATE":     "1",
	// docker-compose.telemetry-off.yml
	"ANALYTICS_DISABLED":      "true",
	"POSTHOG_API_KEY":         "",
	"GOOGLE_ANALYTICS_ID":     "",
	"NEXT_TELEMETRY_DISABLED": "1",
}

// denied are exact keys that never go into the sandbox: paths and identity
// of the agent container, shim and broker settings, and keys the broker sets.
var denied = map[string]bool{
	"PATH": true, "HOME": true, "TMPDIR": true, "TMP": true, "TEMP": true,
	"USER": true, "SHELL": true, "PWD": true, "OLDPWD": true, "HOSTNAME": true,
	"BASH_ENV": true, "ENV": true,
	"EXECD_ACCESS_TOKEN": true,
	"BROKER_URL":         true, "GC_TOKEN_FILE": true,
	"MULTICA_SERVER_URL": true, "MULTICA_CLAUDE_PATH": true, "MULTICA_WORKSPACES_ROOT": true,
	// The warm-pool overlay file is in the agent /tmp (the shim refuses such a run).
	"MULTICA_TASK_ENV_FILE": true,
	// The gh wrapper of the daemon (Multica 0.17.1). It is a file of the agent
	// container; the sandbox has its own gh, with the token from the broker.
	"MULTICA_GH_PATH": true, "MULTICA_GH_PROXY": true,
	"MULTICA_REAL_GH_PATH": true, "MULTICA_GH_REAL_BIN": true,
	// Set by the broker from its secret files.
	"CLAUDE_CODE_OAUTH_TOKEN": true, "GH_TOKEN": true,
	// Binary paths and auth files of the agy and grok CLIs.
	"MULTICA_ANTIGRAVITY_PATH": true, "MULTICA_GROK_PATH": true,
	"GROK_AUTH_PATH": true, "GROK_HOME": true,
}

var deniedPrefixes = []string{"LD_", "DYLD_", "MULTICA_DAEMON_"}

var nameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidName reports a shell-safe env name.
func ValidName(k string) bool { return nameRe.MatchString(k) }

// Denied reports a key that must not go into the sandbox from the request.
func Denied(k string) bool {
	if denied[k] {
		return true
	}
	if _, ok := TelemetryOff[k]; ok {
		return true
	}
	for _, p := range deniedPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}
