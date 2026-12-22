package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cheetahbyte/soma/pkg/server"
)

const testToken = "single-user-test-token"

func TestTokenLogin(t *testing.T) {
	root := t.TempDir()
	login, err := tokenLoginFor(root, testToken)
	if err != nil {
		t.Fatal(err)
	}
	if users, err := server.ListUsers(root); err != nil || len(users) != 1 || users[0].Name != singleUserName {
		t.Fatalf("accounts = %+v, %v", users, err)
	}
	multi, err := server.NewMulti(server.MultiOptions{Root: root, BrowserUser: login.browserUser, BrowserLoginURL: login.loginPath()})
	if err != nil {
		t.Fatal(err)
	}
	defer multi.Shutdown(context.Background())
	app := httptest.NewServer(login.wrap(multi.Handler()))
	defer app.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, path string, form url.Values, origin string, cookies ...*http.Cookie) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, app.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}

	if resp, _ := do("GET", server.DashboardPath, nil, ""); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != tokenLoginPath+"?return_to=%2Fdashboard" {
		t.Fatalf("signed out dashboard: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, body := do("GET", tokenLoginPath+"?return_to=%2Fdashboard", nil, ""); resp.StatusCode != http.StatusOK || !strings.Contains(body, `name="return_to" value="/dashboard"`) {
		t.Fatalf("login page: %d %s", resp.StatusCode, body)
	}
	if resp, _ := do("GET", tokenLoginPath+"?return_to=%2Fdashboard%2Fsettings", nil, ""); resp.StatusCode != http.StatusOK {
		t.Errorf("return to settings: %d", resp.StatusCode)
	}
	if resp, _ := do("GET", tokenLoginPath+"?return_to=https%3A%2F%2Fevil.example%2F", nil, ""); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("foreign return_to: %d", resp.StatusCode)
	}

	good := url.Values{"token": {testToken}, "return_to": {"/dashboard"}}
	if resp, _ := do("POST", tokenLoginPath, good, "https://evil.example"); resp.StatusCode != http.StatusForbidden || len(resp.Cookies()) != 0 {
		t.Errorf("cross-origin sign-in: %d", resp.StatusCode)
	}
	bad := url.Values{"token": {testToken + "x"}, "return_to": {"/dashboard"}}
	if resp, body := do("POST", tokenLoginPath, bad, app.URL); resp.StatusCode != http.StatusUnauthorized || len(resp.Cookies()) != 0 || !strings.Contains(body, "not right") {
		t.Errorf("wrong token: %d", resp.StatusCode)
	}
	resp, _ := do("POST", tokenLoginPath, good, app.URL)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/dashboard" || len(resp.Cookies()) != 1 {
		t.Fatalf("sign-in: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	session := resp.Cookies()[0]
	if session.Secure || session.Name != login.cookieName("session") {
		t.Errorf("plain-HTTP session cookie = %+v", session)
	}
	if resp, body := do("GET", server.DashboardPath+"/api", nil, "", session); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"viewer":{"name":"owner"`) {
		t.Errorf("dashboard with session: %d", resp.StatusCode)
	}

	// Behind an HTTPS proxy the cookie is host-only and secure.
	r := httptest.NewRequest("POST", tokenLoginPath, strings.NewReader(good.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("Origin", "https://"+r.Host)
	w := httptest.NewRecorder()
	login.tokenLogin(w, r)
	if c := w.Result().Cookies(); w.Code != http.StatusSeeOther || len(c) != 1 || !c[0].Secure || !strings.HasPrefix(c[0].Name, "__Host-") {
		t.Errorf("HTTPS sign-in: %d %+v", w.Code, c)
	}
}

func TestSingleUserRefusesOtherAccounts(t *testing.T) {
	root := t.TempDir()
	if _, err := server.OIDCUser(root, "https://identity.example", "s", "leo"); err != nil {
		t.Fatal(err)
	}
	if _, err := tokenLoginFor(root, testToken); err == nil || !strings.Contains(err.Error(), "leo") {
		t.Fatalf("single-user mode over a team's accounts: %v", err)
	}
	if _, err := tokenLoginFor(t.TempDir(), "short"); err == nil {
		t.Fatal("short token accepted")
	}
}

func TestServeRefusesBothSignIns(t *testing.T) {
	f := newOIDCFixture(t) // sets the SOMA_OIDC_* variables
	t.Setenv("SOMA_HOME", f.login.root)
	t.Setenv("SOMA_TOKEN", testToken)
	if code := serveCommand([]string{"--listen", "127.0.0.1:0"}); code != 2 {
		t.Fatalf("serve with OIDC and SOMA_TOKEN = %d, want 2", code)
	}
}
