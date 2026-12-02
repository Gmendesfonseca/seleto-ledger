#!/bin/sh
# Runs inside the aws-cli container. Reads one event per stdin line:
#   <funded|released> <n> <gig> <profile> <cents> <copies>
# The event id is derived from kind and <n>, so sending copies > 1 publishes
# the same event id repeatedly, like an at-least-once redelivery.
set -eu

queue="http://floci:4566/000000000000/seleto-ledger-events"

while read -r kind n gig profile cents copies; do
  [ -n "$kind" ] || continue
  group=$([ "$kind" = funded ] && echo 8000 || echo 9000)
  id="$(printf '00000000-0000-4000-%s-%012d' "$group" "$n")"
  body="$(printf '{"eventId":"%s","type":"escrow.%s","occurredAt":"2026-12-02T10:00:00Z","data":{"gigId":"%s","escrowId":"esc-%s","companyId":"company-demo","profileId":"%s","amountCents":%s,"currency":"BRL"}}' \
    "$id" "$kind" "$gig" "$gig" "$profile" "$cents")"
  i=0
  while [ "$i" -lt "$copies" ]; do
    aws --endpoint-url http://floci:4566 sqs send-message --queue-url "$queue" --message-body "$body" >/dev/null
    i=$((i + 1))
  done
done
