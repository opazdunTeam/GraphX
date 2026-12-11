//go:build integration

package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/ingestion"
	"github.com/opazdunTeam/GraphX/apps/api/internal/matching"
)

func TestSearchNameCandidatesUsesActiveTrigramIndexAndFilters(t *testing.T) {
	ctx := t.Context()
	pool, err := Open(ctx, testPostgresConfig())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(pool.Close)

	investigationID, jobID, resultID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	seedRunningInvestigation(t, ctx, pool, investigationID, "Entity name candidate fixture")
	seedSourceResultJob(t, ctx, pool, jobID, investigationID, jobID)
	result := testSourceResultCommand(jobID, investigationID, 1, resultID)
	if _, err := NewStore(pool).ApplySourceResult(ctx, ingestion.DefaultResultConsumerName, result); err != nil {
		t.Fatalf("seed source result: %v", err)
	}

	var sourceRecordID, processingRunID, reviewID string
	if err := pool.QueryRow(ctx, `
		select record.id, run.id, review.id
		from source_records record
		join processing_runs run on run.id = record.processing_run_id
		join match_reviews review on review.source_record_id = record.id
		where run.source_job_result_id = $1
	`, resultID).Scan(&sourceRecordID, &processingRunID, &reviewID); err != nil {
		t.Fatalf("read generated fixture review: %v", err)
	}
	entityID, candidateID, decisionID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `
		insert into entities (id, entity_type, display_name)
		values ($1, 'person', 'Alexander Hamilton')
	`, entityID); err != nil {
		t.Fatalf("insert candidate entity: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into match_candidates (
			id, match_review_id, candidate_set_version, entity_id,
			score, recommendation, algorithm_version
		) values ($1, $2, 1, $3, 0.5, 'review', 'entity-resolution/1')
	`, candidateID, reviewID, entityID); err != nil {
		t.Fatalf("insert match candidate: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into match_decisions (
			id, match_review_id, candidate_set_version, selected_candidate_id,
			resolved_entity_id, expected_lock_version, decision, actor_type
		) values ($1, $2, 1, $3, $4, 1, 'select_candidate', 'user')
	`, decisionID, reviewID, candidateID, entityID); err != nil {
		t.Fatalf("insert entity decision: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into entity_records (
			id, entity_id, source_record_id, match_decision_id, link_method
		) values ($1, $2, $3, $4, 'manual')
	`, uuid.NewString(), entityID, sourceRecordID, decisionID); err != nil {
		t.Fatalf("link entity to source record: %v", err)
	}

	namePrefix := uuid.NewString()
	if _, err := pool.Exec(ctx, `
		with generated_names as (
			select number,
			       case number
			         when 1 then 'alexander hamilton'
			         when 2 then 'alexander hamilton jr'
			         else 'unrelated individual ' || lpad(number::text, 5, '0')
			       end as normalized_name,
			       (md5($1 || number::text))::uuid as claim_id
			from generate_series(1, 50000) as number
		), inserted_claims as (
			insert into claims (
				id, subject_source_record_id, kind, predicate, raw_value, normalized_value,
				valid_from_precision, valid_to_precision, temporal_basis, evidence_locator,
				parser_version, mapping_version, normalization_version
			)
			select claim_id, $2, 'attribute', 'name',
			       to_jsonb(normalized_name), to_jsonb(normalized_name),
			       'unknown', 'unknown', 'unknown', '{"json_pointer":"/name"}'::jsonb,
			       'parser/1', 'mapping/1', 'normalizer/1'
			from generated_names
			returning id as claim_id
		)
		insert into entity_names (
			id, entity_id, claim_id, raw_name, normalized_name, normalization_version
		)
		select (md5($1 || 'projection' || claim_id::text))::uuid,
		       $3, claim_id, generated_names.normalized_name,
		       generated_names.normalized_name, 'normalizer/1'
		from generated_names
		join inserted_claims using (claim_id)
	`, namePrefix, sourceRecordID, entityID); err != nil {
		t.Fatalf("insert controlled active entity names: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into entity_identifiers (
			id, entity_id, claim_id, identifier_type, raw_value,
			normalized_value, jurisdiction, normalization_version
		)
		select $1, $2, id, 'registration', '123', '123', chr(9) || 'US' || chr(9), 'normalizer/1'
		from claims
		where subject_source_record_id = $3
		order by created_at desc, id
		limit 1
	`, uuid.NewString(), entityID, sourceRecordID); err != nil {
		t.Fatalf("insert jurisdiction filter fixture: %v", err)
	}
	seedAdditionalNameCandidates(t, ctx, pool, processingRunID, uuid.NewString())
	if _, err := pool.Exec(ctx, `analyze entity_names`); err != nil {
		t.Fatalf("analyze controlled name data: %v", err)
	}

	config := matching.Version1CandidateConfig()
	candidates, err := NewStore(pool).SearchNameCandidates(
		ctx, "alexander hamilton", "person", "US", config,
	)
	if err != nil {
		t.Fatalf("SearchNameCandidates() error = %v", err)
	}
	if len(candidates) != 1 || candidates[0].EntityID != entityID ||
		candidates[0].NormalizedName != "alexander hamilton" ||
		candidates[0].Similarity != 1 ||
		candidates[0].AlgorithmVersion != matching.AlgorithmVersion1 {
		t.Fatalf("name candidates = %#v", candidates)
	}
	const boundaryName = "alexandert ahovcjqxe"
	var atThreshold bool
	if err := pool.QueryRow(ctx, `
		select similarity('alexander hamilton', $1) = $2::real
	`, boundaryName, config.NameSimilarityThreshold()).Scan(&atThreshold); err != nil {
		t.Fatalf("verify trigram threshold fixture: %v", err)
	}
	if !atThreshold {
		t.Fatal("threshold fixture must produce similarity 0.3")
	}
	boundaryCandidates, err := NewStore(pool).SearchNameCandidates(ctx, boundaryName, "person", "US", config)
	if err != nil || len(boundaryCandidates) != 0 {
		t.Fatalf("SearchNameCandidates() at threshold = %#v, %v; want no candidate", boundaryCandidates, err)
	}
	topCandidates, err := NewStore(pool).SearchNameCandidates(
		ctx, "alexander hamilton", "person", "", config,
	)
	if err != nil {
		t.Fatalf("SearchNameCandidates() without jurisdiction error = %v", err)
	}
	if len(topCandidates) != config.MaxCandidates() {
		t.Fatalf("top-N candidates = %d, want %d", len(topCandidates), config.MaxCandidates())
	}
	seenEntityIDs := make(map[string]struct{}, len(topCandidates))
	for _, candidate := range topCandidates {
		if _, exists := seenEntityIDs[candidate.EntityID]; exists {
			t.Fatalf("entity %s appears more than once in candidate results", candidate.EntityID)
		}
		seenEntityIDs[candidate.EntityID] = struct{}{}
	}
	for _, test := range []struct {
		name         string
		entityType   string
		jurisdiction string
	}{
		{name: "wrong entity type", entityType: "organization", jurisdiction: "US"},
		{name: "wrong jurisdiction", entityType: "person", jurisdiction: "GB"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := NewStore(pool).SearchNameCandidates(
				ctx, "alexander hamilton", test.entityType, test.jurisdiction, config,
			)
			if err != nil {
				t.Fatalf("SearchNameCandidates() error = %v", err)
			}
			if len(got) != 0 {
				t.Fatalf("SearchNameCandidates() = %#v, want no candidate", got)
			}
		})
	}
	if _, err := pool.Exec(ctx, `
		update entity_names
		set active = false
		where entity_id = $1 and normalized_name = 'alexander hamilton'
	`, entityID); err != nil {
		t.Fatalf("deactivate exact name projection: %v", err)
	}
	candidates, err = NewStore(pool).SearchNameCandidates(
		ctx, "alexander hamilton", "person", "US", config,
	)
	if err != nil {
		t.Fatalf("SearchNameCandidates() after name deactivation error = %v", err)
	}
	if len(candidates) != 1 || candidates[0].EntityID != entityID ||
		candidates[0].NormalizedName != "alexander hamilton jr" ||
		candidates[0].Similarity >= 1 {
		t.Fatalf("inactive exact name was considered: %#v", candidates)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin EXPLAIN transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		select set_config('pg_trgm.similarity_threshold', $1, true)
	`, fmt.Sprintf("%g", config.NameSimilarityThreshold())); err != nil {
		t.Fatalf("set EXPLAIN threshold: %v", err)
	}
	rows, err := tx.Query(
		ctx,
		"explain (analyze, buffers, costs off) "+nameCandidatesQuery,
		[]string{"alexander hamilton"},
		[]string{""},
		[]string{""},
		"person",
		"US",
		config.MaxCandidates(),
		config.NameSimilarityThreshold(),
		1.0,
		nameWhitespace,
	)
	if err != nil {
		t.Fatalf("EXPLAIN candidate query: %v", err)
	}
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			rows.Close()
			t.Fatalf("scan EXPLAIN plan: %v", err)
		}
		plan.WriteString(line)
		plan.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("read EXPLAIN plan: %v", err)
	}
	rows.Close()
	if !strings.Contains(plan.String(), "idx_entity_names_active_trgm") {
		t.Fatalf("controlled EXPLAIN did not use active trigram index:\n%s", plan.String())
	}
	t.Logf("controlled name candidate EXPLAIN:\n%s", plan.String())
}

func seedAdditionalNameCandidates(
	t *testing.T,
	ctx context.Context,
	db DBTX,
	processingRunID, idPrefix string,
) {
	t.Helper()
	for _, step := range []struct {
		name               string
		query              string
		needsProcessingRun bool
	}{
		{
			name:               "source records",
			needsProcessingRun: true,
			query: `
				with generated as (
					select number,
					       (md5($1 || ':record:' || number::text))::uuid as record_id
					from generate_series(1, 50) as number
				)
				insert into source_records (
					id, processing_run_id, local_ref, record_type, schema_version, raw_data
				)
				select record_id, $2, 'candidate-record-' || number::text,
				       'person', 'person/1', '{"name":"Alexander Hamilton"}'::jsonb
				from generated
			`,
		},
		{
			name: "entities",
			query: `
				insert into entities (id, entity_type, display_name)
				select (md5($1 || ':entity:' || number::text))::uuid,
				       'person', 'Alexander Hamilton ' || number::text
				from generate_series(1, 50) as number
			`,
		},
		{
			name: "reviews",
			query: `
				insert into match_reviews (id, source_record_id)
				select (md5($1 || ':review:' || number::text))::uuid,
				       (md5($1 || ':record:' || number::text))::uuid
				from generate_series(1, 50) as number
			`,
		},
		{
			name: "match candidates",
			query: `
				insert into match_candidates (
					id, match_review_id, candidate_set_version, entity_id,
					score, recommendation, algorithm_version
				)
				select (md5($1 || ':candidate:' || number::text))::uuid,
				       (md5($1 || ':review:' || number::text))::uuid,
				       1, (md5($1 || ':entity:' || number::text))::uuid,
				       0.5, 'review', 'entity-resolution/1'
				from generate_series(1, 50) as number
			`,
		},
		{
			name: "decisions",
			query: `
				insert into match_decisions (
					id, match_review_id, candidate_set_version, selected_candidate_id,
					resolved_entity_id, expected_lock_version, decision, actor_type
				)
				select (md5($1 || ':decision:' || number::text))::uuid,
				       (md5($1 || ':review:' || number::text))::uuid,
				       1, (md5($1 || ':candidate:' || number::text))::uuid,
				       (md5($1 || ':entity:' || number::text))::uuid,
				       1, 'select_candidate', 'user'
				from generate_series(1, 50) as number
			`,
		},
		{
			name: "entity record links",
			query: `
				insert into entity_records (
					id, entity_id, source_record_id, match_decision_id, link_method
				)
				select (md5($1 || ':link:' || number::text))::uuid,
				       (md5($1 || ':entity:' || number::text))::uuid,
				       (md5($1 || ':record:' || number::text))::uuid,
				       (md5($1 || ':decision:' || number::text))::uuid,
				       'manual'
				from generate_series(1, 50) as number
			`,
		},
		{
			name: "claims",
			query: `
				insert into claims (
					id, subject_source_record_id, kind, predicate, raw_value, normalized_value,
					valid_from_precision, valid_to_precision, temporal_basis, evidence_locator,
					parser_version, mapping_version, normalization_version
				)
				select (md5($1 || ':claim:' || number::text))::uuid,
				       (md5($1 || ':record:' || number::text))::uuid,
				       'attribute', 'name', '"Alexander Hamilton"'::jsonb,
				       '"Alexander Hamilton"'::jsonb, 'unknown', 'unknown', 'unknown',
				       '{"json_pointer":"/name"}'::jsonb, 'parser/1', 'mapping/1', 'normalizer/1'
				from generate_series(1, 50) as number
			`,
		},
		{
			name: "active entity names",
			query: `
				insert into entity_names (
					id, entity_id, claim_id, raw_name, normalized_name, normalization_version
				)
				select (md5($1 || ':name:' || number::text))::uuid,
				       (md5($1 || ':entity:' || number::text))::uuid,
				       (md5($1 || ':claim:' || number::text))::uuid,
				       'Alexander Hamilton', 'alexander hamilton', 'normalizer/1'
				from generate_series(1, 50) as number
			`,
		},
	} {
		args := []any{idPrefix}
		if step.needsProcessingRun {
			args = append(args, processingRunID)
		}
		if _, err := db.Exec(ctx, step.query, args...); err != nil {
			t.Fatalf("insert controlled %s: %v", step.name, err)
		}
	}
}
