# 0001. Go double-entry ledger fed by escrow events

Status: accepted, 2026-12-02

## Context

The marketplace holds gigs and escrow. Money movements need an auditable
record that cannot be edited and always balances. The marketplace publishes
`escrow.funded` and `escrow.released` through an outbox to SQS, at-least-once.

## Decisions

- **Go, separate service.** The ledger has a tiny surface (consume, post,
  read), no dependency on marketplace models, and a different correctness
  profile from the CRUD app. A static binary in a distroless image keeps it
  small, and a separate deployable means the books cannot be touched by
  marketplace code paths.
- **Events, not API calls.** The outbox gives the marketplace atomic
  state-change-plus-event; SQS decouples availability. Delivery is
  at-least-once, so the ledger dedupes by `eventId`.
- **Exactly-once in effect.** `processed_events` is written in the same
  transaction as the entry and its lines. A duplicate is a no-op and its
  message is deleted. The message is deleted only after commit, so a crash
  causes a redelivery, never a loss.
- **Invariants live in the database.** A deferred constraint trigger rejects
  any entry with fewer than two lines or lines that do not sum to zero, at
  commit. Triggers reject UPDATE, DELETE and TRUNCATE on entries, lines and
  processed_events. Go code cannot bypass either, and tests insert bad rows
  directly to prove it.
- **Integer cents, BRL only.** Other currencies are rejected as invalid.

## Sign convention

Each line has a positive `amount_cents` and a direction. `signed_cents` is
`+amount` for a debit and `-amount` for a credit, so an entry sums to zero.
Account balance is `credits - debits` (liability view), i.e.
`-SUM(signed_cents)`. After fund and release of the same amount,
`escrow:<gig>` is 0, `candidate_payable:<profile>` is the amount and
`psp_clearing` is the negative amount (money received from the PSP).

## Release before fund

A release needs an escrow account whose balance covers it. Otherwise posting
fails with `ErrEscrowNotFunded`, nothing is written (not even the
`processed_events` row), and the message is left on the queue. It is retried
after the visibility timeout, which covers the funding event arriving late
(standard queues do not order). After `maxReceiveCount` receives the queue's
redrive policy parks it in the dead-letter queue (`seleto-ledger-events-dlq`)
for a human. Concurrent releases for one gig are serialised by a row lock on
the escrow account, so escrow cannot be overdrawn. Invalid messages follow the
same dead-letter path.

Rejected alternative: posting a negative escrow and reconciling later. It
makes a wrong state visible in the books.

## Consequences and next steps

- The HTTP API is internal, unauthenticated and read-only.
- Next: payout of `candidate_payable` (a `payout.completed` event debiting it),
  refunds from escrow, and tracing via the `traceparent` attribute (already
  logged).
