-- +goose Up

CREATE INDEX idx_match_decisions_review_version
    ON match_decisions (match_review_id, expected_lock_version DESC);

CREATE INDEX idx_claims_subject_related_evidence
    ON claims (subject_source_record_id, id) WHERE kind IN ('relationship', 'event');

CREATE INDEX idx_claims_object_related_evidence
    ON claims (object_source_record_id, id) WHERE kind IN ('relationship', 'event');

-- +goose Down

DROP INDEX idx_claims_object_related_evidence;
DROP INDEX idx_claims_subject_related_evidence;
DROP INDEX idx_match_decisions_review_version;
