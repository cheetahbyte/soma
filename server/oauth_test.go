package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/server"
	"github.com/cheetahbyte/soma/wire"
)

func noRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func setupMultiOAuthServer(t *testing.T) (root string, ts *httptest.Server, aliceRootTok, bobRootTok string) {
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
	aliceRootTok, err = server.AddUser(root, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bobRootTok, err = server.AddUser(root, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := server.SetUserPassword(root, "alice", "alice-secret-pw"); err != nil {
		t.Fatal(err)
	}
	multi, err := server.NewMulti(server.MultiOptions{Root: root})
	if err != nil {
		t.Fatalf("NewMulti: %v", err)
	}
	t.Cleanup(func() { _ = multi.Shutdown(context.Background()) })
	ts = httptest.NewServer(multi.Handler())
	t.Cleanup(ts.Close)
	return root, ts, aliceRootTok, bobRootTok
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
	_, ts, aliceRootTok, _ := setupMultiOAuthServer(t)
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

	// 2. GET /oauth/authorize renders HTML approval form.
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
	if !strings.Contains(htmlStr, "axon") || !strings.Contains(htmlStr, "macbook") || !strings.Contains(htmlStr, "Approve") {
		t.Fatalf("GET /oauth/authorize missing expected fields in HTML: %s", htmlStr)
	}

	// 3. POST /oauth/authorize with wrong password returns 401.
	form := url.Values{
		"response_type":         {"code"},
		"client_id":             {"axon"},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"st-123"},
		"label":                 {"macbook"},
		"username":              {"alice"},
		"password":              {"wrong-pw"},
	}
	resp, err = hc.PostForm(ts.URL+"/oauth/authorize", form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /oauth/authorize wrong password status = %d, want 401", resp.StatusCode)
	}

	// 4. Happy path with password -> 302 with code & state -> exchange for token.
	form.Set("password", "alice-secret-pw")
	resp, err = hc.PostForm(ts.URL+"/oauth/authorize", form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /oauth/authorize valid password status = %d, want 302", resp.StatusCode)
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

	// 6. Wrong code_verifier is rejected (also approve with root token instead of password).
	form.Set("password", aliceRootTok)
	resp, err = hc.PostForm(ts.URL+"/oauth/authorize", form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("POST /oauth/authorize with root token status = %d, want 302", resp.StatusCode)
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
	_, ts, _, bobRootTok := setupMultiOAuthServer(t)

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

	// 4. Approve via browser form (Bob has no password set, uses root token; test lowercase without hyphen).
	resp, err = http.PostForm(ts.URL+"/oauth/device", url.Values{
		"user_code": {strings.ToLower(strings.ReplaceAll(devResp.UserCode, "-", ""))},
		"username":  {"bob"},
		"password":  {bobRootTok},
	})
	if err != nil {
		t.Fatal(err)
	}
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
	_, ts, aliceRootTok, bobRootTok := setupMultiOAuthServer(t)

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

	axonID, axonTok := mint(aliceRootTok, "axon", "laptop", 0)
	gliaID, gliaTok := mint(aliceRootTok, "glia-sandbox", "task-123", 0)
	_, shortTok := mint(aliceRootTok, "temp-worker", "ephemeral", 1)
	bobTokID, bobClientTok := mint(bobRootTok, "axon", "bob-laptop", 0)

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
	resp = authedReq(t, http.MethodDelete, ts.URL+"/v1/tokens/"+gliaID, aliceRootTok, nil)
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

func TestSingleUserTokensAndOAuth(t *testing.T) {
	root := t.TempDir()
	srv, err := server.New(server.Options{Root: root, Token: "single-root-token"})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	defer srv.Shutdown(context.Background())
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. OAuth2 PKCE in single-user mode approves with SOMA_TOKEN.
	hc := noRedirectClient()
	verifier := "single-user-verifier-string-with-high-entropy-0123456789"
	challenge := server.ComputePKCEChallenge(verifier)
	redirectURI := "http://localhost:54321/cb"

	resp, err := hc.PostForm(ts.URL+"/oauth/authorize", url.Values{
		"response_type":         {"code"},
		"client_id":             {"axon"},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"password":              {"single-root-token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("single-user POST /oauth/authorize status = %d, want 302", resp.StatusCode)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	code := loc.Query().Get("code")

	resp, err = hc.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
		"client_id":     {"axon"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		TokenID     string `json:"token_id"`
		Client      string `json:"client"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tokResp)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || tokResp.AccessToken == "" || tokResp.Client != "axon" {
		t.Fatalf("single-user token exchange = (%d, %+v)", resp.StatusCode, tokResp)
	}

	// 2. Single-user /v1/whoami and /v1/tokens work with the minted token.
	resp = authedReq(t, http.MethodGet, ts.URL+"/v1/whoami", tokResp.AccessToken, nil)
	var who map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&who)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || who["client"] != "axon" || who["token_id"] != tokResp.TokenID {
		t.Fatalf("single-user whoami = (%d, %v)", resp.StatusCode, who)
	}

	// 3. Revoke via DELETE /v1/tokens/{id} immediately invalidates it.
	resp = authedReq(t, http.MethodDelete, ts.URL+"/v1/tokens/"+tokResp.TokenID, "single-root-token", nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("single-user DELETE /v1/tokens status = %d, want 204", resp.StatusCode)
	}
	resp = authedReq(t, http.MethodGet, ts.URL+"/v1/whoami", tokResp.AccessToken, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("single-user revoked token status = %d, want 401", resp.StatusCode)
	}
}
