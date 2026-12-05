//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/opazdunTeam/GraphX/apps/api/internal/ingestion"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/matching"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/rabbitmq"
)

func TestGenerateMatchReviewPersistsOrderedCandidateEvidence(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(pool.Close)
	store := NewStore(pool)

	exactIdentifierEntityID := seedMatchableEntity(t, ctx, pool, store,
		"Candidate with exact identifier", "Different Person", "registry", "ID-42")
	nameOnlyEntityID := seedMatchableEntity(t, ctx, pool, store,
		"Candidate with exact name", "Example Person", "registry", "ID-99")

	investigationID, jobID := uuid.NewString(), uuid.NewString()
	seedRunningInvestigation(t, ctx, pool, investigationID, "Generate match candidates")
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	result := testSourceResultWithNameAndIdentifier(jobID, investigationID, "Example Person", "registry", "ID-42")
	outcome, err := store.ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result)
	if err != nil {
		t.Fatalf("ApplySourceResult() error = %v", err)
	}
	if !outcome.Applied {
		t.Fatalf("ApplySourceResult() outcome = %#v, want applied result", outcome)
	}

	var sourceRecordID, reviewID, algorithmVersion string
	if err := pool.QueryRow(ctx, `
		select record.id, review.id, review.algorithm_version
		from source_records record
		join processing_runs run on run.id = record.processing_run_id
		join match_reviews review on review.source_record_id = record.id
		where run.source_job_result_id = $1
	`, result.ID).Scan(&sourceRecordID, &reviewID, &algorithmVersion); err != nil {
		t.Fatalf("read generated match review: %v", err)
	}
	if algorithmVersion != matching.AlgorithmVersion4 {
		t.Fatalf("review algorithm version = %q, want %q", algorithmVersion, matching.AlgorithmVersion4)
	}

	rows, err := pool.Query(ctx, `
		select candidate.entity_id::text, candidate.candidate_rank, candidate.score,
			candidate.features::text, candidate.conflicts::text,
			candidate.recommendation, candidate.algorithm_version
		from match_candidates candidate
		where candidate.match_review_id = $1
		order by candidate.candidate_rank
	`, reviewID)
	if err != nil {
		t.Fatalf("read generated candidates: %v", err)
	}
	defer rows.Close()
	type persistedCandidate struct {
		entityID         string
		rank             int
		score            float64
		features         []matching.ScoreComponent
		conflicts        []string
		recommendation   string
		algorithmVersion string
	}
	var candidates []persistedCandidate
	for rows.Next() {
		var candidate persistedCandidate
		var featuresJSON, conflictsJSON string
		if err := rows.Scan(
			&candidate.entityID, &candidate.rank, &candidate.score,
			&featuresJSON, &conflictsJSON, &candidate.recommendation, &candidate.algorithmVersion,
		); err != nil {
			t.Fatalf("scan generated candidate: %v", err)
		}
		if err := json.Unmarshal([]byte(featuresJSON), &candidate.features); err != nil {
			t.Fatalf("decode candidate features: %v", err)
		}
		if err := json.Unmarshal([]byte(conflictsJSON), &candidate.conflicts); err != nil {
			t.Fatalf("decode candidate conflicts: %v", err)
		}
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate generated candidates: %v", err)
	}
	if len(candidates) != 2 {
		t.Fatalf("persisted candidates = %d, want 2", len(candidates))
	}
	if candidates[0].entityID != exactIdentifierEntityID || candidates[0].rank != 1 {
		t.Fatalf("first candidate = %#v, want exact-identifier candidate ranked first", candidates[0])
	}
	if candidates[1].entityID != nameOnlyEntityID || candidates[1].rank != 2 {
		t.Fatalf("second candidate = %#v, want name-only candidate ranked second", candidates[1])
	}
	if !reflect.DeepEqual(candidates[1].conflicts, []string{"conflicting_identifier:registry::"}) {
		t.Fatalf("persisted conflicts = %v, want registry identifier conflict", candidates[1].conflicts)
	}
	if candidates[0].recommendation != "review" || candidates[1].recommendation != "review" {
		t.Fatalf("candidate generation made an identity decision: %#v", candidates)
	}
	if candidates[0].algorithmVersion != matching.AlgorithmVersion4 ||
		candidates[1].algorithmVersion != matching.AlgorithmVersion4 {
		t.Fatalf("candidate algorithm versions = %#v", candidates)
	}
	var decisions int
	if err := pool.QueryRow(ctx, `
		select count(*) from match_decisions where match_review_id = $1
	`, reviewID).Scan(&decisions); err != nil {
		t.Fatalf("count generated review decisions: %v", err)
	}
	if decisions != 0 {
		t.Fatalf("generated review has %d decisions, want none", decisions)
	}
	if sourceRecordID == "" {
		t.Fatal("generated review has no source record")
	}
	query := matching.Query{
		EntityType:  "person",
		Identifiers: []matching.Identifier{{Type: " registry ", Value: " ID-42 "}},
	}
	historical, err := store.SearchCandidates(ctx, query, matching.Version1CandidateConfig())
	if err != nil || len(historical) != 0 {
		t.Fatalf("legacy search with untrimmed identifier: %v, %v", historical, err)
	}
	direct, err := store.SearchCandidates(ctx, query, matching.Version2CandidateConfig())
	if err != nil || len(direct) != 1 || direct[0].EntityID != exactIdentifierEntityID {
		t.Fatalf("search with untrimmed identifier: %v, %v", direct, err)
	}
}

func TestIngestionCandidateGenerationUsesWeakVersionedNameVariants(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(pool.Close)
	store := NewStore(pool)

	entityID := seedMatchableEntity(t, ctx, pool, store,
		"latin transliteration candidate", "Ivanov Ivan", "registry", "IV-42")
	investigationID, jobID := uuid.NewString(), uuid.NewString()
	seedRunningInvestigation(t, ctx, pool, investigationID, "Search name variants")
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	result := testSourceResultWithNameAndIdentifier(jobID, investigationID, "Иванов Иван", "", "")
	if _, err := store.ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result); err != nil {
		t.Fatalf("ApplySourceResult() error = %v", err)
	}

	var score float64
	var featuresJSON, recommendation string
	if err := pool.QueryRow(ctx, `
		select candidate.score, candidate.features::text, candidate.recommendation
		from processing_runs run
		join source_records record on record.processing_run_id = run.id
		join match_reviews review on review.source_record_id = record.id
		join match_candidates candidate on candidate.match_review_id = review.id
		where run.source_job_result_id = $1 and candidate.entity_id = $2
	`, result.ID, entityID).Scan(&score, &featuresJSON, &recommendation); err != nil {
		t.Fatalf("read transliteration candidate: %v", err)
	}
	var features []matching.ScoreComponent
	if err := json.Unmarshal([]byte(featuresJSON), &features); err != nil {
		t.Fatalf("decode variant candidate features: %v", err)
	}
	if score > 0.79 || recommendation != "review" {
		t.Fatalf("variant candidate score/recommendation = %v/%q, want weak review", score, recommendation)
	}
	var variantFeatureFound bool
	for _, feature := range features {
		if feature.Name == "exact_name" {
			t.Fatal("transliterated name was recorded as an exact-name match")
		}
		if feature.Name == "weak_name_variant_similarity" {
			variantFeatureFound = true
			if feature.VariantType != matching.NameVariantTransliteration ||
				feature.VariantVersion != matching.NameVariantVersion {
				t.Fatalf("persisted variant feature = %#v", feature)
			}
		}
	}
	if !variantFeatureFound {
		t.Fatalf("persisted candidate features = %#v, missing weak variant evidence", features)
	}
}

func TestIngestionAppliesEligibleAutomaticReviewDecision(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	registry, err := rabbitmq.NewSchemaRegistry(filepath.Join("..", "..", "..", "..", "..", "..", "contracts", "schemas"))
	if err != nil {
		t.Fatal(err)
	}
	factory, err := rabbitmq.NewSourceCollectOutboxFactory(registry)
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool).WithEnrichmentFactory(factory)

	const name, date = "Carol Graphx", "1966-04-02"
	entityID := seedGoldenMatchCandidate(t, ctx, pool, store, goldenCandidateRecord{
		ID: "auto-link", Type: "person", Name: name, DateOfBirth: date,
	}, "auto-link-integration")

	for _, tt := range []struct {
		name                    string
		identifier              any
		qualifiers              map[string]any
		predicate               string
		rawName                 any
		normalizedName          any
		rawBirthDate            string
		extraRawBirthDate       string
		noStrongName            bool
		wantVariant             bool
		legacyIgnoresIdentifier bool
		recommendation          string
		conflicts               string
	}{
		{name: "strong evidence", recommendation: matching.RecommendationAutoLink, conflicts: "[]"},
		{name: "normalized name without raw value", normalizedName: "carol graphx",
			recommendation: matching.RecommendationAutoLink, conflicts: "[]"},
		{name: "consistent full name variant", rawName: "Graphx   Carol", normalizedName: "graphx  carol",
			wantVariant: true, recommendation: matching.RecommendationAutoLink, conflicts: "[]"},
		{name: "equivalent original name spacing", rawName: "Carol   Graphx", normalizedName: "carol  graphx",
			recommendation: matching.RecommendationAutoLink, conflicts: "[]"},
		{name: "conflicting raw name variant", rawName: "Graphx Carol", normalizedName: "other subject",
			noStrongName: true, wantVariant: true, recommendation: "review", conflicts: `["conflicting_query_name_representations"]`},
		{name: "conflicting normalized name", rawName: "Other Subject", normalizedName: "carol graphx",
			noStrongName: true, recommendation: "review", conflicts: `["conflicting_query_name_representations"]`},
		{name: "raw name without normalized value", rawName: "Graphx Carol",
			noStrongName: true, wantVariant: true, recommendation: "review", conflicts: "[]"},
		{name: "nontext raw name", rawName: []string{"Other Subject"}, normalizedName: "carol graphx",
			noStrongName: true, recommendation: "review", conflicts: `["conflicting_query_name_representations"]`},
		{name: "nontext normalized name", rawName: "Graphx Carol", normalizedName: []string{"Other Subject"},
			noStrongName: true, wantVariant: true, recommendation: "review", conflicts: `["conflicting_query_name_representations"]`},
		{name: "conflicting raw birth date in one claim", rawBirthDate: "1966-04-03",
			recommendation: "review", conflicts: `["conflicting_query_date_of_birth"]`},
		{name: "additional raw-only birth date", extraRawBirthDate: "1966-04-03",
			recommendation: "review", conflicts: `["conflicting_query_date_of_birth"]`},
		{name: "numeric identifier", identifier: 123, recommendation: "review", conflicts: `["unusable_query_identifier"]`},
		{name: "empty identifier", identifier: " ", recommendation: "review", conflicts: `["unusable_query_identifier"]`},
		{name: "unusable identifier marker", identifier: "123", qualifiers: map[string]any{"identifier_type": 7},
			recommendation: "review", conflicts: `["unusable_query_identifier"]`},
		{name: "unusable identifier namespace", identifier: "123", qualifiers: map[string]any{"identifier_type": "registry", "issuer": 7},
			recommendation: "review", conflicts: `["unusable_query_identifier"]`},
		{name: "contradictory namespace markers", identifier: "123", predicate: "identifier:other",
			recommendation: "review", conflicts: `["unusable_query_identifier"]`},
		{name: "identifier marker outside float64 range", identifier: "123", qualifiers: map[string]any{"identifier_type": json.Number("1e400")},
			recommendation: "review", conflicts: `["unusable_query_identifier"]`},
		{name: "unrelated qualifier outside float64 range", identifier: "123",
			qualifiers:              map[string]any{"identifier_type": "registry", "extra": json.Number("1e400")},
			legacyIgnoresIdentifier: true,
			recommendation:          matching.RecommendationAutoLink, conflicts: "[]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			investigationID, jobID := uuid.NewString(), uuid.NewString()
			seedDecisionTestInvestigation(t, ctx, pool, investigationID, "Automatic match recommendation")
			seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
			result := testSourceResultWithNameAndIdentifier(jobID, investigationID, name, "", "")
			if tt.rawName != nil || tt.normalizedName != nil {
				result.Claims[0].RawValue = tt.rawName
				result.Claims[0].NormalizedValue = tt.normalizedName
			}
			rawDate := tt.rawBirthDate
			if rawDate == "" {
				rawDate = date
			}
			localRef := result.ProcessingRuns[0].Records[0].LocalRef
			result.Claims = append(result.Claims, testMatchingDateClaim(localRef, "date_of_birth", rawDate, date))
			if tt.extraRawBirthDate != "" {
				result.Claims = append(result.Claims, testMatchingDateClaim(localRef, "date_of_birth", tt.extraRawBirthDate, nil))
			}
			if tt.identifier != nil {
				qualifiers := tt.qualifiers
				if qualifiers == nil {
					qualifiers = map[string]any{"identifier_type": "registry"}
				}
				predicate := tt.predicate
				if predicate == "" {
					predicate = "identifier"
				}
				result.Claims = append(result.Claims, ingestion.Claim{
					ClaimKind:          "attribute",
					SubjectLocalRef:    result.ProcessingRuns[0].Records[0].LocalRef,
					Predicate:          predicate,
					RawValue:           tt.identifier,
					NormalizedValue:    tt.identifier,
					Qualifiers:         qualifiers,
					ValidFromPrecision: "unknown",
					ValidToPrecision:   "unknown",
					TemporalBasis:      "unknown",
					EvidenceLocator:    map[string]any{"json_pointer": "/identifier"},
				})
			}
			if _, err := store.ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result); err != nil {
				t.Fatalf("ingest matching source record: %v", err)
			}
			var sourceRecordID, status, recommendation, features, conflicts string
			var decisions, links int
			err = pool.QueryRow(ctx, `
		select record.id, review.status, candidate.recommendation, candidate.features::text, candidate.conflicts::text,
			(select count(*) from match_decisions where match_review_id = review.id),
			(select count(*) from entity_records where source_record_id = record.id)
		from source_records record
		join processing_runs run on run.id = record.processing_run_id
		join match_reviews review on review.source_record_id = record.id
		join match_candidates candidate on candidate.match_review_id = review.id
		where run.source_job_result_id = $1 and candidate.entity_id = $2
	`, result.ID, entityID).Scan(&sourceRecordID, &status, &recommendation, &features, &conflicts, &decisions, &links)
			if err != nil {
				t.Fatal(err)
			}
			hasStrongName := strings.Contains(features, matching.ExactFullNameAndBirthDate)
			wantStatus, wantDecisions, wantLinks := "open", 0, 0
			if tt.recommendation == matching.RecommendationAutoLink {
				wantStatus, wantDecisions, wantLinks = "decided", 1, 1
			}
			if status != wantStatus || recommendation != tt.recommendation ||
				decisions != wantDecisions || links != wantLinks ||
				conflicts != tt.conflicts || hasStrongName == tt.noStrongName ||
				(tt.wantVariant && !strings.Contains(features, "weak_name_variant_similarity")) {
				t.Fatalf("unexpected review status=%s recommendation=%s features=%s conflicts=%s decisions=%d links=%d",
					status, recommendation, features, conflicts, decisions, links)
			}
			if tt.legacyIgnoresIdentifier {
				legacy, _, _, err := loadMatchingQuery(ctx, pool, sourceRecordID, matching.Version3CandidateConfig())
				if err != nil || len(legacy.Identifiers) != 0 {
					t.Fatalf("legacy identifier parsing: got %d identifiers, error %v", len(legacy.Identifiers), err)
				}
				current, _, _, err := loadMatchingQuery(ctx, pool, sourceRecordID, matching.CurrentCandidateConfig())
				if err != nil || len(current.Identifiers) != 1 || current.Identifiers[0].Type != "registry" {
					t.Fatalf("current identifier parsing: got %v, error %v", current.Identifiers, err)
				}
			}
		})
	}
	for _, tt := range []struct {
		name       string
		identifier matching.Identifier
	}{
		{name: "direct lookup with empty ID value", identifier: matching.Identifier{Type: "registry", Value: " "}},
		{name: "direct lookup with empty ID type", identifier: matching.Identifier{Type: " ", Value: "123"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			candidates, err := store.SearchCandidates(ctx, matching.Query{
				EntityType: "person", Names: []string{strings.ToLower(name)},
				Dates: map[string]string{"date_of_birth": date}, Identifiers: []matching.Identifier{tt.identifier},
			}, matching.CurrentCandidateConfig())
			if err != nil {
				t.Fatal(err)
			}
			if len(candidates) != 1 || candidates[0].EntityID != entityID ||
				candidates[0].Recommendation != "review" ||
				!reflect.DeepEqual(candidates[0].Conflicts, []string{"unusable_query_identifier"}) {
				t.Fatalf("unexpected lookup result: %#v", candidates)
			}
		})
	}
}

func TestAutomaticRecommendationChecksCandidateEvidence(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := NewStore(pool)
	initials := matching.NameVariantInitials

	for _, tt := range []struct {
		id                       string
		entityName               string
		queryName                string
		projectionRawName        string
		projectionNormalizedName string
		projectionVariant        *string
		rawBirthDate             string
		extraRawBirthDate        string
		wantBirthConflict        bool
		sourceType               string
		omitBirthDate            bool
	}{
		{id: "candidate-initial", entityName: "ẞ Graphx", queryName: "ss graphx"},
		{id: "query-initial", entityName: "Ss Candors", queryName: "ẞ Candors"},
		{id: "conflicting-projection", entityName: "Rollins Shines", queryName: "rollins shines", projectionRawName: "Other Subject"},
		{id: "projection-disagrees-with-originating-claim", entityName: "Opal Reed", queryName: "fiona moore",
			projectionRawName: "Fiona Moore", projectionNormalizedName: "fiona moore"},
		{id: "variant-projection", entityName: "Madden Page", queryName: "madden page", projectionVariant: &initials},
		{id: "conflicting-candidate-raw-birth-date", entityName: "Tracy Berrin", queryName: "tracy berrin",
			rawBirthDate: "1978-04-05", wantBirthConflict: true},
		{id: "additional-candidate-raw-birth-date", entityName: "Marlow Gray", queryName: "marlow gray",
			extraRawBirthDate: "1978-04-05", wantBirthConflict: true},
		{id: "candidate-evidence-from-incompatible-type", entityName: "Marley Solis", queryName: "marley solis",
			sourceType: "organization"},
		{id: "candidate-incompatible-type-without-birth-date", entityName: "Meredith Bryan", queryName: "meredith bryan",
			sourceType: "organization", omitBirthDate: true},
	} {
		t.Run(tt.id, func(t *testing.T) {
			const date = "1978-04-04"
			jurisdiction := "automatic-name-projection:" + tt.id
			sourceType := tt.sourceType
			if sourceType == "" {
				sourceType = "person"
			}
			candidateDate := date
			if tt.omitBirthDate {
				candidateDate = ""
			}
			entityID := seedGoldenMatchCandidate(t, ctx, pool, store, goldenCandidateRecord{
				ID: tt.id, Type: sourceType, Name: tt.entityName, DateOfBirth: candidateDate, projectionEntityType: "person",
				projectionRawName: tt.projectionRawName, projectionNormalizedName: tt.projectionNormalizedName,
				projectionVariant: tt.projectionVariant,
				rawBirthDate:      tt.rawBirthDate, extraRawBirthDate: tt.extraRawBirthDate,
			}, jurisdiction)
			candidates, err := store.SearchCandidates(ctx, matching.Query{
				EntityType: "person", Names: []string{tt.queryName}, Jurisdiction: jurisdiction,
				Dates: map[string]string{"date_of_birth": date},
			}, matching.CurrentCandidateConfig())
			if err != nil {
				t.Fatal(err)
			}
			if len(candidates) != 1 || candidates[0].EntityID != entityID || candidates[0].Recommendation != "review" {
				t.Fatalf("unexpected lookup result: %#v", candidates)
			}
			if tt.wantBirthConflict {
				if !reflect.DeepEqual(candidates[0].Conflicts, []string{"conflicting_date_of_birth"}) {
					t.Fatalf("unexpected birth date conflicts: %v", candidates[0].Conflicts)
				}
				return
			}
			if tt.sourceType == "organization" && !reflect.DeepEqual(candidates[0].Conflicts, []string{"conflicting_entity_type"}) {
				t.Fatalf("unexpected type conflicts: %v", candidates[0].Conflicts)
			}
			for _, feature := range candidates[0].Features {
				if feature.Name == matching.ExactFullNameAndBirthDate {
					t.Fatalf("partial or inconsistent projection produced a strong feature: %#v", feature)
				}
			}
		})
	}
}

func testMatchingDateClaim(localRef, predicate, raw string, normalized any) ingestion.Claim {
	return ingestion.Claim{
		ClaimKind:          "attribute",
		SubjectLocalRef:    localRef,
		Predicate:          predicate,
		RawValue:           raw,
		NormalizedValue:    normalized,
		Qualifiers:         map[string]any{},
		ValidFromPrecision: "unknown",
		ValidToPrecision:   "unknown",
		TemporalBasis:      "unknown",
		EvidenceLocator:    map[string]any{"json_pointer": "/" + predicate},
	}
}

func TestIngestionUsesOriginalNameForTransliteration(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := NewStore(pool)
	entityID := seedMatchableEntity(t, ctx, pool, store,
		"unsupported Latin name candidate", "Страссе Холдинг", "registry", "SH-42")

	for _, tt := range []struct {
		rawName, normalizedName any
		want                    int
	}{
		{rawName: "Straße Holding", normalizedName: "strasse holding", want: 0},
		{rawName: "Strasse Holding", normalizedName: "strasse holding", want: 1},
		{rawName: "Strasse" + strings.Repeat(" ", 513) + "Holding", normalizedName: "strasse holding", want: 1},
		{rawName: "Strasse Holding", want: 1},
		{normalizedName: "strasse holding", want: 1},
	} {
		investigationID, jobID := uuid.NewString(), uuid.NewString()
		seedRunningInvestigation(t, ctx, pool, investigationID, "Search normalized name")
		seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
		result := testSourceResultWithNameAndIdentifier(jobID, investigationID, "Strasse Holding", "", "")
		result.Claims[0].RawValue = tt.rawName
		result.Claims[0].NormalizedValue = tt.normalizedName
		if _, err := store.ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result); err != nil {
			t.Fatal(err)
		}
		var count, weakCount int
		if err := pool.QueryRow(ctx, `
			select count(candidate.id), count(candidate.id) filter (
				where candidate.score = 0.79 and candidate.recommendation = 'review'
					and candidate.features @> '[{"name":"weak_name_variant_similarity"}]'::jsonb
			)
			from processing_runs run
			join source_records record on record.processing_run_id = run.id
			join match_reviews review on review.source_record_id = record.id
			left join match_candidates candidate on candidate.match_review_id = review.id
				and candidate.entity_id = $2
			where run.source_job_result_id = $1
		`, result.ID, entityID).Scan(&count, &weakCount); err != nil {
			t.Fatal(err)
		}
		if count != tt.want || weakCount != tt.want {
			t.Errorf("candidate counts for raw %q normalized %q = %d total, %d weak; want %d",
				tt.rawName, tt.normalizedName, count, weakCount, tt.want)
		}
	}
}

func TestCandidateSearchRecordsOnlyComputedTrigramEvidence(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := NewStore(pool)
	name := strings.Repeat("x", 513)
	entityID := seedMatchableEntity(t, ctx, pool, store, "Long exact name", name, "registry", "ID-long-name")
	got, err := store.SearchCandidates(ctx, matching.Query{
		EntityType: "person", Names: []string{name},
	}, matching.Version2CandidateConfig())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].EntityID != entityID || got[0].Score != 1 ||
		!reflect.DeepEqual(got[0].Features, []matching.ScoreComponent{{Name: "exact_name", Score: 1}}) {
		t.Fatalf("long exact name features: %#v", got)
	}
}

func seedMatchableEntity(
	t *testing.T,
	ctx context.Context,
	pool DBTX,
	store *Store,
	idempotencyKey, name, identifierType, identifierValue string,
) string {
	t.Helper()
	investigationID, jobID := uuid.NewString(), uuid.NewString()
	seedRunningInvestigation(t, ctx, pool, investigationID, "Seed candidate entity")
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	result := testSourceResultWithNameAndIdentifier(jobID, investigationID, name, identifierType, identifierValue)
	if _, err := store.ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result); err != nil {
		t.Fatalf("seed source record for entity %q: %v", idempotencyKey, err)
	}

	var sourceRecordID, nameClaimID, identifierClaimID, reviewID string
	if err := pool.QueryRow(ctx, `
		select record.id,
			(select claim.id::text from claims claim
			 where claim.subject_source_record_id = record.id and claim.predicate = 'name'),
			(select claim.id::text from claims claim
			 where claim.subject_source_record_id = record.id and claim.predicate = 'identifier'),
			review.id
		from source_records record
		join processing_runs run on run.id = record.processing_run_id
		join match_reviews review on review.source_record_id = record.id
		where run.source_job_result_id = $1
	`, result.ID).Scan(&sourceRecordID, &nameClaimID, &identifierClaimID, &reviewID); err != nil {
		t.Fatalf("read candidate seed source record: %v", err)
	}

	entityID, candidateID, decisionID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `
		insert into entities (id, entity_type, display_name) values ($1, 'person', $2)
	`, entityID, name); err != nil {
		t.Fatalf("insert candidate entity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into match_candidates (
			id, match_review_id, candidate_set_version, entity_id,
			score, recommendation, algorithm_version
		) values ($1, $2, 1, $3, 0.5, 'review', 'test-seed/1')
	`, candidateID, reviewID, entityID); err != nil {
		t.Fatalf("insert seed match candidate: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into match_decisions (
			id, match_review_id, candidate_set_version, selected_candidate_id,
			resolved_entity_id, expected_lock_version, decision, actor_type
		) values ($1, $2, 1, $3, $4, 1, 'select_candidate', 'user')
	`, decisionID, reviewID, candidateID, entityID); err != nil {
		t.Fatalf("insert seed match decision: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into entity_records (
			id, entity_id, source_record_id, match_decision_id, link_method
		) values ($1, $2, $3, $4, 'manual')
	`, uuid.NewString(), entityID, sourceRecordID, decisionID); err != nil {
		t.Fatalf("link seed source record to entity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into entity_names (
			id, entity_id, claim_id, raw_name, normalized_name, normalization_version
		) values ($1, $2, $3, $4, $5, 'graphx-subject-name/1.0.0')
	`, uuid.NewString(), entityID, nameClaimID, name, strings.ToLower(name)); err != nil {
		t.Fatalf("insert seed entity name: %v", err)
	}
	if identifierType != "" {
		if _, err := pool.Exec(ctx, `
			insert into entity_identifiers (
				id, entity_id, claim_id, identifier_type, raw_value,
				normalized_value, normalization_version
			) values ($1, $2, $3, $4, $5, $5, 'identifier/1')
		`, uuid.NewString(), entityID, identifierClaimID, identifierType, identifierValue); err != nil {
			t.Fatalf("insert seed entity identifier: %v", err)
		}
	}
	return entityID
}

func testSourceResultWithNameAndIdentifier(
	jobID, investigationID, name, identifierType, identifierValue string,
) ingestion.SourceResultCommand {
	result := testSourceResultCommand(jobID, investigationID, 1, uuid.NewString())
	result.Digest = strings.Repeat("c", 64)
	result.ProcessingRuns[0].Records[0].RawData["name"] = name
	result.Claims[0].RawValue = name
	result.Claims[0].NormalizedValue = strings.ToLower(name)
	if identifierType != "" {
		result.Claims = append(result.Claims, ingestion.Claim{
			ClaimKind:          "attribute",
			SubjectLocalRef:    result.ProcessingRuns[0].Records[0].LocalRef,
			Predicate:          "identifier",
			RawValue:           identifierValue,
			NormalizedValue:    identifierValue,
			Qualifiers:         map[string]any{"identifier_type": identifierType},
			ValidFromPrecision: "unknown",
			ValidToPrecision:   "unknown",
			TemporalBasis:      "unknown",
			EvidenceLocator:    map[string]any{"json_pointer": "/identifier"},
		})
	}
	return result
}

func TestCandidateRecallGoldenDataset(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(pool.Close)
	store := NewStore(pool)

	for _, split := range []string{"dev", "holdout"} {
		t.Run(split, func(t *testing.T) {
			path := fmt.Sprintf("../../../../testdata/entity-resolution/%s.v1.json", split)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden dataset: %v", err)
			}
			var dataset goldenCandidateDataset
			if err := json.Unmarshal(data, &dataset); err != nil {
				t.Fatalf("decode golden dataset: %v", err)
			}
			if dataset.DatasetVersion != "v1" || dataset.Split != split {
				t.Fatalf("dataset identity = %s/%s, want v1/%s", dataset.DatasetVersion, dataset.Split, split)
			}

			config := matching.CurrentCandidateConfig()
			positiveCount := 0
			recallHits := map[int]int{1: 0, 2: 0, config.MaxCandidates(): 0}
			recallMisses := map[int][]string{1: {}, 2: {}, config.MaxCandidates(): {}}
			decisions := map[string]int{}
			var violations []string
			for _, scenario := range dataset.Scenarios {
				query, err := goldenQuery(scenario.Query)
				if err != nil {
					t.Fatalf("%s query: %v", scenario.ID, err)
				}
				jurisdiction := "golden:" + dataset.DatasetVersion + ":" + split + ":" + scenario.ID
				query.Jurisdiction = jurisdiction
				for index := range query.Identifiers {
					query.Identifiers[index].Jurisdiction = jurisdiction
				}
				expected := make(map[string]goldenCandidatePair, len(scenario.Candidates))
				scenarioPositiveCount := 0
				for _, pair := range scenario.Candidates {
					entityID := seedGoldenMatchCandidate(t, ctx, pool, store, pair.Record, jurisdiction)
					expected[entityID] = pair
					if pair.Label == "positive" {
						positiveCount++
						scenarioPositiveCount++
					}
				}
				if scenarioPositiveCount > 1 {
					t.Fatalf("%s has %d positive candidates, want at most one", scenario.ID, scenarioPositiveCount)
				}
				candidates, err := store.SearchCandidates(ctx, query, config)
				if err != nil {
					t.Fatalf("%s SearchCandidates(): %v", scenario.ID, err)
				}
				repeated, err := store.SearchCandidates(ctx, query, config)
				if err != nil {
					t.Fatalf("%s repeated SearchCandidates(): %v", scenario.ID, err)
				}
				if !reflect.DeepEqual(candidates, repeated) {
					t.Fatalf("%s repeated search changed candidate order or evidence", scenario.ID)
				}
				positiveID := ""
				for _, pair := range scenario.Candidates {
					if pair.Label == "positive" {
						positiveID = pair.Record.ID
						break
					}
				}
				seen := make(map[string]struct{}, len(candidates))
				selected := matching.SelectAutomaticCandidate(candidates, config)
				recommendations := 0
				for _, candidate := range candidates {
					if _, exists := seen[candidate.EntityID]; exists {
						t.Fatalf("%s returned duplicate candidate %s", scenario.ID, candidate.EntityID)
					}
					seen[candidate.EntityID] = struct{}{}
					if _, exists := expected[candidate.EntityID]; !exists {
						t.Fatalf("%s returned entity outside its candidate pool: %s", scenario.ID, candidate.EntityID)
					}
					if candidate.Recommendation == matching.RecommendationAutoLink {
						recommendations++
						if candidate.EntityID != selected {
							t.Fatalf("%s recommendation differs from automatic selection", scenario.ID)
						}
					}
				}
				if selected != "" {
					pair, exists := expected[selected]
					if _, shortlisted := seen[selected]; !shortlisted || !exists || recommendations != 1 {
						t.Fatalf("%s automatic selection must refer to exactly one recommended candidate in the search result", scenario.ID)
					}
					decisions[pair.Label]++
					if pair.ForbidAutoLink || pair.Label != "positive" {
						violations = append(violations, scenario.ID+"/"+pair.Record.ID)
					}
				} else if recommendations != 0 {
					t.Fatalf("%s recommended an automatic link with no automatic selection", scenario.ID)
				}
				if split == "dev" && (scenario.ID == "dev-01" || scenario.ID == "dev-03") &&
					(selected == "" || expected[selected].Record.ID != positiveID) {
					t.Errorf("%s lost the calibrated selection by full name variant and birth date", scenario.ID)
				}
				if positiveID != "" {
					for _, limit := range []int{1, 2, config.MaxCandidates()} {
						end := limit
						if end > len(candidates) {
							end = len(candidates)
						}
						found := false
						for _, candidate := range candidates[:end] {
							if expected[candidate.EntityID].Record.ID == positiveID {
								recallHits[limit]++
								found = true
								break
							}
						}
						if !found {
							recallMisses[limit] = append(recallMisses[limit], scenario.ID)
						}
					}
				}
			}
			for _, limit := range []int{1, 2, config.MaxCandidates()} {
				t.Logf("dataset=%s split=%s normalization=%s matcher=%s name_variants=%s variant_limit=%d name_threshold=%.1f top_n=%d recall@%d=%d/%d misses=%v",
					dataset.DatasetVersion, dataset.Split, investigations.SubjectNameNormalizationVersion, config.AlgorithmVersion(),
					config.NameVariantVersion(), matching.MaxNameVariantsPerQuery,
					config.NameSimilarityThreshold(), config.MaxCandidates(), limit,
					recallHits[limit], positiveCount, recallMisses[limit])
			}
			if positiveCount == 0 {
				t.Fatal("golden split has no positive queries to measure")
			}
			total := decisions["positive"] + decisions["negative"] + decisions["ambiguous"]
			precision := "N/A"
			if total > 0 {
				precision = fmt.Sprintf("%d/%d", decisions["positive"], total)
			}
			t.Logf("dataset=%s split=%s matcher=%s scoring=%s rule=%s rule_precision=%s rule_coverage=%d/%d positive=%d negative=%d ambiguous=%d forbidden=%v",
				dataset.DatasetVersion, dataset.Split, config.AlgorithmVersion(), matching.ScoringVersion, matching.AutoLinkRuleVersion,
				precision, total, len(dataset.Scenarios), decisions["positive"], decisions["negative"], decisions["ambiguous"], violations)
			if len(violations) > 0 {
				t.Fatalf("regression gate rejected forbidden automatic selections: %v", violations)
			}
		})
	}
}

func TestCandidateSearchUsesEffectiveVariantScoreAndCompleteShortlistEvidence(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := NewStore(pool)
	jurisdiction := "variant-shortlist"
	const queryName = "александр гамильтон уильямс"
	var latinName string
	for _, variant := range matching.GenerateNameVariants(queryName, "person") {
		if variant.Type == matching.NameVariantTransliteration {
			latinName = variant.Value
			break
		}
	}
	if latinName == "" {
		t.Fatal("fixture query has no transliteration")
	}
	config := matching.CurrentCandidateConfig()
	ids := make([]string, config.MaxCandidates()+2)
	for index := range ids {
		ids[index] = fmt.Sprintf("variant-%02d", index)
	}
	sort.Slice(ids, func(i, j int) bool {
		return goldenEntityID(jurisdiction, ids[i]) < goldenEntityID(jurisdiction, ids[j])
	})
	for index, id := range ids {
		record := goldenCandidateRecord{ID: id, Type: "person", Name: latinName}
		if index == 0 || index == len(ids)-1 {
			record.Name += " jr"
		}
		if index == len(ids)-1 {
			record.Identifiers = []goldenCandidateID{{Namespace: "registry", Value: "ID-strong"}}
		}
		seedGoldenMatchCandidate(t, ctx, pool, store, record, jurisdiction)
	}
	query := matching.Query{
		EntityType: "person", Jurisdiction: jurisdiction, Names: []string{queryName},
		Identifiers: []matching.Identifier{{Type: "registry", Value: "ID-strong", Jurisdiction: jurisdiction}},
	}
	strongID := goldenEntityID(jurisdiction, ids[len(ids)-1])
	tieWinnerID := goldenEntityID(jurisdiction, ids[0])

	legacy, err := store.SearchCandidates(ctx, query, matching.Version1CandidateConfig())
	if err != nil {
		t.Fatal(err)
	}
	if len(legacy) != config.MaxCandidates() || legacy[0].EntityID != strongID ||
		len(legacy[0].Features) != 1 || legacy[1].EntityID == tieWinnerID {
		t.Fatalf("fixture did not exercise the legacy cutoff: %v", legacy[:min(2, len(legacy))])
	}
	current, err := store.SearchCandidates(ctx, query, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(current) != config.MaxCandidates() || current[0].EntityID != strongID ||
		current[1].EntityID != tieWinnerID || current[1].Score != matching.MaximumWeakNameVariantScore {
		t.Fatalf("current top-N: %v", current[:min(2, len(current))])
	}
	features := current[0].Features
	if len(features) != 2 || features[1].Name != "weak_name_variant_similarity" ||
		features[1].VariantVersion != matching.NameVariantVersion ||
		features[1].Score != matching.MaximumWeakNameVariantScore {
		t.Fatalf("identifier candidate lost name evidence: %v", features)
	}
}

func goldenEntityID(jurisdiction, recordID string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(jurisdiction+"/"+recordID)).String()
}

func seedGoldenMatchCandidate(
	t *testing.T,
	ctx context.Context,
	pool *pgxpool.Pool,
	store *Store,
	record goldenCandidateRecord,
	jurisdiction string,
) string {
	t.Helper()
	investigationID, jobID := uuid.NewString(), uuid.NewString()
	seedRunningInvestigation(t, ctx, pool, investigationID, "Seed golden candidate")
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	result := testSourceResultCommand(jobID, investigationID, 1, uuid.NewString())
	result.ProcessingRuns[0].Records[0].RecordType = record.Type
	result.ProcessingRuns[0].SchemaVersion = record.Type + "/1"
	result.ProcessingRuns[0].Records[0].SchemaVersion = record.Type + "/1"
	result.ProcessingRuns[0].Records[0].RawData["name"] = record.Name
	name := record.Name
	normalized, err := investigations.NormalizeSubject(investigations.Subject{Type: record.Type, Name: &name})
	if err != nil {
		t.Fatalf("normalize golden candidate %q: %v", record.ID, err)
	}
	result.ProcessingRuns[0].NormalizationVersion = normalized.NormalizationVersion
	result.Claims[0].RawValue = record.Name
	result.Claims[0].NormalizedValue = *normalized.Name
	for _, identifier := range record.Identifiers {
		result.Claims = append(result.Claims, ingestion.Claim{
			ClaimKind:          "attribute",
			SubjectLocalRef:    result.ProcessingRuns[0].Records[0].LocalRef,
			Predicate:          "identifier",
			RawValue:           identifier.Value,
			NormalizedValue:    identifier.Value,
			Qualifiers:         map[string]any{"identifier_type": identifier.Namespace, "jurisdiction": jurisdiction},
			ValidFromPrecision: "unknown",
			ValidToPrecision:   "unknown",
			TemporalBasis:      "unknown",
			EvidenceLocator:    map[string]any{"json_pointer": "/identifiers"},
		})
	}
	if len(record.Identifiers) == 0 {
		result.Claims = append(result.Claims, ingestion.Claim{
			ClaimKind:          "attribute",
			SubjectLocalRef:    result.ProcessingRuns[0].Records[0].LocalRef,
			Predicate:          "identifier",
			RawValue:           jurisdiction,
			NormalizedValue:    jurisdiction,
			Qualifiers:         map[string]any{"identifier_type": "golden-scope", "jurisdiction": jurisdiction},
			ValidFromPrecision: "unknown",
			ValidToPrecision:   "unknown",
			TemporalBasis:      "unknown",
			EvidenceLocator:    map[string]any{"json_pointer": "/test_scope"},
		})
	}
	for predicate, value := range goldenDates(record) {
		rawDate := value
		if predicate == "date_of_birth" && record.rawBirthDate != "" {
			rawDate = record.rawBirthDate
		}
		result.Claims = append(result.Claims, testMatchingDateClaim(result.ProcessingRuns[0].Records[0].LocalRef, predicate, rawDate, value))
	}
	if record.extraRawBirthDate != "" {
		result.Claims = append(result.Claims, testMatchingDateClaim(
			result.ProcessingRuns[0].Records[0].LocalRef, "date_of_birth", record.extraRawBirthDate, nil))
	}
	if _, err := store.ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result); err != nil {
		t.Fatalf("ingest golden candidate %q: %v", record.ID, err)
	}

	var sourceRecordID, reviewID, nameClaimID string
	if err := pool.QueryRow(ctx, `
		select record.id, review.id,
			(select claim.id from claims claim
			 where claim.subject_source_record_id = record.id and claim.predicate = 'name')
		from source_records record
		join processing_runs run on run.id = record.processing_run_id
		join match_reviews review on review.source_record_id = record.id
		where run.source_job_result_id = $1
	`, result.ID).Scan(&sourceRecordID, &reviewID, &nameClaimID); err != nil {
		t.Fatalf("read golden candidate source record %q: %v", record.ID, err)
	}
	entityID, candidateID, decisionID := goldenEntityID(jurisdiction, record.ID), uuid.NewString(), uuid.NewString()
	entityType := record.Type
	if record.projectionEntityType != "" {
		entityType = record.projectionEntityType
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin golden candidate transaction %q: %v", record.ID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		insert into entities (id, entity_type, display_name) values ($1, $2, $3)
	`, entityID, entityType, record.Name); err != nil {
		t.Fatalf("insert golden candidate entity %q: %v", record.ID, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into match_candidates (
			id, match_review_id, candidate_set_version, entity_id,
			score, recommendation, algorithm_version
		) values ($1, $2, 1, $3, 0.5, 'review', 'golden-seed/1')
	`, candidateID, reviewID, entityID); err != nil {
		t.Fatalf("insert golden candidate review entry %q: %v", record.ID, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into match_decisions (
			id, match_review_id, candidate_set_version, selected_candidate_id,
			resolved_entity_id, expected_lock_version, decision, actor_type
		) values ($1, $2, 1, $3, $4, 1, 'select_candidate', 'user')
	`, decisionID, reviewID, candidateID, entityID); err != nil {
		t.Fatalf("insert golden candidate decision %q: %v", record.ID, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into entity_records (
			id, entity_id, source_record_id, match_decision_id, link_method
		) values ($1, $2, $3, $4, 'manual')
	`, uuid.NewString(), entityID, sourceRecordID, decisionID); err != nil {
		t.Fatalf("link golden candidate entity %q: %v", record.ID, err)
	}
	rawProjectionName := record.Name
	normalizedProjectionName := *normalized.Name
	if record.projectionRawName != "" {
		rawProjectionName = record.projectionRawName
	}
	if record.projectionNormalizedName != "" {
		normalizedProjectionName = record.projectionNormalizedName
	}
	if _, err := tx.Exec(ctx, `
		insert into entity_names (
			id, entity_id, claim_id, raw_name, normalized_name, normalization_version, variant_type
		) values ($1, $2, $3, $4, $5, $6, $7)
	`, uuid.NewString(), entityID, nameClaimID, rawProjectionName, normalizedProjectionName,
		normalized.NormalizationVersion, record.projectionVariant); err != nil {
		t.Fatalf("insert golden candidate name %q: %v", record.ID, err)
	}
	rows, err := tx.Query(ctx, `
		select id, qualifiers ->> 'identifier_type',
			normalized_value #>> '{}', qualifiers ->> 'jurisdiction'
		from claims
		where subject_source_record_id = $1 and predicate = 'identifier'
		order by id
	`, sourceRecordID)
	if err != nil {
		t.Fatalf("read golden candidate identifiers %q: %v", record.ID, err)
	}
	type candidateIdentifierProjection struct {
		claimID, identifierType, value, jurisdiction string
	}
	var identifierProjections []candidateIdentifierProjection
	for rows.Next() {
		var claimID, identifierType, value, claimJurisdiction string
		if err := rows.Scan(&claimID, &identifierType, &value, &claimJurisdiction); err != nil {
			t.Fatalf("scan golden candidate identifier %q: %v", record.ID, err)
		}
		identifierProjections = append(identifierProjections, candidateIdentifierProjection{
			claimID: claimID, identifierType: identifierType, value: value, jurisdiction: claimJurisdiction,
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("iterate golden candidate identifiers %q: %v", record.ID, err)
	}
	rows.Close()
	for _, projection := range identifierProjections {
		if _, err := tx.Exec(ctx, `
			insert into entity_identifiers (
				id, entity_id, claim_id, identifier_type, raw_value,
				normalized_value, jurisdiction, normalization_version
			) values ($1, $2, $3, $4, $5, $5, $6, 'golden/1')
		`, uuid.NewString(), entityID, projection.claimID, projection.identifierType,
			projection.value, projection.jurisdiction); err != nil {
			t.Fatalf("insert golden candidate identifier %q: %v", record.ID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit golden candidate %q: %v", record.ID, err)
	}
	return entityID
}

type goldenCandidateDataset struct {
	DatasetVersion string                `json:"dataset_version"`
	Split          string                `json:"split"`
	Scenarios      []goldenCandidateCase `json:"scenarios"`
}

type goldenCandidateCase struct {
	ID         string                `json:"id"`
	Query      goldenCandidateRecord `json:"query"`
	Candidates []goldenCandidatePair `json:"candidates"`
}

type goldenCandidatePair struct {
	Record         goldenCandidateRecord `json:"record"`
	Label          string                `json:"label"`
	ForbidAutoLink bool                  `json:"forbid_auto_link"`
}

type goldenCandidateRecord struct {
	ID                       string              `json:"id"`
	Type                     string              `json:"type"`
	Name                     string              `json:"name"`
	Identifiers              []goldenCandidateID `json:"identifiers"`
	DateOfBirth              string              `json:"date_of_birth"`
	RegistrationDate         string              `json:"registration_date"`
	projectionRawName        string
	projectionNormalizedName string
	projectionVariant        *string
	projectionEntityType     string
	rawBirthDate             string
	extraRawBirthDate        string
}

type goldenCandidateID struct {
	Namespace string `json:"namespace"`
	Value     string `json:"value"`
}

func goldenQuery(record goldenCandidateRecord) (matching.Query, error) {
	name := record.Name
	if name == "" {
		return matching.Query{}, fmt.Errorf("name is required")
	}
	normalized, err := investigations.NormalizeSubject(investigations.Subject{
		Type: record.Type,
		Name: &name,
	})
	if err != nil {
		return matching.Query{}, err
	}
	query := matching.Query{EntityType: record.Type, Names: []string{*normalized.Name}}
	for _, identifier := range record.Identifiers {
		query.Identifiers = append(query.Identifiers, matching.Identifier{
			Type:  identifier.Namespace,
			Value: identifier.Value,
		})
	}
	query.Dates = goldenDates(record)
	return query, nil
}

func goldenDates(record goldenCandidateRecord) map[string]string {
	dates := make(map[string]string)
	if record.DateOfBirth != "" {
		dates["date_of_birth"] = record.DateOfBirth
	}
	if record.RegistrationDate != "" {
		dates["registration_date"] = record.RegistrationDate
	}
	return dates
}

func goldenEvidenceDates(record goldenCandidateRecord) map[string][]string {
	dates := make(map[string][]string)
	for field, value := range goldenDates(record) {
		dates[field] = []string{value}
	}
	return dates
}
