package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

const reviewRawDataNameSQL = `case when jsonb_typeof(record.raw_data->'name') = 'string'
	and btrim(record.raw_data->>'name', $2) <> '' then record.raw_data->>'name' end`

const reviewSourceNameSQL = `coalesce((
		select coalesce(
			case when length(btrim(claim.raw_value #>> '{}', $2)) > 0
				then claim.raw_value #>> '{}' end,
			claim.normalized_value #>> '{}'
		)
		from claims claim
		where claim.subject_source_record_id = record.id
			and claim.kind = 'attribute' and claim.predicate = 'name'
			and coalesce(jsonb_typeof(claim.raw_value), 'null') in ('string', 'null')
			and coalesce(jsonb_typeof(claim.normalized_value), 'null') in ('string', 'null')
			and (length(btrim(claim.raw_value #>> '{}', $2)) > 0
				or length(btrim(claim.normalized_value #>> '{}', $2)) > 0)
		order by claim.id
		limit 1
	), ` + reviewRawDataNameSQL + `)`

const reviewDisplayNameSQL = `coalesce((
		select claim.raw_value #>> '{}'
		from claims claim
		where claim.subject_source_record_id = record.id
			and claim.kind = 'attribute' and claim.predicate = 'name'
			and jsonb_typeof(claim.raw_value) = 'string'
			and btrim(claim.raw_value #>> '{}', $2) <> ''
		order by claim.id
		limit 1
	), ` + reviewRawDataNameSQL + `, ` + reviewSourceNameSQL + `)`

func (s *Store) ReadReview(ctx context.Context, reviewID uuid.UUID) ([]byte, error) {
	return queryReviewJSON(ctx, s.db, reviewDetailSQL, reviewID, nameBlankCharacters)
}

func (s *Store) ListReviews(ctx context.Context, investigationID uuid.UUID, query investigations.ReviewPageQuery) ([]byte, error) {
	var body []byte
	err := s.db.QueryRow(ctx, `
		with page as materialized (
			select review.*, source.code as source_code, run.active and result.applied as source_active
			from source_jobs job
			join sources source on source.id = job.source_id
			join source_job_results result on result.source_job_id = job.id
			join processing_runs run on run.source_job_result_id = result.id
			join source_records record on record.processing_run_id = run.id
			join match_reviews review on review.source_record_id = record.id
			where job.investigation_id = $1
				and ($3::uuid is null or review.id > $3)
				and ($4 = '' or review.status = $4)
			order by review.id
			limit ($5::int + 1)
		), summaries as (
			select review.id, jsonb_build_object(
				'id', review.id,
				'investigation_id', $1::uuid,
				'source_record', jsonb_build_object(
					'id', record.id, 'source_code', review.source_code,
					'record_type', record.record_type, 'external_id', record.external_id,
					'display_name', `+reviewDisplayNameSQL+`
				),
				'status', review.status,
				'source_active', review.source_active,
				'lock_version', review.lock_version,
				'candidate_count', (
					select count(*)
					from match_candidates candidate
					where candidate.match_review_id = review.id
						and candidate.candidate_set_version = review.candidate_set_version
				),
				'created_at', review.created_at,
				'updated_at', greatest(review.created_at, (
					select created_at from match_decisions where match_review_id = review.id
					order by expected_lock_version desc limit 1
				))
			) as item
			from (select * from page order by id limit $5) review
			join source_records record on record.id = review.source_record_id
		)
		select jsonb_build_object(
			'items', coalesce((select jsonb_agg(item order by id) from summaries), '[]'::jsonb),
			'next_cursor', case when (select count(*) from page) > $5
				then (select id from summaries order by id desc limit 1) end
		)
		from investigations where id = $1
	`, investigationID, nameBlankCharacters, query.After, query.Status, query.Limit).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, apperrors.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("list investigation reviews: %w", err)
	}
	return body, nil
}

const reviewDetailSQL = `
		with review_data as (
			select review.*,
				record.record_type,
				confirmation.entity_type as confirmed_officer_type,
				confirmation.reason as officer_type_reason,
				confirmation.basis_claim_id as officer_type_basis_claim_id,
				confirmation.basis_url as officer_type_basis_url,
				record.external_id,
				run.active and result.applied as source_active,
				investigation.status = 'running' as investigation_running,
				source.code as source_code,
				` + reviewDisplayNameSQL + ` as display_name,
				job.investigation_id
			from match_reviews review
			join source_records record on record.id = review.source_record_id
			left join icij_officer_type_confirmations confirmation
				on confirmation.source_record_id = record.id and confirmation.entity_type = 'person'
			join processing_runs run on run.id = record.processing_run_id
			join source_job_results result on result.id = run.source_job_result_id
			join source_jobs job on job.id = result.source_job_id
			join investigations investigation on investigation.id = job.investigation_id
			join sources source on source.id = job.source_id
			where review.id = $1
		),
		candidate_data as (
			select candidate.match_review_id,
				jsonb_agg(
					jsonb_build_object(
						'id', candidate.id,
						'entity', jsonb_build_object(
							'id', entity.id,
							'type', entity.entity_type,
							'display_name', entity.display_name,
							'status', entity.status
						),
						'score', candidate.score,
						'recommendation', candidate.recommendation,
						'features', coalesce((
							select jsonb_agg(jsonb_build_object(
								'code', feature.value->>'name',
								'label', case
									when starts_with(feature.value->>'name', 'exact_identifier:')
										or feature.value->>'name' = 'exact_identifier' then 'Совпадение идентификатора'
									when feature.value->>'name' = 'exact_name' then 'Совпадение нормализованного имени'
									when feature.value->>'name' = 'exact_full_name_and_date_of_birth' then 'Совпадение полного имени и даты рождения'
									when feature.value->>'name' = 'exact_date_of_birth' then 'Совпадение даты рождения'
									when feature.value->>'name' = 'exact_registration_date' then 'Совпадение даты регистрации'
									when feature.value->>'name' = 'trigram_name_similarity' then 'Похожее имя'
									when feature.value->>'name' = 'weak_name_variant_similarity' then 'Похожий вариант имени'
									when feature.value->>'name' = 'repeated_kase_issuer' then 'Ранее подтверждённая запись KASE'
									when feature.value->>'name' = 'repeated_kase_person' then 'Тот же фрагмент документа KASE'
									when feature.value->>'name' = 'repeated_icij_officer' then 'Та же строка снимка ICIJ'
									else feature.value->>'name'
								end,
								'strength', coalesce(feature.value->>'strength', 'weak'),
								'outcome', 'match',
								'explanation', coalesce(
									nullif(substring(feature.value->>'name' from '^exact_identifier:(.+)$'), ''),
									feature.value->>'name', 'Признак совпадения'
								)
							) order by feature.ordinality)
							from jsonb_array_elements(candidate.features) with ordinality feature(value, ordinality)
						), '[]'::jsonb),
						'conflicts', coalesce((
							select jsonb_agg(jsonb_build_object(
								'code', conflict.value,
								'blocking', true,
								'explanation', case
									when starts_with(conflict.value, 'conflicting_identifier:') then 'Разные значения идентификатора в записи и у кандидата'
									when starts_with(conflict.value, 'conflicting_query_identifier:') then 'Противоречивые идентификаторы в исходной записи'
									when starts_with(conflict.value, 'conflicting_candidate_identifier:') then 'Противоречивые идентификаторы у кандидата'
									when conflict.value = 'unusable_query_identifier' then 'Идентификатор записи не пригоден для сравнения'
									when conflict.value = 'unusable_candidate_identifier' then 'Идентификатор кандидата не пригоден для сравнения'
									when conflict.value = 'conflicting_date_of_birth' then 'Разные даты рождения'
									when conflict.value = 'conflicting_query_date_of_birth' then 'Противоречивые даты рождения в исходной записи'
									when conflict.value = 'conflicting_registration_date' then 'Разные даты регистрации'
									when conflict.value = 'conflicting_query_name_representations' then 'Расходятся исходное и нормализованное имена записи'
									when conflict.value = 'conflicting_entity_type' then 'Несовместимые типы сущности'
									else conflict.value
								end || coalesce(
									' (' || substring(conflict.value from '^conflicting_(?:query_|candidate_)?identifier:(.+)$') || ')',
									''
								)
							) order by conflict.ordinality)
							from jsonb_array_elements_text(candidate.conflicts) with ordinality conflict(value, ordinality)
						), '[]'::jsonb)
					) order by candidate.candidate_rank, candidate.entity_id
				) as candidates
			from match_candidates candidate
			join review_data review on review.id = candidate.match_review_id
				and review.candidate_set_version = candidate.candidate_set_version
			join entities entity on entity.id = candidate.entity_id
			group by candidate.match_review_id
		)
		select jsonb_build_object(
				'id', review.id,
				'investigation_id', review.investigation_id,
				'source_record', jsonb_build_object(
					'id', review.source_record_id,
					'source_code', review.source_code,
					'record_type', review.record_type,
					'display_name', review.display_name,
					'external_id', review.external_id,
					'attributes', coalesce((
						select jsonb_agg(jsonb_build_object(
							'predicate', claim.predicate,
							'value', coalesce(claim.normalized_value, claim.raw_value),
							'raw_value', claim.raw_value,
							'normalized_value', claim.normalized_value,
							'display_value', (
								select value #>> '{}'
								from (values (claim.raw_value, 1), (claim.normalized_value, 2)) as input(value, priority)
								where value not in ('null'::jsonb, '[]'::jsonb, '{}'::jsonb)
									and (jsonb_typeof(value) <> 'string' or btrim(value #>> '{}', $2) <> '')
								order by priority
								limit 1
							),
							'identifier_type', coalesce(
								case when jsonb_typeof(claim.qualifiers->'identifier_type') = 'string'
									then nullif(btrim(claim.qualifiers->>'identifier_type'), '') end,
								nullif(btrim(substring(claim.predicate from '^identifier:(.+)$')), '')
							),
							'jurisdiction', case when jsonb_typeof(claim.qualifiers->'jurisdiction') = 'string'
								then claim.qualifiers->>'jurisdiction' end,
							'claim_id', claim.id,
							'evidence_url', '/api/v1/claims/' || claim.id::text || '/evidence'
						) order by claim.id)
						from claims claim
						where claim.subject_source_record_id = review.source_record_id
							and claim.kind = 'attribute'
					), '[]'::jsonb)
				) || case when review.confirmed_officer_type is null then '{}'::jsonb
					else jsonb_strip_nulls(jsonb_build_object(
						'confirmed_officer_type', review.confirmed_officer_type,
						'officer_type_reason', review.officer_type_reason,
						'officer_type_basis_claim_id', review.officer_type_basis_claim_id,
						'officer_type_basis_url', review.officer_type_basis_url
					)) end,
				'status', review.status,
				'source_active', review.source_active,
				'lock_version', review.lock_version,
				'algorithm_version', review.algorithm_version,
				'candidates', coalesce(candidate_data.candidates, '[]'::jsonb),
				'decision', (
					select jsonb_build_object(
						'id', decision.id,
						'decision', decision.decision,
						'candidate_id', decision.selected_candidate_id,
						'entity_id', decision.resolved_entity_id,
						'reason', ` + reviewReasonSQL + `,
						'created_at', decision.created_at
					)
					from (select * from match_decisions where match_review_id = review.id
						order by expected_lock_version desc limit 1) decision
					where decision.decision <> 'revert'
				),
				'decision_history', history.entries,
				'decision_history_cursor', history.next_cursor,
				'investigation_running', review.investigation_running,
				'has_related_evidence', exists (
					select 1 from claims where subject_source_record_id = review.source_record_id
						and kind in ('relationship', 'event')
				) or exists (
					select 1 from claims where object_source_record_id = review.source_record_id
						and kind in ('relationship', 'event')
				),
				'created_at', review.created_at,
				'updated_at', greatest(review.created_at, history.updated_at)
		)
		from review_data review
		left join candidate_data on candidate_data.match_review_id = review.id
		cross join lateral (
			with page as materialized (
				select * from match_decisions where match_review_id = review.id
				order by expected_lock_version desc limit (` + reviewContextPageSize + ` + 1)
			)
			select coalesce(jsonb_agg(` + reviewHistoryEntrySQL + `
				order by decision.expected_lock_version), '[]'::jsonb) as entries,
				(select created_at from page order by expected_lock_version desc limit 1) as updated_at,
				case when (select count(*) from page) > ` + reviewContextPageSize + `
					then (array_agg(decision.id order by decision.expected_lock_version))[1] end as next_cursor
			from (select * from page order by expected_lock_version desc limit ` + reviewContextPageSize + `) decision
		) history
`

func queryReviewJSON(ctx context.Context, db DBTX, query string, args ...any) ([]byte, error) {
	var body []byte
	err := db.QueryRow(ctx, query, args...).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, investigations.ErrReviewNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read review: %w", err)
	}
	return body, nil
}
