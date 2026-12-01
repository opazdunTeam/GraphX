-- +goose Up

CREATE INDEX idx_claims_entity_resolution_dates
    ON claims (predicate, (normalized_value #>> '{}'))
    WHERE kind = 'attribute'
      AND predicate IN ('date_of_birth', 'registration_date')
      AND jsonb_typeof(normalized_value) = 'string';

-- +goose Down

DROP INDEX idx_claims_entity_resolution_dates;
