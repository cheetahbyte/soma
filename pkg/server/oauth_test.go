package server_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/server"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func noRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// setupMultiOAuthServer starts a server whose SSO session is the test-user
// cookie, with accounts alice and bob and a client token for each.
func setupMultiOAuthServer(t *testing.T) (root string, ts *httptest.Server, aliceTok, bobTok string) {
	t.Helper()
	root = t.TempDir()
	baseModels := map[string]any{
		"providers": map[string]any{
			"fake": map[string]any{
				"api":     "openai-responses",
				"baseUrl": "http://127.0.0.1:1",
				"apiKey":  "dummy",
				"models":  []map[string]any{{"id": "m1", "contextWindow": 8000}},
			},
		},
	}
	b, _ := json.Marshal(baseModels)
	if err := os.WriteFile(filepath.Join(root, "models.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	aliceTok, err = server.AddTestUser(root, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bobTok, err = server.AddTestUser(root, "bob")
	if err != nil {
		t.Fatal(err)
	}
	multi, err := server.NewMulti(server.MultiOptions{
		Root: root,
		BrowserUser: func(r *http.Request) (string, error) {
			c, err := r.Cookie("test-user")
			if err != nil {
				return "", nil
			}
			return c.Value, nil
		},
		BrowserLoginURL: "/sso",
	})
	if err != nil {
		t.Fatalf("NewMulti: %v", err)
	}
	t.Cleanup(func() { _ = multi.Shutdown(context.Background()) })
	ts = httptest.NewServer(multi.Handler())
	t.Cleanup(ts.Close)
	return root, ts, aliceTok, bobTok
}

// approve posts an approval form from this origin, signed in as user unless
// user is empty.
func approve(t *testing.T, hc *http.Client, ts *httptest.Server, path, user string, form url.Values) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", ts.URL)
	if user != "" {
		req.AddCookie(&http.Cookie{Name: "test-user", Value: user})
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func authedReq(t *testing.T, method, rawURL, tok string, body []byte) *http.Response {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, r)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestOAuthPKCEFlow(t *testing.T) {
	_, ts, _, _ := setupMultiOAuthServer(t)
	hc := noRedirectClient()

	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk-extra-entropy-12345"
	challenge := server.ComputePKCEChallenge(verifier)
	redirectURI := "http://127.0.0.1:43210/callback"

	// 1. Non-loopback and malformed redirect_uri values are rejected with 400.
	badRedirects := []string{
		"https://evil.example/callback",
		"http://evil.example:8080/callback",
		"http://127.0.0.1/callback", // missing port
		"http://user@127.0.0.1:8080/callback",
		"http://127.0.0.1:8080/callback#frag",
		"javascript:alert(1)",
	}
	for _, bad := range badRedirects {
		q := url.Values{
			"response_type":         {"code"},
			"client_id":             {"axon"},
			"redirect_uri":          {bad},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
		}
		resp, err := hc.Get(ts.URL + "/oauth/authorize?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET /oauth/authorize with redirect_uri=%q status = %d, want 400", bad, resp.StatusCode)
		}
	}

	// 2. GET /oauth/authorize without a session offers only SSO.
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {"axon"},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"st-123"},
		"label":                 {"macbook"},
	}
	resp, err := hc.Get(ts.URL + "/oauth/authorize?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	htmlBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /oauth/authorize status = %d, want 200", resp.StatusCode)
	}
	htmlStr := string(htmlBytes)
	if !strings.Contains(htmlStr, "axon") || !strings.Contains(htmlStr, "macbook") || !strings.Contains(htmlStr, "Sign in") ||
		strings.Contains(htmlStr, `name="password"`) || strings.Contains(htmlStr, `name="username"`) {
		t.Fatalf("GET /oauth/authorize without a session: %s", htmlStr)
	}

	// 3. POST /oauth/authorize without a session returns 401, even with a password.
	form := url.Values{
		"response_type":         {"code"},
		"client_id":             {"axon"},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"st-123"},
		"label":                 {"macbook"},
		"username":              {"alice"},
		"password":              {"alice-secret-pw"},
	}
	resp = approve(t, hc, ts, "/oauth/authorize", "", form)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /oauth/authorize without a session status = %d, want 401", resp.StatusCode)
	}
	form.Del("username")
	form.Del("password")

	// 4. Happy path signed in -> 302 with code & state -> exchange for token.
	resp = approve(t, hc, ts, "/oauth/authorize", "alice", form)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /oauth/authorize signed in status = %d, want 302", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	code := loc.Query().Get("code")
	if code == "" || loc.Query().Get("state") != "st-123" {
		t.Fatalf("unexpected redirect location: %s", loc)
	}

	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
		"client_id":     {"axon"},
	}
	resp, err = hc.PostForm(ts.URL+"/oauth/token", tokForm)
	if err != nil {
		t.Fatal(err)
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		TokenID     string `json:"token_id"`
		User        string `json:"user"`
		Client      string `json:"client"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tokResp); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /oauth/token status = %d, want 200", resp.StatusCode)
	}
	if tokResp.AccessToken == "" || tokResp.TokenType != "Bearer" || !strings.HasPrefix(tokResp.TokenID, "tok_") || tokResp.User != "alice" || tokResp.Client != "axon" {
		t.Fatalf("unexpected token response: %+v", tokResp)
	}

	// Verify /v1/whoami with the minted OAuth token.
	resp = authedReq(t, http.MethodGet, ts.URL+"/v1/whoami", tokResp.AccessToken, nil)
	var who struct {
		User    string `json:"user"`
		Client  string `json:"client"`
		TokenID string `json:"token_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&who)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || who.User != "alice" || who.Client != "axon" || who.TokenID != tokResp.TokenID {
		t.Fatalf("whoami = (%d, %+v), want 200 alice/axon/%s", resp.StatusCode, who, tokResp.TokenID)
	}

	// 5. Code replay is rejected.
	resp, err = hc.PostForm(ts.URL+"/oauth/token", tokForm)
	if err != nil {
		t.Fatal(err)
	}
	var errResp map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&errResp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || errResp["error"] != "invalid_grant" {
		t.Fatalf("code replay = (%d, %v), want 400 invalid_grant", resp.StatusCode, errResp)
	}

	// 6. Wrong code_verifier is rejected.
	resp = approve(t, hc, ts, "/oauth/authorize", "alice", form)
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("second POST /oauth/authorize status = %d, want 302", resp.StatusCode)
	}
	loc2, _ := url.Parse(resp.Header.Get("Location"))
	code2 := loc2.Query().Get("code")

	badTokBody, _ := json.Marshal(map[string]string{
		"grant_type":    "authorization_code",
		"code":          code2,
		"code_verifier": "wrong-verifier",
		"redirect_uri":  redirectURI,
		"client_id":     "axon",
	})
	resp, err = hc.Post(ts.URL+"/oauth/token", "application/json", bytes.NewReader(badTokBody))
	if err != nil {
		t.Fatal(err)
	}
	errResp = nil
	_ = json.NewDecoder(resp.Body).Decode(&errResp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || errResp["error"] != "invalid_grant" {
		t.Fatalf("wrong verifier = (%d, %v), want 400 invalid_grant", resp.StatusCode, errResp)
	}
}

func TestOAuthDeviceFlow(t *testing.T) {
	_, ts, _, _ := setupMultiOAuthServer(t)

	// 1. Initiate device flow.
	initBody, _ := json.Marshal(map[string]string{
		"client_id": "crumble",
		"label":     "ssh-box",
	})
	resp, err := http.Post(ts.URL+"/oauth/device", "application/json", bytes.NewReader(initBody))
	if err != nil {
		t.Fatal(err)
	}
	var devResp struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&devResp); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /oauth/device status = %d, want 200", resp.StatusCode)
	}
	if len(devResp.DeviceCode) != 64 || len(devResp.UserCode) != 9 || devResp.UserCode[4] != '-' ||
		!strings.HasSuffix(devResp.VerificationURI, "/oauth/device") || devResp.ExpiresIn != 600 || devResp.Interval != 2 {
		t.Fatalf("unexpected device response: %+v", devResp)
	}

	// 2. Poll before approval -> authorization_pending.
	pollBody, _ := json.Marshal(map[string]string{
		"grant_type":  "urn:ietf:params:oauth:grant-type:device_code",
		"device_code": devResp.DeviceCode,
		"client_id":   "crumble",
	})
	resp, err = http.Post(ts.URL+"/oauth/token", "application/json", bytes.NewReader(pollBody))
	if err != nil {
		t.Fatal(err)
	}
	var errResp map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&errResp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || errResp["error"] != "authorization_pending" {
		t.Fatalf("poll before approval = (%d, %v), want 400 authorization_pending", resp.StatusCode, errResp)
	}

	// 3. GET /oauth/device renders HTML form.
	resp, err = http.Get(ts.URL + "/oauth/device")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /oauth/device status = %d, want 200", resp.StatusCode)
	}

	// 4. Approval needs a session; a password is ignored. Then approve signed
	// in as bob (lowercase code without hyphen).
	userCode := strings.ToLower(strings.ReplaceAll(devResp.UserCode, "-", ""))
	resp = approve(t, http.DefaultClient, ts, "/oauth/device", "", url.Values{"user_code": {userCode}, "username": {"bob"}, "password": {"x"}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /oauth/device without a session status = %d, want 401", resp.StatusCode)
	}
	resp = approve(t, http.DefaultClient, ts, "/oauth/device", "bob", url.Values{"user_code": {userCode}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /oauth/device approve status = %d, want 200", resp.StatusCode)
	}

	// 5. Poll again -> token issued.
	resp, err = http.Post(ts.URL+"/oauth/token", "application/json", bytes.NewReader(pollBody))
	if err != nil {
		t.Fatal(err)
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		TokenID     string `json:"token_id"`
		User        string `json:"user"`
		Client      string `json:"client"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tokResp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || tokResp.AccessToken == "" || tokResp.User != "bob" || tokResp.Client != "crumble" {
		t.Fatalf("device token exchange = (%d, %+v)", resp.StatusCode, tokResp)
	}

	// Verify token works on /v1/whoami.
	resp = authedReq(t, http.MethodGet, ts.URL+"/v1/whoami", tokResp.AccessToken, nil)
	var who map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&who)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || who["user"] != "bob" || who["client"] != "crumble" || who["token_id"] != tokResp.TokenID {
		t.Fatalf("whoami = (%d, %v)", resp.StatusCode, who)
	}

	// 6. Replay device_code is rejected.
	resp, err = http.Post(ts.URL+"/oauth/token", "application/json", bytes.NewReader(pollBody))
	if err != nil {
		t.Fatal(err)
	}
	errResp = nil
	_ = json.NewDecoder(resp.Body).Decode(&errResp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || errResp["error"] != "invalid_grant" {
		t.Fatalf("device_code replay = (%d, %v), want 400 invalid_grant", resp.StatusCode, errResp)
	}
}

func TestPerClientTokensLifecycleAndIsolation(t *testing.T) {
	_, ts, aliceTok, bobTok := setupMultiOAuthServer(t)

	// 1. Alice mints two tokens: axon (non-expiring) and glia-sandbox (non-expiring), plus a 1s expiring token.
	mint := func(authTok, client, label string, ttl int64) (id, tok string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"client":     client,
			"label":      label,
			"ttlSeconds": ttl,
		})
		resp := authedReq(t, http.MethodPost, ts.URL+"/v1/tokens", authTok, body)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("POST /v1/tokens status = %d, want 201: %s", resp.StatusCode, b)
		}
		var out struct {
			ID    string `json:"id"`
			Token string `json:"token"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out.ID, "tok_") || len(out.ID) != 20 || len(out.Token) != 64 {
			t.Fatalf("unexpected minted token: id=%q len(token)=%d", out.ID, len(out.Token))
		}
		return out.ID, out.Token
	}

	axonID, axonTok := mint(aliceTok, "axon", "laptop", 0)
	gliaID, gliaTok := mint(aliceTok, "glia-sandbox", "task-123", 0)
	_, shortTok := mint(aliceTok, "temp-worker", "ephemeral", 1)
	bobTokID, bobClientTok := mint(bobTok, "axon", "bob-laptop", 0)

	// 2. GET /v1/tokens lists Alice's tokens without hashes or plaintext.
	resp := authedReq(t, http.MethodGet, ts.URL+"/v1/tokens", axonTok, nil)
	rawList, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/tokens status = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(string(rawList), "tokenHash") || strings.Contains(string(rawList), axonTok) || strings.Contains(string(rawList), "sha256:") {
		t.Fatalf("GET /v1/tokens leaked secret material: %s", rawList)
	}
	if strings.Contains(string(rawList), bobTokID) {
		t.Fatalf("Alice's GET /v1/tokens included Bob's token: %s", rawList)
	}

	// 3. Both Alice tokens work on /v1/info and /v1/whoami.
	for _, tok := range []string{axonTok, gliaTok, shortTok} {
		r := authedReq(t, http.MethodGet, ts.URL+"/v1/info?upstream=fake", tok, nil)
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET /v1/info status = %d, want 200", r.StatusCode)
		}
	}

	// 4. Short-lived token expires after 1s.
	time.Sleep(1100 * time.Millisecond)
	resp = authedReq(t, http.MethodGet, ts.URL+"/v1/whoami", shortTok, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expired token status = %d, want 401", resp.StatusCode)
	}

	// 5. Alice revokes glia-sandbox -> immediately 401 on /v1/info and /v1/whoami; axon keeps working!
	resp = authedReq(t, http.MethodDelete, ts.URL+"/v1/tokens/"+gliaID, aliceTok, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /v1/tokens/%s status = %d, want 204", gliaID, resp.StatusCode)
	}

	resp = authedReq(t, http.MethodGet, ts.URL+"/v1/info?upstream=fake", gliaTok, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token /v1/info status = %d, want 401", resp.StatusCode)
	}
	resp = authedReq(t, http.MethodGet, ts.URL+"/v1/whoami", gliaTok, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked token /v1/whoami status = %d, want 401", resp.StatusCode)
	}

	// Alice's other client token (axon) still works!
	resp = authedReq(t, http.MethodGet, ts.URL+"/v1/whoami", axonTok, nil)
	var who map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&who)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || who["user"] != "alice" || who["token_id"] != axonID {
		t.Fatalf("axon token after revoking glia = (%d, %v), want 200 alice/%s", resp.StatusCode, who, axonID)
	}

	// 6. Multi-user isolation: Alice cannot revoke Bob's token, and Bob's token still works.
	resp = authedReq(t, http.MethodDelete, ts.URL+"/v1/tokens/"+bobTokID, axonTok, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("Alice revoking Bob's token status = %d, want 404", resp.StatusCode)
	}
	resp = authedReq(t, http.MethodGet, ts.URL+"/v1/whoami", bobClientTok, nil)
	who = nil
	_ = json.NewDecoder(resp.Body).Decode(&who)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || who["user"] != "bob" || who["token_id"] != bobTokID {
		t.Fatalf("Bob's token after Alice's revoke attempt = (%d, %v)", resp.StatusCode, who)
	}
}

// registrationListeners uses one router for the existing browser listener and
// the direct TLS listener, just as a deployment does.
func registrationListeners(t *testing.T, root string) (*httptest.Server, *httptest.Server) {
	t.Helper()
	m, err := server.NewMulti(server.MultiOptions{Root: root, BrowserUser: func(r *http.Request) (string, error) {
		c, err := r.Cookie("test-user")
		if err != nil {
			return "", nil
		}
		return c.Value, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	browser := httptest.NewServer(m.Handler())
	t.Cleanup(browser.Close)
	direct := httptest.NewUnstartedServer(m.Handler())
	direct.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert, SessionTicketsDisabled: true}
	direct.StartTLS()
	t.Cleanup(direct.Close)
	return browser, direct
}

func registrationKey(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, server.HashToken(string(parsed.RawSubjectPublicKeyInfo))
}

func registrationClient(t *testing.T, ts *httptest.Server, cert tls.Certificate) *http.Client {
	t.Helper()
	tr := ts.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig.Certificates = []tls.Certificate{cert}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func jsonRequest(t *testing.T, hc *http.Client, method, target, payload string, headers map[string]string) (int, string) {
	t.Helper()
	r, err := http.NewRequest(method, target, strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	resp, err := hc.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer closeAccountResponse(t, resp)
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

const startAuthorityJSON = `{"client_id":"callosum","label":"Home Mac","role":"enroll","credential_expires_at":0}`

type authorityStart struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	ApprovalID string `json:"approval_id"`
	Thumbprint string `json:"thumbprint"`
}

func startAuthority(t *testing.T, hc *http.Client, direct *httptest.Server) authorityStart {
	t.Helper()
	status, body := jsonRequest(t, hc, "POST", direct.URL+"/oauth/device/register", startAuthorityJSON, nil)
	var start authorityStart
	if err := json.Unmarshal([]byte(body), &start); status != 200 || err != nil || start.DeviceCode == "" || start.UserCode == "" || len(start.ApprovalID) != 64 || start.Thumbprint == "" {
		t.Fatalf("start authority: %d %s (%v)", status, body, err)
	}
	return start
}

func consentAuthority(t *testing.T, browser *httptest.Server, user string, d authorityStart) {
	t.Helper()
	form := url.Values{"user_code": {d.UserCode}, "approve_enrollment": {d.Thumbprint}, "account": {user}}
	resp := approve(t, http.DefaultClient, browser, "/oauth/device", user, form)
	defer closeAccountResponse(t, resp)
	if resp.StatusCode != 200 {
		t.Fatalf("browser consent: %d", resp.StatusCode)
	}
}

func TestEnrollmentRequiresExplicitBrowserConsentAndMatchingKey(t *testing.T) {
	root, _, _, _ := setupMultiOAuthServer(t)
	browser, direct := registrationListeners(t, root)
	key, fingerprint := registrationKey(t)
	other, _ := registrationKey(t)
	client := registrationClient(t, direct, key)
	wrongClient := registrationClient(t, direct, other)
	d := startAuthority(t, client, direct)
	poll := `{"device_code":"` + d.DeviceCode + `"}`
	check := func(hc *http.Client, status int, contains string) {
		t.Helper()
		got, body := jsonRequest(t, hc, "POST", direct.URL+"/oauth/device/complete", poll, nil)
		if got != status || !strings.Contains(body, contains) || strings.Contains(body, "access_token") {
			t.Fatalf("completion: %d %s", got, body)
		}
	}
	if d.Thumbprint != fingerprint {
		t.Fatal("start returned wrong SPKI fingerprint")
	}
	status, page := browse(t, browser, "GET", browser.URL+"/oauth/device?user_code="+d.UserCode, "alice", "", "")
	for _, want := range []string{"Home Mac", "alice", fingerprint, "approve_enrollment"} {
		if status != 200 || !strings.Contains(page, want) {
			t.Fatalf("preview missing %q (%d)", want, status)
		}
	}
	for _, user := range []string{"alice", ""} {
		resp := approve(t, http.DefaultClient, browser, "/oauth/device", user, url.Values{"user_code": {d.UserCode}})
		closeAccountResponse(t, resp)
		if resp.StatusCode < 400 {
			t.Fatal("ordinary device form approved enrollment")
		}
	}
	check(client, 400, "authorization_pending")
	consentAuthority(t, browser, "alice", d)
	if out := pollDevice(t, browser, "callosum", d.DeviceCode); out["error"] != "invalid_grant" {
		t.Fatalf("ordinary exchange: %v", out)
	}
	check(wrongClient, 400, "invalid_grant")
	check(client, 200, `"role":"enroll"`)
	check(client, 400, "invalid_grant")
	legacy := startDevice(t, browser, url.Values{"client_id": {"callosum"}, "scope": {"inference"}})
	status, _ = jsonRequest(t, client, "POST", direct.URL+"/oauth/device/complete", `{"device_code":"`+legacy.DeviceCode+`"}`, nil)
	if status != 400 {
		t.Fatalf("legacy code accepted by registration: %d", status)
	}
	_, _ = authorizeDevice(t, browser, "alice", "Legacy client", "inference")
}

func TestEnrollmentRequiresDirectFullTLS13(t *testing.T) {
	root, _, bearer, _ := setupMultiOAuthServer(t)
	browser, direct := registrationListeners(t, root)
	key, _ := registrationKey(t)
	client := registrationClient(t, direct, key)
	for _, tc := range []struct {
		hc      *http.Client
		origin  string
		headers map[string]string
	}{
		{http.DefaultClient, browser.URL, map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Client-Cert": "spoofed", "SSL-Client-Cert": "spoofed"}},
		{direct.Client(), direct.URL, nil},
		{client, direct.URL, map[string]string{"Authorization": "Bearer " + bearer}},
	} {
		for _, path := range []string{"register", "complete"} {
			status, _ := jsonRequest(t, tc.hc, "POST", tc.origin+"/oauth/device/"+path, startAuthorityJSON, tc.headers)
			if status != 404 {
				t.Fatalf("registration surface without acceptable TLS (%s): %d", path, status)
			}
		}
	}
	// An embedding server can accidentally enable tickets or TLS 1.2; the
	// application gate must reject those actual connections regardless.
	m, err := server.NewMulti(server.MultiOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	insecureTLS := httptest.NewUnstartedServer(m.Handler())
	insecureTLS.TLS = &tls.Config{MinVersion: tls.VersionTLS12, ClientAuth: tls.RequestClientCert}
	insecureTLS.StartTLS()
	t.Cleanup(insecureTLS.Close)
	old := registrationClient(t, insecureTLS, key)
	old.Transport.(*http.Transport).TLSClientConfig.MaxVersion = tls.VersionTLS12
	status, _ := jsonRequest(t, old, "POST", insecureTLS.URL+"/oauth/device/register", startAuthorityJSON, nil)
	if status != 404 {
		t.Fatalf("TLS 1.2 accepted: %d", status)
	}
	resumable := registrationClient(t, insecureTLS, key)
	tr := resumable.Transport.(*http.Transport)
	tr.TLSClientConfig.ClientSessionCache = tls.NewLRUClientSessionCache(1)
	d := startAuthority(t, resumable, insecureTLS)
	tr.CloseIdleConnections()
	resumed := false
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{TLSHandshakeDone: func(s tls.ConnectionState, err error) { resumed = err == nil && s.DidResume }})
	r, err := http.NewRequestWithContext(ctx, "POST", insecureTLS.URL+"/oauth/device/complete", strings.NewReader(`{"device_code":"`+d.DeviceCode+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := resumable.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	closeAccountResponse(t, resp)
	if !resumed || resp.StatusCode != 404 {
		t.Fatalf("resumed connection: resumed=%t code=%d", resumed, resp.StatusCode)
	}
}
