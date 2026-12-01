package postgres

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/opazdunTeam/GraphX/apps/api/internal/matching"
)

const nameCandidatesQuery = `
	with query_names as materialized (
		select distinct query_name
		from unnest($1::text[]) as input(query_name)
		where btrim(query_name) <> '' and length(query_name) <= 512
	), matching_names as materialized (
		select query_names.query_name, name.entity_id, name.normalized_name,
			similarity(name.normalized_name, query_names.query_name) as similarity_score
		from query_names
		cross join lateral (
			select name.entity_id, name.normalized_name
			from entity_names name
			where name.active
				and name.normalized_name % query_names.query_name
				and similarity(name.normalized_name, query_names.query_name) > $5::real
		) name
	), ranked_names as (
		select matching_names.query_name, matching_names.entity_id,
			matching_names.normalized_name, matching_names.similarity_score,
			row_number() over (
				partition by matching_names.query_name, matching_names.entity_id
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
	), top_name_matches as (
		select ranked_names.query_name, ranked_names.entity_id,
			ranked_names.normalized_name, ranked_names.similarity_score,
			row_number() over (
				partition by ranked_names.query_name
				order by ranked_names.similarity_score desc, ranked_names.entity_id
			) as candidate_rank
		from ranked_names
		where ranked_names.name_rank = 1
	), name_matches as (
		select query_name, entity_id, normalized_name, similarity_score
		from top_name_matches
		where candidate_rank <= $4
	), best_entity_names as (
		select distinct on (entity_id)
			entity_id, normalized_name, similarity_score
		from name_matches
		order by entity_id, similarity_score desc, normalized_name
	)
	select entity_id, normalized_name, similarity_score
	from best_entity_names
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
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin name candidate search: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	candidates, err := searchNameCandidates(ctx, tx, normalizedName, entityType, jurisdiction, config)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit name candidate search: %w", err)
	}
	return candidates, nil
}

func searchNameCandidates(
	ctx context.Context,
	db DBTX,
	normalizedName, entityType, jurisdiction string,
	config matching.CandidateConfig,
) ([]matching.NameCandidate, error) {
	if strings.TrimSpace(normalizedName) == "" || len(normalizedName) > 512 {
		return nil, errors.New("normalized name must contain between 1 and 512 bytes")
	}
	if entityType != "person" && entityType != "organization" {
		return nil, errors.New("entity type must be person or organization")
	}
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid matching candidate configuration: %w", err)
	}
	return searchNameCandidatesForNames(ctx, db, []string{normalizedName}, entityType, jurisdiction, config)
}

func searchNameCandidatesForNames(
	ctx context.Context,
	db DBTX,
	names []string,
	entityType, jurisdiction string,
	config matching.CandidateConfig,
) ([]matching.NameCandidate, error) {
	if entityType != "person" && entityType != "organization" {
		return nil, errors.New("entity type must be person or organization")
	}
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid matching candidate configuration: %w", err)
	}
	normalizedNames := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || len(name) > 512 {
			continue
		}
		normalizedNames = append(normalizedNames, name)
	}
	if len(normalizedNames) == 0 {
		return []matching.NameCandidate{}, nil
	}
	sort.Strings(normalizedNames)
	normalizedNames = compactCandidateNames(normalizedNames)

	threshold := strconv.FormatFloat(config.NameSimilarityThreshold(), 'f', -1, 64)
	if err := setNameSimilarityThreshold(ctx, db, threshold); err != nil {
		return nil, err
	}
	rows, err := db.Query(
		ctx,
		nameCandidatesQuery,
		normalizedNames,
		entityType,
		strings.TrimSpace(jurisdiction),
		config.MaxCandidates(),
		config.NameSimilarityThreshold(),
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
	return candidates, nil
}

func setNameSimilarityThreshold(ctx context.Context, db DBTX, threshold string) error {
	if _, err := db.Exec(ctx, `
		select set_config('pg_trgm.similarity_threshold', $1, true)
	`, threshold); err != nil {
		return fmt.Errorf("set trigram similarity threshold: %w", err)
	}
	return nil
}
