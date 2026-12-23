package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func issueAuthority(t *testing.T, direct string, hc *http.Client, code authorityStart, user string) string {
	t.Helper()
	status, body := jsonRequest(t, hc, "POST", direct+"/oauth/device/complete", fmt.Sprintf(`{"device_code":%q}`, code.DeviceCode), nil)
	var record struct {
		ID   string `json:"registration_id"`
		User string `json:"user"`
	}
	if err := json.Unmarshal([]byte(body), &record); status != 200 || err != nil || record.ID == "" || record.User != user {
		t.Fatalf("issue authority: %d %s", status, body)
	}
	return record.ID
}

func TestInferenceGrantRequiresExactAuthorityApproval(t *testing.T) {
	root, _, bearer, _ := setupMultiOAuthServer(t)
	browser, direct := registrationListeners(t, root)
	cert, _ := registrationKey(t)
	authority := registrationClient(t, direct, cert)
	a := startAuthority(t, authority, direct)
	consentAuthority(t, browser, "alice", a)
	id := issueAuthority(t, direct.URL, authority, a, "alice")
	cert, key := registrationKey(t)
	target := registrationClient(t, direct, cert)
	d := startInference(t, target, direct.URL, 0)
	if d.Thumbprint != key {
		t.Fatal("inference start returned the wrong thumbprint")
	}
	resp := approve(t, http.DefaultClient, browser, "/oauth/device", "bob", url.Values{"user_code": {d.ApprovalID}, "approve_enrollment": {key}, "account": {"bob"}})
	closeAccountResponse(t, resp)
	if resp.StatusCode < 400 {
		t.Fatal("browser approved inference registration")
	}
	if out := pollDevice(t, browser, "callosum", d.DeviceCode); out["error"] != "invalid_grant" {
		t.Fatalf("bearer exchange: %v", out)
	}
	approveGrant := func(hc *http.Client, origin, key, expiry string, headers map[string]string, want int) {
		t.Helper()
		status, body := jsonRequest(t, hc, "POST", origin+"/oauth/enroll", fmt.Sprintf(`{"approval_id":%q,"thumbprint":%q%s}`, d.ApprovalID, key, expiry), headers)
		if status != want || (want == 204 && body != "") {
			t.Fatalf("enroll: %d %s, want %d", status, body, want)
		}
	}
	approveGrant(http.DefaultClient, browser.URL, key, `,"credential_expires_at":0`, map[string]string{"Authorization": "Bearer " + bearer}, 404)
	approveGrant(target, direct.URL, key, `,"credential_expires_at":0`, nil, 403)
	approveGrant(authority, direct.URL, key, "", nil, 400)
	approveGrant(authority, direct.URL, key, `,"credential_expires_at":1`, nil, 400)
	approveGrant(authority, direct.URL, a.Thumbprint, `,"credential_expires_at":0`, nil, 400)
	approveGrant(authority, direct.URL, key, `,"credential_expires_at":0`, nil, 204)
	approveGrant(authority, direct.URL, key, `,"credential_expires_at":0`, nil, 400)
	poll := fmt.Sprintf(`{"device_code":%q}`, d.DeviceCode)
	status, body := jsonRequest(t, target, "POST", direct.URL+"/oauth/device/complete", poll, nil)
	if status != 200 || !strings.Contains(body, `"user":"alice"`) || !strings.Contains(body, `"approved_by":"`+id+`"`) || !strings.Contains(body, `"role":"inference"`) || strings.Contains(body, "access_token") {
		t.Fatalf("completion: %d %s", status, body)
	}
	status, _ = jsonRequest(t, target, "POST", direct.URL+"/oauth/device/complete", poll, nil)
	if status != 400 {
		t.Fatalf("replayed completion: %d", status)
	}
}

func startInference(t *testing.T, client *http.Client, direct string, expires int64) authorityStart {
	t.Helper()
	status, body := jsonRequest(t, client, "POST", direct+"/oauth/device/register", fmt.Sprintf(`{"client_id":"callosum","role":"inference","credential_expires_at":%d}`, expires), nil)
	var d authorityStart
	if err := json.Unmarshal([]byte(body), &d); status != 200 || err != nil || d.DeviceCode == "" || len(d.ApprovalID) != 64 || d.UserCode != "" || d.Thumbprint == "" {
		t.Fatalf("inference start: %d %s", status, body)
	}
	return d
}

func TestInferenceGrantOrdersConcurrentApprovalCompletionAndRevocation(t *testing.T) {
	root, _, _, _ := setupMultiOAuthServer(t)
	browser, direct := registrationListeners(t, root)
	var authorities []*http.Client
	var ids []string
	for _, user := range []string{"alice", "bob"} {
		cert, _ := registrationKey(t)
		client := registrationClient(t, direct, cert)
		a := startAuthority(t, client, direct)
		consentAuthority(t, browser, user, a)
		ids = append(ids, issueAuthority(t, direct.URL, client, a, user))
		authorities = append(authorities, client)
	}
	cert, _ := registrationKey(t)
	target := registrationClient(t, direct, cert)
	expiry := time.Now().Add(time.Hour).Unix()
	d := startInference(t, target, direct.URL, expiry)
	approval := fmt.Sprintf(`{"approval_id":%q,"thumbprint":%q,"credential_expires_at":%d}`, d.ApprovalID, d.Thumbprint, expiry)
	poll := fmt.Sprintf(`{"device_code":%q}`, d.DeviceCode)
	enroll := func(i int) int {
		status, _ := jsonRequest(t, authorities[i], "POST", direct.URL+"/oauth/enroll", approval, nil)
		return status
	}
	revoke := func(user, id string) int {
		r := approve(t, noRedirectClient(), browser, "/dashboard/connected-apps", user, url.Values{"registration_id": {id}})
		defer closeAccountResponse(t, r)
		return r.StatusCode
	}
	approvals := [2]int{}
	var wg sync.WaitGroup
	for i := range authorities {
		wg.Add(1)
		go func() { defer wg.Done(); approvals[i] = enroll(i) }()
	}
	wg.Wait()
	winner := 0
	if approvals[1] == 204 {
		winner = 1
	}
	if approvals[winner] != 204 || approvals[1-winner] != 400 {
		t.Fatalf("concurrent approval: %v", approvals)
	}
	users := []string{"alice", "bob"}
	if status := revoke(users[1-winner], ids[winner]); status != 404 {
		t.Fatalf("cross-user revoke: %d", status)
	}
	// This second grant is approved before revocation but will not attempt
	// completion until after it, so it must fail regardless of the race winner.
	secondCert, _ := registrationKey(t)
	secondClient := registrationClient(t, direct, secondCert)
	second := startInference(t, secondClient, direct.URL, 0)
	secondApproval := fmt.Sprintf(`{"approval_id":%q,"thumbprint":%q,"credential_expires_at":0}`, second.ApprovalID, second.Thumbprint)
	if status, body := jsonRequest(t, authorities[winner], "POST", direct.URL+"/oauth/enroll", secondApproval, nil); status != 204 {
		t.Fatalf("approve second grant: %d %s", status, body)
	}
	codes := [2]int{}
	records := [2]string{}
	revokeStatus := 0
	ready := make(chan struct{})
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ready
			codes[i], records[i] = jsonRequest(t, target, "POST", direct.URL+"/oauth/device/complete", poll, nil)
		}()
	}
	wg.Add(1)
	go func() { defer wg.Done(); <-ready; revokeStatus = revoke(users[winner], ids[winner]) }()
	close(ready)
	wg.Wait()
	if revokeStatus != 303 {
		t.Fatalf("revoke: %d", revokeStatus)
	}
	issued := 0
	for i, status := range codes {
		switch status {
		case 200:
			issued++
			if !strings.Contains(records[i], fmt.Sprintf(`"user":%q`, users[winner])) || !strings.Contains(records[i], fmt.Sprintf(`"approved_by":%q`, ids[winner])) || !strings.Contains(records[i], fmt.Sprintf(`"credential_expires_at":%d`, expiry)) {
				t.Fatalf("wrong issued metadata: %s", records[i])
			}
		case 400:
		default:
			t.Fatalf("complete: %d %s", status, records[i])
		}
	}
	if issued > 1 {
		t.Fatalf("multiple completions: %v", codes)
	}
	secondPoll := fmt.Sprintf(`{"device_code":%q}`, second.DeviceCode)
	if status, body := jsonRequest(t, secondClient, "POST", direct.URL+"/oauth/device/complete", secondPoll, nil); status != 400 || !strings.Contains(body, "no longer active") {
		t.Fatalf("complete after revocation: %d %s", status, body)
	}
	if status := enroll(winner); status != 403 {
		t.Fatalf("revoked authority: %d", status)
	}
}

func TestInferenceGrantMissesAreRateLimited(t *testing.T) {
	root, _, _, _ := setupMultiOAuthServer(t)
	browser, direct := registrationListeners(t, root)
	cert, _ := registrationKey(t)
	authority := registrationClient(t, direct, cert)
	a := startAuthority(t, authority, direct)
	consentAuthority(t, browser, "alice", a)
	issueAuthority(t, direct.URL, authority, a, "alice")
	for range 24 {
		status, body := jsonRequest(t, authority, "POST", direct.URL+"/oauth/enroll", `{"approval_id":"missing","thumbprint":"missing","credential_expires_at":0}`, nil)
		if status == 429 {
			return
		}
		if status != 400 {
			t.Fatalf("miss: %d %s", status, body)
		}
	}
	t.Fatal("repeated misses never rate limited")
}

func TestInferenceGrantRejectsInvalidExpiry(t *testing.T) {
	root, _, _, _ := setupMultiOAuthServer(t)
	_, direct := registrationListeners(t, root)
	cert, _ := registrationKey(t)
	client := registrationClient(t, direct, cert)
	now := time.Now()
	for _, field := range []string{"", `,"credential_expires_at":null`, `,"credential_expires_at":0.0`, fmt.Sprintf(`,"credential_expires_at":%d`, now.Unix()), fmt.Sprintf(`,"credential_expires_at":%d`, now.Add(24*time.Hour+time.Minute).Unix())} {
		status, body := jsonRequest(t, client, "POST", direct.URL+"/oauth/device/register", `{"client_id":"callosum","role":"inference"`+field+`}`, nil)
		if status != 400 {
			t.Errorf("invalid expiry %q accepted: %d %s", field, status, body)
		}
	}
	startInference(t, client, direct.URL, now.Add(24*time.Hour).Unix())
}
