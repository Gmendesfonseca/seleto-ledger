package store_test

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/gmendesfonseca/seleto-ledger/internal/ledger"
	"github.com/gmendesfonseca/seleto-ledger/internal/store"
)

// newPool creates an isolated database on the server named by
// TEST_DATABASE_URL, migrates it and drops it when the test ends.
func newPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	adminURL := os.Getenv("TEST_DATABASE_URL")
	if adminURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	name := fmt.Sprintf("ledger_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("create database: %v", err)
	}
	u, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)") //nolint:errcheck
		admin.Close(ctx)
	})
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return pool
}

var eventSeq int

func event(typ ledger.EventType, gig, profile string, cents int64) ledger.Event {
	eventSeq++
	return ledger.Event{
		EventID:    fmt.Sprintf("00000000-0000-4000-8000-%012d", eventSeq),
		Type:       typ,
		OccurredAt: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
		Data: ledger.EventData{
			GigID: gig, EscrowID: "esc-" + gig, CompanyID: "c1", ProfileID: profile,
			AmountCents: cents, Currency: "BRL",
		},
	}
}

func mustBalance(t *testing.T, s *store.Store, account string, want int64) {
	t.Helper()
	got, err := s.Balance(context.Background(), account)
	if err != nil {
		t.Fatalf("balance %s: %v", account, err)
	}
	if got != want {
		t.Fatalf("balance %s: got %d want %d", account, got, want)
	}
}

func mustPost(t *testing.T, s *store.Store, ev ledger.Event, wantPosted bool) {
	t.Helper()
	posted, err := s.Post(context.Background(), ev)
	if err != nil {
		t.Fatalf("post %s: %v", ev.Type, err)
	}
	if posted != wantPosted {
		t.Fatalf("post %s: posted=%v want %v", ev.Type, posted, wantPosted)
	}
}

func TestDuplicateEventIDPostsOnce(t *testing.T) {
	s := store.New(newPool(t))
	ev := event(ledger.EscrowFunded, "g1", "p1", 25000)

	mustPost(t, s, ev, true)
	mustPost(t, s, ev, false)

	inv, err := s.Invariants(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if inv.EntryCount != 1 {
		t.Fatalf("entry count: got %d want 1", inv.EntryCount)
	}
	mustBalance(t, s, "escrow:g1", 25000)
}

func TestConcurrentDuplicatesPostOnce(t *testing.T) {
	s := store.New(newPool(t))
	ev := event(ledger.EscrowFunded, "g1", "p1", 100)

	var wg sync.WaitGroup
	var mu sync.Mutex
	posted := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.Post(context.Background(), ev)
			if err != nil {
				t.Errorf("post: %v", err)
				return
			}
			if ok {
				mu.Lock()
				posted++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if posted != 1 {
		t.Fatalf("posted %d times, want 1", posted)
	}
	mustBalance(t, s, "escrow:g1", 100)
}

// The account is created by a transaction that commits only once Post is
// already waiting on it, so Post's statement snapshot predates the new row.
func TestPostSurvivesConcurrentFirstUseOfAnAccount(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool := newPool(t)
	s := store.New(pool)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	mustExec(t, tx, `INSERT INTO accounts (name) VALUES ('psp_clearing')`)

	ev := event(ledger.EscrowFunded, "g1", "p1", 100)
	done := make(chan error, 1)
	go func() {
		_, err := s.Post(ctx, ev)
		done <- err
	}()

	for waiting := false; !waiting; {
		if err := pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatalf("wait for the blocked post: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	if err := <-done; err != nil {
		t.Fatalf("post: %v", err)
	}
	mustBalance(t, s, "escrow:g1", 100)
	mustBalance(t, s, "psp_clearing", -100)
}

func TestFundThenReleaseClearsEscrowAndCreditsCandidate(t *testing.T) {
	s := store.New(newPool(t))
	mustPost(t, s, event(ledger.EscrowFunded, "g1", "p1", 25000), true)
	mustPost(t, s, event(ledger.EscrowReleased, "g1", "p1", 25000), true)

	mustBalance(t, s, "escrow:g1", 0)
	mustBalance(t, s, "candidate_payable:p1", 25000)
	mustBalance(t, s, "psp_clearing", -25000)

	inv, err := s.Invariants(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if inv.LineSum != 0 || !inv.Balanced || inv.EntryCount != 2 {
		t.Fatalf("invariants: %+v", inv)
	}

	entries, err := s.Entries(context.Background(), "escrow:g1", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || len(entries[0].Lines) != 2 {
		t.Fatalf("entries: %+v", entries)
	}
}

func TestEntriesPageForwardFromACursor(t *testing.T) {
	s := store.New(newPool(t))
	for _, gig := range []string{"g1", "g2", "g3"} {
		mustPost(t, s, event(ledger.EscrowFunded, gig, "p1", 100), true)
	}
	page := func(after int64) []store.EntryView {
		t.Helper()
		entries, err := s.Entries(context.Background(), "psp_clearing", after, 2)
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}

	first := page(0)
	if len(first) != 2 {
		t.Fatalf("first page: %+v", first)
	}
	second := page(first[1].ID)
	if len(second) != 1 || second[0].ID <= first[1].ID || len(second[0].Lines) != 2 {
		t.Fatalf("second page: %+v", second)
	}
	if last := page(second[0].ID); len(last) != 0 {
		t.Fatalf("past the end: %+v", last)
	}
}

func TestReleaseBeforeFundIsRejectedAndWritesNothing(t *testing.T) {
	s := store.New(newPool(t))
	ev := event(ledger.EscrowReleased, "g1", "p1", 25000)

	_, err := s.Post(context.Background(), ev)
	if !errors.Is(err, ledger.ErrInsufficientFunds) {
		t.Fatalf("want ErrInsufficientFunds, got %v", err)
	}
	if _, err := s.Balance(context.Background(), "escrow:g1"); !errors.Is(err, store.ErrAccountNotFound) {
		t.Fatalf("escrow account must not be created, got %v", err)
	}

	// The failed attempt must not burn the event id: once funded, the very
	// same release posts.
	mustPost(t, s, event(ledger.EscrowFunded, "g1", "p1", 25000), true)
	mustPost(t, s, ev, true)
	mustBalance(t, s, "escrow:g1", 0)
}

func TestReleaseLargerThanEscrowIsRejected(t *testing.T) {
	s := store.New(newPool(t))
	mustPost(t, s, event(ledger.EscrowFunded, "g1", "p1", 1000), true)

	_, err := s.Post(context.Background(), event(ledger.EscrowReleased, "g1", "p1", 1001))
	if !errors.Is(err, ledger.ErrInsufficientFunds) {
		t.Fatalf("want ErrInsufficientFunds, got %v", err)
	}
	mustBalance(t, s, "escrow:g1", 1000)
}

func TestConcurrentReleasesCannotOverdrawEscrow(t *testing.T) {
	s := store.New(newPool(t))
	mustPost(t, s, event(ledger.EscrowFunded, "g1", "p1", 1000), true)

	var wg sync.WaitGroup
	results := make(chan error, 4)
	for i := 0; i < 4; i++ {
		ev := event(ledger.EscrowReleased, "g1", "p1", 1000)
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Post(context.Background(), ev)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	ok := 0
	for err := range results {
		if err == nil {
			ok++
		} else if !errors.Is(err, ledger.ErrInsufficientFunds) {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d releases succeeded, want 1", ok)
	}
	mustBalance(t, s, "escrow:g1", 0)
}

func TestRefundReturnsTheEscrowToThePSP(t *testing.T) {
	s := store.New(newPool(t))
	mustPost(t, s, event(ledger.EscrowFunded, "g1", "p1", 25000), true)
	refund := event(ledger.EscrowRefunded, "g1", "p1", 25000)
	mustPost(t, s, refund, true)
	mustPost(t, s, refund, false)

	mustBalance(t, s, "escrow:g1", 0)
	mustBalance(t, s, "psp_clearing", 0)
	mustNotPost(t, s, event(ledger.EscrowReleased, "g1", "p1", 25000))
}

func TestReleasedEscrowCannotBeRefunded(t *testing.T) {
	s := store.New(newPool(t))
	mustPost(t, s, event(ledger.EscrowFunded, "g1", "p1", 25000), true)
	mustPost(t, s, event(ledger.EscrowReleased, "g1", "p1", 25000), true)

	mustNotPost(t, s, event(ledger.EscrowRefunded, "g1", "p1", 25000))
	mustBalance(t, s, "candidate_payable:p1", 25000)
}

// A debit that arrives before its funding is not posted and does not burn the
// event id, so its redelivery posts.
func TestRefundAndPayoutWaitForTheirFunds(t *testing.T) {
	s := store.New(newPool(t))
	refund := event(ledger.EscrowRefunded, "g1", "p1", 100)
	mustNotPost(t, s, refund)
	mustPost(t, s, event(ledger.EscrowFunded, "g1", "p1", 100), true)
	mustPost(t, s, refund, true)

	payout := event(ledger.PayoutPaid, "g2", "p2", 300)
	mustNotPost(t, s, payout)
	mustPost(t, s, event(ledger.EscrowFunded, "g2", "p2", 300), true)
	mustNotPost(t, s, payout)
	mustPost(t, s, event(ledger.EscrowReleased, "g2", "p2", 300), true)
	mustPost(t, s, payout, true)
	mustPost(t, s, payout, false)

	mustBalance(t, s, "candidate_payable:p2", 0)
	mustBalance(t, s, "psp_clearing", 0)
}

func TestConcurrentReleaseAndRefundCannotBothPost(t *testing.T) {
	pool := newPool(t)
	s := store.New(pool)
	mustPost(t, s, event(ledger.EscrowFunded, "g1", "p1", 1000), true)

	raceOnAccount(t, pool, s, "escrow:g1",
		event(ledger.EscrowReleased, "g1", "p1", 1000),
		event(ledger.EscrowRefunded, "g1", "p1", 1000))

	mustBalance(t, s, "escrow:g1", 0)
}

func TestConcurrentPayoutsCannotOverdrawCandidate(t *testing.T) {
	pool := newPool(t)
	s := store.New(pool)
	mustPost(t, s, event(ledger.EscrowFunded, "g1", "p1", 1000), true)
	mustPost(t, s, event(ledger.EscrowReleased, "g1", "p1", 1000), true)

	raceOnAccount(t, pool, s, "candidate_payable:p1",
		event(ledger.PayoutPaid, "g1", "p1", 1000),
		event(ledger.PayoutPaid, "g1", "p1", 1000))

	mustBalance(t, s, "candidate_payable:p1", 0)
	mustBalance(t, s, "psp_clearing", 0)
}

// raceOnAccount posts both events at once while the account row is locked, and
// releases it only when both are waiting, so their transactions are sure to
// overlap. Exactly one must post and the other must lack funds.
func raceOnAccount(t *testing.T, pool *pgxpool.Pool, s *store.Store, account string, a, b ledger.Event) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background()) //nolint:errcheck
	mustExec(t, tx, `SELECT id FROM accounts WHERE name = $1 FOR UPDATE`, account)

	results := make(chan error, 2)
	for _, ev := range []ledger.Event{a, b} {
		go func() {
			_, err := s.Post(ctx, ev)
			results <- err
		}()
	}

	for waiting := 0; waiting < 2; {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatalf("wait for the blocked posts: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	posted := 0
	for range 2 {
		if err := <-results; err == nil {
			posted++
		} else if !errors.Is(err, ledger.ErrInsufficientFunds) {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if posted != 1 {
		t.Fatalf("%d of the two events posted, want 1", posted)
	}
}

func mustNotPost(t *testing.T, s *store.Store, ev ledger.Event) {
	t.Helper()
	if _, err := s.Post(context.Background(), ev); !errors.Is(err, ledger.ErrInsufficientFunds) {
		t.Fatalf("post %s: want ErrInsufficientFunds, got %v", ev.Type, err)
	}
}

func TestDatabaseRejectsUnbalancedLines(t *testing.T) {
	pool := newPool(t)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	const id = "00000000-0000-4000-8000-0000000000aa"
	mustExec(t, tx, `INSERT INTO processed_events (event_id) VALUES ($1)`, id)
	var entryID int64
	if err := tx.QueryRow(ctx, `INSERT INTO entries (event_id, type, occurred_at) VALUES ($1, 'x', now()) RETURNING id`, id).Scan(&entryID); err != nil {
		t.Fatal(err)
	}
	var a, b int64
	mustScan(t, tx, &a, `INSERT INTO accounts (name) VALUES ('a') RETURNING id`)
	mustScan(t, tx, &b, `INSERT INTO accounts (name) VALUES ('b') RETURNING id`)
	mustExec(t, tx, `INSERT INTO lines (entry_id, account_id, direction, amount_cents) VALUES ($1, $2, 'debit', 100)`, entryID, a)
	mustExec(t, tx, `INSERT INTO lines (entry_id, account_id, direction, amount_cents) VALUES ($1, $2, 'credit', 99)`, entryID, b)

	err = tx.Commit(ctx)
	assertPgCode(t, err, "23514")
}

func TestDatabaseRejectsEntryWithoutLines(t *testing.T) {
	pool := newPool(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	const id = "00000000-0000-4000-8000-0000000000bb"
	mustExec(t, tx, `INSERT INTO processed_events (event_id) VALUES ($1)`, id)
	mustExec(t, tx, `INSERT INTO entries (event_id, type, occurred_at) VALUES ($1, 'x', now())`, id)
	assertPgCode(t, tx.Commit(ctx), "23514")
}

func TestDatabaseRejectsUpdateAndDelete(t *testing.T) {
	pool := newPool(t)
	s := store.New(pool)
	mustPost(t, s, event(ledger.EscrowFunded, "g1", "p1", 500), true)
	ctx := context.Background()

	for _, stmt := range []string{
		`UPDATE entries SET type = 'tampered'`,
		`DELETE FROM entries`,
		`UPDATE lines SET amount_cents = 1`,
		`DELETE FROM lines`,
		`UPDATE processed_events SET processed_at = now()`,
		`DELETE FROM processed_events`,
		`TRUNCATE entries CASCADE`,
		`TRUNCATE lines`,
	} {
		_, err := pool.Exec(ctx, stmt)
		if err == nil {
			t.Fatalf("%q must be rejected", stmt)
		}
		assertPgCode(t, err, "23001")
	}
	mustBalance(t, s, "escrow:g1", 500)
}

func TestMigrateIsIdempotent(t *testing.T) {
	pool := newPool(t)
	if err := store.Migrate(context.Background(), pool); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}

func mustExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func mustScan(t *testing.T, tx pgx.Tx, dst any, sql string) {
	t.Helper()
	if err := tx.QueryRow(context.Background(), sql).Scan(dst); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func assertPgCode(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("want pg error %s, got %v", code, err)
	}
}
