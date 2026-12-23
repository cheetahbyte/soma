package client

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cheetahbyte/soma/pkg/config"
)

// MaxUnreplayableSignedBody bounds the memory a signing transport uses to
// hash a request body that has no GetBody. Larger such bodies fail closed.
const MaxUnreplayableSignedBody = 1 << 20

type signingTransport struct {
	base   http.RoundTripper
	origin string // scheme://host[:port], lower-case
	key    crypto.Signer
	keyID  string
	now    func() time.Time
}

// NewSigningTransport signs every request with the Soma request proof
// profile (RFC 9421, ecdsa-p256-sha256, see docs/request-proof.md) and sends
// it through base. origin is the trusted https origin the server is configured
// with (SOMA_PUBLIC_ORIGIN); requests to any other origin fail. key must be a
// P-256 crypto.Signer whose public key holds an active Soma registration.
// Every RoundTrip uses a fresh nonce, so retries are re-signed. Bodies are
// hashed through req.GetBody without buffering; a body without GetBody is
// buffered up to MaxUnreplayableSignedBody, beyond which the request fails.
// The transport never adds Authorization and refuses requests that carry it.
func NewSigningTransport(base http.RoundTripper, origin string, key crypto.Signer) (http.RoundTripper, error) {
	if base == nil {
		return nil, errors.New("soma: signing transport requires a base transport")
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("soma: request proof origin %q must be an https origin", origin)
	}
	if key == nil {
		return nil, errors.New("soma: request proof requires a P-256 signing key")
	}
	pub, ok := key.Public().(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, errors.New("soma: request proof requires a P-256 signing key")
	}
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	return &signingTransport{base: base, origin: "https://" + strings.ToLower(u.Host), key: key, keyID: base64.RawURLEncoding.EncodeToString(spki), now: time.Now}, nil
}

func (t *signingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		// A RoundTripper must close the body even on error.
		defer func() {
			if req.Body != nil {
				req.Body.Close()
			}
		}()
	}
	if req.URL.Scheme != "https" || strings.ToLower(req.URL.Host) != t.origin[len("https://"):] {
		return nil, fmt.Errorf("soma: refusing to sign a request for %s://%s; the trusted origin is %s", req.URL.Scheme, req.URL.Host, t.origin)
	}
	if len(req.Header.Values("Authorization")) != 0 {
		return nil, errors.New("soma: request proof cannot be combined with an Authorization header")
	}
	out := req.Clone(req.Context())
	digest, err := t.bodyDigest(req, out)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	contentDigest := "sha-256=:" + base64.StdEncoding.EncodeToString(digest) + ":"
	params := `("@method" "@target-uri" "content-digest");created=` + strconv.FormatInt(t.now().Unix(), 10) +
		`;nonce="` + base64.RawURLEncoding.EncodeToString(nonce) + `";keyid="` + t.keyID +
		`";alg="ecdsa-p256-sha256";tag="soma-request-v1"`
	sig, err := signP256(t.key, proofBase(req.Method, t.origin+req.URL.RequestURI(), contentDigest, params))
	if err != nil {
		return nil, fmt.Errorf("soma: signing request: %w", err)
	}
	out.Header.Del("Signature")
	out.Header.Del("Signature-Input")
	out.Header.Set("Content-Digest", contentDigest)
	out.Header.Set("Signature-Input", "soma="+params)
	out.Header.Set("Signature", "soma=:"+base64.StdEncoding.EncodeToString(sig)+":")
	req.Body = nil // ownership passes to base
	return t.base.RoundTrip(out)
}

// bodyDigest hashes the body and sets out.Body to an unread copy.
func (t *signingTransport) bodyDigest(req, out *http.Request) ([]byte, error) {
	h := sha256.New()
	if req.Body == nil || req.Body == http.NoBody {
		return h.Sum(nil), nil
	}
	if req.GetBody != nil {
		rc, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(h, rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		out.Body = req.Body
		return h.Sum(nil), nil
	}
	data, err := io.ReadAll(io.LimitReader(req.Body, MaxUnreplayableSignedBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxUnreplayableSignedBody {
		return nil, fmt.Errorf("soma: a signed request body without GetBody exceeds %d bytes", MaxUnreplayableSignedBody)
	}
	h.Write(data)
	out.Body = io.NopCloser(bytes.NewReader(data))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	return h.Sum(nil), nil
}

func proofBase(method, targetURI, contentDigest, params string) string {
	return `"@method": ` + method + "\n" +
		`"@target-uri": ` + targetURI + "\n" +
		`"content-digest": ` + contentDigest + "\n" +
		`"@signature-params": ` + params
}

// signP256 returns the raw 64-byte r||s signature RFC 9421 requires.
func signP256(key crypto.Signer, base string) ([]byte, error) {
	sum := sha256.Sum256([]byte(base))
	der, err := key.Sign(rand.Reader, sum[:], crypto.SHA256)
	if err != nil {
		return nil, err
	}
	var sig struct{ R, S *big.Int }
	if rest, err := asn1.Unmarshal(der, &sig); err != nil || len(rest) != 0 || sig.R.Sign() <= 0 || sig.S.Sign() <= 0 {
		return nil, errors.New("signer returned a malformed ECDSA signature")
	}
	out := make([]byte, 64)
	sig.R.FillBytes(out[:32])
	sig.S.FillBytes(out[32:])
	return out, nil
}

// SignedClient is a Soma provider bound to one HTTPS origin and one inference
// key, authenticated with request proof instead of TLS client certificates.
// Its requests never follow redirects or send bearer credentials.
type SignedClient struct{ *client }

// NewSigned opts into request proof authentication for deployments whose
// proxy terminates TLS. p.BaseURL must be the server's public origin (no path)
// from trusted configuration and p.APIKey must be empty; auth.json is not
// consulted. key is the registered P-256 key (which may be a platform
// crypto.Signer). If roots is nil, the system roots are used.
func NewSigned(cfg *config.Config, p config.ProviderConfig, key crypto.Signer, roots *x509.CertPool) (*SignedClient, error) {
	if p.APIKey != "" {
		return nil, fmt.Errorf("soma provider %q: request proof cannot be combined with an API key", p.Name)
	}
	c, err := newRemote(cfg, p, "", true)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(c.baseURL)
	if u.Path != "" {
		return nil, fmt.Errorf("soma provider %q: request proof requires a baseUrl without a path", p.Name)
	}
	base := newTLSTransport(roots, c.http.Transport.(*http.Transport).ResponseHeaderTimeout)
	rt, err := NewSigningTransport(base, c.baseURL, key)
	if err != nil {
		return nil, fmt.Errorf("soma provider %q: %w", p.Name, err)
	}
	c.http.Transport = rt
	return &SignedClient{c}, nil
}

// FetchModels lists the upstream's models using this key and refreshes the
// provider's local catalog, including its conversation capabilities.
func (c *SignedClient) FetchModels(ctx context.Context) ([]config.ModelInfo, error) {
	info, err := c.fetchAndCacheInfo(ctx)
	return info.Models, err
}
