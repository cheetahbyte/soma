#!/bin/sh
# Serves the dashboard with mock data for working on the web app: the mock
# Soma server on 127.0.0.1:7700 and Vite, with live reload, on
# http://localhost:5173/dashboard/. Arguments go to dashboard-dev, for
# example: ./web/dev.sh -picture https://example.com/me.png
set -eu
cd "$(dirname "$0")"
GOFLAGS=-mod=readonly go run ../cmd/dashboard-dev "$@" &
api=$!
trap 'kill $api 2>/dev/null' EXIT INT TERM
bun install --frozen-lockfile >/dev/null
bun run dev
