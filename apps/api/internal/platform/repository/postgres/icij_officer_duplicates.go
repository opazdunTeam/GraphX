package postgres

const icijOfficerDuplicatesSQL = `
	icij_officer_duplicates as materialized (
		select id from (
			select record.id,
			       row_number() over (
			           partition by case when coverage.year is null then record.raw_data - 'node_id'
			                             else record.raw_data - 'node_id' - 'valid_until' end,
			                        coverage.year is not null
			           order by run.active desc, coverage.year desc nulls last, record.created_at desc,
			                    exists (select 1 from entity_records link
			                            where link.source_record_id = record.id and link.active) desc,
			                    length(record.external_id) desc, record.external_id desc, record.id desc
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
