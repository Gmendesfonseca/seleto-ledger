package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gmendesfonseca/seleto-ledger/internal/store"
)

type fakeBooks struct {
	balances map[string]int64
	pingErr  error
}

func (f fakeBooks) Ping(context.Context) error { return f.pingErr }
func (f fakeBooks) Balance(_ context.Context, name string) (int64, error) {
	b, ok := f.balances[name]
	if !ok {
		return 0, store.ErrAccountNotFound
	}
	return b, nil
}
func (f fakeBooks) Entries(_ context.Context, account string, limit int) ([]store.EntryView, error) {
	return []store.EntryView{{ID: int64(limit)}}, nil
}
func (f fakeBooks) Invariants(context.Context) (store.Invariants, error) {
	return store.Invariants{LineSum: 0, EntryCount: 3, Balanced: true}, nil
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestBalanceDecodesURLEncodedAccount(t *testing.T) {
	h := New(fakeBooks{balances: map[string]int64{"escrow:g/1": 42}})
	rec := get(t, h, "/balances/escrow%3Ag%2F1")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Account      string `json:"account"`
		BalanceCents int64  `json:"balanceCents"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Account != "escrow:g/1" || out.BalanceCents != 42 {
		t.Fatalf("got %+v", out)
	}
}

func TestUnknownAccountIs404(t *testing.T) {
	rec := get(t, New(fakeBooks{}), "/balances/nope")
	if rec.Code != 404 {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestEntriesRequiresAccount(t *testing.T) {
	h := New(fakeBooks{})
	if rec := get(t, h, "/entries"); rec.Code != 400 {
		t.Fatalf("status %d", rec.Code)
	}
	if rec := get(t, h, "/entries?account=a&limit=abc"); rec.Code != 400 {
		t.Fatalf("status %d", rec.Code)
	}
	if rec := get(t, h, "/entries?account=a"); rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestInvariants(t *testing.T) {
	rec := get(t, New(fakeBooks{}), "/invariants")
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	var inv store.Invariants
	if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
		t.Fatal(err)
	}
	if inv.EntryCount != 3 || !inv.Balanced {
		t.Fatalf("got %+v", inv)
	}
}

func TestHealthReflectsDatabase(t *testing.T) {
	if rec := get(t, New(fakeBooks{}), "/health"); rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	if rec := get(t, New(fakeBooks{pingErr: errors.New("down")}), "/health"); rec.Code != 503 {
		t.Fatalf("status %d", rec.Code)
	}
}
