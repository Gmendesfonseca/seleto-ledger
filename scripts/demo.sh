#!/usr/bin/env bash
# End-to-end demo against a fresh compose stack:
#   1. fund (published twice) and release one gig, assert exactly-once effect;
#   2. publish 20 events, SIGKILL the ledger mid-batch, restart it and assert
#      every event ends up posted exactly once.
# Exits non-zero on the first failed assertion.
#
# Env: DEMO_EXPECTED_PAYABLE overrides the phase 1 expected payable (the
# canary uses it to prove the assertions can fail), DEMO_KEEP=1 keeps the
# stack up afterwards, LEDGER_PORT is the host port of the HTTP API.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

export COMPOSE_PROJECT_NAME="${COMPOSE_PROJECT_NAME:-seleto-ledger-demo}"
export LEDGER_PORT="${LEDGER_PORT:-18080}"
export PROCESS_DELAY="${PROCESS_DELAY:-1s}"
BASE="http://127.0.0.1:${LEDGER_PORT}"
EXPECTED_PAYABLE="${DEMO_EXPECTED_PAYABLE:-25000}"
BATCH=10 # gigs; each gig is one funded plus one released event

cleanup() {
  if [[ "${DEMO_KEEP:-0}" != "1" ]]; then
    docker compose --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

fail() { echo "DEMO FAILED: $*" >&2; exit 1; }
step() { echo "== $*"; }

api() { curl -fsS "${BASE}$1"; }
entry_count() { api /invariants | jq -r .entryCount; }

wait_for() { # <description> <timeout seconds> <command...>
  local what="$1" timeout="$2"; shift 2
  local deadline=$((SECONDS + timeout))
  until "$@" >/dev/null 2>&1; do
    ((SECONDS < deadline)) || fail "timed out waiting for ${what}"
    sleep 1
  done
}

assert_eq() { # <description> <got> <want>
  [[ "$2" == "$3" ]] || fail "$1: got '$2', want '$3'"
  echo "ok: $1 = $3"
}

balance() { api "/balances/$(jq -rn --arg a "$1" '$a|@uri')" | jq -r .balanceCents; }
entries_for() { api "/entries?account=$(jq -rn --arg a "$1" '$a|@uri')&limit=500"; }
send() { docker compose --profile tools run --rm --no-deps -T aws /scripts/send-events.sh; }
count_reached() { [[ "$(entry_count)" -ge "$1" ]]; }
health() { [[ "$(api /health | jq -r .status)" == ok ]]; }

step "fresh stack"
docker compose --profile tools down -v --remove-orphans >/dev/null 2>&1 || true
docker compose up -d --build --wait postgres floci
docker compose up -d ledger
wait_for "ledger health" 90 health

step "phase 1: funded twice + released for one gig"
send <<SPEC
funded 1 gig-demo-1 prof-demo-1 25000 2
released 1 gig-demo-1 prof-demo-1 25000 1
SPEC
wait_for "2 entries" 90 count_reached 2
sleep 6 # let the duplicate funded message be received and ignored
assert_eq "escrow:gig-demo-1 balance" "$(balance escrow:gig-demo-1)" 0
assert_eq "candidate_payable:prof-demo-1 balance" "$(balance candidate_payable:prof-demo-1)" "$EXPECTED_PAYABLE"
assert_eq "psp_clearing balance" "$(balance psp_clearing)" -25000
assert_eq "invariants line sum" "$(api /invariants | jq -r .lineSum)" 0
assert_eq "entry count" "$(entry_count)" 2
e="$(entries_for escrow:gig-demo-1)"
assert_eq "entries touching the escrow" "$(jq '.entries|length' <<<"$e")" 2
assert_eq "distinct event ids" "$(jq '[.entries[].eventId]|unique|length' <<<"$e")" 2

step "phase 2: ${BATCH} funded + ${BATCH} released, kill the ledger mid-batch"
{
  for i in $(seq 1 "$BATCH"); do echo "funded $((100 + i)) gig-b-$i prof-b-$i $((1000 + i)) 1"; done
  for i in $(seq 1 "$BATCH"); do echo "released $((100 + i)) gig-b-$i prof-b-$i $((1000 + i)) 1"; done
} | send
wait_for "part of the batch to be posted" 60 count_reached 4
docker compose kill -s SIGKILL ledger >/dev/null
partial="$(docker compose exec -T postgres psql -U ledger -d ledger -Atc 'SELECT count(*) FROM entries')"
echo "ledger killed with ${partial} of $((2 + 2 * BATCH)) entries posted"
((partial < 2 + 2 * BATCH)) || fail "batch finished before the kill; raise PROCESS_DELAY"
docker compose up -d ledger
wait_for "ledger health after restart" 90 health
wait_for "all $((2 + 2 * BATCH)) entries" 150 count_reached $((2 + 2 * BATCH))
sleep 8 # redelivered messages for already-posted events must stay no-ops

assert_eq "entry count after restart" "$(entry_count)" $((2 + 2 * BATCH))
assert_eq "invariants line sum" "$(api /invariants | jq -r .lineSum)" 0
for i in $(seq 1 "$BATCH"); do
  assert_eq "escrow:gig-b-$i" "$(balance "escrow:gig-b-$i")" 0
  assert_eq "candidate_payable:prof-b-$i" "$(balance "candidate_payable:prof-b-$i")" $((1000 + i))
done
all="$(entries_for psp_clearing)"
assert_eq "funded entries" "$(jq '.entries|length' <<<"$all")" $((BATCH + 1))
assert_eq "distinct funded event ids" "$(jq '[.entries[].eventId]|unique|length' <<<"$all")" $((BATCH + 1))
distinct="$(docker compose exec -T postgres psql -U ledger -d ledger -Atc 'SELECT count(DISTINCT event_id) FROM entries')"
assert_eq "one entry per event id" "$distinct" $((2 + 2 * BATCH))

echo "DEMO PASSED"
