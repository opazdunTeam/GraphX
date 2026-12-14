//go:build integration

package postgres

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/ingestion"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/handlers"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/api/router"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/config"
)

func TestRevertResolutionPreservesIndependentEvidence(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := newReviewDecisionTestStore(t, pool)
	investigation := uuid.New()
	seedDecisionTestInvestigation(t, ctx, pool, investigation.String(), "Review revert fixture")
	graph := NewInvestigationStore(pool)
	evidence := NewEvidenceStore(pool)
	handler := handlers.New(nil, time.Second, config.Investigation{}, nil, nil, evidence, nil).
		WithReviewDecisions(store).WithReviews(store)
	httpAPI := router.NewRouter(slog.New(slog.NewTextHandler(io.Discard, nil)), handler)

	type mapping struct {
		reviewID, recordID, claimID uuid.UUID
	}
	ingest := func(name string, organizationHasName bool) (person, organization mapping) {
		t.Helper()
		job := uuid.NewString()
		seedSourceResultJob(t, ctx, pool, job, investigation.String(), job)
		result := testSourceResultCommand(job, investigation.String(), 1, uuid.NewString())
		run := &result.ProcessingRuns[0]
		personRef := run.Records[0].LocalRef
		run.Records[0].RawData["name"] = name
		orgRef := "organization"
		run.Records = append(run.Records, ingestion.SourceRecord{
			LocalRef: orgRef, ArtifactLocalRef: run.ArtifactLocalRef,
			RecordType: "organization", SchemaVersion: "organization/1",
			RawData: map[string]any{"name": "Fixture Organization"},
		})
		result.Claims[0].RawValue, result.Claims[0].NormalizedValue = name, strings.ToLower(name)
		identifier := result.Claims[0]
		identifier.Predicate, identifier.RawValue, identifier.NormalizedValue = "identifier:fixture", name, name
		orgName := result.Claims[0]
		orgName.SubjectLocalRef, orgName.RawValue, orgName.NormalizedValue = orgRef, name+" Organization", strings.ToLower(name)+" organization"
		relationship := result.Claims[0]
		relationship.ClaimKind, relationship.Predicate = "relationship", "organization_role"
		relationship.ObjectLocalRef, relationship.RawValue, relationship.NormalizedValue = &orgRef, "Director", nil
		relationship.EvidenceLocator = map[string]any{"json_pointer": "/role"}
		result.Claims = append(result.Claims, identifier, relationship)
		if organizationHasName {
			result.Claims = append(result.Claims, orgName)
		}
		outcome, err := store.ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result)
		if err != nil || !outcome.Applied {
			t.Fatalf("ingest fixture: %+v, %v", outcome, err)
		}
		for ref, target := range map[string]*mapping{personRef: &person, orgRef: &organization} {
			if err := pool.QueryRow(ctx, `
				select review.id, record.id from match_reviews review
				join source_records record on record.id = review.source_record_id
				join processing_runs run on run.id = record.processing_run_id
				where run.source_job_result_id = $1 and record.local_ref = $2
			`, result.ID, ref).Scan(&target.reviewID, &target.recordID); err != nil {
				t.Fatal(err)
			}
		}
		if err := pool.QueryRow(ctx, `
			select id from claims where subject_source_record_id = $1 and kind = 'relationship'
		`, person.recordID).Scan(&person.claimID); err != nil {
			t.Fatal(err)
		}
		return person, organization
	}
	decide := func(target mapping, entityID uuid.UUID, version int64) uuid.UUID {
		t.Helper()
		cmd := investigations.ReviewDecisionCommand{
			ReviewID: target.reviewID.String(), IdempotencyKey: uuid.NewString(),
			RequestHash: strings.Repeat("a", 64), ExpectedVersion: version, Decision: "none_of_above",
		}
		if entityID != uuid.Nil {
			candidateID := uuid.NewString()
			if _, err := pool.Exec(ctx, `
				insert into match_candidates (
					id, match_review_id, candidate_set_version, entity_id, score, recommendation, algorithm_version
				) values ($1, $2, 1, $3, 0.5, 'review', 'matcher/1')
				on conflict (match_review_id, candidate_set_version, entity_id) do nothing
			`, candidateID, target.reviewID, entityID); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(ctx, `
				select id from match_candidates
				where match_review_id = $1 and candidate_set_version = 1 and entity_id = $2
			`, target.reviewID, entityID).Scan(&candidateID); err != nil {
				t.Fatal(err)
			}
			cmd.Decision, cmd.CandidateID = "select_candidate", &candidateID
		}
		if _, err := store.DecideReview(ctx, cmd); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, "select entity_id from entity_records where source_record_id = $1 and active",
			target.recordID).Scan(&entityID); err != nil {
			t.Fatal(err)
		}
		return entityID
	}

	first, firstOrg := ingest("First Analyst", false)
	personID := decide(first, uuid.Nil, 1)
	orgID := decide(firstOrg, uuid.Nil, 1)
	second, secondOrg := ingest("Second Analyst", true)
	decide(second, personID, 1)
	decide(secondOrg, orgID, 1)
	otherInvestigation := uuid.New()
	seedDecisionTestInvestigation(t, ctx, pool, otherInvestigation.String(), "Shared graph fixture")
	if _, err := pool.Exec(ctx, `
		insert into investigation_entities (investigation_id, entity_id, inclusion_reason)
		values ($1, $2, 'root'), ($1, $3, 'resolution')
	`, otherInvestigation, personID, orgID); err != nil {
		t.Fatal(err)
	}

	var relationshipID uuid.UUID
	if err := pool.QueryRow(ctx, `
		select id from active_relationships where from_entity_id = $1 and to_entity_id = $2
	`, personID, orgID).Scan(&relationshipID); err != nil {
		t.Fatal(err)
	}
	details, err := graph.ReadRelationship(ctx, relationshipID, nil, 10)
	if err != nil || len(details.Evidence) != 2 {
		t.Fatalf("initial relationship: %+v, %v", details, err)
	}
	before, err := graph.ReadTimeline(ctx, investigation, nil, 30)
	if err != nil {
		t.Fatal(err)
	}
	sharedBefore, err := graph.ReadTimeline(ctx, otherInvestigation, nil, 30)
	if err != nil || len(sharedBefore.Items) != 2 {
		t.Fatalf("shared timeline before revert: %+v, %v", sharedBefore, err)
	}

	post := func(target mapping, key uuid.UUID, version int, reason string, wantStatus int) []byte {
		t.Helper()
		body, err := json.Marshal(map[string]any{"expected_version": version, "reason": reason})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/reviews/%s/decision/revert", target.reviewID), bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key.String())
		res := httptest.NewRecorder()
		httpAPI.ServeHTTP(res, req)
		if res.Code != wantStatus {
			t.Fatalf("revert HTTP status = %d, want %d: %s", res.Code, wantStatus, res.Body)
		}
		return res.Body.Bytes()
	}
	get := func(target string, wantStatus int) []byte {
		t.Helper()
		res := httptest.NewRecorder()
		httpAPI.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/api/v1"+target, nil))
		if res.Code != wantStatus {
			t.Fatalf("GET %s: %d, want %d: %s", target, res.Code, wantStatus, res.Body)
		}
		return res.Body.Bytes()
	}

	key := uuid.New()
	post(first, uuid.New(), 2, "\u0085\u00a0", http.StatusBadRequest)
	firstBody := post(first, key, 2, "Incorrect attribution", http.StatusOK)
	replay := post(first, key, 2, "Incorrect attribution", http.StatusOK)
	if !bytes.Equal(firstBody, replay) {
		t.Fatalf("replay changed response: %s / %s", firstBody, replay)
	}
	for _, invalid := range []struct {
		key          uuid.UUID
		version      int
		reason, code string
	}{
		{key, 2, "Different request", "IDEMPOTENCY_CONFLICT"},
		{uuid.New(), 2, "Stale request", "STALE_REVIEW_VERSION"},
		{uuid.New(), 3, "Already open", "REVIEW_NOT_DECIDED"},
	} {
		var problem struct{ Code string }
		body := post(first, invalid.key, invalid.version, invalid.reason, http.StatusConflict)
		if err := json.Unmarshal(body, &problem); err != nil || problem.Code != invalid.code {
			t.Fatalf("revert problem = %s, expected %s, %v", body, invalid.code, err)
		}
	}
	var review struct {
		Status      string
		LockVersion int `json:"lock_version"`
		Decision    json.RawMessage
		History     []struct {
			ID         uuid.UUID
			Decision   string
			Supersedes uuid.UUID `json:"supersedes_decision_id"`
			Reason     string
			CreatedAt  time.Time `json:"created_at"`
		} `json:"decision_history"`
	}
	if err := json.Unmarshal(firstBody, &review); err != nil || review.Status != "open" ||
		review.LockVersion != 3 || string(review.Decision) != "null" || len(review.History) != 2 ||
		review.History[1].Decision != "revert" || review.History[1].Supersedes != review.History[0].ID ||
		review.History[1].Reason != "Incorrect attribution" {
		t.Fatalf("reopened review = %s, %v", firstBody, err)
	}
	var active bool
	var closedAt time.Time
	if err := pool.QueryRow(ctx, `
		select active, unlinked_at from entity_records where match_decision_id = $1
	`, review.History[0].ID).Scan(&active, &closedAt); err != nil || active || !closedAt.Equal(review.History[1].CreatedAt) {
		t.Fatalf("original link: %t / %s, %v", active, closedAt, err)
	}

	details, err = graph.ReadRelationship(ctx, relationshipID, nil, 10)
	if err != nil || len(details.Evidence) != 1 || details.Evidence[0].ClaimID != second.claimID {
		t.Fatalf("surviving support: %+v, %v", details, err)
	}
	assertCard := func(displayName string, hasProjections bool) {
		t.Helper()
		card, err := store.ReadEntity(ctx, personID)
		if err != nil {
			t.Fatal(err)
		}
		var names []struct{ Raw string }
		var identifiers []struct{ Value string }
		if err := json.Unmarshal(card.Names, &names); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(card.Identifiers, &identifiers); err != nil {
			t.Fatal(err)
		}
		if card.DisplayName != displayName {
			t.Fatalf("entity name = %q, want %q", card.DisplayName, displayName)
		}
		if hasProjections {
			if len(names) != 1 || names[0].Raw != displayName ||
				len(identifiers) != 1 || identifiers[0].Value != displayName {
				t.Fatalf("entity projections after first revoke: %s / %s", card.Names, card.Identifiers)
			}
		} else if len(names) != 0 || len(identifiers) != 0 {
			t.Fatalf("entity projections after last revoke: %s / %s", card.Names, card.Identifiers)
		}
	}
	assertCard("Second Analyst", true)
	after, err := graph.ReadTimeline(ctx, investigation, nil, 30)
	if err != nil || after.Version <= before.Version || len(after.Items) != 1 || after.Items[0].Evidence.ClaimID != second.claimID {
		t.Fatalf("timeline after first revoke: %+v, %v", after, err)
	}
	sharedAfter, err := graph.ReadTimeline(ctx, otherInvestigation, nil, 30)
	if err != nil || sharedAfter.Version <= sharedBefore.Version ||
		len(sharedAfter.Items) != 1 || sharedAfter.Items[0].Evidence.ClaimID != second.claimID {
		t.Fatalf("shared timeline after first revoke: %+v, %v", sharedAfter, err)
	}

	post(second, uuid.New(), 2, "Remove last support", http.StatusOK)
	if _, err := graph.ReadRelationship(ctx, relationshipID, nil, 10); !errors.Is(err, apperrors.ErrNotFound) {
		t.Fatalf("relationship with no support: %v", err)
	}
	snapshot, err := graph.ReadGraph(ctx, investigation, 20, 2)
	if err != nil || len(snapshot.Relationships) != 0 || len(snapshot.Nodes) != 1 || snapshot.Nodes[0].Entity.ID != orgID {
		t.Fatalf("graph after last revoke: %+v, %v", snapshot, err)
	}
	var projectionStatus string
	if err := pool.QueryRow(ctx, "select status from relationship_projection_states where id = $1", relationshipID).
		Scan(&projectionStatus); err != nil || projectionStatus != "superseded" {
		t.Fatalf("relationship status: %q, %v", projectionStatus, err)
	}
	assertCard("Person without a reported name", false)
	afterLastRevert, err := graph.ReadStatus(ctx, investigation, &personID)
	if err != nil || afterLastRevert.MemberEntityActive == nil || *afterLastRevert.MemberEntityActive {
		t.Fatalf("membership after last revoke: %+v, %v", afterLastRevert, err)
	}
	for _, claimID := range []uuid.UUID{first.claimID, second.claimID} {
		if found, err := evidence.ReadClaimEvidence(ctx, claimID); err != nil || found.Claim.ID != claimID {
			t.Fatalf("original claim %s: %+v, %v", claimID, found, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		update processing_runs set active = false where id = (
			select processing_run_id from source_records where id = $1
		)
	`, secondOrg.recordID); err != nil {
		t.Fatal(err)
	}
	archive := post(secondOrg, uuid.New(), 2, "Unlink an archived record", http.StatusOK)
	var archiveState struct {
		SourceActive *bool `json:"source_active"`
	}
	if err := json.Unmarshal(archive, &archiveState); err != nil ||
		archiveState.SourceActive == nil || *archiveState.SourceActive {
		t.Fatalf("archive review source state: %s, %v", archive, err)
	}
	if _, err := store.DecideReview(ctx, investigations.ReviewDecisionCommand{
		ReviewID: secondOrg.reviewID.String(), IdempotencyKey: uuid.NewString(),
		RequestHash: strings.Repeat("a", 64), ExpectedVersion: 3, Decision: "none_of_above",
	}); !errors.Is(err, investigations.ErrReviewSourceInactive) {
		t.Fatalf("new decision for archived record: %v", err)
	}
	originalRevertVersion := 2
	originalRevertKey := uuid.New()
	originalRevertReason := "Remove the last active organization name"
	organizationRevert := post(firstOrg, originalRevertKey, originalRevertVersion, originalRevertReason, http.StatusOK)
	var organizationReview struct {
		HasRelatedEvidence bool `json:"has_related_evidence"`
		SourceRecord       struct {
			Attributes []json.RawMessage
		} `json:"source_record"`
	}
	if err := json.Unmarshal(organizationRevert, &organizationReview); err != nil ||
		!organizationReview.HasRelatedEvidence || len(organizationReview.SourceRecord.Attributes) != 0 {
		t.Fatalf("role-only review: %s, %v", organizationRevert, err)
	}
	for _, mapping := range []mapping{first, firstOrg} {
		var related struct {
			Items []struct {
				ID  uuid.UUID `json:"claim_id"`
				URL string    `json:"evidence_url"`
			}
		}
		body := get("/reviews/"+mapping.reviewID.String()+"/related-evidence", http.StatusOK)
		if err := json.Unmarshal(body, &related); err != nil || len(related.Items) != 1 ||
			related.Items[0].ID != first.claimID {
			t.Fatalf("relationship evidence from %s: %s, %v", mapping.recordID, body, err)
		}
		var proof struct {
			Claim   struct{ ID uuid.UUID }
			Locator map[string]any `json:"evidence_locator"`
		}
		body = get(strings.TrimPrefix(related.Items[0].URL, "/api/v1"), http.StatusOK)
		if err := json.Unmarshal(body, &proof); err != nil || proof.Claim.ID != first.claimID ||
			proof.Locator["json_pointer"] != "/role" {
			t.Fatalf("original relationship proof: %s, %v", body, err)
		}
	}
	organization, err := store.ReadEntity(ctx, orgID)
	if err != nil || organization.DisplayName != "Organization without a reported name" ||
		string(organization.Names) != "[]" {
		t.Fatalf("organization after last active mapping was reverted: %+v, %v", organization, err)
	}
	var beforeEnrichment, afterEnrichment int
	enrichmentCountSQL := "select count(*) from source_jobs where investigation_id = $1 and purpose = 'enrichment'"
	if err := pool.QueryRow(ctx, enrichmentCountSQL, investigation).Scan(&beforeEnrichment); err != nil {
		t.Fatal(err)
	}
	decide(first, personID, 3)
	status, err := graph.ReadStatus(ctx, investigation, &personID)
	if err != nil || status.RootEntityID == nil || *status.RootEntityID != personID ||
		status.MemberEntityActive == nil || !*status.MemberEntityActive {
		t.Fatalf("status after replacement: %+v, %v", status, err)
	}
	if err := pool.QueryRow(ctx, enrichmentCountSQL, investigation).Scan(&afterEnrichment); err != nil ||
		afterEnrichment <= beforeEnrichment {
		t.Fatalf("enrichment jobs after reselecting root: %d → %d, %v", beforeEnrichment, afterEnrichment, err)
	}

	third, _ := ingest("Third Analyst", true)
	otherPerson := decide(third, uuid.Nil, 1)
	post(first, uuid.New(), 4, "Keep the other resolved subject as root", http.StatusOK)
	decide(first, personID, 5)
	status, err = graph.ReadStatus(ctx, investigation, &personID)
	if err != nil || status.RootEntityID == nil || *status.RootEntityID != otherPerson {
		t.Fatalf("relink displaced the oldest active subject: %+v, %v", status, err)
	}
	var finalEnrichment int
	if err := pool.QueryRow(ctx, enrichmentCountSQL, investigation).Scan(&finalEnrichment); err != nil ||
		finalEnrichment != afterEnrichment {
		t.Fatalf("enrichment jobs after root was already present: %d → %d, %v", afterEnrichment, finalEnrichment, err)
	}
	if _, err := pool.Exec(ctx, `
		update processing_runs set active = false where id = (
			select processing_run_id from source_records where id = $1
		)
	`, third.recordID); err != nil {
		t.Fatal(err)
	}
	retiredPerson, err := store.ReadEntity(ctx, otherPerson)
	if err != nil || retiredPerson.DisplayName != "Person without a reported name" ||
		string(retiredPerson.Names) != "[]" || string(retiredPerson.Identifiers) != "[]" {
		t.Fatalf("entity after its source run was retired: %+v, %v", retiredPerson, err)
	}

	{
		var latest []byte
		lastKey, lastReason := uuid.New(), strings.Repeat("я", 2000)
		const lastVersion = 24
		for version := 3; version < lastVersion; version += 2 {
			decide(firstOrg, orgID, int64(version))
			key, reason := uuid.New(), fmt.Sprintf("Revert version %d", version+1)
			if version+1 == lastVersion {
				key, reason = lastKey, lastReason
			}
			latest = post(firstOrg, key, version+1, reason, http.StatusOK)
		}
		type historyEntry struct {
			ID         uuid.UUID
			Decision   string
			Reason     string
			Supersedes *uuid.UUID `json:"supersedes_decision_id"`
		}
		var detail struct {
			History []historyEntry `json:"decision_history"`
			Next    *uuid.UUID     `json:"decision_history_cursor"`
		}
		if err := json.Unmarshal(latest, &detail); err != nil || len(detail.History) != 20 ||
			detail.Next == nil || *detail.Next != detail.History[0].ID ||
			detail.History[19].Decision != "revert" || detail.History[19].Reason != lastReason {
			t.Fatalf("bounded history len=%d cursor=%v, %v", len(detail.History), detail.Next, err)
		}
		// Appending a new decision moves the latest page but leaves any older cursor and replay pinned.
		decide(firstOrg, orgID, lastVersion+1)
		var refreshed struct {
			History []historyEntry `json:"decision_history"`
		}
		if body := get("/reviews/"+firstOrg.reviewID.String(), http.StatusOK); json.Unmarshal(body, &refreshed) != nil ||
			len(refreshed.History) != 20 || refreshed.History[19].Decision != "select_candidate" {
			t.Fatalf("review detail after new decision: %s", body)
		}
		var older struct {
			Items []historyEntry
			Next  *uuid.UUID `json:"next_cursor"`
		}
		body := get("/reviews/"+firstOrg.reviewID.String()+"/history?cursor="+detail.Next.String(), http.StatusOK)
		if err := json.Unmarshal(body, &older); err != nil || len(older.Items) != 4 ||
			older.Next != nil || detail.History[0].Supersedes == nil ||
			*detail.History[0].Supersedes != older.Items[0].ID ||
			older.Items[3].Supersedes != nil || older.Items[2].Reason != originalRevertReason {
			t.Fatalf("older history: %s, %v", body, err)
		}
		get("/reviews/"+first.reviewID.String()+"/history?cursor="+detail.Next.String(), http.StatusNotFound)
		if replay := post(firstOrg, lastKey, lastVersion, lastReason, http.StatusOK); !bytes.Equal(replay, latest) {
			t.Fatal("replay changed after a new decision was appended")
		}
		if replay := post(firstOrg, originalRevertKey, originalRevertVersion, originalRevertReason, http.StatusOK); !bytes.Equal(replay, organizationRevert) {
			t.Fatal("earlier replay grew with the history")
		}
	}

	if _, err := pool.Exec(ctx, `
		insert into claims (
			id, subject_source_record_id, object_source_record_id, kind, predicate, raw_value,
			valid_from_precision, valid_to_precision, temporal_basis, evidence_locator,
			parser_version, mapping_version, normalization_version
		)
		select gen_random_uuid(), case when events.n = 21 then object_source_record_id else subject_source_record_id end,
			object_source_record_id, 'event', 'role_change', raw_value,
			'unknown', 'unknown', 'unknown', evidence_locator, parser_version, mapping_version, normalization_version
		from claims cross join generate_series(1, 21) as events(n) where id = $1
	`, first.claimID); err != nil {
		t.Fatal(err)
	}
	type evidencePage struct {
		Items []struct {
			ID uuid.UUID `json:"claim_id"`
		}
		Next *uuid.UUID `json:"next_cursor"`
	}
	path := "/reviews/" + firstOrg.reviewID.String() + "/related-evidence"
	var firstPage, lastPage evidencePage
	if body := get(path, http.StatusOK); json.Unmarshal(body, &firstPage) != nil || len(firstPage.Items) != 20 ||
		firstPage.Next == nil || *firstPage.Next != firstPage.Items[19].ID {
		t.Fatalf("first page of related evidence: %s", body)
	}
	if body := get(path+"?cursor="+firstPage.Next.String(), http.StatusOK); json.Unmarshal(body, &lastPage) != nil ||
		len(lastPage.Items) != 2 || lastPage.Next != nil {
		t.Fatalf("last page of related evidence: %s", body)
	}
	seen := make(map[uuid.UUID]bool)
	for _, entry := range append(firstPage.Items, lastPage.Items...) {
		if seen[entry.ID] {
			t.Fatalf("related evidence repeated across pages: %s", entry.ID)
		}
		seen[entry.ID] = true
	}
	if !seen[first.claimID] {
		t.Fatal("original relationship evidence is missing from the pages")
	}
	get("/reviews/"+secondOrg.reviewID.String()+"/related-evidence?cursor="+firstPage.Next.String(), http.StatusNotFound)

	if _, err := pool.Exec(ctx, `
		update investigations set status = 'completed', stage = 'completed', completed_at = now()
		where id = $1
	`, investigation); err != nil {
		t.Fatal(err)
	}
	post(firstOrg, uuid.New(), 26, "Correct a decision in a completed investigation", http.StatusOK)
	var closedReview struct {
		Status               string
		InvestigationRunning *bool `json:"investigation_running"`
	}
	if body := get("/reviews/"+firstOrg.reviewID.String(), http.StatusOK); json.Unmarshal(body, &closedReview) != nil ||
		closedReview.Status != "open" || closedReview.InvestigationRunning == nil || *closedReview.InvestigationRunning {
		t.Fatalf("reopened review in a completed investigation: %s", body)
	}
	closedStatus, err := graph.ReadStatus(ctx, investigation, nil)
	if err != nil || closedStatus.Status != "completed" ||
		closedStatus.PendingReviewCount != 0 || closedStatus.ReviewCount == 0 {
		t.Fatalf("actionable review count in a completed investigation: %+v, %v", closedStatus, err)
	}
}
