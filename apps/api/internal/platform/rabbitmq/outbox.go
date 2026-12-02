package rabbitmq

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/contractjson"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/orchestration"
	"github.com/opazdunTeam/GraphX/apps/api/internal/retries"
)

type SourceCollectRequestedIdentity struct {
	MessageID       string
	JobID           string
	InvestigationID string
	AttemptNo       int
}

type PreparedOutboxMessage struct {
	id              string
	messageType     string
	aggregateID     string
	investigationID string
	operation       string
	attemptNo       int
	payloadJSON     string
}

var _ orchestration.OutboxMessage = PreparedOutboxMessage{}

func (m PreparedOutboxMessage) OutboxID() string        { return m.id }
func (m PreparedOutboxMessage) MessageType() string     { return m.messageType }
func (m PreparedOutboxMessage) AggregateID() string     { return m.aggregateID }
func (m PreparedOutboxMessage) InvestigationID() string { return m.investigationID }
func (m PreparedOutboxMessage) Operation() string       { return m.operation }
func (m PreparedOutboxMessage) AttemptNo() int          { return m.attemptNo }
func (m PreparedOutboxMessage) JSONPayload() string     { return m.payloadJSON }

type SourceCollectOutboxFactory struct {
	registry *SchemaRegistry
}

var _ investigations.OutboxFactory = (*SourceCollectOutboxFactory)(nil)
var _ investigations.EnrichmentFactory = (*SourceCollectOutboxFactory)(nil)
var _ investigations.OutboxMessage = PreparedOutboxMessage{}
var _ retries.MessageFactory = (*SourceCollectOutboxFactory)(nil)

func NewSourceCollectOutboxFactory(registry *SchemaRegistry) (*SourceCollectOutboxFactory, error) {
	if registry == nil {
		return nil, errors.New("RabbitMQ schema registry is required")
	}
	return &SourceCollectOutboxFactory{registry: registry}, nil
}

func (f *SourceCollectOutboxFactory) PrepareSourceCollect(
	investigationID, jobID, outboxID, sourceCode string,
	command investigations.CreateCommand,
	now time.Time,
) (investigations.OutboxMessage, error) {
	query := SourceQuery{
		Type:        command.Subject.Type,
		Identifiers: command.Subject.Identifiers,
	}
	if command.Subject.Name != nil {
		query.Name = command.Subject.Name
	}
	envelope := Envelope[SourceCollectRequestedPayload]{
		MessageID:     outboxID,
		Type:          SourceCollectRequestedType,
		SchemaVersion: 1,
		OccurredAt:    now,
		CorrelationID: investigationID,
		CausationID:   nil,
		Producer:      "graphx-api",
		RootCommandID: outboxID,
		Payload: SourceCollectRequestedPayload{
			JobID:           jobID,
			AttemptNo:       1,
			InvestigationID: investigationID,
			Source:          sourceCode,
			Operation:       SourceSearchSubjectOperation,
			Purpose:         "subject_discovery",
			Query:           query,
			Limits: CollectLimits{
				MaxRecords:     command.Limits.EntityLimit,
				MaxBytes:       1 << 20,
				TimeoutSeconds: 30,
			},
			Deadline: now.Add(30 * time.Second),
		},
	}
	return PrepareSourceCollectRequestedMessage(
		f.registry,
		envelope,
		SourceCollectRequestedIdentity{
			MessageID:       outboxID,
			JobID:           jobID,
			InvestigationID: investigationID,
			AttemptNo:       1,
		},
	)
}

func (f *SourceCollectOutboxFactory) PrepareEnrichment(
	command investigations.EnrichmentCommand,
) (investigations.OutboxMessage, error) {
	if f == nil || f.registry == nil {
		return nil, errors.New("RabbitMQ schema registry is required")
	}
	if command.Subject.Type != "person" && command.Subject.Type != "organization" {
		return nil, errors.New("enrichment subject type must be person or organization")
	}
	if command.Limits.EntityLimit < 1 {
		return nil, errors.New("enrichment record limit must be positive")
	}
	if _, err := uuid.Parse(command.CausationID); err != nil {
		return nil, errors.New("enrichment causation_id must be a UUID")
	}
	if _, err := uuid.Parse(command.RootCommandID); err != nil {
		return nil, errors.New("enrichment root_command_id must be a UUID")
	}

	query := SourceQuery{
		Type:        command.Subject.Type,
		Identifiers: command.Subject.Identifiers,
	}
	if command.Subject.Name != nil {
		query.Name = command.Subject.Name
	}
	causationID := command.CausationID
	envelope := Envelope[SourceCollectRequestedPayload]{
		MessageID:     command.OutboxID,
		Type:          SourceCollectRequestedType,
		SchemaVersion: 1,
		OccurredAt:    command.Now,
		CorrelationID: command.InvestigationID,
		CausationID:   &causationID,
		Producer:      "graphx-api",
		RootCommandID: command.RootCommandID,
		Payload: SourceCollectRequestedPayload{
			JobID:           command.JobID,
			AttemptNo:       1,
			InvestigationID: command.InvestigationID,
			Source:          command.SourceCode,
			Operation:       SourceSearchSubjectOperation,
			Purpose:         "enrichment",
			Query:           query,
			Limits: CollectLimits{
				MaxRecords:     command.Limits.EntityLimit,
				MaxBytes:       1 << 20,
				TimeoutSeconds: 30,
			},
			Deadline: command.Now.Add(30 * time.Second),
		},
	}
	return PrepareSourceCollectRequestedMessage(
		f.registry,
		envelope,
		SourceCollectRequestedIdentity{
			MessageID:       command.OutboxID,
			JobID:           command.JobID,
			InvestigationID: command.InvestigationID,
			AttemptNo:       1,
		},
	)
}

func (f *SourceCollectOutboxFactory) PrepareRetry(
	previousCommand []byte,
	attemptNo int,
	causationID string,
	now time.Time,
) (orchestration.OutboxMessage, error) {
	validated, err := f.registry.ValidateMessage(previousCommand)
	if err != nil {
		return nil, fmt.Errorf("validate previous retry command: %w", err)
	}
	if validated.Type != SourceCollectRequestedType {
		return nil, &UnexpectedMessageTypeError{Expected: SourceCollectRequestedType, Actual: validated.Type}
	}
	canonical, err := contractjson.Canonicalize(validated.Raw)
	if err != nil {
		return nil, fmt.Errorf("normalize previous retry command: %w", err)
	}
	var wire struct {
		Envelope[SourceCollectRequestedPayload]
		OccurredAt json.RawMessage `json:"occurred_at"`
		Payload    struct {
			SourceCollectRequestedPayload
			Deadline json.RawMessage `json:"deadline"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(canonical, &wire); err != nil {
		return nil, fmt.Errorf("decode previous retry command: %w", err)
	}
	previous := wire.Envelope
	previous.Payload = wire.Payload.SourceCollectRequestedPayload
	if attemptNo < 2 || attemptNo-1 != previous.Payload.AttemptNo {
		return nil, errors.New("retry attempt number must increment the previous command by one")
	}
	if _, err := uuid.Parse(causationID); err != nil {
		return nil, errors.New("retry causation_id must be a UUID")
	}
	messageID := uuid.NewString()
	previous.Payload.AttemptNo = attemptNo
	previous.Payload.Deadline = time.Unix(
		now.Unix()+int64(previous.Payload.Limits.TimeoutSeconds), int64(now.Nanosecond()),
	).UTC()
	previous.MessageID = messageID
	previous.OccurredAt = now
	previous.CausationID = &causationID
	return PrepareSourceCollectRequestedMessage(
		f.registry,
		previous,
		SourceCollectRequestedIdentity{
			MessageID:       messageID,
			JobID:           previous.Payload.JobID,
			InvestigationID: previous.Payload.InvestigationID,
			AttemptNo:       attemptNo,
		},
	)
}

func PrepareSourceCollectRequestedMessage(
	registry *SchemaRegistry,
	envelope Envelope[SourceCollectRequestedPayload],
	expected SourceCollectRequestedIdentity,
) (PreparedOutboxMessage, error) {
	if registry == nil {
		return PreparedOutboxMessage{}, errors.New("schema registry is required")
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		return PreparedOutboxMessage{}, fmt.Errorf("serialize source collect request: %w", err)
	}
	validated, err := registry.ValidateMessage(raw)
	if err != nil {
		return PreparedOutboxMessage{}, fmt.Errorf("validate source collect request: %w", err)
	}
	decoded, err := Decode[SourceCollectRequestedPayload](validated, SourceCollectRequestedType)
	if err != nil {
		return PreparedOutboxMessage{}, fmt.Errorf("decode validated source collect request: %w", err)
	}
	if decoded.MessageID != expected.MessageID {
		return PreparedOutboxMessage{}, fmt.Errorf(
			"message_id %q does not match expected %q",
			decoded.MessageID, expected.MessageID,
		)
	}
	if decoded.Payload.JobID != expected.JobID {
		return PreparedOutboxMessage{}, fmt.Errorf(
			"payload job_id %q does not match expected %q",
			decoded.Payload.JobID, expected.JobID,
		)
	}
	if !strings.EqualFold(decoded.Payload.InvestigationID, expected.InvestigationID) ||
		!strings.EqualFold(decoded.CorrelationID, expected.InvestigationID) {
		return PreparedOutboxMessage{}, errors.New("source collect request investigation identity mismatch")
	}
	if decoded.Payload.AttemptNo != expected.AttemptNo {
		return PreparedOutboxMessage{}, fmt.Errorf(
			"payload attempt_no %d does not match expected %d",
			decoded.Payload.AttemptNo, expected.AttemptNo,
		)
	}
	return PreparedOutboxMessage{
		id:              decoded.MessageID,
		messageType:     validated.Type,
		aggregateID:     decoded.Payload.JobID,
		investigationID: decoded.Payload.InvestigationID,
		operation:       decoded.Payload.Operation,
		attemptNo:       decoded.Payload.AttemptNo,
		payloadJSON:     string(validated.Raw),
	}, nil
}
