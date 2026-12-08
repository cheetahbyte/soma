# Soma

Soma extracts axon's model access into `github.com/cheetahbyte/soma`, a Go library with no dependencies outside the standard library.

Implementation is in progress. Local providers, HTTP streaming, blob transfer, partial replies on abort, session recovery, configuration reload, and the `soma` command are available.

## Library

- The root package defines requests, messages, streaming deltas, provider interfaces, and errors.
- `config` reads provider configuration from `models.json` under a caller-supplied root. It also handles model information and caches.
- `auth` handles ChatGPT logins, token refresh, and API-key storage in that root's `auth.json`.
- `provider` holds the registry. Import `provider/openai`, `provider/chat`, or `provider/claudecode` to register their providers.
- `toolserver` serves tools to the installed `claude` program over loopback HTTP.
- `wire` defines the versioned JSON protocol.
- `server` provides an authenticated HTTP handler for streaming replies, provider information, and end-of-run signals.
- Importing `client` registers the remote `soma` provider and its model lister.
- `somatest` contains scripted model, chat, Claude, and login fakes for local tests.

Load configuration with `config.Load(root)`, then build a provider with `provider.New(cfg, cfg.Providers[name])`. `Config.SuggestedDefault()` reports the default model suggested by subscription providers without reading or writing application settings.

## ChatGPT models

A provider with `"api": "codex"` and no `models` takes its models from ChatGPT's model list. `provider.FetchModels` reads it with the stored login, refreshing the token once if ChatGPT rejects it, and the caller caches the result with `config.SaveCatalog`, as for other live model lists. The list is cached for 24 hours, and a failed fetch for 10 minutes.

- Models that ChatGPT hides from its model picker are left out.
- The models keep ChatGPT's priority order. `SuggestedDefault` names the first model of the cached list; without a usable cached list, that provider suggests none.
- `contextWindow` is the model's default context window. The models named in the provider's `maxContext` get the list's larger `max_context_window` instead. `maxContext` defaults to `["gpt-6.1-sol"]`, the only model that OpenAI documents as having no long-context surcharge on a subscription. The list itself says nothing about cost. Add a model when OpenAI documents the same for it, or set `[]` to keep every default window:

  ```json
  "chatgpt": { "api": "codex", "maxContext": ["gpt-6.1-sol", "gpt-6.2-sol"] }
  ```

  A `contextWindow` in `modelOverrides` still wins.
- `thinking` is those of `low`, `medium`, `high`, and `xhigh` the model supports. A model that supports `low` also gets `minimal`, sent as `low`. ChatGPT's `max` and `ultra` are left out. A model without reasoning levels gets `reasoning: false`.
- `off` is not offered, because the list doesn't say whether a model accepts the effort `none`. Add it per model with `modelOverrides`:

```json
"modelOverrides": {
  "gpt-6.1-terra": {
    "thinking": ["off", "minimal", "low", "medium", "high", "xhigh"],
    "effort": { "off": "none", "minimal": "low" }
  }
}
```

Until a fetch succeeds, any model id is accepted with the default values: a 128,000-token context window and every thinking level. A `codex` provider with explicit `models` reads no list.

Before using the library, set `soma.Program` and `soma.Version` to identify the embedding program in messages, login pages, and HTTP user agents. They default to `soma` and `dev`. Set them once, before concurrent use.

Soma preserves axon's existing file formats. It doesn't migrate credentials or manage Claude Code's credentials.

## Single sign-on

Soma signs people in only through [Authentik with OpenID Connect](docs/oidc.md). An identity's first sign-in creates its account; Soma issues client tokens to the programs a person approves. There are no local passwords, root tokens, or single-user mode.

## HTTP libraries

Create a handler with `server.NewMulti(server.MultiOptions{Root: root, BrowserUser: lookup, BrowserLoginURL: loginURL})`, then serve its `Handler()` with Go's HTTP server. `BrowserUser` returns the account of a request's SSO session; `soma serve` provides it from its OIDC sign-in. Create accounts with `server.OIDCUser`. Call `Shutdown(ctx)` when stopping the embedding program. The handler requires a client token and the `Soma-Protocol` version header on every API request.

Configure a remote provider in the asking program's `models.json`:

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

Set `SOMA_TOKEN` to one of your client tokens, for example one that `axon login` obtained. `upstream` defaults to the entry's name. Without an explicit model list, call `provider.FetchModels` to discover models and cache the upstream's conversation capability. Explicit model entries retain their overrides while inheriting cached server metadata.

Streaming replies preserve deltas, messages, usage, and provider error kinds. The client treats quiet or incomplete streams as network errors. Abort recovery requires a later implementation task.

### Server-side prices

Soma calculates `Usage.Cost` on the server. Configure prices on the server's upstream, not on the asking program's `soma` entry.

To fill missing prices from models.dev, set `modelsDev` on the upstream in the server's `models.json`:

```json
{
  "providers": {
    "chatgpt": {
      "api": "codex",
      "modelsDev": "openai"
    }
  }
}
```

The server refreshes opted-in catalogs before handling upstream requests when data is missing or older than 24 hours. Concurrent requests share the refresh. Failed refreshes preserve older rates and wait 10 minutes before retrying. No polling timer runs while idle.

Explicit model prices take precedence over catalog prices. Without usable prices, replies still report tokens, but cost remains zero. For ChatGPT subscriptions, the cost estimates equivalent API usage, not a subscription charge.

### Usage log

The server appends one line to `<root>/usage.jsonl` for each provider call whose reply reports tokens, including aborted calls and replies that never reached the asking side. A line holds `seq`, `time`, `upstream`, `api`, `model`, `sessionId`, `usage`, `stopReason`, and (when present) `traceId`, `spanId`, `parentSpanId`, `ttftMs`, and `elapsedMs`, never message content. The file's first line, `{"id":...}`, names the log; a new log gets a new id and starts again at `seq` 1. When the file grows past `Options.UsageLogBytes` (default 16 MiB), the server keeps the newest lines that fit in half of it.

### Dashboard

`GET /dashboard` shows a person signed in through [SSO](docs/oidc.md) the whole instance's usage over the last 7, 30, or 90 days (`?days=`, default 30): cost, tokens, requests, cache hit rate, and median time to first token against the period before; daily cost per person; and a table per upstream and model with time-to-first-token percentiles and failed replies. It reads every user's usage log and notes logs that were trimmed within the period. Days follow the server's time zone. Without a session it redirects to the SSO login.

### Tracing

`soma/trace` provides zero-dependency W3C Trace Context propagation and opt-in OTLP/HTTP JSON export:

- `client` forwards `Request.Traceparent` (or `trace.Context` on `ctx`) as the W3C `Traceparent` HTTP header.
- `server` extracts `Traceparent`, parents its `soma.stream` span under it, records `traceId`, `spanId`, `parentSpanId`, `ttftMs`, and `elapsedMs` in `usage.jsonl`, and flushes OTLP spans when `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` or `OTEL_EXPORTER_OTLP_ENDPOINT` is set (`OTEL_EXPORTER_OTLP_HEADERS` and `OTEL_SERVICE_NAME`, default `soma`, are also supported). When no endpoint is set, no spans are buffered and no network requests are sent.

`GET /v1/upstreams` returns `{"upstreams": [...]}` with the sorted names of all configured upstreams on the server (excluding `soma` entries).

`GET /v1/usage?after=<seq>` returns `{"id","first","next","entries"}`: the lines with a `seq` above `after` (default 0), about 1 MiB at most per response. `next` is the last `seq` returned, or `after` when none is; a client ahead of the log gets the newest `seq` instead. `first` is the oldest `seq` still kept, so a client can tell that lines were trimmed past its position. Soma's `client` package doesn't call this route.

## The program

The `soma` command lives in the nested module `cmd/soma`, the only module that requires `tailscale.com`. The repository's `go.work` joins both modules. Build it from the repository root:

```sh
go build ./cmd/soma
```

Commands:

- `soma serve [--listen ADDR] [--hostname NAME]` serves the HTTP API on `--listen` (default `127.0.0.1:7662`). It requires the `SOMA_OIDC_*` variables and refuses to start while `SOMA_TOKEN` is set or while any account in `<root>/users.json` has no OIDC identity; on start it drops root token and password hashes left by earlier versions. When `TS_AUTHKEY` is set, it also joins the tailnet as `--hostname` (default `soma`) and serves on port 80 there, keeping the Tailscale state in `<root>/tailscale`. On `SIGTERM` or `SIGINT` it shuts down and exits with status 0.
- `soma user list`, `soma user tokens NAME`, `soma user revoke NAME TOKEN_ID`, and `soma user remove [--purge] NAME` list accounts and their client tokens, revoke a client token, and remove an account. Accounts are created by their first SSO sign-in. Each account has an isolated root under `<root>/users/NAME` (with its own `auth.json`, `usage.jsonl`, caches, blobs, artifacts, and `CLAUDE_CONFIG_DIR`) and inherits provider definitions from `<root>/models.json`.
- `soma login --user NAME codex` prints the ChatGPT sign-in address and reads back the address the browser was sent to after signing in. It stores the login in the account's root, then reads and caches the ChatGPT model list. A list it can't read is a warning; the login still succeeds.
- `soma login --user NAME melious --stdin` reads a Melious API key from the first line of standard input, checks it against Melious, and stores it.
- `soma login --user NAME claude` runs `claude auth login` with `CLAUDE_CONFIG_DIR` set to `<root>/users/NAME/claude-config`.
- `soma version` prints the version.

Environment:

- `SOMA_HOME`: the root holding `users.json`, the shared `models.json`, the caches, and the accounts under `users/`. Defaults to `~/.soma`.
- `SOMA_OIDC_ISSUER`, `SOMA_OIDC_CLIENT_ID`, `SOMA_OIDC_CLIENT_SECRET`, `SOMA_OIDC_REDIRECT_URL`: the required Authentik settings; see [Sign in to Soma with Authentik](docs/oidc.md).
- `TS_AUTHKEY`: optional Tailscale auth key.

## Checks

Go 1.27 or later is required; `cmd/soma` needs Go 1.27.4 or later, the version `tailscale.com` requires. Run formatting checks, vet, build, and the local unit tests for both modules:

```sh
./scripts/check.sh
```

See the [design](docs/designs/soma.md), [multi-user design](docs/designs/multi-user.md), and [implementation plan](docs/plans/2026-11-16-soma.md) for the server and axon integration work.
