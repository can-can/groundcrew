package broker

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/can-can/groundcrew/sandbox/internal/secretstore"
)

// isSecureUnlockRequest reports whether r is safe for typing a passphrase or
// recovery code: the local Unix socket, HTTPS, or loopback on the computer
// itself (localhost / 127.0.0.0/8 / ::1). Non-loopback plain HTTP (such as a
// phone on the home network) is refused so passphrases never cross the network
// in clear text.
func isSecureUnlockRequest(r *http.Request) bool {
	if r == nil || isLocalAdmin(r) || isHTTPS(r) {
		return true
	}
	raw := strings.TrimSpace(r.Host)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n/@\\?#") {
		return false
	}
	host, _, err := net.SplitHostPort(raw)
	if err != nil {
		host = strings.TrimPrefix(strings.TrimSuffix(raw, "]"), "[")
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

const insecureUnlockMsg = "This address has no encryption (http). Open the portal on the computer that runs Groundcrew, or run groundcrew unlock in its terminal."

// lockRoutes registers the unlock, passphrase, recovery, empty-store, and
// local-only key rotation APIs on mux.
func (a *Admin) lockRoutes(mux *http.ServeMux, auth func(http.HandlerFunc) http.HandlerFunc) {
	if a.Lock == nil {
		return
	}
	readBody := func(w http.ResponseWriter, r *http.Request, dst any) bool {
		if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(dst); err != nil {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return false
		}
		return true
	}
	requireLocal := func(w http.ResponseWriter, r *http.Request) bool {
		if !isLocalAdmin(r) {
			adminFail(w, http.StatusForbidden, "This action is only allowed from the computer that runs Groundcrew.")
			return false
		}
		return true
	}
	requireSecure := func(w http.ResponseWriter, r *http.Request) bool {
		if !isSecureUnlockRequest(r) {
			adminFail(w, http.StatusForbidden, insecureUnlockMsg)
			return false
		}
		return true
	}
	replyUnlockErr := func(w http.ResponseWriter, err error) {
		var cool *UnlockCooldownError
		var wrong *UnlockWrongError
		switch {
		case errors.As(err, &cool):
			s := cool.Seconds()
			w.Header().Set("Retry-After", strconv.Itoa(s))
			adminReply(w, http.StatusTooManyRequests, map[string]any{
				"error":               cool.Error(),
				"retry_after_seconds": s,
			})
		case errors.As(err, &wrong):
			adminReply(w, http.StatusUnauthorized, map[string]any{
				"error":         wrong.Error(),
				"attempts_left": wrong.AttemptsLeft,
			})
		case errors.Is(err, ErrBadRecoveryCode), errors.Is(err, ErrPassphraseShort):
			adminFail(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, ErrNoPassphrase), errors.Is(err, ErrNoRecoveryCode), errors.Is(err, ErrAlreadyUnlocked), errors.Is(err, ErrStoreLocked):
			adminFail(w, http.StatusConflict, err.Error())
		default:
			adminFail(w, http.StatusInternalServerError, err.Error())
		}
	}

	mux.HandleFunc("GET /api/unlock/status", auth(func(w http.ResponseWriter, r *http.Request) {
		adminReply(w, http.StatusOK, a.lockView(r))
	}))

	// Local-only: host unlock service delivers the 64-hex master key.
	mux.HandleFunc("POST /api/unlock", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireLocal(w, r) {
			return
		}
		var in struct {
			Key    string `json:"key"`
			Source string `json:"source"`
			Init   bool   `json:"init"`
		}
		if !readBody(w, r, &in) {
			return
		}
		rawKey, err := secretstore.ParseKeyHex(in.Key)
		if err != nil {
			adminFail(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := a.Lock.UnlockWithKey(rawKey, in.Source, in.Init); err != nil {
			if errors.Is(err, ErrAlreadyUnlocked) {
				adminFail(w, http.StatusConflict, err.Error())
				return
			}
			adminFail(w, http.StatusUnauthorized, "This key does not open the secret store.")
			return
		}
		adminReply(w, http.StatusOK, map[string]any{"ok": true, "mode": a.Lock.Mode()})
	}))

	// Local-only: host unlock service reports keychain/TPM status.
	mux.HandleFunc("POST /api/unlock/host-status", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireLocal(w, r) {
			return
		}
		var in struct {
			Error  string `json:"error"`
			Detail string `json:"detail"`
		}
		if !readBody(w, r, &in) {
			return
		}
		a.Lock.ReportHostStatus(in.Error, in.Detail)
		w.WriteHeader(http.StatusNoContent)
	}))

	// Portal/CLI: unlock with passphrase (requires secure channel).
	mux.HandleFunc("POST /api/unlock/passphrase", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireSecure(w, r) {
			return
		}
		var in struct {
			Passphrase string `json:"passphrase"`
		}
		if !readBody(w, r, &in) {
			return
		}
		if err := a.Lock.UnlockWithPassphrase(in.Passphrase); err != nil {
			replyUnlockErr(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]any{"ok": true})
	}))

	// Portal/CLI: first-time passphrase setup or migration from on_disk/ephemeral.
	mux.HandleFunc("POST /api/unlock/passphrase/setup", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireSecure(w, r) {
			return
		}
		var in struct {
			Passphrase string `json:"passphrase"`
		}
		if !readBody(w, r, &in) {
			return
		}
		if err := a.Lock.SetupPassphrase(in.Passphrase); err != nil {
			replyUnlockErr(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]any{"ok": true, "mode": KeyModePassphrase})
	}))

	// Portal/CLI: unlock with recovery code (requires secure channel).
	// return_key is honored ONLY on the local Unix socket so `groundcrew unlock --recovery`
	// can save the recovered key into a new computer's keychain/TPM.
	mux.HandleFunc("POST /api/unlock/recovery", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireSecure(w, r) {
			return
		}
		var in struct {
			Code      string `json:"code"`
			ReturnKey bool   `json:"return_key"`
		}
		if !readBody(w, r, &in) {
			return
		}
		k, err := a.Lock.UnlockWithRecoveryCode(in.Code)
		if err != nil {
			replyUnlockErr(w, err)
			return
		}
		resp := map[string]any{"ok": true}
		if in.ReturnKey && isLocalAdmin(r) {
			resp["key"] = secretstore.FormatKeyHex(k)
		}
		adminReply(w, http.StatusOK, resp)
	}))

	// Portal/CLI: generate a new one-time recovery code (unlocked, secure channel).
	mux.HandleFunc("POST /api/unlock/recovery/make", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireSecure(w, r) {
			return
		}
		code, at, err := a.Lock.MakeRecoveryCode()
		if err != nil {
			replyUnlockErr(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]any{"code": code, "created_at": at})
	}))

	mux.HandleFunc("POST /api/unlock/recovery/dismiss", auth(func(w http.ResponseWriter, _ *http.Request) {
		a.Lock.DismissRecoveryRemind()
		w.WriteHeader(http.StatusNoContent)
	}))

	// Portal/CLI: empty the secret store when the key and recovery code are lost.
	mux.HandleFunc("POST /api/unlock/empty", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireSecure(w, r) {
			return
		}
		var in struct {
			Confirm bool `json:"confirm"`
		}
		if !readBody(w, r, &in) || !in.Confirm {
			adminFail(w, http.StatusBadRequest, "Confirmation is required to empty the secret store.")
			return
		}
		if err := a.Lock.EmptyStore(); err != nil {
			replyUnlockErr(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]any{"ok": true})
	}))

	// Local-only: master key rotation (Step 4 of upgrade / unlock --setup).
	mux.HandleFunc("POST /api/unlock/rotate/begin", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireLocal(w, r) {
			return
		}
		var in struct {
			Key    string `json:"key"`
			Source string `json:"source"`
		}
		if !readBody(w, r, &in) {
			return
		}
		newKey, err := secretstore.ParseKeyHex(in.Key)
		if err != nil {
			adminFail(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := a.Lock.BeginRotation(newKey, in.Source); err != nil {
			log.Printf("lock: rotate begin: %v", err)
			replyUnlockErr(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /api/unlock/rotate/commit", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireLocal(w, r) {
			return
		}
		var in struct {
			Source string `json:"source"`
		}
		if !readBody(w, r, &in) {
			return
		}
		if err := a.Lock.CommitRotation(in.Source); err != nil {
			log.Printf("lock: rotate commit: %v", err)
			replyUnlockErr(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]any{"ok": true, "mode": a.Lock.Mode()})
	}))

	mux.HandleFunc("POST /api/unlock/rotate/abort", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireLocal(w, r) {
			return
		}
		if err := a.Lock.AbortRotation(); err != nil {
			adminFail(w, http.StatusInternalServerError, err.Error())
			return
		}
		adminReply(w, http.StatusOK, map[string]any{"ok": true})
	}))

	// Local-only: the unlock service saves the key of the open store on this computer.
	mux.HandleFunc("GET /api/unlock/key", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireLocal(w, r) {
			return
		}
		k, err := a.Lock.HostKey()
		if err != nil {
			adminFail(w, http.StatusConflict, err.Error())
			return
		}
		adminReply(w, http.StatusOK, map[string]string{"key": k})
	}))

	// Local-only: the key for the rotation of OpenConnector. The store keeps it first.
	mux.HandleFunc("POST /api/unlock/connector-key/next", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireLocal(w, r) {
			return
		}
		k, err := a.Lock.NextConnectorKey()
		if err != nil {
			replyUnlockErr(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]string{"key": k})
	}))

	// Local-only: OpenConnector encryption key get/set for key rotation.
	mux.HandleFunc("GET /api/unlock/connector-key", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireLocal(w, r) {
			return
		}
		k, err := a.Lock.ConnectorKey()
		if err != nil {
			replyUnlockErr(w, err)
			return
		}
		adminReply(w, http.StatusOK, map[string]string{"key": k})
	}))

	mux.HandleFunc("POST /api/unlock/connector-key", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireLocal(w, r) {
			return
		}
		var in struct {
			Key string `json:"key"`
		}
		if !readBody(w, r, &in) {
			return
		}
		if err := a.Lock.SetConnectorKey(in.Key); err != nil {
			adminFail(w, http.StatusBadRequest, err.Error())
			return
		}
		adminReply(w, http.StatusOK, map[string]any{"ok": true})
	}))

	// Local-only: verify all secrets, import hand files, drop old plain files (Step 5).
	mux.HandleFunc("POST /api/unlock/finalize", auth(func(w http.ResponseWriter, r *http.Request) {
		if !requireLocal(w, r) {
			return
		}
		res, err := a.Lock.Finalize()
		if err != nil {
			log.Printf("lock: finalize: %v", err)
			replyUnlockErr(w, err)
			return
		}
		adminReply(w, http.StatusOK, res)
	}))
}
