package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cheetahbyte/soma/internal/server"
)

const usageCallback = "https://reports.example/oauth/callback"
const usageVerifier = "reporting-client-verifier-1234567890-abcdefghijklmnopqrstuvwxyz"

func usageParams() url.Values {
	return url.Values{
		"response_type": {"code"}, "client_id": {"usage-export"}, "redirect_uri": {usageCallback},
		"code_challenge": {server.ComputePKCEChallenge(usageVerifier)}, "code_challenge_method": {"S256"}, "state": {"opaque & state"},
	}
}

func TestUsageExportRequiresRegisteredCallback(t *testing.T) {
	const local = "http://127.0.0.1:8080/callback"
	for _, tc := range []struct {
		configured, requested, client string
		want                          int
	}{
		{"", local, "usage-export", 400},
		{usageCallback, usageCallback + "/", "usage-export", 400},
		{usageCallback, local, "usage-export", 400},
		{local, local, "usage-export", 302},
		{local, local, "other", 400},
		{local, local + "?a=1", "other", 400},
		{"http://example.org/cb", "http://example.org/cb", "usage-export", 400},
		{usageCallback + "#fragment", usageCallback + "#fragment", "usage-export", 400},
	} {
		t.Setenv("SOMA_USAGE_REDIRECT_URL", tc.configured)
		_, ts, _, _ := setupMultiOAuthServer(t)
		params := usageParams()
		params.Set("redirect_uri", tc.requested)
		params.Set("client_id", tc.client)
		res := approve(t, noRedirectClient(), ts, "/oauth/authorize", "alice", params)
		res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("%+v: got %d", tc, res.StatusCode)
		}
	}
}

func TestUsageExportRequiresBrowserGrant(t *testing.T) {
	t.Setenv("SOMA_USAGE_REDIRECT_URL", usageCallback)
	_, ts, alice, _ := setupMultiOAuthServer(t)
	device := approve(t, noRedirectClient(), ts, "/oauth/device", "", url.Values{"client_id": {"usage-export"}})
	device.Body.Close()
	if device.StatusCode != 400 {
		t.Errorf("device request: %d", device.StatusCode)
	}
	mint := authedReq(t, "POST", ts.URL+"/v1/tokens", alice, []byte(`{"client":"usage-export"}`))
	mint.Body.Close()
	if mint.StatusCode != 400 {
		t.Errorf("direct mint: %d", mint.StatusCode)
	}
}

func TestUsageCodeCannotBeExchangedForFullAccess(t *testing.T) {
	t.Setenv("SOMA_USAGE_REDIRECT_URL", usageCallback)
	_, ts, _, _ := setupMultiOAuthServer(t)
	hc := noRedirectClient()
	approval := approve(t, hc, ts, "/oauth/authorize", "alice", usageParams())
	approval.Body.Close()
	loc, err := approval.Location()
	if err != nil || loc.Query().Get("code") == "" {
		t.Fatalf("no authorization code: %v", err)
	}
	exchange := approve(t, hc, ts, "/oauth/token", "", url.Values{
		"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")},
		"client_id": {"other"}, "redirect_uri": {usageCallback}, "code_verifier": {usageVerifier},
	})
	exchange.Body.Close()
	if exchange.StatusCode != 400 {
		t.Fatalf("swapped client: %d", exchange.StatusCode)
	}
}

func TestUsageExportGrantsOnlyReportingAccess(t *testing.T) {
	t.Setenv("SOMA_USAGE_REDIRECT_URL", usageCallback)
	root, ts, alice, _ := setupMultiOAuthServer(t)
	hc := noRedirectClient()
	p := usageParams()
	page, err := hc.Get(ts.URL + "/oauth/authorize?" + p.Encode())
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(page.Body)
	page.Body.Close()
	if err != nil || !strings.Contains(string(body), "Read-only reporting access") || !strings.Contains(string(body), usageCallback) {
		t.Fatalf("missing disclosure: %s (%v)", body, err)
	}
	res := approve(t, hc, ts, "/oauth/authorize", "alice", p)
	res.Body.Close()
	loc, err := res.Location()
	if err != nil || res.StatusCode != 302 || !strings.HasPrefix(loc.String(), usageCallback+"?") || loc.Query().Get("state") != p.Get("state") {
		t.Fatalf("bad redirect: %v %v", loc, err)
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "code_verifier": {usageVerifier}, "client_id": {"usage-export"}, "redirect_uri": {usageCallback}}
	exchange := approve(t, hc, ts, "/oauth/token", "", form)
	defer exchange.Body.Close()
	var tok map[string]string
	if err := json.NewDecoder(exchange.Body).Decode(&tok); err != nil || exchange.StatusCode != 200 || tok["user"] != "alice" || tok["scope"] != "usage:read" || tok["access_token"] == "" || tok["token_id"] == "" {
		t.Fatalf("invalid token response: %d %v", exchange.StatusCode, err)
	}
	dir := server.UserDir(root, "alice")
	log := `{"id":"log"}
{"seq":1,"time":"2026-01-02T03:04:05Z","api":"example","model":"m","upstream":"secret","sessionId":"private","traceId":"trace","usage":{"input":42,"cost":1.2}}
`
	if err := os.WriteFile(filepath.Join(dir, "usage.jsonl"), []byte(log), 0600); err != nil {
		t.Fatal(err)
	}
	request := func(method, path string, want int) []byte {
		t.Helper()
		resp := authedReq(t, method, ts.URL+path, tok["access_token"], nil)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s %v", method, path, resp.StatusCode, data, err)
		}
		return data
	}
	var report struct {
		Next    int              `json:"next"`
		Entries []map[string]any `json:"entries"`
	}
	if err := json.Unmarshal(request("GET", "/v1/usage?after=0", 200), &report); err != nil || report.Next != 1 || len(report.Entries) != 1 {
		t.Fatalf("usage page: %+v %v", report, err)
	}
	e := report.Entries[0]
	want := map[string]any{
		"seq": float64(1), "time": "2026-01-02T03:04:05Z", "api": "example", "model": "m",
		"usage": map[string]any{"input": float64(42), "output": float64(0), "cacheRead": float64(0), "cacheWrite": float64(0), "reasoning": float64(0)},
	}
	if !reflect.DeepEqual(e, want) {
		t.Fatalf("unexpected usage fields: %+v", e)
	}
	request("GET", "/v1/limits", 200)
	request("GET", "/v1/whoami", 200)
	full := authedReq(t, "GET", ts.URL+"/v1/whoami", alice, nil)
	defer full.Body.Close()
	var other map[string]string
	if err := json.NewDecoder(full.Body).Decode(&other); err != nil || other["token_id"] == "" {
		t.Fatal("missing other token")
	}
	request("DELETE", "/v1/tokens/"+other["token_id"], 403)
	for _, route := range []string{"POST /v1/stream", "GET /v1/info", "POST /v1/tokens", "GET /v1/tokens", "HEAD /v1/usage", "POST /v1/limits", "GET /v1/unknown"} {
		method, path, _ := strings.Cut(route, " ")
		request(method, path, 403)
	}
	request("DELETE", "/v1/tokens/"+tok["token_id"], http.StatusNoContent)
	request("GET", "/v1/usage", 401)
}
