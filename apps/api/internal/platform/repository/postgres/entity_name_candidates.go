package postgres

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/opazdunTeam/GraphX/apps/api/internal/matching"
)

const nameCandidatesQuery = `
	with matching_names as materialized (
		select name.entity_id, name.normalized_name,
		       similarity(name.normalized_name, $1) as similarity_score
		from entity_names name
		where name.active
			and name.normalized_name % $1
	), ranked_names as (
		select matching_names.entity_id, matching_names.normalized_name,
		       matching_names.similarity_score,
		       row_number() over (
		           partition by matching_names.entity_id
		           order by matching_names.similarity_score desc, matching_names.normalized_name
		       ) as name_rank
		from matching_names
		join entities entity on entity.id = matching_names.entity_id
		where entity.status = 'active'
			and entity.entity_type = $2
			and (
				$3 = ''
				or exists (
					select 1
					from entity_identifiers identifier
					where identifier.entity_id = entity.id
						and identifier.active
						and identifier.jurisdiction = $3
				)
			)
	)
	select entity_id, normalized_name, similarity_score
	from ranked_names
	where name_rank = 1
	order by similarity_score desc, entity_id
	limit $4
`

func (s *Store) SearchNameCandidates(
	ctx context.Context,
	normalizedName, entityType, jurisdiction string,
	config matching.CandidateConfig,
) ([]matching.NameCandidate, error) {
	if s.pool == nil {
		return nil, errors.New("name candidate search requires a pool-backed store")
	}
	if strings.TrimSpace(normalizedName) == "" || len(normalizedName) > 512 {
		return nil, errors.New("normalized name must contain between 1 and 512 bytes")
	}
	if entityType != "person" && entityType != "organization" {
		return nil, errors.New("entity type must be person or organization")
	}
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid matching candidate configuration: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin name candidate search: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	threshold := strconv.FormatFloat(config.NameSimilarityThreshold(), 'f', -1, 64)
	if _, err := tx.Exec(ctx, `
		select set_config('pg_trgm.similarity_threshold', $1, true)
	`, threshold); err != nil {
		return nil, fmt.Errorf("set trigram similarity threshold: %w", err)
	}
	rows, err := tx.Query(
		ctx,
		nameCandidatesQuery,
		normalizedName,
		entityType,
		strings.TrimSpace(jurisdiction),
		config.MaxCandidates(),
	)
	if err != nil {
		return nil, fmt.Errorf("query entity name candidates: %w", err)
	}
	defer rows.Close()

	candidates := make([]matching.NameCandidate, 0, config.MaxCandidates())
	for rows.Next() {
		var candidate matching.NameCandidate
		if err := rows.Scan(
			&candidate.EntityID,
			&candidate.NormalizedName,
			&candidate.Similarity,
		); err != nil {
			return nil, fmt.Errorf("scan entity name candidate: %w", err)
		}
		candidate.AlgorithmVersion = config.AlgorithmVersion()
		candidates = append(candidates, candidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate entity name candidates: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit name candidate search: %w", err)
	}
	return candidates, nil
}
