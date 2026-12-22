# Soma web app

The usage dashboard at `/dashboard` lives in `web/`, with its source in `web/src/`. It's a single-page app built with Vite, React, TypeScript, TanStack Router and Query, Tailwind CSS 4, and shadcn/ui. The chart uses shadcn's `Chart`, which wraps Recharts. Changed numbers roll to their new values with `@scritto/react`.

Soma's Go server does the work: it checks the browser session, computes the numbers, and serves them as JSON at `/dashboard/api`. The handler is in `pkg/server/dashboard.go`, and `internal/dashboard/` computes the usage summaries. The app only fetches and draws that JSON, and validates it with Zod in `web/src/lib/api.ts`. Select a person to highlight their usage in the chart. Switch between the Models and People tabs to compare details.

The page at `/dashboard/settings`, in `web/src/settings/`, holds the [account settings](server.md#account-settings). It uses the routes in `pkg/server/account.go`.

## Publish the top three models

Set `SOMA_PUBLIC_TOP_MODELS=1` and restart Soma to let any website fetch `GET /dashboard/top-models` without credentials. By default, this endpoint returns `404`.

Soma ranks model names by logged request count across all accounts over the previous 72 hours. Ties sort alphabetically. Soma caches the result for one minute and returns up to three names, or an empty array if no requests qualify:

```json
{"models":["model-b","model-a","model-c"]}
```

## Build

The build goes to `web/dist/app`, and Go embeds it in the `soma` binary. From the repository root, build the app before you build Soma:

```sh
(cd web && bun install && bun run build)
```

A `soma` built without it answers `/dashboard` with a "not built" message. The `Dockerfile` builds the app first, so deploys always include it. The build output isn't committed.

## Develop

Run:

```sh
./web/dev.sh
```

It starts a mock Soma server with 180 days of usage from five people on `127.0.0.1:7700`, and Vite on http://localhost:5173/dashboard/. Every request is signed in as `leo`. Edits reload in the browser.

In development, the page also shows the [Agentation](https://www.agentation.com/) toolbar. Annotations go to the `agentation-mcp` server on port 4747, which an agent such as axon starts. The production build leaves the toolbar out.

## Check

Run the following commands from `web/`:

```sh
bun run check
```

This type-checks, lints with Oxlint, checks formatting with Oxfmt, and runs the Vitest tests. `scripts/check.sh` runs it too, when Bun is installed. Format with `bun run format`.

## Add components

From `web/`, run:

```sh
bunx --bun shadcn@latest add COMPONENT
```

Replace `COMPONENT` with a component name. The components live in `web/src/components/ui` and are part of this code, so change them there. For example, `table.tsx` already has the dashboard's quieter table style.
