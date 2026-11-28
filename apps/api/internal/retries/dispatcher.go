package retries

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/opazdunTeam/GraphX/apps/api/internal/orchestration"
)

const DefaultBatchSize = 100

var ErrRetryNoLongerDue = errors.New("source job retry is no longer due")

type DueRetry struct {
	JobID                   string
	AttemptNo               int
	PreviousResultMessageID string
	PreviousCommand         []byte
}

type Store interface {
	ListDueRetries(context.Context, time.Time, int) ([]DueRetry, error)
	StartNewAttempt(context.Context, string, int, orchestration.OutboxMessage) error
}

type MessageFactory interface {
	PrepareRetry([]byte, int, string, time.Time) (orchestration.OutboxMessage, error)
}

type Dispatcher struct {
	store     Store
	factory   MessageFactory
	batchSize int
}

func NewDispatcher(store Store, factory MessageFactory, batchSize int) (*Dispatcher, error) {
	if store == nil {
		return nil, errors.New("retry store is required")
	}
	if factory == nil {
		return nil, errors.New("retry message factory is required")
	}
	if batchSize < 1 {
		return nil, errors.New("retry batch size must be positive")
	}
	return &Dispatcher{store: store, factory: factory, batchSize: batchSize}, nil
}

func (d *Dispatcher) DispatchDue(ctx context.Context, now time.Time) (int, error) {
	retries, err := d.store.ListDueRetries(ctx, now, d.batchSize)
	if err != nil {
		return 0, fmt.Errorf("list due source job retries: %w", err)
	}
	dispatched := 0
	for _, retry := range retries {
		message, err := d.factory.PrepareRetry(
			retry.PreviousCommand,
			retry.AttemptNo+1,
			retry.PreviousResultMessageID,
			now,
		)
		if err != nil {
			return dispatched, fmt.Errorf("prepare retry for source job %s: %w", retry.JobID, err)
		}
		if err := d.store.StartNewAttempt(ctx, retry.JobID, retry.AttemptNo+1, message); err != nil {
			if errors.Is(err, ErrRetryNoLongerDue) {
				continue
			}
			return dispatched, fmt.Errorf("start retry for source job %s: %w", retry.JobID, err)
		}
		dispatched++
	}
	return dispatched, nil
}
