//go:build integration

package postgres

import (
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
	outcome, err := NewStore(pool).ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result)
	if err != nil || !outcome.Applied {
		t.Fatalf("ApplySourceResult() = %#v, error %v", outcome, err)
	}

	var claimID uuid.UUID
	if err := pool.QueryRow(ctx, `
		select c.id
		from claims c
		join source_records sr on sr.id = c.subject_source_record_id
		join processing_runs pr on pr.id = sr.processing_run_id
		where pr.source_job_result_id = $1
		limit 1
	`, result.ID).Scan(&claimID); err != nil {
		t.Fatalf("read claim id: %v", err)
	}

	store := NewEvidenceStore(pool)
	snapshot, err := store.ReadClaimEvidence(ctx, claimID)
	if err != nil {
		t.Fatalf("ReadClaimEvidence() error = %v", err)
	}
	if snapshot.Claim.ID != claimID ||
		snapshot.Claim.SubjectSourceRecordID != snapshot.SourceRecord.ID ||
		snapshot.SourceRecord.SourceCode == "" ||
		snapshot.Processing.ID == uuid.Nil ||
		snapshot.Artifact.ID == uuid.Nil ||
		snapshot.Artifact.ObjectKey == "" ||
		snapshot.Artifact.SHA256 == "" ||
		snapshot.Locator == nil {
		t.Fatalf("incomplete claim evidence = %#v", snapshot)
	}

	artifact, err := store.ReadArtifact(ctx, snapshot.Artifact.ID)
	if err != nil {
		t.Fatalf("ReadArtifact() error = %v", err)
	}
	if artifact.ObjectKey != snapshot.Artifact.ObjectKey ||
		artifact.SHA256 != snapshot.Artifact.SHA256 ||
		artifact.ByteSize != snapshot.Artifact.ByteSize {
		t.Fatalf("artifact metadata mismatch: evidence=%#v direct=%#v", snapshot.Artifact, artifact)
	}
}
