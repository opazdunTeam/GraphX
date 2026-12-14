-- +goose Up

LOCK TABLE processing_runs, claims, entity_records, entities IN SHARE ROW EXCLUSIVE MODE NOWAIT;

ALTER TABLE entities ADD COLUMN resolution_revision BIGINT NOT NULL DEFAULT 0 CHECK (resolution_revision >= 0);

CREATE VIEW investigation_projection_versions AS
SELECT investigation.id, investigation.state_version + coalesce((
    SELECT sum(entity.resolution_revision)::BIGINT
    FROM investigation_entities AS membership
    JOIN entities AS entity ON entity.id = membership.entity_id
    WHERE membership.investigation_id = investigation.id
), 0) AS state_version
FROM investigations AS investigation;

CREATE VIEW active_resolution_mappings AS
SELECT link.*
FROM entity_records AS link
JOIN source_records AS record ON record.id = link.source_record_id
JOIN processing_runs AS run ON run.id = record.processing_run_id AND run.active
WHERE link.active;

CREATE VIEW active_resolution_names AS
SELECT projection.*
FROM entity_names AS projection
JOIN claims AS claim ON claim.id = projection.claim_id
JOIN active_resolution_mappings AS link
    ON link.source_record_id = claim.subject_source_record_id AND link.entity_id = projection.entity_id
WHERE projection.active;

CREATE VIEW active_resolution_identifiers AS
SELECT projection.*
FROM entity_identifiers AS projection
JOIN claims AS claim ON claim.id = projection.claim_id
JOIN active_resolution_mappings AS link
    ON link.source_record_id = claim.subject_source_record_id AND link.entity_id = projection.entity_id
WHERE projection.active;

CREATE VIEW relationship_projection_states AS
SELECT relationship.*,
    CASE WHEN EXISTS (
        SELECT 1 FROM relationship_claim_observations AS evidence
        WHERE evidence.relationship_id = relationship.id AND evidence.active
    ) THEN 'active' ELSE 'superseded' END AS status
FROM relationships AS relationship;

CREATE OR REPLACE VIEW active_relationships AS
SELECT id, from_entity_id, to_entity_id, relationship_type, created_at
FROM relationship_projection_states
WHERE status = 'active';

CREATE VIEW active_investigation_entities AS
WITH supported AS (
    SELECT membership.*, mappings.active_discovery_since,
        CASE
            WHEN membership.inclusion_reason = 'root' AND NOT mappings.has_history THEN 0
            WHEN mappings.active_discovery_since IS NOT NULL THEN 1
        END AS root_priority
    FROM investigation_entities AS membership
    JOIN investigations AS investigation ON investigation.id = membership.investigation_id
    CROSS JOIN LATERAL (
        SELECT count(*) > 0 AS has_history,
            coalesce(bool_or(link.active AND run.active AND result.applied), false) AS has_active,
            min(link.linked_at) FILTER (WHERE link.active AND run.active AND result.applied
                AND job.purpose = 'subject_discovery'
                AND entity.entity_type = investigation.subject_type) AS active_discovery_since
        FROM entity_records AS link
        JOIN entities AS entity ON entity.id = link.entity_id
        JOIN source_records AS record ON record.id = link.source_record_id
        JOIN processing_runs AS run ON run.id = record.processing_run_id
        JOIN source_job_results AS result ON result.id = run.source_job_result_id
        JOIN source_jobs AS job ON job.id = result.source_job_id
        WHERE link.entity_id = membership.entity_id AND job.investigation_id = membership.investigation_id
    ) AS mappings
    WHERE membership.inclusion_reason NOT IN ('root', 'resolution')
        OR NOT mappings.has_history OR mappings.has_active
), ranked AS (
    SELECT supported.*, row_number() OVER (
        PARTITION BY investigation_id
        ORDER BY root_priority NULLS LAST, active_discovery_since NULLS LAST, added_at, entity_id
    ) AS root_rank
    FROM supported
)
SELECT investigation_id, entity_id, depth,
    CASE
        WHEN root_rank = 1 AND root_priority IS NOT NULL THEN 'root'
        WHEN inclusion_reason = 'root' THEN 'resolution'
        ELSE inclusion_reason
    END AS inclusion_reason,
    added_at
FROM ranked;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION organization_canonical_name(target_entity_id UUID)
RETURNS TEXT
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
    whitespace CONSTANT TEXT := U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000';
    blank_characters CONSTANT TEXT := whitespace
        || U&'\0001\0002\0003\0004\0005\0006\0007\0008\000E\000F\0010\0011\0012\0013\0014\0015\0016\0017\0018\0019\001A\001B\001C\001D\001E\001F'
        || U&'\007F\0080\0081\0082\0083\0084\0086\0087\0088\0089\008A\008B\008C\008D\008E\008F\0090\0091\0092\0093\0094\0095\0096\0097\0098\0099\009A\009B\009C\009D\009E\009F';
    canonical_name TEXT;
BEGIN
    SELECT COALESCE((
        SELECT COALESCE(name.raw_name, name.normalized_name)
        FROM active_resolution_mappings AS link
        JOIN source_records AS record ON record.id = link.source_record_id
            AND record.record_type = 'organization'
        JOIN claims AS claim ON claim.subject_source_record_id = link.source_record_id
        CROSS JOIN LATERAL (
            SELECT
                CASE WHEN btrim(claim.raw_value #>> '{}', blank_characters) <> ''
                    THEN claim.raw_value #>> '{}' END AS raw_name,
                CASE WHEN btrim(claim.normalized_value #>> '{}', blank_characters) <> ''
                    THEN claim.normalized_value #>> '{}' END AS normalized_name
        ) AS name
        WHERE link.entity_id = target_entity_id
            AND claim.kind = 'attribute'
            AND claim.predicate = 'name'
            AND coalesce(jsonb_typeof(claim.normalized_value), 'null') IN ('string', 'null')
            AND coalesce(jsonb_typeof(claim.raw_value), 'null') IN ('string', 'null')
            AND (name.raw_name IS NOT NULL OR name.normalized_name IS NOT NULL)
            AND (
                claim.qualifiers->>'variant_type' IS NULL
                OR (
                    jsonb_typeof(claim.qualifiers->'variant_type') = 'string'
                    AND btrim(claim.qualifiers->>'variant_type', whitespace) = ''
                )
            )
        ORDER BY COALESCE(name.normalized_name, name.raw_name) COLLATE "C",
            COALESCE(name.raw_name, name.normalized_name) COLLATE "C",
            claim.id
        LIMIT 1
    ), 'Organization without a reported name')
    INTO canonical_name;
    RETURN canonical_name;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION refresh_person_resolution_name(target_entity_id UUID)
RETURNS VOID
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
    blank_characters CONSTANT TEXT :=
        U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000'
        || U&'\0001\0002\0003\0004\0005\0006\0007\0008\000E\000F\0010\0011\0012\0013\0014\0015\0016\0017\0018\0019\001A\001B\001C\001D\001E\001F'
        || U&'\007F\0080\0081\0082\0083\0084\0086\0087\0088\0089\008A\008B\008C\008D\008E\008F\0090\0091\0092\0093\0094\0095\0096\0097\0098\0099\009A\009B\009C\009D\009E\009F';
    replacement_name TEXT;
BEGIN
    PERFORM 1 FROM entities WHERE id = target_entity_id AND entity_type = 'person' FOR NO KEY UPDATE;
    IF NOT FOUND OR NOT EXISTS (
        SELECT 1 FROM entity_records AS history
        JOIN source_records AS record ON record.id = history.source_record_id
        JOIN processing_runs AS run ON run.id = record.processing_run_id
        WHERE history.entity_id = target_entity_id AND (NOT history.active OR NOT run.active)
    ) THEN
        RETURN;
    END IF;

    SELECT coalesce((
        SELECT coalesce(claim_name.name,
            CASE WHEN jsonb_typeof(record.raw_data->'name') = 'string'
                AND btrim(record.raw_data->>'name', blank_characters) <> ''
                THEN record.raw_data->>'name' END)
        FROM active_resolution_mappings AS link
        JOIN source_records AS record ON record.id = link.source_record_id
        LEFT JOIN LATERAL (
            SELECT coalesce(
                CASE WHEN btrim(claim.raw_value #>> '{}', blank_characters) <> ''
                    THEN claim.raw_value #>> '{}' END,
                claim.normalized_value #>> '{}'
            ) AS name
            FROM claims AS claim
            WHERE claim.subject_source_record_id = record.id
                AND claim.kind = 'attribute' AND claim.predicate = 'name'
                AND coalesce(jsonb_typeof(claim.raw_value), 'null') IN ('string', 'null')
                AND coalesce(jsonb_typeof(claim.normalized_value), 'null') IN ('string', 'null')
                AND (btrim(claim.raw_value #>> '{}', blank_characters) <> ''
                    OR btrim(claim.normalized_value #>> '{}', blank_characters) <> '')
            ORDER BY claim.id LIMIT 1
        ) AS claim_name ON true
        WHERE link.entity_id = target_entity_id
            AND (claim_name.name IS NOT NULL OR (
                jsonb_typeof(record.raw_data->'name') = 'string'
                AND btrim(record.raw_data->>'name', blank_characters) <> ''
            ))
        ORDER BY link.linked_at, link.id LIMIT 1
    ), 'Person without a reported name') INTO replacement_name;

    UPDATE entities SET display_name = replacement_name,
        updated_at = greatest(updated_at, clock_timestamp())
    WHERE id = target_entity_id AND display_name IS DISTINCT FROM replacement_name;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION refresh_resolution_projections_after_run_deactivation()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
    record_id UUID;
    mapped_entity RECORD;
BEGIN
    FOR record_id IN
        SELECT id FROM source_records
        WHERE processing_run_id = NEW.id AND record_type = 'organization'
        ORDER BY id
    LOOP
        PERFORM advance_organization_name_projection_lock(record_id);
    END LOOP;

    FOR mapped_entity IN
        WITH affected AS (
            SELECT link.entity_id, TRUE AS direct_mapping
            FROM source_records AS record
            JOIN entity_records AS link ON link.source_record_id = record.id AND link.active
            WHERE record.processing_run_id = NEW.id
            UNION ALL
            SELECT link.entity_id, FALSE
            FROM source_records AS object
            JOIN claims AS claim ON claim.object_source_record_id = object.id AND claim.kind = 'event'
            JOIN active_resolution_mappings AS link ON link.source_record_id = claim.subject_source_record_id
            WHERE object.processing_run_id = NEW.id
        )
        SELECT entity.id, entity.entity_type, bool_or(affected.direct_mapping) AS direct_mapping
        FROM affected JOIN entities AS entity ON entity.id = affected.entity_id
        GROUP BY entity.id
        ORDER BY entity.id
    LOOP
        IF mapped_entity.direct_mapping THEN
            IF mapped_entity.entity_type = 'organization' THEN
                PERFORM refresh_organization_canonical_name(mapped_entity.id);
            ELSE
                PERFORM refresh_person_resolution_name(mapped_entity.id);
            END IF;
        END IF;
        UPDATE entities SET resolution_revision = resolution_revision + 1 WHERE id = mapped_entity.id;
    END LOOP;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER processing_runs_refresh_resolution_projections
AFTER UPDATE OF active ON processing_runs
FOR EACH ROW WHEN (OLD.active AND NOT NEW.active)
EXECUTE FUNCTION refresh_resolution_projections_after_run_deactivation();

-- +goose StatementBegin
DO $$
DECLARE
    person_id UUID;
BEGIN
    FOR person_id IN
        SELECT DISTINCT entity.id
        FROM entities AS entity
        JOIN entity_records AS link ON link.entity_id = entity.id
        JOIN source_records AS record ON record.id = link.source_record_id
        JOIN processing_runs AS run ON run.id = record.processing_run_id
        WHERE entity.entity_type = 'person' AND (NOT link.active OR NOT run.active)
        ORDER BY entity.id
    LOOP
        PERFORM refresh_person_resolution_name(person_id);
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE
    organization_id UUID;
BEGIN
    FOR organization_id IN
        SELECT id FROM entities
        WHERE entity_type = 'organization'
            AND display_name IS DISTINCT FROM organization_canonical_name(id)
        ORDER BY id
    LOOP
        PERFORM refresh_organization_canonical_name(organization_id);
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose Down

LOCK TABLE processing_runs, claims, entity_records, entities IN SHARE ROW EXCLUSIVE MODE NOWAIT;


DROP TRIGGER processing_runs_refresh_resolution_projections ON processing_runs;
DROP FUNCTION refresh_resolution_projections_after_run_deactivation();
DROP FUNCTION refresh_person_resolution_name(UUID);

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION organization_canonical_name(target_entity_id UUID)
RETURNS TEXT
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
    whitespace CONSTANT TEXT := U&'\0009\000A\000B\000C\000D\0020\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000';
    blank_characters CONSTANT TEXT := whitespace
        || U&'\0001\0002\0003\0004\0005\0006\0007\0008\000E\000F\0010\0011\0012\0013\0014\0015\0016\0017\0018\0019\001A\001B\001C\001D\001E\001F'
        || U&'\007F\0080\0081\0082\0083\0084\0086\0087\0088\0089\008A\008B\008C\008D\008E\008F\0090\0091\0092\0093\0094\0095\0096\0097\0098\0099\009A\009B\009C\009D\009E\009F';
    canonical_name TEXT;
BEGIN
    SELECT COALESCE((
        SELECT COALESCE(name.raw_name, name.normalized_name)
        FROM entity_records AS link
        JOIN source_records AS record ON record.id = link.source_record_id
            AND record.record_type = 'organization'
        JOIN claims AS claim ON claim.subject_source_record_id = link.source_record_id
        CROSS JOIN LATERAL (
            SELECT
                CASE WHEN btrim(claim.raw_value #>> '{}', blank_characters) <> ''
                    THEN claim.raw_value #>> '{}' END AS raw_name,
                CASE WHEN btrim(claim.normalized_value #>> '{}', blank_characters) <> ''
                    THEN claim.normalized_value #>> '{}' END AS normalized_name
        ) AS name
        WHERE link.entity_id = target_entity_id
            AND link.active
            AND claim.kind = 'attribute'
            AND claim.predicate = 'name'
            AND coalesce(jsonb_typeof(claim.normalized_value), 'null') IN ('string', 'null')
            AND coalesce(jsonb_typeof(claim.raw_value), 'null') IN ('string', 'null')
            AND (name.raw_name IS NOT NULL OR name.normalized_name IS NOT NULL)
            AND (
                claim.qualifiers->>'variant_type' IS NULL
                OR (
                    jsonb_typeof(claim.qualifiers->'variant_type') = 'string'
                    AND btrim(claim.qualifiers->>'variant_type', whitespace) = ''
                )
            )
        ORDER BY COALESCE(name.normalized_name, name.raw_name) COLLATE "C",
            COALESCE(name.raw_name, name.normalized_name) COLLATE "C",
            claim.id
        LIMIT 1
    ), 'Organization without a reported name')
    INTO canonical_name;
    RETURN canonical_name;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
DO $$
DECLARE
    organization_id UUID;
BEGIN
    FOR organization_id IN
        SELECT id FROM entities
        WHERE entity_type = 'organization'
            AND display_name IS DISTINCT FROM organization_canonical_name(id)
        ORDER BY id
    LOOP
        PERFORM refresh_organization_canonical_name(organization_id);
    END LOOP;
END;
$$;
-- +goose StatementEnd

DROP VIEW active_resolution_identifiers;
DROP VIEW active_resolution_names;
DROP VIEW active_resolution_mappings;

DROP VIEW investigation_projection_versions;
ALTER TABLE entities DROP COLUMN resolution_revision;

DROP VIEW active_investigation_entities;

CREATE OR REPLACE VIEW active_relationships AS
SELECT relationship.*
FROM relationships AS relationship
WHERE EXISTS (
    SELECT 1 FROM relationship_claim_observations AS evidence
    WHERE evidence.relationship_id = relationship.id AND evidence.active
);

DROP VIEW relationship_projection_states;
