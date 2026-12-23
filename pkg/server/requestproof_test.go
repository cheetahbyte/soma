package server_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/client"
	"github.com/cheetahbyte/soma/pkg/server"
	"github.com/cheetahbyte/soma/pkg/wire"
)

// proofDeployment runs Soma over plain HTTP behind a TLS-terminating reverse
// proxy, as on Railway: Soma never sees a TLS connection or client certificate.
func proofDeployment(t *testing.T, root string, blobBytes int64) (proxy *httptest.Server) {
	t.Helper()
	var backend *httptest.Server
	proxy = httptest.NewUnstartedServer(nil)
	proxy.StartTLS()
	t.Cleanup(proxy.Close)
	m, err := server.NewMulti(server.MultiOptions{Root: root, PublicOrigin: proxy.URL, BlobCacheBytes: blobBytes})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Shutdown(context.Background()) })
	backend = httptest.NewServer(m.Handler())
	t.Cleanup(backend.Close)
	target, _ := url.Parse(backend.URL)
	proxy.Config.Handler = httputil.NewSingleHostReverseProxy(target)
	// Proofs created in the server's start second are refused by design.
	for start := time.Now().Unix(); time.Now().Unix() <= start; {
		time.Sleep(20 * time.Millisecond)
	}
	return proxy
}

func proofClient(t *testing.T, proxy *httptest.Server) (*http.Client, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	base := proxy.Client().Transport.(*http.Transport).Clone()
	t.Cleanup(base.CloseIdleConnections)
	rt, err := client.NewSigningTransport(base, proxy.URL, key)
	if err != nil {
		t.Fatal(err)
	}
	spki, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	return &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, server.HashToken(string(spki))
}

func TestProofEnrollsAndAuthorizesThroughTLSTerminatingProxy(t *testing.T) {
	root, _, bearer, _ := setupMultiOAuthServer(t)
	proxy := proofDeployment(t, root, 0)
	authority, authorityKey := proofClient(t, proxy)
	device, deviceKey := proofClient(t, proxy)
	seedRegistrationAccess(t, root, map[string]any{"registration_id": "reg_authority", "user": "alice", "role": "enroll", "thumbprint": authorityKey})

	expires := time.Now().Add(time.Hour).Unix()
	start := startInference(t, device, proxy.URL, expires)
	if start.Thumbprint != deviceKey {
		t.Fatalf("registered thumbprint %s, want %s", start.Thumbprint, deviceKey)
	}
	// The unregistered device key cannot approve its own registration.
	{
		if got, body := jsonRequest(t, device, "POST", proxy.URL+"/oauth/enroll", fmt.Sprintf(`{"approval_id":%q,"thumbprint":%q,"credential_expires_at":%d}`, start.ApprovalID, start.Thumbprint, expires), nil); got != 403 {
			t.Fatalf("self approval: %d %s", got, body)
		}
	}
	if got, body := jsonRequest(t, authority, "POST", proxy.URL+"/oauth/enroll", fmt.Sprintf(`{"approval_id":%q,"thumbprint":%q,"credential_expires_at":%d}`, start.ApprovalID, start.Thumbprint, expires), nil); got != 204 {
		t.Fatalf("approval: %d %s", got, body)
	}
	issueAuthority(t, proxy.URL, device, start, "alice")

	headers := map[string]string{wire.HeaderProtocol: strconv.Itoa(wire.Version)}
	status, body := jsonRequest(t, device, "GET", proxy.URL+"/v1/whoami", "", headers)
	var id struct{ User, Scope string }
	if err := json.Unmarshal([]byte(body), &id); err != nil || status != 200 || id.User != "alice" || id.Scope != "inference" {
		t.Fatalf("whoami: %d %s", status, body)
	}
	// Existing role checks still apply: inference keys cannot manage tokens,
	// and an enrollment authority cannot use inference routes.
	if got, body := jsonRequest(t, device, "GET", proxy.URL+"/v1/tokens", "", headers); got != 403 {
		t.Errorf("tokens: %d %s", got, body)
	}
	if got, body := jsonRequest(t, authority, "GET", proxy.URL+"/v1/whoami", "", headers); got != 403 {
		t.Errorf("authority on /v1: %d %s", got, body)
	}
	// Bearer authentication keeps working alongside.
	if got, body := jsonRequest(t, proxy.Client(), "GET", proxy.URL+"/v1/whoami", "", map[string]string{"Authorization": "Bearer " + bearer}); got != 200 {
		t.Errorf("bearer: %d %s", got, body)
	}
}

func TestProofInvalidNeverFallsBack(t *testing.T) {
	root, _, bearer, _ := setupMultiOAuthServer(t)
	proxy := proofDeployment(t, root, 0)
	device, key := proofClient(t, proxy)
	seedRegistrationAccess(t, root, map[string]any{"registration_id": "reg_alice", "user": "alice", "role": "inference", "thumbprint": key})

	var captured http.Header
	recorder := proxy.Config.Handler
	proxy.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if captured == nil {
			captured = r.Header.Clone()
		}
		recorder.ServeHTTP(w, r)
	})
	if got, body := jsonRequest(t, device, "GET", proxy.URL+"/v1/whoami", "", nil); got != 200 {
		t.Fatalf("whoami: %d %s", got, body)
	}
	replay := func(mutate func(h http.Header)) int {
		h := captured.Clone()
		mutate(h)
		r, _ := http.NewRequest("GET", proxy.URL+"/v1/whoami", nil)
		r.Header = h
		res, err := proxy.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if got := replay(func(http.Header) {}); got != 401 {
		t.Errorf("replay: %d", got)
	}
	if got := replay(func(h http.Header) { h.Set("Authorization", "Bearer "+bearer) }); got != 401 {
		t.Errorf("replay with valid bearer: %d", got)
	}
	if got := replay(func(h http.Header) { h.Del("Signature") }); got != 401 {
		t.Errorf("partial proof: %d", got)
	}
}

func TestProofUploadsLargeBlobVerifiedBeforeDispatch(t *testing.T) {
	root, _, _, _ := setupMultiOAuthServer(t)
	proxy := proofDeployment(t, root, 64<<20)
	device, key := proofClient(t, proxy)
	seedRegistrationAccess(t, root, map[string]any{"registration_id": "reg_alice", "user": "alice", "role": "inference", "thumbprint": key})
	data := bytes.Repeat([]byte("soma"), (20<<20)/4) // above the in-memory limit
	sum := sha256.Sum256(data)
	put := func(body io.Reader) int {
		r, _ := http.NewRequest("PUT", proxy.URL+"/v1/blobs/"+hex.EncodeToString(sum[:]), body)
		r.Header.Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
		res, err := device.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	// A proxy that alters the body is caught before the blob store sees it.
	honest := proxy.Config.Handler
	proxy.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = io.NopCloser(io.MultiReader(io.LimitReader(r.Body, int64(len(data)-1)), bytes.NewReader([]byte("X"))))
		honest.ServeHTTP(w, r)
	})
	if got := put(bytes.NewReader(data)); got != 401 {
		t.Fatalf("tampered upload: %d", got)
	}
	if entries, _ := filepath.Glob(filepath.Join(root, "users", "*", "blobs", "*")); len(entries) != 0 {
		t.Fatalf("tampered blob reached storage: %v", entries)
	}
	proxy.Config.Handler = honest
	if got := put(bytes.NewReader(data)); got != 204 {
		t.Fatalf("upload: %d", got)
	}
	if entries, _ := filepath.Glob(filepath.Join(root, "users", "*", "blobs", "*")); len(entries) != 1 {
		t.Fatalf("stored blobs: %v", entries)
	}
	if staged, _ := filepath.Glob(filepath.Join(root, ".proof-body-*")); len(staged) != 0 {
		t.Fatalf("staged bodies left behind: %v", staged)
	}
	// A body without GetBody above the client bound fails closed locally.
	r, _ := http.NewRequest("PUT", proxy.URL+"/v1/blobs/x", io.MultiReader(bytes.NewReader(data)))
	if _, err := device.Do(r); err == nil {
		t.Fatal("unreplayable large body was sent")
	}
}
