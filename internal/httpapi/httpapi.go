// Package httpapi serves the read-only internal HTTP API. It has no
// authentication and must not be exposed publicly.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/gmendesfonseca/seleto-ledger/internal/store"
)

type Books interface {
	Ping(ctx context.Context) error
	Balance(ctx context.Context, name string) (int64, error)
	Entries(ctx context.Context, account string, after int64, limit int) ([]store.EntryView, error)
	Invariants(ctx context.Context) (store.Invariants, error)
}

const (
	defaultLimit = 100
	maxLimit     = 500
)

func New(books Books) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if err := books.Ping(r.Context()); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	mux.HandleFunc("GET /balances/{account}", func(w http.ResponseWriter, r *http.Request) {
		account := r.PathValue("account")
		balance, err := books.Balance(r.Context(), account)
		switch {
		case errors.Is(err, store.ErrAccountNotFound):
			writeError(w, http.StatusNotFound, "account not found")
		case err != nil:
			serverError(w, err)
		default:
			writeJSON(w, http.StatusOK, map[string]any{"account": account, "balanceCents": balance})
		}
	})

	mux.HandleFunc("GET /entries", func(w http.ResponseWriter, r *http.Request) {
		account := r.URL.Query().Get("account")
		if account == "" {
			writeError(w, http.StatusBadRequest, "account query parameter is required")
			return
		}
		limit := defaultLimit
		if raw := r.URL.Query().Get("limit"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > maxLimit {
				writeError(w, http.StatusBadRequest, "limit must be an integer between 1 and 500")
				return
			}
			limit = n
		}
		var after int64
		if raw := r.URL.Query().Get("after"); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || n < 0 {
				writeError(w, http.StatusBadRequest, "after must be a non-negative entry id")
				return
			}
			after = n
		}
		entries, err := books.Entries(r.Context(), account, after, limit)
		if err != nil {
			serverError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"account": account, "entries": entries})
	})

	mux.HandleFunc("GET /invariants", func(w http.ResponseWriter, r *http.Request) {
		inv, err := books.Invariants(r.Context())
		if err != nil {
			serverError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, inv)
	})

	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v) //nolint:errcheck
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func serverError(w http.ResponseWriter, err error) {
	slog.Error("request failed", "error", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}
