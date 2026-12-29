//go:build integration

package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/ingestion"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
)

func TestPersonEvidenceCopiesFollowIndependentDecisions(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := newReviewDecisionTestStore(t, pool)
	for _, source := range []string{"kase", "icij"} {
		t.Run(source, func(t *testing.T) {
			material := "https://example.test/" + uuid.NewString()
			createReview := func() string { return seedPersonEvidenceCopy(t, ctx, store, source, material) }
			readReview := func(id string) (int64, string, string) {
				t.Helper()
				var version int64
				var status, entityID string
				if err := pool.QueryRow(ctx, `
					select review.lock_version, review.status, coalesce(link.entity_id::text, '')
					from match_reviews review left join entity_records link
						on link.source_record_id = review.source_record_id and link.active
					where review.id = $1
				`, id).Scan(&version, &status, &entityID); err != nil {
					t.Fatal(err)
				}
				return version, status, entityID
			}
			command := func(id, decision string, version int64) investigations.ReviewDecisionCommand {
				return investigations.ReviewDecisionCommand{ReviewID: id, Decision: decision,
					ExpectedVersion: version, IdempotencyKey: uuid.NewString(), RequestHash: strings.Repeat("a", 64)}
			}
			first, second := createReview(), createReview()
			outcomes := decideReviewConcurrently(ctx, store, command(first, "none_of_above", 1), command(second, "none_of_above", 1))
			one, two := <-outcomes, <-outcomes
			if one.err != nil {
				one, two = two, one
			}
			if one.err != nil || !errors.Is(two.err, investigations.ErrReviewVersionStale) {
				t.Fatalf("expected one creation and one candidate refresh, got %v and %v", one.err, two.err)
			}
			_, state, _ := readReview(first)
			if state != "decided" {
				first, second = second, first
			}
			_, _, entity := readReview(first)
			version, state, duplicate := readReview(second)
			if state != "open" || duplicate != "" || version <= 1 || entity == "" {
				t.Fatalf("second review was not refreshed: %s %s %d", state, duplicate, version)
			}
			confirm := func(id string) {
				t.Helper()
				var candidateID string
				if err := pool.QueryRow(ctx, `
					select candidate.id::text from match_candidates candidate join match_reviews review
						on review.id = candidate.match_review_id and review.candidate_set_version = candidate.candidate_set_version
					where review.id = $1 and candidate.entity_id = $2
				`, id, entity).Scan(&candidateID); err != nil {
					t.Fatal(err)
				}
				version, _, _ := readReview(id)
				selectCandidate := command(id, "select_candidate", version)
				selectCandidate.CandidateID = &candidateID
				if _, err := store.DecideReview(ctx, selectCandidate); err != nil {
					t.Fatal(err)
				}
			}
			confirm(second)
			automatic, reopened := createReview(), createReview()
			for _, id := range []string{automatic, reopened} {
				if _, state, linked := readReview(id); state != "decided" || linked != entity {
					t.Fatalf("copy did not inherit the one confirmed entity: %s %s", state, linked)
				}
			}
			if _, err := pool.Exec(ctx, `
				update investigations set status = 'completed', stage = 'completed', completed_at = now()
				where id = (
					select job.investigation_id from match_reviews review
					join source_records record on record.id = review.source_record_id
					join processing_runs run on run.id = record.processing_run_id
					join source_job_results result on result.id = run.source_job_result_id
					join source_jobs job on job.id = result.source_job_id
					where review.id = $1
				)
			`, automatic); err != nil {
				t.Fatal(err)
			}
			revert := func(id string) {
				t.Helper()
				version, _, _ := readReview(id)
				change := command(id, "revert", version)
				reason := "Correct matching decision"
				change.Reason = &reason
				if _, err := store.DecideReview(ctx, change); err != nil {
					t.Fatal(err)
				}
			}
			multipleLocators := seedPersonEvidenceCopy(t, ctx, store, source, material, 4, 5)
			revert(multipleLocators)
			confirm(multipleLocators)
			secondaryLocator := seedPersonEvidenceCopy(t, ctx, store, source, material, 5)
			if _, state, linked := readReview(secondaryLocator); state != "decided" || linked != entity {
				t.Fatalf("copy did not inherit the decision for its locator: %s %s", state, linked)
			}
			revert(multipleLocators)
			if _, state, linked := readReview(secondaryLocator); state != "open" || linked != "" {
				t.Fatalf("copy was incorrectly supported by another locator: %s %s", state, linked)
			}
			revert(reopened)
			revert(first)
			if _, state, linked := readReview(automatic); state != "decided" || linked != entity {
				t.Fatalf("copy with an independent decision was revoked: %s %s", state, linked)
			}
			revert(second)
			for _, id := range []string{automatic, reopened, createReview()} {
				if _, state, linked := readReview(id); state != "open" || linked != "" {
					t.Fatalf("copy retained an unsupported link: %s %s", state, linked)
				}
			}
			version, _, _ = readReview(reopened)
			if _, err := store.DecideReview(ctx, command(reopened, "none_of_above", version)); err != nil {
				t.Fatalf("stale candidate still prevents creating a card: %v", err)
			}
		})
	}
}

func seedPersonEvidenceCopy(t *testing.T, ctx context.Context, store *Store, source, material string, locations ...int) string {
	t.Helper()
	investigationID, jobID := uuid.NewString(), uuid.NewString()
	seedDecisionTestInvestigation(t, ctx, store.db, investigationID, "Evidence Copy Fixture")
	if _, err := store.db.Exec(ctx, `
		insert into source_jobs (id, investigation_id, source_id, operation, purpose, request_hash, idempotency_key)
		select $1, $2, id, 'search_subject', 'subject_discovery', $3, $1::uuid::text from sources where code = $4
	`, jobID, investigationID, strings.Repeat("a", 64), source); err != nil {
		t.Fatal(err)
	}
	result := testSourceResultWithNameAndIdentifier(jobID, investigationID, "Evidence Copy Fixture", "", "")
	artifact, record := &result.Artifacts[0], &result.ProcessingRuns[0].Records[0]
	artifact.SourceURI = material
	artifact.MediaType, record.SchemaVersion = "application/pdf", "kase-kzap/1"
	if source == "icij" {
		nodeID := "12000123"
		artifact.MediaType, record.RecordType, record.SchemaVersion = "application/zip", "Officer", "icij-officer/1"
		record.ExternalID, record.RawData = &nodeID, map[string]any{"node_id": nodeID, "name": "Evidence Copy Fixture"}
	}
	if len(locations) == 0 {
		locations = []int{4}
	}
	nameClaim := result.Claims[0]
	result.Claims = result.Claims[:0]
	for _, location := range locations {
		nameClaim.EvidenceLocator = map[string]any{"page_number": location, "fragment": "Appointed: Evidence Copy Fixture"}
		if source == "icij" {
			nameClaim.EvidenceLocator = map[string]any{"csv_file": "nodes-officers.csv", "csv_row": location}
		}
		result.Claims = append(result.Claims, nameClaim)
	}
	result.ProcessingRuns[0].SchemaVersion = record.SchemaVersion
	if outcome, err := store.ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result); err != nil || !outcome.Applied {
		t.Fatalf("ingest evidence copy: %+v, %v", outcome, err)
	}
	var recordID uuid.UUID
	if err := store.db.QueryRow(ctx, `
		select record.id from source_records record join processing_runs run on run.id = record.processing_run_id
		where run.source_job_result_id = $1
	`, result.ID).Scan(&recordID); err != nil {
		t.Fatal(err)
	}
	if source == "icij" {
		reason := "The snapshot describes a person."
		if err := store.ConfirmOfficerType(ctx, uuid.MustParse(investigationID), recordID,
			investigations.OfficerTypeConfirmation{EntityType: "person", Reason: &reason}); err != nil {
			t.Fatal(err)
		}
	}
	var reviewID string
	if err := store.db.QueryRow(ctx, `select id::text from match_reviews where source_record_id = $1`, recordID).Scan(&reviewID); err != nil {
		t.Fatal(err)
	}
	return reviewID
}
