#!/usr/bin/env bash
# Runs the full test suite (with the race detector) against a compose Postgres.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

export COMPOSE_PROJECT_NAME="${COMPOSE_PROJECT_NAME:-seleto-ledger-test}"
trap 'docker compose down -v >/dev/null 2>&1 || true' EXIT

docker compose up -d --wait postgres
GO_NETWORK="${COMPOSE_PROJECT_NAME}_default" \
GO_ENV="TEST_DATABASE_URL=postgres://ledger:demo-only-not-a-secret@postgres:5432/ledger?sslmode=disable" \
  scripts/go.sh test -race -count=1 "${@:-./...}"
