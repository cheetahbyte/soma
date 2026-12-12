# Use Soma as a library

`github.com/cheetahbyte/soma` is a Go library with no dependencies outside the standard library.

## Update imports

The module path stays `github.com/cheetahbyte/soma`. Import the core package as `github.com/cheetahbyte/soma/pkg/soma`. For the other public packages, insert `/pkg` after the module path. For example, change `github.com/cheetahbyte/soma/client` to `github.com/cheetahbyte/soma/pkg/client`.

The `trace` package is now internal. External programs can't import it. To run the server, use [the Soma CLI](server.md).

## Public packages

- `pkg/soma` defines requests, messages, streaming deltas, provider interfaces, and errors.
- `pkg/config` reads `models.json` under a caller-supplied root and handles model information and caches.
- `pkg/provider` holds the registry. Import `pkg/provider/openai`, `pkg/provider/chat`, or `pkg/provider/claudecode` to register their providers.
- `pkg/auth` handles provider logins and credentials.
- `pkg/server` provides the HTTP gateway.
- `pkg/toolserver` serves tools over loopback HTTP.
- `pkg/provider/wire` contains shared HTTP and protocol helpers.
- `pkg/client` registers the remote `soma` provider and its model lister.
- `pkg/wire` defines the versioned JSON protocol.
- `pkg/somatest` contains scripted model, chat, Claude, and login fakes for local tests.

Load configuration with `config.Load(root)`, then build a provider with `provider.New(cfg, cfg.Providers[name])`. `Config.SuggestedDefault()` reports the default model suggested by subscription providers without reading or writing application settings.

Before using the library, set `soma.Program` and `soma.Version` to identify the embedding program in messages, login pages, and HTTP user agents. They default to `soma` and `dev`. Set them once, before concurrent use.

Soma preserves axon's existing file formats. It doesn't migrate credentials or manage Claude Code's credentials.

## ChatGPT models

A provider with `"api": "codex"` and no `models` takes its models from ChatGPT's model list. `provider.FetchModels` reads it with the stored login, refreshing the token once if ChatGPT rejects it. The caller caches the result with `config.SaveCatalog`, as for other live model lists. The list is cached for 15 minutes, and a failed fetch for 10 minutes.

Each catalog fetch checks npm's latest stable `@openai/codex` version for the discovery request's `client_version`. If that lookup fails, Soma uses the last successful version or its compiled fallback. The lookup never sends provider credentials to npm.

- Models that ChatGPT hides from its model picker are left out.
- The models keep ChatGPT's priority order. `SuggestedDefault` names the first model of the cached list; without a usable cached list, that provider suggests none.
- `contextWindow` uses ChatGPT's larger `max_context_window` when available for models in `maxContext`. The default list includes `gpt-6-sol`, `gpt-6.1-sol`, `gpt-6.2-sol`, `gpt-6-astra`, `gpt-6.2-astra`, and `gpt-6.3-astra`. Longer inputs can consume more subscription allowance. Set `maxContext` to `[]` to keep every standard window, or replace the list with specific models:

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
