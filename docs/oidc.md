# Sign in to Soma with Authentik

A team signs in to Soma through OpenID Connect (OIDC). Authentik authenticates the person; Soma issues its own client tokens. To run Soma for only yourself without an identity provider, see [Host Soma for yourself](single-user.md).

An identity is the exact issuer and subject (`sub`) Authentik issues. The first time an identity signs in, Soma creates an account for it. Every later sign-in with that identity reaches the same account. A matching username or email address never reaches an existing account.

## Configure Authentik

1. Create an OAuth2/OpenID provider and an application for Soma in Authentik.
2. Use a confidential client with the authorization code flow and an asymmetric signing key.
3. Register the exact redirect URL `https://SOMA_HOST/oauth/oidc/callback`, replacing `SOMA_HOST` with your Soma hostname.
4. Allow the `openid` and `profile` scopes. Keep a stable subject identifier; don't use a mutable username as the subject.
5. Bind policies to the application so that only the people who can use Soma can sign in. Soma doesn't check anything beyond a successful sign-in.
6. Copy the client ID, client secret, and issuer from the provider's OpenID configuration.

The browser must reach both services. Soma must reach Authentik's discovery, token, and signing-key endpoints.

## Configure Soma

Set these variables on the Soma service:

| Variable | Value |
| --- | --- |
| `SOMA_OIDC_ISSUER` | The exact issuer, typically `https://sso.orbiq.company/application/o/soma/` |
| `SOMA_OIDC_CLIENT_ID` | The Authentik client ID |
| `SOMA_OIDC_CLIENT_SECRET` | The Authentik client secret |
| `SOMA_OIDC_REDIRECT_URL` | `https://SOMA_HOST/oauth/oidc/callback` |

Unset `SOMA_TOKEN`; Soma refuses to start when both OIDC and `SOMA_TOKEN` are set. Store the client secret in deployment secrets, not in Git.

Restart Soma after changing these variables. Missing or partial configuration, or failed discovery, prevents startup.

## Account names

A new account's name comes from the `preferred_username` claim: the part before any `@`, in lowercase, with other characters replaced by `-`. If that name is taken, or a removed account's folder still uses it, Soma appends `-2`, `-3`, and so on. Without a usable claim, the name is `user-` followed by eight hexadecimal digits.

The name is fixed when the account is created. Renaming someone in Authentik doesn't rename their account or move its data.

Use HTTPS. HTTP is accepted only for literal loopback hosts during local development. Behind a reverse proxy, preserve `Host` and set `X-Forwarded-Proto: https`; browser approvals require a matching `Origin`.

## Upgrade from linked accounts

Earlier versions created accounts with `soma user add`, signed people in with passwords and root tokens, and linked accounts to Authentik with `soma user link-oidc`. This version removes all three. Single-user mode was removed too, and later returned as [a token sign-in](single-user.md).

1. Back up the complete persistent Soma volume.
2. With the earlier version, run `soma user list` and link every account that someone still uses with `soma user link-oidc`. Remove the others with `soma user remove NAME`; their data stays on disk.
3. Ask everyone whose axon or scripts use a root token to run `axon login` again, which issues a client token through SSO.
4. Deploy this version without `SOMA_TOKEN` or `SOMA_MULTI_USER`.

On start, Soma refuses to run while any account has no OIDC link, and names those accounts. Otherwise that person's next sign-in would create a second, empty account. Once every account is linked, Soma removes the root token and password hashes from `users.json`. Linked accounts keep their names, client tokens, provider logins, usage, and other data.

Single-user installs have no migration path.

## Remove access

Disabling someone in Authentik stops new sign-ins, but not the client tokens they already have. Remove their account as well:

```sh
soma user remove NAME
```

To revoke one of your own clients, open [`/dashboard/settings`](server.md#account-settings). As the administrator, find it with `soma user tokens NAME` and run `soma user revoke NAME TOKEN_ID`.

## Sign in

1. Start the existing client login flow, such as `axon login https://SOMA_HOST`.
2. On the Soma approval page, select **Sign in**.
3. Sign in through Authentik.
4. Verify the account shown by Soma. For a device, also check the code and label. Then approve.

Browser sessions last ten minutes and are invalidated when Soma restarts. Authentik logout does not immediately revoke Soma sessions or client tokens.

OIDC dependencies are confined to `cmd/soma`; the core Soma library remains standard-library-only.
