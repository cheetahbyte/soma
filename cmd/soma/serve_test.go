package main

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDrainLimitLeavesTimeForCleanup(t *testing.T) {
	for input, want := range map[string]time.Duration{"": 120, "invalid": 120, "20": 0, "150": 120, "270": 240, "600": 240} {
		if got := drainLimit(input); got != want*time.Second {
			t.Errorf("%q: got %s, want %d seconds", input, got, want)
		}
	}
}

func TestIdentityListenerRejectsIncompleteConfiguration(t *testing.T) {
	for _, args := range [][]string{{"--tls-listen=127.0.0.1:0"}, {"--tls-cert=server.pem", "--tls-key=server.key"}} {
		if code := serveCommand(args); code != 2 {
			t.Fatalf("%v: got exit %d", args, code)
		}
	}
}

func TestIdentityListenerRejectsInvalidCertificate(t *testing.T) {
	if code := serveCommand([]string{"--tls-listen=127.0.0.1:0", "--tls-cert=missing.pem", "--tls-key=missing.key"}); code != 1 {
		t.Fatalf("got exit %d; expected certificate load failure", code)
	}
}

func TestDeviceTLSRequestsFreshProofButAllowsBrowser(t *testing.T) {
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	cert := fixture.TLS.Certificates[0]
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS.DidResume || r.TLS.Version != tls.VersionTLS13 {
			t.Error("expected fresh TLS 1.3 handshake")
		}
		if len(r.TLS.PeerCertificates) > 0 {
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	srv.TLS = deviceTLS(cert)
	srv.StartTLS()
	defer srv.Close()
	for _, withKey := range []bool{false, true} {
		transport := srv.Client().Transport.(*http.Transport).Clone()
		transport.DisableKeepAlives = true
		transport.TLSClientConfig.ClientSessionCache = tls.NewLRUClientSessionCache(1)
		want := http.StatusOK
		if withKey {
			transport.TLSClientConfig.Certificates = []tls.Certificate{cert}
			want = http.StatusNoContent
		}
		c := http.Client{Transport: transport}
		for range 2 {
			resp, err := c.Get(srv.URL)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Fatalf("with key %t: got %d", withKey, resp.StatusCode)
			}
		}
	}
}
