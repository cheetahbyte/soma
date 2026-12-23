package server_test

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/wire"
)

func seedRegistrationAccess(t *testing.T, root string, records ...map[string]any) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"registrations": records})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "registrations.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestInferenceRegistrationWhoami(t *testing.T) {
	root, _, _, _ := setupMultiOAuthServer(t)
	cert, key := registrationKey(t)
	seedRegistrationAccess(t, root, map[string]any{"registration_id": "reg_alice", "user": "alice", "role": "inference", "thumbprint": key})
	_, direct := registrationListeners(t, root)
	client := registrationClient(t, direct, cert)
	status, body := jsonRequest(t, client, http.MethodGet, direct.URL+"/v1/whoami", "", nil)
	var id struct {
		User           string `json:"user"`
		Client         string `json:"client"`
		RegistrationID string `json:"registration_id"`
		Scope          string `json:"scope"`
		TokenID        string `json:"token_id"`
	}
	if err := json.Unmarshal([]byte(body), &id); err != nil || status != 200 || id.User != "alice" || id.Client != "callosum" || id.RegistrationID != "reg_alice" || id.Scope != "inference" || id.TokenID != "" {
		t.Fatalf("whoami: %d %s", status, body)
	}
}

func TestInferenceRegistrationAllowlistAndNoBearerFallback(t *testing.T) {
	root, _, bearer, _ := setupMultiOAuthServer(t)
	cert, key := registrationKey(t)
	unknown, _ := registrationKey(t)
	seedRegistrationAccess(t, root, map[string]any{"registration_id": "reg_alice", "user": "alice", "role": "inference", "thumbprint": key})
	browser, direct := registrationListeners(t, root)
	client := registrationClient(t, direct, cert)
	headers := map[string]string{wire.HeaderProtocol: strconv.Itoa(wire.Version), "Cookie": "test-user=alice"}
	for route, want := range map[string]int{
		"GET /v1/upstreams": 200, "GET /v1/info?upstream=fake": 200, "POST /v1/info?upstream=fake": 200, "GET /v1/preferences": 200,
		"POST /v1/stream": 400, "POST /v1/abort": 400, "POST /v1/endrun": 400, "PUT /v1/blobs/x": 400,
		"GET /v1/tokens": 403, "POST /v1/tokens": 403, "GET /v1/usage": 403, "GET /v1/limits": 403, "PUT /v1/preferences": 403,
		"GET /v1/artifacts/task/name": 403, "PUT /v1/artifacts/task/name": 403, "DELETE /v1/artifacts/task": 403,
		"GET /dashboard/api/tokens": 403, "POST /oauth/device": 403, "POST /oauth/token": 403,
	} {
		method, path, _ := strings.Cut(route, " ")
		if got, body := jsonRequest(t, client, method, direct.URL+path, "{}", headers); got != want {
			t.Errorf("%s: %d %s, want %d", route, got, body, want)
		}
	}
	for _, hc := range []*http.Client{client, registrationClient(t, direct, unknown)} {
		if got, body := jsonRequest(t, hc, "GET", direct.URL+"/v1/whoami", "", map[string]string{"Authorization": "Bearer " + bearer}); got != 403 {
			t.Errorf("mixed credentials: %d %s", got, body)
		}
	}
	if got, body := jsonRequest(t, browser.Client(), "GET", browser.URL+"/v1/whoami", "", map[string]string{"X-Forwarded-Client-Cert": key}); got != 401 {
		t.Errorf("forwarded identity: %d %s", got, body)
	}
	if got, body := jsonRequest(t, direct.Client(), "GET", direct.URL+"/v1/whoami", "", map[string]string{"Authorization": "Bearer " + bearer}); got != 200 || strings.Contains(body, "registration_id") {
		t.Errorf("legacy bearer: %d %s", got, body)
	}
}

func TestInferenceRegistrationSelfRevokesOnReusedConnection(t *testing.T) {
	root, _, bearer, _ := setupMultiOAuthServer(t)
	cert, key := registrationKey(t)
	siblingCert, siblingKey := registrationKey(t)
	seedRegistrationAccess(t, root,
		map[string]any{"registration_id": "reg_alice", "user": "alice", "role": "inference", "thumbprint": key},
		map[string]any{"registration_id": "reg_bob", "user": "bob", "role": "inference", "thumbprint": siblingKey},
	)
	_, direct := registrationListeners(t, root)
	client := registrationClient(t, direct, cert)
	if got, body := jsonRequest(t, client, "DELETE", direct.URL+"/v1/tokens/reg_bob", "", nil); got != 403 {
		t.Fatalf("cross-account delete: %d %s", got, body)
	}
	if got, body := jsonRequest(t, direct.Client(), "DELETE", direct.URL+"/v1/tokens/reg_alice", "", map[string]string{"Authorization": "Bearer " + bearer}); got != 404 {
		t.Fatalf("legacy delete: %d %s", got, body)
	}
	if got, body := jsonRequest(t, client, "DELETE", direct.URL+"/v1/tokens/reg_alice", "", nil); got != 204 {
		t.Fatalf("self-delete: %d %s", got, body)
	}
	var reused bool
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = info.Reused }})
	req, err := http.NewRequestWithContext(ctx, "GET", direct.URL+"/v1/whoami", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	closeAccountResponse(t, resp)
	if !reused || resp.StatusCode != 403 {
		t.Fatalf("after revocation: reused=%v status=%d", reused, resp.StatusCode)
	}
	_, restarted := registrationListeners(t, root)
	if got, body := jsonRequest(t, registrationClient(t, restarted, cert), "GET", restarted.URL+"/v1/whoami", "", nil); got != 403 {
		t.Fatalf("revocation after restart: %d %s", got, body)
	}
	if got, body := jsonRequest(t, registrationClient(t, restarted, siblingCert), "GET", restarted.URL+"/v1/whoami", "", nil); got != 200 || !strings.Contains(body, `"user":"bob"`) {
		t.Fatalf("sibling after restart: %d %s", got, body)
	}
}

func TestInferenceRegistrationRejectsExpiredAndAbsentAccounts(t *testing.T) {
	root, _, _, _ := setupMultiOAuthServer(t)
	expiredCert, expiredKey := registrationKey(t)
	missingCert, missingKey := registrationKey(t)
	seedRegistrationAccess(t, root,
		map[string]any{"registration_id": "reg_expired", "user": "alice", "role": "inference", "thumbprint": expiredKey, "credential_expires_at": time.Now().Unix()},
		map[string]any{"registration_id": "reg_missing", "user": "missing", "role": "inference", "thumbprint": missingKey},
	)
	_, direct := registrationListeners(t, root)
	for _, cert := range []tls.Certificate{expiredCert, missingCert} {
		if got, body := jsonRequest(t, registrationClient(t, direct, cert), "GET", direct.URL+"/v1/whoami", "", nil); got != 403 {
			t.Errorf("inactive registration: %d %s", got, body)
		}
	}
}
