# Soma

Soma is a model proxy server and Go library for ChatGPT, Claude, and other providers. The server holds your provider logins, so programs like axon only need a Soma client token. The Go library has no dependencies outside the standard library.

Soma is in active development.

## Get started

To build the server and web app, you need Go 1.27.4 or later and [Bun](https://bun.sh). The Go library alone requires Go 1.27 or later.

1. Build the dashboard [web app](docs/web.md) and the `soma` binary from the repository root:

   ```sh
   (cd web && bun install && bun run build)
   go build ./cmd/soma
   ```

2. Choose a sign-in mode and start the server:
   - **Single user:** Set `SOMA_TOKEN` and run `soma serve`. See [Host Soma for yourself](docs/single-user.md).
   - **Team:** Configure Authentik with OpenID Connect (OIDC). See [Sign in to Soma with Authentik](docs/oidc.md) or [Deploy Soma](docs/deploy.md).

3. Log in to a provider for an account:

   ```sh
   soma login --user NAME codex
   ```

   Replace `NAME` with the account name (`owner` in single-user mode).

4. Connect axon and approve it in the browser:

   ```sh
   axon login http://SOMA_HOST
   ```

   Replace `SOMA_HOST` with the server address.

Open `http://SOMA_HOST/dashboard` to view the usage dashboard.

## Environment variables

| Variable | Description |
| --- | --- |
| `SOMA_HOME` | Data directory for accounts, caches, and configuration. Defaults to `~/.soma`. |
| `SOMA_TOKEN` | Sign-in token for single-user mode. |
| `SOMA_OIDC_ISSUER`, `SOMA_OIDC_CLIENT_ID`, `SOMA_OIDC_CLIENT_SECRET`, `SOMA_OIDC_REDIRECT_URL` | Authentik OIDC settings for team mode. |
| `TS_AUTHKEY` | Optional Tailscale auth key to serve on your tailnet. |

## Documentation

- [Run the Soma server](docs/server.md): Commands, accounts, routes, usage logs, and tracing.
- [Host Soma for yourself](docs/single-user.md): Single-user setup with a token.
- [Sign in to Soma with Authentik](docs/oidc.md): Team setup with OIDC.
- [Deploy Soma](docs/deploy.md): Deployment guide for Railway.
- [Use Soma as a library](docs/library.md): Go packages and ChatGPT model settings.
- Design notes: [Soma](docs/designs/soma.md), [multi-user](docs/designs/multi-user.md), and [OIDC-only accounts](docs/designs/oidc-only.md).

## Run checks

Run formatting, `go vet`, builds, and unit tests for all Go modules and the web app:

```sh
./scripts/check.sh
```
