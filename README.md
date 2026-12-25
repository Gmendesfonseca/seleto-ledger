# seleto-ledger

[![CI](https://github.com/Gmendesfonseca/seleto-ledger/actions/workflows/ci.yml/badge.svg)](https://github.com/Gmendesfonseca/seleto-ledger/actions/workflows/ci.yml)

Double-entry ledger for Seleto's gig marketplace, written in Go. It consumes
escrow and payout events from SQS and posts them exactly once in effect, with the books'
invariants enforced by Postgres.

## Where it fits

`seleto-marketplace` owns gigs, escrow and payouts and publishes
`escrow.funded`, `escrow.released`, `escrow.refunded` and `payout.paid` through
an outbox to the SQS queue `seleto-ledger-events`
(Floci locally). The ledger is the financial record behind them;
`seleto-backend` hosts the recruiting side of the platform. See
[ADR 0001](docs/adr/0001-go-double-entry-ledger.md) and
[ADR 0002](docs/adr/0002-refunds-and-payouts.md).

Message body (at-least-once, deduped by `eventId`):

```json
{"eventId":"<uuid>","type":"escrow.funded","occurredAt":"2026-12-02T10:00:00Z",
 "data":{"gigId":"g1","escrowId":"e1","companyId":"c1","profileId":"p1","amountCents":25000,"currency":"BRL"}}
```

`type` is one of the four above; `data` has the same fields for all of them,
including `payout.paid`.

## Accounts and postings

Accounts are created on first use. Amounts are integer cents, BRL only.
Balance = credits - debits.

| Event | Debit | Credit |
|---|---|---|
| `escrow.funded` | `psp_clearing` | `escrow:<gigId>` |
| `escrow.released` | `escrow:<gigId>` | `candidate_payable:<profileId>` |
| `escrow.refunded` | `escrow:<gigId>` | `psp_clearing` |
| `payout.paid` | `candidate_payable:<profileId>` | `psp_clearing` |

After fund and release: `escrow:<gig>` = 0, `candidate_payable:<profile>` =
amount; the payout brings it back to 0. A refund also clears the escrow.

No account except `psp_clearing` can be debited beyond its balance. An event
whose debit account lacks funds is not posted: the message is retried after the
visibility timeout and, if the funds never arrive, ends in the dead-letter
queue. The check is per account, so one escrow can post a release or a refund,
not both.

## Run

```sh
docker compose up -d --build        # postgres, floci, queue, ledger on 127.0.0.1:18080
scripts/demo.sh                     # end-to-end demo incl. kill and restart
scripts/test.sh                     # go test -race against a compose Postgres
scripts/go.sh vet ./...             # any go command, in a container (no host Go)
```

Configuration: `DATABASE_URL`, `SQS_QUEUE_URL` (required), `SQS_ENDPOINT`,
`SQS_REGION`, `HTTP_ADDR`.

## HTTP API

Internal only: no authentication, do not expose it publicly.

- `GET /health`
- `GET /balances/{account}` (URL-encoded, e.g. `escrow%3Agig-1`)
- `GET /entries?account=...&limit=100&after=0`: oldest first, at most 500 per
  page; pass the last `id` of a page as `after` to get the next one. It pages
  through history and is not a change feed: ids are assigned before commit, so
  with several replicas a lower id can become visible after a higher one
- `GET /invariants`: global line sum (expected 0), entry count

## Guarantees

- One entry per `eventId` (`processed_events` in the same transaction).
- Messages are deleted after commit only; SIGTERM finishes the message in flight.
- Entries must balance (deferred constraint trigger); history is append-only.
