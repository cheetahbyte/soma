# Multi-user soma on a single instance

**Status:** implemented, 2026-12-07. Authentication, single-user mode, and account management are superseded by [oidc-only.md](oidc-only.md).

Terms used here extend [soma.md](soma.md). An **instance root** is `SOMA_HOME` (default `~/.soma`), holding shared server state and the user registry. A **user root** is `<SOMA_HOME>/users/<name>`, holding one person's credentials, caches, usage log, blobs, artifacts, and Claude Code state. **Single-user mode** is today's `soma serve` with `SOMA_TOKEN` and one root. **Multi-user mode** is one `soma serve` process serving multiple users, each authenticated with their own bearer token and isolated in their own user root.

## Problem

- Today's design runs one soma server per person ([soma.md](soma.md), scenario 19). For a small team, family, or shared homelab, running a separate container, persistent volume, and Tailscale node per person adds operational overhead and cost.
- Each person still has their own provider accounts (ChatGPT/Codex OAuth login, Claude Code subscription, API keys) and wants their own usage log, artifact/blob isolation, and Claude conversation state.
- Clients (`client/` and `axon`) should not need protocol changes or multi-user awareness to talk to a shared instance.

## Solution

One `soma serve` process hosts multiple users by giving each user an isolated user root under `<SOMA_HOME>/users/<name>` and routing authenticated HTTP requests to a per-user `*server.Server` instance.

Each user authenticates with their own bearer token, whose SHA-256 hash is stored in `<SOMA_HOME>/users.json`. Because every client already sends `Authorization: Bearer <token>`, the wire protocol and `client` package stay unchanged: each person simply points their `axon` config at the same `baseUrl` with their own token.

Provider definitions can be shared via a base `<SOMA_HOME>/models.json` with optional per-user overrides in `<user-root>/models.json`, while credentials (`auth.json` and Claude Code's `CLAUDE_CONFIG_DIR`) are always strictly per-user.

## Behavior

### Modes and startup

1. **Single-user mode is unchanged.** When `<SOMA_HOME>/users.json` does not exist, `soma serve` behaves exactly as today: it requires `SOMA_TOKEN` and serves directly from `SOMA_HOME`.
2. **Multi-user mode activates when `users.json` exists.** In multi-user mode, `SOMA_TOKEN` is not used. If both `users.json` and `SOMA_TOKEN` are present at startup, `soma serve` refuses to start with exit status 2 and an error explaining the conflict, so an operator never assumes `SOMA_TOKEN` still grants access.
3. **Zero users is valid.** An empty `users.json` (`{"users":{}}`) starts cleanly and rejects all requests with `401 Unauthorized` until a user is added via `soma user add`.

### Directory layout

```text
<SOMA_HOME>/
  users.json                 # user registry (hashed tokens)
  users.lock                 # advisory lock for CLI writes to users.json
  models.json                # optional shared base provider definitions
  cache/models/              # shared models.dev pricing cache (modelsdev-*.json)
  tailscale/                 # shared tsnet state (when TS_AUTHKEY is set)
  users/
    <name>/
      models.json            # optional per-user provider overrides/additions
      auth.json              # per-user Codex OAuth login and API keys
      auth.lock              # per-user auth lock
      cache/models/          # per-user live provider catalogs (codex, openai-chat)
      usage.jsonl            # per-user token usage log
      blobs/                 # per-user blob cache
      artifacts/             # per-user artifact cache
      claude-work/           # per-user Claude Code working directory
      claude-config/         # per-user CLAUDE_CONFIG_DIR (credentials & sessions)
```

### Authentication and routing

4. **Per-user bearer tokens.** Every request carries `Authorization: Bearer <token>` and `Soma-Protocol`. The router hashes the presented token with SHA-256 and matches it against the hashes in `users.json` in constant time. Unknown or missing tokens return `401 Unauthorized` with the same `wire.Error` format as single-user mode.
5. **Hot reload of `users.json`.** On each request, the router checks the modification time and size of `users.json` (matching the existing `stamp` pattern in `server/server.go`). Adding a user, rotating a token, or removing a user takes effect on the next request without restarting `soma serve`.
6. **Lazy per-user servers.** A user's `*server.Server` is created on their first authenticated request and reused thereafter. When a user is removed from `users.json`, the router stops routing new requests to them and asynchronously calls `Shutdown` on their `*server.Server` so any active `claude` processes are terminated.
7. **Complete runtime isolation.** Streams (`POST /v1/abort`), runs (`POST /v1/endrun`), blobs (`PUT /v1/blobs/{sha256}`), artifacts (`/v1/artifacts/...`), usage logs (`GET /v1/usage`), and provider instances are scoped to the authenticated user's `*server.Server`. One user cannot abort another user's stream, read another user's artifacts or usage log, or evict another user's blobs.
8. **Tracing.** When tracing is active, the router attaches the authenticated username as a `soma.user` span attribute on `soma.stream`. Tokens are never logged, traced, or included in error messages.
9. **Shutdown.** On `SIGTERM`/`SIGINT`, `Multi.Shutdown(ctx)` stops accepting new requests and shuts down all active per-user `*server.Server` instances concurrently, waiting for token refreshes and `claude` subprocess teardown within `ctx`.

### Configuration inheritance

10. **Shared base with per-user overrides.** When loading a user's configuration, soma reads `<SOMA_HOME>/models.json` (if present) as the base provider map, then overlays `<user-root>/models.json` (if present). A provider entry in the user's `models.json` replaces the same-named entry from the base.
11. **Credentials are always per-user.** `auth.json` is read only from `<user-root>/auth.json`. Subscription defaults (`chatgpt`, `claude`, `melious`) are evaluated per user against their merged providers and their own `auth.json`.
12. **`$ENV_NAME` expansion boundary.** Environment variable expansion (`"$ENV_NAME"` in `apiKey`) is permitted in the admin-managed base `<SOMA_HOME>/models.json`, but disabled for providers defined in `<user-root>/models.json` so a user-level config cannot read server environment variables such as `TS_AUTHKEY`.
13. **Hot reload of both configs.** A user's `*server.Server` stamps `<SOMA_HOME>/models.json`, `<user-root>/models.json`, and `<user-root>/auth.json`, reloading whenever any of the three changes.
14. **Shared `models.dev` cache, per-user live catalogs.** Public `models.dev` pricing metadata (`modelsdev-*.json`) is cached under `<SOMA_HOME>/cache/models/` and shared across users. Live provider catalogs (such as ChatGPT/Codex model lists, which depend on a user's subscription tier) stay under `<user-root>/cache/models/`.

### Claude Code isolation

15. **Per-user `CLAUDE_CONFIG_DIR`.** Each user's `config.Config` sets `ClaudeConfigDir` to `<user-root>/claude-config` (created with mode `0o700`) and `ClaudeDir` to `<user-root>/claude-work`. When `ClaudeConfigDir` is non-empty, `provider/claudecode` sets `CLAUDE_CONFIG_DIR=<dir>` in the child `claude` process's environment.
16. **Credentials remain Claude's responsibility.** As in single-user mode, soma never reads or stores Claude credentials. Each user's Claude login is performed with `claude` pointed at that user's `CLAUDE_CONFIG_DIR`. On Linux/Docker (the documented deployment target in [deploy.md](../deploy.md)), `CLAUDE_CONFIG_DIR` isolates both credentials and conversation files.
17. **Single-user compatibility.** In single-user mode (and local library mode), `ClaudeConfigDir` is empty and `CLAUDE_CONFIG_DIR` is not overridden, preserving existing behavior.

### CLI user and account management

18. **User lifecycle commands:**
    - `soma user add <name>`: validates `<name>`, creates `<SOMA_HOME>/users/<name>/` (`0o700`), generates a 32-byte random bearer token, stores its SHA-256 hash in `users.json` (under `users.lock`, atomic rename, `0o600`), and prints the plaintext token once to stdout.
    - `soma user list`: prints sorted usernames and creation timestamps.
    - `soma user rotate-token <name>`: generates a new token for `<name>`, replaces the stored hash in `users.json`, and prints the new token once.
    - `soma user remove <name> [--purge]`: removes `<name>` from `users.json`. Without `--purge`, the user's directory is left on disk (preventing accidental loss of rotating refresh tokens or usage logs); with `--purge`, `<SOMA_HOME>/users/<name>` is deleted.
19. **Per-user logins:**
    - `soma login --user <name> codex`: runs the existing ChatGPT paste-back login against `<SOMA_HOME>/users/<name>`.
    - `soma login --user <name> melious --stdin`: validates and stores a Melious API key in `<SOMA_HOME>/users/<name>/auth.json`.
    - `soma login --user <name> claude`: execs `claude auth login` with `CLAUDE_CONFIG_DIR=<SOMA_HOME>/users/<name>/claude-config` attached to the terminal, so operators do not have to set the environment variable by hand.
    - Without `--user`, `soma login` operates on `SOMA_HOME` as today. If `users.json` exists and `--user` is omitted, `soma login` prints an error asking for `--user <name>` so credentials are not accidentally written to the instance root.

## Decisions

- **Wrap per-user `*server.Server` instances instead of threading `userID` through every map and store.** `server.Server` already encapsulates config, providers, runs, streams, blobs, artifacts, and usage logs around one `Root`. Reusing it guarantees isolation by construction, keeps single-user code simple, and makes per-user teardown on user removal trivial.
- **Store only SHA-256 hashes of tokens in `users.json`.** Tokens are high-entropy 256-bit random values, so fast SHA-256 hashing is cryptographically sound without bcrypt/argon2 latency on every HTTP request, while ensuring `users.json` does not contain usable bearer secrets if read.
- **No wire protocol or `client` changes.** Keeping `Authorization: Bearer <token>` as the sole auth mechanism means existing `axon` setups and sandboxes work unchanged.
- **Isolate Claude Code via `CLAUDE_CONFIG_DIR`, not `HOME`.** Setting `CLAUDE_CONFIG_DIR` targets only Claude Code's config, credentials, and session files without breaking tools or libraries that expect a normal `HOME` (e.g. Node/npm paths in the container).
- **Defer Tailscale identity (`WhoIs`) to [#2](https://github.com/cheetahbyte/soma/issues/2).** Multi-user bearer tokens cover both laptops and sandboxes uniformly. The router's auth resolution will be structured cleanly so an optional `UserFromRequest` hook for Tailscale `WhoIs` can be added later without redesigning `users.json` or `server.Multi`.
- **Defer self-service HTTP/web login to a later iteration.** CLI-based onboarding (`soma user add`, `soma login --user`) matches today's Railway shell workflow ([deploy.md](../deploy.md)) and avoids adding unauthenticated/session web flows before multi-user core isolation is proven.
- **Refuse startup if both `users.json` and `SOMA_TOKEN` are set.** Silent precedence between single-user and multi-user auth is a security footgun; failing fast makes the active mode explicit.

## Interfaces and data

### `users.json`

Stored at `<SOMA_HOME>/users.json` with mode `0o600`, written atomically via temp file + rename under `<SOMA_HOME>/users.lock`:

```json
{
  "users": {
    "alice": {
      "tokenHash": "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
      "created": "2026-12-07T10:00:00Z"
    }
  }
}
```

Username rules: 1–64 characters, lowercase ASCII letters, digits, `-`, and `_`, starting with a letter or digit (`^[a-z0-9][a-z0-9_-]{0,63}$`). Rejects `.`, `..`, and path separators.

### `config` package

- `config.LoadOptions` (or `config.LoadWithOptions(opts LoadOptions)`):
  - `Root string` — user root (`auth.json`, user `models.json`, live catalogs).
  - `BaseModelsRoot string` — optional instance root holding shared `models.json`.
  - `ModelsDevRoot string` — optional root for shared `models.dev` cache (defaults to `Root`).
  - `DisallowUserEnvKeys bool` — when true, providers originating from `Root/models.json` reject `$ENV_NAME` expansion in `Key()`.
- `config.Config` gains `ClaudeConfigDir string` and `ModelsDevRoot string` (plus tracking which providers came from user `models.json` for the `$ENV_NAME` check).
- `config.Load(root)` remains unchanged for all existing callers.

### `server` package

- `server.Options` gains:
  - `BaseModelsRoot string`
  - `ModelsDevRoot string`
  - `ClaudeConfigDir string`
  - `DisallowUserEnvKeys bool`
  - `User string` (optional, for the `soma.user` trace span attribute)
  - `SkipTokenCheck bool` (internal or unexported helper used when `Multi` has already authenticated the request)
- `server.MultiOptions`:
  - `Root string` (instance root)
  - `KeepAlive`, `Grace`, `BlobCacheBytes`, `ArtifactCacheBytes`, `UsageLogBytes` (applied per user)
  - `Exporter trace.Exporter`
- `server.NewMulti(o MultiOptions) (*Multi, error)` exposing:
  - `Handler() http.Handler`
  - `Shutdown(ctx context.Context) error`

### `cmd/soma`

```text
usage: soma <command>
commands:
  serve [--listen <addr>] [--hostname <name>]
  user add <name>
  user list
  user rotate-token <name>
  user remove <name> [--purge]
  login [--user <name>] codex | melious --stdin | claude
  version
```

## Affected code

| Path | Change |
| --- | --- |
| `config/config.go` | Add `LoadOptions` / `LoadWithOptions` for base+user `models.json` merge, `ClaudeConfigDir`, `ModelsDevRoot`, and `DisallowUserEnvKeys`. Keep `Load(root)` unchanged. |
| `config/modelsdev.go`, `config/modelsdev_fetch.go` | Read/write `modelsdev-*.json` under `cfg.ModelsDevRoot` (defaulting to `cfg.Root`). |
| `provider/claudecode/provider.go`, `provider/claudecode/process.go` | Pass `cfg.ClaudeConfigDir` to `spawn`; when non-empty, create dir (`0o700`) and set `CLAUDE_CONFIG_DIR` in `cmd.Env`. |
| `trace/span.go` | Add `AttrSomaUser = "soma.user"`. |
| `server/server.go` | Wire new `Options` fields (`BaseModelsRoot`, `ModelsDevRoot`, `ClaudeConfigDir`, `DisallowUserEnvKeys`, `User`), stamp base `models.json` alongside user `models.json`/`auth.json`, record `soma.user` span attribute when set. |
| `server/users.go` (new) | `users.json` reader/writer, username validation, token generation & SHA-256 hashing, `users.lock`. |
| `server/multi.go` (new) | `Multi` router: hot-reload `users.json`, constant-time token hash lookup, lazy per-user `*Server` lifecycle, removal teardown, concurrent `Shutdown`. |
| `cmd/soma/main.go` | Add `user` command dispatch and update usage text. |
| `cmd/soma/user.go` (new) | Implement `soma user add|list|rotate-token|remove`. |
| `cmd/soma/login.go` | Add `--user <name>` flag and `claude` login subcommand. |
| `cmd/soma/serve.go` | Detect `users.json` to start `server.NewMulti`, enforce conflict check with `SOMA_TOKEN`. |
| `README.md`, `docs/deploy.md` | Document multi-user mode, `soma user` commands, and multi-user container setup. |

## Testing

All tests remain local (no real keys or external network calls):

1. **Config inheritance & security (`config/`):** base `models.json` + user override merge, shared `models.dev` cache path, per-user subscription defaults, and rejection of `$ENV_NAME` keys in user `models.json` while allowing them in base `models.json`.
2. **Claude Code isolation (`provider/claudecode/`):** verify `CLAUDE_CONFIG_DIR` is passed to the spawned fake `claude` process when `ClaudeConfigDir` is set and untouched when empty.
3. **User store (`server/`):** username validation, atomic `users.json` writes, token generation/hashing, rotation, removal, and `--purge`.
4. **Multi-user HTTP isolation (`server/`):** end-to-end tests with two users (`alice`, `bob`) against `server.NewMulti` using `client` and `somatest` fakes:
   - Each user's token routes only to their own upstreams and credentials.
   - Invalid/revoked/rotated tokens return `401 Unauthorized`.
   - `users.json` hot-reload adds, rotates, and removes users without restarting; removing a user shuts down their server.
   - Cross-user isolation of streams/abort, artifacts, blobs, and `GET /v1/usage`.
   - Shared base `models.json` hot-reload propagates to users.
5. **CLI (`cmd/soma/`):** tests for `soma user add|list|rotate-token|remove`, `soma login --user`, and `soma serve` single-user vs multi-user startup validation.

## Out of scope

- **Tailscale identity (`WhoIs`) authentication** — tracked in [#2](https://github.com/cheetahbyte/soma/issues/2).
- **Self-service HTTP/web onboarding** (letting users paste OAuth URLs or set API keys over HTTP without shell access).
- **Per-user rate limits, spending caps, or concurrent-process quotas.**
- **Cross-user sharing of artifacts, blobs, or sessions.**
- **macOS Keychain isolation for Claude Code** (multi-user Claude Code targets Linux/Docker via `CLAUDE_CONFIG_DIR`).
