package client_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/client"
	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/server"
)

// Soma runs over plain HTTP behind a TLS-terminating proxy, as on Railway.
func TestSignedLocalProviderLifecycleBehindProxy(t *testing.T) {
	root := t.TempDir()
	user, err := server.OIDCUser(root, "https://idp.test", "subject", "alice")
	if err != nil {
		t.Fatal(err)
	}
	userRoot := server.UserDir(root, user)
	if err := os.MkdirAll(userRoot, 0700); err != nil {
		t.Fatal(err)
	}
	writeIdentityFixture(t, filepath.Join(userRoot, "models.json"), map[string]any{"providers": map[string]config.ProviderConfig{
		"local": {API: localIdentityAPI, Models: []config.ModelInfo{{ID: "local-model"}}},
	}})
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	spki, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	writeIdentityFixture(t, filepath.Join(root, "registrations.json"), map[string]any{"registrations": []map[string]string{{
		"registration_id": "reg_alice", "user": user, "role": "inference", "thumbprint": server.HashToken(string(spki)),
	}}})

	proxy := httptest.NewUnstartedServer(nil)
	proxy.EnableHTTP2 = true
	proxy.StartTLS()
	t.Cleanup(proxy.Close)
	gateway, err := server.NewMulti(server.MultiOptions{Root: root, PublicOrigin: proxy.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := gateway.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil || len(r.Header.Values("Authorization")) != 0 || r.Header.Get("Signature") == "" {
			t.Error("backend request was not a plain-HTTP request proof")
		}
		gateway.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(backend.Close)
	target, _ := url.Parse(backend.URL)
	rp := httputil.NewSingleHostReverseProxy(target)
	rp.FlushInterval = -1 // stream deltas
	proxy.Config.Handler = rp
	roots := x509.NewCertPool()
	roots.AddCert(proxy.Certificate())
	// Proofs created in the server's start second are refused by design.
	for start := time.Now().Unix(); time.Now().Unix() <= start; {
		time.Sleep(20 * time.Millisecond)
	}

	cfg, p := tlsEntry(t, proxy.URL)
	c, err := client.NewSigned(cfg, p, key, roots)
	if err != nil {
		t.Fatal(err)
	}
	exerciseLocalLifecycle(t, c, userRoot)
}

func TestNewSignedRejectsUnsafeConfiguration(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	for name, tc := range map[string]struct {
		base, apiKey string
		key          *ecdsa.PrivateKey
	}{
		"api key":   {"https://soma.example.com", "secret", key},
		"http":      {"http://soma.example.com", "", key},
		"path":      {"https://soma.example.com/soma", "", key},
		"wrong key": {"https://soma.example.com", "", p384},
	} {
		cfg, p := tlsEntry(t, tc.base)
		p.APIKey = tc.apiKey
		if _, err := client.NewSigned(cfg, p, tc.key, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSigningTransportRefusesOtherOrigins(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	called := false
	rt, err := client.NewSigningTransport(roundTripFunc(func(*http.Request) (*http.Response, error) { called = true; return nil, nil }), "https://soma.example.com", key)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"https://evil.example.com/v1/whoami", "http://soma.example.com/v1/whoami"} {
		r, _ := http.NewRequest("GET", target, nil)
		if _, err := rt.RoundTrip(r); err == nil {
			t.Errorf("%s: signed", target)
		}
	}
	r, _ := http.NewRequest("GET", "https://soma.example.com/v1/whoami", nil)
	r.Header.Set("Authorization", "Bearer x")
	if _, err := rt.RoundTrip(r); err == nil || called {
		t.Error("signed a request carrying a bearer token")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
