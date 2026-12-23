# Run the Soma server

The `soma` command serves Soma's HTTP API to programs such as axon. This page is the reference for the command, its HTTP routes, and the data it keeps. To set it up, see [Deploy Soma](deploy.md) for a team or [Host Soma for yourself](single-user.md).

## Commands

The `soma` command lives in the nested module `cmd/soma`, the only module that requires `tailscale.com`. The repository's `go.work` joins both modules. Build it from the repository root:

```sh
go build ./cmd/soma
```

- `soma serve` serves the HTTP API on `--listen`, which defaults to `127.0.0.1:7662`.
  - It requires either the `SOMA_OIDC_*` variables or, for [single-user mode](single-user.md), `SOMA_TOKEN`, but not both.
  - With OIDC, it refuses to start while any account in `<root>/users.json` has no OIDC identity. On start, it drops root token and password hashes left by earlier versions.
  - When `TS_AUTHKEY` is set, it also joins the tailnet as `--hostname`, which defaults to `soma`, and serves on port 80 there. It keeps the Tailscale state in `<root>/tailscale`.
  - On `SIGTERM` or `SIGINT`, it stops accepting new work and waits up to two minutes for active requests. It then cancels unfinished work and shuts down.
- `soma user list`, `soma user tokens NAME`, `soma user revoke NAME TOKEN_ID`, and `soma user remove [--purge] NAME` list accounts and their client tokens, revoke a client token, and remove an account.
- `soma login --user NAME codex` prints the ChatGPT sign-in address and reads back the address the browser was sent to after signing in. It stores the login in the account's root, then reads and caches the ChatGPT model list. A list it can't read is a warning; the login still succeeds.
- `soma login --user NAME melious --stdin` reads a Melious API key from the first line of standard input, checks it against Melious, and stores it.
- `soma login --user NAME claude` runs `claude auth login` with `CLAUDE_CONFIG_DIR` set to `<root>/users/NAME/claude-config`.
- `soma login --user NAME claude --account LABEL` signs in an additional Claude account for [rollover](#claude-account-rollover) and keeps it in `<root>/users/NAME/claude-accounts/LABEL`.
- `soma version` prints the version.

## Restarts

While requests finish, Soma rejects new work with HTTP `503`, `Retry-After: 3`, and a JSON error with `provider: false`, `kind: "draining"`, and `retryAfterMs: 3000`. This response means Soma didn't send the request to a provider.

The Go client retries these rejections and connection failures that occur before dispatch, with backoff and jitter. After a drain response, the client checks `GET /v1/whoami` before resubmitting inference. Retries stop after five minutes or earlier if the caller cancels or reaches its deadline. Catalog requests retain their shorter timeout. The client never automatically replays an interrupted inference stream or a provider error.

## Accounts

An account is created at its owner's first SSO sign-in, or as `owner` in single-user mode. Each account has an isolated root under `<root>/users/NAME`, with its own `auth.json`, `usage.jsonl`, caches, blobs, artifacts, and `CLAUDE_CONFIG_DIR`. It inherits provider definitions from `<root>/models.json`.

Programs authenticate with client tokens. A person gets one by approving the program in a browser, for example during `axon login`. A program without a browser can get one from `POST /v1/tokens`, authenticated with an existing client token that has full access.

Approve each device separately to connect several to one account. Each gets its own token, which you can revoke without affecting the others.

## Device sign-in

A program on any machine can ask for access with the OAuth device flow ([RFC 8628](https://www.rfc-editor.org/rfc/rfc8628)). Requests can be JSON or form-encoded.

1. The program sends `POST /oauth/device` with `client_id`, and optionally `label`, a name for the device, and `scope`:

   ```json
   {"client_id": "callosum", "label": "MacBook Pro", "scope": "inference"}
   ```

   Soma answers:

   ```json
   {
     "device_code": "SECRET",
     "user_code": "BCDF-GHJK",
     "verification_uri": "https://SOMA_HOST/oauth/device",
     "verification_uri_complete": "https://SOMA_HOST/oauth/device?user_code=BCDF-GHJK",
     "expires_in": 600,
     "interval": 2
   }
   ```

2. The program shows the user code and opens `verification_uri_complete`, or shows `verification_uri` for typing the code. It keeps `device_code` to itself.
3. The person signs in; the code survives the sign-in. The page shows the code, label, program, and access. Opening the link approves nothing: the person must select **Approve**.
4. The program polls `POST /oauth/token` with `grant_type=urn:ietf:params:oauth:grant-type:device_code`, `client_id`, and `device_code`. Until approval, the answer is `400` with `authorization_pending`. Afterwards it returns `access_token`, `token_type`, `token_id`, `user`, `client`, and, for a restricted token, `scope`.

### Scopes

Without `scope`, the token has full API access, as before scopes existed. The only device scope is `inference`; any other value is refused with `invalid_scope`. An `inference` token can use only:

| Route | Purpose |
| --- | --- |
| `GET /v1/upstreams`, `GET` and `POST /v1/info` | Discover models |
| `POST /v1/stream`, `/v1/abort`, `/v1/endrun`, `PUT /v1/blobs/{sha256}` | Run models |
| `GET /v1/preferences` | Read the account's [preferences](#account-settings) |
| `GET /v1/whoami` | Read its own identity |
| `DELETE /v1/tokens/{its own id}` | Revoke itself |

Everything else under `/v1/` answers `403`, including listing or creating tokens, usage, limits, and artifacts. No client token, of any scope, can approve a device or change preferences; both need a signed-in browser.

### Compatibility

- Clients that ignore `verification_uri_complete` and `scope` need no change, and existing tokens keep their access. The protocol version is still 2.
- Soma versions without scopes ignore the `scope` request and issue a full-access token. A client that needs a restricted token must check that the token response contains `"scope": "inference"`; if not, it should revoke the token and stop. On such servers, `verification_uri_complete` is also missing.
- `/oauth/authorize` doesn't support `scope`.
- Older Soma versions also ignore the scope of stored tokens. Before you downgrade, revoke restricted tokens; otherwise they get full access.

## Enrollment authorities

Enrollment is separate from ordinary device sign-in. Enable the optional direct HTTPS listener alongside the existing browser listener:

```sh
soma serve --tls-listen :8443 --tls-cert /path/to/chain.pem --tls-key /path/to/key.pem
```

Registered clients must verify Soma's HTTPS certificate and reach it directly or through TCP passthrough. TLS termination at a reverse proxy, forwarded certificate headers, TLS below 1.3, and resumed sessions do not work. Use independently configured, trusted addresses for the direct endpoint and the existing browser login. Do not follow redirects with registration credentials.

1. With a single signing client certificate and no `Authorization` header, send `POST /oauth/device/register` with JSON `{"client_id":"callosum","label":"Home Mac","role":"enroll","credential_expires_at":0}`. Zero is durable; nonzero is an absolute Unix timestamp in seconds. The `enroll` role requires browser consent. For `inference`, use the delegated flow below. The response includes a private `device_code`, browser `user_code`, random `approval_id`, `thumbprint` (`sha256:` followed by the lowercase hex SHA-256 digest of the DER SubjectPublicKeyInfo), `interval`, `expires_in`, `expires_at`, and `credential_expires_at`.
2. Open `/oauth/device` on the normal browser listener and enter the user code. Compare the account, device label and verified key fingerprint before selecting **Enable approvals**. Previewing a request or approving an ordinary sign-in does not authorize enrollment.
3. Poll `POST /oauth/device/complete` with JSON `{"device_code":"SECRET"}` using the same TLS key. Respect the polling interval and back off on `slow_down`. The one-time result contains `registration_id`, `user`, `role`, `thumbprint`, `label`, `approval_id`, `created_at`, `credential_expires_at`, and `approved_by`. No bearer token is issued. Keep device codes private and out of logs. Pending requests disappear on restart; if a completion response is lost, check Connected Apps before starting over.

Open [Connected Apps](/dashboard/connected-apps) on the normal browser listener to inspect and revoke your authorities. Only your signed-in account can revoke its own registrations. A revoked key cannot be registered again; use a new key and explicit consent. Authorities cannot use inference, mint bearer tokens, or manage accounts.

Soma stores only public registration metadata in `<root>/registrations.json`, separately from legacy bearer tokens. Turning off the direct listener disables registration endpoints without changing ordinary login or erasing the registry. Keep the registry when rolling back or restoring state so revocations are preserved when re-enabling enrollment.

### Delegate inference access

1. The runtime generates a separate protected signing key. Start registration as above with `role` set to `inference`. Set `credential_expires_at` to zero for durable access or a future Unix timestamp at most 24 hours away for temporary access. No browser code can authorize inference registration.
2. Share only `approval_id`, `thumbprint`, `expires_at` and `credential_expires_at` with the approving device over the authenticated pairing channel. Never share the private device code or key. The approver must check the fingerprint against a prior trusted commitment for the intended host and verify account, expiry and user consent or a one-use provisioning record. A matching label alone is insufficient.
3. Using its own registered authority certificate and independently configured Soma address, the approver sends `POST /oauth/enroll` with JSON `{"approval_id":"…","thumbprint":"sha256:…","credential_expires_at":0}`. Include the exact expiry even when zero. A `204` confirms approval, not issuance. Neither the account nor the role is caller-selectable. Do not retry ambiguous approvals automatically.
4. Only the runtime completes registration, polling as above with its own original key. Check the returned role, key, account and expiry. `approved_by` identifies the approving registration. Use the same key over direct HTTPS without an Authorization header for inference requests. Do not reuse the transport across accounts or identities.

`GET /v1/whoami` reports the account, `scope: "inference"` and `registration_id`. To disconnect, the runtime calls `DELETE /v1/tokens/{registration_id}` with its own certificate and checks for `204` before discarding its key. If that fails, revoke in Connected Apps.

Revocation and expiry apply to each subsequent request, even on an existing connection. Work already admitted is not rolled back. Revoking the authority prevents completion of pending approvals but does not revoke issued runtime access. In Connected Apps, match **Enrolled by** to the authority registration ID. Revoke affected runtimes separately. If completion is uncertain, check the attempt ID before starting over.

## Account settings

Select your avatar on the dashboard, or open `/dashboard/settings`, to manage your own account:

- **Default model** sets a provider, model, and reasoning effort. Programs read them from `GET /v1/preferences`:

  ```json
  {"upstream": "chatgpt", "model": "gpt-6.2-sol", "reasoningEffort": "high"}
  ```

  An empty string means no preference; `upstream` and `model` are set or empty together. `reasoningEffort` is `off`, `minimal`, `low`, `medium`, `high`, or `xhigh`. Preferences are advice to programs: Soma doesn't apply them to requests, and the model can disappear from the provider later.
- **Connected applications** lists the programs and devices with access, their label, access, and last activity, and revokes them one by one. Activity is recorded at most once a minute per token. A revoked token is refused from the next request; a reply already streaming finishes.

The page uses `/dashboard/api/preferences` (`GET`, `PUT`), `/dashboard/api/tokens` (`GET`, `DELETE` with an ID), `/dashboard/api/upstreams`, and `/dashboard/api/info`. They accept only a browser session, always act on that session's account, and require a matching `Origin` for changes.

## Claude account rollover

Soma can continue on another of your own Claude accounts when the first runs out of quota. It's off by default. Anthropic's terms neither clearly allow nor forbid switching subscriptions at a limit, and forbid sharing an account with other people. Check them before you turn it on; Anthropic can suspend accounts.

1. Sign in the additional account: `soma login --user NAME claude --account second`. Labels use lowercase letters, digits, `-`, and `_`.
2. List it in `<root>/users/NAME/models.json`:

```json
{
  "providers": {
    "claude": { "api": "claude-code", "accounts": ["second"] }
  }
}
```

The default login comes first, then `accounts` in order. Soma skips a listed account that has never been signed in.

- An account that reports a limit is skipped until its reset, or for 15 minutes when Claude Code gives no reset time. A weekly limit for one model family blocks only that family. Unless `allowExtraUsage` is set, an account that starts billing extra usage counts as out of quota.
- A conversation stays on its account, even after an earlier account resets. New conversations start on the first account with quota.
- Claude Code keeps each conversation with its account, so a switch replays the history as text. That input is uncached, images are left out, and long tool results are shortened. A notice in the reply names the new account.
- Soma doesn't switch once part of a reply was sent. The request fails with a `quota` error, and the next one uses the next account.
- When every account is out of quota, the `quota` error's `retryAfterMs` gives the earliest known reset.

Soma remembers limits in memory. After a restart or a configuration change, it asks the first account again.

## Embed the handler

Create a handler with `server.NewMulti(server.MultiOptions{Root: root, BrowserUser: lookup, BrowserLoginURL: loginURL})`, then serve its `Handler()` with Go's HTTP server. `BrowserUser` returns the account of a request's browser session; `soma serve` provides it from its OIDC or token sign-in. Create accounts with `server.OIDCUser`, or with `server.SingleUser` for one account. Call `Shutdown(ctx)` when stopping the embedding program. The handler requires a client token on every API request, and the `Soma-Protocol` version header on all but a [few routes](#routes).

## Connect a remote provider

Programs that use axon's file formats can reach Soma with a `soma` entry in their `models.json`:

```json
{
  "providers": {
    "home": {
      "api": "soma",
      "baseUrl": "http://127.0.0.1:7662",
      "apiKey": "$SOMA_TOKEN",
      "upstream": "chatgpt"
    }
  }
}
```

Set `SOMA_TOKEN` in the program's environment to one of your client tokens, for example one that `axon login` obtained. `upstream` defaults to the entry's name. Without an explicit model list, call `provider.FetchModels` to discover models and cache the upstream's conversation capability. Explicit model entries keep their overrides while inheriting cached server metadata.

Streaming replies preserve deltas, messages, usage, and provider error kinds. The client treats quiet or incomplete streams as network errors.

## Prices

Soma calculates `Usage.Cost` on the server. Configure prices on the server's upstream, not on the asking program's `soma` entry.

The `chatgpt` provider that Soma adds after a Codex login uses OpenAI prices from models.dev automatically. If you define the provider yourself, set `modelsDev` in the server's `models.json` to enable this lookup:

```json
{
  "providers": {
    "chatgpt": { "api": "codex", "modelsDev": "openai" }
  }
}
```

The server refreshes opted-in catalogs before it handles an upstream request, when data is missing or older than 24 hours. Concurrent requests share the refresh. A failed refresh keeps the older rates and waits 10 minutes before it retries. No timer runs while the server is idle.

Explicit model prices take precedence over catalog prices. Without usable prices, replies still report tokens, but the cost is zero. For ChatGPT subscriptions, the cost estimates equivalent API usage, not a subscription charge.

## Read-only usage export

To enable a reporting client, set `SOMA_USAGE_REDIRECT_URL` to its exact HTTPS callback URL without a query or fragment. Leave it unset to disable new grants.

The client requests `client_id=usage-export` through `/oauth/authorize` using the browser sign-in flow and PKCE with `S256`. After approval, `/oauth/token` returns `scope: usage:read`. The token can read only the owner's `/v1/whoami`, `/v1/usage`, and `/v1/limits` endpoints and revoke itself. The usage response omits session and trace identifiers. Removing the callback doesn't revoke existing grants.

To watch for new records, send `GET /v1/usage` with `Accept: text/event-stream`. The stream sends `data: usage` on connection and after appends. Notifications can coalesce. On each notification, read JSON pages from your saved cursor until caught up. Reconnect when the stream ends. Soma closes streams after a minute to renew authorization and during shutdown.

`GET /v1/limits` returns observed subscription windows for the default `chatgpt` and `claude` providers. Each includes the percentage used, window duration in minutes, and observation and reset times in Unix seconds. Soma discards expired readings and readings older than 15 minutes. Windows of an [additional Claude account](#claude-account-rollover) carry its label in `account`. An absent window means unknown, not zero. Reading the endpoint doesn't trigger inference. Soma asks ChatGPT for the current usage at most once every five minutes, so an idle account still reports its windows. Identify a window by `windowMinutes`, not `name`: `primary` is a weekly window on some ChatGPT plans. For the default Claude Code provider with an isolated account directory, Soma also requests structured usage from the CLI at most once every five minutes. It skips transcript analysis.

## Usage log

The server appends one line to the account's `usage.jsonl` for each provider call whose reply reports tokens. This includes aborted calls and replies that never reached the asking side.

- A line holds `seq`, `time`, `upstream`, `api`, `model`, `sessionId`, `usage`, and `stopReason`, and, when present, `traceId`, `spanId`, `parentSpanId`, `ttftMs`, and `elapsedMs`. It never holds message content.
- The file's first line, `{"id":...}`, names the log. A new log gets a new id and starts again at `seq` 1.
- When the file grows past `Options.UsageLogBytes`, which defaults to 16 MiB, the server keeps the newest lines that fit in half of it.

## Dashboard

`GET /dashboard` shows a signed-in person the usage of the whole instance for today (`?days=1`) or the last 7, 30, or 90 days. Choose the range with `?days=`, which defaults to 30; `?view=me` limits it to your own usage.

The dashboard shows:

- Cost, tokens, requests, cache hit rate, and median time to first token, against the period before.
- Cost or tokens per person. Today shows hourly usage since server midnight and compares totals with yesterday at the same time. Longer ranges show daily usage.
- A table per upstream and model with time-to-first-token percentiles and failed replies.

It reads every account's usage log and notes logs that were trimmed within the period. Days follow the server's time zone. Without a session, it redirects to the sign-in page.

The page is the web app in [`web/src/`](web.md), embedded in the binary. It reads `GET /dashboard/api` with the same `days` and `view` parameters, which returns the numbers as JSON to a signed-in browser and `401` otherwise.

## Model catalogs

Live model catalogs expire after 15 minutes. Soma refreshes an expired catalog on the next catalog request, not on a background timer. Failed fetches are cached for 10 minutes. Pricing metadata from models.dev retains its separate 24-hour lifetime.

To refresh immediately, send `POST /v1/info?upstream=NAME` with your client token and the current `Soma-Protocol` header. Replace `NAME` with the upstream name. This bypasses both successful and failed model-list caches and returns the updated catalog. Explicit `models` configurations remain unchanged. Other clients can retain their own cached lists; refresh those clients to see the new catalog.

## Routes

- `GET /v1/info?upstream=NAME` returns the upstream's model catalog, refreshing it when expired.
- `POST /v1/info?upstream=NAME` forces live model discovery and returns the refreshed catalog. It requires the same authentication and protocol header as GET.
- `GET /v1/upstreams` returns `{"upstreams": [...]}`, the sorted names of all configured upstreams on the server, except `soma` entries.
- `GET /v1/preferences` returns the account's `upstream`, `model`, and `reasoningEffort` [preferences](#account-settings).
- `GET /v1/whoami` returns `user`, `client`, `token_id`, and, for a restricted token, `scope`.
- `GET /v1/tokens` lists the account's tokens with `id`, `client`, `created`, and, when present, `label`, `scope`, `expiresAt`, `revokedAt`, and `lastUsed`. `POST /v1/tokens` creates a full-access token, and `DELETE /v1/tokens/ID` revokes one.
- `/v1/preferences`, `/v1/whoami`, and `/v1/tokens` work without the `Soma-Protocol` header.
- `GET /v1/usage?after=SEQ` returns `{"id","first","next","entries"}`: the lines with a `seq` above `SEQ`, which defaults to 0, and about 1 MiB at most per response.
  - `next` is the last `seq` returned, or `SEQ` when there is none. A client ahead of the log gets the newest `seq` instead.
  - `first` is the oldest `seq` still kept, so a client can tell that lines were trimmed past its position.
  - Soma's `client` package doesn't call this route.

## Tracing

The `trace` package propagates W3C Trace Context and, when configured, exports spans over OTLP/HTTP JSON:

- `client` forwards `Request.Traceparent`, or `trace.Context` on `ctx`, as the W3C `Traceparent` HTTP header.
- `server` reads `Traceparent` and parents its `soma.stream` span under it. It records `traceId`, `spanId`, `parentSpanId`, `ttftMs`, and `elapsedMs` in `usage.jsonl`.
- The server exports spans when `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` or `OTEL_EXPORTER_OTLP_ENDPOINT` is set. It also reads `OTEL_EXPORTER_OTLP_HEADERS` and `OTEL_SERVICE_NAME`, which defaults to `soma`. Without an endpoint, it buffers no spans and sends no requests.
