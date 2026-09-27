package security

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/fxamacker/cbor/v2"
)

const testPassword = "synthetic-owner-password"
const authOrigin = "http://localhost:3000"

type securityFixture struct {
	t       *testing.T
	db      *database.Store
	s       *Service
	server  *httptest.Server
	clock   atomic.Int64
	keyring atomic.Pointer[Keyring]
}
type httpResult struct {
	status  int
	data    map[string]any
	raw     map[string]any
	headers http.Header
}

func newFixture(t *testing.T, configure func(*Options), routes func(*http.ServeMux, *Service)) *securityFixture {
	t.Helper()
	store, err := database.Open(filepath.Join(t.TempDir(), "blog.sqlite"), database.Options{})
	if err != nil {
		t.Fatal(err)
	}
	f := &securityFixture{t: t, db: store}
	f.clock.Store(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC).Unix())
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	f.keyring.Store(&Keyring{Active: "test-key", Keys: map[string][]byte{"test-key": key}})
	encoded, err := cryptox.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Exec(context.Background(), "INSERT INTO admins VALUES(?,?)", "owner", encoded); err != nil {
		t.Fatal(err)
	}
	options := Options{Origins: []string{authOrigin}, RPID: "localhost", SMTPConfigured: true, PasswordConcurrency: 2, Now: func() time.Time { return time.Unix(f.clock.Load(), 0) }, Keyring: func(context.Context) (Keyring, error) {
		ring := f.keyring.Load()
		if ring == nil {
			return Keyring{}, fmt.Errorf("synthetic key unavailable")
		}
		return *ring, nil
	}}
	if configure != nil {
		configure(&options)
	}
	mux := http.NewServeMux()
	service, err := Register(mux, store, options)
	if err != nil {
		t.Fatal(err)
	}
	f.s = service
	if routes != nil {
		routes(mux, service)
	}
	f.server = httptest.NewServer(mux)
	t.Cleanup(func() { f.server.Close(); store.Close() })
	return f
}
func (f *securityFixture) client() *http.Client {
	jar, err := cookiejar.New(nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return &http.Client{Jar: jar, Timeout: 10 * time.Second}
}
func (f *securityFixture) request(client *http.Client, method, path string, body any, csrf string) httpResult {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	r, err := http.NewRequest(method, f.server.URL+path, reader)
	if err != nil {
		f.t.Fatal(err)
	}
	r.Header.Set("Origin", authOrigin)
	r.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	response, err := client.Do(r)
	if err != nil {
		f.t.Fatal(err)
	}
	defer response.Body.Close()
	raw := map[string]any{}
	if err := json.NewDecoder(response.Body).Decode(&raw); err != nil {
		f.t.Fatalf("decode %s %s (%d): %v", method, path, response.StatusCode, err)
	}
	data, _ := raw["data"].(map[string]any)
	return httpResult{status: response.StatusCode, data: data, raw: raw, headers: response.Header}
}
func (f *securityFixture) login(client *http.Client, username, password string) httpResult {
	return f.request(client, "POST", "/api/auth/login", map[string]any{"username": username, "password": password}, "")
}
func requireStatus(t *testing.T, r httpResult, status int) {
	t.Helper()
	if r.status != status {
		t.Fatalf("status %d want %d: %#v", r.status, status, r.raw)
	}
}
func requireCode(t *testing.T, r httpResult, status int, code string) {
	t.Helper()
	requireStatus(t, r, status)
	body, _ := r.raw["error"].(map[string]any)
	if body["code"] != code {
		t.Fatalf("code %#v want %s", body, code)
	}
}
func (f *securityFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Exec(context.Background(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f *securityFixture) one(query string, args ...any) database.Row {
	f.t.Helper()
	row, err := f.db.One(context.Background(), query, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	return row
}

func TestHTTPPasswordSessionCSRFAndOrigin(t *testing.T) {
	f := newFixture(t, nil, func(mux *http.ServeMux, s *Service) {
		mux.Handle("POST /api/admin/not-registered", s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("unregistered route executed") })))
	})
	client := f.client()
	requireCode(t, f.request(client, "GET", "/api/admin/session", nil, ""), 401, "AUTH_REQUIRED")
	bad := f.login(client, "owner", "wrong")
	requireCode(t, bad, 401, "AUTH_INVALID")
	login := f.login(client, "owner", testPassword)
	requireStatus(t, login, 200)
	if login.data["role"] != "owner" || login.data["recoveryRequired"] != false {
		t.Fatalf("login contract: %#v", login.data)
	}
	if login.headers.Get("Content-Type") != "application/json" {
		t.Fatal("JSON header drift")
	}
	csrf := mapString(login.data, "csrfToken")
	if csrf == "" {
		t.Fatal("no CSRF token")
	}
	cookies := login.headers.Values("Set-Cookie")
	if len(cookies) == 0 || !strings.Contains(strings.Join(cookies, ";"), "HttpOnly") || !strings.Contains(strings.Join(cookies, ";"), "SameSite=Strict") {
		t.Fatal("session cookie protections missing")
	}
	session := f.request(client, "GET", "/api/admin/session", nil, "")
	requireStatus(t, session, 200)
	if session.data["csrfToken"] != csrf || session.data["accountId"] != login.data["accountId"] {
		t.Fatal("session identity changed")
	}
	requireCode(t, f.request(client, "POST", "/api/auth/logout", nil, "wrong"), 403, "CSRF")
	requireCode(t, f.request(client, "POST", "/api/admin/not-registered", nil, csrf), 403, "UNREGISTERED_CAPABILITY")
	r, _ := http.NewRequest("POST", f.server.URL+"/api/auth/login", strings.NewReader(`{"username":"owner","password":"synthetic-owner-password"}`))
	r.Header.Set("Origin", "https://evil.example")
	response, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatal("wrong Origin accepted")
	}
	requireStatus(t, f.request(client, "POST", "/api/auth/logout", nil, csrf), 200)
	requireCode(t, f.request(client, "GET", "/api/admin/session", nil, ""), 401, "AUTH_REQUIRED")
}

func TestSecurityBodiesAreBoundedWithoutContentLength(t *testing.T) {
	f := newFixture(t, nil, nil)
	client := f.client()
	for _, path := range []string{"/api/auth/login", "/api/auth/passkeys/options"} {
		r, _ := http.NewRequest("POST", f.server.URL+path, io.NopCloser(strings.NewReader(strings.Repeat("x", 65537))))
		r.ContentLength = -1
		r.Header.Set("Origin", authOrigin)
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 413 {
			t.Fatalf("%s unbounded: %d", path, response.StatusCode)
		}
	}
}

func totpAt(secret string, epoch int64) string {
	key, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	mac := hmac.New(sha1.New, key)
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], uint64(epoch/30))
	mac.Write(counter[:])
	digest := mac.Sum(nil)
	offset := digest[len(digest)-1] & 15
	number := binary.BigEndian.Uint32(digest[offset:offset+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", number%1000000)
}
func (f *securityFixture) enableTOTP(client *http.Client, csrf string) (string, []string, map[string]any) {
	f.t.Helper()
	setup := f.request(client, "POST", "/api/admin/security/totp/setup", nil, csrf)
	requireStatus(f.t, setup, 200)
	secret := mapString(setup.data, "secret")
	if !strings.HasPrefix(mapString(setup.data, "uri"), "otpauth://totp/SEdgeBlog:owner?secret=") {
		f.t.Fatal("OTP URI differs")
	}
	confirm := f.request(client, "POST", "/api/admin/security/totp/confirm", map[string]any{"challengeId": setup.data["challengeId"], "code": totpAt(secret, f.clock.Load())}, csrf)
	requireStatus(f.t, confirm, 200)
	var codes []string
	for _, value := range confirm.data["recoveryCodes"].([]any) {
		codes = append(codes, value.(string))
	}
	if len(codes) != 10 {
		f.t.Fatal("wrong recovery code count")
	}
	session := confirm.data["session"].(map[string]any)
	return secret, codes, session
}

func TestHTTPMFASetupRecoveryAndConcurrentConsumption(t *testing.T) {
	f := newFixture(t, nil, nil)
	owner := f.client()
	login := f.login(owner, "owner", testPassword)
	requireStatus(t, login, 200)
	secret, codes, session := f.enableTOTP(owner, mapString(login.data, "csrfToken"))
	csrf := mapString(session, "csrfToken")
	account := mapString(session, "accountId")
	row := f.one("SELECT * FROM account_totp WHERE account_id=?", account)
	if strings.Contains(row.String("encrypted_secret"), secret) {
		t.Fatal("plaintext factor stored")
	}
	view := f.request(owner, "GET", "/api/admin/security", nil, "")
	requireStatus(t, view, 200)
	if view.data["totpEnabled"] != true || view.data["recoveryRemaining"] != float64(10) {
		t.Fatal("factor overview differs")
	}
	client := f.client()
	first := f.login(client, "owner", testPassword)
	requireStatus(t, first, 200)
	if first.data["next"] != "totp" || first.data["csrfToken"] != nil {
		t.Fatal("password stage issued a session")
	}
	requireCode(t, f.request(client, "GET", "/api/admin/session", nil, ""), 401, "AUTH_REQUIRED")
	// Setup consumed the current step; the same code is rejected and its
	// challenge attempt remains committed although the login transaction rolls back.
	bad := f.request(client, "POST", "/api/auth/mfa/verify", map[string]any{"challengeId": first.data["challengeId"], "code": totpAt(secret, f.clock.Load())}, "")
	requireCode(t, bad, 400, "AUTH_INVALID")
	if f.one("SELECT attempts,consumed_at FROM auth_challenges WHERE id=?", first.data["challengeId"]).Int("attempts") != 1 {
		t.Fatal("failed attempt rolled back")
	}
	f.clock.Add(30)
	var results [2]httpResult
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = f.request(client, "POST", "/api/auth/mfa/verify", map[string]any{"challengeId": first.data["challengeId"], "code": totpAt(secret, f.clock.Load())}, "")
		}(i)
	}
	wg.Wait()
	success := 0
	for _, r := range results {
		if r.status == 200 {
			success++
		} else if r.status != 400 {
			t.Fatalf("unexpected concurrent result: %#v", r.raw)
		}
	}
	if success != 1 {
		t.Fatalf("expected one OTP completion: %d", success)
	}
	recoveryClient := f.client()
	start := f.login(recoveryClient, "owner", testPassword)
	requireStatus(t, start, 200)
	recovered := f.request(recoveryClient, "POST", "/api/auth/mfa/verify", map[string]any{"challengeId": start.data["challengeId"], "code": strings.ToUpper(codes[0]), "recovery": true}, "")
	requireStatus(t, recovered, 200)
	if recovered.data["recoveryRequired"] != true {
		t.Fatal("recovery assurance missing")
	}
	requireCode(t, f.request(recoveryClient, "POST", "/api/admin/security/recovery-codes/rotate", nil, mapString(recovered.data, "csrfToken")), 403, "STEP_UP_REQUIRED")
	rotate := f.request(owner, "POST", "/api/admin/security/recovery-codes/rotate", nil, csrf)
	requireStatus(t, rotate, 200)
	requireCode(t, f.request(recoveryClient, "GET", "/api/admin/session", nil, ""), 401, "AUTH_REQUIRED")
}

func TestChallengeLimitOriginBindingAndRestore(t *testing.T) {
	f := newFixture(t, nil, nil)
	owner := f.client()
	login := f.login(owner, "owner", testPassword)
	secret, _, session := f.enableTOTP(owner, mapString(login.data, "csrfToken"))
	_ = secret
	client := f.client()
	start := f.login(client, "owner", testPassword)
	requireStatus(t, start, 200)
	for range 5 {
		r := f.request(client, "POST", "/api/auth/mfa/verify", map[string]any{"challengeId": start.data["challengeId"], "code": "not-a-code"}, "")
		requireCode(t, r, 400, "AUTH_INVALID")
	}
	requireCode(t, f.request(client, "POST", "/api/auth/mfa/verify", map[string]any{"challengeId": start.data["challengeId"], "code": "123456"}, ""), 400, "CHALLENGE_INVALID")
	if f.one("SELECT attempts FROM auth_challenges WHERE id=?", start.data["challengeId"]).Int("attempts") != 5 {
		t.Fatal("challenge limit drift")
	}
	if err := f.s.ResetAfterRestore(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCode(t, f.login(f.client(), "owner", testPassword), 503, "SECURITY_RESTORE_CHECK")
	if f.one("SELECT count(*) n FROM account_totp").Int("n") != 1 || f.one("SELECT count(*) n FROM account_recovery_codes").Int("n") != 0 {
		t.Fatal("restore lost factor or kept recovery material")
	}
	requireCode(t, f.request(owner, "GET", "/api/admin/security", nil, mapString(session, "csrfToken")), 401, "AUTH_REQUIRED")
}

func TestEmailVerificationQueuesAndBindsOneUseCode(t *testing.T) {
	f := newFixture(t, nil, nil)
	client := f.client()
	login := f.login(client, "owner", testPassword)
	requireStatus(t, login, 200)
	csrf := mapString(login.data, "csrfToken")
	request := f.request(client, "POST", "/api/admin/security/email/request", map[string]any{"email": "owner@example.com"}, csrf)
	requireStatus(t, request, 200)
	if request.data["state"] != "queued" {
		t.Fatal("mail falsely delivered")
	}
	job := f.one("SELECT * FROM security_mail_jobs WHERE event_id=?", request.data["challengeId"])
	body := job.String("body")
	parts := strings.Split(strings.Split(body, "：")[1], "\n")
	code := parts[0]
	if strings.Contains(fmt.Sprint(request.raw), code) {
		t.Fatal("email code leaked in HTTP response")
	}
	bad := f.request(client, "POST", "/api/admin/security/email/confirm", map[string]any{"challengeId": request.data["challengeId"], "code": "wrong"}, csrf)
	requireCode(t, bad, 400, "AUTH_INVALID")
	confirmed := f.request(client, "POST", "/api/admin/security/email/confirm", map[string]any{"challengeId": request.data["challengeId"], "code": code}, csrf)
	requireStatus(t, confirmed, 200)
	if f.one("SELECT verified_email FROM account_profiles WHERE account_id=?", login.data["accountId"]).String("verified_email") != "owner@example.com" {
		t.Fatal("verified email not persisted")
	}
	requireCode(t, f.request(client, "POST", "/api/admin/security/email/confirm", map[string]any{"challengeId": request.data["challengeId"], "code": code}, csrf), 400, "CHALLENGE_INVALID")
}

func TestAccountRolesIdempotencyAndIdentityRecreation(t *testing.T) {
	f := newFixture(t, nil, nil)
	owner := f.client()
	login := f.login(owner, "owner", testPassword)
	requireStatus(t, login, 200)
	csrf := mapString(login.data, "csrfToken")
	create := func(username, role string) httpResult {
		return f.request(owner, "POST", "/api/admin/accounts", map[string]any{"username": username, "password": "synthetic-author-password", "currentPassword": testPassword, "role": role}, csrf)
	}
	authorCreated := create("author", "author")
	requireStatus(t, authorCreated, 201)
	author := f.client()
	authorLogin := f.login(author, "author", "synthetic-author-password")
	requireStatus(t, authorLogin, 200)
	requireCode(t, f.request(author, "GET", "/api/admin/accounts", nil, ""), 403, "FORBIDDEN")
	op := database.MustID()
	input := map[string]any{"operationId": op, "baseVersion": 1, "value": "editor"}
	path := "/api/admin/accounts/" + mapString(authorCreated.data, "id") + "/role"
	requireStatus(t, f.request(owner, "PATCH", path, input, csrf), 200)
	requireStatus(t, f.request(owner, "PATCH", path, input, csrf), 200)
	input["value"] = "admin"
	requireCode(t, f.request(owner, "PATCH", path, input, csrf), 409, "OPERATION_CONFLICT")
	requireCode(t, f.request(author, "GET", "/api/admin/session", nil, ""), 401, "AUTH_REQUIRED")
	if f.one("SELECT permissions_version FROM account_profiles WHERE account_id=?", authorCreated.data["id"]).Int("permissions_version") != 2 {
		t.Fatal("idempotent retry repeated side effects")
	}
	lastOwner := f.request(owner, "PATCH", "/api/admin/accounts/"+mapString(login.data, "accountId")+"/status", map[string]any{"operationId": database.MustID(), "baseVersion": 1, "value": "disabled"}, csrf)
	requireCode(t, lastOwner, 409, "LAST_OWNER")
	requireStatus(t, f.request(owner, "DELETE", "/api/admin/accounts/author", map[string]any{"currentPassword": testPassword}, csrf), 200)
	recreated := create("author", "author")
	requireStatus(t, recreated, 201)
	if recreated.data["id"] == authorCreated.data["id"] {
		t.Fatal("recreated username reused account identity")
	}
	if f.one("SELECT count(*) AS n FROM account_tombstones WHERE account_id=?", authorCreated.data["id"]).Int("n") != 1 {
		t.Fatal("deleted identity not recorded")
	}
}

func TestPasswordChangeRevokesAllSessionsAndRequiresStepUp(t *testing.T) {
	f := newFixture(t, nil, nil)
	first, second := f.client(), f.client()
	login := f.login(first, "owner", testPassword)
	requireStatus(t, login, 200)
	requireStatus(t, f.login(second, "owner", testPassword), 200)
	csrf := mapString(login.data, "csrfToken")
	f.clock.Add(301)
	request := map[string]any{"password": "new-synthetic-password", "currentPassword": testPassword}
	requireCode(t, f.request(first, "PUT", "/api/admin/accounts/password", request, csrf), 403, "STEP_UP_REQUIRED")
	requireStatus(t, f.request(first, "POST", "/api/admin/security/step-up", map[string]any{"password": testPassword}, csrf), 200)
	requireStatus(t, f.request(first, "PUT", "/api/admin/accounts/password", request, csrf), 200)
	requireCode(t, f.request(second, "GET", "/api/admin/session", nil, ""), 401, "AUTH_REQUIRED")
	requireCode(t, f.login(f.client(), "owner", testPassword), 401, "AUTH_INVALID")
	requireStatus(t, f.login(f.client(), "owner", "new-synthetic-password"), 200)
}

func TestSlowRequestBodyCannotWriteAfterPermissionsChange(t *testing.T) {
	entered := make(chan struct{})
	var writes atomic.Int64
	f := newFixture(t, nil, func(mux *http.ServeMux, s *Service) {
		mux.Handle("POST /api/admin/preview", s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(entered)
			if _, err := io.ReadAll(r.Body); err != nil {
				WriteError(w, err)
				return
			}
			if _, err := s.Recheck(r.Context(), FromContext(r.Context())); err != nil {
				WriteError(w, err)
				return
			}
			writes.Add(1)
			w.WriteHeader(204)
		})))
	})
	client := f.client()
	login := f.login(client, "owner", testPassword)
	requireStatus(t, login, 200)
	reader, writer := io.Pipe()
	r, _ := http.NewRequest("POST", f.server.URL+"/api/admin/preview", reader)
	r.Header.Set("X-CSRF-Token", mapString(login.data, "csrfToken"))
	done := make(chan int, 1)
	go func() {
		response, err := client.Do(r)
		if err != nil {
			done <- 0
			return
		}
		response.Body.Close()
		done <- response.StatusCode
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not start")
	}
	f.exec("UPDATE account_profiles SET permissions_version=permissions_version+1 WHERE account_id=?", login.data["accountId"])
	writer.Write([]byte(`{"body":"late"}`))
	writer.Close()
	if status := <-done; status != 401 {
		t.Fatalf("revoked request status: %d", status)
	}
	if writes.Load() != 0 {
		t.Fatal("request mutated after revocation")
	}
}

// The following helpers build actual authenticator data and cryptographic
// signatures; no authenticator verification function is mocked.
type testPasskey struct {
	key  *ecdsa.PrivateKey
	id   []byte
	cose []byte
}

func newPasskey(t *testing.T) testPasskey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	rand.Read(id)
	cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: key.X.FillBytes(make([]byte, 32)), -3: key.Y.FillBytes(make([]byte, 32))})
	if err != nil {
		t.Fatal(err)
	}
	return testPasskey{key: key, id: id, cose: cose}
}
func b64(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }
func clientData(challenge, kind, origin string) []byte {
	data, _ := json.Marshal(map[string]any{"type": kind, "challenge": challenge, "origin": origin, "crossOrigin": false})
	return data
}
func (k testPasskey) registration(t *testing.T, challenge, origin string, flags byte) map[string]any {
	t.Helper()
	rp := sha256.Sum256([]byte("localhost"))
	auth := append([]byte(nil), rp[:]...)
	auth = append(auth, flags, 0, 0, 0, 0)
	auth = append(auth, make([]byte, 16)...)
	var length [2]byte
	binary.BigEndian.PutUint16(length[:], uint16(len(k.id)))
	auth = append(auth, length[:]...)
	auth = append(auth, k.id...)
	auth = append(auth, k.cose...)
	att, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": auth})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"id": b64(k.id), "rawId": b64(k.id), "type": "public-key", "response": map[string]any{"clientDataJSON": b64(clientData(challenge, "webauthn.create", origin)), "attestationObject": b64(att), "transports": []string{"internal"}}, "clientExtensionResults": map[string]any{"credProps": map[string]any{"rk": true}}}
}
func (k testPasskey) assertion(t *testing.T, challenge, origin, account string, counter uint32, flags byte) map[string]any {
	t.Helper()
	rp := sha256.Sum256([]byte("localhost"))
	auth := append([]byte(nil), rp[:]...)
	auth = append(auth, flags)
	var count [4]byte
	binary.BigEndian.PutUint32(count[:], counter)
	auth = append(auth, count[:]...)
	client := clientData(challenge, "webauthn.get", origin)
	clientHash := sha256.Sum256(client)
	signed := append(append([]byte(nil), auth...), clientHash[:]...)
	hash := sha256.Sum256(signed)
	signature, err := ecdsa.SignASN1(rand.Reader, k.key, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"id": b64(k.id), "rawId": b64(k.id), "type": "public-key", "response": map[string]any{"clientDataJSON": b64(client), "authenticatorData": b64(auth), "signature": b64(signature), "userHandle": b64([]byte(account))}, "clientExtensionResults": map[string]any{}}
}

func TestRealWebAuthnRegistrationLoginZeroCounterAndRejection(t *testing.T) {
	f := newFixture(t, nil, nil)
	owner := f.client()
	login := f.login(owner, "owner", testPassword)
	requireStatus(t, login, 200)
	csrf := mapString(login.data, "csrfToken")
	account := mapString(login.data, "accountId")
	key := newPasskey(t)
	options := f.request(owner, "POST", "/api/admin/security/passkeys/options", nil, csrf)
	requireStatus(t, options, 200)
	public := options.data["options"].(map[string]any)
	register := f.request(owner, "POST", "/api/admin/security/passkeys/verify", map[string]any{"challengeId": options.data["challengeId"], "name": "本机通行密钥", "response": key.registration(t, mapString(public, "challenge"), authOrigin, 0x45)}, csrf)
	requireStatus(t, register, 200)
	stored := f.one("SELECT * FROM account_passkeys WHERE credential_id=?", b64(key.id))
	var gotCOSE, wantCOSE map[int]any
	if err := cbor.Unmarshal([]byte(stored.String("public_key")), &gotCOSE); err != nil {
		t.Fatal(err)
	}
	if err := cbor.Unmarshal(key.cose, &wantCOSE); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotCOSE, wantCOSE) || stored.Int("counter") != 0 {
		t.Fatal("COSE/counter storage incompatible")
	}
	// A previously stored Node COSE BLOB can use a different map order. Verify
	// that login reads it directly and never rewrites it during counter updates.
	f.exec("UPDATE account_passkeys SET public_key=? WHERE credential_id=?", key.cose, b64(key.id))
	for _, scenario := range []struct {
		name, origin string
		flags        byte
		want         int
	}{{"valid", authOrigin, 0x05, 200}, {"zero-counter-repeat", authOrigin, 0x05, 200}, {"wrong-origin", "https://evil.example", 0x05, 400}, {"missing-uv", authOrigin, 0x01, 400}} {
		client := f.client()
		options := f.request(client, "POST", "/api/auth/passkeys/options", nil, "")
		requireStatus(t, options, 200)
		public := options.data["options"].(map[string]any)
		response := key.assertion(t, mapString(public, "challenge"), scenario.origin, account, 0, scenario.flags)
		verified := f.request(client, "POST", "/api/auth/passkeys/verify", map[string]any{"challengeId": options.data["challengeId"], "response": response}, "")
		requireStatus(t, verified, scenario.want)
		if scenario.want == 200 {
			requireCode(t, f.request(client, "POST", "/api/auth/passkeys/verify", map[string]any{"challengeId": options.data["challengeId"], "response": response}, ""), 400, "CHALLENGE_INVALID")
		}
	}
	// A registered passkey remains usable when TOTP encryption material is absent.
	f.keyring.Store(nil)
	client := f.client()
	options = f.request(client, "POST", "/api/auth/passkeys/options", nil, "")
	requireStatus(t, options, 200)
	public = options.data["options"].(map[string]any)
	verified := f.request(client, "POST", "/api/auth/passkeys/verify", map[string]any{"challengeId": options.data["challengeId"], "response": key.assertion(t, mapString(public, "challenge"), authOrigin, account, 1, 0x05)}, "")
	requireStatus(t, verified, 200)
	if !bytes.Equal([]byte(f.one("SELECT public_key FROM account_passkeys WHERE credential_id=?", b64(key.id)).String("public_key")), key.cose) {
		t.Fatal("legacy COSE bytes rewritten during login")
	}
}

func TestOfflineRecoveryAndKeyRotationPreserveFactor(t *testing.T) {
	f := newFixture(t, nil, nil)
	client := f.client()
	login := f.login(client, "owner", testPassword)
	secret, _, session := f.enableTOTP(client, mapString(login.data, "csrfToken"))
	account := mapString(session, "accountId")
	oldRing := f.keyring.Load()
	key2 := make([]byte, 32)
	for i := range key2 {
		key2[i] = byte(31 - i)
	}
	f.keyring.Store(&Keyring{Active: "second", Keys: map[string][]byte{"test-key": oldRing.Keys["test-key"], "second": key2}})
	count, err := f.s.RotateEncryptionForOwner(context.Background(), "owner")
	if err != nil || count != 1 {
		t.Fatalf("rotation: %d %v", count, err)
	}
	row := f.one("SELECT * FROM account_totp WHERE account_id=?", account)
	if row.String("key_id") != "second" {
		t.Fatal("factor not rotated")
	}
	plain, err := cryptox.OpenSecret(key2, account, "totp", "second", row.String("encrypted_secret"))
	if err != nil || plain != secret {
		t.Fatal("rotated factor unreadable")
	}
	f.keyring.Store(&Keyring{Active: "second", Keys: map[string][]byte{"second": key2}})
	if err := f.s.ResetAfterRestore(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RecoverAccount(context.Background(), "unknown", "owner", nil, true); err == nil {
		t.Fatal("unknown owner unlocked restored login")
	}
	if _, err := f.s.RecoverAccount(context.Background(), "owner", "owner", []string{"unrecognized"}, true); err == nil {
		t.Fatal("unknown recovery factor accepted")
	}
	result, err := f.s.RecoverAccount(context.Background(), "owner", "owner", nil, true)
	if err != nil || result["restoreConfirmed"] != true {
		t.Fatalf("restore confirmation: %v", err)
	}
	if f.one("SELECT count(*) n FROM account_totp").Int("n") != 1 {
		t.Fatal("confirmation removed factor")
	}
	f.clock.Add(30)
	client = f.client()
	start := f.login(client, "owner", testPassword)
	requireStatus(t, start, 200)
	verified := f.request(client, "POST", "/api/auth/mfa/verify", map[string]any{"challengeId": start.data["challengeId"], "code": totpAt(secret, f.clock.Load())}, "")
	requireStatus(t, verified, 200)
}

func TestDeleteAccountTransfersSourcesAndPreservesUnknownUploads(t *testing.T) {
	f := newFixture(t, nil, nil)
	owner := f.client()
	login := f.login(owner, "owner", testPassword)
	csrf := mapString(login.data, "csrfToken")
	ownerID := mapString(login.data, "accountId")
	created := f.request(owner, "POST", "/api/admin/accounts", map[string]any{"username": "writer", "password": "synthetic-writer-password", "currentPassword": testPassword}, csrf)
	requireStatus(t, created, 201)
	id := mapString(created.data, "id")
	source, version, job, upload := database.MustID(), database.MustID(), database.MustID(), database.MustID()
	stamp := f.s.now()
	f.exec("INSERT INTO asset_sources(id,account_id,name,mime,kind,size,sha256,path,alt,group_name,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)", source, id, "test.pdf", "application/pdf", "document", 12, "synthetic-digest", "synthetic/path", "", "", stamp)
	f.exec("INSERT INTO asset_versions(id,source_id,recipe,processor_version,identity,state,created_at) VALUES(?,?,?,?,?,?,?)", version, source, "{}", "test-processor", database.MustID(), "uploading", stamp)
	f.exec("INSERT INTO asset_jobs(id,version_id,actor_id,username,security_version,permissions_version,state,created_at,updated_at,lease_owner,lease_until) VALUES(?,?,?,?,?,?,?,?,?,?,?)", job, version, id, "writer", 1, 1, "uploading", stamp, stamp, "old-worker", f.clock.Load()*1000+10000)
	f.exec("INSERT INTO asset_uploads(id,account_id,request_hash,name,mime,size,sha256,alt,group_name,state,source_id,job_id,expires_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)", upload, id, "request-hash", "test.pdf", "application/pdf", 12, "synthetic-digest", "", "", "uploading", source, job, stamp, stamp)
	requireCode(t, f.request(owner, "DELETE", "/api/admin/accounts/writer", map[string]any{"currentPassword": testPassword}, csrf), 409, "TRANSFER_REQUIRED")
	requireStatus(t, f.request(owner, "DELETE", "/api/admin/accounts/writer", map[string]any{"currentPassword": testPassword, "transferTo": ownerID}, csrf), 200)
	for _, table := range []string{"asset_jobs", "asset_versions", "asset_uploads"} {
		column, identity := "id", job
		if table == "asset_versions" {
			identity = version
		}
		if table == "asset_uploads" {
			identity = upload
		}
		row := f.one("SELECT state FROM "+table+" WHERE "+column+"=?", identity)
		if row.String("state") != "unknown" {
			t.Fatalf("%s lost uncertain upload", table)
		}
	}
	if f.one("SELECT lease_owner FROM asset_jobs WHERE id=?", job).String("lease_owner") != "" {
		t.Fatal("disabled account retained upload lease")
	}
	if row := f.one("SELECT account_id,revision FROM asset_sources WHERE id=?", source); row.String("account_id") != ownerID || row.Int("revision") != 2 {
		t.Fatal("source ownership not transferred")
	}
}

func TestUnknownAccountSpendsTheSamePasswordWork(t *testing.T) {
	f := newFixture(t, nil, nil)
	client := f.client()
	// An absent account and a wrong password are indistinguishable to the client.
	absent := f.login(client, "absent", "synthetic-absent-password")
	requireCode(t, absent, 401, "AUTH_INVALID")
	wrong := f.login(f.client(), "owner", "synthetic-absent-password")
	requireCode(t, wrong, 401, "AUTH_INVALID")
	if f.one("SELECT count(*) n FROM security_events WHERE event='login_failed' AND account_id NOT IN (SELECT id FROM account_ids)").Int("n") != 0 {
		t.Fatal("absent account recorded a failure event")
	}
	// The fixed probe hash only ever costs time; it cannot authenticate.
	valid, err := cryptox.VerifyPassword(dummyPassword, dummyPasswordHash)
	if err != nil || !valid {
		t.Fatal("dummy password hash does not match its probe password", err)
	}
	valid, err = cryptox.VerifyPassword(testPassword, dummyPasswordHash)
	if err != nil || valid {
		t.Fatal("dummy password hash accepted a stored credential", err)
	}
	probe := f.login(f.client(), "absent", dummyPassword)
	requireCode(t, probe, 401, "AUTH_INVALID")
}

func TestFinishRecheckRunsWithoutBodyEOF(t *testing.T) {
	var f *securityFixture
	f = newFixture(t, nil, func(mux *http.ServeMux, s *Service) {
		mux.Handle("PUT /api/admin/settings", s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A stream that stays open never reports EOF, so the deferred
			// recheck is only reachable through the explicit call.
			if _, e := io.Copy(io.Discard, io.LimitReader(r.Body, 4)); e != nil {
				WriteError(w, e)
				return
			}
			f.exec("UPDATE account_profiles SET status='disabled' WHERE role='owner'")
			if e := FinishRecheck(r); e != nil {
				WriteError(w, e)
				return
			}
			WriteError(w, failure(500, "RECHECK_SKIPPED", "recheck must reject the changed account"))
		})))
	})
	client := f.client()
	login := f.login(client, "owner", testPassword)
	requireStatus(t, login, 200)
	r, err := http.NewRequest("PUT", f.server.URL+"/api/admin/settings", &slowStream{})
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Origin", authOrigin)
	r.Header.Set("Content-Type", "application/octet-stream")
	r.Header.Set("X-CSRF-Token", mapString(login.data, "csrfToken"))
	response, e := client.Do(r)
	if e != nil {
		t.Fatal(e)
	}
	defer response.Body.Close()
	raw := map[string]any{}
	json.NewDecoder(response.Body).Decode(&raw)
	body, _ := raw["error"].(map[string]any)
	if response.StatusCode != 401 || body["code"] != "ACCOUNT_UNAVAILABLE" {
		t.Fatal("streamed request skipped the permission recheck", response.StatusCode, raw)
	}
}

// slowStream delivers a fixed prefix and only reports EOF later, like an upload
// that is still arriving when the handler reaches its last read.
type slowStream struct{ sent bool }

func (s *slowStream) Read(p []byte) (int, error) {
	if s.sent {
		time.Sleep(150 * time.Millisecond)
		return 0, io.EOF
	}
	s.sent = true
	return copy(p, []byte("data")), nil
}
