# Host Soma for yourself

Single-user mode runs Soma for one person without an identity provider. A secret token signs your browser in, and Soma serves one account, `owner`. For a team, use [Sign in to Soma with Authentik](oidc.md) instead.

## Start the server

1. Create a random token of at least 16 characters:

   ```sh
   openssl rand -hex 24
   ```

2. Start Soma with the token, and without any `SOMA_OIDC_*` variables:

   ```sh
   SOMA_TOKEN=TOKEN soma serve
   ```

   Replace `TOKEN` with the token. On its first start, Soma creates the `owner` account in `SOMA_HOME`, which defaults to `~/.soma`.

Keep the token in your deployment secrets, not in Git. It's the only password to the server.

## Log in to providers

Provider logins belong to the `owner` account:

```sh
soma login --user owner codex
soma login --user owner claude
soma login --user owner melious --stdin
```

A login after the server started is used by the next request. You don't need to restart.

## Connect axon

1. Run `axon login http://SOMA_HOST`, replacing `SOMA_HOST` with the server's address.
2. On the approval page, select **Sign in**.
3. Enter the token, then approve the client.

axon gets its own client token, which you can see and revoke at [`/dashboard/settings`](server.md#account-settings). On the command line, list tokens with `soma user tokens owner` and revoke one with `soma user revoke owner TOKEN_ID`. The server token itself isn't an API key. A program that can't open a browser can get a client token from `POST /v1/tokens`, authenticated with one of your client tokens.

## Open the dashboard

Open `http://SOMA_HOST/dashboard` and enter the token. Browser sessions last 10 minutes and end when Soma restarts.

## Limits

- Soma refuses to start when both `SOMA_TOKEN` and the `SOMA_OIDC_*` variables are set.
- Soma refuses to start in single-user mode while `users.json` holds any account other than `owner`. Otherwise the client tokens of those accounts would keep working without their identity provider.
- To move to OIDC later, remove the `owner` account first with `soma user remove owner`. Its data stays on disk unless you add `--purge`.
- Single-user installs from before the OIDC-only release kept their data directly in `SOMA_HOME`. Soma doesn't move that data into `users/owner`, so log in to your providers again.
