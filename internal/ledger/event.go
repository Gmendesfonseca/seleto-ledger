// Package ledger holds the domain model of the double-entry ledger: the
// escrow and payout events it consumes and the posting rules that turn them into
// balanced journal entries.
package ledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

type EventType string

const (
	EscrowFunded   EventType = "escrow.funded"
	EscrowReleased EventType = "escrow.released"
	EscrowRefunded EventType = "escrow.refunded"
	PayoutPaid     EventType = "payout.paid"
)

// Currency is the only currency the ledger accepts.
const Currency = "BRL"

const maxIDLength = 200

var (
	// ErrInvalidEvent marks a message that can never be posted, however often
	// it is retried.
	ErrInvalidEvent = errors.New("invalid event")
	// ErrInsufficientFunds marks an event whose debit account does not (yet)
	// hold the amount. It is retryable: the event that credits the account may
	// still be in flight.
	ErrInsufficientFunds = errors.New("insufficient funds")
)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type Event struct {
	EventID    string    `json:"eventId"`
	Type       EventType `json:"type"`
	OccurredAt time.Time `json:"occurredAt"`
	Data       EventData `json:"data"`
}

type EventData struct {
	GigID       string `json:"gigId"`
	EscrowID    string `json:"escrowId"`
	CompanyID   string `json:"companyId"`
	ProfileID   string `json:"profileId"`
	AmountCents int64  `json:"amountCents"`
	Currency    string `json:"currency"`
}

func (t EventType) known() bool {
	switch t {
	case EscrowFunded, EscrowReleased, EscrowRefunded, PayoutPaid:
		return true
	}
	return false
}

func ParseEvent(body []byte) (Event, error) {
	var ev Event
	if err := json.Unmarshal(body, &ev); err != nil {
		return Event{}, fmt.Errorf("%w: %v", ErrInvalidEvent, err)
	}
	if err := ev.Validate(); err != nil {
		return Event{}, err
	}
	return ev, nil
}

func (e Event) Validate() error {
	switch {
	case !uuidPattern.MatchString(e.EventID):
		return invalid("eventId must be a UUID")
	case !e.Type.known():
		return invalid("unsupported type %q", e.Type)
	case e.OccurredAt.IsZero():
		return invalid("occurredAt is required")
	case e.Data.Currency != Currency:
		return invalid("unsupported currency %q", e.Data.Currency)
	case e.Data.AmountCents <= 0:
		return invalid("amountCents must be positive")
	}
	for name, v := range map[string]string{
		"gigId":     e.Data.GigID,
		"escrowId":  e.Data.EscrowID,
		"companyId": e.Data.CompanyID,
		"profileId": e.Data.ProfileID,
	} {
		if v == "" || len(v) > maxIDLength {
			return invalid("%s is required and at most %d characters", name, maxIDLength)
		}
	}
	return nil
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidEvent, fmt.Sprintf(format, args...))
}
