# Soma web app

The usage dashboard at `/dashboard`. Its code is in `src/` at the repository root, next to the Go packages, with `package.json` and the Vite configuration. It's a single-page app built with Vite, React, TypeScript, TanStack Router and Query, Tailwind CSS 4, and shadcn/ui. The chart uses shadcn's `Chart`, which wraps Recharts. Changed numbers roll to their new values with `@scritto/react`.

Soma's Go server does the work: it checks the browser session, computes the numbers, and serves them as JSON at `/dashboard/api`. Its handler is in `server/dashboard.go`. The app only fetches and draws that JSON, and validates it with Zod in `src/lib/api.ts`. The view and period controls are shadcn `Tabs`.

## Build

The build goes to `server/webdist/app`, and Go embeds it in the `soma` binary. Build the app before you build Soma:

```sh
bun install
bun run build
```

A `soma` built without it answers `/dashboard` with a "not built" message. The `Dockerfile` builds the app first, so deploys always include it. The build output isn't committed.

## Develop

Run:

```sh
./scripts/dashboard-dev.sh
```

It starts a mock Soma server with 180 days of usage from five people on `127.0.0.1:7700`, and Vite on http://localhost:5173/dashboard/. Every request is signed in as `leo`. Edits reload in the browser.

In development, the page also shows the [Agentation](https://www.agentation.com/) toolbar. Annotations go to the `agentation-mcp` server on port 4747, which an agent such as axon starts. The production build leaves the toolbar out.

## Check

```sh
bun run check
```

This type-checks, lints with Oxlint, checks formatting with Oxfmt, and runs the Vitest tests. `scripts/check.sh` runs it too, when Bun is installed. Format with `bun run format`.

## Add components

```sh
bunx --bun shadcn@latest add COMPONENT
```

Replace `COMPONENT` with a component name. The components live in `src/components/ui` and are part of this code, so change them there. For example, `table.tsx` already has the dashboard's quieter table style.
