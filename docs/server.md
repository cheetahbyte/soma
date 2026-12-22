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

Programs authenticate with client tokens. A person gets one by approving the program in a browser, for example during `axon login`. A program without a browser can get one from `POST /v1/tokens`, authenticated with an existing client token.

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

Create a handler with `server.NewMulti(server.MultiOptions{Root: root, BrowserUser: lookup, BrowserLoginURL: loginURL})`, then serve its `Handler()` with Go's HTTP server. `BrowserUser` returns the account of a request's browser session; `soma serve` provides it from its OIDC or token sign-in. Create accounts with `server.OIDCUser`, or with `server.SingleUser` for one account. Call `Shutdown(ctx)` when stopping the embedding program. The handler requires a client token and the `Soma-Protocol` version header on every API request.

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
- `GET /v1/usage?after=SEQ` returns `{"id","first","next","entries"}`: the lines with a `seq` above `SEQ`, which defaults to 0, and about 1 MiB at most per response.
  - `next` is the last `seq` returned, or `SEQ` when there is none. A client ahead of the log gets the newest `seq` instead.
  - `first` is the oldest `seq` still kept, so a client can tell that lines were trimmed past its position.
  - Soma's `client` package doesn't call this route.

## Tracing

The `trace` package propagates W3C Trace Context and, when configured, exports spans over OTLP/HTTP JSON:

- `client` forwards `Request.Traceparent`, or `trace.Context` on `ctx`, as the W3C `Traceparent` HTTP header.
- `server` reads `Traceparent` and parents its `soma.stream` span under it. It records `traceId`, `spanId`, `parentSpanId`, `ttftMs`, and `elapsedMs` in `usage.jsonl`.
- The server exports spans when `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` or `OTEL_EXPORTER_OTLP_ENDPOINT` is set. It also reads `OTEL_EXPORTER_OTLP_HEADERS` and `OTEL_SERVICE_NAME`, which defaults to `soma`. Without an endpoint, it buffers no spans and sends no requests.
