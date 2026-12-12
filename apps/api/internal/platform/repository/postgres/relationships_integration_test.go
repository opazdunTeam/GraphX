//go:build integration

package postgres

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/opazdunTeam/GraphX/apps/api/internal/ingestion"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

func TestFactualRelationshipsFromIngestionAndReview(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := newReviewDecisionTestStore(t, pool)
	investigationID, jobID := uuid.NewString(), uuid.NewString()
	seedDecisionTestInvestigation(t, ctx, pool, investigationID, "Relationship projection")
	graphStore := NewInvestigationStore(pool)
	investigation := uuid.MustParse(investigationID)
	empty, err := graphStore.ReadGraph(ctx, investigation, 50, 2)
	if err != nil || len(empty.Nodes) != 0 || len(empty.Relationships) != 0 ||
		!empty.Incomplete || empty.Version < 1 || empty.GeneratedAt.IsZero() {
		t.Fatalf("empty graph = %+v, %v", empty, err)
	}
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	result := testSourceResultCommand(jobID, investigationID, 1, uuid.NewString())
	personRef := result.ProcessingRuns[0].Records[0].LocalRef
	organizationRef := "organization"
	organizationArtifact := result.Artifacts[0]
	organizationArtifact.LocalRef = "notice"
	organizationArtifact.ObjectKey = fmt.Sprintf("artifacts/v1/%s/1/bm90aWNl", jobID)
	result.Artifacts = append(result.Artifacts, organizationArtifact)
	organizationRun := result.ProcessingRuns[0]
	organizationRun.ArtifactLocalRef = organizationArtifact.LocalRef
	organizationRun.Records = []ingestion.SourceRecord{{
		LocalRef: organizationRef, ArtifactLocalRef: organizationArtifact.LocalRef,
		RecordType: "organization", SchemaVersion: "organization/1",
		RawData: map[string]any{"name": "Factual relationship test organization"},
	}}
	result.ProcessingRuns = append(result.ProcessingRuns, organizationRun)

	snapshotAt := time.Date(2021, 12, 31, 0, 0, 0, 0, time.UTC)
	snapshot := ingestion.Claim{
		ClaimKind: "relationship", SubjectLocalRef: personRef,
		ObjectLocalRef: &organizationRef, Predicate: "organization_role",
		RawValue: " Deputy Chair ", Qualifiers: map[string]any{"snapshot_date_raw": "31 December 2021"},
		ValidFromPrecision: "unknown", ValidToPrecision: "unknown",
		TemporalBasis: "snapshot", SnapshotAt: &snapshotAt,
		EvidenceLocator: map[string]any{"page_number": 2},
	}
	firstDate, secondDate, endDate := "2020-05-01", "2020-06-01", "2024-01-01"
	firstInterval := snapshot
	firstInterval.SnapshotAt = nil
	firstInterval.TemporalBasis = "explicit"
	firstInterval.ValidFrom, firstInterval.ValidTo = &firstDate, &endDate
	firstInterval.ValidFromPrecision, firstInterval.ValidToPrecision = "month", "year"
	firstInterval.RawValue = map[string]any{"from_role": " director ", "to_role": "issuer", "share": json.Number("12.34567890123456789")}
	firstInterval.Qualifiers = map[string]any{"start_raw": "May 2020", "status": "confirmed"}
	secondInterval := firstInterval
	secondInterval.ValidFrom = &secondDate
	secondInterval.RawValue = map[string]any{"from_role": " director ", "share": "13.2%"}
	secondInterval.Qualifiers = map[string]any{"start_raw": "June 2020"}
	computed := firstInterval
	computed.TemporalBasis = "computed"
	eventDerived := firstInterval
	eventDerived.TemporalBasis = "event_derived"
	forecast := snapshot
	forecast.Qualifiers = map[string]any{"status": "expected"}
	unknownStatus := snapshot
	unknownStatus.Qualifiers = map[string]any{"status": nil}
	event := firstInterval
	event.ClaimKind, event.Predicate = "event", "role_appointment"
	event.ValidFrom, event.ValidTo = nil, nil
	event.ValidFromPrecision, event.ValidToPrecision = "unknown", "unknown"
	derivedPredicate := firstInterval
	derivedPredicate.Predicate = "shared_address"
	reversed := snapshot
	reversed.SubjectLocalRef, reversed.ObjectLocalRef = organizationRef, &personRef
	result.Claims = append(result.Claims, snapshot, firstInterval, secondInterval, computed,
		eventDerived, forecast, unknownStatus, event, derivedPredicate, reversed)
	if outcome, err := store.ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result); err != nil || !outcome.Applied {
		t.Fatalf("ingest result: %+v, %v", outcome, err)
	}

	type endpoint struct{ reviewID, recordID, runID string }
	var person, organization endpoint
	for ref, target := range map[string]*endpoint{personRef: &person, organizationRef: &organization} {
		if err := pool.QueryRow(ctx, `
			select review.id, record.id, run.id
			from match_reviews as review
			join source_records as record on record.id = review.source_record_id
			join processing_runs as run on run.id = record.processing_run_id
			where run.source_job_result_id = $1 and record.local_ref = $2
		`, result.ID, ref).Scan(&target.reviewID, &target.recordID, &target.runID); err != nil {
			t.Fatal(err)
		}
	}

	assertEvidenceCount := func(wantActive, wantTotal int) {
		t.Helper()
		var active, total int
		if err := pool.QueryRow(ctx, `
			select count(*) filter (where observation.active), count(*)
			from relationship_claim_observations as observation
			join claims as claim on claim.id = observation.claim_id
			where claim.subject_source_record_id in ($1, $2)
		`, person.recordID, organization.recordID).Scan(&active, &total); err != nil ||
			active != wantActive || total != wantTotal {
			t.Fatalf("relationship evidence active/total = %d/%d, want %d/%d, err = %v",
				active, total, wantActive, wantTotal, err)
		}
	}
	decide := func(endpoint endpoint) string {
		t.Helper()
		command := investigations.ReviewDecisionCommand{
			ReviewID: endpoint.reviewID, IdempotencyKey: uuid.NewString(),
			RequestHash: strings.Repeat("a", 64), ExpectedVersion: 1, Decision: "none_of_above",
		}
		for range 2 {
			if _, err := store.DecideReview(ctx, command); err != nil {
				t.Fatal(err)
			}
		}
		var entityID string
		if err := pool.QueryRow(ctx, "select entity_id from entity_records where source_record_id = $1 and active",
			endpoint.recordID).Scan(&entityID); err != nil {
			t.Fatal(err)
		}
		return entityID
	}
	assertEvidenceCount(0, 0)
	personID := decide(person)
	assertEvidenceCount(0, 0)
	organizationID := decide(organization)
	assertEvidenceCount(3, 3)

	var relationshipID string
	if err := pool.QueryRow(ctx, `
		select id from active_relationships
		where from_entity_id = $1 and to_entity_id = $2 and relationship_type = 'organization_role'
	`, personID, organizationID).Scan(&relationshipID); err != nil {
		t.Fatal(err)
	}
	relationshipUUID := uuid.MustParse(relationshipID)
	unrelated, deep := uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx, `
		insert into entities (id, entity_type, display_name)
		values ($1, 'person', 'Outside investigation'), ($2, 'person', 'Deeper member')
	`, unrelated, deep); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into investigation_entities (investigation_id, entity_id, depth, inclusion_reason)
		values ($1, $2, 1, 'expansion')
	`, investigation, deep); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into source_jobs (id, investigation_id, source_id, operation, purpose, status, request_hash, idempotency_key)
		select $1, $2, id, 'collect', 'subject_discovery', 'pending', $3, $3
		from sources where code = 'icij'
	`, uuid.New(), investigation, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		update source_jobs set status = 'unavailable'
		where investigation_id = $1 and source_id = (select id from sources where code = 'icij')
	`, investigation); err != nil {
		t.Fatal(err)
	}
	graph, err := graphStore.ReadGraph(ctx, investigation, 50, 0)
	if err != nil || len(graph.Nodes) != 2 || len(graph.Relationships) != 1 ||
		len(graph.UnavailableSources) != 1 || graph.UnavailableSources[0] != "icij" ||
		!graph.Incomplete || graph.Version < empty.Version {
		t.Fatalf("partial graph = %+v, %v", graph, err)
	}
	if !graph.Nodes[0].Root || graph.Nodes[0].Entity.ID.String() != personID ||
		len(graph.Nodes[0].Evidence) == 0 || graph.Nodes[1].Entity.ID.String() != organizationID {
		t.Fatalf("partial graph nodes = %+v", graph.Nodes)
	}
	if edge := graph.Relationships[0]; edge.ID != relationshipUUID || len(edge.Evidence) != 3 {
		t.Fatalf("graph relationship = %+v", edge)
	}
	fullDepth, err := graphStore.ReadGraph(ctx, investigation, 50, 1)
	if err != nil || len(fullDepth.Nodes) != 3 || fullDepth.Nodes[2].Entity.ID != deep {
		t.Fatalf("expanded graph = %+v, %v", fullDepth, err)
	}
	limited, err := graphStore.ReadGraph(ctx, investigation, 1, 1)
	if err != nil || len(limited.Nodes) != 1 || !limited.Nodes[0].Root || len(limited.Relationships) != 0 {
		t.Fatalf("limited graph = %+v, %v", limited, err)
	}
	details, err := graphStore.ReadRelationship(ctx, relationshipUUID, nil, 50)
	if err != nil || len(details.Evidence) != 3 || details.Evidence[0].ClaimID != graph.Relationships[0].Evidence[0].ClaimID {
		t.Fatalf("relationship details = %+v, %v", details, err)
	}
	provenance, err := NewEvidenceStore(pool).ReadClaimEvidence(ctx, details.Evidence[0].ClaimID)
	if err != nil || provenance.Claim.Predicate != "organization_role" || provenance.Artifact.ID == uuid.Nil {
		t.Fatalf("relationship evidence = %+v, %v", provenance, err)
	}
	if details.ProjectionClaimID != provenance.Claim.ID ||
		!reflect.DeepEqual(details.Temporal, provenance.Claim.Temporal) ||
		!reflect.DeepEqual(graph.Relationships[0].Temporal, details.Temporal) {
		t.Fatalf("graph, detail and evidence time differ: %+v / %+v / %+v",
			graph.Relationships[0].Temporal, details.Temporal, provenance.Claim.Temporal)
	}
	_, err = pool.Exec(ctx, `
		insert into relationships (from_entity_id, to_entity_id, relationship_type)
		values ($1, $2, 'organization_role')
	`, organizationID, personID)
	requireDatabaseRejection(t, err, "relationship without evidence")
	_, err = pool.Exec(ctx, `
		insert into relationship_claims (relationship_id, claim_id, subject_link_id, object_link_id)
		select existing.relationship_id, forecast.id, existing.subject_link_id, existing.object_link_id
		from relationship_claims as existing
		join claims as forecast on forecast.subject_source_record_id = $2
		    and forecast.qualifiers->>'status' = 'expected'
		where existing.relationship_id = $1 limit 1
	`, relationshipID, person.recordID)
	requireDatabaseRejection(t, err, "forecast as factual relationship evidence")

	var snapshots, exactIntervals, alternateIntervals int
	if err := pool.QueryRow(ctx, `
		select
		    count(*) filter (where temporal_basis = 'snapshot' and snapshot_at = $2
		        and valid_from is null and valid_to is null and valid_from_precision = 'unknown'
		        and valid_to_precision = 'unknown' and from_role = ' Deputy Chair '
		        and qualifiers->>'snapshot_date_raw' = '31 December 2021'),
		    count(*) filter (where temporal_basis = 'explicit' and snapshot_at is null
		        and valid_from = '2020-05-01' and valid_to = '2024-01-01' and valid_from_precision = 'month'
		        and valid_to_precision = 'year' and from_role = ' director ' and to_role = 'issuer'
		        and ownership_share = 12.34567890123456789 and qualifiers->>'start_raw' = 'May 2020'),
		    count(*) filter (where valid_from = '2020-06-01' and ownership_share is null
		        and raw_value->>'share' = '13.2%' and qualifiers->>'start_raw' = 'June 2020')
		from relationship_claim_observations where relationship_id = $1 and active
	`, relationshipID, snapshotAt).Scan(&snapshots, &exactIntervals, &alternateIntervals); err != nil ||
		snapshots != 1 || exactIntervals != 1 || alternateIntervals != 1 {
		t.Fatalf("source observations = %d/%d/%d, err = %v", snapshots, exactIntervals, alternateIntervals, err)
	}

	if _, err := pool.Exec(ctx, "select materialize_relationships($1, null)", person.recordID); err != nil {
		t.Fatal(err)
	}
	assertEvidenceCount(3, 3)

	independentRunID := addIndependentRelationshipSupport(t, store, personID, organizationID)
	assertIndependentSupport := func(wantActive int) {
		t.Helper()
		var active int
		if err := pool.QueryRow(ctx, `
			select count(*) from relationship_claim_observations where relationship_id = $1 and active
		`, relationshipID).Scan(&active); err != nil || active != wantActive {
			t.Fatalf("all active observations = %d, want %d, err = %v", active, wantActive, err)
		}
		var current bool
		if err := pool.QueryRow(ctx, "select exists(select 1 from active_relationships where id = $1)",
			relationshipID).Scan(&current); err != nil || current != (wantActive != 0) {
			t.Fatalf("relationship current = %t with %d active observations, err = %v", current, wantActive, err)
		}
	}
	assertIndependentSupport(4)
	details, err = graphStore.ReadRelationship(ctx, relationshipUUID, nil, 50)
	if err != nil || len(details.Evidence) != 4 {
		t.Fatalf("all supporting claims = %+v, %v", details.Evidence, err)
	}
	page, err := graphStore.ReadRelationship(ctx, relationshipUUID, nil, 2)
	if err != nil || !reflect.DeepEqual(page.Evidence, details.Evidence[:2]) {
		t.Fatalf("first evidence page = %+v, %v", page.Evidence, err)
	}
	cursor := page.Evidence[1].ClaimID
	page, err = graphStore.ReadRelationship(ctx, relationshipUUID, &cursor, 2)
	if err != nil || !reflect.DeepEqual(page.Evidence, details.Evidence[2:]) ||
		page.ProjectionClaimID != details.ProjectionClaimID ||
		!reflect.DeepEqual(page.Temporal, details.Temporal) {
		t.Fatalf("next evidence page = %+v, %v", page, err)
	}

	revertID := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		insert into match_decisions (
		    id, match_review_id, candidate_set_version, expected_lock_version,
		    decision, actor_type, reason, supersedes_decision_id
		)
		select $1, match_review_id, candidate_set_version, 2, 'revert', 'user', 'correct mapping', id
		from match_decisions where match_review_id = $2
	`, revertID, organization.reviewID); err != nil {
		t.Fatal(err)
	}
	assertEvidenceCount(0, 3)
	assertIndependentSupport(1)
	details, err = graphStore.ReadRelationship(ctx, relationshipUUID, nil, 50)
	if err != nil || len(details.Evidence) != 1 || details.ShareExact == nil ||
		*details.ShareExact != "99.999999999999999" || details.Share == nil || *details.Share != 100 {
		t.Fatalf("precise share after reverting other observations = %+v, %v", details, err)
	}

	relink, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = relink.Rollback(ctx) }()
	decisionID := uuid.NewString()
	if _, err := relink.Exec(ctx, `
		insert into match_decisions (
		    id, match_review_id, candidate_set_version, resolved_entity_id, expected_lock_version,
		    decision, actor_type, supersedes_decision_id
		) values ($1, $2, 1, $3, 3, 'none_of_above', 'user', $4)
	`, decisionID, organization.reviewID, organizationID, revertID); err != nil {
		t.Fatal(err)
	}
	if _, err := relink.Exec(ctx, `
		insert into entity_records (id, entity_id, source_record_id, match_decision_id, link_method)
		values (gen_random_uuid(), $1, $2, $3, 'manual')
	`, organizationID, organization.recordID, decisionID); err != nil {
		t.Fatal(err)
	}
	if err := relink.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	assertEvidenceCount(3, 6)
	assertIndependentSupport(4)

	stale, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stale.Rollback(ctx) }()
	if _, err := stale.Exec(ctx, "select id from active_relationships where id = $1", relationshipID); err != nil {
		t.Fatal(err)
	}
	// The supporting claim may be stored in a different run than its object.
	if _, err := pool.Exec(ctx, "update processing_runs set active = false where id = $1", organization.runID); err != nil {
		t.Fatal(err)
	}
	_, err = stale.Exec(ctx, "select materialize_relationships($1, null)", person.recordID)
	var dbErr *pgconn.PgError
	if !errors.As(err, &dbErr) || dbErr.Code != "40001" {
		t.Fatalf("rebuild from stale snapshot = %v, want serialization failure", err)
	}
	assertEvidenceCount(0, 6)
	assertIndependentSupport(1)
	if _, err := pool.Exec(ctx, "update processing_runs set active = false where id = $1", independentRunID); err != nil {
		t.Fatal(err)
	}
	assertIndependentSupport(0)
	if _, err := graphStore.ReadRelationship(ctx, relationshipUUID, nil, 50); !errors.Is(err, apperrors.ErrNotFound) {
		t.Fatalf("historical relationship returned from active endpoint: %v", err)
	}
	graph, err = graphStore.ReadGraph(ctx, investigation, 50, 2)
	if err != nil || len(graph.Relationships) != 0 {
		t.Fatalf("inactive evidence in graph = %+v, %v", graph.Relationships, err)
	}
	var historicalEvidence int
	if err := pool.QueryRow(ctx, `
		select count(*) from relationships join relationship_claims on relationship_id = relationships.id
		where relationships.id = $1
	`, relationshipID).Scan(&historicalEvidence); err != nil || historicalEvidence != 7 {
		t.Fatalf("after deactivating all evidence, history = %d, want 7, err = %v", historicalEvidence, err)
	}
}

func TestCompletedGraphReportsTruncation(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	investigation, root, expanded := uuid.New(), uuid.New(), uuid.New()
	seedDecisionTestInvestigation(t, ctx, pool, investigation.String(), "Graph completeness")
	if _, err := pool.Exec(ctx, `
		insert into entities (id, entity_type, display_name)
		values ($1, 'person', 'Root'), ($2, 'person', 'Expanded')
	`, root, expanded); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into investigation_entities (investigation_id, entity_id, depth, inclusion_reason)
		values ($1, $2, 0, 'root'), ($1, $3, 1, 'expansion')
	`, investigation, root, expanded); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		update investigations set status = 'completed', stage = 'completed' where id = $1
	`, investigation); err != nil {
		t.Fatal(err)
	}

	store := NewInvestigationStore(pool)
	full, err := store.ReadGraph(ctx, investigation, 2, 1)
	if err != nil || full.Incomplete || len(full.Nodes) != 2 {
		t.Fatalf("complete graph = %+v, %v", full, err)
	}
	for _, bounds := range [][2]int{{2, 0}, {1, 1}} {
		partial, err := store.ReadGraph(ctx, investigation, bounds[0], bounds[1])
		if err != nil || !partial.Incomplete || len(partial.Nodes) != 1 || partial.Nodes[0].Entity.ID != root {
			t.Fatalf("graph with limit=%d depth=%d = %+v, %v", bounds[0], bounds[1], partial, err)
		}
	}
}

func addIndependentRelationshipSupport(t *testing.T, store *Store, personID, organizationID string) string {
	t.Helper()
	ctx := t.Context()
	investigationID, jobID := uuid.NewString(), uuid.NewString()
	seedDecisionTestInvestigation(t, ctx, store.db, investigationID, "Independent relationship evidence")
	seedSourceResultJob(t, ctx, store.db, jobID, investigationID, jobID)
	result := testSourceResultCommand(jobID, investigationID, 1, uuid.NewString())
	organizationRef := "independent-organization"
	run := &result.ProcessingRuns[0]
	personRef := run.Records[0].LocalRef
	run.Records = append(run.Records, ingestion.SourceRecord{
		LocalRef: organizationRef, ArtifactLocalRef: run.ArtifactLocalRef,
		RecordType: "organization", SchemaVersion: "organization/1", RawData: map[string]any{},
	})
	result.Claims = []ingestion.Claim{{
		ClaimKind: "relationship", SubjectLocalRef: personRef, ObjectLocalRef: &organizationRef,
		Predicate: "organization_role", RawValue: map[string]any{
			"from_role": "Director",
			"share":     json.Number("99.999999999999999"),
		},
		Qualifiers: map[string]any{}, ValidFromPrecision: "unknown", ValidToPrecision: "unknown",
		TemporalBasis: "unknown", EvidenceLocator: map[string]any{"json_pointer": "/role"},
	}}
	if outcome, err := store.ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result); err != nil || !outcome.Applied {
		t.Fatalf("ingest independent evidence: %+v, %v", outcome, err)
	}

	var runID string
	for _, mapping := range []struct{ ref, entityID string }{{personRef, personID}, {organizationRef, organizationID}} {
		var reviewID string
		if err := store.db.QueryRow(ctx, `
			select review.id, run.id
			from match_reviews as review
			join source_records as record on record.id = review.source_record_id
			join processing_runs as run on run.id = record.processing_run_id
			where run.source_job_result_id = $1 and record.local_ref = $2
		`, result.ID, mapping.ref).Scan(&reviewID, &runID); err != nil {
			t.Fatal(err)
		}
		candidateID := uuid.NewString()
		if _, err := store.db.Exec(ctx, `
			insert into match_candidates (
			    id, match_review_id, candidate_set_version, entity_id, score, recommendation, algorithm_version
			) values ($1, $2, 1, $3, 0.5, 'review', 'matcher/1')
		`, candidateID, reviewID, mapping.entityID); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DecideReview(ctx, investigations.ReviewDecisionCommand{
			ReviewID: reviewID, IdempotencyKey: uuid.NewString(), RequestHash: strings.Repeat("a", 64),
			ExpectedVersion: 1, Decision: "select_candidate", CandidateID: &candidateID,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return runID
}
