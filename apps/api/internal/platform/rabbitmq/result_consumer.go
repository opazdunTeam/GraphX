package rabbitmq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/ingestion"
	amqp "github.com/rabbitmq/amqp091-go"
)

const (
	EventsExchange          = "events.topic"
	DeadLetterExchange      = "dead-letter.topic"
	CoreEventsQueue         = "core.events.q"
	CoreEventsDeadLetter    = "core.events.dlq"
	CoreEventsDeadLetterKey = "core.events.dlq"
	resultRetryDelay        = time.Second
	resultCloseTimeout      = time.Second
)

type SourceResultHandler interface {
	Handle(
		context.Context,
		ingestion.ResultDeliveryMetadata,
		[]byte,
	) (ingestion.ResultConsumerOutcome, error)
}

type SourceCodeLookup interface {
	SourceCode(context.Context, string) (string, error)
}

type SourceResultConsumer struct {
	url            string
	connectTimeout time.Duration
	prefetch       int
	handler        SourceResultHandler
	logger         *slog.Logger
	sourceLookup   SourceCodeLookup
}

func NewSourceResultConsumer(
	url string,
	connectTimeout time.Duration,
	prefetch int,
	handler SourceResultHandler,
	logger *slog.Logger,
	sourceLookup SourceCodeLookup,
) (*SourceResultConsumer, error) {
	if strings.TrimSpace(url) == "" {
		return nil, errors.New("RabbitMQ URL is required")
	}
	if connectTimeout <= 0 {
		return nil, errors.New("RabbitMQ connect timeout must be positive")
	}
	if prefetch < 1 || prefetch > 65535 {
		return nil, errors.New("RabbitMQ prefetch must be between 1 and 65535")
	}
	if handler == nil {
		return nil, errors.New("source result handler is required")
	}
	if logger == nil {
		return nil, errors.New("source result logger is required")
	}
	if sourceLookup == nil {
		return nil, errors.New("source result source lookup is required")
	}
	return &SourceResultConsumer{
		url:            url,
		connectTimeout: connectTimeout,
		prefetch:       prefetch,
		handler:        handler,
		logger:         logger,
		sourceLookup:   sourceLookup,
	}, nil
}

func (c *SourceResultConsumer) Run(ctx context.Context) error {
	setupCtx, cancelSetup := context.WithTimeout(ctx, c.connectTimeout)
	defer cancelSetup()
	var transport net.Conn
	var stopSetup func() bool
	defer func() {
		if stopSetup != nil {
			stopSetup()
			_ = transport.Close()
		}
	}()
	connection, err := amqp.DialConfig(c.url, amqp.Config{
		Heartbeat: 10 * time.Second,
		Locale:    "en_US",
		Dial: func(network, address string) (net.Conn, error) {
			dialer := net.Dialer{}
			opened, err := dialer.DialContext(setupCtx, network, address)
			if err != nil {
				return nil, err
			}
			transport = opened
			stopSetup = context.AfterFunc(setupCtx, func() { _ = opened.Close() })
			return opened, nil
		},
	})
	if err != nil {
		if setupCtx.Err() != nil {
			return setupCtx.Err()
		}
		return fmt.Errorf("connect to RabbitMQ: %w", err)
	}
	defer func() { _ = connection.CloseDeadline(time.Now().Add(resultCloseTimeout)) }()

	channel, err := connection.Channel()
	if err != nil {
		return fmt.Errorf("open RabbitMQ consumer channel: %w", err)
	}

	if err := channel.Qos(c.prefetch, 0, false); err != nil {
		return fmt.Errorf("set RabbitMQ source result prefetch: %w", err)
	}
	if err := channel.ExchangeDeclare(EventsExchange, amqp.ExchangeTopic, true, false, false, false, nil); err != nil {
		return fmt.Errorf("declare RabbitMQ events exchange: %w", err)
	}
	if err := channel.ExchangeDeclare(DeadLetterExchange, amqp.ExchangeTopic, true, false, false, false, nil); err != nil {
		return fmt.Errorf("declare RabbitMQ dead-letter exchange: %w", err)
	}
	if _, err := channel.QueueDeclare(CoreEventsDeadLetter, true, false, false, false, nil); err != nil {
		return fmt.Errorf("declare RabbitMQ core events dead-letter queue: %w", err)
	}
	if err := channel.QueueBind(CoreEventsDeadLetter, CoreEventsDeadLetterKey, DeadLetterExchange, false, nil); err != nil {
		return fmt.Errorf("bind RabbitMQ core events dead-letter queue: %w", err)
	}
	args := amqp.Table{
		"x-dead-letter-exchange":    DeadLetterExchange,
		"x-dead-letter-routing-key": CoreEventsDeadLetterKey,
	}
	if _, err := channel.QueueDeclare(CoreEventsQueue, true, false, false, false, args); err != nil {
		return fmt.Errorf("declare RabbitMQ core events queue: %w", err)
	}
	for _, routingKey := range []string{
		SourceCollectCompletedType,
		SourceCollectFailedType,
	} {
		if err := channel.QueueBind(CoreEventsQueue, routingKey, EventsExchange, false, nil); err != nil {
			return fmt.Errorf("bind RabbitMQ core events queue: %w", err)
		}
	}
	deliveries, err := channel.ConsumeWithContext(
		ctx, CoreEventsQueue, "graphx-source-result-consumer", false, false, false, false, nil,
	)
	if err != nil {
		return fmt.Errorf("start RabbitMQ source result consumer: %w", err)
	}
	stopSetup()
	if err := setupCtx.Err(); err != nil {
		return err
	}
	cancelSetup()
	stopOnCancel := context.AfterFunc(ctx, func() { _ = transport.Close() })
	defer stopOnCancel()

	for {
		select {
		case <-ctx.Done():
			return nil
		case delivery, ok := <-deliveries:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}
				return errors.New("RabbitMQ source result delivery channel closed")
			}
			if err := c.handleDelivery(ctx, delivery); err != nil {
				return err
			}
		}
	}
}

func (c *SourceResultConsumer) handleDelivery(ctx context.Context, delivery amqp.Delivery) error {
	outcome, err := c.handler.Handle(ctx, ingestion.ResultDeliveryMetadata{
		MessageID:  delivery.MessageId,
		Type:       delivery.Type,
		RoutingKey: delivery.RoutingKey,
	}, delivery.Body)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		permanent := ingestion.IsPermanentResultError(err)
		var fields []any
		if permanent {
			reasonCode := safeDiagnosticText(ingestion.PermanentResultErrorCode(err), 128)
			if reasonCode == "" {
				reasonCode = "invalid_source_result"
			}
			fields = append(fields, "error_code", reasonCode)
			fields = append(fields, c.diagnosticFields(ctx, delivery)...)
		} else {
			if id, parseErr := uuid.Parse(delivery.MessageId); parseErr == nil {
				fields = append(fields, "message_id", id.String())
			}
			timer := time.NewTimer(resultRetryDelay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return nil
			case <-timer.C:
			}
		}
		if nackErr := delivery.Nack(false, !permanent); nackErr != nil {
			return fmt.Errorf("reject RabbitMQ source result delivery: %w", nackErr)
		}
		if permanent {
			c.logger.Warn("source result rejected for dead-lettering", fields...)
		} else {
			c.logger.Error("source result processing failed and was requeued", fields...)
		}
		return nil
	}

	if err := delivery.Ack(false); err != nil {
		return fmt.Errorf("acknowledge RabbitMQ source result delivery: %w", err)
	}
	c.logger.Info(
		"source result committed",
		"message_id", outcome.MessageID,
		"investigation_id", outcome.CorrelationID,
		"job_id", outcome.JobID,
		"attempt_no", outcome.AttemptNo,
		"status", outcome.Status,
		"applied", outcome.Applied,
		"duplicate", outcome.Duplicate,
		"ignored_reason", outcome.IgnoredReason,
	)
	return nil
}

func (c *SourceResultConsumer) diagnosticFields(ctx context.Context, delivery amqp.Delivery) []any {
	messageType := "unknown"
	if isSourceResultType(delivery.Type) {
		messageType = delivery.Type
	}
	source := "unknown"
	attemptNo := 0
	jobID := ""
	messageID := ""
	if id, err := uuid.Parse(delivery.MessageId); err == nil {
		messageID = id.String()
	}
	var envelope struct {
		Type    string `json:"type"`
		Payload struct {
			JobID     string `json:"job_id"`
			AttemptNo int    `json:"attempt_no"`
		} `json:"payload"`
	}
	if len(delivery.Body) <= 1<<20 && json.Unmarshal(delivery.Body, &envelope) == nil {
		if isSourceResultType(envelope.Type) {
			messageType = envelope.Type
		}
		if id, err := uuid.Parse(envelope.Payload.JobID); err == nil {
			jobID = id.String()
			if envelope.Payload.AttemptNo > 0 {
				attemptNo = envelope.Payload.AttemptNo
			}
			if c.sourceLookup != nil {
				if code, err := c.sourceLookup.SourceCode(ctx, jobID); err == nil {
					if safe := safeDiagnosticText(code, 64); safe != "" {
						source = safe
					}
				}
			}
		}
	}
	fields := []any{
		"message_type", messageType,
		"source", source,
		"attempt_no", attemptNo,
		"dead_lettered_at", time.Now().UTC().Format(time.RFC3339Nano),
	}
	if jobID != "" {
		fields = append(fields, "job_id", jobID)
	}
	if messageID != "" {
		fields = append(fields, "message_id", messageID)
	}
	return fields
}

func isSourceResultType(value string) bool {
	return value == SourceCollectCompletedType || value == SourceCollectFailedType
}

func safeDiagnosticText(value string, maxLength int) string {
	if len(value) == 0 || len(value) > maxLength {
		return ""
	}
	for _, character := range value {
		if !((character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') ||
			character == '.' || character == '_' || character == '-') {
			return ""
		}
	}
	return value
}
