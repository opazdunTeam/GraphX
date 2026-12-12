-- +goose Up

LOCK TABLE claims, entity_records, processing_runs IN SHARE ROW EXCLUSIVE MODE NOWAIT;

CREATE TABLE relationships (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    from_entity_id UUID NOT NULL REFERENCES entities(id) ON DELETE RESTRICT,
    to_entity_id UUID NOT NULL REFERENCES entities(id) ON DELETE RESTRICT,
    relationship_type TEXT NOT NULL CHECK (relationship_type = 'organization_role'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (from_entity_id <> to_entity_id),
    UNIQUE (from_entity_id, to_entity_id, relationship_type)
);

CREATE INDEX idx_relationships_to_entity ON relationships (to_entity_id);

CREATE TABLE relationship_claims (
    relationship_id UUID NOT NULL REFERENCES relationships(id) ON DELETE RESTRICT,
    claim_id UUID NOT NULL REFERENCES claims(id) ON DELETE RESTRICT,
    subject_link_id UUID NOT NULL REFERENCES entity_records(id) ON DELETE RESTRICT,
    object_link_id UUID NOT NULL REFERENCES entity_records(id) ON DELETE RESTRICT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (relationship_id, claim_id, subject_link_id, object_link_id)
);

CREATE INDEX idx_relationship_claims_claim ON relationship_claims (claim_id);
CREATE INDEX idx_relationship_claims_subject_link ON relationship_claims (subject_link_id);
CREATE INDEX idx_relationship_claims_object_link ON relationship_claims (object_link_id);

CREATE TRIGGER relationships_append_only
BEFORE UPDATE OR DELETE ON relationships
FOR EACH ROW EXECUTE FUNCTION prevent_ingestion_history_mutation();

CREATE TRIGGER relationship_claims_append_only
BEFORE UPDATE OR DELETE ON relationship_claims
FOR EACH ROW EXECUTE FUNCTION prevent_ingestion_history_mutation();

CREATE VIEW relationship_claim_observations AS
SELECT
    evidence.relationship_id, evidence.claim_id, evidence.subject_link_id, evidence.object_link_id,
    evidence.created_at, claim.raw_value, claim.normalized_value, claim.qualifiers,
    CASE
        WHEN jsonb_typeof(claim.raw_value) = 'string' THEN claim.raw_value #>> '{}'
        WHEN jsonb_typeof(claim.raw_value->'from_role') = 'string' THEN claim.raw_value->>'from_role'
    END AS from_role,
    CASE WHEN jsonb_typeof(claim.raw_value->'to_role') = 'string'
        THEN claim.raw_value->>'to_role' END AS to_role,
    CASE WHEN jsonb_typeof(claim.raw_value->'share') = 'number' THEN
        CASE WHEN (claim.raw_value->'share')::NUMERIC BETWEEN 0 AND 100
            THEN (claim.raw_value->'share')::NUMERIC END
    END AS ownership_share,
    claim.valid_from, claim.valid_to, claim.valid_from_precision, claim.valid_to_precision,
    claim.temporal_basis, claim.snapshot_at,
    subject_link.active AND object_link.active AND subject_run.active AND object_run.active AS active
FROM relationship_claims AS evidence
JOIN claims AS claim ON claim.id = evidence.claim_id
JOIN entity_records AS subject_link ON subject_link.id = evidence.subject_link_id
JOIN entity_records AS object_link ON object_link.id = evidence.object_link_id
JOIN source_records AS subject ON subject.id = claim.subject_source_record_id
JOIN source_records AS object ON object.id = claim.object_source_record_id
JOIN processing_runs AS subject_run ON subject_run.id = subject.processing_run_id
JOIN processing_runs AS object_run ON object_run.id = object.processing_run_id;

CREATE VIEW active_relationships AS
SELECT relationship.*
FROM relationships AS relationship
WHERE EXISTS (
    SELECT 1 FROM relationship_claim_observations AS evidence
    WHERE evidence.relationship_id = relationship.id AND evidence.active
);

-- +goose StatementBegin
CREATE FUNCTION eligible_relationship_claims(changed_record_id UUID, changed_claim_id UUID)
RETURNS TABLE (
    claim_id UUID, relationship_type TEXT,
    subject_source_record_id UUID, object_source_record_id UUID,
    subject_link_id UUID, object_link_id UUID, from_entity_id UUID, to_entity_id UUID
)
LANGUAGE sql STABLE
AS $$
SELECT claim.id AS claim_id, claim.predicate AS relationship_type,
    claim.subject_source_record_id, claim.object_source_record_id,
    subject_link.id AS subject_link_id, object_link.id AS object_link_id,
    subject_link.entity_id AS from_entity_id, object_link.entity_id AS to_entity_id
FROM (
    -- Keep incremental writes indexable even after PostgreSQL switches to a generic plan.
    SELECT input.* FROM claims AS input WHERE input.id = changed_claim_id
    UNION ALL
    SELECT input.* FROM claims AS input
    WHERE changed_claim_id IS NULL AND input.subject_source_record_id = changed_record_id
    UNION ALL
    SELECT input.* FROM claims AS input
    WHERE changed_claim_id IS NULL AND input.object_source_record_id = changed_record_id
        AND input.subject_source_record_id <> changed_record_id
    UNION ALL
    SELECT * FROM claims WHERE changed_claim_id IS NULL AND changed_record_id IS NULL
) AS claim
JOIN entity_records AS subject_link ON subject_link.source_record_id = claim.subject_source_record_id
    AND subject_link.active
JOIN entity_records AS object_link ON object_link.source_record_id = claim.object_source_record_id
    AND object_link.active
JOIN entities AS person ON person.id = subject_link.entity_id AND person.entity_type = 'person'
JOIN entities AS organization ON organization.id = object_link.entity_id
    AND organization.entity_type = 'organization'
JOIN source_records AS subject ON subject.id = claim.subject_source_record_id
JOIN source_records AS object ON object.id = claim.object_source_record_id
JOIN processing_runs AS subject_run ON subject_run.id = subject.processing_run_id AND subject_run.active
JOIN processing_runs AS object_run ON object_run.id = object.processing_run_id AND object_run.active
WHERE claim.kind = 'relationship' AND claim.predicate = 'organization_role'
    AND claim.temporal_basis IN ('explicit', 'snapshot', 'unknown')
    AND (NOT (claim.qualifiers ? 'status') OR claim.qualifiers->>'status' = 'confirmed');
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION validate_relationship_claim()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM eligible_relationship_claims(NULL, NEW.claim_id) AS candidate
        JOIN relationships AS relationship USING (from_entity_id, to_entity_id, relationship_type)
        WHERE relationship.id = NEW.relationship_id
            AND candidate.subject_link_id = NEW.subject_link_id AND candidate.object_link_id = NEW.object_link_id
    ) THEN
        RAISE EXCEPTION 'relationship evidence requires an eligible claim and its active endpoint mappings';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER relationship_claims_validate
BEFORE INSERT ON relationship_claims
FOR EACH ROW EXECUTE FUNCTION validate_relationship_claim();

-- +goose StatementBegin
CREATE FUNCTION require_initial_relationship_evidence()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM relationship_claims WHERE relationship_id = NEW.id) THEN
        RAISE EXCEPTION 'relationship requires supporting evidence';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE CONSTRAINT TRIGGER relationships_require_evidence
AFTER INSERT ON relationships DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW EXECUTE FUNCTION require_initial_relationship_evidence();

CREATE TABLE relationship_projection_locks (
    source_job_result_id UUID REFERENCES source_job_results(id) ON DELETE RESTRICT,
    UNIQUE NULLS NOT DISTINCT (source_job_result_id)
);

-- +goose StatementBegin
CREATE FUNCTION lock_relationship_projection(target_result_id UUID)
RETURNS VOID
LANGUAGE sql
AS $$
    INSERT INTO relationship_projection_locks (source_job_result_id)
    VALUES (target_result_id)
    ON CONFLICT (source_job_result_id) DO UPDATE
        SET source_job_result_id = EXCLUDED.source_job_result_id;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION materialize_relationships(changed_record_id UUID, changed_claim_id UUID)
RETURNS VOID
LANGUAGE plpgsql
AS $$
BEGIN
    IF changed_record_id IS NULL AND changed_claim_id IS NULL THEN
        LOCK TABLE claims, entity_records, processing_runs IN SHARE ROW EXCLUSIVE MODE NOWAIT;
    ELSE
        PERFORM lock_relationship_projection(run.source_job_result_id)
        FROM processing_runs AS run
        JOIN source_records AS record ON record.processing_run_id = run.id
        WHERE record.id = COALESCE(changed_record_id, (
            SELECT subject_source_record_id FROM claims WHERE id = changed_claim_id
        ));
    END IF;

    INSERT INTO relationships (from_entity_id, to_entity_id, relationship_type)
    SELECT DISTINCT candidate.from_entity_id, candidate.to_entity_id, candidate.relationship_type
    FROM eligible_relationship_claims(changed_record_id, changed_claim_id) AS candidate
    ORDER BY candidate.from_entity_id, candidate.to_entity_id, candidate.relationship_type
    ON CONFLICT (from_entity_id, to_entity_id, relationship_type) DO NOTHING;

    INSERT INTO relationship_claims (relationship_id, claim_id, subject_link_id, object_link_id)
    SELECT relationship.id, candidate.claim_id, candidate.subject_link_id, candidate.object_link_id
    FROM eligible_relationship_claims(changed_record_id, changed_claim_id) AS candidate
    JOIN relationships AS relationship USING (from_entity_id, to_entity_id, relationship_type)
    ON CONFLICT DO NOTHING;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION materialize_relationships_after_input()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_TABLE_NAME = 'processing_runs' THEN
        PERFORM lock_relationship_projection(NEW.source_job_result_id);
    ELSIF TG_TABLE_NAME = 'claims' THEN
        PERFORM materialize_relationships(NULL, NEW.id);
    ELSIF TG_OP = 'UPDATE' THEN
        PERFORM lock_relationship_projection(run.source_job_result_id)
        FROM processing_runs AS run
        JOIN source_records AS record ON record.processing_run_id = run.id
        WHERE record.id = NEW.source_record_id;
    ELSE
        PERFORM materialize_relationships(NEW.source_record_id, NULL);
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE CONSTRAINT TRIGGER claims_materialize_relationships
AFTER INSERT ON claims DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW WHEN (NEW.kind = 'relationship' AND NEW.predicate = 'organization_role')
EXECUTE FUNCTION materialize_relationships_after_input();

CREATE CONSTRAINT TRIGGER entity_records_materialize_relationships
AFTER INSERT ON entity_records DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW EXECUTE FUNCTION materialize_relationships_after_input();

CREATE CONSTRAINT TRIGGER entity_records_serialize_relationship_deactivation
AFTER UPDATE ON entity_records DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW WHEN (OLD.active AND NOT NEW.active)
EXECUTE FUNCTION materialize_relationships_after_input();

CREATE CONSTRAINT TRIGGER processing_runs_serialize_relationship_deactivation
AFTER UPDATE ON processing_runs DEFERRABLE INITIALLY DEFERRED
FOR EACH ROW WHEN (OLD.active AND NOT NEW.active)
EXECUTE FUNCTION materialize_relationships_after_input();

SELECT materialize_relationships(NULL, NULL);

-- +goose Down

DROP TRIGGER processing_runs_serialize_relationship_deactivation ON processing_runs;
DROP TRIGGER entity_records_serialize_relationship_deactivation ON entity_records;
DROP TRIGGER entity_records_materialize_relationships ON entity_records;
DROP TRIGGER claims_materialize_relationships ON claims;
DROP FUNCTION materialize_relationships_after_input();
DROP FUNCTION materialize_relationships(UUID, UUID);
DROP FUNCTION lock_relationship_projection(UUID);
DROP TABLE relationship_projection_locks;
DROP TRIGGER relationships_require_evidence ON relationships;
DROP FUNCTION require_initial_relationship_evidence();
DROP TRIGGER relationship_claims_validate ON relationship_claims;
DROP FUNCTION validate_relationship_claim();
DROP FUNCTION eligible_relationship_claims(UUID, UUID);
DROP VIEW active_relationships;
DROP VIEW relationship_claim_observations;
DROP TABLE relationship_claims;
DROP TABLE relationships;
