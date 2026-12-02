package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/opazdunTeam/GraphX/apps/api/internal/matching"
)

const exactIdentifierCandidatesQuery = `
	with query_identifiers as (
		select *
		from jsonb_to_recordset($1::jsonb) as item(
			type text, value text, jurisdiction text, issuer text
		)
	)
	select identifier.entity_id::text
	from query_identifiers query
	join entity_identifiers identifier
		on identifier.identifier_type = query.type
		and identifier.normalized_value = query.value
		and coalesce(identifier.jurisdiction, '') = query.jurisdiction
		and coalesce(identifier.issuer, '') = query.issuer
	join entities entity on entity.id = identifier.entity_id
	where identifier.active
		and entity.status = 'active'
		and entity.entity_type = $2
	group by identifier.entity_id
	order by count(distinct (query.type, query.jurisdiction, query.issuer)) desc,
		identifier.entity_id::text
	limit $3
`

const exactNameCandidatesQuery = `
	select candidate.entity_id::text
	from (
		select distinct on (name.entity_id)
			name.entity_id, name.normalized_name
		from entity_names name
		join entities entity on entity.id = name.entity_id
		where name.active
			and entity.status = 'active'
			and entity.entity_type = $2
			and name.normalized_name = any($1::text[])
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
		order by name.entity_id, name.normalized_name
	) candidate
	order by candidate.entity_id
	limit $4
`

const exactDateCandidatesQuery = `
	with query_dates as (
		select key as predicate, value
		from jsonb_each_text($1::jsonb)
	)
	select distinct link.entity_id::text
	from query_dates query
	join entity_records link on link.active
	join claims claim
		on claim.subject_source_record_id = link.source_record_id
		and claim.predicate = query.predicate
		and claim.predicate in ('date_of_birth', 'registration_date')
		and claim.kind = 'attribute'
		and jsonb_typeof(claim.normalized_value) = 'string'
		and claim.normalized_value #>> '{}' = query.value
	join entities entity on entity.id = link.entity_id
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
	order by link.entity_id::text
	limit $4
`

const candidateExactNameEvidenceQuery = `
	select distinct on (name.entity_id) name.entity_id::text, name.normalized_name
	from entity_names name
	join entities entity on entity.id = name.entity_id
	where name.active
		and entity.status = 'active'
		and name.entity_id = any($1::text[]::uuid[])
		and name.normalized_name = any($2::text[])
	order by name.entity_id, name.normalized_name
`

const candidateIdentifiersQuery = `
	select entity_id::text, identifier_type, normalized_value,
		coalesce(jurisdiction, ''), coalesce(issuer, '')
	from entity_identifiers
	where active and entity_id = any($1::text[]::uuid[])
	order by entity_id::text, identifier_type, jurisdiction nulls first,
		issuer nulls first, normalized_value
`

const candidateDatesQuery = `
	select link.entity_id::text, claim.predicate, claim.normalized_value #>> '{}'
	from entity_records link
	join claims claim on claim.subject_source_record_id = link.source_record_id
	join entities entity on entity.id = link.entity_id
	where link.active
		and entity.status = 'active'
		and link.entity_id = any($1::text[]::uuid[])
		and claim.kind = 'attribute'
		and claim.predicate in ('date_of_birth', 'registration_date')
		and jsonb_typeof(claim.normalized_value) = 'string'
	order by link.entity_id::text, claim.predicate, claim.normalized_value #>> '{}'
`

func (s *Store) SearchCandidates(
	ctx context.Context,
	query matching.Query,
	config matching.CandidateConfig,
) ([]matching.Candidate, error) {
	if s.pool == nil {
		return nil, errors.New("candidate search requires a pool-backed store")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin candidate search: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	candidates, err := searchCandidates(ctx, tx, query, query.Names, config)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit candidate search: %w", err)
	}
	return candidates, nil
}

func (s *Store) GenerateMatchReview(
	ctx context.Context,
	sourceRecordID string,
	config matching.CandidateConfig,
) (string, error) {
	if s.pool == nil {
		return "", errors.New("match review generation requires a pool-backed store")
	}
	if _, err := uuid.Parse(sourceRecordID); err != nil {
		return "", errors.New("source record id must be a UUID")
	}
	var reviewID string
	err := s.withinCandidateSnapshot(ctx, func(txStore *Store) error {
		var err error
		reviewID, err = txStore.createMatchReview(ctx, sourceRecordID, config)
		return err
	})
	if err != nil {
		return "", err
	}
	return reviewID, nil
}

func (s *Store) createMatchReview(
	ctx context.Context,
	sourceRecordID string,
	config matching.CandidateConfig,
) (string, error) {
	query, variantInputs, supported, err := loadMatchingQuery(ctx, s.db, sourceRecordID)
	if err != nil {
		return "", err
	}
	if !supported {
		return "", nil
	}
	candidates, err := searchCandidates(ctx, s.db, query, variantInputs, config)
	if err != nil {
		return "", err
	}

	reviewID := uuid.NewString()
	if _, err := s.db.Exec(ctx, `
		insert into match_reviews (id, source_record_id, algorithm_version)
		values ($1, $2, $3)
	`, reviewID, sourceRecordID, config.AlgorithmVersion()); err != nil {
		return "", fmt.Errorf("insert match review: %w", err)
	}
	for rank, candidate := range candidates {
		features, err := json.Marshal(candidate.Features)
		if err != nil {
			return "", fmt.Errorf("encode match candidate features: %w", err)
		}
		conflicts, err := json.Marshal(candidate.Conflicts)
		if err != nil {
			return "", fmt.Errorf("encode match candidate conflicts: %w", err)
		}
		if _, err := s.db.Exec(ctx, `
			insert into match_candidates (
				id, match_review_id, candidate_set_version, entity_id,
				candidate_rank, score, features, conflicts, recommendation, algorithm_version
			) values ($1, $2, 1, $3, $4, $5, $6::jsonb, $7::jsonb, $8, $9)
		`, uuid.NewString(), reviewID, candidate.EntityID, rank+1, candidate.Score,
			string(features), string(conflicts), candidate.Recommendation,
			candidate.AlgorithmVersion); err != nil {
			return "", fmt.Errorf("insert match candidate: %w", err)
		}
	}
	return reviewID, nil
}

func loadMatchingQuery(
	ctx context.Context,
	db DBTX,
	sourceRecordID string,
) (matching.Query, []string, bool, error) {
	var entityType string
	if err := db.QueryRow(ctx, `
		select record_type from source_records where id = $1
	`, sourceRecordID).Scan(&entityType); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return matching.Query{}, nil, false, fmt.Errorf("source record %s does not exist", sourceRecordID)
		}
		return matching.Query{}, nil, false, fmt.Errorf("read source record for matching: %w", err)
	}
	if entityType != "person" && entityType != "organization" {
		return matching.Query{}, nil, false, nil
	}

	rows, err := db.Query(ctx, `
		select predicate, coalesce(normalized_value::text, 'null'), qualifiers::text,
			case when predicate = 'name' and jsonb_typeof(raw_value) = 'string'
				then raw_value #>> '{}' else '' end
		from claims
		where subject_source_record_id = $1
			and kind = 'attribute'
		order by predicate, id
	`, sourceRecordID)
	if err != nil {
		return matching.Query{}, nil, false, fmt.Errorf("read source record matching attributes: %w", err)
	}
	defer rows.Close()

	query := matching.Query{
		EntityType: entityType,
		Dates:      make(map[string]string),
	}
	dateValues := make(map[string]map[string]struct{})
	jurisdictions := make(map[string]struct{})
	var variantInputs []string
	for rows.Next() {
		var predicate, normalizedValueJSON, qualifiersJSON, rawName string
		if err := rows.Scan(&predicate, &normalizedValueJSON, &qualifiersJSON, &rawName); err != nil {
			return matching.Query{}, nil, false, fmt.Errorf("scan source record matching attribute: %w", err)
		}
		var normalizedValue string
		if err := json.Unmarshal([]byte(normalizedValueJSON), &normalizedValue); err != nil {
			normalizedValue = ""
		}
		if predicate == "name" {
			normalizedValue = strings.TrimSpace(normalizedValue)
			if normalizedValue != "" {
				query.Names = append(query.Names, normalizedValue)
			}
			if rawName = strings.TrimSpace(rawName); rawName == "" {
				rawName = normalizedValue
			}
			if rawName != "" {
				variantInputs = append(variantInputs, rawName)
			}
			continue
		}
		if strings.TrimSpace(normalizedValue) == "" {
			continue
		}
		switch predicate {
		case "date_of_birth", "registration_date":
			if parsed, err := time.Parse("2006-01-02", normalizedValue); err == nil &&
				parsed.Format("2006-01-02") == normalizedValue {
				if dateValues[predicate] == nil {
					dateValues[predicate] = make(map[string]struct{})
				}
				dateValues[predicate][normalizedValue] = struct{}{}
			}
		default:
			identifier, ok := identifierFromClaim(predicate, normalizedValue, []byte(qualifiersJSON))
			if ok {
				query.Identifiers = append(query.Identifiers, identifier)
				if identifier.Jurisdiction != "" {
					jurisdictions[identifier.Jurisdiction] = struct{}{}
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return matching.Query{}, nil, false, fmt.Errorf("iterate source record matching attributes: %w", err)
	}
	sort.Strings(query.Names)
	query.Names = compactCandidateNames(query.Names)
	for field, values := range dateValues {
		if len(values) != 1 {
			continue
		}
		for value := range values {
			query.Dates[field] = value
		}
	}
	if len(jurisdictions) == 1 {
		for jurisdiction := range jurisdictions {
			query.Jurisdiction = jurisdiction
		}
	}
	return query, variantInputs, true, nil
}

func identifierFromClaim(predicate, value string, qualifiersJSON []byte) (matching.Identifier, bool) {
	var qualifiers map[string]any
	if err := json.Unmarshal(qualifiersJSON, &qualifiers); err != nil {
		return matching.Identifier{}, false
	}
	identifierType, _ := qualifiers["identifier_type"].(string)
	if identifierType == "" && strings.HasPrefix(predicate, "identifier:") {
		identifierType = strings.TrimPrefix(predicate, "identifier:")
	}
	identifierType = strings.TrimSpace(identifierType)
	if identifierType == "" {
		return matching.Identifier{}, false
	}
	jurisdiction, _ := qualifiers["jurisdiction"].(string)
	issuer, _ := qualifiers["issuer"].(string)
	return matching.Identifier{
		Type:         identifierType,
		Value:        strings.TrimSpace(value),
		Jurisdiction: strings.TrimSpace(jurisdiction),
		Issuer:       strings.TrimSpace(issuer),
	}, true
}

func compactCandidateNames(names []string) []string {
	if len(names) < 2 {
		return names
	}
	compacted := names[:1]
	for _, name := range names[1:] {
		if name != compacted[len(compacted)-1] {
			compacted = append(compacted, name)
		}
	}
	return compacted
}

func boundedCandidateNames(names []string) []string {
	normalizedNames := make([]string, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || len(name) > 512 {
			continue
		}
		normalizedNames = append(normalizedNames, name)
	}
	sort.Strings(normalizedNames)
	return compactCandidateNames(normalizedNames)
}

func candidateNameSearchTerms(names, variantInputs []string, entityType string, config matching.CandidateConfig) []nameSearchTerm {
	normalizedNames := boundedCandidateNames(names)
	terms := make([]nameSearchTerm, 0, len(normalizedNames)+matching.MaxNameVariantsPerQuery)
	originals := make(map[string]struct{}, len(normalizedNames))
	for _, name := range normalizedNames {
		terms = append(terms, nameSearchTerm{value: name})
		originals[name] = struct{}{}
	}
	variantNames := normalizedNames
	current := config.AlgorithmVersion() == matching.AlgorithmVersion3
	if current {
		variantNames = variantInputs
	}
	variantSets := config.GenerateNameVariantSets(variantNames, entityType)
	seenVariants := make(map[nameSearchTerm]struct{}, matching.MaxNameVariantsPerQuery)
	variantCount := 0
	for variantIndex := 0; variantCount < matching.MaxNameVariantsPerQuery; variantIndex++ {
		foundAtIndex := false
		for _, variants := range variantSets {
			if variantIndex >= len(variants) {
				continue
			}
			foundAtIndex = true
			variant := variants[variantIndex]
			if _, original := originals[variant.Value]; current && original {
				continue
			}
			term := nameSearchTerm{
				value:          variant.Value,
				variantType:    variant.Type,
				variantVersion: variant.Version,
			}
			if _, exists := seenVariants[term]; exists {
				continue
			}
			seenVariants[term] = struct{}{}
			terms = append(terms, term)
			variantCount++
			if variantCount == matching.MaxNameVariantsPerQuery {
				break
			}
		}
		if !foundAtIndex {
			break
		}
	}
	return terms
}

func searchCandidates(
	ctx context.Context,
	db DBTX,
	query matching.Query,
	variantInputs []string,
	config matching.CandidateConfig,
) ([]matching.Candidate, error) {
	if err := config.Validate(); err != nil {
		return nil, fmt.Errorf("invalid matching candidate configuration: %w", err)
	}
	if query.EntityType != "person" && query.EntityType != "organization" {
		return nil, errors.New("matching query entity type must be person or organization")
	}
	if config.AlgorithmVersion() != matching.AlgorithmVersion1 {
		normalized, err := matching.NormalizeCandidateQuery(query)
		if err != nil {
			return nil, err
		}
		query = normalized
	}

	evidenceByID := make(map[string]*matching.CandidateEvidence)
	getEvidence := func(entityID string) *matching.CandidateEvidence {
		evidence, ok := evidenceByID[entityID]
		if !ok {
			evidence = &matching.CandidateEvidence{
				EntityID:   entityID,
				EntityType: query.EntityType,
				Dates:      make(map[string][]string),
			}
			evidenceByID[entityID] = evidence
		}
		return evidence
	}

	if len(query.Identifiers) > 0 {
		rawIdentifiers, err := json.Marshal(query.Identifiers)
		if err != nil {
			return nil, fmt.Errorf("encode query identifiers: %w", err)
		}
		rows, err := db.Query(
			ctx,
			exactIdentifierCandidatesQuery,
			string(rawIdentifiers),
			query.EntityType,
			config.MaxCandidates(),
		)
		if err != nil {
			return nil, fmt.Errorf("query exact identifier candidates: %w", err)
		}
		for rows.Next() {
			var entityID string
			if err := rows.Scan(&entityID); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan exact identifier candidate: %w", err)
			}
			getEvidence(entityID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate exact identifier candidates: %w", err)
		}
		rows.Close()
	}

	if len(query.Dates) > 0 {
		rawDates, err := json.Marshal(query.Dates)
		if err != nil {
			return nil, fmt.Errorf("encode query dates: %w", err)
		}
		rows, err := db.Query(
			ctx,
			exactDateCandidatesQuery,
			string(rawDates),
			query.EntityType,
			strings.TrimSpace(query.Jurisdiction),
			config.MaxCandidates(),
		)
		if err != nil {
			return nil, fmt.Errorf("query exact date candidates: %w", err)
		}
		for rows.Next() {
			var entityID string
			if err := rows.Scan(&entityID); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan exact date candidate: %w", err)
			}
			getEvidence(entityID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate exact date candidates: %w", err)
		}
		rows.Close()
	}

	if len(query.Names) > 0 {
		rows, err := db.Query(
			ctx,
			exactNameCandidatesQuery,
			query.Names,
			query.EntityType,
			strings.TrimSpace(query.Jurisdiction),
			config.MaxCandidates(),
		)
		if err != nil {
			return nil, fmt.Errorf("query exact name candidates: %w", err)
		}
		for rows.Next() {
			var entityID string
			if err := rows.Scan(&entityID); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan exact name candidate: %w", err)
			}
			getEvidence(entityID)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate exact name candidates: %w", err)
		}
		rows.Close()
	}

	nameTerms := candidateNameSearchTerms(query.Names, variantInputs, query.EntityType, config)
	if len(nameTerms) > 0 {
		candidates, err := searchNameCandidatesForTerms(
			ctx,
			db,
			nameTerms,
			query.EntityType,
			query.Jurisdiction,
			config,
		)
		if err != nil {
			return nil, err
		}
		for _, candidate := range candidates {
			evidence := getEvidence(candidate.EntityID)
			if config.AlgorithmVersion() == matching.AlgorithmVersion1 {
				addNameEvidence(evidence, candidate)
			}
		}
	}

	entityIDs := make([]string, 0, len(evidenceByID))
	for entityID := range evidenceByID {
		entityIDs = append(entityIDs, entityID)
	}
	sort.Strings(entityIDs)
	if len(entityIDs) > 0 {
		if config.AlgorithmVersion() != matching.AlgorithmVersion1 && len(nameTerms) > 0 {
			names, err := queryNameCandidates(ctx, db, nameTerms, query.EntityType, query.Jurisdiction, config, entityIDs)
			if err != nil {
				return nil, fmt.Errorf("read trigram evidence for shortlisted candidates: %w", err)
			}
			for _, name := range names {
				addNameEvidence(getEvidence(name.EntityID), name)
			}
		}
		if len(query.Names) > 0 {
			exactNameSimilarity := 0.0
			if config.AlgorithmVersion() == matching.AlgorithmVersion1 {
				exactNameSimilarity = 1
			}
			rows, err := db.Query(ctx, candidateExactNameEvidenceQuery, entityIDs, query.Names)
			if err != nil {
				return nil, fmt.Errorf("read exact-name evidence for candidates: %w", err)
			}
			for rows.Next() {
				var entityID, normalizedName string
				if err := rows.Scan(&entityID, &normalizedName); err != nil {
					rows.Close()
					return nil, fmt.Errorf("scan exact-name candidate evidence: %w", err)
				}
				evidence := getEvidence(entityID)
				evidence.Names = append(evidence.Names, matching.NameEvidence{
					NormalizedName: normalizedName,
					Similarity:     exactNameSimilarity,
				})
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, fmt.Errorf("iterate exact-name candidate evidence: %w", err)
			}
			rows.Close()
		}

		rows, err := db.Query(ctx, candidateIdentifiersQuery, entityIDs)
		if err != nil {
			return nil, fmt.Errorf("read candidate identifiers: %w", err)
		}
		for rows.Next() {
			var entityID, identifierType, value, jurisdiction, issuer string
			if err := rows.Scan(&entityID, &identifierType, &value, &jurisdiction, &issuer); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan candidate identifier: %w", err)
			}
			getEvidence(entityID).Identifiers = append(
				getEvidence(entityID).Identifiers,
				matching.Identifier{
					Type:         identifierType,
					Value:        value,
					Jurisdiction: jurisdiction,
					Issuer:       issuer,
				},
			)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate candidate identifiers: %w", err)
		}
		rows.Close()

		rows, err = db.Query(ctx, candidateDatesQuery, entityIDs)
		if err != nil {
			return nil, fmt.Errorf("read candidate dates: %w", err)
		}
		for rows.Next() {
			var entityID, field, value string
			if err := rows.Scan(&entityID, &field, &value); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan candidate date: %w", err)
			}
			if _, err := time.Parse("2006-01-02", value); err == nil {
				evidence := getEvidence(entityID)
				evidence.Dates[field] = append(evidence.Dates[field], value)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("iterate candidate dates: %w", err)
		}
		rows.Close()
	}

	evidence := make([]matching.CandidateEvidence, 0, len(evidenceByID))
	for _, entityID := range entityIDs {
		evidence = append(evidence, *evidenceByID[entityID])
	}
	candidates, err := matching.GenerateCandidates(query, evidence, config)
	if err != nil {
		return nil, fmt.Errorf("generate match candidates: %w", err)
	}
	return candidates, nil
}

func addNameEvidence(evidence *matching.CandidateEvidence, name matching.NameCandidate) {
	evidence.Names = append(evidence.Names, matching.NameEvidence{
		NormalizedName: name.NormalizedName,
		Similarity:     name.Similarity,
		VariantType:    name.VariantType,
		VariantVersion: name.VariantVersion,
	})
}
