package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Request proof is a fixed RFC 9421 HTTP Message Signatures profile for
// registered keys behind a TLS-terminating proxy. See
// docs/request-proof.md for the wire contract.
const (
	proofWindow         = 60 * time.Second
	proofMemoryBytes    = 16 << 20 // largest body verified in memory
	maxProofNonces      = 1 << 17  // registered keys
	maxOAuthProofNonces = 1 << 12  // possibly unregistered keys
)

var (
	proofInputRE  = regexp.MustCompile(`^soma=(\("@method" "@target-uri" "content-digest"\);created=([0-9]{1,12});nonce="([A-Za-z0-9_-]{43})";keyid="([A-Za-z0-9_-]{1,256})";alg="ecdsa-p256-sha256";tag="soma-request-v1")$`)
	proofSigRE    = regexp.MustCompile(`^soma=:([A-Za-z0-9+/]{86}==):$`)
	proofDigestRE = regexp.MustCompile(`^sha-256=:([A-Za-z0-9+/]{43}=):$`)
)

// ParsePublicOrigin validates SOMA_PUBLIC_ORIGIN: an https origin without
// path, query, fragment or user info, returned in canonical form.
func ParsePublicOrigin(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("soma: public origin %q must be an https origin such as https://soma.example.com", s)
	}
	return "https://" + strings.ToLower(u.Host), nil
}

type proofVerifier struct {
	origin string // empty disables proof mode
	start  int64  // proofs created at or before process start are rejected
	now    func() time.Time

	mu    sync.Mutex
	seen  map[string]int64 // thumbprint+nonce -> expiry (unix)
	oauth map[string]int64
}

func newProofVerifier(origin string, now func() time.Time) *proofVerifier {
	return &proofVerifier{origin: origin, start: now().Unix(), now: now, seen: map[string]int64{}, oauth: map[string]int64{}}
}

type proofKeyCtx struct{}

// proofThumbprint returns the key thumbprint verified by request proof.
func proofThumbprint(r *http.Request) (string, bool) {
	k, ok := r.Context().Value(proofKeyCtx{}).(string)
	return k, ok
}

func hasProofHeaders(r *http.Request) bool {
	return len(r.Header.Values("Signature")) != 0 || len(r.Header.Values("Signature-Input")) != 0
}

type proofError struct {
	status int
	msg    string
}

func (e *proofError) Error() string { return e.msg }

func proofDenied(msg string) error {
	return &proofError{http.StatusUnauthorized, "soma: invalid request proof: " + msg}
}

// parsed is a signature that verified over headers only.
type proofHeaders struct {
	thumbprint string
	nonce      string
	created    int64
	digest     []byte
}

// verifyHeaders checks everything except the body digest and replay.
func (v *proofVerifier) verifyHeaders(r *http.Request) (proofHeaders, error) {
	var p proofHeaders
	if v.origin == "" {
		return p, proofDenied("request proof is not enabled on this server")
	}
	if len(r.Header.Values("Authorization")) != 0 || (r.TLS != nil && len(r.TLS.PeerCertificates) != 0) {
		return p, proofDenied("request proof cannot be combined with other credentials")
	}
	in, sig, dg := r.Header.Values("Signature-Input"), r.Header.Values("Signature"), r.Header.Values("Content-Digest")
	if len(in) != 1 || len(sig) != 1 || len(dg) != 1 {
		return p, proofDenied("expected one Signature-Input, Signature and Content-Digest")
	}
	m := proofInputRE.FindStringSubmatch(in[0])
	sm := proofSigRE.FindStringSubmatch(sig[0])
	dm := proofDigestRE.FindStringSubmatch(dg[0])
	if m == nil || sm == nil || dm == nil {
		return p, proofDenied("unsupported signature profile")
	}
	if !strings.HasPrefix(r.RequestURI, "/") {
		return p, proofDenied("request target must be origin-form")
	}
	created, _ := strconv.ParseInt(m[2], 10, 64)
	now := v.now().Unix()
	// No future tolerance: every proof a previous process accepted was
	// created at or before its clock, hence at or before our start, so an
	// in-memory nonce table is complete for every proof we can accept.
	if created <= v.start || created > now || created < now-int64(proofWindow/time.Second) {
		return p, proofDenied("signature is not fresh")
	}
	spki, err := base64.RawURLEncoding.DecodeString(m[4])
	if err != nil {
		return p, proofDenied("malformed keyid")
	}
	pub, err := x509.ParsePKIXPublicKey(spki)
	ec, ok := pub.(*ecdsa.PublicKey)
	if err != nil || !ok || ec.Curve != elliptic.P256() {
		return p, proofDenied("keyid must be a P-256 public key")
	}
	raw, _ := base64.StdEncoding.DecodeString(sm[1])
	if len(raw) != 64 {
		return p, proofDenied("malformed signature")
	}
	digest, _ := base64.StdEncoding.DecodeString(dm[1])
	base := proofSignatureBase(r.Method, v.origin+r.RequestURI, dg[0], m[1])
	h := sha256.Sum256([]byte(base))
	if !ecdsa.Verify(ec, h[:], new(big.Int).SetBytes(raw[:32]), new(big.Int).SetBytes(raw[32:])) {
		return p, proofDenied("signature does not verify")
	}
	return proofHeaders{thumbprint: HashToken(string(spki)), nonce: m[3], created: created, digest: digest}, nil
}

// proofSignatureBase is the RFC 9421 signature base for the fixed profile.
func proofSignatureBase(method, targetURI, contentDigest, params string) string {
	return `"@method": ` + method + "\n" +
		`"@target-uri": ` + targetURI + "\n" +
		`"content-digest": ` + contentDigest + "\n" +
		`"@signature-params": ` + params
}

// readVerifiedBody reads at most limit bytes, verifies the digest, and returns
// a replacement body. Bodies over proofMemoryBytes spool to a temporary file
// under dir; the returned cleanup removes it. Nothing is dispatched before the
// digest matches.
func readVerifiedBody(r *http.Request, want []byte, limit int64, dir string) (io.ReadCloser, func(), error) {
	nop := func() {}
	if r.ContentLength > limit {
		return nil, nop, &proofError{http.StatusRequestEntityTooLarge, fmt.Sprintf("soma: request body exceeds %d bytes", limit)}
	}
	h := sha256.New()
	src := io.LimitReader(r.Body, limit+1)
	var buf bytes.Buffer
	n, err := io.Copy(io.MultiWriter(&buf, h), io.LimitReader(src, min(limit, proofMemoryBytes)+1))
	if err != nil {
		return nil, nop, &proofError{http.StatusBadRequest, "soma: could not read request body"}
	}
	if n <= min(limit, proofMemoryBytes) {
		if !bytes.Equal(h.Sum(nil), want) {
			return nil, nop, proofDenied("content digest does not match body")
		}
		return io.NopCloser(bytes.NewReader(buf.Bytes())), nop, nil
	}
	f, err := os.CreateTemp(dir, ".proof-body-*")
	if err != nil {
		return nil, nop, &proofError{http.StatusInternalServerError, "soma: could not stage request body"}
	}
	cleanup := func() { f.Close(); os.Remove(f.Name()) }
	if _, err := f.Write(buf.Bytes()); err != nil {
		cleanup()
		return nil, nop, &proofError{http.StatusInternalServerError, "soma: could not stage request body"}
	}
	m, err := io.Copy(io.MultiWriter(f, h), src)
	if err != nil {
		cleanup()
		return nil, nop, &proofError{http.StatusBadRequest, "soma: could not read request body"}
	}
	if n+m > limit {
		cleanup()
		return nil, nop, &proofError{http.StatusRequestEntityTooLarge, fmt.Sprintf("soma: request body exceeds %d bytes", limit)}
	}
	if !bytes.Equal(h.Sum(nil), want) {
		cleanup()
		return nil, nop, proofDenied("content digest does not match body")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return nil, nop, &proofError{http.StatusInternalServerError, "soma: could not stage request body"}
	}
	return io.NopCloser(f), cleanup, nil
}

// consumeNonce records a nonce once. Registered and unregistered keys use
// separate bounded tables so registration traffic cannot exhaust inference.
func (v *proofVerifier) consumeNonce(p proofHeaders, registered bool) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	table, limit := v.oauth, maxOAuthProofNonces
	if registered {
		table, limit = v.seen, maxProofNonces
	}
	key := p.thumbprint + " " + p.nonce
	now := v.now().Unix()
	if exp, ok := table[key]; ok && exp >= now {
		return proofDenied("nonce has already been used")
	}
	if len(table) >= limit {
		for k, exp := range table {
			if exp < now {
				delete(table, k)
			}
		}
		if len(table) >= limit {
			return &proofError{http.StatusServiceUnavailable, "soma: too many concurrent request proofs"}
		}
	}
	table[key] = p.created + int64(proofWindow/time.Second)
	return nil
}

// authenticate verifies a proof-mode request. authorize runs after the
// signature verifies and before the body is read, so unregistered or
// unauthorized keys never cost a body read or a nonce slot in the main table.
func (v *proofVerifier) authenticate(r *http.Request, limit int64, dir string, registered bool, authorize func(thumbprint string) error) (*http.Request, func(), error) {
	nop := func() {}
	p, err := v.verifyHeaders(r)
	if err != nil {
		return nil, nop, err
	}
	if authorize != nil {
		if err := authorize(p.thumbprint); err != nil {
			return nil, nop, err
		}
	}
	body, cleanup, err := readVerifiedBody(r, p.digest, limit, dir)
	if err != nil {
		return nil, nop, err
	}
	if err := v.consumeNonce(p, registered); err != nil {
		cleanup()
		return nil, nop, err
	}
	r = r.WithContext(context.WithValue(r.Context(), proofKeyCtx{}, p.thumbprint))
	r.Body = body
	return r, cleanup, nil
}

func writeProofError(w http.ResponseWriter, err error) {
	var pe *proofError
	if errors.As(err, &pe) {
		writeError(w, pe.status, false, pe)
		return
	}
	writeError(w, http.StatusInternalServerError, false, err)
}
