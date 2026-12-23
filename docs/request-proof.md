# Soma request proof

Request proof lets clients authenticate with their registered P-256 keys when a proxy such as Railway terminates TLS and Soma cannot perform mutual TLS (mTLS) with the client. mTLS and bearer authentication still work where supported. On authenticated routes, the presence of either `Signature` or `Signature-Input` selects proof mode exclusively. An invalid proof returns `401` on a proof-capable route, with no fallback. Do not send `Authorization` or present a client certificate alongside a proof. Routes outside the proof scope reject proof identities with `403`.

## Configure the public origin

Set `SOMA_PUBLIC_ORIGIN` to the external HTTPS origin, for example `https://soma.example.com`. If unset, proof is disabled. The server lowercases the host (retaining any explicit port) and removes an optional root slash. Use that origin alone as the client's `baseUrl`, without a path, query, fragment, or user info.

`@target-uri` is the configured origin concatenated with the raw origin-form request target that Soma receives: the escaped path starting with `/`, followed by `?` and the raw query if present. Soma ignores `Host` and `X-Forwarded-*` when constructing it. The proxy must preserve the path and query, including percent escapes and parameter order. Sign the actual method and target sent on the wire, not a decoded or reconstructed equivalent.

## Wire format

Soma uses a fixed profile of [RFC 9421](https://www.rfc-editor.org/rfc/rfc9421), not a general HTTP Message Signatures parser. Send exactly one value for each of the following headers. The verifier matches the values against these anchored Go regular expressions, respectively:

```text
Signature-Input: ^soma=(\("@method" "@target-uri" "content-digest"\);created=([0-9]{1,12});nonce="([A-Za-z0-9_-]{43})";keyid="([A-Za-z0-9_-]{1,256})";alg="ecdsa-p256-sha256";tag="soma-request-v1")$
Signature:       ^soma=:([A-Za-z0-9+/]{86}==):$
Content-Digest:  ^sha-256=:([A-Za-z0-9+/]{43}=):$
```

- `Signature-Input` uses label `soma`, components `("@method" "@target-uri" "content-digest")`, and parameters `created;nonce;keyid;alg;tag`, in precisely that order. `created` is a decimal Unix timestamp in seconds. `nonce` is 32 cryptographically random bytes in base64url without padding. `keyid` is the P-256 public key's DER SubjectPublicKeyInfo (SPKI) in base64url without padding. The algorithm and tag are literal values.
- `Signature` carries 64 bytes of ECDSA output: the unsigned big-endian integers `r` and `s`, each left-padded to 32 bytes, concatenated as `r || s` and encoded in padded standard base64. Do not send a DER signature.
- `Content-Digest` uses [RFC 9530](https://www.rfc-editor.org/rfc/rfc9530) `sha-256` over the exact request body bytes, in padded standard base64 between colons. Always include it, even for an empty body: `sha-256=:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU=:`.

The signature base is the UTF-8 bytes of these four lines joined by LF (`0x0a`), with no trailing LF or CR. Each colon is followed by one space. `@signature-params` takes the exact `Signature-Input` value **after** `soma=`. Sign the SHA-256 hash of those base bytes using ECDSA P-256. See the [test vector](#test-vector) for a worked example.

```text
"@method": <method as sent>
"@target-uri": <configured origin><raw path and query>
"content-digest": <exact Content-Digest value>
"@signature-params": <exact Signature-Input value without soma=>
```

## Freshness, replay, and scope

The server checks `now - 60 <= created <= now`, using Unix seconds, and also requires `created` to be strictly later than the server process's start second. Synchronize client and server clocks: the client must not run ahead of the server. There is no future tolerance because it would allow a proof accepted before a restart to have a timestamp after the restart fence. A client signing in the server's start second must retry with a later timestamp and a fresh nonce.

Soma records `(thumbprint, nonce)` in memory after verifying the body and before dispatch. An entry remains live through `created + 60` inclusive; reuse during that period returns `401`. The `/v1/` table holds up to 131,072 entries; the separate registration OAuth table holds up to 4,096 entries, including proofs from keys not yet registered. If a table is still full after pruning expired entries, Soma returns `503`. The process-start fence protects across restarts without persisting the table. Use a single replica: replicas do not share nonce state.

The thumbprint is `"sha256:" + hex(sha256(SPKI DER))`, with lowercase hex. This is the same identity as mTLS, which hashes the certificate's SPKI bytes. Presenting the public key in `keyid` does not itself grant access:

- `/v1/*` requires an active `inference` registration belonging to an existing user.
- `/oauth/device/register`, `/oauth/device/complete`, and `/oauth/enroll` apply the same registration and role checks as mTLS. Register and complete can use a key that is not yet registered; completion must prove possession of the key bound to the pending registration. Enrollment approval requires an active `enroll` authority.

OAuth proof bodies are limited to 64 KiB. Other requests are verified in memory up to 16 MiB, except blob and artifact `PUT` requests (`/v1/blobs/*` and `/v1/artifacts/*`), which retain their existing upload limits and spool to a temporary file above 16 MiB. Over-limit bodies return `413`. The entire body must verify before dispatch. Response formats and response streaming are unchanged.

## Swift clients

Use `P256.Signing.PrivateKey` or `SecureEnclave.P256.Signing.PrivateKey` for the registered key. `publicKey.derRepresentation` is the SPKI DER (not an X9.63 point). CryptoKit's `signature(for: Data(base.utf8))` hashes internally with SHA-256: do not prehash when using the message overload. The signature's `rawRepresentation` is already `r || s`. With `SecKey`, call `SecKeyCreateSignature` with `.ecdsaSignatureMessageX962SHA256` and the base bytes, then decode the returned DER sequence of two integers. Remove any sign-padding byte and left-pad each unsigned integer to 32 bytes before concatenating them.

Build the request from the trusted origin and the exact encoded target before signing. This example uses a body already in memory; for an upload, hash the stream incrementally with `SHA256.update(data:)` before sending the headers, then reopen the same bytes or spool them for sending. Do not hash a separate serialization. Generate a fresh nonce and timestamp on every attempt, including retries.

```swift
import CryptoKit
import Foundation
import Security

func base64url(_ data: Data) -> String {
    data.base64EncodedString()
        .replacingOccurrences(of: "+", with: "-")
        .replacingOccurrences(of: "/", with: "_")
        .replacingOccurrences(of: "=", with: "")
}

func signedRequest(key: P256.Signing.PrivateKey, body: Data) throws -> URLRequest {
    let target = "https://soma.example.com/v1/stream?upstream=fake"
    let method = "POST"
    var request = URLRequest(url: URL(string: target)!)
    request.httpMethod = method
    request.httpBody = body
    request.setValue("application/json", forHTTPHeaderField: "Content-Type")

    var random = [UInt8](repeating: 0, count: 32)
    let status = random.withUnsafeMutableBytes {
        SecRandomCopyBytes(kSecRandomDefault, $0.count, $0.baseAddress!)
    }
    guard status == errSecSuccess else {
        throw NSError(domain: NSOSStatusErrorDomain, code: Int(status))
    }
    let nonce = base64url(Data(random))
    let keyID = base64url(key.publicKey.derRepresentation)
    let created = Int64(Date().timeIntervalSince1970)
    let digest = "sha-256=:\(Data(SHA256.hash(data: body)).base64EncodedString()):"
    let params = #"("@method" "@target-uri" "content-digest");created=\#(created);nonce="\#(nonce)";keyid="\#(keyID)";alg="ecdsa-p256-sha256";tag="soma-request-v1""#
    let base = [
        "\"@method\": \(method)",
        "\"@target-uri\": \(target)",
        "\"content-digest\": \(digest)",
        "\"@signature-params\": \(params)",
    ].joined(separator: "\n")
    let raw = try key.signature(for: Data(base.utf8)).rawRepresentation
    request.setValue(digest, forHTTPHeaderField: "Content-Digest")
    request.setValue("soma=\(params)", forHTTPHeaderField: "Signature-Input")
    request.setValue("soma=:\(raw.base64EncodedString()):", forHTTPHeaderField: "Signature")
    return request
}
```

Send with a `URLSession` that refuses redirects: on a default or ephemeral session, implement `URLSessionTaskDelegate.urlSession(_:task:willPerformHTTPRedirection:newRequest:completionHandler:)` and call `completionHandler(nil)`. Leave server TLS validation enabled, but do not configure client certificate or bearer credentials. The Go client offers `NewSigningTransport` for an origin-bound transport and `NewSigned` for an origin-bound provider client that does not follow redirects.

## Test vector

This fixture is for offline verification, not a live request: the timestamp and nonce are fixed and the private key is public. The method is `POST`, origin `https://soma.example.com`, raw target `/v1/stream?upstream=fake`, and body `{"hello":"world"}` (UTF-8, no trailing newline). `created` is `1767225600`, and the nonce bytes are `00 01 … 1f`.

The private scalar is the unsigned big-endian SHA-256 of `soma-request-proof-test-vector`, reduced modulo the P-256 group order. The hash is already in `[1, n-1]`, so reduction leaves it unchanged:

```text
602d94294a575850eb1fd42ac05450d8b3cd0468de7263b3f1533a620c8bceb1
```

The `keyid` is `MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEKvK48OKltk7SD_pK8r1VmoIx29fISl6mPmal6jR2Idp4hQyoN0haMroTI0erFJ0kpdQLcUfJyFAkKUVc3hCSlQ`.

```http
Content-Digest: sha-256=:k6I5cakU5erL8KjSUVTNownDwccvu5kU1Hxg88toFYg=:
Signature-Input: soma=("@method" "@target-uri" "content-digest");created=1767225600;nonce="AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8";keyid="MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEKvK48OKltk7SD_pK8r1VmoIx29fISl6mPmal6jR2Idp4hQyoN0haMroTI0erFJ0kpdQLcUfJyFAkKUVc3hCSlQ";alg="ecdsa-p256-sha256";tag="soma-request-v1"
Signature: soma=:PbGtBAn2Sm/L2Pm2G3898jW8UGorbAWsSlEsvT/j/55qnzSrdM1Hcgk3wv7peSTrBdJ51nDuyhwPTewsXhT1SQ==:
```

The exact signature base (omit the newline after the last line):

```text
"@method": POST
"@target-uri": https://soma.example.com/v1/stream?upstream=fake
"content-digest": sha-256=:k6I5cakU5erL8KjSUVTNownDwccvu5kU1Hxg88toFYg=:
"@signature-params": ("@method" "@target-uri" "content-digest");created=1767225600;nonce="AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8";keyid="MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEKvK48OKltk7SD_pK8r1VmoIx29fISl6mPmal6jR2Idp4hQyoN0haMroTI0erFJ0kpdQLcUfJyFAkKUVc3hCSlQ";alg="ecdsa-p256-sha256";tag="soma-request-v1"
```

Signature verifiers must accept this signature for this key and base. Randomized ECDSA signers will generally produce different signature bytes for the same base; check signature validity, not byte equality.
