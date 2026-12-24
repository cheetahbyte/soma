package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/server"
	"github.com/cheetahbyte/soma/pkg/wire"
)

type deviceStart struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	URI        string `json:"verification_uri"`
	Complete   string `json:"verification_uri_complete"`
}

func closeAccountResponse(t *testing.T, resp *http.Response) {
	t.Helper()
	if err := resp.Body.Close(); err != nil {
		t.Error(err)
	}
}

func startDevice(t *testing.T, ts *httptest.Server, form url.Values) deviceStart {
	t.Helper()
	resp, err := http.PostForm(ts.URL+"/oauth/device", form)
	if err != nil {
		t.Fatal(err)
	}
	defer closeAccountResponse(t, resp)
	var d deviceStart
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("device request: %d %v", resp.StatusCode, err)
	}
	return d
}

// pollDevice returns the token response, or the error code in "error".
func pollDevice(t *testing.T, ts *httptest.Server, client, deviceCode string) map[string]string {
	t.Helper()
	resp, err := http.PostForm(ts.URL+"/oauth/token", url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "client_id": {client}, "device_code": {deviceCode},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeAccountResponse(t, resp)
	var out map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// authorizeDevice connects a device to user's account and returns its token.
func authorizeDevice(t *testing.T, ts *httptest.Server, user, label, scope string) (id, tok string) {
	t.Helper()
	d := startDevice(t, ts, url.Values{"client_id": {"callosum"}, "label": {label}, "scope": {scope}})
	resp := approve(t, http.DefaultClient, ts, "/oauth/device", user, url.Values{"user_code": {d.UserCode}})
	closeAccountResponse(t, resp)
	out := pollDevice(t, ts, "callosum", d.DeviceCode)
	if out["access_token"] == "" || out["user"] != user || out["scope"] != scope {
		t.Fatalf("device token for %s: %v", user, out)
	}
	return out["token_id"], out["access_token"]
}

// browse sends a request as a page of origin, signed in as user unless empty.
func browse(t *testing.T, ts *httptest.Server, method, target, user, origin, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if user != "" {
		req.AddCookie(&http.Cookie{Name: "test-user", Value: user})
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := noRedirectClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer closeAccountResponse(t, resp)
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

func bearer(t *testing.T, ts *httptest.Server, method, path, tok, body string) (int, string) {
	t.Helper()
	resp := authedReq(t, method, ts.URL+path, tok, []byte(body))
	defer closeAccountResponse(t, resp)
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(data)
}

func TestDeviceLinkShowsRequestAndNeedsApproval(t *testing.T) {
	_, ts, _, _ := setupMultiOAuthServer(t)
	d := startDevice(t, ts, url.Values{"client_id": {"callosum"}, "label": {"Leo's <b>laptop</b>"}, "scope": {"inference"}})
	if d.URI != ts.URL+"/oauth/device" || d.Complete != d.URI+"?user_code="+d.UserCode {
		t.Fatalf("verification links: %+v", d)
	}

	// Signed out, the page keeps the code but doesn't say who is asking.
	status, page := browse(t, ts, "GET", d.Complete, "", "", "")
	login := "/sso?return_to=" + url.QueryEscape("/oauth/device?user_code="+d.UserCode)
	if status != 200 || !strings.Contains(page, d.UserCode) || !strings.Contains(page, `href="`+login+`"`) || strings.Contains(page, "laptop") || strings.Contains(page, "Approve as") {
		t.Fatalf("signed-out page: %d %s", status, page)
	}

	status, page = browse(t, ts, "GET", d.Complete, "alice", "", "")
	for _, want := range []string{d.UserCode, "Leo&#39;s &lt;b&gt;laptop&lt;/b&gt;", "callosum", "Inference only", "Approve as alice"} {
		if !strings.Contains(page, want) {
			t.Errorf("approval page lacks %q: %s", want, page)
		}
	}
	if status != 200 || strings.Contains(page, d.DeviceCode) {
		t.Fatalf("approval page: %d, or it contains the device secret", status)
	}
	if got := pollDevice(t, ts, "callosum", d.DeviceCode); got["error"] != "authorization_pending" {
		t.Fatalf("opening the link authorized the device: %v", got)
	}

	resp := approve(t, http.DefaultClient, ts, "/oauth/device", "alice", url.Values{"user_code": {d.UserCode}})
	closeAccountResponse(t, resp)
	if got := pollDevice(t, ts, "callosum", d.DeviceCode); got["user"] != "alice" || got["scope"] != "inference" {
		t.Fatalf("approved device: %v", got)
	}
}

func TestDevicePageAcceptsTypedCode(t *testing.T) {
	_, ts, _, _ := setupMultiOAuthServer(t)
	d := startDevice(t, ts, url.Values{"client_id": {"axon"}, "label": {"ssh-box"}})
	if _, page := browse(t, ts, "GET", d.URI, "alice", "", ""); !strings.Contains(page, `method="GET"`) || !strings.Contains(page, `name="user_code"`) || strings.Contains(page, "Approve as") {
		t.Fatalf("code form: %s", page)
	}
	typed := strings.ToLower(strings.ReplaceAll(d.UserCode, "-", " "))
	if _, page := browse(t, ts, "GET", d.URI+"?user_code="+url.QueryEscape(typed), "alice", "", ""); !strings.Contains(page, d.UserCode) || !strings.Contains(page, "ssh-box") || !strings.Contains(page, "Full API access") {
		t.Fatalf("typed code: %s", page)
	}
	if status, page := browse(t, ts, "GET", d.URI+"?user_code=XXXX-XXXX", "alice", "", ""); status != 400 || !strings.Contains(page, "Invalid or expired") || strings.Contains(page, "Approve as") {
		t.Fatalf("unknown code: %d %s", status, page)
	}
}

func TestDeviceRejectsUnknownScope(t *testing.T) {
	_, ts, _, _ := setupMultiOAuthServer(t)
	resp, err := http.PostForm(ts.URL+"/oauth/device", url.Values{"client_id": {"callosum"}, "scope": {"inference admin"}})
	if err != nil {
		t.Fatal(err)
	}
	defer closeAccountResponse(t, resp)
	var out map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 400 || out["error"] != "invalid_scope" {
		t.Fatalf("unknown scope: %d %v", resp.StatusCode, out)
	}
}

func TestInferenceTokenBoundaries(t *testing.T) {
	_, ts, alice, _ := setupMultiOAuthServer(t)
	id, tok := authorizeDevice(t, ts, "alice", "laptop", "inference")
	otherID, other := authorizeDevice(t, ts, "alice", "server", "inference")

	if status, body := bearer(t, ts, "GET", "/v1/whoami", tok, ""); status != 200 || !strings.Contains(body, `"token_id":"`+id+`"`) || !strings.Contains(body, `"scope":"inference"`) {
		t.Fatalf("whoami: %d %s", status, body)
	}
	// Past the scope check, each route gives its own answer to these bodies.
	for route, want := range map[string]int{
		"GET /v1/upstreams": 200, "GET /v1/info?upstream=fake": 200, "POST /v1/info?upstream=fake": 200, "GET /v1/preferences": 200,
		"POST /v1/stream": 400, "POST /v1/abort": 400, "POST /v1/endrun": 400, "PUT /v1/blobs/x": 400,
	} {
		method, path, _ := strings.Cut(route, " ")
		if status, body := bearer(t, ts, method, path, tok, "{}"); status != want {
			t.Errorf("%s: %d %s, want %d", route, status, body, want)
		}
	}
	for _, route := range []string{
		"GET /v1/tokens", "POST /v1/tokens", "DELETE /v1/tokens/" + otherID, "GET /v1/usage", "GET /v1/limits",
		"PUT /v1/preferences", "PUT /v1/artifacts/t/n", "GET /v1/artifacts/t/n", "DELETE /v1/artifacts/t", "GET /v1/unknown",
	} {
		method, path, _ := strings.Cut(route, " ")
		if status, body := bearer(t, ts, method, path, tok, `{"client":"x"}`); status != 403 {
			t.Errorf("%s: %d %s, want 403", route, status, body)
		}
	}

	// It can't stand in for a browser session to approve another device.
	d := startDevice(t, ts, url.Values{"client_id": {"callosum"}})
	req, _ := http.NewRequest("POST", ts.URL+"/oauth/device", strings.NewReader(url.Values{"user_code": {d.UserCode}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", ts.URL)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	closeAccountResponse(t, resp)
	if resp.StatusCode != 401 || pollDevice(t, ts, "callosum", d.DeviceCode)["error"] != "authorization_pending" {
		t.Fatalf("device token approved another device: %d", resp.StatusCode)
	}
	if status, _ := bearer(t, ts, "GET", "/dashboard/api/tokens", tok, ""); status != 401 {
		t.Errorf("device token opened the account API: %d", status)
	}

	// Revoking itself leaves the account's other devices connected.
	if status, body := bearer(t, ts, "DELETE", "/v1/tokens/"+id, tok, ""); status != 204 {
		t.Fatalf("self-revocation: %d %s", status, body)
	}
	for want, tokens := range map[int][]string{401: {tok}, 200: {other, alice}} {
		for _, tk := range tokens {
			if status, _ := bearer(t, ts, "GET", "/v1/whoami", tk, ""); status != want {
				t.Errorf("after self-revocation: %d, want %d", status, want)
			}
		}
	}
}

func TestUnscopedDeviceKeepsFullAccess(t *testing.T) {
	_, ts, _, _ := setupMultiOAuthServer(t)
	_, tok := authorizeDevice(t, ts, "alice", "axon box", "")
	if status, body := bearer(t, ts, "GET", "/v1/whoami", tok, ""); status != 200 || strings.Contains(body, "scope") {
		t.Errorf("whoami: %d %s", status, body)
	}
	if status, body := bearer(t, ts, "POST", "/v1/tokens", tok, `{"client":"sandbox"}`); status != 201 {
		t.Errorf("minting: %d %s", status, body)
	}
	if status, _ := bearer(t, ts, "GET", "/v1/usage", tok, ""); status != 200 {
		t.Errorf("usage: %d", status)
	}
}

func TestTokenWithUnknownScopeIsRefused(t *testing.T) {
	root, ts, _, _ := setupMultiOAuthServer(t)
	_, tok := authorizeDevice(t, ts, "alice", "laptop", "inference")
	path := server.TokensPath(server.UserDir(root, "alice"))
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), `"scope": "inference"`, `"scope": "from-the-future"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, _ := bearer(t, ts, "GET", "/v1/info?upstream=fake", tok, ""); status != 403 {
		t.Fatalf("unknown scope: %d, want 403", status)
	}
}

func TestPreferencesAreSetInBrowserAndReadByDevices(t *testing.T) {
	root, ts, aliceFull, _ := setupMultiOAuthServer(t)
	_, alice := authorizeDevice(t, ts, "alice", "laptop", "inference")
	_, bob := authorizeDevice(t, ts, "bob", "laptop", "inference")
	api := ts.URL + "/dashboard/api/preferences"
	const chosen = `{"upstream":"fake","model":"m1","reasoningEffort":"high"}`
	read := func(tok string) wire.Preferences {
		t.Helper()
		status, body := bearer(t, ts, "GET", "/v1/preferences", tok, "")
		var p wire.Preferences
		if err := json.Unmarshal([]byte(body), &p); err != nil || status != 200 {
			t.Fatalf("preferences: %d %s", status, body)
		}
		return p
	}
	if p := read(alice); p != (wire.Preferences{}) {
		t.Fatalf("initial preferences: %+v", p)
	}
	for _, tc := range []struct {
		user, origin, body string
		want               int
	}{
		{"", ts.URL, chosen, 401},
		{"alice", "", chosen, 403},
		{"alice", "https://evil.example", chosen, 403},
		{"alice", ts.URL, `{"upstream":"fake"}`, 400},
		{"alice", ts.URL, `{"upstream":"missing","model":"m1"}`, 400},
		{"alice", ts.URL, `{"reasoningEffort":"extreme"}`, 400},
		{"alice", ts.URL, chosen, 200},
	} {
		if p := read(alice); p != (wire.Preferences{}) {
			t.Fatalf("a rejected change was saved: %+v", p)
		}
		if status, body := browse(t, ts, "PUT", api, tc.user, tc.origin, tc.body); status != tc.want {
			t.Fatalf("PUT %+v: %d %s", tc, status, body)
		}
	}
	want := wire.Preferences{Upstream: "fake", Model: "m1", ReasoningEffort: "high"}
	if got := read(alice); got != want {
		t.Errorf("alice's device reads %+v", got)
	}
	if got := read(bob); got != (wire.Preferences{}) {
		t.Errorf("bob's device reads alice's preferences: %+v", got)
	}
	if status, _ := bearer(t, ts, "PUT", "/v1/preferences", aliceFull, `{}`); status != 405 || read(alice) != want {
		t.Errorf("a client token changed the preferences: %d", status)
	}
	if fi, err := os.Stat(filepath.Join(server.UserDir(root, "alice"), "preferences.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("preferences file: %v %v", fi, err)
	}
	if status, _ := browse(t, ts, "PUT", api, "alice", ts.URL, `{"upstream":"","model":"","reasoningEffort":""}`); status != 200 || read(alice) != (wire.Preferences{}) {
		t.Errorf("clearing: %d", status)
	}
}

func TestConnectedApplications(t *testing.T) {
	_, ts, _, _ := setupMultiOAuthServer(t)
	laptopID, laptop := authorizeDevice(t, ts, "alice", "laptop", "inference")
	serverID, serverTok := authorizeDevice(t, ts, "alice", "server", "inference")
	bobID, bob := authorizeDevice(t, ts, "bob", "bob's", "inference")
	list := func() map[string]server.TokenInfo {
		t.Helper()
		status, body := browse(t, ts, "GET", ts.URL+"/dashboard/api/tokens", "alice", "", "")
		var out struct{ Tokens []server.TokenInfo }
		if err := json.Unmarshal([]byte(body), &out); err != nil || status != 200 {
			t.Fatalf("applications: %d %s", status, body)
		}
		if strings.Contains(body, "tokenHash") || strings.Contains(body, "sha256:") {
			t.Fatalf("applications leak token hashes: %s", body)
		}
		byID := map[string]server.TokenInfo{}
		for _, info := range out.Tokens {
			byID[info.ID] = info
		}
		return byID
	}

	before := time.Now().Add(-2 * time.Second)
	bearer(t, ts, "GET", "/v1/whoami", laptop, "")
	apps := list()
	if got := apps[laptopID]; got.Label != "laptop" || got.Client != "callosum" || got.Scope != "inference" || got.LastUsed == nil || got.LastUsed.Before(before) {
		t.Errorf("used device: %+v", got)
	}
	if got, ok := apps[serverID]; !ok || got.LastUsed != nil {
		t.Errorf("unused device: %+v", got)
	}
	if _, ok := apps[bobID]; ok {
		t.Error("alice sees bob's device")
	}

	revoke := func(id, user, origin string) int {
		status, _ := browse(t, ts, "DELETE", ts.URL+"/dashboard/api/tokens/"+id, user, origin, "")
		return status
	}
	for _, tc := range []struct {
		id, user, origin string
		want             int
	}{{laptopID, "", ts.URL, 401}, {laptopID, "alice", "https://evil.example", 403}, {bobID, "alice", ts.URL, 404}, {laptopID, "alice", ts.URL, 204}} {
		if got := revoke(tc.id, tc.user, tc.origin); got != tc.want {
			t.Errorf("revoke %+v: %d", tc, got)
		}
	}
	for tok, want := range map[string]int{laptop: 401, serverTok: 200, bob: 200} {
		if status, _ := bearer(t, ts, "GET", "/v1/whoami", tok, ""); status != want {
			t.Errorf("after revocation: %d, want %d", status, want)
		}
	}
	if list()[laptopID].RevokedAt == nil {
		t.Error("recording activity undid the revocation")
	}
}

func TestEnrollmentDashboardRevokesOnlyItsOwnAuthorities(t *testing.T) {
	root, _, _, _ := setupMultiOAuthServer(t)
	browser, direct := registrationListeners(t, root)
	key, _ := registrationKey(t)
	client := registrationClient(t, direct, key)
	d := startAuthority(t, client, direct)
	consentAuthority(t, browser, "alice", d)
	payload := `{"device_code":"` + d.DeviceCode + `"}`
	status, result := jsonRequest(t, client, "POST", direct.URL+"/oauth/device/complete", payload, nil)
	var record struct {
		ID   string `json:"registration_id"`
		User string `json:"user"`
	}
	if err := json.Unmarshal([]byte(result), &record); err != nil || status != 200 || record.ID == "" || record.User != "alice" {
		t.Fatalf("complete: %d %s", status, result)
	}
	for _, route := range []struct{ method, path string }{{"GET", "/v1/upstreams"}, {"POST", "/v1/tokens"}, {"GET", "/dashboard/api/tokens"}, {"POST", "/oauth/device"}} {
		status, body := jsonRequest(t, client, route.method, direct.URL+route.path, `{"client":"test"}`, nil)
		if status != 403 {
			t.Fatalf("authority access to %s: %d %s", route.path, status, body)
		}
	}
	// New handlers simulate restart (and the old HTTP-only deployment when
	// only its browser listener is used).
	browser, direct = registrationListeners(t, root)
	client = registrationClient(t, direct, key)
	path := browser.URL + "/dashboard/connected-apps"
	status, page := browse(t, browser, "GET", path, "alice", "", "")
	if status != 200 || !strings.Contains(page, d.Thumbprint) || !strings.Contains(page, "enroll") || !strings.Contains(page, "Active") {
		t.Fatalf("dashboard after restart: %d %s", status, page)
	}
	if got, page := browse(t, browser, "GET", path, "bob", "", ""); got != 200 || strings.Contains(page, d.Thumbprint) {
		t.Fatalf("other account sees authority: %d %s", got, page)
	}
	revoke := url.Values{"registration_id": {record.ID}}
	for _, tc := range []struct {
		user   string
		status int
	}{{"", 401}, {"bob", 404}, {"alice", 303}} {
		resp := approve(t, noRedirectClient(), browser, "/dashboard/connected-apps", tc.user, revoke)
		closeAccountResponse(t, resp)
		if resp.StatusCode != tc.status {
			t.Fatalf("revoke as %q: %d", tc.user, resp.StatusCode)
		}
	}
	status, page = browse(t, browser, "GET", path, "alice", "", "")
	if status != 200 || !strings.Contains(page, "Revoked") || !strings.Contains(page, d.Thumbprint) {
		t.Fatalf("missing revoked authority: %d %s", status, page)
	}
	status, result = jsonRequest(t, client, "POST", direct.URL+"/oauth/device/register", startAuthorityJSON, nil)
	if status != 400 || !strings.Contains(result, "invalid_grant") {
		t.Fatalf("revoked key accepted again: %d %s", status, result)
	}
	tok := pollDevice(t, browser, "callosum", d.DeviceCode)
	if tok["access_token"] != "" {
		t.Fatal("normal listener minted a bearer for registration")
	}
	_, _ = authorizeDevice(t, browser, "alice", "HTTP-only sign-in", "inference")
}

func TestConnectedAppsKeepsEnrollmentLineageAfterRevocation(t *testing.T) {
	root, _, _, _ := setupMultiOAuthServer(t)
	records := `{"registrations":[
 {"user":"alice","role":"enroll","registration_id":"mac-id","label":"Mac","thumbprint":"mac-key","revoked_at":1},
 {"user":"alice","role":"inference","registration_id":"host-id","label":"Home","thumbprint":"home-key","approval_id":"home-attempt","approved_by":"mac-id"},
 {"user":"bob","role":"inference","registration_id":"other","thumbprint":"other-key","approved_by":"other-mac"}]}`
	if err := os.WriteFile(filepath.Join(root, "registrations.json"), []byte(records), 0600); err != nil {
		t.Fatal(err)
	}
	browser, _ := registrationListeners(t, root)
	path := "/dashboard/connected-apps"
	status, page := browse(t, browser, "GET", browser.URL+path, "alice", "", "")
	if status != 200 || !strings.Contains(page, "Enrolled by: <code>mac-id</code>") || !strings.Contains(page, "home-attempt") || !strings.Contains(page, "Revoke inference access") || strings.Contains(page, "other-key") {
		t.Fatalf("lineage: %d %s", status, page)
	}
	resp := approve(t, noRedirectClient(), browser, path, "alice", url.Values{"registration_id": {"host-id"}})
	closeAccountResponse(t, resp)
	if resp.StatusCode != 303 {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	status, page = browse(t, browser, "GET", browser.URL+path, "alice", "", "")
	if status != 200 || strings.Count(page, "Revoked") != 2 || !strings.Contains(page, "home-attempt") {
		t.Fatalf("after revocation: %d %s", status, page)
	}
}

// Browsers send "Origin: null" with a form whose page has the referrer policy
// no-referrer. The approval page must leave them the origin that verify needs.
func TestDevicePageLetsBrowsersApprove(t *testing.T) {
	_, ts, _, _ := setupMultiOAuthServer(t)
	d := startDevice(t, ts, url.Values{"client_id": {"callosum"}, "scope": {"inference"}})
	req, err := http.NewRequest("GET", d.Complete, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "test-user", Value: "alice"})
	page, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	closeAccountResponse(t, page)
	policy := page.Header.Get("Referrer-Policy")
	if policy != "same-origin" {
		t.Errorf("referrer policy %q: the code in the link must stay on this origin, and forms need theirs", policy)
	}
	resp := approve(t, http.DefaultClient, ts, "/oauth/device", "alice", url.Values{"user_code": {d.UserCode}})
	closeAccountResponse(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("approval answered %d", resp.StatusCode)
	}
}
