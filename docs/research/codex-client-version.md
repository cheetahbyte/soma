# Codex client version discovery

Release metadata verified December 11, 2026, at 20:02 UTC using live, unauthenticated primary sources. Follow-up catalog verification used the server-side login. No deployment changed.

## Findings

**Yes. Soma can retrieve the published stable Codex version without installing Codex.** Use this single metadata request and read `version`: [1]

```text
GET https://registry.npmjs.org/@openai/codex/latest
```

The observed response contains `"name":"@openai/codex"` and **`"version":"0.177.1"`**. This endpoint avoids downloading the complete package history or binaries. [1]

The independent official GitHub endpoint agrees: [2]

```text
GET https://api.github.com/repos/openai/codex/releases/latest
```

It returns `"tag_name":"rust-v0.177.1"`, `"prerelease":false`, and `"published_at":"2026-12-11T05:52:49Z"`. Strip `rust-v` to obtain `0.177.1`. Codex's own updater uses this endpoint. For npm installations, it additionally checks that npm's `latest` tag matches GitHub. This check explicitly accommodates publication disagreement. [2, 4]

## Stable versions and platform artifacts

- Use npm's `latest` channel, not the greatest version found by sorting package history. The observed `alpha` tag is `0.178.0-alpha.3`; `latest` is `0.177.1`. [3]
- Platform dependencies are npm aliases targeting versions such as `@openai/codex@0.177.1-darwin-arm64` and `@openai/codex@0.177.1-linux-x64`. These suffixes identify binary artifacts, not the discovery version. [1]
- Validate the selected version as plain numeric `MAJOR.MINOR.PATCH`; reject prerelease, build, and platform suffixes. This is a proposed stability guard, not an npm guarantee.
- Codex constructs `client_version` from its own compiled major, minor, and patch, even for prerelease builds. It doesn't send a platform suffix. [5]

## Simple lookup proposal

Keep the existing constant as an offline fallback, not the normal source of freshness.

1. On model discovery, fetch npm metadata with a short timeout, bounded response size, and a separate unauthenticated HTTP client.
2. Validate `name` and `version`. On failure, use the last successful value, or the compiled fallback if none exists.
3. Send the resolved value only in the model discovery `client_version` parameter. Never forward Codex credentials to npm.

The model catalog's 15-minute lifetime limits automatic lookups. A forced catalog refresh also checks npm, without a separate version-cache lifetime. No persistent version cache, package installation, extra dependency, or GitHub cross-check is necessary.

## Compatibility limits

Codex sends `client_version` on model catalog requests, but its source doesn't promise compatibility for third-party clients advertising a newer version. [5, 6] Updating this value doesn't upgrade Soma's response parser, tools, or protocol support. Treat newly exposed models as a compatibility risk, not guaranteed usable capabilities. Account access still requires separate authenticated verification.

The initial probe used `0.180.0`, higher than both observed stable sources. A follow-up authenticated catalog request using `0.177.1` returned `gpt-6.3-astra` with `visibility: "list"`. The implementation uses `0.177.1` as its compiled fallback, not the speculative probe value. It uses npm's selected version directly rather than imposing a maximum with the fallback.

No inference request was performed. The authenticated follow-up verifies model visibility, not inference compatibility.

## Sources

1. [npm: Codex latest metadata](https://registry.npmjs.org/@openai/codex/latest).
2. [OpenAI GitHub: latest Codex release](https://api.github.com/repos/openai/codex/releases/latest).
3. [npm: Codex distribution tags](https://registry.npmjs.org/-/package/@openai%2Fcodex/dist-tags).
4. [Codex updater](https://github.com/openai/codex/blob/68bee04c62461278e97c4b88a9b04770aaa8539b/codex-rs/tui/src/updates.rs) and [npm readiness check](https://github.com/openai/codex/blob/68bee04c62461278e97c4b88a9b04770aaa8539b/codex-rs/tui/src/npm_registry.rs).
5. [Codex whole-version construction](https://github.com/openai/codex/blob/68bee04c62461278e97c4b88a9b04770aaa8539b/codex-rs/models-manager/src/lib.rs#L25-L33) and [catalog version selection](https://github.com/openai/codex/blob/68bee04c62461278e97c4b88a9b04770aaa8539b/codex-rs/models-manager/src/manager.rs#L932-L940).
6. [Codex model endpoint implementation](https://github.com/openai/codex/blob/68bee04c62461278e97c4b88a9b04770aaa8539b/codex-rs/codex-api/src/endpoint/models.rs).
