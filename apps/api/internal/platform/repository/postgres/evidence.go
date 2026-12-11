package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
)

type EvidenceStore struct {
	pool *pgxpool.Pool
}

func NewEvidenceStore(pool *pgxpool.Pool) *EvidenceStore {
	return &EvidenceStore{pool: pool}
}

func (s *EvidenceStore) ReadClaimEvidence(ctx context.Context, claimID uuid.UUID) (evidence.ClaimEvidence, error) {
	if s.pool == nil {
		return evidence.ClaimEvidence{}, errors.New("evidence store requires a PostgreSQL pool")
	}

	var result evidence.ClaimEvidence
	var rawValue, normalizedValue, qualifiers, locator, rawData []byte
	var validFrom, validTo, snapshotAt *time.Time
	var claimKind, validFromPrecision, validToPrecision, temporalBasis string

	err := s.pool.QueryRow(ctx, `
		select
			c.id, c.kind, c.subject_source_record_id, c.object_source_record_id,
			c.predicate, c.raw_value, c.normalized_value, c.qualifiers,
			c.valid_from, c.valid_to, c.valid_from_precision, c.valid_to_precision,
			c.temporal_basis, c.snapshot_at, c.evidence_locator, c.evidence_excerpt,
			subject.id, sources.code, subject.record_type, subject.external_id,
			case when sources.code = 'icij' and subject.record_type = 'Officer'
				and subject.schema_version = 'icij-officer/1' then subject.raw_data end,
			run.id, run.schema_version, artifact.adapter_version, run.parser_version,
			run.mapping_version, run.normalization_version,
			artifact.id, artifact.kind, artifact.media_type, artifact.object_key,
			artifact.sha256, artifact.byte_size, artifact.source_uri,
			artifact.published_at, artifact.retrieved_at
		from claims c
		join source_records subject
			on subject.id = c.subject_source_record_id
		join processing_runs run
			on run.id = subject.processing_run_id
		join artifacts artifact
			on artifact.id = run.artifact_id
		join sources
			on sources.id = artifact.source_id
		where c.id = $1
	`, claimID).Scan(
		&result.Claim.ID, &claimKind, &result.Claim.SubjectSourceRecordID, &result.Claim.ObjectSourceRecordID,
		&result.Claim.Predicate, &rawValue, &normalizedValue, &qualifiers,
		&validFrom, &validTo, &validFromPrecision, &validToPrecision,
		&temporalBasis, &snapshotAt, &locator, &result.Excerpt,
		&result.SourceRecord.ID, &result.SourceRecord.SourceCode, &result.SourceRecord.RecordType, &result.SourceRecord.ExternalID,
		&rawData,
		&result.Processing.ID, &result.Processing.SchemaVersion, &result.Processing.AdapterVersion, &result.Processing.ParserVersion,
		&result.Processing.MappingVersion, &result.Processing.NormalizationVersion,
		&result.Artifact.ID, &result.Artifact.Kind, &result.Artifact.MediaType, &result.Artifact.ObjectKey,
		&result.Artifact.SHA256, &result.Artifact.ByteSize, &result.Artifact.SourceURI,
		&result.Artifact.PublishedAt, &result.Artifact.RetrievedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return evidence.ClaimEvidence{}, evidence.ErrClaimNotFound
	}
	if err != nil {
		return evidence.ClaimEvidence{}, fmt.Errorf("read claim evidence: %w", err)
	}

	result.Artifact.SourceURI = publicSourceURI(result.Artifact.SourceURI)
	result.Artifact.MediaType = safeArtifactMediaType(result.Artifact.MediaType)
	result.Claim.Kind = claimKind
	result.Claim.Temporal = evidence.Temporal{
		ValidFrom: validFrom, ValidTo: validTo,
		ValidFromPrecision: validFromPrecision, ValidToPrecision: validToPrecision,
		TemporalBasis: temporalBasis, SnapshotAt: snapshotAt,
	}
	if err := decodeEvidenceJSON(rawValue, &result.Claim.RawValue); err != nil {
		return evidence.ClaimEvidence{}, fmt.Errorf("decode claim raw value: %w", err)
	}
	if len(normalizedValue) > 0 {
		if err := decodeEvidenceJSON(normalizedValue, &result.Claim.NormalizedValue); err != nil {
			return evidence.ClaimEvidence{}, fmt.Errorf("decode claim normalized value: %w", err)
		}
	}
	if err := decodeEvidenceJSON(qualifiers, &result.Claim.Qualifiers); err != nil {
		return evidence.ClaimEvidence{}, fmt.Errorf("decode claim qualifiers: %w", err)
	}
	if err := decodeEvidenceJSON(locator, &result.Locator); err != nil {
		return evidence.ClaimEvidence{}, fmt.Errorf("decode claim evidence locator: %w", err)
	}
	if len(rawData) > 0 {
		if err := decodeEvidenceJSON(rawData, &result.SourceRecord.RawData); err != nil {
			return evidence.ClaimEvidence{}, fmt.Errorf("decode Officer row: %w", err)
		}
	}
	return result, nil
}

func (s *EvidenceStore) ReadArtifact(ctx context.Context, artifactID uuid.UUID) (evidence.Artifact, error) {
	if s.pool == nil {
		return evidence.Artifact{}, errors.New("evidence store requires a PostgreSQL pool")
	}

	var artifact evidence.Artifact
	err := s.pool.QueryRow(ctx, `
		select id, kind, media_type, object_key, sha256, byte_size,
		       source_uri, published_at, retrieved_at
		from artifacts
		where id = $1
	`, artifactID).Scan(
		&artifact.ID, &artifact.Kind, &artifact.MediaType, &artifact.ObjectKey,
		&artifact.SHA256, &artifact.ByteSize, &artifact.SourceURI,
		&artifact.PublishedAt, &artifact.RetrievedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return evidence.Artifact{}, evidence.ErrArtifactNotFound
	}
	if err != nil {
		return evidence.Artifact{}, fmt.Errorf("read evidence artifact: %w", err)
	}
	artifact.SourceURI = publicSourceURI(artifact.SourceURI)
	artifact.MediaType = safeArtifactMediaType(artifact.MediaType)
	return artifact, nil
}

func safeArtifactMediaType(value string) string {
	mediaType, _, err := mime.ParseMediaType(value)
	if err == nil && concreteMediaType(mediaType) && strings.IndexFunc(value, invalidHeaderCharacter) < 0 {
		return value
	}
	base, _, _ := strings.Cut(value, ";")
	if mediaType, _, err := mime.ParseMediaType(base); err == nil && concreteMediaType(mediaType) {
		return mediaType
	}
	return "application/octet-stream"
}

func concreteMediaType(value string) bool {
	return strings.Contains(value, "/") && !strings.Contains(value, "*")
}

func invalidHeaderCharacter(value rune) bool {
	return (value < ' ' && value != '\t') || value == '\x7f'
}

func publicSourceURI(value *string) *string {
	if value == nil {
		return nil
	}
	parsed, err := url.Parse(*value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil
	}
	if port := parsed.Port(); port != "" {
		if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 {
			return nil
		}
	}
	parsed.ForceQuery = false
	canonical := parsed.String()
	return &canonical
}

func decodeEvidenceJSON(raw []byte, target any) error {
	if len(raw) == 0 {
		return errors.New("missing JSON value")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return decoder.Decode(target)
}
