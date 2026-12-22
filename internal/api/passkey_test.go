package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"

	"rtmp-relay/internal/db"
)

type creationOptionsJSON struct {
	RP struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"rp"`
	User struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
	} `json:"user"`
	Challenge          string `json:"challenge"`
	ExcludeCredentials []struct {
		ID string `json:"id"`
	} `json:"excludeCredentials"`
	AuthenticatorSelection struct {
		ResidentKey        string `json:"residentKey"`
		RequireResidentKey bool   `json:"requireResidentKey"`
		UserVerification   string `json:"userVerification"`
	} `json:"authenticatorSelection"`
}

type beginCreationResp struct {
	SessionID string              `json:"session_id"`
	PublicKey creationOptionsJSON `json:"publicKey"`
}

type assertionOptionsJSON struct {
	Challenge        string `json:"challenge"`
	RPID             string `json:"rpId"`
	UserVerification string `json:"userVerification"`
	AllowCredentials []struct {
		ID string `json:"id"`
	} `json:"allowCredentials"`
}

type beginAssertionResp struct {
	SessionID string               `json:"session_id"`
	PublicKey assertionOptionsJSON `json:"publicKey"`
}

// doJSON is like doRaw but decodes the response body into out.
func (e *testEnv) doJSON(method, path, token string, body any, out any) int {
	e.t.Helper()
	raw, resp := e.doRaw(method, path, token, body)
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			e.t.Fatalf("decode %s %s: %v (body %s)", method, path, err, raw)
		}
	}
	return resp.status
}

// virtualAuthenticator is a minimal ES256 WebAuthn authenticator that creates
// attestation format "none" and signs assertions in software, mirroring what
// a platform passkey does.
type virtualAuthenticator struct {
	t          *testing.T
	key        *ecdsa.PrivateKey
	credID     []byte
	aaguid     []byte
	rpID       string
	origin     string
	counter    uint32
	userHandle []byte
	transports []string
}

func newVirtualAuthenticator(t *testing.T, rpID, origin string) *virtualAuthenticator {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	credID := make([]byte, 32)
	if _, err := rand.Read(credID); err != nil {
		t.Fatalf("rand cred id: %v", err)
	}
	aaguid := make([]byte, 16)
	if _, err := rand.Read(aaguid); err != nil {
		t.Fatalf("rand aaguid: %v", err)
	}
	return &virtualAuthenticator{t: t, key: key, credID: credID, aaguid: aaguid, rpID: rpID, origin: origin, transports: []string{"internal", "hybrid"}}
}

func (a *virtualAuthenticator) coseKey() []byte {
	b64 := func(v []byte) []byte { return v }
	x := b64(a.key.PublicKey.X.FillBytes(make([]byte, 32)))
	y := b64(a.key.PublicKey.Y.FillBytes(make([]byte, 32)))
	key := map[int]any{1: 2, 3: -7, -1: 1, -2: x, -3: y}
	out, err := cbor.Marshal(key)
	if err != nil {
		a.t.Fatalf("cbor cose key: %v", err)
	}
	return out
}

// authData builds authenticator data. flags: UP=0x01, UV=0x04, AT=0x40.
func (a *virtualAuthenticator) authData(flags byte, counter uint32, attested bool) []byte {
	rpHash := sha256.Sum256([]byte(a.rpID))
	var b bytes.Buffer
	b.Write(rpHash[:])
	b.WriteByte(flags)
	var ctr [4]byte
	binary.BigEndian.PutUint32(ctr[:], counter)
	b.Write(ctr[:])
	if attested {
		b.Write(a.aaguid)
		var l [2]byte
		binary.BigEndian.PutUint16(l[:], uint16(len(a.credID)))
		b.Write(l[:])
		b.Write(a.credID)
		b.Write(a.coseKey())
	}
	return b.Bytes()
}

func testClientData(typ, challenge, origin string) []byte {
	data, err := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	if err != nil {
		panic(err)
	}
	return data
}

// registrationResponse creates a PublicKeyCredential matching the given
// creation options; the authenticator remembers the user handle for later
// discoverable logins.
func (a *virtualAuthenticator) registrationResponse(opts creationOptionsJSON) map[string]any {
	a.t.Helper()
	handle, err := base64.RawURLEncoding.DecodeString(opts.User.ID)
	if err != nil {
		a.t.Fatalf("decode user handle: %v", err)
	}
	a.userHandle = handle
	authData := a.authData(0x45, a.counter, true)
	attObj, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": authData})
	if err != nil {
		a.t.Fatalf("cbor attestation: %v", err)
	}
	cd := testClientData("webauthn.create", opts.Challenge, a.origin)
	b64 := base64.RawURLEncoding.EncodeToString
	return map[string]any{
		"id":    b64(a.credID),
		"rawId": b64(a.credID),
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64(cd),
			"attestationObject": b64(attObj),
			"transports":        a.transports,
		},
		"clientExtensionResults":  map[string]any{"credProps": map[string]any{"rk": true}},
		"authenticatorAttachment": "platform",
	}
}

// assertionResponse signs an assertion for the given challenge, incrementing
// the signature counter and including the stored user handle.
func (a *virtualAuthenticator) assertionResponse(challenge string) map[string]any {
	a.t.Helper()
	a.counter++
	authData := a.authData(0x05, a.counter, false)
	cd := testClientData("webauthn.get", challenge, a.origin)
	cdHash := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, authData...), cdHash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		a.t.Fatalf("sign assertion: %v", err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	response := map[string]any{
		"clientDataJSON":    b64(cd),
		"authenticatorData": b64(authData),
		"signature":         b64(sig),
	}
	if len(a.userHandle) > 0 {
		response["userHandle"] = b64(a.userHandle)
	}
	return map[string]any{
		"id":                     b64(a.credID),
		"rawId":                  b64(a.credID),
		"type":                   "public-key",
		"response":               response,
		"clientExtensionResults": map[string]any{},
	}
}

// registerPasskey runs begin + finish for token with the given authenticator
// and returns the created passkey id.
func (e *testEnv) registerPasskey(token, password, name string, a *virtualAuthenticator) (int64, map[string]any) {
	e.t.Helper()
	var begin beginCreationResp
	if code := e.doJSON("POST", "/api/v1/auth/passkeys/register/begin", token, map[string]string{"password": password}, &begin); code != http.StatusOK {
		e.t.Fatalf("register begin: status %d", code)
	}
	cred := a.registrationResponse(begin.PublicKey)
	var resp struct {
		Passkey struct {
			ID int64 `json:"id"`
		} `json:"passkey"`
	}
	status := e.doJSON("POST", "/api/v1/auth/passkeys/register/finish", token, map[string]any{"session_id": begin.SessionID, "name": name, "credential": cred}, &resp)
	if status != http.StatusCreated {
		e.t.Fatalf("register finish: status %d", status)
	}
	return resp.Passkey.ID, cred
}

func TestPasskeyRegistrationAndLoginFlow(t *testing.T) {
	e := newTestEnv(t)
	authz := newVirtualAuthenticator(t, "stream.test", "https://stream.test")

	// Registration requires an authenticated session.
	if code := e.doJSON("POST", "/api/v1/auth/passkeys/register/begin", "", map[string]string{"password": "password123"}, nil); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated register begin: status %d, want 401", code)
	}
	// Wrong password is rejected with 403 (not 401, which would log the client out).
	if code, m, _ := e.do("POST", "/api/v1/auth/passkeys/register/begin", e.aliceTok, map[string]string{"password": "wrong-password"}); code != http.StatusForbidden || m["error"] != "invalid password" {
		t.Fatalf("wrong password register begin: status %d body %v", code, m)
	}

	var begin beginCreationResp
	if code := e.doJSON("POST", "/api/v1/auth/passkeys/register/begin", e.aliceTok, map[string]string{"password": "password123"}, &begin); code != http.StatusOK {
		t.Fatalf("register begin: status %d", code)
	}
	if begin.SessionID == "" || begin.PublicKey.RP.ID != "stream.test" || begin.PublicKey.RP.Name != "RTMP Relay" {
		t.Fatalf("unexpected creation options: %+v", begin)
	}
	if begin.PublicKey.User.Name != "alice" || begin.PublicKey.User.DisplayName != "alice" || begin.PublicKey.User.ID == "" || begin.PublicKey.Challenge == "" {
		t.Fatalf("unexpected user/challenge in creation options: %+v", begin.PublicKey)
	}
	if begin.PublicKey.AuthenticatorSelection.ResidentKey != "required" || !begin.PublicKey.AuthenticatorSelection.RequireResidentKey || begin.PublicKey.AuthenticatorSelection.UserVerification != "preferred" {
		t.Fatalf("unexpected authenticator selection: %+v", begin.PublicKey.AuthenticatorSelection)
	}
	if len(begin.PublicKey.ExcludeCredentials) != 0 {
		t.Fatalf("first passkey should have no exclusions: %+v", begin.PublicKey.ExcludeCredentials)
	}

	cred := authz.registrationResponse(begin.PublicKey)
	var finishResp struct {
		Passkey PasskeyView `json:"passkey"`
	}
	status := e.doJSON("POST", "/api/v1/auth/passkeys/register/finish", e.aliceTok, map[string]any{"session_id": begin.SessionID, "name": "  My Laptop  ", "credential": cred}, &finishResp)
	if status != http.StatusCreated {
		t.Fatalf("register finish: status %d", status)
	}
	passkeyID := finishResp.Passkey.ID
	if passkeyID == 0 || finishResp.Passkey.Name != "My Laptop" || finishResp.Passkey.LastUsedAt != nil || finishResp.Passkey.BackupEligible || finishResp.Passkey.BackupState || finishResp.Passkey.Attachment != "platform" {
		t.Fatalf("unexpected passkey view: %+v", finishResp.Passkey)
	}
	if len(finishResp.Passkey.Transports) != 2 || finishResp.Passkey.CreatedAt.IsZero() {
		t.Fatalf("unexpected passkey transports/created_at: %+v", finishResp.Passkey)
	}

	// Session IDs are single-use.
	if code := e.doJSON("POST", "/api/v1/auth/passkeys/register/finish", e.aliceTok, map[string]any{"session_id": begin.SessionID, "credential": cred}, nil); code != http.StatusBadRequest {
		t.Fatalf("replayed registration session: status %d, want 400", code)
	}

	// Listing shows the passkey.
	var list struct {
		Passkeys []PasskeyView `json:"passkeys"`
	}
	if code := e.doJSON("GET", "/api/v1/auth/passkeys", e.aliceTok, nil, &list); code != http.StatusOK || len(list.Passkeys) != 1 || list.Passkeys[0].ID != passkeyID {
		t.Fatalf("list passkeys: status %d %+v", code, list)
	}

	// A second registration begins with the first credential excluded.
	var begin2 beginCreationResp
	if code := e.doJSON("POST", "/api/v1/auth/passkeys/register/begin", e.aliceTok, map[string]string{"password": "password123"}, &begin2); code != http.StatusOK {
		t.Fatalf("second register begin: status %d", code)
	}
	credIDB64 := base64.RawURLEncoding.EncodeToString(authz.credID)
	if len(begin2.PublicKey.ExcludeCredentials) != 1 || begin2.PublicKey.ExcludeCredentials[0].ID != credIDB64 {
		t.Fatalf("second begin exclusions = %+v, want credential %s", begin2.PublicKey.ExcludeCredentials, credIDB64)
	}
	// Registering the same credential again conflicts on the unique constraint.
	cred2 := authz.registrationResponse(begin2.PublicKey)
	if code := e.doJSON("POST", "/api/v1/auth/passkeys/register/finish", e.aliceTok, map[string]any{"session_id": begin2.SessionID, "credential": cred2}, nil); code != http.StatusConflict {
		t.Fatalf("duplicate credential registration: status %d, want 409", code)
	}

	// Another user cannot complete alice's pending registration ceremony.
	var beginBob beginCreationResp
	if code := e.doJSON("POST", "/api/v1/auth/passkeys/register/begin", e.aliceTok, map[string]string{"password": "password123"}, &beginBob); code != http.StatusOK {
		t.Fatalf("third register begin: status %d", code)
	}
	credBob := authz.registrationResponse(beginBob.PublicKey)
	if code := e.doJSON("POST", "/api/v1/auth/passkeys/register/finish", e.bobTok, map[string]any{"session_id": beginBob.SessionID, "credential": credBob}, nil); code != http.StatusBadRequest {
		t.Fatalf("cross-user registration finish: status %d, want 400", code)
	}

	// Hinted login: allowCredentials lists alice's passkey.
	var lb beginAssertionResp
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "alice"}, &lb); code != http.StatusOK {
		t.Fatalf("login begin hinted: status %d", code)
	}
	if lb.PublicKey.RPID != "stream.test" || lb.PublicKey.Challenge == "" || len(lb.PublicKey.AllowCredentials) != 1 || lb.PublicKey.AllowCredentials[0].ID != credIDB64 {
		t.Fatalf("unexpected hinted login options: %+v", lb.PublicKey)
	}
	type loginResult struct {
		Token string  `json:"token"`
		User  db.User `json:"user"`
	}
	var loginResp loginResult
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lb.SessionID, "credential": authz.assertionResponse(lb.PublicKey.Challenge)}, &loginResp); code != http.StatusOK {
		t.Fatalf("hinted login finish: status %d", code)
	}
	if loginResp.Token == "" || loginResp.User.Username != "alice" || !loginResp.User.IsActive {
		t.Fatalf("unexpected login response: %+v", loginResp)
	}
	if code, _, _ := e.do("GET", "/api/v1/auth/me", loginResp.Token, nil); code != http.StatusOK {
		t.Fatalf("token from passkey login rejected: status %d", code)
	}
	// The successful Passkey login is attributed to alice in the access log.
	waitUntil(t, 2*time.Second, "passkey login recorded in access log", func() bool {
		var logResp accessLogResp
		if code := e.doJSON("GET", "/api/v1/access-log?limit=20", e.adminTok, nil, &logResp); code != http.StatusOK {
			return false
		}
		for _, en := range logResp.Entries {
			if en.Path == "/api/v1/auth/passkey/login/finish" && en.Method == "POST" && en.Status == http.StatusOK && en.User == "alice" {
				return true
			}
		}
		return false
	})
	if got, err := e.db.GetPasskeyByID(t.Context(), passkeyID); err != nil || got.SignCount != 1 || got.LastUsedAt == nil || got.Flags != 0x05 {
		t.Fatalf("passkey after hinted login: %+v err=%v", got, err)
	}

	// Discoverable login: empty allowCredentials, the user handle picks the account.
	var lb2 beginAssertionResp
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]any{}, &lb2); code != http.StatusOK {
		t.Fatalf("login begin discoverable: status %d", code)
	}
	if len(lb2.PublicKey.AllowCredentials) != 0 {
		t.Fatalf("discoverable login should not restrict credentials: %+v", lb2.PublicKey.AllowCredentials)
	}
	var login2 loginResult
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lb2.SessionID, "credential": authz.assertionResponse(lb2.PublicKey.Challenge)}, &login2); code != http.StatusOK || login2.User.Username != "alice" {
		t.Fatalf("discoverable login finish: status %d user %+v", code, login2.User)
	}
	// An unknown username hint falls back to discoverable options (no account enumeration).
	var lbUnknown beginAssertionResp
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "nobody"}, &lbUnknown); code != http.StatusOK || len(lbUnknown.PublicKey.AllowCredentials) != 0 {
		t.Fatalf("unknown username hint: status %d options %+v", code, lbUnknown.PublicKey)
	}

	// A wrong origin is rejected.
	badOrigin := *authz
	badOrigin.origin = "https://evil.example"
	var lbBad beginAssertionResp
	e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "alice"}, &lbBad)
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lbBad.SessionID, "credential": badOrigin.assertionResponse(lbBad.PublicKey.Challenge)}, nil); code != http.StatusUnauthorized {
		t.Fatalf("wrong origin assertion: status %d, want 401", code)
	}
	// A wrong challenge is rejected.
	var lbCh beginAssertionResp
	e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "alice"}, &lbCh)
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lbCh.SessionID, "credential": authz.assertionResponse("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")}, nil); code != http.StatusUnauthorized {
		t.Fatalf("wrong challenge assertion: status %d, want 401", code)
	}

	// A completed login session cannot be replayed.
	var lbReplay beginAssertionResp
	e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "alice"}, &lbReplay)
	replayBody := map[string]any{"session_id": lbReplay.SessionID, "credential": authz.assertionResponse(lbReplay.PublicKey.Challenge)}
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", replayBody, nil); code != http.StatusOK {
		t.Fatalf("login before replay: status %d", code)
	}
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", replayBody, nil); code != http.StatusUnauthorized {
		t.Fatalf("replayed login finish: status %d, want 401", code)
	}

	// A login ceremony session cannot be used to register a credential.
	var lbCross beginAssertionResp
	e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "alice"}, &lbCross)
	if code := e.doJSON("POST", "/api/v1/auth/passkeys/register/finish", e.aliceTok, map[string]any{"session_id": lbCross.SessionID, "credential": authz.registrationResponse(begin.PublicKey)}, nil); code != http.StatusBadRequest {
		t.Fatalf("login session at register finish: status %d, want 400", code)
	}

	// A disabled account cannot sign in with a passkey.
	if code, _, _ := e.do("PUT", "/api/v1/users/"+itoa(e.alice.ID), e.adminTok, map[string]any{"is_active": false}); code != http.StatusOK {
		t.Fatalf("deactivate alice: status %d", code)
	}
	var lbDis beginAssertionResp
	e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "alice"}, &lbDis)
	if code, m, _ := e.do("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lbDis.SessionID, "credential": authz.assertionResponse(lbDis.PublicKey.Challenge)}); code != http.StatusForbidden || m["error"] != "account is disabled" {
		t.Fatalf("disabled account passkey login: status %d body %v", code, m)
	}
	var lbDis2 beginAssertionResp
	e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]any{}, &lbDis2)
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lbDis2.SessionID, "credential": authz.assertionResponse(lbDis2.PublicKey.Challenge)}, nil); code != http.StatusForbidden {
		t.Fatalf("disabled account discoverable login: status %d, want 403", code)
	}
	if code, _, _ := e.do("PUT", "/api/v1/users/"+itoa(e.alice.ID), e.adminTok, map[string]any{"is_active": true}); code != http.StatusOK {
		t.Fatalf("reactivate alice: status %d", code)
	}

	// Ownership checks on delete.
	if code := e.doJSON("DELETE", "/api/v1/auth/passkeys/"+itoa(passkeyID), e.bobTok, nil, nil); code != http.StatusNotFound {
		t.Fatalf("delete another user's passkey: status %d, want 404", code)
	}
	if code := e.doJSON("DELETE", "/api/v1/auth/passkeys/"+itoa(passkeyID), e.aliceTok, nil, nil); code != http.StatusOK {
		t.Fatalf("delete own passkey: status %d", code)
	}
	if code := e.doJSON("DELETE", "/api/v1/auth/passkeys/"+itoa(passkeyID), e.aliceTok, nil, nil); code != http.StatusNotFound {
		t.Fatalf("delete missing passkey: status %d, want 404", code)
	}
	list.Passkeys = nil
	e.doJSON("GET", "/api/v1/auth/passkeys", e.aliceTok, nil, &list)
	if len(list.Passkeys) != 0 {
		t.Fatalf("passkeys after delete: %+v", list.Passkeys)
	}
	// The deleted credential can no longer sign in.
	var lbDel beginAssertionResp
	e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]any{}, &lbDel)
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lbDel.SessionID, "credential": authz.assertionResponse(lbDel.PublicKey.Challenge)}, nil); code != http.StatusUnauthorized {
		t.Fatalf("login with deleted credential: status %d, want 401", code)
	}
}

func TestPasskeyCSRFAndRateLimit(t *testing.T) {
	e := newTestEnv(t)
	rawPost := func(path, token string, headers map[string]string, body string) int {
		req, err := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	csrfCases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"text/plain", map[string]string{"Content-Type": "text/plain"}, http.StatusForbidden},
		{"missing content type", map[string]string{}, http.StatusForbidden},
		{"cross origin", map[string]string{"Content-Type": "application/json", "Origin": "https://evil.example"}, http.StatusForbidden},
		{"cross referer", map[string]string{"Content-Type": "application/json", "Referer": "https://evil.example/page"}, http.StatusForbidden},
		{"cross site", map[string]string{"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same origin", map[string]string{"Content-Type": "application/json", "Origin": e.srv.URL, "Sec-Fetch-Site": "same-origin"}, http.StatusOK},
	}
	for _, tc := range csrfCases {
		if code := rawPost("/api/v1/auth/passkey/login/begin", "", tc.headers, "{}"); code != tc.want {
			t.Errorf("login/begin %s: status %d, want %d", tc.name, code, tc.want)
		}
		if code := rawPost("/api/v1/auth/passkeys/register/begin", e.aliceTok, tc.headers, `{"password":"password123"}`); code != tc.want {
			t.Errorf("register/begin %s: status %d, want %d", tc.name, code, tc.want)
		}
	}

	// Failed passkey logins are counted per client IP.
	const failBody = `{"session_id":"bogus","credential":{}}`
	ct := map[string]string{"Content-Type": "application/json"}
	for i := 0; i < loginMaxFailures; i++ {
		if code := rawPost("/api/v1/auth/passkey/login/finish", "", ct, failBody); code != http.StatusUnauthorized {
			t.Fatalf("failed passkey login #%d: status %d, want 401", i+1, code)
		}
	}
	if code := rawPost("/api/v1/auth/passkey/login/finish", "", ct, failBody); code != http.StatusTooManyRequests {
		t.Fatalf("passkey login during lockout: status %d, want 429", code)
	}
	if code := rawPost("/api/v1/auth/passkey/login/begin", "", ct, "{}"); code != http.StatusTooManyRequests {
		t.Fatalf("passkey login begin during lockout: status %d, want 429", code)
	}

	// Wrong re-auth passwords for registration share the same limiter.
	e2 := newTestEnv(t)
	for i := 0; i < loginMaxFailures; i++ {
		if code, _, _ := e2.do("POST", "/api/v1/auth/passkeys/register/begin", e2.aliceTok, map[string]string{"password": "wrong-password"}); code != http.StatusForbidden {
			t.Fatalf("failed register begin #%d: status %d, want 403", i+1, code)
		}
	}
	if code, m, hdr := e2.do("POST", "/api/v1/auth/passkeys/register/begin", e2.aliceTok, map[string]string{"password": "password123"}); code != http.StatusTooManyRequests || hdr.Get("Retry-After") == "" {
		t.Fatalf("register begin during lockout: status %d body %v retry-after %q", code, m, hdr.Get("Retry-After"))
	}
}

func TestPasskeyLimitPerUser(t *testing.T) {
	e := newTestEnv(t)
	for i := 0; i < passkeyMaxPerUser; i++ {
		credID := []byte{byte(i + 1), 0xAA}
		if _, err := e.db.CreatePasskey(t.Context(), &db.Passkey{UserID: e.alice.ID, RPID: "stream.test", CredentialID: credID, PublicKey: []byte{1}, Name: "k"}); err != nil {
			t.Fatalf("seed passkey %d: %v", i, err)
		}
	}
	if code, m, _ := e.do("POST", "/api/v1/auth/passkeys/register/begin", e.aliceTok, map[string]string{"password": "password123"}); code != http.StatusConflict {
		t.Fatalf("register begin at limit: status %d body %v, want 409", code, m)
	}
}

func TestPasskeyRelyingPartyResolution(t *testing.T) {
	e := newTestEnv(t)
	pub := NewRouter(Options{PublicDomain: "stream.example.com"}, e.db, e.hub, e.relays, e.tokens)
	defer pub.Close()
	req := httptest.NewRequest("POST", "http://internal.local/api/v1/auth/passkey/login/begin", strings.NewReader("{}"))
	req.Host = "evil.example"
	req.Header.Set("Content-Type", "application/json")
	rpID, origin, err := pub.relyingPartyFor(req)
	if err != nil || rpID != "stream.example.com" || origin != "https://stream.example.com" {
		t.Fatalf("public domain rp = (%q, %q, %v)", rpID, origin, err)
	}
	pub2 := NewRouter(Options{PublicDomain: "https://Stream.Example.com/"}, e.db, e.hub, e.relays, e.tokens)
	defer pub2.Close()
	rpID, origin, err = pub2.relyingPartyFor(req)
	if err != nil || rpID != "stream.example.com" || origin != "https://stream.example.com" {
		t.Fatalf("normalized public domain rp = (%q, %q, %v)", rpID, origin, err)
	}
	local := NewRouter(Options{}, e.db, e.hub, e.relays, e.tokens)
	defer local.Close()
	reqLocal := httptest.NewRequest("POST", "http://localhost:8080/api/v1/auth/passkey/login/begin", strings.NewReader("{}"))
	rpID, origin, err = local.relyingPartyFor(reqLocal)
	if err != nil || rpID != "localhost" || origin != "http://localhost:8080" {
		t.Fatalf("localhost rp = (%q, %q, %v)", rpID, origin, err)
	}
	reqLocal.Header.Set("X-Forwarded-Proto", "https")
	if _, origin, err = local.relyingPartyFor(reqLocal); err != nil || origin != "https://localhost:8080" {
		t.Fatalf("proxied localhost origin = %q err=%v", origin, err)
	}
	reqIP := httptest.NewRequest("POST", "http://127.0.0.1:8080/api/v1/auth/passkey/login/begin", strings.NewReader("{}"))
	if _, _, err := local.relyingPartyFor(reqIP); !errors.Is(err, errPasskeyHost) {
		t.Fatalf("IP host err = %v, want errPasskeyHost", err)
	}
	reqIP.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	local.ServeHTTP(rec, reqIP)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "domain name") {
		t.Fatalf("IP host login/begin: status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestPasskeyFinishCSRFCloneWarningAndCeremonyEdges(t *testing.T) {
	e := newTestEnv(t)
	authz := newVirtualAuthenticator(t, "stream.test", "https://stream.test")
	passkeyID, _ := e.registerPasskey(e.aliceTok, "password123", "Laptop", authz)

	rawPost := func(path, token string, headers map[string]string, body string) int {
		t.Helper()
		req, err := http.NewRequest("POST", e.srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// Finish endpoints enforce the same CSRF guard as the begin endpoints.
	for _, headers := range []map[string]string{
		{"Content-Type": "text/plain"},
		{},
		{"Content-Type": "application/json", "Origin": "https://evil.example"},
		{"Content-Type": "application/json", "Referer": "https://evil.example/page"},
		{"Content-Type": "application/json", "Sec-Fetch-Site": "cross-site"},
	} {
		if code := rawPost("/api/v1/auth/passkey/login/finish", "", headers, `{"session_id":"x","credential":{}}`); code != http.StatusForbidden {
			t.Errorf("login/finish with %v: status %d, want 403", headers, code)
		}
		if code := rawPost("/api/v1/auth/passkeys/register/finish", e.aliceTok, headers, `{"session_id":"x","credential":{}}`); code != http.StatusForbidden {
			t.Errorf("register/finish with %v: status %d, want 403", headers, code)
		}
	}

	// A counter regression must flag CloneWarning and persist it.
	authz.counter = 5
	var lb beginAssertionResp
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "alice"}, &lb); code != http.StatusOK {
		t.Fatalf("login begin: status %d", code)
	}
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lb.SessionID, "credential": authz.assertionResponse(lb.PublicKey.Challenge)}, nil); code != http.StatusOK {
		t.Fatalf("login finish with counter 6: status %d", code)
	}
	if got, err := e.db.GetPasskeyByID(t.Context(), passkeyID); err != nil || got.SignCount != 6 || got.CloneWarning {
		t.Fatalf("passkey after first login: %+v err=%v", got, err)
	}
	authz.counter = 1 // next assertion uses counter 2 (< stored 6)
	var lb2 beginAssertionResp
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "alice"}, &lb2); code != http.StatusOK {
		t.Fatalf("login begin 2: status %d", code)
	}
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lb2.SessionID, "credential": authz.assertionResponse(lb2.PublicKey.Challenge)}, nil); code != http.StatusOK {
		t.Fatalf("login finish with regressed counter: status %d", code)
	}
	if got, err := e.db.GetPasskeyByID(t.Context(), passkeyID); err != nil || !got.CloneWarning {
		t.Fatalf("clone warning not persisted: %+v err=%v", got, err)
	}

	// An expired ceremony session is rejected.
	var lbExp beginAssertionResp
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "alice"}, &lbExp); code != http.StatusOK {
		t.Fatalf("login begin for expiry: status %d", code)
	}
	e.router.ceremonies.mu.Lock()
	e.router.ceremonies.now = func() time.Time { return time.Now().Add(10 * time.Minute) }
	e.router.ceremonies.mu.Unlock()
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lbExp.SessionID, "credential": authz.assertionResponse(lbExp.PublicKey.Challenge)}, nil); code != http.StatusUnauthorized {
		t.Fatalf("expired ceremony session: status %d, want 401", code)
	}
	e.router.ceremonies.mu.Lock()
	e.router.ceremonies.now = time.Now
	e.router.ceremonies.mu.Unlock()

	// Discoverable login with a mismatched userHandle is rejected.
	var lbDisc beginAssertionResp
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]any{}, &lbDisc); code != http.StatusOK {
		t.Fatalf("discoverable login begin: status %d", code)
	}
	cred := authz.assertionResponse(lbDisc.PublicKey.Challenge)
	cred["response"].(map[string]any)["userHandle"] = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x5A}, 32))
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/finish", "", map[string]any{"session_id": lbDisc.SessionID, "credential": cred}, nil); code != http.StatusUnauthorized {
		t.Fatalf("mismatched userHandle: status %d, want 401", code)
	}

	// An inactive account gets discoverable options at begin (no account
	// enumeration through allowCredentials) and is rejected at finish.
	inactive := mustCreateUser(t, e.db, "inactive", "hash", db.RoleUser)
	inactive.IsActive = false
	if _, err := e.db.UpdateUser(context.Background(), inactive); err != nil {
		t.Fatalf("deactivate inactive user: %v", err)
	}
	if _, err := e.db.CreatePasskey(t.Context(), &db.Passkey{UserID: inactive.ID, RPID: "stream.test", CredentialID: []byte("inactive-cred"), PublicKey: []byte{1}, Name: "k"}); err != nil {
		t.Fatalf("seed inactive passkey: %v", err)
	}
	var lbInactive beginAssertionResp
	if code := e.doJSON("POST", "/api/v1/auth/passkey/login/begin", "", map[string]string{"username": "inactive"}, &lbInactive); code != http.StatusOK || len(lbInactive.PublicKey.AllowCredentials) != 0 {
		t.Fatalf("inactive hinted begin: status %d allow=%+v", code, lbInactive.PublicKey.AllowCredentials)
	}
}

func TestPasskeyBeginRateLimitAndFinishLimit(t *testing.T) {
	// Anonymous login/begin is throttled per IP (60/min).
	e := newTestEnv(t)
	for i := 0; i < 60; i++ {
		if code, m, _ := e.do("POST", "/api/v1/auth/passkey/login/begin", "", map[string]any{}); code != http.StatusOK {
			t.Fatalf("login begin #%d: status %d body %v", i+1, code, m)
		}
	}
	if code, _, hdr := e.do("POST", "/api/v1/auth/passkey/login/begin", "", map[string]any{}); code != http.StatusTooManyRequests || hdr.Get("Retry-After") == "" {
		t.Fatalf("login begin over limit: status %d retry-after %q, want 429", code, hdr.Get("Retry-After"))
	}

	// The 20-passkey limit is enforced atomically at finish: a registration
	// begun at 19 fails if another passkey is saved before it finishes.
	e2 := newTestEnv(t)
	for i := 0; i < passkeyMaxPerUser-1; i++ {
		credID := []byte{byte(i + 1), 0xBB}
		if _, err := e2.db.CreatePasskey(t.Context(), &db.Passkey{UserID: e2.alice.ID, RPID: "stream.test", CredentialID: credID, PublicKey: []byte{1}, Name: "k"}); err != nil {
			t.Fatalf("seed passkey %d: %v", i, err)
		}
	}
	authz := newVirtualAuthenticator(t, "stream.test", "https://stream.test")
	var begin beginCreationResp
	if code := e2.doJSON("POST", "/api/v1/auth/passkeys/register/begin", e2.aliceTok, map[string]string{"password": "password123"}, &begin); code != http.StatusOK {
		t.Fatalf("register begin at 19 passkeys: status %d", code)
	}
	// Another registration slips in before this ceremony finishes.
	if _, err := e2.db.CreatePasskey(t.Context(), &db.Passkey{UserID: e2.alice.ID, RPID: "stream.test", CredentialID: []byte("late-cred"), PublicKey: []byte{1}, Name: "late"}); err != nil {
		t.Fatalf("seed twentieth passkey: %v", err)
	}
	cred := authz.registrationResponse(begin.PublicKey)
	if code, m, _ := e2.do("POST", "/api/v1/auth/passkeys/register/finish", e2.aliceTok, map[string]any{"session_id": begin.SessionID, "credential": cred}); code != http.StatusConflict {
		t.Fatalf("register finish over limit: status %d body %v, want 409", code, m)
	}
	if n, err := e2.db.CountPasskeysByUser(t.Context(), e2.alice.ID); err != nil || n != passkeyMaxPerUser {
		t.Fatalf("passkey count = %d err=%v, want %d", n, err, passkeyMaxPerUser)
	}
}

func TestPasskeyRelyingPartyRejectsBadPorts(t *testing.T) {
	e := newTestEnv(t)
	local := NewRouter(Options{}, e.db, e.hub, e.relays, e.tokens)
	defer local.Close()
	for _, host := range []string{"stream.test:999999999999999999999", "stream.test:abc", "stream.test:0", "stream.test:65536"} {
		req := httptest.NewRequest("POST", "http://localhost/api/v1/auth/passkey/login/begin", strings.NewReader("{}"))
		req.Host = host
		if _, _, err := local.relyingPartyFor(req); !errors.Is(err, errPasskeyHost) {
			t.Errorf("host %q err = %v, want errPasskeyHost", host, err)
		}
	}
	reqOK := httptest.NewRequest("POST", "http://localhost/api/v1/auth/passkey/login/begin", strings.NewReader("{}"))
	reqOK.Host = "stream.test:8443"
	if rpID, origin, err := local.relyingPartyFor(reqOK); err != nil || rpID != "stream.test" || origin != "http://stream.test:8443" {
		t.Fatalf("valid port rp = (%q, %q, %v)", rpID, origin, err)
	}
}
