-- +goose Up

CREATE TABLE organization_name_projection_locks (
    source_record_id UUID PRIMARY KEY
        REFERENCES source_records(id) ON DELETE RESTRICT,
    revision BIGINT NOT NULL DEFAULT 0 CHECK (revision >= 0)
);

-- +goose StatementBegin
CREATE FUNCTION advance_organization_name_projection_lock(target_source_record_id UUID)
RETURNS VOID
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
    INSERT INTO organization_name_projection_locks (source_record_id, revision)
    VALUES (target_source_record_id, 1)
    ON CONFLICT (source_record_id)
    DO UPDATE SET revision = organization_name_projection_locks.revision + 1;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION organization_canonical_name(target_entity_id UUID)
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
CREATE FUNCTION refresh_organization_canonical_name(target_entity_id UUID)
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
CREATE FUNCTION refresh_organization_canonical_name_from_link()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM entities
        WHERE id = NEW.entity_id AND entity_type = 'organization'
    ) THEN
        PERFORM advance_organization_name_projection_lock(NEW.source_record_id);
        PERFORM refresh_organization_canonical_name(NEW.entity_id);
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER entity_records_refresh_organization_canonical_name
AFTER INSERT OR UPDATE OF active ON entity_records
FOR EACH ROW
EXECUTE FUNCTION refresh_organization_canonical_name_from_link();

-- +goose StatementBegin
CREATE FUNCTION refresh_organization_canonical_name_from_claim()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
    linked_entity_id UUID;
BEGIN
    IF NEW.kind = 'attribute' AND NEW.predicate = 'name' THEN
        PERFORM advance_organization_name_projection_lock(NEW.subject_source_record_id);
        FOR linked_entity_id IN
            SELECT link.entity_id
            FROM entity_records AS link
            JOIN entities AS entity ON entity.id = link.entity_id
            WHERE link.source_record_id = NEW.subject_source_record_id
                AND link.active
                AND entity.entity_type = 'organization'
            ORDER BY link.entity_id
        LOOP
            PERFORM refresh_organization_canonical_name(linked_entity_id);
        END LOOP;
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER claims_refresh_organization_canonical_name
AFTER INSERT ON claims
FOR EACH ROW
EXECUTE FUNCTION refresh_organization_canonical_name_from_claim();

-- Existing organizations may predate the canonical projection trigger.
-- Rebuild their display names from the current active source claims.
-- +goose StatementBegin
DO $$
DECLARE
    organization_id UUID;
BEGIN
    FOR organization_id IN
        SELECT id FROM entities WHERE entity_type = 'organization' ORDER BY id
    LOOP
        PERFORM refresh_organization_canonical_name(organization_id);
    END LOOP;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION protect_organization_canonical_name()
RETURNS TRIGGER
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
    IF NEW.entity_type IS DISTINCT FROM OLD.entity_type THEN
        RAISE EXCEPTION 'entity type is immutable';
    END IF;
    IF OLD.entity_type = 'organization'
        AND NEW.display_name IS DISTINCT FROM OLD.display_name
        AND NEW.display_name IS DISTINCT FROM organization_canonical_name(NEW.id) THEN
        RAISE EXCEPTION 'organization display_name must match active source claims';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER entities_protect_organization_canonical_name
BEFORE UPDATE OF entity_type, display_name ON entities
FOR EACH ROW
EXECUTE FUNCTION protect_organization_canonical_name();

-- A transaction may create an organization before appending the decision that
-- authorizes it, so enforce this invariant when the transaction commits.
-- +goose StatementBegin
CREATE FUNCTION require_organization_creation_decision()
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
BEGIN
    IF EXISTS (
        SELECT 1
        FROM entities AS entity
        WHERE entity.entity_type = 'organization'
            AND (
                NOT EXISTS (
                    SELECT 1
                    FROM match_decisions AS decision
                    WHERE decision.resolved_entity_id = entity.id
                        AND decision.decision IN ('select_candidate', 'none_of_above')
                )
                OR entity.display_name IS DISTINCT FROM organization_canonical_name(entity.id)
            )
    ) THEN
        RAISE EXCEPTION 'existing organizations must have a match decision and a canonical display name before migration';
    END IF;
END;
$$;
-- +goose StatementEnd

CREATE CONSTRAINT TRIGGER organizations_require_creation_decision
AFTER INSERT ON entities
DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW
EXECUTE FUNCTION require_organization_creation_decision();

-- +goose Down

DROP TRIGGER organizations_require_creation_decision ON entities;
DROP FUNCTION require_organization_creation_decision();
DROP TRIGGER entities_protect_organization_canonical_name ON entities;
DROP FUNCTION protect_organization_canonical_name();
DROP TRIGGER claims_refresh_organization_canonical_name ON claims;
DROP FUNCTION refresh_organization_canonical_name_from_claim();
DROP TRIGGER entity_records_refresh_organization_canonical_name ON entity_records;
DROP FUNCTION refresh_organization_canonical_name_from_link();
DROP FUNCTION refresh_organization_canonical_name(UUID);
DROP FUNCTION organization_canonical_name(UUID);
DROP FUNCTION advance_organization_name_projection_lock(UUID);
DROP TABLE organization_name_projection_locks;
