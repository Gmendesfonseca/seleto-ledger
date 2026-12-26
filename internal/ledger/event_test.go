package ledger

import (
	"errors"
	"strings"
	"testing"
)

const fundedBody = `{"eventId":"0b0f7a52-6d0e-4c52-9d2a-6f2f4a1d9b11","type":"escrow.funded","occurredAt":"2026-12-02T10:00:00Z","data":{"gigId":"g1","escrowId":"e1","companyId":"c1","profileId":"p1","amountCents":25000,"currency":"BRL"}}`

func TestParseEventAcceptsFunded(t *testing.T) {
	ev, err := ParseEvent([]byte(fundedBody))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ev.Type != EscrowFunded || ev.Data.AmountCents != 25000 || ev.Data.GigID != "g1" {
		t.Fatalf("unexpected event: %+v", ev)
	}
}

func TestParseEventRejects(t *testing.T) {
	cases := map[string]string{
		"not json":          `{`,
		"bad uuid":          strings.Replace(fundedBody, "0b0f7a52-6d0e-4c52-9d2a-6f2f4a1d9b11", "nope", 1),
		"unknown type":      strings.Replace(fundedBody, "escrow.funded", "escrow.disputed", 1),
		"other currency":    strings.Replace(fundedBody, `"BRL"`, `"USD"`, 1),
		"zero amount":       strings.Replace(fundedBody, "25000", "0", 1),
		"negative amount":   strings.Replace(fundedBody, "25000", "-5", 1),
		"fractional amount": strings.Replace(fundedBody, "25000", "250.5", 1),
		"missing gig":       strings.Replace(fundedBody, `"gigId":"g1"`, `"gigId":""`, 1),
		"missing profile":   strings.Replace(fundedBody, `"profileId":"p1"`, `"profileId":""`, 1),
		"missing time":      strings.Replace(fundedBody, `"occurredAt":"2026-12-02T10:00:00Z",`, "", 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseEvent([]byte(body)); !errors.Is(err, ErrInvalidEvent) {
				t.Fatalf("want ErrInvalidEvent, got %v", err)
			}
		})
	}
}

func TestFundedPostsPSPToEscrow(t *testing.T) {
	ev, _ := ParseEvent([]byte(fundedBody))
	entry, err := ev.Entry()
	if err != nil {
		t.Fatal(err)
	}
	want := []Line{
		{Account: "psp_clearing", Direction: Debit, AmountCents: 25000},
		{Account: "escrow:g1", Direction: Credit, AmountCents: 25000},
	}
	assertLines(t, entry.Lines, want)
}

func TestReleasedPostsEscrowToCandidatePayable(t *testing.T) {
	body := strings.Replace(fundedBody, "escrow.funded", "escrow.released", 1)
	ev, _ := ParseEvent([]byte(body))
	entry, err := ev.Entry()
	if err != nil {
		t.Fatal(err)
	}
	want := []Line{
		{Account: "escrow:g1", Direction: Debit, AmountCents: 25000},
		{Account: "candidate_payable:p1", Direction: Credit, AmountCents: 25000},
	}
	assertLines(t, entry.Lines, want)
}

func TestRefundedPostsEscrowToPSPClearing(t *testing.T) {
	body := strings.Replace(fundedBody, "escrow.funded", "escrow.refunded", 1)
	ev, err := ParseEvent([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := ev.Entry()
	if err != nil {
		t.Fatal(err)
	}
	want := []Line{
		{Account: "escrow:g1", Direction: Debit, AmountCents: 25000},
		{Account: "psp_clearing", Direction: Credit, AmountCents: 25000},
	}
	assertLines(t, entry.Lines, want)
}

func TestPayoutPaidPostsCandidatePayableToPSPClearing(t *testing.T) {
	body := strings.Replace(fundedBody, "escrow.funded", "payout.paid", 1)
	ev, err := ParseEvent([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := ev.Entry()
	if err != nil {
		t.Fatal(err)
	}
	want := []Line{
		{Account: "candidate_payable:p1", Direction: Debit, AmountCents: 25000},
		{Account: "psp_clearing", Direction: Credit, AmountCents: 25000},
	}
	assertLines(t, entry.Lines, want)
}

func assertLines(t *testing.T, got, want []Line) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("lines: got %+v want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line %d: got %+v want %+v", i, got[i], want[i])
		}
	}
}
