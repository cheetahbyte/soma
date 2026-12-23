package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testOrigin = "https://soma.example.com"

func signTestProof(t *testing.T, key *ecdsa.PrivateKey, method, target, body string, created int64, nonce string) *http.Request {
	t.Helper()
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	digest := "sha-256=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"
	params := `("@method" "@target-uri" "content-digest");created=` + strconv.FormatInt(created, 10) + `;nonce="` + nonce + `";keyid="` + base64.RawURLEncoding.EncodeToString(spki) + `";alg="ecdsa-p256-sha256";tag="soma-request-v1"`
	h := sha256.Sum256([]byte(proofSignatureBase(method, testOrigin+target, digest, params)))
	r, s, err := ecdsa.Sign(rand.Reader, key, h[:])
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	s.FillBytes(raw[32:])
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Digest", digest)
	req.Header.Set("Signature-Input", "soma="+params)
	req.Header.Set("Signature", "soma=:"+base64.StdEncoding.EncodeToString(raw)+":")
	return req
}

func testNonce(i byte) string {
	b := make([]byte, 32)
	b[0] = i
	return base64.RawURLEncoding.EncodeToString(b)
}

func proofStatus(err error) int {
	if err == nil {
		return 200
	}
	return err.(*proofError).status
}

func TestProofReplayIsRejectedAcrossRestart(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	t0 := time.Unix(1_800_000_000, 0)
	clock := t0.Add(-time.Second)
	now := func() time.Time { return clock }
	old := newProofVerifier(testOrigin, now)
	clock = t0

	// A client running 30s fast is refused outright: the old process must
	// never accept a proof created after its own clock.
	fast := signTestProof(t, key, "POST", "/v1/stream", "{}", t0.Unix()+30, testNonce(1))
	if _, _, err := old.authenticate(fast, 1<<16, "", true, nil); proofStatus(err) != 401 {
		t.Fatalf("future proof: %v", err)
	}
	accepted := signTestProof(t, key, "POST", "/v1/stream", "{}", t0.Unix(), testNonce(2))
	if _, _, err := old.authenticate(accepted, 1<<16, "", true, nil); err != nil {
		t.Fatal(err)
	}
	replay := signTestProof(t, key, "POST", "/v1/stream", "{}", t0.Unix(), testNonce(2))
	if _, _, err := old.authenticate(replay, 1<<16, "", true, nil); proofStatus(err) != 401 {
		t.Fatalf("replay in process: %v", err)
	}

	// The process restarts with an empty nonce table; by then the fast
	// client's clock is no longer ahead.
	clock = t0.Add(5 * time.Second)
	restarted := newProofVerifier(testOrigin, now)
	clock = t0.Add(30 * time.Second)
	// Only the accepted proof was ever consumed; replaying its exact bytes
	// must fail even though the new process has an empty nonce table.
	re := httptest.NewRequest(accepted.Method, accepted.RequestURI, strings.NewReader("{}"))
	re.Header = accepted.Header.Clone()
	if _, _, err := restarted.authenticate(re, 1<<16, "", true, nil); proofStatus(err) != 401 {
		t.Errorf("proof accepted before restart was replayed: %v", err)
	}
	fresh := signTestProof(t, key, "POST", "/v1/stream", "{}", clock.Unix(), testNonce(3))
	if _, _, err := restarted.authenticate(fresh, 1<<16, "", true, nil); err != nil {
		t.Fatalf("fresh proof after restart: %v", err)
	}
}

func TestProofRejectsTamperingAndStaleness(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	t0 := time.Unix(1_800_000_000, 0)
	clock := t0.Add(-time.Hour)
	v := newProofVerifier(testOrigin, func() time.Time { return clock })
	clock = t0
	cases := map[string]func() *http.Request{
		"stale": func() *http.Request {
			return signTestProof(t, key, "POST", "/v1/stream", "{}", t0.Unix()-61, testNonce(1))
		},
		"method": func() *http.Request {
			r := signTestProof(t, key, "POST", "/v1/stream", "{}", t0.Unix(), testNonce(2))
			r.Method = "PUT"
			return r
		},
		"query": func() *http.Request {
			r := signTestProof(t, key, "POST", "/v1/info?upstream=a", "{}", t0.Unix(), testNonce(3))
			r.RequestURI = "/v1/info?upstream=b"
			return r
		},
		"body": func() *http.Request {
			r := signTestProof(t, key, "POST", "/v1/stream", "{}", t0.Unix(), testNonce(4))
			r.Body = http.NoBody
			return r
		},
		"bearer": func() *http.Request {
			r := signTestProof(t, key, "POST", "/v1/stream", "{}", t0.Unix(), testNonce(5))
			r.Header.Set("Authorization", "Bearer x")
			return r
		},
		"extra param": func() *http.Request {
			r := signTestProof(t, key, "POST", "/v1/stream", "{}", t0.Unix(), testNonce(6))
			r.Header.Set("Signature-Input", r.Header.Get("Signature-Input")+`;expires=1`)
			return r
		},
	}
	for name, mk := range cases {
		if _, _, err := v.authenticate(mk(), 1<<16, "", true, nil); proofStatus(err) != 401 {
			t.Errorf("%s: %v", name, err)
		}
	}
	other := newProofVerifier("https://other.example.com", func() time.Time { return clock })
	other.start = t0.Unix() - 10
	if _, _, err := other.authenticate(signTestProof(t, key, "GET", "/v1/whoami", "", t0.Unix(), testNonce(7)), 0, "", true, nil); proofStatus(err) != 401 {
		t.Errorf("origin: %v", err)
	}
	disabled := newProofVerifier("", func() time.Time { return clock })
	disabled.start = t0.Unix() - 10
	if _, _, err := disabled.authenticate(signTestProof(t, key, "GET", "/v1/whoami", "", t0.Unix(), testNonce(8)), 0, "", true, nil); proofStatus(err) != 401 {
		t.Errorf("disabled: %v", err)
	}
}

func TestProofUnregisteredKeysCannotExhaustRegisteredNonces(t *testing.T) {
	t0 := time.Unix(1_800_000_000, 0)
	v := newProofVerifier(testOrigin, func() time.Time { return t0.Add(-time.Second) })
	v.now = func() time.Time { return t0 }
	for i := range maxOAuthProofNonces {
		v.oauth["k"+strconv.Itoa(i)] = t0.Unix() + 60
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if _, _, err := v.authenticate(signTestProof(t, key, "POST", "/oauth/device/register", "{}", t0.Unix(), testNonce(1)), 1<<16, "", false, nil); proofStatus(err) != 503 {
		t.Fatalf("full oauth table: %v", err)
	}
	if _, _, err := v.authenticate(signTestProof(t, key, "GET", "/v1/whoami", "", t0.Unix(), testNonce(2)), 0, "", true, nil); err != nil {
		t.Fatalf("registered key blocked by oauth flood: %v", err)
	}
}

// The vector in docs/request-proof.md is the Swift interoperability contract.
func TestProofAcceptsDocumentedVector(t *testing.T) {
	v := newProofVerifier(testOrigin, func() time.Time { return time.Unix(1767225599, 0) })
	v.now = func() time.Time { return time.Unix(1767225600, 0) }
	r := httptest.NewRequest("POST", "/v1/stream?upstream=fake", strings.NewReader(`{"hello":"world"}`))
	r.Header.Set("Content-Digest", "sha-256=:k6I5cakU5erL8KjSUVTNownDwccvu5kU1Hxg88toFYg=:")
	r.Header.Set("Signature-Input", `soma=("@method" "@target-uri" "content-digest");created=1767225600;nonce="AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8";keyid="MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEKvK48OKltk7SD_pK8r1VmoIx29fISl6mPmal6jR2Idp4hQyoN0haMroTI0erFJ0kpdQLcUfJyFAkKUVc3hCSlQ";alg="ecdsa-p256-sha256";tag="soma-request-v1"`)
	r.Header.Set("Signature", "soma=:PbGtBAn2Sm/L2Pm2G3898jW8UGorbAWsSlEsvT/j/55qnzSrdM1Hcgk3wv7peSTrBdJ51nDuyhwPTewsXhT1SQ==:")
	if _, _, err := v.authenticate(r, 1<<16, "", true, nil); err != nil {
		t.Fatal(err)
	}
}
