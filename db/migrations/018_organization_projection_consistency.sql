-- +goose Up

LOCK TABLE claims, entity_records, entities, match_decisions IN SHARE ROW EXCLUSIVE MODE NOWAIT;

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
CREATE OR REPLACE FUNCTION refresh_organization_canonical_name(target_entity_id UUID)
RETURNS VOID
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
    canonical_name TEXT;
BEGIN
    PERFORM 1
    FROM entities
    WHERE id = target_entity_id AND entity_type = 'organization'
    FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;

    canonical_name := organization_canonical_name(target_entity_id);
    UPDATE entities AS entity
    SET display_name = canonical_name,
        updated_at = CASE WHEN entity.display_name IS DISTINCT FROM canonical_name
            THEN GREATEST(entity.updated_at, statement_timestamp())
            ELSE entity.updated_at END
    WHERE entity.id = target_entity_id;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION require_organization_creation_decision()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
    IF NEW.entity_type = 'organization'
        AND NOT EXISTS (
            SELECT 1
            FROM match_decisions AS decision
            JOIN match_reviews AS review ON review.id = decision.match_review_id
            JOIN source_records AS record ON record.id = review.source_record_id
            WHERE decision.resolved_entity_id = NEW.id
                AND decision.decision = 'none_of_above'
                AND record.record_type = 'organization'
        ) THEN
        RAISE EXCEPTION 'organization % requires a none_of_above decision for an organization source record', NEW.id;
    END IF;
    IF NEW.entity_type = 'organization'
        AND (
            SELECT display_name
            FROM entities
            WHERE id = NEW.id
        ) IS DISTINCT FROM organization_canonical_name(NEW.id) THEN
        RAISE EXCEPTION 'organization % display_name must match active source claims', NEW.id;
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION require_organization_resolution_record_type()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
    target_entity_id UUID;
    target_record_id UUID;
BEGIN
    IF TG_TABLE_NAME = 'match_decisions' THEN
        target_entity_id := NEW.resolved_entity_id;
        IF target_entity_id IS NULL THEN
            RETURN NEW;
        END IF;
        SELECT source_record_id INTO target_record_id
        FROM match_reviews WHERE id = NEW.match_review_id;
    ELSE
        target_entity_id := NEW.entity_id;
        target_record_id := NEW.source_record_id;
    END IF;
    IF EXISTS (
        SELECT 1
        FROM entities AS entity
        JOIN source_records AS record ON record.id = target_record_id
        WHERE entity.id = target_entity_id
            AND entity.entity_type = 'organization'
            AND record.record_type <> 'organization'
    ) THEN
        RAISE EXCEPTION 'organization resolution requires an organization source record';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER entity_records_require_organization_record_type
BEFORE INSERT ON entity_records
FOR EACH ROW EXECUTE FUNCTION require_organization_resolution_record_type();

CREATE TRIGGER match_decisions_require_organization_record_type
BEFORE INSERT ON match_decisions
FOR EACH ROW EXECUTE FUNCTION require_organization_resolution_record_type();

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

LOCK TABLE entity_records, match_decisions IN ACCESS EXCLUSIVE MODE NOWAIT;
LOCK TABLE claims, entities IN SHARE ROW EXCLUSIVE MODE NOWAIT;

DROP TRIGGER match_decisions_require_organization_record_type ON match_decisions;
DROP TRIGGER entity_records_require_organization_record_type ON entity_records;
DROP FUNCTION require_organization_resolution_record_type();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION organization_canonical_name(target_entity_id UUID)
RETURNS TEXT
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
    canonical_name TEXT;
BEGIN
    SELECT COALESCE((
        SELECT COALESCE(
                CASE
                    WHEN length(btrim(claim.raw_value #>> '{}')) > 0
                    THEN claim.raw_value #>> '{}'
                END,
                CASE
                    WHEN length(btrim(claim.normalized_value #>> '{}')) > 0
                    THEN claim.normalized_value #>> '{}'
                END
            )
        FROM entity_records AS link
        JOIN claims AS claim ON claim.subject_source_record_id = link.source_record_id
        WHERE link.entity_id = target_entity_id
            AND link.active
            AND claim.kind = 'attribute'
            AND claim.predicate = 'name'
            AND coalesce(jsonb_typeof(claim.normalized_value), 'null') IN ('string', 'null')
            AND coalesce(jsonb_typeof(claim.raw_value), 'null') IN ('string', 'null')
            AND (
                (
                    jsonb_typeof(claim.normalized_value) = 'string'
                    AND length(btrim(claim.normalized_value #>> '{}')) > 0
                )
                OR (
                    jsonb_typeof(claim.raw_value) = 'string'
                    AND length(btrim(claim.raw_value #>> '{}')) > 0
                )
            )
            AND (
                NOT (claim.qualifiers ? 'variant_type')
                OR (
                    jsonb_typeof(claim.qualifiers->'variant_type') = 'null'
                    OR (
                        jsonb_typeof(claim.qualifiers->'variant_type') = 'string'
                        AND btrim(claim.qualifiers->>'variant_type') = ''
                    )
                )
            )
        ORDER BY COALESCE(
                CASE
                    WHEN length(btrim(claim.normalized_value #>> '{}')) > 0
                    THEN claim.normalized_value #>> '{}'
                END,
                CASE
                    WHEN length(btrim(claim.raw_value #>> '{}')) > 0
                    THEN claim.raw_value #>> '{}'
                END
            ) COLLATE "C",
            COALESCE(
                CASE
                    WHEN length(btrim(claim.raw_value #>> '{}')) > 0
                    THEN claim.raw_value #>> '{}'
                END,
                CASE
                    WHEN length(btrim(claim.normalized_value #>> '{}')) > 0
                    THEN claim.normalized_value #>> '{}'
                END
            ) COLLATE "C",
            claim.id
        LIMIT 1
    ), 'Organization without a reported name')
    INTO canonical_name;
    RETURN canonical_name;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION refresh_organization_canonical_name(target_entity_id UUID)
RETURNS VOID
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
    canonical_name TEXT;
BEGIN
    PERFORM 1
    FROM entities
    WHERE id = target_entity_id AND entity_type = 'organization'
    FOR UPDATE;
    IF NOT FOUND THEN
        RETURN;
    END IF;

    canonical_name := organization_canonical_name(target_entity_id);
    UPDATE entities AS entity
    SET display_name = canonical_name,
        updated_at = NOW()
    WHERE entity.id = target_entity_id
        AND entity.display_name IS DISTINCT FROM canonical_name;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION require_organization_creation_decision()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
    IF NEW.entity_type = 'organization'
        AND NOT EXISTS (
            SELECT 1
            FROM match_decisions
            WHERE resolved_entity_id = NEW.id
                AND decision IN ('select_candidate', 'none_of_above')
        ) THEN
        RAISE EXCEPTION 'organization % requires a match decision', NEW.id;
    END IF;
    IF NEW.entity_type = 'organization'
        AND (
            SELECT display_name
            FROM entities
            WHERE id = NEW.id
        ) IS DISTINCT FROM organization_canonical_name(NEW.id) THEN
        RAISE EXCEPTION 'organization % display_name must match active source claims', NEW.id;
    END IF;
    RETURN NULL;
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
