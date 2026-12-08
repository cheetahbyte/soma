# Sign in to Soma with Authentik

Soma supports OpenID Connect (OIDC) in multi-user mode. Authentik authenticates the person; Soma still issues its own client tokens.

Existing passwords and root tokens continue to work. Accounts are never created or linked automatically from usernames or email addresses.

## Configure Authentik

1. Create an OAuth2/OpenID provider and an application for Soma in Authentik.
2. Use a confidential client with the authorization code flow and an asymmetric signing key.
3. Register the exact redirect URL `https://SOMA_HOST/oauth/oidc/callback`, replacing `SOMA_HOST` with your Soma hostname.
4. Allow the `openid` scope. Keep a stable subject identifier; don't use a mutable username as the subject.
5. Copy the client ID, client secret, and issuer from the provider's OpenID configuration.

The browser must reach both services. Soma must reach Authentik's discovery, token, and signing-key endpoints.

## Configure Soma

Set these variables on the Soma service:

| Variable | Value |
| --- | --- |
| `SOMA_MULTI_USER` | `1`, unless `users.json` already exists |
| `SOMA_OIDC_ISSUER` | The exact issuer, typically `https://sso.orbiq.company/application/o/soma/` |
| `SOMA_OIDC_CLIENT_ID` | The Authentik client ID |
| `SOMA_OIDC_CLIENT_SECRET` | The Authentik client secret |
| `SOMA_OIDC_REDIRECT_URL` | `https://SOMA_HOST/oauth/oidc/callback` |

Unset `SOMA_TOKEN` in multi-user mode. Store the client secret in deployment secrets, not in Git.

Restart Soma after changing these variables. Partial configuration or failed discovery prevents startup. Without these variables, OIDC is disabled.

Use HTTPS. HTTP is accepted only for literal loopback hosts during local development. Behind a reverse proxy, preserve `Host` and set `X-Forwarded-Proto: https`; browser approvals require a matching `Origin`.

## Link existing accounts without moving data

Back up the complete persistent Soma volume before changing production account links.

Use the exact issuer and the actual `sub` claim Authentik issues to this Soma client for each person. A matching username is not sufficient. Authentik's default subject can be an opaque identifier, not the username or user UUID.

Replace `ISSUER`, `LAURA_SUB`, and `LEO_SUB` with those verified values. Run these commands with the production service's `SOMA_HOME`:

```sh
soma user link-oidc laura ISSUER LAURA_SUB
soma user link-oidc leo ISSUER LEO_SUB
```

Both Soma accounts must already exist. Linking changes only their OIDC metadata in `users.json`. Their existing credentials, tokens, usage, artifacts, and other data remain in `users/laura` and `users/leo`.

An identity cannot be linked to two accounts. To replace a link, remove it explicitly:

```sh
soma user unlink-oidc laura
```

Unlinking invalidates that link's browser sessions. It does not revoke previously issued Soma client tokens; revoke those separately when removing access.

## Sign in

1. Start the existing client login flow, such as `axon login https://SOMA_HOST`.
2. On the Soma approval page, select **Sign in with SSO**.
3. Sign in through Authentik.
4. Verify the local account shown by Soma, then approve the client or device.

Unlinked identities receive an access-denied message instead of a new account. Browser sessions last ten minutes and are invalidated when Soma restarts. Authentik logout does not immediately revoke Soma sessions or client tokens.

OIDC dependencies are confined to `cmd/soma`; the core Soma library remains standard-library-only.
