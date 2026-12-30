package broker

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/can-can/groundcrew/sandbox/internal/filestore"
	"github.com/can-can/groundcrew/sandbox/internal/safetext"
)

const (
	passkeyMax         = 20
	passkeyCeremonyTTL = 5 * time.Minute
	passkeyCeremonyMax = 20
)

// PasskeyStore keeps WebAuthn public keys for portal sign-in. Only public keys,
// credential metadata and random user handles are stored — never private keys.
type PasskeyStore struct {
	File string // "": kept only in memory
	Now  func() time.Time

	mu     sync.Mutex
	loaded bool
	st     passkeyFile
}

type passkeyFile struct {
	UserHandles map[string][]byte `json:"user_handles,omitempty"` // rpID -> 32 random bytes
	Passkeys    []savedPasskey    `json:"passkeys"`
}

type savedPasskey struct {
	ID         string              `json:"id"`
	Name       string              `json:"name"`
	RPID       string              `json:"rp_id"`
	Added      time.Time           `json:"added"`
	LastUse    time.Time           `json:"last_use,omitzero"`
	Credential webauthn.Credential `json:"credential"`
}

// PasskeyView is one passkey in Settings -> Browsers.
type PasskeyView struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	RPID    string     `json:"rp_id"`
	Added   time.Time  `json:"added"`
	LastUse *time.Time `json:"last_use,omitempty"`
}

type passkeyUser struct {
	id    []byte
	rpID  string
	creds []webauthn.Credential
}

func (u passkeyUser) WebAuthnID() []byte                         { return u.id }
func (u passkeyUser) WebAuthnName() string                       { return "owner@" + u.rpID }
func (u passkeyUser) WebAuthnDisplayName() string                { return "Groundcrew owner" }
func (u passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

func (p *PasskeyStore) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// load reads the file once. p.mu is held.
func (p *PasskeyStore) load() {
	if p.loaded {
		return
	}
	p.loaded = true
	if p.File != "" {
		b, err := os.ReadFile(p.File)
		switch {
		case err == nil:
			if err := json.Unmarshal(b, &p.st); err != nil {
				p.st = passkeyFile{}
				setAside(p.File, err, log.Printf)
			}
		case !errors.Is(err, os.ErrNotExist):
			log.Printf("broker page: passkeys cannot be read: %v", err)
		}
	}
	if p.st.UserHandles == nil {
		p.st.UserHandles = map[string][]byte{}
	}
}

func (p *PasskeyStore) save() error {
	if p.File == "" {
		return nil
	}
	if p.st.Passkeys == nil {
		p.st.Passkeys = []savedPasskey{}
	}
	b, err := json.Marshal(p.st)
	if err == nil {
		err = filestore.Write(p.File, b)
	}
	if err != nil {
		log.Printf("broker page: passkeys were not saved: %v", err)
	}
	return err
}

// HasForRP tells if at least one passkey is stored for rpID.
func (p *PasskeyStore) HasForRP(rpID string) bool {
	if p == nil || rpID == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	return slices.ContainsFunc(p.st.Passkeys, func(k savedPasskey) bool { return k.RPID == rpID })
}

// List gives all passkeys, newest added first.
func (p *PasskeyStore) List() []PasskeyView {
	if p == nil {
		return []PasskeyView{}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	out := make([]PasskeyView, 0, len(p.st.Passkeys))
	for _, k := range p.st.Passkeys {
		v := PasskeyView{ID: k.ID, Name: k.Name, RPID: k.RPID, Added: k.Added}
		if !k.LastUse.IsZero() {
			t := k.LastUse
			v.LastUse = &t
		}
		out = append(out, v)
	}
	slices.SortStableFunc(out, func(a, b PasskeyView) int { return b.Added.Compare(a.Added) })
	return out
}

func (p *PasskeyStore) userForRegister(rpID string) passkeyUser {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	handle := p.st.UserHandles[rpID]
	if len(handle) == 0 {
		handle = make([]byte, 32)
		_, _ = rand.Read(handle)
		p.st.UserHandles[rpID] = handle
	}
	var creds []webauthn.Credential
	for _, k := range p.st.Passkeys {
		if k.RPID == rpID {
			creds = append(creds, k.Credential)
		}
	}
	return passkeyUser{id: slices.Clone(handle), rpID: rpID, creds: creds}
}

func (p *PasskeyStore) userForLogin(rpID string, _, userHandle []byte) (passkeyUser, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	want := p.st.UserHandles[rpID]
	if len(want) == 0 || len(userHandle) == 0 || subtle.ConstantTimeCompare(want, userHandle) != 1 {
		return passkeyUser{}, false
	}
	var creds []webauthn.Credential
	for _, k := range p.st.Passkeys {
		if k.RPID == rpID {
			creds = append(creds, k.Credential)
		}
	}
	if len(creds) == 0 {
		return passkeyUser{}, false
	}
	return passkeyUser{id: slices.Clone(want), rpID: rpID, creds: creds}, true
}

func (p *PasskeyStore) Add(rpID, name string, cred webauthn.Credential) (PasskeyView, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	if len(p.st.Passkeys) >= passkeyMax {
		return PasskeyView{}, errBusy("There are already too many passkeys. Remove one first.")
	}
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	now := p.now().UTC()
	rec := savedPasskey{
		ID:         hex.EncodeToString(id),
		Name:       safetext.Line(name, 80),
		RPID:       rpID,
		Added:      now,
		Credential: cred,
	}
	if rec.Name == "" {
		rec.Name = "Passkey"
	}
	p.st.Passkeys = append(p.st.Passkeys, rec)
	if err := p.save(); err != nil {
		return PasskeyView{}, err
	}
	return PasskeyView{ID: rec.ID, Name: rec.Name, RPID: rec.RPID, Added: rec.Added}, nil
}

// UpdateAfterLogin persists updated SignCount, CloneWarning, Flags and LastUse
// after a verified WebAuthn assertion and returns the passkey's display name.
func (p *PasskeyStore) UpdateAfterLogin(rpID string, cred *webauthn.Credential) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	now := p.now().UTC()
	for i := range p.st.Passkeys {
		k := &p.st.Passkeys[i]
		if k.RPID == rpID && subtle.ConstantTimeCompare(k.Credential.ID, cred.ID) == 1 {
			k.Credential.Authenticator.SignCount = cred.Authenticator.SignCount
			k.Credential.Authenticator.CloneWarning = cred.Authenticator.CloneWarning
			k.Credential.Flags = cred.Flags
			k.LastUse = now
			if cred.Authenticator.CloneWarning {
				log.Printf("broker page: passkey %s (%s) reported a sign-count clone warning", k.ID, rpID)
			}
			_ = p.save()
			return k.Name
		}
	}
	return "Passkey"
}

// Remove deletes one passkey by ID.
func (p *PasskeyStore) Remove(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	i := slices.IndexFunc(p.st.Passkeys, func(k savedPasskey) bool { return k.ID == id })
	if i < 0 {
		return false
	}
	p.st.Passkeys = slices.Delete(p.st.Passkeys, i, i+1)
	_ = p.save()
	return true
}

// RemoveAll deletes every passkey (called by "Sign out of all").
func (p *PasskeyStore) RemoveAll() int {
	if p == nil {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	n := len(p.st.Passkeys)
	p.st.Passkeys = nil
	p.st.UserHandles = map[string][]byte{}
	_ = p.save()
	return n
}

// passkeyOrigin checks if r is on a WebAuthn-eligible address: ONLY localhost
// (http or https) or https://<domain> (never IP addresses, never non-localhost
// http).
func passkeyOrigin(r *http.Request) (rpID, origin string, ok bool) {
	if r == nil {
		return "", "", false
	}
	origin = requestOrigin(r)
	if origin == "" {
		return "", "", false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return "", "", false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || net.ParseIP(host) != nil {
		return "", "", false
	}
	if host != "localhost" && u.Scheme != "https" {
		return "", "", false
	}
	return host, origin, true
}

func newWebAuthn(rpID, origin string) (*webauthn.WebAuthn, error) {
	requireRK := true
	return webauthn.New(&webauthn.Config{
		RPID:                  rpID,
		RPDisplayName:         "Groundcrew",
		RPOrigins:             []string{origin},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			RequireResidentKey: &requireRK,
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			UserVerification:   protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: passkeyCeremonyTTL, TimeoutUVD: passkeyCeremonyTTL},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: passkeyCeremonyTTL, TimeoutUVD: passkeyCeremonyTTL},
		},
	})
}

type ceremony struct {
	id      string
	rpID    string
	origin  string
	session *webauthn.SessionData
	expires time.Time
}

type ceremonyStore struct {
	now  func() time.Time
	mu   sync.Mutex
	list []ceremony
}

func (c *ceremonyStore) put(rpID, origin string, sess *webauthn.SessionData) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	id := base64.RawURLEncoding.EncodeToString(b)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.list = slices.DeleteFunc(c.list, func(x ceremony) bool { return !now.Before(x.expires) })
	c.list = append(c.list, ceremony{id: id, rpID: rpID, origin: origin, session: sess, expires: now.Add(passkeyCeremonyTTL)})
	if len(c.list) > passkeyCeremonyMax {
		c.list = slices.Delete(c.list, 0, len(c.list)-passkeyCeremonyMax)
	}
	return id
}

func (c *ceremonyStore) take(id, rpID, origin string) (*webauthn.SessionData, bool) {
	if id == "" {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	c.list = slices.DeleteFunc(c.list, func(x ceremony) bool { return !now.Before(x.expires) })
	for i, x := range c.list {
		if subtle.ConstantTimeCompare([]byte(x.id), []byte(id)) == 1 {
			c.list = slices.Delete(c.list, i, i+1)
			if x.rpID != rpID || x.origin != origin {
				return nil, false
			}
			return x.session, true
		}
	}
	return nil, false
}

func defaultPasskeyName(ua string) string {
	b := browserName(ua)
	if _, sys, ok := strings.Cut(b, " on "); ok {
		return "Passkey on " + sys
	}
	return "Passkey"
}

func (s *adminAPI) passkeyRoutes(mux *http.ServeMux) {
	reg := &ceremonyStore{now: s.now}
	login := &ceremonyStore{now: s.now}

	// Unauthenticated: tells the sign-in page if a passkey exists for this host.
	mux.HandleFunc("GET /api/sign-in/options", func(w http.ResponseWriter, r *http.Request) {
		rpID, _, eligible := passkeyOrigin(r)
		has := !s.open && eligible && s.passkeys().HasForRP(rpID)
		adminReply(w, http.StatusOK, map[string]bool{
			"open":             s.open,
			"passkey":          has,
			"passkey_eligible": eligible,
		})
	})

	// Register a passkey (authenticated owner only).
	mux.HandleFunc("POST /api/passkeys/register/begin", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if s.open {
			adminFail(w, http.StatusConflict, "This portal has --admin-open, so it uses no passkeys.")
			return
		}
		rpID, origin, ok := passkeyOrigin(r)
		if !ok {
			adminFail(w, http.StatusBadRequest, "Passkeys work only on localhost or an https address.")
			return
		}
		wa, err := newWebAuthn(rpID, origin)
		if err != nil {
			adminFail(w, http.StatusInternalServerError, err.Error())
			return
		}
		user := s.passkeys().userForRegister(rpID)
		var exclude []protocol.CredentialDescriptor
		for _, cred := range user.creds {
			exclude = append(exclude, cred.Descriptor())
		}
		opts := []webauthn.RegistrationOption{
			webauthn.WithRegistrationOrigin(origin),
			webauthn.WithRegistrationRelyingPartyID(rpID),
			webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		}
		if len(exclude) > 0 {
			opts = append(opts, webauthn.WithExclusions(exclude))
		}
		creation, sess, err := wa.BeginRegistration(user, opts...)
		if err != nil {
			adminFail(w, http.StatusInternalServerError, err.Error())
			return
		}
		cid := reg.put(rpID, origin, sess)
		adminReply(w, http.StatusOK, map[string]any{
			"ceremony_id": cid,
			"publicKey":   creation.Response,
		})
	}))

	mux.HandleFunc("POST /api/passkeys/register/finish", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if s.open {
			adminFail(w, http.StatusConflict, "This portal has --admin-open, so it uses no passkeys.")
			return
		}
		rpID, origin, ok := passkeyOrigin(r)
		if !ok {
			adminFail(w, http.StatusBadRequest, "Passkeys work only on localhost or an https address.")
			return
		}
		var in struct {
			CeremonyID string          `json:"ceremony_id"`
			Name       string          `json:"name"`
			Response   json.RawMessage `json:"response"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in) != nil || len(in.Response) == 0 {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return
		}
		sess, ok := reg.take(in.CeremonyID, rpID, origin)
		if !ok {
			adminFail(w, http.StatusBadRequest, "This passkey setup is too old. Try again.")
			return
		}
		wa, err := newWebAuthn(rpID, origin)
		if err != nil {
			adminFail(w, http.StatusInternalServerError, err.Error())
			return
		}
		parsed, err := protocol.ParseCredentialCreationResponseBytes(in.Response)
		if err != nil {
			adminFail(w, http.StatusBadRequest, "The passkey answer was not valid.")
			return
		}
		user := s.passkeys().userForRegister(rpID)
		cred, err := wa.CreateCredential(user, *sess, parsed)
		if err != nil {
			log.Printf("broker page: passkey registration failed: %v", err)
			adminFail(w, http.StatusBadRequest, "Could not add this passkey. Try again.")
			return
		}
		name := strings.TrimSpace(in.Name)
		if name == "" {
			name = defaultPasskeyName(r.UserAgent())
		}
		view, err := s.passkeys().Add(rpID, name, *cred)
		if err != nil {
			apiFail(w, r, err)
			return
		}
		log.Printf("broker page: added passkey %q for %s", view.Name, rpID)
		adminReply(w, http.StatusOK, map[string]any{"passkey": view})
	}))

	mux.HandleFunc("DELETE /api/passkeys/{id}", s.auth(func(w http.ResponseWriter, r *http.Request) {
		if s.open || !s.passkeys().Remove(r.PathValue("id")) {
			adminFail(w, http.StatusNotFound, "This passkey is not in the list.")
			return
		}
		log.Printf("broker page: removed a passkey")
		w.WriteHeader(http.StatusNoContent)
	}))

	// Discoverable passkey login (unauthenticated, requires X-Broker-Page: 1).
	mux.HandleFunc("POST /api/sign-in/passkey/begin", func(w http.ResponseWriter, r *http.Request) {
		if s.open {
			adminFail(w, http.StatusConflict, "This portal needs no sign-in.")
			return
		}
		rpID, origin, ok := passkeyOrigin(r)
		if !ok {
			adminFail(w, http.StatusBadRequest, "Passkeys work only on localhost or an https address.")
			return
		}
		if !s.passkeys().HasForRP(rpID) {
			adminFail(w, http.StatusNotFound, "No passkey is set up for this address.")
			return
		}
		wa, err := newWebAuthn(rpID, origin)
		if err != nil {
			adminFail(w, http.StatusInternalServerError, err.Error())
			return
		}
		assertion, sess, err := wa.BeginDiscoverableLogin(
			webauthn.WithLoginOrigin(origin),
			webauthn.WithLoginRelyingPartyID(rpID),
			webauthn.WithUserVerification(protocol.VerificationRequired),
		)
		if err != nil {
			adminFail(w, http.StatusInternalServerError, err.Error())
			return
		}
		cid := login.put(rpID, origin, sess)
		adminReply(w, http.StatusOK, map[string]any{
			"ceremony_id": cid,
			"publicKey":   assertion.Response,
		})
	})

	mux.HandleFunc("POST /api/sign-in/passkey/finish", func(w http.ResponseWriter, r *http.Request) {
		if s.open {
			adminFail(w, http.StatusConflict, "This portal needs no sign-in.")
			return
		}
		rpID, origin, ok := passkeyOrigin(r)
		if !ok {
			adminFail(w, http.StatusBadRequest, "Passkeys work only on localhost or an https address.")
			return
		}
		var in struct {
			CeremonyID string          `json:"ceremony_id"`
			Response   json.RawMessage `json:"response"`
		}
		if json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in) != nil || len(in.Response) == 0 {
			adminFail(w, http.StatusBadRequest, "bad request body")
			return
		}
		sess, ok := login.take(in.CeremonyID, rpID, origin)
		if !ok {
			adminFail(w, http.StatusUnauthorized, "This passkey sign-in is too old. Try again.")
			return
		}
		wa, err := newWebAuthn(rpID, origin)
		if err != nil {
			adminFail(w, http.StatusInternalServerError, err.Error())
			return
		}
		parsed, err := protocol.ParseCredentialRequestResponseBytes(in.Response)
		if err != nil {
			adminFail(w, http.StatusUnauthorized, "The passkey sign-in failed. Try again.")
			return
		}
		handler := func(rawID, userHandle []byte) (webauthn.User, error) {
			u, ok := s.passkeys().userForLogin(rpID, rawID, userHandle)
			if !ok {
				return nil, errors.New("unknown passkey")
			}
			return u, nil
		}
		_, cred, err := wa.ValidatePasskeyLogin(handler, *sess, parsed)
		if err != nil {
			log.Printf("broker page: passkey sign-in refused: %v", err)
			adminFail(w, http.StatusUnauthorized, "The passkey sign-in failed. Try again.")
			return
		}
		pkName := s.passkeys().UpdateAfterLogin(rpID, cred)
		s.startSessionWith(w, r, "passkey", pkName)
	})
}
