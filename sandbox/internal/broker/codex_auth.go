package broker

// codexAuthSecret is the auth.json of a `codex login`, in the secrets dir.
const codexAuthSecret = "codex_auth.json"

const (
	codexDir        = sandboxHome + "/.codex"
	codexAuthPath   = codexDir + "/auth.json"
	codexMarkerPath = codexDir + "/.gc-auth.sha256"
)

// Codex in the sandbox of an agent must not renew its login: this is only for
// the sandbox of a renewal (renew.go). The env sends a renewal to a closed
// local port. Codex then goes on with its access token.
const (
	codexRefreshURLEnv = "CODEX_REFRESH_TOKEN_URL_OVERRIDE"
	codexRefreshURLOff = "http://127.0.0.1:9/"
)
