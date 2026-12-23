package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"rtmp-relay/internal/auth"
	"rtmp-relay/internal/db"
)

const (
	passkeyRPDisplayName   = "RTMP Relay"
	passkeyCeremonyTimeout = 2 * time.Minute
	passkeySessionTTL      = 3 * time.Minute
	passkeyMaxSessions     = 4096
	passkeyMaxPerUser      = 20
	passkeyMaxNameRunes    = 64
)

// errPasskeyHost is returned when the request cannot be mapped to a valid
// WebAuthn relying party ID (for example an IP-address Host header).
var errPasskeyHost = errors.New("passkeys require a domain name (use localhost or the configured PUBLIC_DOMAIN), not an IP address")

type ceremonyKind uint8

const (
	ceremonyRegister ceremonyKind = iota + 1
	ceremonyLoginHinted
	ceremonyLoginDiscoverable
)

type ceremonySession struct {
	kind    ceremonyKind
	userID  int64
	data    webauthn.SessionData
	expires time.Time
	seq     uint64
}

// ceremonyStore keeps the WebAuthn SessionData between the begin and finish
// steps of a ceremony. Sessions are opaque random IDs, single-use, short-lived
// and never derived from client-supplied data.
type ceremonyStore struct {
	mu        sync.Mutex
	entries   map[string]ceremonySession
	now       func() time.Time
	seq       uint64
	lastSweep time.Time
}

func newCeremonyStore() *ceremonyStore {
	return &ceremonyStore{entries: make(map[string]ceremonySession), now: time.Now}
}

func (s *ceremonyStore) put(sess ceremonySession) (string, bool) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", false
	}
	id := base64.RawURLEncoding.EncodeToString(raw[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.lastSweep.IsZero() || now.Sub(s.lastSweep) >= time.Second {
		s.sweepLocked(now)
		s.lastSweep = now
	}
	// Evict the oldest pending ceremonies first so a short burst cannot push
	// out sessions that are still waiting for the user to approve.
	for len(s.entries) >= passkeyMaxSessions {
		oldestKey := ""
		var oldestSeq uint64
		for k, e := range s.entries {
			if oldestKey == "" || e.seq < oldestSeq {
				oldestKey = k
				oldestSeq = e.seq
			}
		}
		if oldestKey == "" {
			break
		}
		delete(s.entries, oldestKey)
	}
	s.seq++
	sess.expires = now.Add(passkeySessionTTL)
	sess.seq = s.seq
	s.entries[id] = sess
	return id, true
}

// take removes and returns the session for id. A session is consumed by the
// first finish call regardless of whether that call succeeds.
func (s *ceremonyStore) take(id string) (ceremonySession, bool) {
	if id == "" {
		return ceremonySession{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.entries[id]
	if !ok {
		return ceremonySession{}, false
	}
	delete(s.entries, id)
	if s.now().After(sess.expires) {
		return ceremonySession{}, false
	}
	return sess, true
}

func (s *ceremonyStore) sweepLocked(now time.Time) {
	for k, sess := range s.entries {
		if now.After(sess.expires) {
			delete(s.entries, k)
		}
	}
}

// relyingPartyFor derives the WebAuthn relying party ID and expected origin.
// A configured PUBLIC_DOMAIN pins both to https://<PUBLIC_DOMAIN> so a spoofed
// Host header cannot bind ceremonies to an attacker-chosen RP ID. Without it
// the request Host and scheme are used (local development via localhost).
func (rt *Router) relyingPartyFor(r *http.Request) (rpID, origin string, err error) {
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	host := ""
	if d := strings.TrimSpace(rt.opts.PublicDomain); d != "" {
		if i := strings.Index(d, "://"); i >= 0 {
			d = d[i+3:]
		}
		if i := strings.IndexAny(d, "/?#"); i >= 0 {
			d = d[:i]
		}
		host = strings.ToLower(d)
		scheme = "https"
	} else {
		host = strings.ToLower(strings.TrimSpace(r.Host))
	}
	if host == "" || strings.HasPrefix(host, "[") || len(host) > 255 {
		return "", "", errPasskeyHost
	}
	h := host
	if hostOnly, port, splitErr := net.SplitHostPort(h); splitErr == nil {
		// net.SplitHostPort does not validate the port; reject non-numeric or
		// out-of-range ports so arbitrary Host strings cannot reach the cache.
		if n, perr := strconv.Atoi(port); perr != nil || n < 1 || n > 65535 {
			return "", "", errPasskeyHost
		}
		h = hostOnly
	} else if strings.Contains(h, ":") {
		return "", "", errPasskeyHost
	}
	if h == "" || len(h) > 253 || net.ParseIP(h) != nil {
		return "", "", errPasskeyHost
	}
	return h, scheme + "://" + host, nil
}

// webauthnFor returns a cached WebAuthn relying party for this request.
func (rt *Router) webauthnFor(r *http.Request) (*webauthn.WebAuthn, string, error) {
	rpID, origin, err := rt.relyingPartyFor(r)
	if err != nil {
		return nil, "", err
	}
	key := rpID + "|" + origin
	rt.webauthnMu.Lock()
	defer rt.webauthnMu.Unlock()
	if rt.webauthns == nil {
		rt.webauthns = make(map[string]*webauthn.WebAuthn)
	}
	if wa := rt.webauthns[key]; wa != nil {
		return wa, rpID, nil
	}
	// Bound the cache: with PUBLIC_DOMAIN unset the key is derived from the
	// request Host, so an attacker could otherwise grow this map without limit.
	if len(rt.webauthns) >= 64 {
		rt.webauthns = make(map[string]*webauthn.WebAuthn)
	}
	timeout := webauthn.TimeoutConfig{Enforce: true, Timeout: passkeyCeremonyTimeout, TimeoutUVD: passkeyCeremonyTimeout}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:          rpID,
		RPDisplayName: passkeyRPDisplayName,
		RPOrigins:     []string{origin},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			UserVerification: protocol.VerificationPreferred,
		},
		Timeouts: webauthn.TimeoutsConfig{Login: timeout, Registration: timeout},
	})
	if err != nil {
		return nil, "", fmt.Errorf("webauthn config: %w", err)
	}
	rt.webauthns[key] = wa
	return wa, rpID, nil
}

// webauthnUser adapts a db.User and a set of passkeys to webauthn.User.
type webauthnUser struct {
	user   *db.User
	handle []byte
	creds  []webauthn.Credential
}

func (u *webauthnUser) WebAuthnID() []byte                         { return u.handle }
func (u *webauthnUser) WebAuthnName() string                       { return u.user.Username }
func (u *webauthnUser) WebAuthnDisplayName() string                { return u.user.Username }
func (u *webauthnUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

// passkeyUserHandle returns the stable, opaque WebAuthn user handle for a user
// under one relying party ID. It is derived instead of stored so every
// credential of the user shares the same handle and the handle cannot be
// correlated across relying parties.
func passkeyUserHandle(rpID string, userID int64) []byte {
	sum := sha256.Sum256([]byte(fmt.Sprintf("rtmp-relay:webauthn-user:%s:%d", rpID, userID)))
	return sum[:32]
}

func (rt *Router) loadWebAuthnUser(ctx context.Context, u *db.User, rpID string) (*webauthnUser, error) {
	rows, err := rt.db.ListPasskeysByUserRP(ctx, u.ID, rpID)
	if err != nil {
		return nil, err
	}
	wu := &webauthnUser{user: u, handle: passkeyUserHandle(rpID, u.ID)}
	for i := range rows {
		cred, err := passkeyToCredential(&rows[i])
		if err != nil {
			return nil, fmt.Errorf("decode passkey %d: %w", rows[i].ID, err)
		}
		wu.creds = append(wu.creds, cred)
	}
	return wu, nil
}

// passkeyToCredential rebuilds the library credential record from a DB row.
func passkeyToCredential(p *db.Passkey) (webauthn.Credential, error) {
	cred := webauthn.Credential{
		ID:                p.CredentialID,
		PublicKey:         p.PublicKey,
		AttestationType:   p.AttestationType,
		AttestationFormat: p.AttestationFormat,
		Flags:             webauthn.NewCredentialFlags(protocol.AuthenticatorFlags(p.Flags)),
		Authenticator: webauthn.Authenticator{
			AAGUID:       p.AAGUID,
			SignCount:    p.SignCount,
			CloneWarning: p.CloneWarning,
			Attachment:   protocol.AuthenticatorAttachment(p.Attachment),
		},
	}
	for _, t := range p.Transports {
		cred.Transport = append(cred.Transport, protocol.AuthenticatorTransport(t))
	}
	if len(p.AttestationJSON) > 0 {
		if err := json.Unmarshal(p.AttestationJSON, &cred.Attestation); err != nil {
			return cred, err
		}
	}
	if len(p.ExtensionsJSON) > 0 {
		if err := json.Unmarshal(p.ExtensionsJSON, &cred.Extensions); err != nil {
			return cred, err
		}
	}
	return cred, nil
}

// credentialToPasskey converts a freshly registered credential into a DB row.
func credentialToPasskey(userID int64, rpID, name string, cred *webauthn.Credential) (*db.Passkey, error) {
	attJSON, err := json.Marshal(cred.Attestation)
	if err != nil {
		return nil, err
	}
	extJSON, err := json.Marshal(cred.Extensions)
	if err != nil {
		return nil, err
	}
	transports := make([]string, 0, len(cred.Transport))
	for _, t := range cred.Transport {
		transports = append(transports, string(t))
	}
	return &db.Passkey{
		UserID:            userID,
		RPID:              rpID,
		CredentialID:      cred.ID,
		PublicKey:         cred.PublicKey,
		AttestationType:   cred.AttestationType,
		AttestationFormat: cred.AttestationFormat,
		AttestationJSON:   attJSON,
		AAGUID:            cred.Authenticator.AAGUID,
		SignCount:         cred.Authenticator.SignCount,
		CloneWarning:      cred.Authenticator.CloneWarning,
		Attachment:        string(cred.Authenticator.Attachment),
		Flags:             uint8(cred.Flags.ProtocolValue()),
		Transports:        transports,
		ExtensionsJSON:    extJSON,
		Name:              name,
	}, nil
}

// PasskeyView is the API representation of a passkey; it never includes key
// material or attestation data.
type PasskeyView struct {
	ID             int64      `json:"id"`
	Name           string     `json:"name"`
	CreatedAt      time.Time  `json:"created_at"`
	LastUsedAt     *time.Time `json:"last_used_at"`
	BackupEligible bool       `json:"backup_eligible"`
	BackupState    bool       `json:"backup_state"`
	Transports     []string   `json:"transports"`
	Attachment     string     `json:"attachment"`
}

func passkeyView(p *db.Passkey) PasskeyView {
	flags := webauthn.NewCredentialFlags(protocol.AuthenticatorFlags(p.Flags))
	transports := p.Transports
	if transports == nil {
		transports = []string{}
	}
	var last *time.Time
	if p.LastUsedAt != nil {
		t := p.LastUsedAt.UTC()
		last = &t
	}
	return PasskeyView{
		ID:             p.ID,
		Name:           p.Name,
		CreatedAt:      p.CreatedAt.UTC(),
		LastUsedAt:     last,
		BackupEligible: flags.BackupEligible,
		BackupState:    flags.BackupState,
		Transports:     transports,
		Attachment:     p.Attachment,
	}
}

func normalizePasskeyName(raw string) (string, string) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "Passkey", ""
	}
	if !utf8.ValidString(name) {
		return "", "name must be valid UTF-8"
	}
	if utf8.RuneCountInString(name) > passkeyMaxNameRunes {
		return "", "name must be at most 64 characters"
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", "name contains invalid characters"
		}
	}
	return name, ""
}

type passkeyCreationResponse struct {
	SessionID string                                      `json:"session_id"`
	PublicKey protocol.PublicKeyCredentialCreationOptions `json:"publicKey"`
	Mediation protocol.CredentialMediationRequirement     `json:"mediation,omitempty"`
}

type passkeyAssertionResponse struct {
	SessionID string                                     `json:"session_id"`
	PublicKey protocol.PublicKeyCredentialRequestOptions `json:"publicKey"`
	Mediation protocol.CredentialMediationRequirement    `json:"mediation,omitempty"`
}

// passkeyRP resolves the relying party for the request or writes an error.
func (rt *Router) passkeyRP(w http.ResponseWriter, r *http.Request) (*webauthn.WebAuthn, string, bool) {
	wa, rpID, err := rt.webauthnFor(r)
	if err != nil {
		if errors.Is(err, errPasskeyHost) {
			writeErr(w, http.StatusBadRequest, errPasskeyHost.Error())
			return nil, "", false
		}
		log.Printf("api: passkey relying party unavailable: %v", err)
		writeErr(w, http.StatusBadRequest, "passkeys are not available for this host")
		return nil, "", false
	}
	return wa, rpID, true
}

func (rt *Router) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	if msg := requireSameOrigin(r, true); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	caller := auth.UserFromContext(r.Context())
	var req struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Password == "" {
		writeErr(w, http.StatusBadRequest, "password is required")
		return
	}
	wa, rpID, ok := rt.passkeyRP(w, r)
	if !ok {
		return
	}
	ipKey := "ip:" + clientIP(r)
	userKey := "user:" + strings.ToLower(caller.Username)
	if blocked, until := rt.logins.blocked(ipKey); blocked {
		writeRateLimited(w, until)
		return
	}
	if blocked, until := rt.logins.blocked(userKey); blocked {
		writeRateLimited(w, until)
		return
	}
	passwordOK := false
	if len(req.Password) <= 72 {
		if !rt.acquireBcrypt(r.Context()) {
			writeErr(w, http.StatusServiceUnavailable, "server busy, try again")
			return
		}
		passwordOK = auth.CheckPassword(caller.PasswordHash, req.Password)
		rt.releaseBcrypt()
	}
	if !passwordOK {
		rt.logins.fail(ipKey)
		rt.logins.fail(userKey)
		writeErr(w, http.StatusForbidden, "invalid password")
		return
	}
	rt.logins.succeed(userKey)

	count, err := rt.db.CountPasskeysByUser(r.Context(), caller.ID)
	if err != nil {
		log.Printf("api: count passkeys: %v", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if count >= passkeyMaxPerUser {
		writeErr(w, http.StatusConflict, "maximum number of passkeys reached")
		return
	}
	wu, err := rt.loadWebAuthnUser(r.Context(), caller, rpID)
	if err != nil {
		log.Printf("api: load passkeys for user %d: %v", caller.ID, err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	creation, session, err := wa.BeginRegistration(wu,
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		webauthn.WithExclusions(webauthn.Credentials(wu.WebAuthnCredentials()).CredentialDescriptors()),
		webauthn.WithExtensions(webauthn.WithExtensionCredProps()),
	)
	if err != nil {
		log.Printf("api: begin passkey registration for user %d: %v", caller.ID, err)
		writeErr(w, http.StatusInternalServerError, "failed to start passkey registration")
		return
	}
	id, ok := rt.ceremonies.put(ceremonySession{kind: ceremonyRegister, userID: caller.ID, data: *session})
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, "server busy, try again")
		return
	}
	writeJSON(w, http.StatusOK, passkeyCreationResponse{SessionID: id, PublicKey: creation.Response, Mediation: creation.Mediation})
}

func (rt *Router) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	if msg := requireSameOrigin(r, true); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	caller := auth.UserFromContext(r.Context())
	var req struct {
		SessionID  string          `json:"session_id"`
		Name       string          `json:"name"`
		Credential json.RawMessage `json:"credential"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.SessionID == "" || len(req.Credential) == 0 {
		writeErr(w, http.StatusBadRequest, "session_id and credential are required")
		return
	}
	name, nameErr := normalizePasskeyName(req.Name)
	if nameErr != "" {
		writeErr(w, http.StatusBadRequest, nameErr)
		return
	}
	wa, rpID, ok := rt.passkeyRP(w, r)
	if !ok {
		return
	}
	sess, ok := rt.ceremonies.take(req.SessionID)
	if !ok || sess.kind != ceremonyRegister || sess.userID != caller.ID {
		writeErr(w, http.StatusBadRequest, "passkey registration session expired or invalid")
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(req.Credential)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid passkey credential")
		return
	}
	wu, err := rt.loadWebAuthnUser(r.Context(), caller, rpID)
	if err != nil {
		log.Printf("api: load passkeys for user %d: %v", caller.ID, err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	cred, err := wa.CreateCredential(wu, sess.data, parsed)
	if err != nil {
		log.Printf("api: passkey registration verification failed for user %d: %v", caller.ID, err)
		writeErr(w, http.StatusBadRequest, "passkey registration failed")
		return
	}
	row, err := credentialToPasskey(caller.ID, rpID, name, cred)
	if err != nil {
		log.Printf("api: encode passkey: %v", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	saved, err := rt.db.CreatePasskeyLimited(r.Context(), row, passkeyMaxPerUser)
	if err != nil {
		if errors.Is(err, db.ErrConflict) {
			writeErr(w, http.StatusConflict, "this passkey is already registered")
			return
		}
		if errors.Is(err, db.ErrLimit) {
			writeErr(w, http.StatusConflict, "maximum number of passkeys reached")
			return
		}
		log.Printf("api: save passkey: %v", err)
		writeErr(w, http.StatusInternalServerError, "failed to save passkey")
		return
	}
	log.Printf("api: passkey %d registered for user %d (%q)", saved.ID, caller.ID, saved.Name)
	auditSetTarget(r, saved.ID, saved.Name)
	writeJSON(w, http.StatusCreated, map[string]any{"passkey": passkeyView(saved)})
}

func (rt *Router) handleListPasskeys(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	rows, err := rt.db.ListPasskeysByUser(r.Context(), caller.ID)
	if err != nil {
		log.Printf("api: list passkeys: %v", err)
		writeErr(w, http.StatusInternalServerError, "failed to list passkeys")
		return
	}
	views := make([]PasskeyView, 0, len(rows))
	for i := range rows {
		views = append(views, passkeyView(&rows[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"passkeys": views})
}

func (rt *Router) handleDeletePasskey(w http.ResponseWriter, r *http.Request) {
	caller := auth.UserFromContext(r.Context())
	id, ok := parseIDParam(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "invalid passkey id")
		return
	}
	if p, perr := rt.db.GetPasskeyByID(r.Context(), id); perr == nil && p.UserID == caller.ID {
		auditSetTarget(r, p.ID, p.Name)
	}
	if err := rt.db.DeletePasskey(r.Context(), id, caller.ID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "passkey not found")
			return
		}
		log.Printf("api: delete passkey: %v", err)
		writeErr(w, http.StatusInternalServerError, "failed to delete passkey")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (rt *Router) handlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if msg := requireSameOrigin(r, true); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	var req struct {
		Username string `json:"username"`
	}
	if err := decodeOptionalJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ipKey := "ip:" + clientIP(r)
	if blocked, until := rt.logins.blocked(ipKey); blocked {
		writeRateLimited(w, until)
		return
	}
	// Every begin allocates a short-lived ceremony session; throttle anonymous
	// calls per IP so the shared store cannot be flooded to evict pending
	// sessions of other users.
	if ok, until := rt.pkBegins.allow(ipKey); !ok {
		writeRateLimited(w, until)
		return
	}
	wa, rpID, ok := rt.passkeyRP(w, r)
	if !ok {
		return
	}
	var (
		assertion *protocol.CredentialAssertion
		session   *webauthn.SessionData
		kind      = ceremonyLoginDiscoverable
		hintUser  int64
	)
	if username := strings.TrimSpace(req.Username); username != "" {
		u, err := rt.db.GetUserByUsername(r.Context(), username)
		switch {
		case err == nil && u != nil:
			// Inactive accounts get the same discoverable flow as unknown
			// usernames; the finish handler still rejects them after crypto.
			if u.IsActive {
				wu, lerr := rt.loadWebAuthnUser(r.Context(), u, rpID)
				if lerr != nil {
					log.Printf("api: load passkeys for user %d: %v", u.ID, lerr)
					writeErr(w, http.StatusInternalServerError, "internal error")
					return
				}
				if len(wu.creds) > 0 {
					assertion, session, err = wa.BeginLogin(wu, webauthn.WithUserVerification(protocol.VerificationPreferred))
					if err != nil {
						log.Printf("api: begin passkey login: %v", err)
						writeErr(w, http.StatusInternalServerError, "failed to start passkey login")
						return
					}
					kind = ceremonyLoginHinted
					hintUser = u.ID
				}
			}
		case err != nil && !errors.Is(err, db.ErrNotFound):
			log.Printf("api: lookup user for passkey login: %v", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if assertion == nil {
		var err error
		assertion, session, err = wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationPreferred))
		if err != nil {
			log.Printf("api: begin discoverable passkey login: %v", err)
			writeErr(w, http.StatusInternalServerError, "failed to start passkey login")
			return
		}
	}
	id, ok := rt.ceremonies.put(ceremonySession{kind: kind, userID: hintUser, data: *session})
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, "server busy, try again")
		return
	}
	writeJSON(w, http.StatusOK, passkeyAssertionResponse{SessionID: id, PublicKey: assertion.Response, Mediation: assertion.Mediation})
}

// passkeyDiscoverableUserHandler resolves the user owning a discoverable
// credential for webauthn.ValidatePasskeyLogin.
func (rt *Router) passkeyDiscoverableUserHandler(rpID string) webauthn.DiscoverableUserHandler {
	return func(rawID, userHandle []byte) (webauthn.User, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		pk, err := rt.db.GetPasskeyByCredentialID(ctx, rpID, rawID)
		if err != nil {
			return nil, errors.New("unknown credential")
		}
		u, err := rt.db.GetUserByID(ctx, pk.UserID)
		if err != nil {
			return nil, errors.New("unknown user")
		}
		wu, err := rt.loadWebAuthnUser(ctx, u, rpID)
		if err != nil {
			return nil, err
		}
		if len(userHandle) > 0 && !bytes.Equal(userHandle, wu.handle) {
			return nil, errors.New("user handle mismatch")
		}
		return wu, nil
	}
}

func (rt *Router) handlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	if msg := requireSameOrigin(r, true); msg != "" {
		writeErr(w, http.StatusForbidden, msg)
		return
	}
	var req struct {
		SessionID  string          `json:"session_id"`
		Credential json.RawMessage `json:"credential"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.SessionID == "" || len(req.Credential) == 0 {
		writeErr(w, http.StatusBadRequest, "session_id and credential are required")
		return
	}
	ipKey := "ip:" + clientIP(r)
	if blocked, until := rt.logins.blocked(ipKey); blocked {
		writeRateLimited(w, until)
		return
	}
	fail := func() {
		rt.logins.fail(ipKey)
		writeErr(w, http.StatusUnauthorized, "passkey authentication failed")
	}
	wa, rpID, ok := rt.passkeyRP(w, r)
	if !ok {
		return
	}
	sess, ok := rt.ceremonies.take(req.SessionID)
	if !ok || (sess.kind != ceremonyLoginHinted && sess.kind != ceremonyLoginDiscoverable) {
		fail()
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(req.Credential)
	if err != nil {
		fail()
		return
	}
	var (
		u           *db.User
		disabled    bool
		internalErr error
		authFailed  = true
	)
	// Serialise verification and sign-count persistence across concurrent
	// assertions so a clone warning cannot be lost to a read-modify-write race.
	rt.passkeyAuthMu.Lock()
	func() {
		defer rt.passkeyAuthMu.Unlock()
		var cred *webauthn.Credential
		switch sess.kind {
		case ceremonyLoginHinted:
			hint, herr := rt.db.GetUserByID(r.Context(), sess.userID)
			if herr != nil {
				return
			}
			wu, lerr := rt.loadWebAuthnUser(r.Context(), hint, rpID)
			if lerr != nil {
				return
			}
			cred, err = wa.ValidateLogin(wu, sess.data, parsed)
			u = hint
		case ceremonyLoginDiscoverable:
			var vu webauthn.User
			vu, cred, err = wa.ValidatePasskeyLogin(rt.passkeyDiscoverableUserHandler(rpID), sess.data, parsed)
			if err == nil {
				if wu, ok := vu.(*webauthnUser); ok {
					u = wu.user
				}
			}
		}
		if err != nil || u == nil || cred == nil {
			return
		}
		if !u.IsActive {
			disabled = true
			return
		}
		pk, perr := rt.db.GetPasskeyByCredentialID(r.Context(), rpID, cred.ID)
		if perr != nil {
			internalErr = fmt.Errorf("load credential for user %d: %w", u.ID, perr)
			return
		}
		if uerr := rt.db.UpdatePasskeyUsage(r.Context(), pk.ID, cred.Authenticator.SignCount, cred.Authenticator.CloneWarning, uint8(cred.Flags.ProtocolValue()), time.Now().UTC()); uerr != nil {
			internalErr = fmt.Errorf("update usage for passkey %d: %w", pk.ID, uerr)
			return
		}
		if cred.Authenticator.CloneWarning {
			log.Printf("api: WARNING passkey clone warning for user %d passkey %d", u.ID, pk.ID)
		}
		authFailed = false
	}()
	if disabled {
		writeErr(w, http.StatusForbidden, "account is disabled")
		return
	}
	if internalErr != nil {
		log.Printf("api: passkey login: %v", internalErr)
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	if authFailed {
		fail()
		return
	}
	rt.logins.succeed(ipKey)
	token, err := rt.tokens.Generate(u)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to issue token")
		return
	}
	rt.setAuthCookie(w, r, token)
	noteAccessUserFor(r, u)
	writeJSON(w, http.StatusOK, map[string]any{"token": token, "user": u})
}
