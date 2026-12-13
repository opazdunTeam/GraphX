-- +goose Up

ALTER TABLE icij_officer_type_confirmations
    ALTER COLUMN reason DROP NOT NULL,
    ADD COLUMN basis_claim_id UUID REFERENCES claims(id) ON DELETE RESTRICT,
    ADD COLUMN basis_url TEXT,
    ADD CONSTRAINT icij_officer_confirmation_basis CHECK (
        num_nonnulls(basis_claim_id, basis_url) <= 1
        AND num_nonnulls(reason, basis_claim_id, basis_url) >= 1
        AND (basis_url IS NULL OR (char_length(basis_url) <= 2000 AND basis_url LIKE 'https://%'))
    );

-- +goose StatementBegin
CREATE FUNCTION validate_icij_officer_confirmation_basis()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.basis_claim_id IS NOT NULL AND NOT EXISTS (
        SELECT 1 FROM claims
        WHERE id = NEW.basis_claim_id AND subject_source_record_id = NEW.source_record_id
    ) THEN
        RAISE EXCEPTION 'Officer confirmation basis must belong to the same source record';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER icij_officer_confirmation_validate_basis
BEFORE INSERT ON icij_officer_type_confirmations
FOR EACH ROW EXECUTE FUNCTION validate_icij_officer_confirmation_basis();

-- +goose Down

-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM icij_officer_type_confirmations WHERE basis_claim_id IS NOT NULL OR basis_url IS NOT NULL) THEN
        RAISE EXCEPTION 'cannot discard recorded Officer confirmation bases';
    END IF;
END;
$$;
-- +goose StatementEnd

DROP TRIGGER icij_officer_confirmation_validate_basis ON icij_officer_type_confirmations;
DROP FUNCTION validate_icij_officer_confirmation_basis();
ALTER TABLE icij_officer_type_confirmations
    DROP CONSTRAINT icij_officer_confirmation_basis,
    DROP COLUMN basis_claim_id,
    DROP COLUMN basis_url,
    ALTER COLUMN reason SET NOT NULL;
