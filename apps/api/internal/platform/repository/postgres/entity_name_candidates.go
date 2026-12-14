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

const nameSearchTermsSQL = `
	with query_names as materialized (
		select distinct query_name, variant_type, variant_version
		from unnest($1::text[], $2::text[], $3::text[])
			as input(query_name, variant_type, variant_version)
		where btrim(query_name) <> '' and octet_length(query_name) <= 512
	)`

const nameCandidatesQuery = nameSearchTermsSQL + `, matching_names as materialized (
		select query_names.query_name, query_names.variant_type, query_names.variant_version,
			name.entity_id, name.normalized_name,
			similarity(name.normalized_name, query_names.query_name) as similarity_score
		from query_names
		cross join lateral (
			select name.entity_id, name.normalized_name
			from active_resolution_names name
			where name.active
				and name.normalized_name % query_names.query_name
				and similarity(name.normalized_name, query_names.query_name) > $7::real
		) name
	), ranked_names as (
		select matching_names.query_name, matching_names.variant_type,
			matching_names.variant_version, matching_names.entity_id,
			matching_names.normalized_name, matching_names.similarity_score,
			row_number() over (
				partition by matching_names.query_name, matching_names.variant_type,
					matching_names.variant_version, matching_names.entity_id
				order by matching_names.similarity_score desc, matching_names.normalized_name
			) as name_rank
		from matching_names
		join entities entity on entity.id = matching_names.entity_id
		where entity.status = 'active'
			and entity.entity_type = $4
			and (
				$5 = ''
				or exists (
					select 1
					from active_resolution_identifiers identifier
					where identifier.entity_id = entity.id
						and identifier.active
						and btrim(identifier.jurisdiction, $9) = $5
				)
			)
	), top_name_matches as (
		select ranked_names.query_name, ranked_names.variant_type,
			ranked_names.variant_version, ranked_names.entity_id,
			ranked_names.normalized_name, ranked_names.similarity_score,
			row_number() over (
				partition by ranked_names.query_name, ranked_names.variant_type,
					ranked_names.variant_version
				order by case when ranked_names.variant_type = '' then ranked_names.similarity_score
					else least(ranked_names.similarity_score::double precision, $8) end desc,
					ranked_names.entity_id
			) as candidate_rank
		from ranked_names
		where ranked_names.name_rank = 1
	), name_matches as (
		select query_name, variant_type, variant_version,
			entity_id, normalized_name, similarity_score
		from top_name_matches
		where candidate_rank <= $6
	), best_entity_names as (
		select distinct on (entity_id, (variant_type <> ''))
			entity_id, normalized_name, similarity_score, variant_type, variant_version
		from name_matches
		order by entity_id, (variant_type <> ''), similarity_score desc,
			case variant_type
				when 'transliteration' then 0
				when 'initials' then 1
				when 'transliterated_initials' then 2
				when 'component_order' then 3
				when 'transliterated_component_order' then 4
				else 5
			end, variant_version, normalized_name
	), ranked_entity_names as (
		select entity_id, normalized_name, similarity_score, variant_type, variant_version,
			row_number() over (
				partition by (variant_type = '')
				order by case when variant_type = '' then similarity_score
					else least(similarity_score::double precision, $8) end desc,
					entity_id, variant_type, normalized_name
			) as candidate_rank
		from best_entity_names
	)
	select entity_id, normalized_name, similarity_score, variant_type, variant_version
	from ranked_entity_names
	where candidate_rank <= $6
	order by similarity_score desc, entity_id, (variant_type = '') desc, variant_type
	limit $6 * 2
`

const shortlistedNameEvidenceQuery = nameSearchTermsSQL + `
	select distinct on (name.entity_id, query_names.variant_type)
		name.entity_id, name.normalized_name, similarity_score.value,
		query_names.variant_type, query_names.variant_version
	from active_resolution_names name
	cross join query_names
	cross join lateral (select similarity(name.normalized_name, query_names.query_name) as value) similarity_score
	where name.active and name.entity_id = any($5::text[]::uuid[])
		and similarity_score.value > $4::real
	order by name.entity_id, query_names.variant_type, similarity_score.value desc,
		query_names.variant_version collate "C", name.normalized_name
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
	terms := make([]nameSearchTerm, 0, len(names))
	for _, name := range names {
		terms = append(terms, nameSearchTerm{value: name})
	}
	return searchNameCandidatesForTerms(ctx, db, terms, entityType, jurisdiction, config)
}

type nameSearchTerm struct {
	value          string
	variantType    string
	variantVersion string
}

func searchNameCandidatesForTerms(
	ctx context.Context,
	db DBTX,
	terms []nameSearchTerm,
	entityType, jurisdiction string,
	config matching.CandidateConfig,
) ([]matching.NameCandidate, error) {
	return queryNameCandidates(ctx, db, terms, entityType, jurisdiction, config, nil)
}

func queryNameCandidates(
	ctx context.Context,
	db DBTX,
	terms []nameSearchTerm,
	entityType, jurisdiction string,
	config matching.CandidateConfig,
	shortlistedIDs []string,
) ([]matching.NameCandidate, error) {
	if entityType != "person" && entityType != "organization" {
		return nil, errors.New("entity type must be person or organization")
	}
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid matching candidate configuration: %w", err)
	}
	normalizedTerms := make([]nameSearchTerm, 0, len(terms))
	for _, term := range terms {
		term.value = strings.TrimSpace(term.value)
		if term.value == "" || len(term.value) > 512 {
			continue
		}
		normalizedTerms = append(normalizedTerms, term)
	}
	if len(normalizedTerms) == 0 {
		return []matching.NameCandidate{}, nil
	}
	sort.Slice(normalizedTerms, func(i, j int) bool {
		left, right := normalizedTerms[i], normalizedTerms[j]
		if left.value != right.value {
			return left.value < right.value
		}
		if left.variantType != right.variantType {
			return left.variantType < right.variantType
		}
		return left.variantVersion < right.variantVersion
	})
	normalizedTerms = compactNameSearchTerms(normalizedTerms)
	queryNames := make([]string, len(normalizedTerms))
	variantTypes := make([]string, len(normalizedTerms))
	variantVersions := make([]string, len(normalizedTerms))
	for index, term := range normalizedTerms {
		queryNames[index] = term.value
		variantTypes[index] = term.variantType
		variantVersions[index] = term.variantVersion
	}

	query := nameCandidatesQuery
	args := []any{queryNames, variantTypes, variantVersions, entityType,
		strings.TrimSpace(jurisdiction), config.MaxCandidates(), config.NameSimilarityThreshold()}
	if shortlistedIDs != nil {
		query = shortlistedNameEvidenceQuery
		args = []any{queryNames, variantTypes, variantVersions, config.NameSimilarityThreshold(), shortlistedIDs}
	} else {
		threshold := strconv.FormatFloat(config.NameSimilarityThreshold(), 'f', -1, 64)
		if err := setNameSimilarityThreshold(ctx, db, threshold); err != nil {
			return nil, err
		}
		variantScoreLimit := 1.0
		if config.AlgorithmVersion() != matching.AlgorithmVersion1 {
			variantScoreLimit = matching.MaximumWeakNameVariantScore
		}
		args = append(args, variantScoreLimit, nameWhitespace)
	}
	rows, err := db.Query(ctx, query, args...)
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
			&candidate.VariantType,
			&candidate.VariantVersion,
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

func compactNameSearchTerms(terms []nameSearchTerm) []nameSearchTerm {
	if len(terms) < 2 {
		return terms
	}
	compacted := terms[:1]
	for _, term := range terms[1:] {
		last := compacted[len(compacted)-1]
		if term != last {
			compacted = append(compacted, term)
		}
	}
	return compacted
}

func setNameSimilarityThreshold(ctx context.Context, db DBTX, threshold string) error {
	if _, err := db.Exec(ctx, `
		select set_config('pg_trgm.similarity_threshold', $1, true)
	`, threshold); err != nil {
		return fmt.Errorf("set trigram similarity threshold: %w", err)
	}
	return nil
}
