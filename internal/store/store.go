// Package store persists the ledger in Postgres. Balanced entries and
// append-only history are enforced by the schema itself.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gmendesfonseca/seleto-ledger/internal/ledger"
)

// balanceSum is the balance of the selected lines under the ledger's sign
// convention: credits - debits.
const balanceSum = `COALESCE(-SUM(signed_cents), 0)`

type Store struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Post books the event as one journal entry. It returns false, nil when the
// event id was already processed. The processed_events row, the entry and its
// lines commit in one transaction, so an event is posted at most once and a
// crash leaves nothing half-written.
//
// Every debit except one on psp_clearing needs the account to hold at least
// that amount, otherwise Post fails with ledger.ErrInsufficientFunds and
// nothing is written.
func (s *Store) Post(ctx context.Context, ev ledger.Event) (posted bool, err error) {
	entry, err := ev.Entry()
	if err != nil {
		return false, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx)) //nolint:errcheck

	tag, err := tx.Exec(ctx, `INSERT INTO processed_events (event_id) VALUES ($1) ON CONFLICT DO NOTHING`, ev.EventID)
	if err != nil {
		return false, fmt.Errorf("record event: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}

	for _, l := range entry.Lines {
		if l.Direction == ledger.Debit && l.Account != ledger.AccountPSPClearing {
			if err := requireFunds(ctx, tx, l.Account, l.AmountCents); err != nil {
				return false, err
			}
		}
	}

	var entryID int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO entries (event_id, type, occurred_at) VALUES ($1, $2, $3) RETURNING id`,
		ev.EventID, string(ev.Type), ev.OccurredAt,
	).Scan(&entryID); err != nil {
		return false, fmt.Errorf("insert entry: %w", err)
	}

	for _, l := range entry.Lines {
		accountID, err := accountID(ctx, tx, l.Account)
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO lines (entry_id, account_id, direction, amount_cents) VALUES ($1, $2, $3, $4)`,
			entryID, accountID, string(l.Direction), l.AmountCents,
		); err != nil {
			return false, fmt.Errorf("insert line: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit: %w", err)
	}
	return true, nil
}

// requireFunds locks the account row so concurrent debits of it are
// serialised, then checks it holds enough.
func requireFunds(ctx context.Context, tx pgx.Tx, account string, amount int64) error {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM accounts WHERE name = $1 FOR UPDATE`, account).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: %s has never been credited", ledger.ErrInsufficientFunds, account)
	}
	if err != nil {
		return fmt.Errorf("lock %s: %w", account, err)
	}
	var balance int64
	if err := tx.QueryRow(ctx, `SELECT `+balanceSum+` FROM lines WHERE account_id = $1`, id).Scan(&balance); err != nil {
		return fmt.Errorf("balance of %s: %w", account, err)
	}
	if balance < amount {
		return fmt.Errorf("%w: %s holds %d, debit needs %d", ledger.ErrInsufficientFunds, account, balance, amount)
	}
	return nil
}

// accountID returns the id of the account, creating it on first use. It does
// not lock an existing row, so hot accounts such as psp_clearing do not
// serialise unrelated postings.
func accountID(ctx context.Context, tx pgx.Tx, name string) (int64, error) {
	var id int64
	err := tx.QueryRow(ctx, `
		WITH ins AS (
			INSERT INTO accounts (name) VALUES ($1) ON CONFLICT (name) DO NOTHING RETURNING id
		)
		SELECT id FROM ins UNION ALL SELECT id FROM accounts WHERE name = $1 LIMIT 1`, name).Scan(&id)
	// A conflicting insert that committed during the statement is invisible to
	// its snapshot, so it returns no row; a new statement sees the account.
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `SELECT id FROM accounts WHERE name = $1`, name).Scan(&id)
	}
	if err != nil {
		return 0, fmt.Errorf("account %s: %w", name, err)
	}
	return id, nil
}

var ErrAccountNotFound = errors.New("account not found")

func (s *Store) Balance(ctx context.Context, name string) (int64, error) {
	var balance int64
	err := s.pool.QueryRow(ctx, `SELECT `+balanceSum+`
		FROM accounts a LEFT JOIN lines l ON l.account_id = a.id
		WHERE a.name = $1 GROUP BY a.id`, name).Scan(&balance)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrAccountNotFound
	}
	return balance, err
}

type EntryView struct {
	ID         int64         `json:"id"`
	EventID    string        `json:"eventId"`
	Type       string        `json:"type"`
	OccurredAt time.Time     `json:"occurredAt"`
	Lines      []ledger.Line `json:"lines"`
}

// Entries returns up to limit entries touching the account, oldest first,
// starting after the entry id in after (0 starts at the first entry).
func (s *Store) Entries(ctx context.Context, account string, after int64, limit int) ([]EntryView, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT e.id, e.event_id::text, e.type, e.occurred_at, a.name, l.direction, l.amount_cents
		FROM (
			SELECT DISTINCT l.entry_id FROM lines l JOIN accounts a ON a.id = l.account_id WHERE a.name = $1 AND l.entry_id > $3
			ORDER BY l.entry_id LIMIT $2
		) hit
		JOIN entries e ON e.id = hit.entry_id
		JOIN lines l ON l.entry_id = e.id
		JOIN accounts a ON a.id = l.account_id
		ORDER BY e.id, l.id`, account, limit, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []EntryView{}
	for rows.Next() {
		var (
			id         int64
			eventID    string
			typ        string
			occurredAt time.Time
			line       ledger.Line
			direction  string
		)
		if err := rows.Scan(&id, &eventID, &typ, &occurredAt, &line.Account, &direction, &line.AmountCents); err != nil {
			return nil, err
		}
		line.Direction = ledger.Direction(direction)
		if n := len(out); n == 0 || out[n-1].ID != id {
			out = append(out, EntryView{ID: id, EventID: eventID, Type: typ, OccurredAt: occurredAt})
		}
		out[len(out)-1].Lines = append(out[len(out)-1].Lines, line)
	}
	return out, rows.Err()
}

type Invariants struct {
	LineSum    int64 `json:"lineSum"`
	EntryCount int64 `json:"entryCount"`
	Balanced   bool  `json:"balanced"`
}

// Invariants sums every line in the ledger (expected 0) and counts entries.
func (s *Store) Invariants(ctx context.Context) (Invariants, error) {
	var inv Invariants
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE((SELECT SUM(signed_cents) FROM lines), 0), (SELECT COUNT(*) FROM entries)`,
	).Scan(&inv.LineSum, &inv.EntryCount)
	inv.Balanced = inv.LineSum == 0
	return inv, err
}
