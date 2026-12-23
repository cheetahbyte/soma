package client

import (
	"bytes"
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/cheetahbyte/soma/pkg/config"
)

// TLSClient is a Soma provider bound to one HTTPS base and one inference
// identity. Its requests never follow redirects or send bearer credentials.
type TLSClient struct{ *client }

// NewTLS opts into dedicated TLS authentication instead of the provider
// registry's bearer authentication. p.BaseURL must come from trusted
// configuration and p.APIKey must be empty; auth.json is not consulted.
// identity contains one leaf and its signing key (which may be a platform
// crypto.Signer). The caller must enforce key custody. If roots is nil, the
// system roots are used; hostname verification is always enabled.
func NewTLS(cfg *config.Config, p config.ProviderConfig, identity tls.Certificate, roots *x509.CertPool) (*TLSClient, error) {
	if p.APIKey != "" {
		return nil, fmt.Errorf("soma provider %q: a TLS identity cannot be combined with an API key", p.Name)
	}
	if _, ok := identity.PrivateKey.(crypto.Signer); !ok || len(identity.Certificate) != 1 || len(identity.Certificate[0]) == 0 {
		return nil, fmt.Errorf("soma provider %q: TLS identity requires one certificate and its signing key", p.Name)
	}
	c, err := newRemote(cfg, p, "", true)
	if err != nil {
		return nil, err
	}
	t := newTLSTransport(roots, c.http.Transport.(*http.Transport).ResponseHeaderTimeout)
	t.TLSClientConfig.Certificates = []tls.Certificate{{Certificate: [][]byte{bytes.Clone(identity.Certificate[0])}, PrivateKey: identity.PrivateKey, SupportedSignatureAlgorithms: slices.Clone(identity.SupportedSignatureAlgorithms)}}
	c.http.Transport = t
	return &TLSClient{c}, nil
}

// FetchModels lists the upstream's models using this identity and refreshes
// the provider's local catalog, including its conversation capabilities.
func (c *TLSClient) FetchModels(ctx context.Context) ([]config.ModelInfo, error) {
	info, err := c.fetchAndCacheInfo(ctx)
	return info.Models, err
}

// newTLSTransport does not inherit a proxy, custom dialer, or TLS settings
// from the default transport. The pool belongs to one provider and identity.
func newTLSTransport(roots *x509.CertPool, responseHeaderTimeout time.Duration) *http.Transport {
	if roots != nil {
		roots = roots.Clone()
	}
	return &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion:             tls.VersionTLS13,
			RootCAs:                roots,
			SessionTicketsDisabled: true,
		},
		ForceAttemptHTTP2:     true,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}
}
