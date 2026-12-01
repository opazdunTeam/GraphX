-- +goose Up

ALTER TABLE match_reviews
    ADD COLUMN algorithm_version TEXT NOT NULL DEFAULT 'legacy/unknown'
        CHECK (length(btrim(algorithm_version)) > 0);

ALTER TABLE match_candidates
    ADD COLUMN candidate_rank INTEGER NOT NULL DEFAULT 0
        CHECK (candidate_rank >= 0);

CREATE UNIQUE INDEX idx_match_candidates_ranked_order
    ON match_candidates (match_review_id, candidate_set_version, candidate_rank)
    WHERE candidate_rank > 0;

-- +goose Down

DROP INDEX idx_match_candidates_ranked_order;

ALTER TABLE match_candidates
    DROP COLUMN candidate_rank;

ALTER TABLE match_reviews
    DROP COLUMN algorithm_version;
