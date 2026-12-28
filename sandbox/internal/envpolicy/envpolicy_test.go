package envpolicy

import "testing"

func TestDenied(t *testing.T) {
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "TMP", "TEMP", "USER", "SHELL", "PWD", "OLDPWD", "HOSTNAME",
		"LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "BASH_ENV", "ENV", "EXECD_ACCESS_TOKEN", "BROKER_URL",
		"GC_TOKEN_FILE", "MULTICA_SERVER_URL", "MULTICA_CLAUDE_PATH", "MULTICA_WORKSPACES_ROOT", "MULTICA_DAEMON_PORT",
		"MULTICA_DAEMON_DEVICE_NAME", "CLAUDE_CODE_OAUTH_TOKEN", "GH_TOKEN", "DISABLE_TELEMETRY", "DO_NOT_TRACK",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "DISABLE_ERROR_REPORTING", "DISABLE_AUTOUPDATER", "DISABLE_UPDATES",
		"GH_TELEMETRY", "NPM_CONFIG_UPDATE_NOTIFIER", "MULTICA_TASK_ENV_FILE", "POSTHOG_API_KEY", "GOOGLE_ANALYTICS_ID", "ANALYTICS_DISABLED", "NEXT_TELEMETRY_DISABLED"} {
		if !Denied(k) {
			t.Errorf("%s not denied", k)
		}
	}
	for _, k := range []string{"MULTICA_TOKEN", "MULTICA_TASK_ID", "MULTICA_AGENT_ID", "CLAUDE_CONFIG_DIR", "MY_API_BASE", "NODE_OPTIONS", "ANTHROPIC_MODEL"} {
		if Denied(k) {
			t.Errorf("%s denied", k)
		}
	}
}

func TestValidName(t *testing.T) {
	for k, want := range map[string]bool{"A": true, "_x1": true, "1A": false, "A-B": false, "A B": false, "": false} {
		if ValidName(k) != want {
			t.Errorf("%q", k)
		}
	}
}

func TestTelemetryOffHasAgyGrok(t *testing.T) {
	want := map[string]string{
		"GROK_TELEMETRY_ENABLED": "0", "GROK_TELEMETRY_MIXPANEL_ENABLED": "0", "GROK_TELEMETRY_TRACE_UPLOAD": "0",
		"GROK_ERROR_REPORTING": "0", "GROK_FEEDBACK_ENABLED": "0", "GROK_DISABLE_AUTOUPDATER": "1",
		"GROK_AUTO_UPDATE": "0", "GROK_DISABLE_EXPERIMENTS": "1", "AGY_CLI_DISABLE_AUTO_UPDATE": "1",
	}
	for k, v := range want {
		if got, ok := TelemetryOff[k]; !ok || got != v {
			t.Fatalf("%s=%q", k, got)
		}
	}
	for _, k := range []string{"MULTICA_ANTIGRAVITY_PATH", "MULTICA_GROK_PATH", "GROK_AUTH_PATH", "GROK_HOME"} {
		if !Denied(k) {
			t.Fatalf("%s must be denied", k)
		}
	}
}

// Multica 0.17.1: the daemon writes a gh wrapper in its own work folder and
// names it in these keys. The wrapper is not in the sandbox, so an agent that
// obeys MULTICA_GH_PATH gets "No such file or directory".
func TestDaemonGHWrapperDenied(t *testing.T) {
	for _, k := range []string{"MULTICA_GH_PATH", "MULTICA_GH_PROXY", "MULTICA_REAL_GH_PATH", "MULTICA_GH_REAL_BIN"} {
		if !Denied(k) {
			t.Errorf("%s not denied", k)
		}
	}
	if Denied("MULTICA_CLI_PATH") {
		t.Error("MULTICA_CLI_PATH denied")
	}
}
