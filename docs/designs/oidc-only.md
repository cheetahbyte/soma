# OIDC-only accounts

**Status:** implemented, 2026-12-08. Supersedes the authentication and CLI parts of [multi-user.md](multi-user.md).

**Amended 2026-12-08:** single-user mode returns for self-hosters, as a second sign-in method rather than a separate server. With only `SOMA_TOKEN` set, one account, `owner`, exists; the token signs browsers in at `/oauth/login` with the same session cookie as SSO, and programs still get client tokens. A team install, with OIDC, is unchanged: Soma refuses to start with both, and refuses single-user mode while `users.json` holds other accounts, so no team member's tokens outlive Authentik.

Terms extend [multi-user.md](multi-user.md). An **identity** is an exact OIDC issuer and subject (`sub`). An **account** is an entry in `users.json` with its user root under `<SOMA_HOME>/users/<name>`. A **client token** is a revocable token in a user's `tokens.json`, issued through the OAuth or device flow or `POST /v1/tokens`.

## Problem

- Soma has two account systems. An operator creates accounts with `soma user add`, hands out root tokens and passwords, and then links each account to Authentik by hand with `soma user link-oidc`.
- Root tokens and passwords bypass Authentik. Disabling someone in Authentik does not stop them from approving a new client with their password, or from calling the API with their root token.
- Single-user mode (`SOMA_TOKEN`) is a third path with its own authentication code.

## Solution

Authentik becomes the only way to sign in. An identity that signs in for the first time gets an account automatically. The API accepts only client tokens. Root tokens, passwords, manual linking, and single-user mode are removed.

The change ships in one release. Existing accounts carry over because they are already linked; the server refuses to start otherwise.

## Behavior

1. **Always multi-user, OIDC required.** `soma serve` refuses to start without the `SOMA_OIDC_*` settings. `SOMA_TOKEN`, `SOMA_MULTI_USER`, and `--multi-user` are removed.
2. **Accounts on first sign-in.** When an identity with no account completes SSO sign-in, Soma creates an account linked to it. Who may sign in is decided in Authentik, with the application's policy bindings.
3. **Account names.** The name comes from the `preferred_username` claim, lowercased and reduced to the username rules (`^[a-z0-9][a-z0-9_-]{0,63}$`). If that name is taken, Soma appends `-2`, `-3`, and so on. The name is fixed at creation; a later change in Authentik does not rename the account or move its folder. Without a usable claim, the name is `user-` plus the first 8 hex characters of a hash of the identity. Soma requests the `profile` scope in addition to `openid`.
4. **SSO-only approvals.** The authorize and device pages lose the username and password form; their only action is **Sign in with SSO**, then approve.
5. **Client tokens only.** Every API request authenticates with a client token. Tokens issued before the migration keep working until they expire or are revoked.
6. **Removed commands:** `soma user add`, `passwd`, `rotate-token`, `link-oidc`, and `unlink-oidc`.
7. **Kept commands, for offboarding and support:** `soma user list`, `soma user tokens <name>`, `soma user revoke <name> <id>`, and `soma user remove <name> [--purge]`. Disabling someone in Authentik stops new sign-ins, but not their existing client tokens; offboarding means disabling them in Authentik *and* revoking their tokens or removing their account.
8. **Provider logins stay:** `soma login --user <name> codex | melious --stdin | claude` stores provider credentials for an existing account. An account exists once its owner has signed in once.
9. **Browser sessions are unchanged:** 10 minutes, invalidated on restart.

## Migration

Accounts linked with `soma user link-oidc` in an earlier version carry over unchanged: same name, folder, client tokens, provider logins, and usage.

- `soma serve` refuses to start while any account has no OIDC link, and names those accounts. Without this check, that person's next sign-in would create a second, empty account and orphan their data. The operator links them with the earlier version first, or removes them.
- Once every account is linked, `soma serve` rewrites `users.json` without `tokenHash` and `passwordHash` (atomic rename under `users.lock`).
- Clients configured with a root token stop working; their owners run `axon login` again.
- Single-user installs have no migration path.

The operator steps are in [Upgrade from linked accounts](../oidc.md#upgrade-from-linked-accounts).

## Decisions

- **Keep Soma's own client tokens instead of accepting Authentik access tokens on the API.** Clients and the wire protocol stay unchanged, revocation stays in Soma, and the core library stays dependency-free.
- **No access check beyond Authentik.** One place decides who may use Soma. A group-claim check could be added later without changing `users.json`.
- **Never link existing accounts automatically by name or email.** A matching name is not proof of identity. Existing accounts were linked explicitly, with `soma user link-oidc` in earlier versions.
- **Refuse to start rather than skip unlinked accounts.** Silently skipping them would let a later first sign-in create a second, empty account for the same person.
- **One release, no deprecation period.** The production accounts are already linked and no client depends on root tokens, so a warning-only release would add nothing.
- **Account names fixed at creation.** Renaming folders when a claim changes risks data loss and breaks `soma login --user` habits.
- **No way in when Authentik is down.** Existing client tokens keep working, but nobody can approve a new client. There is deliberately no break-glass path, such as an operator minting tokens from a shell.

## Interfaces and data

### `users.json`

```json
{
  "users": {
    "laura": {
      "created": "2026-12-07T10:00:00Z",
      "oidc": { "issuer": "https://sso.orbiq.company/application/o/soma/", "subject": "…", "id": "…" }
    }
  }
}
```

### Settings

| Setting | Change |
| --- | --- |
| `SOMA_OIDC_ISSUER`, `SOMA_OIDC_CLIENT_ID`, `SOMA_OIDC_CLIENT_SECRET`, `SOMA_OIDC_REDIRECT_URL` | Required |
| `SOMA_TOKEN`, `SOMA_MULTI_USER`, `--multi-user` | Removed; startup fails with an explanation when `SOMA_TOKEN` is set |

## Tests

- First sign-in creates an account; a second sign-in reuses it; name collisions get suffixes; unusable claims fall back to the hashed name.
- An existing linked account keeps its folder and data, and its identity reaches it after migration.
- Root tokens left in `users.json` and passwords in approval forms grant nothing.
- `soma serve` refuses to start with an unlinked account and leaves `users.json` untouched; otherwise it rewrites `users.json` without secrets.
- The approval pages offer only SSO.
