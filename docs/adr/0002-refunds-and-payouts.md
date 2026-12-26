# 0002. Refunds, payouts and one overdraft rule

Status: accepted, 2026-12-25

## Context

Money also has to leave: a funded escrow can be refunded to the company, and a
candidate's payable balance can be paid out. The marketplace decides who may do
either and publishes the outcome once the PSP has confirmed it.

## Decisions

- **Two event types**, with the same `data` object as the others:
  `escrow.refunded` debits `escrow:<gigId>` and `payout.paid` debits
  `candidate_payable:<profileId>`. Both credit `psp_clearing`.
- **One rule for every debit.** The row lock and balance check that protected
  releases now apply to every debit except on `psp_clearing`, which goes
  negative by design. Concurrent release and refund of one escrow, or two
  payouts of one candidate, queue on the debit account and the second sees the
  first one's lines. The check relies on the `READ COMMITTED` isolation level,
  the Postgres default.
- **Out of order means retry.** As with release before fund, nothing is written
  and the message stays on the queue.
- **No migration.** `entries.type` is free text and the balance and append-only
  constraints do not depend on it.

## Limits

- Funds are tracked per account, not per escrow or payout. Release and refund
  exclude each other because a gig's escrow account holds that one escrow's
  amount. A payout event that overtakes its release can post against an earlier
  unpaid release of the same candidate; the balances still end up correct.
- Which of release or refund is legitimate is the marketplace's decision. The
  ledger only guarantees that the money moves once.
- A debit still unfunded after `maxReceiveCount` receives is parked in the
  dead-letter queue for a human.
