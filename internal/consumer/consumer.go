// Package consumer long-polls the escrow event queue and posts each message
// to the ledger. A message is deleted only after its posting has committed.
package consumer

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"github.com/gmendesfonseca/seleto-ledger/internal/ledger"
)

// SQS is the subset of the SQS client the consumer uses.
type SQS interface {
	ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, opts ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
	DeleteMessage(ctx context.Context, in *sqs.DeleteMessageInput, opts ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
}

// Poster books an event. It returns posted=false, err=nil for an event id it
// has already processed.
type Poster interface {
	Post(ctx context.Context, ev ledger.Event) (posted bool, err error)
}

// Consumer is the SQS receive-process-delete loop.
type Consumer struct {
	client   SQS
	queueURL string
	poster   Poster
	log      *slog.Logger

	// ProcessDelay pauses before each message. It exists to make the
	// kill-and-restart demo deterministic and is zero in production.
	ProcessDelay time.Duration
}

// New builds a consumer for the queue.
func New(client SQS, queueURL string, poster Poster, log *slog.Logger) *Consumer {
	return &Consumer{client: client, queueURL: queueURL, poster: poster, log: log}
}

const (
	maxBatch       = 10
	longPollSecond = 10
	errorBackoff   = time.Second
	finishTimeout  = 30 * time.Second
)

// Run polls until ctx is cancelled. A message already being processed when
// the context is cancelled is finished and deleted; no new message starts.
func (c *Consumer) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		out, err := c.client.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
			QueueUrl:              aws.String(c.queueURL),
			MaxNumberOfMessages:   maxBatch,
			WaitTimeSeconds:       longPollSecond,
			MessageAttributeNames: []string{"traceparent"},
		})
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			c.log.Error("receive failed", "error", err)
			select {
			case <-ctx.Done():
			case <-time.After(errorBackoff):
			}
			continue
		}
		for _, m := range out.Messages {
			if ctx.Err() != nil {
				break
			}
			c.handle(ctx, m)
		}
	}
	return nil
}

func (c *Consumer) handle(ctx context.Context, m types.Message) {
	if c.ProcessDelay > 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.ProcessDelay):
		}
	}

	log := c.log.With("messageId", aws.ToString(m.MessageId))
	if tp, ok := m.MessageAttributes["traceparent"]; ok {
		log = log.With("traceparent", aws.ToString(tp.StringValue))
	}

	ev, err := ledger.ParseEvent([]byte(aws.ToString(m.Body)))
	if err != nil {
		// Unprocessable no matter how often it is retried: leave it so the
		// queue's redrive policy moves it to the dead-letter queue.
		log.Error("invalid event left for the dead-letter queue", "error", err)
		return
	}
	log = log.With("eventId", ev.EventID, "type", string(ev.Type))

	// A message that has started finishes even during shutdown.
	postCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	posted, err := c.poster.Post(postCtx, ev)
	switch {
	case errors.Is(err, ledger.ErrEscrowNotFunded):
		log.Warn("escrow not funded yet, retrying after visibility timeout", "error", err)
		return
	case err != nil:
		log.Error("post failed, leaving message for redelivery", "error", err)
		return
	case !posted:
		log.Info("duplicate event ignored")
	default:
		log.Info("event posted")
	}

	if _, err := c.client.DeleteMessage(postCtx, &sqs.DeleteMessageInput{
		QueueUrl:      aws.String(c.queueURL),
		ReceiptHandle: m.ReceiptHandle,
	}); err != nil {
		// The posting is committed; the redelivery will be a no-op duplicate.
		log.Error("delete failed, message will be redelivered and ignored", "error", err)
	}
}
