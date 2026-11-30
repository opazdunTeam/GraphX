package retries

import (
	"context"
	"testing"
	"time"

	"github.com/opazdunTeam/GraphX/apps/api/internal/orchestration"
)

type storeStub struct {
	retries []DueRetry
	started int
	skipJob string
}

func (s *storeStub) ListDueRetries(context.Context, time.Time, int) ([]DueRetry, error) {
	return s.retries, nil
}

func (s *storeStub) StartDueRetry(_ context.Context, jobID string, _ int, _ orchestration.OutboxMessage) error {
	if jobID == s.skipJob {
		return ErrRetryNoLongerDue
	}
	s.started++
	return nil
}

type factoryStub struct {
	calls int
}

func (f *factoryStub) PrepareRetry([]byte, int, string, time.Time) (orchestration.OutboxMessage, error) {
	f.calls++
	return testOutboxMessage{}, nil
}

type testOutboxMessage struct{}

func (testOutboxMessage) OutboxID() string        { return "message" }
func (testOutboxMessage) MessageType() string     { return "source.collect.requested.v1" }
func (testOutboxMessage) AggregateID() string     { return "job" }
func (testOutboxMessage) InvestigationID() string { return "investigation" }
func (testOutboxMessage) Operation() string       { return "search_subject" }
func (testOutboxMessage) AttemptNo() int          { return 2 }
func (testOutboxMessage) JSONPayload() string     { return "{}" }

func TestDispatchDueContinuesAfterSkippedRetry(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	store := &storeStub{
		retries: []DueRetry{
			{JobID: "job", AttemptNo: 1, PreviousResultMessageID: "failure", PreviousCommand: []byte("{}")},
			{JobID: "next-job", AttemptNo: 1, PreviousResultMessageID: "failure", PreviousCommand: []byte("{}")},
		},
		skipJob: "job",
	}
	factory := &factoryStub{}
	dispatcher, err := NewDispatcher(store, factory, 10)
	if err != nil {
		t.Fatal(err)
	}
	dispatched, err := dispatcher.DispatchDue(context.Background(), now)
	if err != nil {
		t.Fatalf("DispatchDue() error = %v", err)
	}
	if dispatched != 1 || store.started != 1 || factory.calls != 2 {
		t.Fatalf("DispatchDue() = %d, starts %d, factory calls %d", dispatched, store.started, factory.calls)
	}
}

func TestNewDispatcherRejectsInvalidDependencies(t *testing.T) {
	store := &storeStub{}
	factory := &factoryStub{}
	for _, test := range []struct {
		name      string
		store     Store
		factory   MessageFactory
		batchSize int
	}{
		{name: "nil store", factory: factory, batchSize: 1},
		{name: "nil factory", store: store, batchSize: 1},
		{name: "invalid batch", store: store, factory: factory},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewDispatcher(test.store, test.factory, test.batchSize); err == nil {
				t.Fatal("NewDispatcher() error = nil")
			}
		})
	}
}
