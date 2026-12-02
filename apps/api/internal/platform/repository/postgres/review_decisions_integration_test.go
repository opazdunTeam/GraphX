//go:build integration

package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/generated"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/rabbitmq"
)

type failingEnrichmentFactory struct {
	err error
}

func (f failingEnrichmentFactory) PrepareEnrichment(
	investigations.EnrichmentCommand,
) (investigations.OutboxMessage, error) {
	return nil, f.err
}

func TestDecideReviewNoneOfAboveIsAtomicAndIdempotent(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := newReviewDecisionTestStore(t, pool)

	investigationID, jobID := uuid.NewString(), uuid.NewString()
	seedDecisionTestInvestigation(t, ctx, pool, investigationID, "Review decision")
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	result := testSourceResultCommand(jobID, investigationID, 1, uuid.NewString())
	if _, err := store.ApplySourceResult(ctx, "review-decision-test", result); err != nil {
		t.Fatalf("ApplySourceResult() error = %v", err)
	}

	var reviewID string
	if err := pool.QueryRow(ctx, `
		select review.id
		from match_reviews review
		join source_records record on record.id = review.source_record_id
		join processing_runs run on run.id = record.processing_run_id
		where run.source_job_result_id = $1
	`, result.ID).Scan(&reviewID); err != nil {
		t.Fatalf("read generated review: %v", err)
	}
	command := investigations.ReviewDecisionCommand{
		ReviewID:        reviewID,
		IdempotencyKey:  uuid.NewString(),
		RequestHash:     strings.Repeat("a", 64),
		ExpectedVersion: 1,
		Decision:        "none_of_above",
	}
	body, err := store.DecideReview(ctx, command)
	if err != nil {
		t.Fatalf("DecideReview() error = %v", err)
	}
	var contractResponse generated.ReviewDecisionResult
	if err := json.Unmarshal(body, &contractResponse); err != nil {
		t.Fatalf("decode OpenAPI decision response: %v", err)
	}
	replayed, err := store.DecideReview(ctx, command)
	if err != nil || !bytes.Equal(body, replayed) {
		t.Fatalf("idempotent replay differs: error %v, first %s, replay %s", err, body, replayed)
	}
	var response struct {
		Review struct {
			ID          string `json:"id"`
			Status      string `json:"status"`
			LockVersion int64  `json:"lock_version"`
			Decision    struct {
				Decision string `json:"decision"`
			} `json:"decision"`
		} `json:"review"`
		ResolvedEntityID    string `json:"resolved_entity_id"`
		EnrichmentScheduled bool   `json:"enrichment_scheduled"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.Review.ID != reviewID || response.Review.Status != "decided" ||
		response.Review.LockVersion != 2 || response.Review.Decision.Decision != "none_of_above" ||
		response.ResolvedEntityID == "" || !response.EnrichmentScheduled {
		t.Fatalf("unexpected decision response: %#v", response)
	}

	var decisionCount, activeLinks, names, enrichmentJobs, outbox int
	var membershipReason, investigationStage string
	if err := pool.QueryRow(ctx, `
		select
			(select count(*) from match_decisions where match_review_id = $1),
			(select count(*) from entity_records where source_record_id = $2 and active),
			(select count(*) from entity_names where entity_id = $3 and active),
			(select count(*) from source_jobs where investigation_id = $4 and purpose = 'enrichment'),
			(select count(*) from outbox_messages message
			 join source_jobs job on job.id = message.aggregate_id
			 where job.investigation_id = $4 and job.purpose = 'enrichment'),
			(select inclusion_reason from investigation_entities
			 where investigation_id = $4 and entity_id = $3),
			(select stage from investigations where id = $4)
	`, reviewID, mustSourceRecordID(t, ctx, pool, reviewID), response.ResolvedEntityID, investigationID).
		Scan(&decisionCount, &activeLinks, &names, &enrichmentJobs, &outbox, &membershipReason, &investigationStage); err != nil {
		t.Fatalf("read committed decision state: %v", err)
	}
	if decisionCount != 1 || activeLinks != 1 || names != 1 ||
		enrichmentJobs != 1 || outbox != 1 || membershipReason != "root" ||
		investigationStage != "enrichment" {
		t.Fatalf("decision state decisions=%d links=%d names=%d jobs=%d outbox=%d membership=%q stage=%q",
			decisionCount, activeLinks, names, enrichmentJobs, outbox, membershipReason, investigationStage)
	}

	stale := command
	stale.IdempotencyKey = uuid.NewString()
	stale.RequestHash = strings.Repeat("b", 64)
	if _, err := store.DecideReview(ctx, stale); err != investigations.ErrReviewVersionStale {
		t.Fatalf("stale decision error = %v, want %v", err, investigations.ErrReviewVersionStale)
	}
}

func TestDecideReviewRollsBackWhenEnrichmentCannotBePrepared(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := newReviewDecisionTestStore(t, pool)

	investigationID, jobID := uuid.NewString(), uuid.NewString()
	seedDecisionTestInvestigation(t, ctx, pool, investigationID, "Decision rollback")
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	result := testSourceResultCommand(jobID, investigationID, 1, uuid.NewString())
	if _, err := store.ApplySourceResult(ctx, "review-decision-rollback-test", result); err != nil {
		t.Fatalf("ApplySourceResult() error = %v", err)
	}

	var reviewID string
	if err := pool.QueryRow(ctx, `
		select review.id
		from match_reviews review
		join source_records record on record.id = review.source_record_id
		join processing_runs run on run.id = record.processing_run_id
		where run.source_job_result_id = $1
	`, result.ID).Scan(&reviewID); err != nil {
		t.Fatalf("read generated review: %v", err)
	}
	var entitiesBefore int
	if err := pool.QueryRow(ctx, `select count(*) from entities`).Scan(&entitiesBefore); err != nil {
		t.Fatal(err)
	}
	command := investigations.ReviewDecisionCommand{
		ReviewID:        reviewID,
		IdempotencyKey:  uuid.NewString(),
		RequestHash:     strings.Repeat("d", 64),
		ExpectedVersion: 1,
		Decision:        "none_of_above",
	}
	store.WithEnrichmentFactory(failingEnrichmentFactory{err: errors.New("schema validation failed")})
	if _, err := store.DecideReview(ctx, command); err == nil {
		t.Fatal("DecideReview() succeeded when enrichment command preparation failed")
	}

	var decisions, links, memberships, idempotencyKeys, entitiesAfter int
	var reviewStatus string
	if err := pool.QueryRow(ctx, `
		select
			(select count(*) from match_decisions where match_review_id = $1),
			(select count(*) from entity_records where source_record_id = $2),
			(select count(*) from investigation_entities where investigation_id = $3),
			(select count(*) from api_idempotency_keys where scope = $4 and idempotency_key = $5),
			(select count(*) from entities),
			(select status from match_reviews where id = $1)
	`, reviewID, mustSourceRecordID(t, ctx, pool, reviewID), investigationID,
		reviewDecisionIdempotencyScope(reviewID), command.IdempotencyKey).
		Scan(&decisions, &links, &memberships, &idempotencyKeys, &entitiesAfter, &reviewStatus); err != nil {
		t.Fatalf("read state after rollback: %v", err)
	}
	if decisions != 0 || links != 0 || memberships != 0 || idempotencyKeys != 0 ||
		entitiesAfter != entitiesBefore || reviewStatus != "open" {
		t.Fatalf("partial decision persisted: decisions=%d links=%d memberships=%d idempotency=%d entities=%d/%d review=%q",
			decisions, links, memberships, idempotencyKeys, entitiesBefore, entitiesAfter, reviewStatus)
	}
}

func TestDecideReviewSelectCandidateLinksExistingEntity(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := newReviewDecisionTestStore(t, pool)
	entityID := seedMatchableEntity(t, ctx, pool, store, "decision-select-candidate", "Candidate Person", "registry", "seed-id")

	investigationID, jobID := uuid.NewString(), uuid.NewString()
	seedDecisionTestInvestigation(t, ctx, pool, investigationID, "Select review candidate")
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	result := testSourceResultWithNameAndIdentifier(jobID, investigationID, "Candidate Person", "", "")
	if _, err := store.ApplySourceResult(ctx, "review-select-test", result); err != nil {
		t.Fatalf("ApplySourceResult() error = %v", err)
	}

	var reviewID, candidateID string
	if err := pool.QueryRow(ctx, `
		select review.id, candidate.id
		from match_reviews review
		join source_records record on record.id = review.source_record_id
		join processing_runs run on run.id = record.processing_run_id
		join match_candidates candidate on candidate.match_review_id = review.id
		where run.source_job_result_id = $1 and candidate.entity_id = $2
	`, result.ID, entityID).Scan(&reviewID, &candidateID); err != nil {
		t.Fatalf("read review candidate: %v", err)
	}
	body, err := store.DecideReview(ctx, investigations.ReviewDecisionCommand{
		ReviewID:        reviewID,
		IdempotencyKey:  uuid.NewString(),
		RequestHash:     strings.Repeat("c", 64),
		ExpectedVersion: 1,
		Decision:        "select_candidate",
		CandidateID:     &candidateID,
	})
	if err != nil {
		t.Fatalf("DecideReview() error = %v", err)
	}
	var response struct {
		ResolvedEntityID string `json:"resolved_entity_id"`
		Review           struct {
			Status string `json:"status"`
		} `json:"review"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	if response.ResolvedEntityID != entityID || response.Review.Status != "decided" {
		t.Fatalf("decision response = %#v", response)
	}
	var linkMethod string
	if err := pool.QueryRow(ctx, `
		select link_method from entity_records
		where source_record_id = $1 and active
	`, mustSourceRecordID(t, ctx, pool, reviewID)).Scan(&linkMethod); err != nil {
		t.Fatal(err)
	}
	if linkMethod != "manual" {
		t.Fatalf("link method = %q, want manual", linkMethod)
	}
}

func newReviewDecisionTestStore(t *testing.T, pool *pgxpool.Pool) *Store {
	t.Helper()
	registry, err := rabbitmq.NewSchemaRegistry(filepath.Join("..", "..", "..", "..", "..", "..", "contracts", "schemas"))
	if err != nil {
		t.Fatal(err)
	}
	factory, err := rabbitmq.NewSourceCollectOutboxFactory(registry)
	if err != nil {
		t.Fatal(err)
	}
	return NewStore(pool).WithEnrichmentFactory(factory)
}

func seedDecisionTestInvestigation(t *testing.T, ctx context.Context, db DBTX, investigationID, name string) {
	t.Helper()
	if _, err := db.Exec(ctx, `
		insert into investigations (id, subject_type, subject_query, status, stage, limits)
		values ($1, 'person', jsonb_build_object('name', $2::text),
			'created', 'subject_discovery', '{"entity_limit":50}'::jsonb)
	`, investigationID, name); err != nil {
		t.Fatalf("insert decision test investigation: %v", err)
	}
	if _, err := db.Exec(ctx, `
		update investigations set status = 'running' where id = $1
	`, investigationID); err != nil {
		t.Fatalf("start decision test investigation: %v", err)
	}
}

func mustSourceRecordID(t *testing.T, ctx context.Context, db DBTX, reviewID string) string {
	t.Helper()
	var recordID string
	if err := db.QueryRow(ctx, `select source_record_id::text from match_reviews where id = $1`, reviewID).
		Scan(&recordID); err != nil {
		t.Fatal(err)
	}
	return recordID
}
