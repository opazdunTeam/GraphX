package investigations

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

const SourceRecordPageSize = 20

var ErrOfficerTypeConflict = errors.New("Officer type confirmation conflicts with current state")

type OfficerTypeConfirmer interface {
	ConfirmOfficerType(context.Context, uuid.UUID, uuid.UUID, OfficerTypeConfirmation) error
}

type OfficerTypeConfirmation struct {
	EntityType string
	Reason     *string
	ClaimID    *uuid.UUID
	URL        *string
}

type SourceRecordReader interface {
	ListSourceRecords(context.Context, uuid.UUID, string, *uuid.UUID) ([]SourceRecordSummary, error)
}

type SourceRecordSummary struct {
	ID                      uuid.UUID
	Type, Purpose           string
	Name, ExternalIDPreview *string
	EvidenceClaimID         *uuid.UUID
	ConfirmedOfficerType    *string
	SourceActive            *bool
	ReviewID, EntityID      *uuid.UUID
}
