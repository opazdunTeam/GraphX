-- +goose Up

CREATE TABLE icij_officer_type_confirmations (
    source_record_id UUID PRIMARY KEY REFERENCES source_records(id) ON DELETE RESTRICT,
    entity_type TEXT NOT NULL CHECK (entity_type IN ('person', 'organization')),
    reason TEXT NOT NULL CHECK (
        char_length(reason) <= 1000 AND btrim(
            reason,
            U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000'
        ) <> ''
    ),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- +goose StatementBegin
CREATE FUNCTION icij_officer_discovery_investigation(record_id UUID)
RETURNS UUID
LANGUAGE SQL
STABLE
AS $$
    SELECT investigation.id
    FROM source_records record
    JOIN processing_runs run ON run.id = record.processing_run_id
    JOIN source_job_results result ON result.id = run.source_job_result_id AND result.applied
    JOIN source_jobs job ON job.id = result.source_job_id
    JOIN sources source ON source.id = job.source_id
    JOIN investigations investigation ON investigation.id = job.investigation_id
    WHERE record.id = record_id
        AND investigation.subject_type = 'person' AND job.purpose = 'subject_discovery'
        AND source.code = 'icij' AND record.record_type = 'Officer'
        AND record.schema_version = 'icij-officer/1'
        AND EXISTS (
            SELECT 1 FROM claims claim WHERE claim.subject_source_record_id = record.id
                AND claim.kind = 'attribute' AND claim.predicate = 'name'
        );
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION validate_icij_officer_confirmation_insert()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF icij_officer_discovery_investigation(NEW.source_record_id) IS NULL THEN
        RAISE EXCEPTION 'confirmation requires an applied ICIJ Officer record from person discovery';
    END IF;
    PERFORM assert_record_canonicalization_allowed(NEW.source_record_id);
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER icij_officer_confirmation_insert
BEFORE INSERT ON icij_officer_type_confirmations
FOR EACH ROW EXECUTE FUNCTION validate_icij_officer_confirmation_insert();

-- +goose StatementBegin
CREATE FUNCTION prevent_icij_officer_confirmation_mutation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'ICIJ Officer type confirmations are append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER icij_officer_confirmation_append_only
BEFORE UPDATE OR DELETE ON icij_officer_type_confirmations
FOR EACH ROW EXECUTE FUNCTION prevent_icij_officer_confirmation_mutation();

-- +goose Down

DROP TABLE icij_officer_type_confirmations;
DROP FUNCTION prevent_icij_officer_confirmation_mutation();
DROP FUNCTION validate_icij_officer_confirmation_insert();
DROP FUNCTION icij_officer_discovery_investigation(UUID);
