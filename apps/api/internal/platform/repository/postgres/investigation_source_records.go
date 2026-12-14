package postgres

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

const investigationSourceRecordsSQL = `
	with ` + icijOfficerDuplicatesSQL + `, jobs as materialized (
		select job.id, job.purpose
		from source_jobs job join sources source on source.id = job.source_id
		where job.investigation_id = $1 and source.code = $3
	), page as materialized (
		select record.id, record.record_type, record.external_id, record.raw_data, jobs.purpose, run.active
		from jobs
		join source_job_results result on result.source_job_id = jobs.id and result.applied
		join processing_runs run on run.source_job_result_id = result.id
		join source_records record on record.processing_run_id = run.id
		where ($4::uuid is null or record.id > $4)
			and ($3 <> 'icij' or not exists (select 1 from icij_officer_duplicates duplicate where duplicate.id = record.id))
		order by record.id
		limit $5
	)
	select record.id, record.record_type, record.purpose,
	       left(coalesce(evidence.name, ` + reviewRawDataNameSQL + `), 500),
	       case when length(record.external_id) > 500
	           then left(record.external_id, 499) || '…' else record.external_id end,
	       evidence.id, review.id, link.entity_id, confirmation.entity_type, record.active
	from (select 1 from jobs limit 1) source
	left join page record on true
	left join lateral (
		select attribute.id, attribute.name
		from (
			select claim.id, case when claim.predicate = 'name' then coalesce(
				case when jsonb_typeof(claim.raw_value) = 'string'
					and btrim(claim.raw_value #>> '{}', $2) <> '' then claim.raw_value #>> '{}' end,
				case when jsonb_typeof(claim.normalized_value) = 'string'
					and btrim(claim.normalized_value #>> '{}', $2) <> '' then claim.normalized_value #>> '{}' end
			) end as name
			from claims claim
			where claim.subject_source_record_id = record.id and claim.kind = 'attribute'
		) attribute
		order by (attribute.name is not null) desc, attribute.id
		limit 1
	) evidence on true
	left join lateral (
		select id from match_reviews
		where source_record_id = record.id
		order by (status = 'open') desc, created_at desc, id desc
		limit 1
	) review on true
	left join active_resolution_mappings link on link.source_record_id = record.id
	left join icij_officer_type_confirmations confirmation on confirmation.source_record_id = record.id
	order by record.id
`

func (s *InvestigationStore) ListSourceRecords(ctx context.Context, id uuid.UUID, code string, after *uuid.UUID) ([]investigations.SourceRecordSummary, error) {
	return listInvestigationSourceRecords(ctx, s.pool, id, code, after)
}

func listInvestigationSourceRecords(ctx context.Context, db DBTX, id uuid.UUID, code string, after *uuid.UUID) ([]investigations.SourceRecordSummary, error) {
	rows, err := db.Query(ctx, investigationSourceRecordsSQL,
		id, nameBlankCharacters, code, after, investigations.SourceRecordPageSize+1)
	if err != nil {
		return nil, fmt.Errorf("list investigation source records: %w", err)
	}
	defer rows.Close()
	found := false
	var records []investigations.SourceRecordSummary
	for rows.Next() {
		found = true
		var record investigations.SourceRecordSummary
		var recordID *uuid.UUID
		var recordType, purpose *string
		if err := rows.Scan(&recordID, &recordType, &purpose, &record.Name, &record.ExternalIDPreview,
			&record.EvidenceClaimID, &record.ReviewID, &record.EntityID, &record.ConfirmedOfficerType, &record.SourceActive); err != nil {
			return nil, fmt.Errorf("scan investigation source record: %w", err)
		}
		if recordID != nil {
			record.ID, record.Type, record.Purpose = *recordID, *recordType, *purpose
			records = append(records, record)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read investigation source records: %w", err)
	}
	if !found {
		return nil, apperrors.ErrNotFound
	}
	return records, nil
}
