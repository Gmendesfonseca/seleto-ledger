package consumer

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/gmendesfonseca/seleto-ledger/internal/ledger"
)

const body = `{"eventId":"0b0f7a52-6d0e-4c52-9d2a-6f2f4a1d9b11","type":"escrow.funded","occurredAt":"2026-12-02T10:00:00Z","data":{"gigId":"g1","escrowId":"e1","companyId":"c1","profileId":"p1","amountCents":25000,"currency":"BRL"}}`

type fakeSQS struct {
	mu        sync.Mutex
	batches   [][]types.Message
	deleted   []string
	log       *[]string
	onReceive func()
}

func (f *fakeSQS) ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, _ ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.batches) == 0 {
		if f.onReceive != nil {
			f.onReceive()
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	b := f.batches[0]
	f.batches = f.batches[1:]
	return &sqs.ReceiveMessageOutput{Messages: b}, nil
}

func (f *fakeSQS) DeleteMessage(_ context.Context, in *sqs.DeleteMessageInput, _ ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, aws.ToString(in.ReceiptHandle))
	if f.log != nil {
		*f.log = append(*f.log, "delete:"+aws.ToString(in.ReceiptHandle))
	}
	return &sqs.DeleteMessageOutput{}, nil
}

type fakePoster struct {
	err error
	log *[]string
	got []ledger.Event
}

func (p *fakePoster) Post(_ context.Context, ev ledger.Event) (bool, error) {
	p.got = append(p.got, ev)
	if p.log != nil {
		*p.log = append(*p.log, "post")
	}
	return p.err == nil, p.err
}

func msg(handle, b string) types.Message {
	return types.Message{ReceiptHandle: aws.String(handle), Body: aws.String(b)}
}

// run consumes the prepared batches, then cancels once the fake has nothing
// left to hand out.
func run(t *testing.T, f *fakeSQS, p Poster) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	f.onReceive = cancel
	c := New(f, "queue-url", p, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := c.Run(ctx); err != nil {
		t.Fatalf("run: %v", err)
	}
}

func TestMessageIsDeletedOnlyAfterPostCommits(t *testing.T) {
	var order []string
	f := &fakeSQS{batches: [][]types.Message{{msg("h1", body)}}, log: &order}
	p := &fakePoster{log: &order}

	run(t, f, p)

	if len(order) != 2 || order[0] != "post" || order[1] != "delete:h1" {
		t.Fatalf("order: %v, want post then delete", order)
	}
}

func TestDuplicateEventIsDeleted(t *testing.T) {
	f := &fakeSQS{batches: [][]types.Message{{msg("h1", body)}}}
	// A duplicate is reported as posted=false with no error.
	p := &dupPoster{}

	run(t, f, p)

	if len(f.deleted) != 1 {
		t.Fatalf("duplicate must be deleted, deleted=%v", f.deleted)
	}
}

type dupPoster struct{}

func (dupPoster) Post(context.Context, ledger.Event) (bool, error) { return false, nil }

func TestProcessingFailureLeavesMessageForRedelivery(t *testing.T) {
	for name, err := range map[string]error{
		"database error":    errors.New("connection reset"),
		"escrow not funded": ledger.ErrEscrowNotFunded,
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeSQS{batches: [][]types.Message{{msg("h1", body)}}}
			run(t, f, &fakePoster{err: err})
			if len(f.deleted) != 0 {
				t.Fatalf("message must stay on the queue, deleted=%v", f.deleted)
			}
		})
	}
}

func TestInvalidBodyIsNotPostedNorDeleted(t *testing.T) {
	f := &fakeSQS{batches: [][]types.Message{{msg("h1", `{"nope":true}`)}}}
	p := &fakePoster{}

	run(t, f, p)

	if len(p.got) != 0 {
		t.Fatalf("invalid event must not reach the store")
	}
	if len(f.deleted) != 0 {
		t.Fatalf("invalid message must be left for the dead-letter queue, deleted=%v", f.deleted)
	}
}

func TestFailureDoesNotBlockRestOfBatch(t *testing.T) {
	f := &fakeSQS{batches: [][]types.Message{{msg("bad", `{`), msg("good", body)}}}
	run(t, f, &fakePoster{})
	if len(f.deleted) != 1 || f.deleted[0] != "good" {
		t.Fatalf("deleted=%v, want only good", f.deleted)
	}
}
