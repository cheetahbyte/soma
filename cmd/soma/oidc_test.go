package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/server"
)

type oidcFixture struct {
	login      *oidcLogin
	app        *httptest.Server
	idp        *httptest.Server
	client     *http.Client
	claims     map[string]any
	challenge  string
	tokenCalls int
	badKey     bool
}

func newOIDCFixture(t *testing.T) *oidcFixture {
	t.Helper()
	f := &oidcFixture{client: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	f.idp = httptest.NewServer(mux)
	t.Cleanup(f.idp.Close)
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.idp.URL, "authorization_endpoint": f.idp.URL + "/authorize", "token_endpoint": f.idp.URL + "/token",
			"jwks_uri": f.idp.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{
			"kty": "RSA", "kid": "test", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		f.tokenCalls++
		r.ParseForm()
		id, secret, ok := r.BasicAuth()
		if !ok || id != "soma-test" || secret != "test-secret" || r.Form.Get("code") != "test-code" ||
			r.Form.Get("redirect_uri") != f.login.config.RedirectURL ||
			server.ComputePKCEChallenge(r.Form.Get("code_verifier")) != f.challenge {
			http.Error(w, "invalid exchange", http.StatusBadRequest)
			return
		}
		claims, _ := json.Marshal(f.claims)
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"test"}`))
		unsigned := header + "." + base64.RawURLEncoding.EncodeToString(claims)
		sum := sha256.Sum256([]byte(unsigned))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Error(err)
			return
		}
		if f.badKey {
			signature[0] ^= 1
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"access_token": "unused-provider-access-token", "token_type": "Bearer", "expires_in": 300,
			"id_token": unsigned + "." + base64.RawURLEncoding.EncodeToString(signature),
		})
	})
	root := t.TempDir()
	if name, err := server.OIDCUser(root, f.idp.URL, "leo-subject", "leo"); err != nil || name != "leo" {
		t.Fatalf("leo's account = %q, %v", name, err)
	}
	f.app = httptest.NewUnstartedServer(nil)
	t.Setenv("SOMA_OIDC_ISSUER", f.idp.URL)
	t.Setenv("SOMA_OIDC_CLIENT_ID", "soma-test")
	t.Setenv("SOMA_OIDC_CLIENT_SECRET", "test-secret")
	t.Setenv("SOMA_OIDC_REDIRECT_URL", "http://"+f.app.Listener.Addr().String()+oidcCallbackPath)
	f.login, err = oidcFromEnv(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	multi, err := server.NewMulti(server.MultiOptions{Root: root, BrowserUser: f.login.browserUser, BrowserLoginURL: oidcLoginPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { multi.Shutdown(context.Background()) })
	f.app.Config.Handler = f.login.wrap(multi.Handler())
	f.app.Start()
	t.Cleanup(f.app.Close)
	return f
}

func (f *oidcFixture) request(t *testing.T, method, path string, body url.Values, cookies ...*http.Cookie) *http.Response {
	t.Helper()
	r, err := http.NewRequest(method, f.app.URL+path, strings.NewReader(body.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", f.app.URL)
	}
	for _, cookie := range cookies {
		r.AddCookie(cookie)
	}
	resp, err := f.client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func (f *oidcFixture) start(t *testing.T, returnTo string) (*http.Cookie, url.Values) {
	t.Helper()
	resp := f.request(t, "GET", oidcLoginPath+"?"+url.Values{"return_to": {returnTo}}.Encode(), nil)
	if resp.StatusCode != http.StatusFound || len(resp.Cookies()) != 1 {
		t.Fatalf("login status %d, want redirect with flow cookie", resp.StatusCode)
	}
	authorize, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := authorize.Query()
	if q.Get("scope") != "openid profile" || q.Get("nonce") == "" || q.Get("state") == "" || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("missing OIDC/PKCE parameters: %v", q)
	}
	f.challenge = q.Get("code_challenge")
	f.claims = map[string]any{
		"iss": f.idp.URL, "sub": "leo-subject", "aud": "soma-test", "nonce": q.Get("nonce"),
		"exp": time.Now().Add(time.Minute).Unix(), "iat": time.Now().Unix(),
		"preferred_username": "laura", // Never used to choose the local account.
	}
	return resp.Cookies()[0], url.Values{"state": {q.Get("state")}, "code": {"test-code"}}
}

func TestOIDCLoginToExistingAccount(t *testing.T) {
	f := newOIDCFixture(t)
	params := url.Values{
		"response_type": {"code"}, "client_id": {"axon"}, "redirect_uri": {"http://127.0.0.1:12345/callback"},
		"code_challenge": {server.ComputePKCEChallenge("client-verifier")}, "code_challenge_method": {"S256"}, "state": {"client-state"},
	}
	returnTo := "/oauth/authorize?" + params.Encode()
	flow, callback := f.start(t, returnTo)
	resp := f.request(t, "GET", oidcCallbackPath+"?"+callback.Encode(), nil, flow)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != returnTo {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("callback status %d: %s", resp.StatusCode, b)
	}
	var session *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == f.login.cookieName("session") {
			session = c
		}
	}
	if session == nil || !session.HttpOnly || session.SameSite != http.SameSiteLaxMode {
		t.Fatal("missing protected session cookie")
	}
	resp = f.request(t, "GET", returnTo, nil, session)
	if policy := resp.Header.Get("Referrer-Policy"); policy != "same-origin" {
		t.Fatalf("consent referrer policy %q would suppress the browser form's Origin header", policy)
	}
	page, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(page), "leo") || strings.Contains(string(page), `type="password"`) {
		t.Fatalf("consent did not use linked local account: %s", page)
	}
	resp = f.request(t, "POST", "/oauth/authorize", params, session)
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("approval status %d", resp.StatusCode)
	}
	redirect, _ := url.Parse(resp.Header.Get("Location"))
	if redirect.Query().Get("state") != "client-state" {
		t.Fatal("lost client state")
	}
	tokenParams := url.Values{
		"grant_type": {"authorization_code"}, "code": {redirect.Query().Get("code")}, "client_id": {"axon"},
		"redirect_uri": {params.Get("redirect_uri")}, "code_verifier": {"client-verifier"},
	}
	resp = f.request(t, "POST", "/oauth/token", tokenParams)
	var token struct{ AccessToken, User string }
	// Use the wire field names explicitly: this must be a Soma token, not an IdP token.
	var result map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	token.AccessToken, token.User = result["access_token"], result["user"]
	if resp.StatusCode != http.StatusOK || token.User != "leo" || token.AccessToken == "" || token.AccessToken == "unused-provider-access-token" {
		t.Fatalf("wrong issued token: HTTP %d user %q", resp.StatusCode, token.User)
	}
	stored, err := server.LoadTokens(server.UserDir(f.login.root, "leo"))
	if err != nil || len(stored.Tokens) != 1 || stored.Tokens[0].TokenHash != server.HashToken(token.AccessToken) {
		t.Fatal("token was not stored under existing leo account")
	}
	if err := server.RemoveUser(f.login.root, "leo", false); err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequest("GET", f.app.URL, nil)
	r.AddCookie(session)
	if user, err := f.login.browserUser(r); err != nil || user != "" {
		t.Fatal("removing the account must invalidate the browser identity without blocking login")
	}
	for _, path := range []string{returnTo, "/oauth/device?user_code=ABCD-EFGH"} {
		resp := f.request(t, "GET", path, nil, session)
		page, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(page), "Sign in") || strings.Contains(string(page), "Approve as leo") {
			t.Fatal("revoked session blocked browser recovery")
		}
	}
	// Signing in again creates a new account (leo's folder is kept, so it is
	// leo-2); the old session must not reach it.
	if name, err := server.OIDCUser(f.login.root, f.idp.URL, "leo-subject", "leo"); err != nil || name != "leo-2" {
		t.Fatalf("new account = %q, %v", name, err)
	}
	if user, err := f.login.browserUser(r); err != nil || user != "" {
		t.Fatal("old session reached the new account")
	}
}

func TestOIDCFirstSignInCreatesAccount(t *testing.T) {
	for _, tc := range []struct{ subject, preferred, want string }{
		{"noah-subject", "Noah", "noah"},
		// A taken name never reaches the existing account.
		{"other-subject", "leo", "leo-2"},
	} {
		f := newOIDCFixture(t)
		var device map[string]any
		if err := json.NewDecoder(f.request(t, "POST", "/oauth/device", url.Values{"client_id": {"callosum"}, "label": {"studio"}}).Body).Decode(&device); err != nil {
			t.Fatal(err)
		}
		// The link's code survives the round trip through the identity provider.
		returnTo := strings.TrimPrefix(device["verification_uri_complete"].(string), f.app.URL)
		flow, callback := f.start(t, returnTo)
		f.claims["sub"], f.claims["preferred_username"] = tc.subject, tc.preferred
		resp := f.request(t, "GET", oidcCallbackPath+"?"+callback.Encode(), nil, flow)
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != returnTo {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s: callback status %d: %s", tc.want, resp.StatusCode, b)
		}
		var session *http.Cookie
		for _, c := range resp.Cookies() {
			if c.Name == f.login.cookieName("session") {
				session = c
			}
		}
		page, _ := io.ReadAll(f.request(t, "GET", returnTo, nil, session).Body)
		if !strings.Contains(string(page), "Approve as "+tc.want) || !strings.Contains(string(page), device["user_code"].(string)) || !strings.Contains(string(page), "studio") {
			t.Fatalf("%s: consent page: %s", tc.want, page)
		}
		store, err := server.LoadUsers(f.login.root)
		if err != nil {
			t.Fatal(err)
		}
		if link := store.Users[tc.want].OIDC; link == nil || link.Issuer != f.idp.URL || link.Subject != tc.subject {
			t.Fatalf("%s: account = %+v", tc.want, store.Users[tc.want])
		}
		if link := store.Users["leo"].OIDC; link == nil || link.Subject != "leo-subject" {
			t.Fatal("leo's account changed")
		}
	}
}

func TestOIDCRejectsInvalidLogin(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*oidcFixture, *http.Cookie, url.Values)
		status int
	}{
		{"state", func(f *oidcFixture, c *http.Cookie, q url.Values) { q.Set("state", "wrong") }, 400},
		{"cookie", func(f *oidcFixture, c *http.Cookie, q url.Values) { c.Value = "tampered" }, 400},
		{"nonce", func(f *oidcFixture, c *http.Cookie, q url.Values) { f.claims["nonce"] = "wrong" }, 401},
		{"issuer", func(f *oidcFixture, c *http.Cookie, q url.Values) { f.claims["iss"] = "https://evil.example" }, 401},
		{"audience", func(f *oidcFixture, c *http.Cookie, q url.Values) { f.claims["aud"] = "other-client" }, 401},
		{"expiry", func(f *oidcFixture, c *http.Cookie, q url.Values) {
			f.claims["exp"] = time.Now().Add(-time.Hour).Unix()
		}, 401},
		{"signature", func(f *oidcFixture, c *http.Cookie, q url.Values) { f.badKey = true }, 401},
		{"provider-denied", func(f *oidcFixture, c *http.Cookie, q url.Values) { q.Set("error", "access_denied") }, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOIDCFixture(t)
			cookie, q := f.start(t, "/oauth/device?user_code=ABCD-EFGH")
			tc.mutate(f, cookie, q)
			resp := f.request(t, "GET", oidcCallbackPath+"?"+q.Encode(), nil, cookie)
			if resp.StatusCode != tc.status {
				t.Fatalf("got %d, want %d", resp.StatusCode, tc.status)
			}
			for _, cookie := range resp.Cookies() {
				if cookie.Name == f.login.cookieName("session") && cookie.MaxAge >= 0 {
					t.Fatal("failed login issued a session")
				}
			}
			if (tc.name == "state" || tc.name == "cookie" || tc.name == "provider-denied") && f.tokenCalls != 0 {
				t.Fatal("invalid callback reached token endpoint")
			}
		})
	}
}

func TestOIDCCookieAndReturnBoundaries(t *testing.T) {
	f := newOIDCFixture(t)
	for _, raw := range []string{"https://evil.example/oauth/device", "//evil.example/oauth/device", "/other", "/oauth/device#fragment", "/oauth/%64evice", "/oauth/device?x=" + strings.Repeat("a", 1500)} {
		if resp := f.request(t, "GET", oidcLoginPath+"?"+url.Values{"return_to": {raw}}.Encode(), nil); resp.StatusCode != 400 {
			t.Errorf("return_to %q allowed", raw)
		}
	}
	for _, kind := range []string{"flow", "session"} {
		w := httptest.NewRecorder()
		if err := f.login.setCookie(w, nil, kind, oidcCookie{Expires: time.Now().Add(-time.Second).Unix()}); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(w.Result().Cookies()[0])
		if _, err := f.login.readCookie(r, kind); err == nil {
			t.Fatal("expired cookie accepted")
		}
	}
	f.login.secure = true
	w := httptest.NewRecorder()
	if err := f.login.setCookie(w, nil, "session", oidcCookie{Expires: time.Now().Add(time.Minute).Unix()}); err != nil {
		t.Fatal(err)
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.Secure || !cookie.HttpOnly || cookie.Path != "/" || cookie.Domain != "" || !strings.HasPrefix(cookie.Name, "__Host-") {
		t.Fatal("production cookie lacks host-only security properties")
	}
	r := httptest.NewRequest("GET", "/", nil)
	cookie.Name = f.login.cookieName("flow")
	r.AddCookie(cookie)
	if _, err := f.login.readCookie(r, "flow"); err == nil {
		t.Fatal("session cookie accepted as flow cookie")
	}
}

func TestOIDCConfiguration(t *testing.T) {
	for _, name := range []string{"SOMA_OIDC_ISSUER", "SOMA_OIDC_CLIENT_ID", "SOMA_OIDC_CLIENT_SECRET", "SOMA_OIDC_REDIRECT_URL"} {
		t.Setenv(name, "")
	}
	if login, err := oidcFromEnv(context.Background(), t.TempDir()); err != nil || login != nil {
		t.Fatal("OIDC must be disabled by default")
	}
	t.Setenv("SOMA_OIDC_ISSUER", "https://sso.example/application/o/soma/")
	if _, err := oidcFromEnv(context.Background(), t.TempDir()); err == nil {
		t.Fatal("partial OIDC configuration accepted")
	}
	t.Setenv("SOMA_OIDC_CLIENT_ID", "test")
	t.Setenv("SOMA_OIDC_CLIENT_SECRET", "secret")
	for _, redirect := range []string{"http://soma.example/oauth/oidc/callback", "https://soma.example/wrong", "https://soma.example/oauth/oidc/callback?query=1"} {
		t.Setenv("SOMA_OIDC_REDIRECT_URL", redirect)
		if _, err := oidcFromEnv(context.Background(), t.TempDir()); err == nil {
			t.Errorf("bad redirect accepted: %s", redirect)
		}
	}
}
