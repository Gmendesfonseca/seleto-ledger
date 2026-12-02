#!/usr/bin/env bash
# Runs the go tool inside the official Go image so no host toolchain is needed.
# Env: GO_IMAGE (default below), GO_NETWORK (docker network to join),
# GO_ENV (space-separated KEY=VALUE pairs forwarded to the container).
set -euo pipefail

GO_IMAGE="${GO_IMAGE:-golang:1.27.4}"
CACHE_VOLUME="${GO_CACHE_VOLUME:-seleto-ledger-gocache}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

args=(run --rm -v "${root}:/src" -w /src -v "${CACHE_VOLUME}:/go" -e GOFLAGS=-buildvcs=false)
if [[ -n "${GO_NETWORK:-}" ]]; then
  args+=(--network "${GO_NETWORK}")
fi
for kv in ${GO_ENV:-}; do
  args+=(-e "${kv}")
done

exec docker "${args[@]}" "${GO_IMAGE}" go "$@"
