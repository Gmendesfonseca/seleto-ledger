#!/bin/sh
# Creates the event queue with a dead-letter queue behind it. A message that
# is received five times without being deleted (an invalid event, or a release
# whose funding never arrives) is moved to the dead-letter queue.
set -eu

ENDPOINT="http://floci:4566"
aws() { command aws --endpoint-url "$ENDPOINT" "$@"; }

until aws sqs list-queues >/dev/null 2>&1; do sleep 1; done

aws sqs create-queue --queue-name seleto-ledger-events-dlq >/dev/null
aws sqs create-queue --queue-name seleto-ledger-events --attributes '{
  "VisibilityTimeout": "5",
  "RedrivePolicy": "{\"deadLetterTargetArn\":\"arn:aws:sqs:us-east-1:000000000000:seleto-ledger-events-dlq\",\"maxReceiveCount\":\"5\"}"
}' >/dev/null
echo "queues ready"
