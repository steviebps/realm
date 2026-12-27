#!/bin/bash
# SessionStart hook: make the repo ready to build, test, and lint in
# Claude Code on the web sessions. Runs synchronously so dependencies are in
# place before the agent starts. Idempotent and safe to re-run.
set -uo pipefail

# Only run in the remote (Claude Code on the web) environment.
if [ "${CLAUDE_CODE_REMOTE:-}" != "true" ]; then
  exit 0
fi

cd "${CLAUDE_PROJECT_DIR:-.}" || exit 0

echo "[session-start] downloading Go modules..."
go mod download || echo "[session-start] warning: 'go mod download' failed; continuing"

# Warm the build cache so the first 'go build'/'go test' is fast.
echo "[session-start] warming build cache..."
go build ./... >/dev/null 2>&1 || echo "[session-start] warning: 'go build ./...' failed; continuing"

# Build the golangci-lint that 'make lint' runs (the version in
# .golangci-lint-version), so the first lint of a session does not wait for
# it. Best-effort: 'make lint' builds it itself if this fails.
echo "[session-start] building golangci-lint..."
go run "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(cat .golangci-lint-version)" version >/dev/null 2>&1 \
  || echo "[session-start] warning: could not build golangci-lint; 'make lint' will try again"

# Best-effort UI build so binaries built with '-tags=ui' compile. The React
# build is slow and network-dependent, so failures never fail the session.
# 'npm ci' installs exactly what package-lock.json lists and never rewrites
# it; 'npm install' with an older npm drops lockfile fields and leaves the
# tree dirty at every session start.
if [ -d http/realm-ui ]; then
  echo "[session-start] building web UI (best-effort)..."
  ( cd http/realm-ui && npm ci && npm run build ) \
    || echo "[session-start] warning: UI build failed; backend-only work is unaffected"
fi

echo "[session-start] done"
exit 0
