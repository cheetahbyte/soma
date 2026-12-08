# Soma

Soma gives axon and other programs shared access to models from ChatGPT, Claude, and other providers. It runs as a server that holds the provider logins, so each program only needs a Soma client token. It also works as a Go library with no dependencies outside the standard library.

Soma is in active development.

## Run a server

Build the `soma` command from the repository root:

```sh
bun install && bun run build
go build ./cmd/soma
```

The first line builds the dashboard's [web app](docs/web.md), which the binary embeds.

Choose how people sign in:

- **For a team:** people sign in through [Authentik with OpenID Connect](docs/oidc.md), and each person gets their own account. To deploy on Railway, see [Deploy Soma](docs/deploy.md).
- **For yourself:** set only `SOMA_TOKEN` and sign in with that token. See [Host Soma for yourself](docs/single-user.md).

Then log in to a provider for an account, and connect axon:

```sh
soma login --user NAME codex
axon login http://SOMA_HOST
```

Replace `NAME` with the account name, and `SOMA_HOST` with the server's address. Approve axon in the browser that opens.

The usage dashboard is at `/dashboard`.

## Environment

- `SOMA_HOME`: the root that holds `users.json`, the shared `models.json`, the caches, and the accounts under `users/`. Defaults to `~/.soma`.
- `SOMA_OIDC_ISSUER`, `SOMA_OIDC_CLIENT_ID`, `SOMA_OIDC_CLIENT_SECRET`, `SOMA_OIDC_REDIRECT_URL`: the Authentik settings for a team.
- `SOMA_TOKEN`: the sign-in token for single-user mode, instead of OIDC.
- `TS_AUTHKEY`: an optional Tailscale auth key, to also serve on your tailnet.

## Documentation

- [Run the Soma server](docs/server.md): commands, accounts, prices, the usage log, the dashboard, routes, and tracing.
- [Use Soma as a library](docs/library.md): packages and ChatGPT model settings.
- [Sign in to Soma with Authentik](docs/oidc.md) and [Host Soma for yourself](docs/single-user.md).
- [Deploy Soma](docs/deploy.md) on Railway.
- Design notes: [Soma](docs/designs/soma.md), [multi-user](docs/designs/multi-user.md), and [OIDC-only accounts](docs/designs/oidc-only.md).

## Checks

Soma requires Go 1.27 or later; `cmd/soma` requires Go 1.27.4 or later, the version `tailscale.com` requires. The web app requires [Bun](https://bun.sh). To check formatting, vet, build, and run the unit tests for both modules and the web app, run:

```sh
./scripts/check.sh
```
