package postgres

import (
	"context"

	"github.com/google/uuid"
)

const reviewContextPageSize = "20"

const reviewReasonSQL = `case when char_length(decision.reason) > 2000
	then btrim(decision.reason) else decision.reason end`

const reviewHistoryEntrySQL = `jsonb_build_object(
	'id', decision.id,
	'decision', decision.decision,
	'entity_id', decision.resolved_entity_id,
	'supersedes_decision_id', decision.supersedes_decision_id,
	'reason', ` + reviewReasonSQL + `,
	'created_at', decision.created_at
)`

func (s *Store) ReadReviewHistory(ctx context.Context, id uuid.UUID, cursor *uuid.UUID) ([]byte, error) {
	return queryReviewJSON(ctx, s.db, `
		with scope as (
			select review.id, boundary.expected_lock_version
			from match_reviews review
			left join match_decisions boundary on boundary.id = $2 and boundary.match_review_id = review.id
			where review.id = $1 and ($2::uuid is null or boundary.id is not null)
		), page as materialized (
			select decision.*
			from scope
			join match_decisions decision on decision.match_review_id = scope.id
			where decision.expected_lock_version <= coalesce(scope.expected_lock_version - 1, 9223372036854775807)
			order by decision.expected_lock_version desc
			limit (`+reviewContextPageSize+` + 1)
		), visible as materialized (
			select * from page order by expected_lock_version desc limit `+reviewContextPageSize+`
		)
		select jsonb_build_object(
			'items', coalesce((select jsonb_agg(`+reviewHistoryEntrySQL+`
				order by decision.expected_lock_version desc) from visible decision), '[]'::jsonb),
			'next_cursor', case when (select count(*) from page) > `+reviewContextPageSize+`
				then (select id from visible order by expected_lock_version limit 1) end
		)
		from scope
	`, id, cursor)
}

func (s *Store) ReadReviewRelatedEvidence(ctx context.Context, id uuid.UUID, cursor *uuid.UUID) ([]byte, error) {
	return queryReviewJSON(ctx, s.db, `
		with scope as (
			select review.source_record_id
			from match_reviews review
			where review.id = $1 and ($2::uuid is null or exists (
				select 1 from claims boundary where boundary.id = $2
					and boundary.kind in ('relationship', 'event')
					and review.source_record_id in (boundary.subject_source_record_id, boundary.object_source_record_id)
			))
		), page as materialized (
			(
				select claim.id, claim.kind, left(btrim(claim.predicate), 500) as predicate
				from scope join claims claim on claim.subject_source_record_id = scope.source_record_id
				where claim.kind in ('relationship', 'event')
					and claim.id >= coalesce($2::uuid, '00000000-0000-0000-0000-000000000000')
					and claim.id is distinct from $2
				order by claim.id limit (`+reviewContextPageSize+` + 1)
			)
			union
			(
				select claim.id, claim.kind, left(btrim(claim.predicate), 500) as predicate
				from scope join claims claim on claim.object_source_record_id = scope.source_record_id
				where claim.kind in ('relationship', 'event')
					and claim.id >= coalesce($2::uuid, '00000000-0000-0000-0000-000000000000')
					and claim.id is distinct from $2
				order by claim.id limit (`+reviewContextPageSize+` + 1)
			)
		), visible as materialized (
			select * from page order by id limit `+reviewContextPageSize+`
		)
		select jsonb_build_object(
			'items', coalesce((select jsonb_agg(jsonb_build_object(
				'claim_id', id, 'kind', kind, 'predicate', predicate,
				'evidence_url', '/api/v1/claims/' || id::text || '/evidence'
			) order by id) from visible), '[]'::jsonb),
			'next_cursor', case when (select count(*) from page) > `+reviewContextPageSize+`
				then (select id from visible order by id desc limit 1) end
		)
		from scope
	`, id, cursor)
}
