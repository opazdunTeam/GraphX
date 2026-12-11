package evidence

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

var (
	ErrClaimNotFound       = errors.New("claim evidence not found")
	ErrArtifactNotFound    = errors.New("artifact not found")
	ErrArtifactCorrupt     = errors.New("artifact content does not match its registered metadata")
	ErrArtifactUnavailable = errors.New("artifact content is unavailable")
	ErrArtifactBusy        = errors.New("artifact download capacity exhausted")
	ErrArtifactTooLarge    = errors.New("artifact exceeds configured download size limit")
)

type Reader interface {
	ReadClaimEvidence(context.Context, uuid.UUID) (ClaimEvidence, error)
	ReadArtifact(context.Context, uuid.UUID) (Artifact, error)
}

type ClaimEvidence struct {
	Claim        Claim
	SourceRecord SourceRecord
	Processing   Processing
	Artifact     Artifact
	Locator      map[string]any
	Excerpt      *string
}

type Claim struct {
	ID                    uuid.UUID
	Kind                  string
	SubjectSourceRecordID uuid.UUID
	ObjectSourceRecordID  *uuid.UUID
	Predicate             string
	RawValue              any
	NormalizedValue       any
	Qualifiers            map[string]any
	Temporal              Temporal
}

type SourceRecord struct {
	ID         uuid.UUID
	SourceCode string
	RecordType string
	ExternalID *string
	RawData    *map[string]any
}

type Processing struct {
	ID                   uuid.UUID
	SchemaVersion        string
	AdapterVersion       string
	ParserVersion        string
	MappingVersion       string
	NormalizationVersion string
}

type Artifact struct {
	ID          uuid.UUID
	Kind        string
	MediaType   string
	ObjectKey   string
	SHA256      string
	ByteSize    int64
	SourceURI   *string
	PublishedAt *time.Time
	RetrievedAt time.Time
}

type Temporal struct {
	ValidFrom          *time.Time
	ValidTo            *time.Time
	ValidFromPrecision string
	ValidToPrecision   string
	TemporalBasis      string
	SnapshotAt         *time.Time
}
