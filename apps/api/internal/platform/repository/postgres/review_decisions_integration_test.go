//go:build integration

package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opazdunTeam/GraphX/apps/api/internal/ingestion"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/matching"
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
	originalName := strings.Repeat("ß", 251)
	seedDecisionTestInvestigation(t, ctx, pool, investigationID, originalName)
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	var icijEnabled bool
	if err := pool.QueryRow(ctx, `select enabled from sources where code = 'icij'`).Scan(&icijEnabled); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update sources set enabled = true where code = 'icij'`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanupCtx, `update sources set enabled = $1 where code = 'icij'`, icijEnabled); err != nil {
			t.Errorf("restore ICIJ source: %v", err)
		}
	})
	if _, err := pool.Exec(ctx, `
		insert into source_jobs (
			id, investigation_id, source_id, operation, purpose, request_hash, idempotency_key
		)
		select $1, $2, id, 'search_subject', 'subject_discovery', $3, $1::uuid::text
		from sources where code = 'icij'
	`, uuid.NewString(), investigationID, strings.Repeat("e", 64)); err != nil {
		t.Fatalf("seed ICIJ discovery job: %v", err)
	}
	longName := strings.Repeat("Ж", 501)
	result := testSourceResultWithNameAndIdentifier(jobID, investigationID, longName, "", "")
	result.Claims[0].Qualifiers = map[string]any{"language": "\u00a0", "script": "\t", "variant_type": " "}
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
	if _, err := pool.Exec(ctx, `
		insert into api_idempotency_keys (
			scope, idempotency_key, request_hash, response_status, response_body, created_at, expires_at
		) values ($1, $2, $3, 200, '{}'::jsonb, now() - interval '2 days', now() - interval '1 day')
	`, reviewDecisionIdempotencyScope(reviewID), command.IdempotencyKey, strings.Repeat("d", 64)); err != nil {
		t.Fatalf("seed expired idempotency key: %v", err)
	}
	outcomes := decideReviewConcurrently(ctx, store, command, command)
	first, replay := <-outcomes, <-outcomes
	body := first.body
	if first.err != nil || replay.err != nil || !bytes.Equal(body, replay.body) {
		t.Fatalf("concurrent renewal did not return one consistent response: %v, %v", first.err, replay.err)
	}
	var contractResponse generated.ReviewDecisionResult
	if err := json.Unmarshal(body, &contractResponse); err != nil {
		t.Fatalf("decode OpenAPI decision response: %v", err)
	}
	replayed, err := store.DecideReview(ctx, command)
	if err != nil || !bytes.Equal(body, replayed) {
		t.Fatalf("idempotent replay differs: error %v, first %s, replay %s", err, body, replayed)
	}
	conflicting := command
	conflicting.RequestHash = strings.Repeat("b", 64)
	if _, err := store.DecideReview(ctx, conflicting); !errors.Is(err, investigations.ErrIdempotencyConflict) {
		t.Fatalf("same key with a different request hash: %v", err)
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
	var membershipReason, investigationStage, enrichmentName string
	if err := pool.QueryRow(ctx, `
		select
			(select count(*) from match_decisions where match_review_id = $1),
			(select count(*) from entity_records where source_record_id = $2 and active),
			(select count(*) from entity_names where entity_id = $3 and active
				and language is null and script is null and variant_type is null),
			(select count(*) from source_jobs where investigation_id = $4 and purpose = 'enrichment'),
			(select count(*) from outbox_messages message
			 join source_jobs job on job.id = message.aggregate_id
			 where job.investigation_id = $4 and job.purpose = 'enrichment'),
			(select message.payload #>> '{payload,query,name}' from outbox_messages message
			 join source_jobs job on job.id = message.aggregate_id
			 where job.investigation_id = $4 and job.purpose = 'enrichment'),
			(select inclusion_reason from investigation_entities
			 where investigation_id = $4 and entity_id = $3),
			(select stage from investigations where id = $4)
	`, reviewID, mustSourceRecordID(t, ctx, pool, reviewID), response.ResolvedEntityID, investigationID).
		Scan(&decisionCount, &activeLinks, &names, &enrichmentJobs, &outbox, &enrichmentName,
			&membershipReason, &investigationStage); err != nil {
		t.Fatalf("read committed decision state: %v", err)
	}
	if decisionCount != 1 || activeLinks != 1 || names != 1 ||
		enrichmentJobs != 1 || outbox != 1 || membershipReason != "root" ||
		investigationStage != "enrichment" {
		t.Fatalf("decision state decisions=%d links=%d names=%d jobs=%d outbox=%d membership=%q stage=%q",
			decisionCount, activeLinks, names, enrichmentJobs, outbox, membershipReason, investigationStage)
	}

	if enrichmentName != originalName || contractResponse.Review.SourceRecord.DisplayName == nil ||
		*contractResponse.Review.SourceRecord.DisplayName != longName {
		t.Fatal("expected the original query in enrichment and the full source name in the review")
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
	result.Claims[0].RawValue = "\t"
	if _, err := store.ApplySourceResult(ctx, "review-select-test", result); err != nil {
		t.Fatalf("ApplySourceResult() error = %v", err)
	}

	var reviewID, oldCandidateID string
	if err := pool.QueryRow(ctx, `
		select review.id, candidate.id
		from match_reviews review
		join source_records record on record.id = review.source_record_id
		join processing_runs run on run.id = record.processing_run_id
		join match_candidates candidate on candidate.match_review_id = review.id
		where run.source_job_result_id = $1 and candidate.entity_id = $2
	`, result.ID, entityID).Scan(&reviewID, &oldCandidateID); err != nil {
		t.Fatalf("read review candidate: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		update match_reviews set candidate_set_version = 2, lock_version = 2 where id = $1
	`, reviewID); err != nil {
		t.Fatalf("refresh review: %v", err)
	}
	candidateID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		insert into match_candidates (
			id, match_review_id, candidate_set_version, entity_id, candidate_rank,
			score, features, conflicts, recommendation, algorithm_version
		)
		select $1, match_review_id, 2, entity_id, candidate_rank,
			score, features, '["conflicting_identifier:registry:GB:", "conflicting_identifier:tax:FR:"]', recommendation, algorithm_version
		from match_candidates where id = $2
	`, candidateID, oldCandidateID); err != nil {
		t.Fatalf("insert refreshed candidate: %v", err)
	}
	reviewBody, err := store.ReadReview(ctx, uuid.MustParse(reviewID))
	if err != nil {
		t.Fatal(err)
	}
	var review generated.MatchReview
	if err := json.Unmarshal(reviewBody, &review); err != nil {
		t.Fatal(err)
	}
	if review.LockVersion != 2 || len(review.Candidates) != 1 || review.Candidates[0].Id.String() != candidateID ||
		len(review.Candidates[0].Features) == 0 {
		t.Fatalf("read must expose current candidates and their features: %s", reviewBody)
	}
	conflicts := review.Candidates[0].Conflicts
	if len(conflicts) != 2 || !conflicts[0].Blocking || !conflicts[1].Blocking ||
		!strings.Contains(conflicts[0].Explanation, "registry:GB:") || !strings.Contains(conflicts[1].Explanation, "tax:FR:") {
		t.Fatalf("read must distinguish blocking conflicts by identifier namespace: %#v", conflicts)
	}
	command := investigations.ReviewDecisionCommand{
		ReviewID:        reviewID,
		IdempotencyKey:  uuid.NewString(),
		RequestHash:     strings.Repeat("c", 64),
		ExpectedVersion: 1,
		Decision:        "select_candidate",
		CandidateID:     &oldCandidateID,
	}
	if _, err := store.DecideReview(ctx, command); !errors.Is(err, investigations.ErrReviewVersionStale) {
		t.Fatalf("stale candidate set: %v", err)
	}
	command.ExpectedVersion = 2
	if _, err := store.DecideReview(ctx, command); !errors.Is(err, investigations.ErrDecisionInvalid) {
		t.Fatalf("historical candidate with current lock version: %v", err)
	}
	command.CandidateID = &candidateID
	second := command
	second.IdempotencyKey = uuid.NewString()
	outcomes := decideReviewConcurrently(ctx, store, command, second)
	var body []byte
	var staleCount int
	for range 2 {
		result := <-outcomes
		switch {
		case result.err == nil:
			body = result.body
		case errors.Is(result.err, investigations.ErrReviewVersionStale):
			staleCount++
		default:
			t.Fatalf("concurrent decision: %v", result.err)
		}
	}
	if staleCount != 1 || body == nil {
		t.Fatalf("expected one successful decision and one stale request, got %d stale requests", staleCount)
	}
	var decisionJSON struct {
		Review json.RawMessage `json:"review"`
	}
	if err := json.Unmarshal(body, &decisionJSON); err != nil {
		t.Fatal(err)
	}
	persistedReview, err := store.ReadReview(ctx, uuid.MustParse(reviewID))
	if err != nil || !bytes.Equal(persistedReview, decisionJSON.Review) {
		t.Fatalf("review after POST differs from the current GET: %v", err)
	}
	var response struct {
		ResolvedEntityID string `json:"resolved_entity_id"`
		Review           struct {
			Status       string `json:"status"`
			SourceRecord struct {
				DisplayName string `json:"display_name"`
			} `json:"source_record"`
			Candidates []struct {
				ID string `json:"id"`
			} `json:"candidates"`
		} `json:"review"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	if response.ResolvedEntityID != entityID || response.Review.Status != "decided" {
		t.Fatalf("decision response = %#v", response)
	}
	if len(response.Review.Candidates) != 1 || response.Review.Candidates[0].ID != candidateID {
		t.Fatalf("response candidates = %#v, want the current candidate only", response.Review.Candidates)
	}
	if response.Review.SourceRecord.DisplayName != "Candidate Person" {
		t.Fatalf("display name = %q, want the original source name", response.Review.SourceRecord.DisplayName)
	}
	var linkMethod, projectedName, originalValue string
	if err := pool.QueryRow(ctx, `
		select link.link_method, name.raw_name, claim.raw_value #>> '{}'
		from entity_records link
		join claims claim on claim.subject_source_record_id = link.source_record_id
		join entity_names name on name.entity_id = link.entity_id and name.claim_id = claim.id
		where link.source_record_id = $1 and link.active and name.active
	`, mustSourceRecordID(t, ctx, pool, reviewID)).Scan(&linkMethod, &projectedName, &originalValue); err != nil {
		t.Fatal(err)
	}
	if linkMethod != "manual" {
		t.Fatalf("link method = %q, want manual", linkMethod)
	}
	if projectedName != "candidate person" || originalValue != "\t" {
		t.Fatalf("name projection = %q, original claim = %q", projectedName, originalValue)
	}
}

type reviewDecisionOutcome struct {
	body []byte
	err  error
}

func decideReviewConcurrently(
	ctx context.Context,
	store *Store,
	first, second investigations.ReviewDecisionCommand,
) <-chan reviewDecisionOutcome {
	start := make(chan struct{})
	outcomes := make(chan reviewDecisionOutcome, 2)
	for _, command := range []investigations.ReviewDecisionCommand{first, second} {
		go func() {
			<-start
			body, err := store.DecideReview(ctx, command)
			outcomes <- reviewDecisionOutcome{body: body, err: err}
		}()
	}
	close(start)
	return outcomes
}

func TestOrganizationDecisionBuildsCanonicalNameAndRevertKeepsProvenance(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := newReviewDecisionTestStore(t, pool)

	investigationID, discoveryJobID := uuid.NewString(), uuid.NewString()
	canonicalName := "GraphX Organization " + uuid.NewString()
	seedDecisionTestInvestigation(t, ctx, pool, investigationID, canonicalName)
	seedSourceResultJob(t, ctx, pool, discoveryJobID, investigationID, discoveryJobID)

	discoveryResult := testSourceResultWithNameAndIdentifier(
		discoveryJobID, investigationID, canonicalName, "registration_number", "GB-12345",
	)
	setOrganizationRecordType(&discoveryResult)
	discoveryResult.Claims[1].Qualifiers = map[string]any{
		"identifier_type": "registration_number",
		"jurisdiction":    "\u00a0GB\u00a0",
		"issuer":          "\tCompanies House\t",
	}
	blankName := discoveryResult.Claims[0]
	blankName.RawValue = "\t\u00a0"
	blankName.NormalizedValue = nil
	controlName := discoveryResult.Claims[0]
	controlName.RawValue = "\x01"
	controlName.NormalizedValue = "zulu alternative name"
	controlName.Qualifiers = map[string]any{"variant_type": "\t"}
	discoveryResult.Claims = append(discoveryResult.Claims, blankName, controlName)
	for _, city := range []string{"London", "Edinburgh"} {
		location := discoveryResult.Claims[0]
		location.Predicate = "registered_city"
		location.RawValue, location.NormalizedValue = city, nil
		if city == "London" {
			location.NormalizedValue = "london"
		}
		discoveryResult.Claims = append(discoveryResult.Claims, location)
	}
	if _, err := store.ApplySourceResult(ctx, "organization-canonical-test", discoveryResult); err != nil {
		t.Fatalf("ApplySourceResult(discovery) error = %v", err)
	}

	var discoveryReviewID string
	if err := pool.QueryRow(ctx, `
		select review.id
		from match_reviews review
		join source_records record on record.id = review.source_record_id
		join processing_runs run on run.id = record.processing_run_id
		where run.source_job_result_id = $1
	`, discoveryResult.ID).Scan(&discoveryReviewID); err != nil {
		t.Fatalf("read organization discovery review: %v", err)
	}
	decisionBody, err := store.DecideReview(ctx, investigations.ReviewDecisionCommand{
		ReviewID:        discoveryReviewID,
		IdempotencyKey:  uuid.NewString(),
		RequestHash:     strings.Repeat("e", 64),
		ExpectedVersion: 1,
		Decision:        "none_of_above",
	})
	if err != nil {
		t.Fatalf("DecideReview(none_of_above) error = %v", err)
	}
	var decisionResponse struct {
		ResolvedEntityID    string `json:"resolved_entity_id"`
		EnrichmentScheduled bool   `json:"enrichment_scheduled"`
	}
	if err := json.Unmarshal(decisionBody, &decisionResponse); err != nil {
		t.Fatalf("decode organization decision response: %v", err)
	}
	if decisionResponse.ResolvedEntityID == "" {
		t.Fatal("none_of_above did not create an organization")
	}
	if decisionResponse.EnrichmentScheduled {
		t.Fatal("an organization cannot become the root of a person investigation")
	}
	entityID := decisionResponse.ResolvedEntityID

	details, err := store.ReadEntity(ctx, uuid.MustParse(entityID))
	if err != nil || details.DisplayName != canonicalName || len(details.Attributes) != 2 {
		t.Fatalf("read organization details: %#v, %v", details, err)
	}
	var names []generated.EntityName
	var identifiers []generated.EntityIdentifier
	if err := json.Unmarshal(details.Names, &names); err != nil || len(names) != 2 {
		t.Fatalf("entity name projections: %s, %v", details.Names, err)
	}
	if err := json.Unmarshal(details.Identifiers, &identifiers); err != nil || len(identifiers) != 1 {
		t.Fatalf("entity identifier projections: %s, %v", details.Identifiers, err)
	}
	identifier := identifiers[0]
	if identifier.Value != "GB-12345" || identifier.Issuer == nil || *identifier.Issuer != "Companies House" ||
		identifier.Jurisdiction == nil || *identifier.Jurisdiction != "GB" {
		t.Fatalf("entity identifier lost its namespace: %#v", identifier)
	}
	values := make(map[string]bool)
	evidenceStore := NewEvidenceStore(pool)
	for _, attr := range details.Attributes {
		claim, err := evidenceStore.ReadClaimEvidence(ctx, attr.ClaimID)
		value := claim.Claim.NormalizedValue
		if value == nil {
			value = claim.Claim.RawValue
		}
		if err != nil || attr.Predicate != "registered_city" || attr.SourceCode != "fixture" ||
			string(attr.Value) != fmt.Sprintf("%q", value) {
			t.Fatalf("attribute lost evidence: %#v, %#v, %v", attr, claim, err)
		}
		values[string(attr.Value)] = true
	}
	if !values[`"london"`] || !values[`"Edinburgh"`] {
		t.Fatalf("conflicting claims must coexist: %v", values)
	}

	var displayName, identifierType, identifierValue, jurisdiction, issuer string
	var identifierClaimID, identifierRecordID, identifierRawValue, identifierVersion string
	if err := pool.QueryRow(ctx, `
		select entity.display_name, identifier.identifier_type, identifier.normalized_value,
			identifier.jurisdiction, identifier.issuer, identifier.claim_id::text,
			claim.subject_source_record_id::text, claim.raw_value #>> '{}',
			identifier.normalization_version
		from entities entity
		join entity_identifiers identifier on identifier.entity_id = entity.id and identifier.active
		join claims claim on claim.id = identifier.claim_id
		where entity.id = $1 and entity.entity_type = 'organization'
	`, entityID).Scan(
		&displayName, &identifierType, &identifierValue, &jurisdiction, &issuer,
		&identifierClaimID, &identifierRecordID, &identifierRawValue, &identifierVersion,
	); err != nil {
		t.Fatalf("read canonical organization and identifier projection: %v", err)
	}
	if displayName != canonicalName || identifierType != "registration_number" ||
		identifierValue != "GB-12345" || jurisdiction != "GB" || issuer != "Companies House" ||
		identifierClaimID == "" || identifierRecordID == "" || identifierRawValue != "GB-12345" ||
		identifierVersion != "normalization/1" {
		t.Fatalf("organization projection = %q, %q, %q, %q, %q, claim %q from record %q, raw %q, version %q",
			displayName, identifierType, identifierValue, jurisdiction, issuer,
			identifierClaimID, identifierRecordID, identifierRawValue, identifierVersion)
	}
	var projectedName string
	var projectedVariant *string
	if err := pool.QueryRow(ctx, `
		select raw_name, variant_type from entity_names where entity_id = $1 and normalized_name = $2
	`, entityID, controlName.NormalizedValue).Scan(&projectedName, &projectedVariant); err != nil ||
		projectedName != controlName.NormalizedValue || projectedVariant != nil {
		t.Fatalf("normalized name projection = %q, variant = %v, err = %v", projectedName, projectedVariant, err)
	}

	identifierQuery := matching.Query{
		EntityType: "organization",
		Identifiers: []matching.Identifier{{
			Type: identifierType, Value: identifierValue, Jurisdiction: jurisdiction, Issuer: issuer,
		}},
	}
	candidates, err := store.SearchCandidates(ctx, identifierQuery, matching.CurrentCandidateConfig())
	if err != nil || len(candidates) != 1 || candidates[0].EntityID != entityID {
		t.Fatalf("search by organization identifier = %v, err = %v, want %s", candidates, err, entityID)
	}
	identifierQuery.Identifiers[0].Issuer = "Different registry"
	candidates, err = store.SearchCandidates(ctx, identifierQuery, matching.CurrentCandidateConfig())
	if err != nil || len(candidates) != 0 {
		t.Fatalf("search by organization identifier with different issuer = %v, err = %v", candidates, err)
	}

	if _, err := pool.Exec(ctx, `
		update entities set display_name = 'unverified replacement' where id = $1
	`, entityID); err == nil {
		t.Fatal("direct organization display_name update succeeded")
	}
	if _, err := pool.Exec(ctx, `
		update entities set entity_type = 'person' where id = $1
	`, entityID); err == nil {
		t.Fatal("organization entity_type update succeeded")
	}

	enrichmentJobID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		insert into source_jobs (
			id, investigation_id, source_id, operation, purpose, request_hash, idempotency_key
		) values ($1, $2, $3, 'search_subject', 'enrichment', $4, $5)
	`, enrichmentJobID, investigationID, testSourceID, strings.Repeat("f", 64), enrichmentJobID); err != nil {
		t.Fatalf("insert enrichment source job: %v", err)
	}
	secondName := strings.ToUpper(canonicalName)
	enrichmentResult := testSourceResultWithNameAndIdentifier(
		enrichmentJobID, investigationID, secondName, "", "",
	)
	setOrganizationRecordType(&enrichmentResult)
	if _, err := store.ApplySourceResult(ctx, "organization-canonical-test", enrichmentResult); err != nil {
		t.Fatalf("ApplySourceResult(enrichment) error = %v", err)
	}

	var enrichmentReviewID, candidateID string
	if err := pool.QueryRow(ctx, `
		select review.id, candidate.id
		from match_reviews review
		join source_records record on record.id = review.source_record_id
		join processing_runs run on run.id = record.processing_run_id
		join match_candidates candidate on candidate.match_review_id = review.id
		where run.source_job_result_id = $1 and candidate.entity_id = $2
	`, enrichmentResult.ID, entityID).Scan(&enrichmentReviewID, &candidateID); err != nil {
		t.Fatalf("read organization candidate: %v", err)
	}
	var reviewStatus string
	var autoDecisions int
	if err := pool.QueryRow(ctx, `
		select review.status,
			(select count(*) from match_decisions decision
			 where decision.match_review_id = review.id)
		from match_reviews review
		where review.id = $1
	`, enrichmentReviewID).Scan(&reviewStatus, &autoDecisions); err != nil {
		t.Fatalf("read organization review before manual decision: %v", err)
	}
	if reviewStatus != "open" || autoDecisions != 0 {
		t.Fatalf("organization candidate auto-decided: status=%q decisions=%d", reviewStatus, autoDecisions)
	}
	if _, err := store.DecideReview(ctx, investigations.ReviewDecisionCommand{
		ReviewID:        enrichmentReviewID,
		IdempotencyKey:  uuid.NewString(),
		RequestHash:     strings.Repeat("1", 64),
		ExpectedVersion: 1,
		Decision:        "select_candidate",
		CandidateID:     &candidateID,
	}); err != nil {
		t.Fatalf("DecideReview(select_candidate) error = %v", err)
	}

	var secondRecordID, secondDecisionID string
	if err := pool.QueryRow(ctx, `
		select review.source_record_id::text, decision.id::text
		from match_reviews review
		join match_decisions decision on decision.match_review_id = review.id
		where review.id = $1 and decision.supersedes_decision_id is null
	`, enrichmentReviewID).Scan(&secondRecordID, &secondDecisionID); err != nil {
		t.Fatalf("read linked organization record and decision: %v", err)
	}
	var refreshedName string
	if err := pool.QueryRow(ctx, `select display_name from entities where id = $1`, entityID).
		Scan(&refreshedName); err != nil {
		t.Fatal(err)
	}
	if refreshedName != secondName {
		t.Fatalf("canonical name after second source claim = %q, want %q", refreshedName, secondName)
	}

	const appendRevert = `
		insert into match_decisions (
			id, match_review_id, candidate_set_version, expected_lock_version,
			decision, actor_type, reason, supersedes_decision_id
		) values ($1, $2, 1, 2, 'revert', 'user', 'organization mapping correction', $3)
	`
	staleTx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = staleTx.Rollback(ctx) }()
	if err := staleTx.QueryRow(ctx, `select display_name from entities where id = $1`, entityID).
		Scan(&refreshedName); err != nil {
		t.Fatal(err)
	}

	fallbackName := strings.Replace(canonicalName, "Organization", "ORGANIZATION", 1)
	const appendNameClaim = `
		insert into claims (
			id, subject_source_record_id, kind, predicate, raw_value, normalized_value,
			valid_from_precision, valid_to_precision, temporal_basis, evidence_locator,
			parser_version, mapping_version, normalization_version
		) values (
			$1, $2, 'attribute', 'name', to_jsonb($3::text), to_jsonb($4::text),
			'unknown', 'unknown', 'unknown', '{"pointer":"/name"}'::jsonb,
			'parser/1', 'mapping/1', 'normalization/1'
		)
	`
	if _, err := pool.Exec(ctx, appendNameClaim, uuid.NewString(),
		identifierRecordID, fallbackName, strings.ToLower(fallbackName)); err != nil {
		t.Fatalf("add an alternative organization name: %v", err)
	}
	if err := pool.QueryRow(ctx, `select display_name from entities where id = $1`, entityID).
		Scan(&refreshedName); err != nil || refreshedName != secondName {
		t.Fatalf("canonical name before revert = %q, err = %v, want %q", refreshedName, err, secondName)
	}
	_, err = staleTx.Exec(ctx, appendRevert, uuid.NewString(), enrichmentReviewID, secondDecisionID)
	var databaseError *pgconn.PgError
	if !errors.As(err, &databaseError) || databaseError.Code != "40001" {
		t.Fatalf("revert from stale snapshot error = %v, want serialization failure", err)
	}
	if err := staleTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, appendRevert, uuid.NewString(), enrichmentReviewID, secondDecisionID); err != nil {
		t.Fatalf("append organization decision revert: %v", err)
	}

	var finalName string
	var activeNames, historicalNames, activeIdentifiers, activeLinks, claims, records, artifacts, decisions int
	if err := pool.QueryRow(ctx, `
		select entity.display_name,
			(select count(*) from entity_names where entity_id = entity.id and active),
			(select count(*) from entity_names where entity_id = entity.id),
			(select count(*) from entity_identifiers where entity_id = entity.id and active),
			(select count(*) from entity_records where source_record_id = $2 and active),
			(select count(*) from claims where subject_source_record_id = $2),
			(select count(*) from source_records where id = $2),
			(select count(*) from source_job_result_artifacts link
			 join processing_runs run on run.source_job_result_id = link.source_job_result_id
			 join source_records record on record.processing_run_id = run.id
			 where record.id = $2),
			(select count(*) from match_decisions where match_review_id = $3)
		from entities entity
		where entity.id = $1
	`, entityID, secondRecordID, enrichmentReviewID).Scan(
		&finalName, &activeNames, &historicalNames, &activeIdentifiers, &activeLinks,
		&claims, &records, &artifacts, &decisions,
	); err != nil {
		t.Fatalf("read organization state after unlink: %v", err)
	}
	if finalName != fallbackName || activeNames != 2 || historicalNames != 3 ||
		activeIdentifiers != 1 || activeLinks != 0 || claims != 1 ||
		records != 1 || artifacts != 1 || decisions != 2 {
		t.Fatalf("post-unlink org state name=%q names=%d/%d identifiers=%d links=%d claims=%d records=%d artifacts=%d decisions=%d",
			finalName, activeNames, historicalNames, activeIdentifiers, activeLinks,
			claims, records, artifacts, decisions)
	}
	details, err = store.ReadEntity(ctx, uuid.MustParse(entityID))
	if err != nil || details.DisplayName != fallbackName {
		t.Fatalf("read organization after unlink: %#v, %v", details, err)
	}
	if err := json.Unmarshal(details.Names, &names); err != nil || len(names) != 2 {
		t.Fatalf("inactive name leaked into entity details: %s, %v", details.Names, err)
	}
	const normalizedOnly = "Alpha Organization"
	if _, err := pool.Exec(ctx, appendNameClaim, uuid.NewString(), identifierRecordID, "\x01", normalizedOnly); err != nil {
		t.Fatalf("insert name claim with control-only original: %v", err)
	}
	if err := pool.QueryRow(ctx, `select display_name from entities where id = $1`, entityID).
		Scan(&finalName); err != nil || finalName != normalizedOnly {
		t.Fatalf("display name with control-only original = %q, err = %v, want %q", finalName, err, normalizedOnly)
	}
}

func TestOrganizationCanonicalNameSerializesConcurrentClaimAndLink(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := newReviewDecisionTestStore(t, pool)

	investigationID, jobID := uuid.NewString(), uuid.NewString()
	initialName := "Zulu Organization " + uuid.NewString()
	seedDecisionTestInvestigation(t, ctx, pool, investigationID, initialName)
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	result := testSourceResultWithNameAndIdentifier(jobID, investigationID, initialName, "", "")
	setOrganizationRecordType(&result)
	if _, err := store.ApplySourceResult(ctx, "organization-projection-race-test", result); err != nil {
		t.Fatalf("ApplySourceResult() error = %v", err)
	}

	var sourceRecordID, reviewID string
	if err := pool.QueryRow(ctx, `
		select record.id, review.id
		from source_records record
		join processing_runs run on run.id = record.processing_run_id
		join match_reviews review on review.source_record_id = record.id
		where run.source_job_result_id = $1
	`, result.ID).Scan(&sourceRecordID, &reviewID); err != nil {
		t.Fatalf("read organization source record and review: %v", err)
	}

	claimTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin claim transaction: %v", err)
	}
	defer func() { _ = claimTx.Rollback(ctx) }()
	if _, err := claimTx.Exec(ctx, `
		insert into claims (
			id, subject_source_record_id, kind, predicate, raw_value, normalized_value,
			valid_from_precision, valid_to_precision, temporal_basis, evidence_locator,
			parser_version, mapping_version, normalization_version
		) values (
			$1, $2, 'attribute', 'name', to_jsonb($3::text), to_jsonb($4::text),
			'unknown', 'unknown', 'unknown', '{"pointer":"/name"}'::jsonb,
			'parser/1', 'mapping/1', 'normalization/1'
		)
	`, uuid.NewString(), sourceRecordID, "A Organization", "a organization"); err != nil {
		t.Fatalf("insert concurrent organization name claim: %v", err)
	}

	linkConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire connection for link transaction: %v", err)
	}
	defer linkConn.Release()
	applicationName := "organization-link-race-" + uuid.NewString()
	linkTx, err := linkConn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin link transaction: %v", err)
	}
	defer func() { _ = linkTx.Rollback(ctx) }()
	if _, err := linkTx.Exec(ctx, `select set_config('application_name', $1, true)`, applicationName); err != nil {
		t.Fatalf("set link transaction application name: %v", err)
	}

	entityID, decisionID := uuid.NewString(), uuid.NewString()
	if _, err := linkTx.Exec(ctx, `
		insert into entities (id, entity_type, display_name)
		values ($1, 'organization', 'Temporary name')
	`, entityID); err != nil {
		t.Fatalf("insert resolved organization: %v", err)
	}
	if _, err := linkTx.Exec(ctx, `
		insert into match_decisions (
			id, match_review_id, candidate_set_version, resolved_entity_id,
			expected_lock_version, decision, actor_type
		) values ($1, $2, 1, $3, 1, 'none_of_above', 'user')
	`, decisionID, reviewID, entityID); err != nil {
		t.Fatalf("insert organization decision: %v", err)
	}

	linkInsertResult := make(chan error, 1)
	go func() {
		_, err := linkTx.Exec(ctx, `
			insert into entity_records (
				id, entity_id, source_record_id, match_decision_id, link_method
			) values ($1, $2, $3, $4, 'manual')
		`, uuid.NewString(), entityID, sourceRecordID, decisionID)
		linkInsertResult <- err
	}()

	waitDeadline := time.NewTimer(5 * time.Second)
	pollInterval := time.NewTicker(10 * time.Millisecond)
	defer waitDeadline.Stop()
	defer pollInterval.Stop()
	waitingOnProjectionLock := false
	for !waitingOnProjectionLock {
		var waitEvent string
		if err := pool.QueryRow(ctx, `
			select coalesce((
				select wait_event_type
				from pg_stat_activity
				where application_name = $1 and state = 'active'
				limit 1
			), '')
		`, applicationName).Scan(&waitEvent); err != nil {
			t.Fatalf("read link transaction wait state: %v", err)
		}
		waitingOnProjectionLock = waitEvent == "Lock"
		if waitingOnProjectionLock {
			break
		}
		select {
		case err := <-linkInsertResult:
			if err != nil {
				t.Fatalf("insert organization link before claim commit: %v", err)
			}
			t.Fatal("organization link did not wait for the in-flight name claim")
		case <-pollInterval.C:
		case <-waitDeadline.C:
			_ = claimTx.Rollback(ctx)
			t.Fatal("organization link did not wait for the projection lock")
		}
	}

	if err := claimTx.Commit(ctx); err != nil {
		t.Fatalf("commit concurrent name claim: %v", err)
	}
	select {
	case err := <-linkInsertResult:
		if err != nil {
			t.Fatalf("insert organization link after claim commit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("organization link remained blocked after the name claim committed")
	}
	if err := linkTx.Commit(ctx); err != nil {
		t.Fatalf("commit organization link: %v", err)
	}

	var displayName string
	if err := pool.QueryRow(ctx, `select display_name from entities where id = $1`, entityID).
		Scan(&displayName); err != nil {
		t.Fatalf("read canonical organization name after concurrent writes: %v", err)
	}
	if displayName != "A Organization" {
		t.Fatalf("canonical name after concurrent claim and link = %q, want %q", displayName, "A Organization")
	}

	staleTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin repeatable-read transaction: %v", err)
	}
	defer func() { _ = staleTx.Rollback(ctx) }()
	if _, err := staleTx.Exec(ctx, "set transaction isolation level repeatable read"); err != nil {
		t.Fatalf("set repeatable-read isolation: %v", err)
	}
	var revision int64
	if err := staleTx.QueryRow(ctx, `
		select revision
		from organization_name_projection_locks
		where source_record_id = $1
	`, sourceRecordID).Scan(&revision); err != nil {
		t.Fatalf("read projection lock revision: %v", err)
	}

	updateTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin projection lock update: %v", err)
	}
	if _, err := updateTx.Exec(ctx, `select advance_organization_name_projection_lock($1)`, sourceRecordID); err != nil {
		_ = updateTx.Rollback(ctx)
		t.Fatalf("advance projection lock: %v", err)
	}
	if err := updateTx.Commit(ctx); err != nil {
		t.Fatalf("commit projection lock update: %v", err)
	}
	_, err = staleTx.Exec(ctx, `select advance_organization_name_projection_lock($1)`, sourceRecordID)
	var databaseError *pgconn.PgError
	if !errors.As(err, &databaseError) || databaseError.Code != "40001" {
		t.Fatalf("stale repeatable-read projection update error = %v, want serialization failure", err)
	}
}

func setOrganizationRecordType(result *ingestion.SourceResultCommand) {
	result.ProcessingRuns[0].SchemaVersion = "organization/1"
	result.ProcessingRuns[0].Records[0].RecordType = "organization"
	result.ProcessingRuns[0].Records[0].SchemaVersion = "organization/1"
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
		insert into investigations (id, subject_type, subject_query, normalized_subject, status, stage, limits)
		values ($1, 'person', jsonb_build_object('name', $2::text), jsonb_build_object('name', $3::text),
			'created', 'subject_discovery', '{"entity_limit":50}'::jsonb)
	`, investigationID, name, investigations.NormalizeSubjectName(name)); err != nil {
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
