package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/cheetahbyte/soma/server"
)

func TestOAuthBrowserIdentity(t *testing.T) {
	root := t.TempDir()
	aliceToken, err := server.AddUser(root, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bobToken, err := server.AddUser(root, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := server.SetUserPassword(root, "bob", "bob-password"); err != nil {
		t.Fatal(err)
	}
	m, err := server.NewMulti(server.MultiOptions{
		Root:            root,
		BrowserLoginURL: "/auth/login?provider=trusted",
		BrowserUser: func(r *http.Request) (string, error) {
			c, err := r.Cookie("test-session")
			if err != nil {
				return "", nil
			}
			if c.Value == "error" {
				return "", errors.New("private session failure")
			}
			return c.Value, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	ts := httptest.NewServer(m.Handler())
	t.Cleanup(ts.Close)
	client := noRedirectClient()
	origin := ts.URL
	request := func(method, path, session string, form url.Values) (*http.Response, string) {
		t.Helper()
		var body io.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		}
		req, err := http.NewRequest(method, ts.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if form != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if method == http.MethodPost && origin != "" {
			req.Header.Set("Origin", origin)
		}
		if session != "" {
			req.AddCookie(&http.Cookie{Name: "test-session", Value: session})
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(b)
	}
	verifier := "trusted-browser-verifier-with-adequate-entropy-1234567890"
	params := url.Values{
		"response_type": {"code"}, "client_id": {"browser-test"},
		"redirect_uri":   {"http://127.0.0.1:43210/callback"},
		"code_challenge": {server.ComputePKCEChallenge(verifier)}, "code_challenge_method": {"S256"},
		"state": {"a&b=\"<state>"},
	}
	authorizePath := "/oauth/authorize?" + params.Encode()
	assertConsent := func(path string) {
		t.Helper()
		resp, body := request("GET", path, "alice", nil)
		if resp.StatusCode != 200 || !strings.Contains(body, "Approve as alice") || strings.Contains(body, `name="password"`) || strings.Contains(body, `name="username"`) {
			t.Fatalf("consent GET: %d %s", resp.StatusCode, body)
		}
	}
	assertLogin := func(body, target string) {
		t.Helper()
		expected := "/auth/login?" + url.Values{"provider": {"trusted"}, "return_to": {target}}.Encode()
		if !strings.Contains(body, `href="`+html.EscapeString(expected)+`"`) || !strings.Contains(body, "Sign in with SSO") {
			t.Fatalf("missing escaped SSO link %q in %s", expected, body)
		}
	}
	resp, body := request("GET", authorizePath, "", nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `name="password"`) {
		t.Fatalf("local form: %d %s", resp.StatusCode, body)
	}
	assertLogin(body, authorizePath)
	assertConsent(authorizePath)
	// A claimed form username cannot override the trusted cookie identity.
	params.Set("username", "bob")
	for _, badOrigin := range []string{"", "https://evil.example"} {
		origin = badOrigin
		resp, body = request("POST", "/oauth/authorize", "alice", params)
		if resp.StatusCode < 400 || resp.Header.Get("Location") != "" {
			t.Fatalf("unsafe authorize Origin %q accepted: %d %s", origin, resp.StatusCode, body)
		}
	}
	origin = ts.URL
	resp, body = request("POST", "/oauth/authorize", "alice", params)
	if resp.StatusCode != 302 {
		t.Fatalf("approve: %d %s", resp.StatusCode, body)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Query().Get("state") != params.Get("state") {
		t.Fatal("state lost")
	}
	exchange := func(form url.Values, wantUser string) {
		t.Helper()
		resp, body := request("POST", "/oauth/token", "", form)
		var tok struct {
			AccessToken string `json:"access_token"`
			User        string `json:"user"`
		}
		if err := json.Unmarshal([]byte(body), &tok); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 || tok.AccessToken == "" || tok.User != wantUser {
			t.Fatalf("exchange: %d %s", resp.StatusCode, body)
		}
		tokens, err := server.LoadTokens(server.UserDir(root, wantUser))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, token := range tokens.Tokens {
			if token.TokenHash == server.HashToken(tok.AccessToken) {
				found = true
			}
		}
		if !found {
			t.Fatal("token not stored under authenticated user")
		}
	}
	exchange(url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "code_verifier": {verifier}, "redirect_uri": {params.Get("redirect_uri")}, "client_id": {"browser-test"}}, "alice")
	// Explicit credentials still take precedence, even over an invalid browser session.
	origin = ""
	for _, secret := range []string{bobToken, "bob-password"} {
		params.Set("password", secret)
		resp, body = request("POST", "/oauth/authorize", "error", params)
		if resp.StatusCode != 302 {
			t.Fatalf("local credentials: %d %s", resp.StatusCode, body)
		}
	}
	origin = ts.URL
	params.Set("password", "wrong")
	resp, body = request("POST", "/oauth/authorize?"+url.Values{"state": {"safe"}}.Encode(), "alice", params)
	if resp.StatusCode != 401 {
		t.Fatalf("wrong local password bypassed: %d", resp.StatusCode)
	}
	safeParams, _ := url.ParseQuery(params.Encode())
	safeParams.Del("username")
	safeParams.Del("password")
	assertLogin(body, "/oauth/authorize?"+safeParams.Encode())
	if strings.Contains(body, "wrong") || strings.Contains(body, aliceToken) {
		t.Fatal("credentials leaked")
	}
	params.Del("password")
	resp, body = request("POST", "/oauth/device", "", url.Values{"client_id": {"browser-test"}})
	var dev struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	if err := json.Unmarshal([]byte(body), &dev); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || dev.DeviceCode == "" || dev.UserCode == "" {
		t.Fatalf("device initiation: %d %s", resp.StatusCode, body)
	}
	devicePath := "/oauth/device?" + url.Values{"user_code": {dev.UserCode}}.Encode()
	assertConsent(devicePath)
	_, body = request("GET", devicePath, "", nil)
	assertLogin(body, devicePath)
	for _, badOrigin := range []string{"", "https://evil.example"} {
		origin = badOrigin
		resp, body = request("POST", "/oauth/device", "alice", url.Values{"user_code": {dev.UserCode}})
		if resp.StatusCode < 400 {
			t.Fatalf("unsafe device Origin %q accepted: %d %s", origin, resp.StatusCode, body)
		}
	}
	origin = ts.URL
	resp, body = request("POST", "/oauth/device", "alice", url.Values{"user_code": {dev.UserCode}, "username": {"bob"}})
	if resp.StatusCode != 200 || !strings.Contains(body, "Device approved") {
		t.Fatalf("device approval: %d %s", resp.StatusCode, body)
	}
	exchange(url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {dev.DeviceCode}, "client_id": {"browser-test"}}, "alice")
	for _, identity := range []string{"unknown", "../alice", "error"} {
		for _, path := range []string{authorizePath, devicePath} {
			resp, body = request("GET", path, identity, nil)
			if resp.StatusCode < 400 || strings.Contains(body, "private session failure") || strings.Contains(body, "Approve as") {
				t.Fatalf("invalid identity GET: %d %s", resp.StatusCode, body)
			}
		}
		for path, form := range map[string]url.Values{"/oauth/authorize": params, "/oauth/device": {"user_code": {dev.UserCode}}} {
			resp, body = request("POST", path, identity, form)
			if resp.StatusCode < 400 || resp.Header.Get("Location") != "" {
				t.Fatalf("invalid identity POST: %d %s", resp.StatusCode, body)
			}
		}
	}
	if _, err := os.Stat(server.UserDir(root, "unknown")); !os.IsNotExist(err) {
		t.Fatalf("unknown user provisioned: %v", err)
	}
	// Registry read failures also fail closed, rather than trusting a stale session.
	if err := os.WriteFile(server.UsersPath(root), []byte("invalid users data"), 0600); err != nil {
		t.Fatal(err)
	}
	resp, body = request("POST", "/oauth/authorize", "alice", params)
	if resp.StatusCode < 400 {
		t.Fatalf("registry failure accepted: %d %s", resp.StatusCode, body)
	}
}
