# Use Soma as a library

`github.com/cheetahbyte/soma` is a Go library with no dependencies outside the standard library.

## Packages

- The root package defines requests, messages, streaming deltas, provider interfaces, and errors.
- `config` reads provider configuration from `models.json` under a caller-supplied root. It also handles model information and caches.
- `auth` handles ChatGPT logins, token refresh, and API-key storage in that root's `auth.json`.
- `provider` holds the registry. Import `provider/openai`, `provider/chat`, or `provider/claudecode` to register their providers.
- `toolserver` serves tools to the installed `claude` program over loopback HTTP.
- `wire` defines the versioned JSON protocol.
- `server` provides an authenticated HTTP handler for streaming replies, provider information, and end-of-run signals. See [Run the Soma server](server.md).
- Importing `client` registers the remote `soma` provider and its model lister.
- `trace` provides W3C Trace Context propagation and OTLP export.
- `somatest` contains scripted model, chat, Claude, and login fakes for local tests.

Load configuration with `config.Load(root)`, then build a provider with `provider.New(cfg, cfg.Providers[name])`. `Config.SuggestedDefault()` reports the default model suggested by subscription providers without reading or writing application settings.

Before using the library, set `soma.Program` and `soma.Version` to identify the embedding program in messages, login pages, and HTTP user agents. They default to `soma` and `dev`. Set them once, before concurrent use.

Soma preserves axon's existing file formats. It doesn't migrate credentials or manage Claude Code's credentials.

## ChatGPT models

A provider with `"api": "codex"` and no `models` takes its models from ChatGPT's model list. `provider.FetchModels` reads it with the stored login, refreshing the token once if ChatGPT rejects it. The caller caches the result with `config.SaveCatalog`, as for other live model lists. The list is cached for 15 minutes, and a failed fetch for 10 minutes.

Each catalog fetch checks npm's latest stable `@openai/codex` version for the discovery request's `client_version`. If that lookup fails, Soma uses the last successful version or its compiled fallback. The lookup never sends provider credentials to npm.

- Models that ChatGPT hides from its model picker are left out.
- The models keep ChatGPT's priority order. `SuggestedDefault` names the first model of the cached list; without a usable cached list, that provider suggests none.
- `contextWindow` is the model's default context window. The models named in the provider's `maxContext` get the list's larger `max_context_window` instead. `maxContext` defaults to `["gpt-6.1-sol"]`, the only model that OpenAI documents as having no long-context surcharge on a subscription. The list itself says nothing about cost. Add a model when OpenAI documents the same for it, or set `[]` to keep every default window:

  ```json
  "chatgpt": { "api": "codex", "maxContext": ["gpt-6.1-sol", "gpt-6.2-sol"] }
  ```

  A `contextWindow` in `modelOverrides` still wins.
- `thinking` is those of `low`, `medium`, `high`, and `xhigh` the model supports. A model that supports `low` also gets `minimal`, sent as `low`. ChatGPT's `max` and `ultra` are left out. A model without reasoning levels gets `reasoning: false`.
- `off` isn't offered, because the list doesn't say whether a model accepts the effort `none`. Add it per model with `modelOverrides`:

  ```json
  "modelOverrides": {
    "gpt-6.1-terra": {
      "thinking": ["off", "minimal", "low", "medium", "high", "xhigh"],
      "effort": { "off": "none", "minimal": "low" }
    }
  }
  ```

Until a fetch succeeds, any model id is accepted with the default values: a 128,000-token context window and every thinking level. A `codex` provider with explicit `models` reads no list.
