package broker

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
)

// execd access-token hardening. All of it lives here so Task 8 can verify
// it against the real server in one place.
//
// The sandbox gets EXECD_ACCESS_TOKEN in the execd verifier form
// "sha256:<hex>" (execd pkg/web/router.go parseEnvAccessTokenVerifier), so a
// process in the sandbox that reads the env sees only the hash. The raw token
// is sent as X-EXECD-ACCESS-TOKEN on every execd call.
//
// Docker keeps the metadata on the disk, so it has no token: only a random number
// (MetaExecdNonce). The token is made from this number and a key of the secret store
// (LockService.ControlKey). An older version kept the raw token in MetaExecdToken.
const (
	execdTokenEnv    = "EXECD_ACCESS_TOKEN"
	execdTokenHeader = "X-EXECD-ACCESS-TOKEN"
	MetaExecdToken   = "gc.execd_token"
	MetaExecdNonce   = "gc.execd_nonce" // <32 hex characters>-<controlID>
)

// newExecdToken returns 32 random hex chars (a valid metadata label value).
func newExecdToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func execdVerifier(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func execdHeader(token string) http.Header {
	h := http.Header{}
	if token != "" {
		h.Set(execdTokenHeader, token)
	}
	return h
}
