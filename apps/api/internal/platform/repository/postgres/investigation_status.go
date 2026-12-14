package postgres

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

const investigationStatusSQL = `
	with ` + icijOfficerDuplicatesSQL + `, target as materialized (
		select i.id, i.status, i.stage, i.state_version,
		       reviews.open_count, reviews.total_count, greatest(i.updated_at, reviews.updated_at) as updated_at,
		       case when jsonb_typeof(i.subject_query->'name') = 'string'
		           then nullif(left(i.subject_query->>'name', 500), '') end as subject_name,
		       (select entity_id from active_investigation_entities
		        where investigation_id = i.id and inclusion_reason = 'root'
		        order by added_at, entity_id limit 1) as root_entity_id,
		       officer.id as pending_officer_id
		from investigations i
		cross join lateral (
			select count(*) filter (where i.status = 'running' and review.status = 'open'
				and run.active and result.applied) as open_count,
			       count(*) as total_count,
			       max(greatest(review.created_at, review.resolved_at, decisions.updated_at)) as updated_at
			from source_jobs review_job
			join source_job_results result on result.source_job_id = review_job.id
			join processing_runs run on run.source_job_result_id = result.id
			join source_records record on record.processing_run_id = run.id
			join match_reviews review on review.source_record_id = record.id
			left join lateral (
				select decision.created_at as updated_at
				from match_decisions decision
				where decision.match_review_id = review.id
				order by decision.expected_lock_version desc limit 1
			) decisions on true
			where review_job.investigation_id = i.id
		) reviews
		left join lateral (
			select record.id
			from source_jobs officer_job
			join sources source on source.id = officer_job.source_id and source.code = 'icij'
			join source_job_results result on result.source_job_id = officer_job.id and result.applied
			join processing_runs run on run.source_job_result_id = result.id and run.active
			join source_records record on record.processing_run_id = run.id
			where officer_job.investigation_id = i.id and i.status = 'running' and i.subject_type = 'person'
				and officer_job.purpose = 'subject_discovery'
				and record.record_type = 'Officer' and record.schema_version = 'icij-officer/1'
				and exists (select 1 from claims where subject_source_record_id = record.id and kind = 'attribute' and predicate = 'name')
				and not exists (select 1 from icij_officer_type_confirmations where source_record_id = record.id)
				and not exists (select 1 from match_reviews where source_record_id = record.id)
				and not exists (select 1 from entity_records where source_record_id = record.id and active)
				and not exists (select 1 from icij_officer_duplicates duplicate where duplicate.id = record.id)
			order by record.created_at desc, record.id limit 1
		) officer on true
		where i.id = $1
	)
	select i.status, i.stage, i.state_version, i.open_count, i.total_count, i.updated_at, i.subject_name, i.root_entity_id,
	       i.pending_officer_id, case when $2::uuid is not null then exists (
	           select 1 from active_investigation_entities membership
	           where membership.investigation_id = i.id and membership.entity_id = $2
	       ) end,
	       job.id, coalesce(source.code, ''), coalesce(source.name, ''), coalesce(job.status, ''),
	       coalesce(job.attempt_no, 0), coalesce(job.updated_at, i.updated_at),
	       job.next_attempt_at, coalesce(job.last_error_code, ''), job.last_error_at,
	       (select count(*) from source_job_results result
	        join processing_runs run on run.source_job_result_id = result.id
	        join source_records record on record.processing_run_id = run.id
	        where result.source_job_id = job.id and result.applied
	            and not exists (select 1 from icij_officer_duplicates duplicate where duplicate.id = record.id))
	from target i
	left join source_jobs job on job.investigation_id = i.id
	left join sources source on source.id = job.source_id
`

func (s *InvestigationStore) ReadStatus(ctx context.Context, id uuid.UUID, memberEntityID *uuid.UUID) (investigations.StatusSnapshot, error) {
	return readInvestigationStatus(ctx, s.pool, id, memberEntityID)
}

func readInvestigationStatus(ctx context.Context, db DBTX, id uuid.UUID, memberEntityID *uuid.UUID) (investigations.StatusSnapshot, error) {
	rows, err := db.Query(ctx, investigationStatusSQL, id, memberEntityID)
	if err != nil {
		return investigations.StatusSnapshot{}, fmt.Errorf("query investigation status: %w", err)
	}
	defer rows.Close()

	var snapshot investigations.StatusSnapshot
	found := false
	for rows.Next() {
		found = true
		var job investigations.StatusJob
		var jobID *uuid.UUID
		if err := rows.Scan(
			&snapshot.Status, &snapshot.Stage, &snapshot.StateVersion, &snapshot.PendingReviewCount, &snapshot.ReviewCount, &snapshot.UpdatedAt,
			&snapshot.SubjectName, &snapshot.RootEntityID, &snapshot.PendingOfficerRecordID, &snapshot.MemberEntityActive,
			&jobID, &job.SourceCode, &job.SourceName, &job.Status,
			&job.AttemptNo, &job.UpdatedAt, &job.NextAttemptAt, &job.ErrorCode, &job.ErrorAt, &job.RecordCount,
		); err != nil {
			return investigations.StatusSnapshot{}, fmt.Errorf("scan investigation status: %w", err)
		}
		if jobID != nil {
			job.ID = *jobID
			snapshot.Jobs = append(snapshot.Jobs, job)
		}
	}
	if err := rows.Err(); err != nil {
		return investigations.StatusSnapshot{}, fmt.Errorf("read investigation status: %w", err)
	}
	if !found {
		return investigations.StatusSnapshot{}, apperrors.ErrNotFound
	}
	return snapshot, nil
}
