package client_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/cheetahbyte/soma/pkg/client"
	"github.com/cheetahbyte/soma/pkg/config"
	"github.com/cheetahbyte/soma/pkg/wire"
)

func testIdentity(t *testing.T) tls.Certificate {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func identityServer(t *testing.T, identity tls.Certificate, next http.HandlerFunc) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.Version != tls.VersionTLS13 || r.TLS.DidResume || len(r.TLS.PeerCertificates) != 1 || !bytes.Equal(r.TLS.PeerCertificates[0].Raw, identity.Certificate[0]) || len(r.Header.Values("Authorization")) != 0 {
			t.Error("request did not use only the expected TLS identity")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		next(w, r)
	}))
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return srv, roots
}

func tlsEntry(t *testing.T, base string) (*config.Config, config.ProviderConfig) {
	t.Helper()
	p := config.ProviderConfig{Name: "remote", API: "soma", BaseURL: base, Upstream: "local"}
	return &config.Config{Root: t.TempDir()}, p
}

func TestTLSIdentityListsModelsWithoutBearer(t *testing.T) {
	identity := testIdentity(t)
	srv, roots := identityServer(t, identity, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/soma/v1/info" || r.URL.Query().Get("upstream") != "local" {
			t.Errorf("unexpected listing request: %s %s", r.Method, r.URL)
		}
		w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
		_ = json.NewEncoder(w).Encode(wire.Info{Models: []config.ModelInfo{{ID: "local-model"}}})
	})
	cfg, p := tlsEntry(t, srv.URL+"/soma/")
	c, err := client.NewTLS(cfg, p, identity, roots)
	if err != nil {
		t.Fatal(err)
	}
	models, err := c.FetchModels(context.Background())
	if err != nil || len(models) != 1 || models[0].ID != "local-model" {
		t.Fatalf("models = %v, %v", models, err)
	}
}

func TestTLSIdentityRejectsInvalidConfiguration(t *testing.T) {
	identity := testIdentity(t)
	for _, tc := range []struct {
		name, base, key string
		noKey           bool
	}{
		{name: "http", base: "http://example.test"},
		{name: "userinfo", base: "https://user:pass@example.test"},
		{name: "query", base: "https://example.test?"},
		{name: "fragment", base: "https://example.test#"},
		{name: "bearer", base: "https://example.test", key: "legacy"},
		{name: "certificate only", base: "https://example.test", noKey: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, p := tlsEntry(t, tc.base)
			p.APIKey = tc.key
			cert := identity
			if tc.noKey {
				cert.PrivateKey = nil
			}
			if _, err := client.NewTLS(cfg, p, cert, nil); err == nil {
				t.Fatal("accepted invalid TLS identity configuration")
			}
		})
	}
}

func TestTLSIdentityDoesNotFollowRedirects(t *testing.T) {
	sink := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("followed cross-origin redirect")
	}))
	defer sink.Close()
	for _, location := range []string{"/elsewhere", sink.URL} {
		t.Run(location, func(t *testing.T) {
			identity := testIdentity(t)
			srv, roots := identityServer(t, identity, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/info" {
					t.Error("followed same-origin redirect")
					return
				}
				http.Redirect(w, r, location, http.StatusTemporaryRedirect)
			})
			roots.AddCert(sink.Certificate())
			cfg, p := tlsEntry(t, srv.URL)
			c, err := client.NewTLS(cfg, p, identity, roots)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.FetchModels(t.Context()); err == nil {
				t.Fatal("accepted redirect")
			}
		})
	}
}

func TestTLSIdentityRequiresTrustedTLS13Server(t *testing.T) {
	for _, tc := range []struct {
		name       string
		trust      bool
		maxVersion uint16
	}{
		{name: "untrusted", maxVersion: tls.VersionTLS13},
		{name: "TLS 1.2", trust: true, maxVersion: tls.VersionTLS12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("requested an untrusted or pre-TLS 1.3 server") }))
			srv.TLS = &tls.Config{MaxVersion: tc.maxVersion}
			srv.StartTLS()
			defer srv.Close()
			roots := x509.NewCertPool()
			if tc.trust {
				roots.AddCert(srv.Certificate())
			}
			cfg, p := tlsEntry(t, srv.URL)
			c, err := client.NewTLS(cfg, p, testIdentity(t), roots)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.FetchModels(t.Context()); err == nil {
				t.Fatal("accepted an untrusted or pre-TLS 1.3 server")
			}
		})
	}
}
