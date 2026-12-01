-- +goose Up

CREATE INDEX idx_entity_names_active_trgm
    ON entity_names USING GIN (normalized_name gin_trgm_ops)
    WHERE active;

-- +goose Down

DROP INDEX idx_entity_names_active_trgm;
