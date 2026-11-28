//go:build integration

package postgres

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/ingestion"
)

func TestEvidenceStoreReadsClaimProvenance(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(pool.Close)

	investigationID := uuid.NewString()
	jobID := uuid.NewString()
	seedRunningInvestigation(t, ctx, pool, investigationID, "Evidence provenance")
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, "evidence-job")

	result := testSourceResultCommand(jobID, investigationID, 1, uuid.NewString())
	result.Artifacts[0].MediaType = "text/csv; broken"
	result.Artifacts[0].SourceURI = "https://example.test/source/legacy name?"
	objectArtifact := result.Artifacts[0]
	objectArtifact.LocalRef = "object"
	objectArtifact.ObjectKey = "artifacts/v1/" + jobID + "/1/b2JqZWN0"
	objectArtifact.MediaType = "application/json"
	result.Artifacts = append(result.Artifacts, objectArtifact)
	objectRun := result.ProcessingRuns[0]
	objectRun.ArtifactLocalRef = objectArtifact.LocalRef
	objectRun.SchemaVersion = "organization/1"
	objectRecord := objectRun.Records[0]
	objectRecord.LocalRef += ":object"
	objectRecord.RecordType = "organization"
	objectRecord.SchemaVersion = objectRun.SchemaVersion
	objectRecord.ArtifactLocalRef = objectArtifact.LocalRef
	objectRun.Records = []ingestion.SourceRecord{objectRecord}
	result.ProcessingRuns = append(result.ProcessingRuns, objectRun)
	run := result.ProcessingRuns[0]
	claim := &result.Claims[0]
	claim.ClaimKind = "relationship"
	claim.ObjectLocalRef = &objectRecord.LocalRef
	claim.RawValue = json.Number("0.1234567890123456789")
	claim.EvidenceLocator = map[string]any{"csv_row": 2}
	from := "2025-03-01"
	claim.ValidFrom = &from
	claim.ValidFromPrecision = "month"
	claim.TemporalBasis = "explicit"
	outcome, err := NewStore(pool).ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result)
	if err != nil || !outcome.Applied {
		t.Fatalf("ApplySourceResult() = %#v, error %v", outcome, err)
	}

	var claimID, objectID, subjectRunID uuid.UUID
	if err := pool.QueryRow(ctx, `
		select c.id, object.id, sr.processing_run_id
		from claims c
		join source_records sr on sr.id = c.subject_source_record_id
		join source_records object on object.id = c.object_source_record_id
		join processing_runs pr on pr.id = sr.processing_run_id
		where pr.source_job_result_id = $1 and object.local_ref = $2
	`, result.ID, objectRecord.LocalRef).Scan(&claimID, &objectID, &subjectRunID); err != nil {
		t.Fatalf("read claim id: %v", err)
	}

	store := NewEvidenceStore(pool)
	snapshot, err := store.ReadClaimEvidence(ctx, claimID)
	if err != nil {
		t.Fatalf("ReadClaimEvidence() error = %v", err)
	}
	if snapshot.Claim.ID != claimID ||
		snapshot.Claim.SubjectSourceRecordID != snapshot.SourceRecord.ID ||
		snapshot.Claim.ObjectSourceRecordID == nil || *snapshot.Claim.ObjectSourceRecordID != objectID ||
		snapshot.Claim.RawValue != claim.RawValue ||
		snapshot.Claim.NormalizedValue != claim.NormalizedValue ||
		snapshot.Claim.Temporal.ValidFrom == nil || snapshot.Claim.Temporal.ValidFrom.Format("2006-01-02") != from ||
		snapshot.Claim.Temporal.ValidFromPrecision != "month" || snapshot.Claim.Temporal.TemporalBasis != "explicit" ||
		snapshot.SourceRecord.SourceCode != "fixture" ||
		snapshot.Processing.ID != subjectRunID ||
		snapshot.Processing.AdapterVersion != result.AdapterVersion ||
		snapshot.Processing.SchemaVersion != run.SchemaVersion ||
		snapshot.Processing.ParserVersion != run.ParserVersion ||
		snapshot.Processing.MappingVersion != run.MappingVersion ||
		snapshot.Processing.NormalizationVersion != run.NormalizationVersion ||
		snapshot.Artifact.ID == uuid.Nil ||
		snapshot.Artifact.MediaType != "text/csv" ||
		snapshot.Artifact.SourceURI == nil || *snapshot.Artifact.SourceURI != "https://example.test/source/legacy%20name" ||
		snapshot.Artifact.ObjectKey != result.Artifacts[0].ObjectKey ||
		snapshot.Artifact.SHA256 != result.Artifacts[0].SHA256 ||
		snapshot.Locator["csv_row"] != json.Number("2") {
		t.Fatalf("incomplete claim evidence = %#v", snapshot)
	}

	artifact, err := store.ReadArtifact(ctx, snapshot.Artifact.ID)
	if err != nil {
		t.Fatalf("ReadArtifact() error = %v", err)
	}
	if artifact.ObjectKey != snapshot.Artifact.ObjectKey ||
		artifact.MediaType != snapshot.Artifact.MediaType ||
		artifact.SHA256 != snapshot.Artifact.SHA256 ||
		artifact.ByteSize != snapshot.Artifact.ByteSize {
		t.Fatalf("artifact metadata mismatch: evidence=%#v direct=%#v", snapshot.Artifact, artifact)
	}
}
