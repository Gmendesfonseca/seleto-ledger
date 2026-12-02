package ledger

import "fmt"

// Direction is the side of a ledger line.
type Direction string

const (
	Debit  Direction = "debit"
	Credit Direction = "credit"
)

// AccountPSPClearing is where money enters the platform from the payment
// service provider.
const AccountPSPClearing = "psp_clearing"

// EscrowAccount is the liability held for one gig.
func EscrowAccount(gigID string) string { return "escrow:" + gigID }

// CandidatePayableAccount is the liability owed to one candidate profile.
func CandidatePayableAccount(profileID string) string { return "candidate_payable:" + profileID }

// Line is one side of a journal entry. AmountCents is always positive; the
// direction carries the sign.
type Line struct {
	Account     string    `json:"account"`
	Direction   Direction `json:"direction"`
	AmountCents int64     `json:"amountCents"`
}

// Entry is one journal entry produced by one event.
type Entry struct {
	EventID string
	Type    EventType
	Lines   []Line
}

// Entry applies the posting rules to the event:
//
//	escrow.funded   debit psp_clearing,  credit escrow:<gigId>
//	escrow.released debit escrow:<gigId>, credit candidate_payable:<profileId>
func (e Event) Entry() (Entry, error) {
	if err := e.Validate(); err != nil {
		return Entry{}, err
	}
	amount := e.Data.AmountCents
	var lines []Line
	switch e.Type {
	case EscrowFunded:
		lines = []Line{
			{Account: AccountPSPClearing, Direction: Debit, AmountCents: amount},
			{Account: EscrowAccount(e.Data.GigID), Direction: Credit, AmountCents: amount},
		}
	case EscrowReleased:
		lines = []Line{
			{Account: EscrowAccount(e.Data.GigID), Direction: Debit, AmountCents: amount},
			{Account: CandidatePayableAccount(e.Data.ProfileID), Direction: Credit, AmountCents: amount},
		}
	default:
		return Entry{}, fmt.Errorf("%w: unsupported type %q", ErrInvalidEvent, e.Type)
	}
	return Entry{EventID: e.EventID, Type: e.Type, Lines: lines}, nil
}

// Balanced reports whether debits equal credits and the entry has at least
// two lines. The database enforces the same rule; this is the early check.
func (e Entry) Balanced() bool {
	if len(e.Lines) < 2 {
		return false
	}
	var sum int64
	for _, l := range e.Lines {
		if l.Direction == Debit {
			sum += l.AmountCents
		} else {
			sum -= l.AmountCents
		}
	}
	return sum == 0
}
