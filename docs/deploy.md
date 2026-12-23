# Deploying soma

This guide sets up a shared soma server on Railway. People sign in through Authentik; each person gets an isolated account with their own provider logins, usage log, and Claude state. The service answers model requests from axon on a laptop (over Tailscale) and from sandboxes (over Railway's private network).

Steps marked **Confirm** describe Railway or Tailscale behavior that this repository does not verify. Check each one against the current Railway and Tailscale documentation or the dashboard before relying on it.

## What the image holds

The `Dockerfile` builds the dashboard's web app with Bun, then `cmd/soma` from source with the app embedded, and installs Node.js and Claude Code (`@anthropic-ai/claude-code`), so `claude` is on `PATH`. The default command is `soma serve --listen [::]:7662`. The image sets:

| Variable | Value | Meaning |
| --- | --- | --- |
| `SOMA_HOME` | `/data/soma` | The root: `users.json`, the shared `models.json`, caches, the Tailscale state in `tailscale/`, and one folder per account under `users/`. |
| `HOME` | `/data/home` | Claude's home directory, so its login and conversation files persist. |

Both paths sit under `/data`, so one volume keeps everything. Losing the volume loses the ChatGPT logins, because each stored refresh token was the only valid one. Nothing copies a login between machines.

`/data/soma/users/NAME/usage.jsonl` records the token usage of every request that account makes: upstream, model, session id, token counts, cost, and stop reason, never message content. It stays under 16 MiB by dropping its oldest lines. A script holding one of that person's client tokens pulls it with `GET /v1/usage?after=SEQ`, for example to feed toktrack on a Mac. Signed-in people can see every account's usage at `/dashboard`.

Build and check the image locally, if Docker is available:

```sh
docker build -t soma .
docker run --rm soma claude --version
docker run --rm soma soma version
```

The build copies the whole repository, including `go.work` and `go.work.sum`, because `cmd/soma` builds only in workspace mode. It needs Go 1.27.4 or later.

## Prerequisites

- A Railway account and the Railway CLI.
- A Tailscale tailnet and an auth key for it. Create the key in the Tailscale admin console. Decide whether the key is reusable or tagged. **Confirm** that the key type you choose lets a container node rejoin after a restart.
- An OAuth2/OpenID provider and application for Soma in Authentik, as described in [Configure Authentik](oidc.md#configure-authentik). Use `https://SOMA_HOST/oauth/oidc/callback` as the redirect URL, where `SOMA_HOST` is the host name browsers use to reach the service.

## Create the service

1. Create a Railway project.
2. Add one service from this repository. Railway builds the `Dockerfile` at the repository root. **Confirm** that Railway picks up the `Dockerfile` without extra configuration.
3. Add a volume to the service and mount it at `/data`.
4. Set the service variables:

   | Variable | Value |
   | --- | --- |
   | `SOMA_OIDC_ISSUER`, `SOMA_OIDC_CLIENT_ID`, `SOMA_OIDC_CLIENT_SECRET`, `SOMA_OIDC_REDIRECT_URL` | The Authentik settings from [Configure Soma](oidc.md#configure-soma). The server refuses to start without them. |
   | `SOMA_PUBLIC_ORIGIN` | Optional. The `https://` origin clients use through Railway's TLS proxy. Setting it enables [request proof](request-proof.md) for registered keys; leave it unset to keep request proof off. |
   | `TS_AUTHKEY` | The Tailscale auth key. Without it the server listens only on `--listen`, and laptops cannot reach it. |

   Never commit the client secret or the auth key. Use placeholders in notes and scripts. Don't set `SOMA_TOKEN`: it's for [single-user mode](single-user.md), and the server refuses to start with both.
5. Do not generate a public domain for the service. Sign-in is a second check; the first is that the server is reachable only from the tailnet and the project's private network.
6. Deploy. The log shows `soma: listening on [::]:7662`, and with `TS_AUTHKEY` set, `soma: listening on the tailnet as soma, port 80`. The tailnet host name is `soma` unless you change the command. To use another name, set a start command of `soma serve --listen [::]:7662 --hostname NAME`. **Confirm** that the new machine appears in the Tailscale admin console.

## Allow time for restarts

Set `RAILWAY_DEPLOYMENT_DRAINING_SECONDS=270` for up to four minutes of draining. Soma reserves 30 seconds for cleanup and platform overhead. A value of `150` allows two minutes of draining. [Railway's default](https://docs.railway.com/reference/variables) gives the process zero seconds between `SIGTERM` and `SIGKILL`. The setting protects the deployment that receives it, not the instance it replaces.

[Railway services with volumes](https://docs.railway.com/volumes/reference) can still have downtime. Update clients before restarting the server. An interrupted stream can't be replayed safely if the provider already accepted the request.

## Create accounts

A person's account is created the first time they sign in through SSO, for example while connecting axon as described in [Point axon at the server](#point-axon-at-the-server). Its name comes from their Authentik `preferred_username`; Soma shows it on the approval page. Who can sign in is decided by the Soma application's policy bindings in Authentik.

To remove someone, disable them in Authentik, then remove their account so their client tokens stop working:

```sh
soma user remove NAME
```

Replace `NAME` with the account name from `soma user list`. The account's data stays in `/data/soma/users/NAME` unless you add `--purge`.

## Log in to providers

Provider logins belong to an account, so the person must have signed in once. Open a shell on the service with Railway's own tools. **Confirm** the current command (for example `railway ssh`, or the dashboard's shell) and that it runs inside the deployed container.

### ChatGPT

Run in the service shell:

```sh
soma login --user NAME codex
```

Replace `NAME` with the account name. The command prints a sign-in address. Open it in any browser, sign in, then paste back the address the browser was sent to after signing in. The login is stored in `/data/soma/users/NAME/auth.json`. **Confirm** that the paste-back flow works against the real sign-in service from a datacenter address.

### Claude

Soma never performs or stores a Claude login. Run `claude auth login` for the account, in the same shell:

```sh
soma login --user NAME claude
```

Follow the login prompts that `claude` shows. The login is kept in `/data/soma/users/NAME/claude-config`. **Confirm** which login method `claude` offers on a machine without a browser.

### Melious (optional)

```sh
soma login --user NAME melious --stdin
```

Paste the API key on one line, then press Enter and Ctrl-D. The key is checked against Melious and stored.

A login performed after the server started is used by the next request. No restart is needed.

### Models

A server without a `models.json` offers each account `chatgpt` once its ChatGPT login exists, `claude` when `claude` is on `PATH`, and `melious` once its key is stored. To define more providers for everyone, write `/data/soma/models.json` in the service shell. An account's own `/data/soma/users/NAME/models.json` adds or replaces providers for that account. The format matches axon's.

## Point axon at the server

With an Axon version that supports `axon login`, connect each client once. You don't need a client `models.json`.

### Connect a laptop

On the server's tailnet, run:

```sh
axon login http://soma
```

Approve the client in the browser: select **Sign in**, sign in through Authentik, and approve as your account. Then choose an upstream/model from the server. Use the actual tailnet hostname if it differs from `soma`. For connections outside a trusted private network, use HTTPS.

### Connect a sandbox

Enable private networking in the same Railway project. A sandbox can't sign in through a browser, so create a client token for it with `POST /v1/tokens`, authenticated with one of your own client tokens, and set it as `SOMA_TOKEN` through the sandbox's secret configuration. Revoke it with `DELETE /v1/tokens/ID` when the sandbox is gone. Replace `UPSTREAM/MODEL` with an available model and `SERVICE` with the service's private DNS label:

```sh
axon login --model UPSTREAM/MODEL http://SERVICE.railway.internal:7662
```

The sandbox stores its Soma connection, not the upstream provider's credentials. In an interactive session, run `/model refresh` after changing the catalog on Soma.

## Hand check

Run this once with real logins and record each result. Record the date, the commit, and what you saw. Do not paste tokens or keys into the record.

- [ ] Image builds on Railway and the service starts.
  Result:
- [ ] The log shows the listener on `[::]:7662` and, with `TS_AUTHKEY`, the tailnet listener.
  Result:
- [ ] The first SSO sign-in creates an account named after the Authentik username, and a second sign-in reaches the same account.
  Result:
- [ ] `soma login --user NAME codex` completes through the paste-back flow, and `/data/soma/users/NAME/auth.json` exists.
  Result:
- [ ] Claude is logged in through the service shell, and `claude --version` and a short request work there.
  Result:
- [ ] A request from a laptop over Tailscale to a ChatGPT model streams a reply.
  Result:
- [ ] A request from a laptop over Tailscale to a Claude model streams a reply, and a second run in the same session resumes the same Claude conversation.
  Result:
- [ ] A request from a sandbox over the private network streams a reply.
  Result:
- [ ] A request with a wrong token is rejected.
  Result:
- [ ] The service has no public domain, and a client token alone does not reach it from the internet.
  Result:
- [ ] A login performed while the server is running is used by the next request without a restart.
  Result:
- [ ] A redeploy during a reply: the stream breaks, axon reports a network error that names soma, and resuming the session works.
  Result:
- [ ] After a redeploy, the accounts, the ChatGPT login, the Claude login and the Tailscale node persist (the volume kept them).
  Result:
- [ ] How long Railway waits between the termination signal and the kill, noted for token refresh.
  Result:
- [ ] ChatGPT and Claude logins keep working from a datacenter address across a day.
  Result:
