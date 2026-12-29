package postgres

const icijOfficerDuplicatesSQL = `
	icij_officer_duplicates as materialized (
		select id from (
			select record.id,
			       row_number() over (
			           partition by record.external_id,
			                        case when coverage.year is null then record.raw_data
			                             else record.raw_data - 'valid_until' end,
			                        coverage.year is not null
			           order by run.active desc, coverage.year desc nulls last,
			                    exists (select 1 from entity_records link
			                            where link.source_record_id = record.id and link.active) desc,
			                    exists (select 1 from icij_officer_type_confirmations confirmation
			                            where confirmation.source_record_id = record.id) desc,
			                    record.created_at desc, record.id desc
			       ) as position
			from source_jobs job
			join sources source on source.id = job.source_id and source.code = 'icij'
			join source_job_results result on result.source_job_id = job.id and result.applied
			join processing_runs run on run.source_job_result_id = result.id
			join source_records record on record.processing_run_id = run.id
			cross join lateral (
				select substring(record.raw_data->>'valid_until' from '^Provider data is current through ([0-9]{4})$') as year
			) coverage
			where job.investigation_id = $1 and job.purpose = 'subject_discovery'
				and record.record_type = 'Officer' and record.schema_version = 'icij-officer/1'
				and record.external_id = record.raw_data->>'node_id'
				and nullif(btrim(record.raw_data->>'name'), '') is not null
				and nullif(btrim(record.raw_data->>'sourceID'), '') is not null
				and exists (select 1 from claims
				            where subject_source_record_id = record.id and kind = 'attribute' and predicate = 'name')
		) ranked where position > 1
	)
`

const pendingICIJOfficerSQL = `
	select record.id
	from source_jobs officer_job
	join sources source on source.id = officer_job.source_id and source.code = 'icij'
	join source_job_results result on result.source_job_id = officer_job.id and result.applied
	join processing_runs run on run.source_job_result_id = result.id and run.active
	join source_records record on record.processing_run_id = run.id
	where officer_job.investigation_id = i.id and i.status = 'running' and i.subject_type = 'person'
		and officer_job.purpose = 'subject_discovery'
		and record.record_type = 'Officer' and record.schema_version = 'icij-officer/1'
		and not exists (select 1 from active_investigation_entities
			where investigation_id = i.id and inclusion_reason = 'root')
		and exists (select 1 from claims where subject_source_record_id = record.id and kind = 'attribute' and predicate = 'name')
		and not exists (select 1 from icij_officer_type_confirmations where source_record_id = record.id)
		and not exists (select 1 from match_reviews where source_record_id = record.id)
		and not exists (select 1 from entity_records where source_record_id = record.id and active)
		and not exists (select 1 from icij_officer_duplicates duplicate where duplicate.id = record.id)
`
