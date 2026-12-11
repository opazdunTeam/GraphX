package evidence

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

var ErrEntityNotFound = errors.New("entity not found")

type EntityReader interface {
	ReadEntity(context.Context, uuid.UUID) (EntityDetails, error)
}

type EntityDetails struct {
	ID                   uuid.UUID
	Type, DisplayName    string
	Status               string
	CreatedAt, UpdatedAt time.Time
	Names, Identifiers   json.RawMessage
	Attributes           []EntityAttribute
}

type EntityAttribute struct {
	ClaimID               uuid.UUID
	Predicate, SourceCode string
	Value                 json.RawMessage
	Temporal              Temporal
}
