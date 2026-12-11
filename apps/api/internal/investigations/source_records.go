package investigations

import (
	"context"

	"github.com/google/uuid"
)

const SourceRecordPageSize = 20

type SourceRecordReader interface {
	ListSourceRecords(context.Context, uuid.UUID, string, *uuid.UUID) ([]SourceRecordSummary, error)
}

type SourceRecordSummary struct {
	ID                      uuid.UUID
	Type, Purpose           string
	Name, ExternalIDPreview *string
	EvidenceClaimID         *uuid.UUID
	ReviewID, EntityID      *uuid.UUID
}
