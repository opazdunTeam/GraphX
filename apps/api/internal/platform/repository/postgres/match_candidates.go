package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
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
	join active_resolution_identifiers identifier
		on identifier.identifier_type = query.type
		and identifier.normalized_value = query.value
		and coalesce(btrim(identifier.jurisdiction, $4), '') = query.jurisdiction
		and coalesce(btrim(identifier.issuer, $4), '') = query.issuer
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
		from active_resolution_names name
		join entities entity on entity.id = name.entity_id
		where name.active
			and entity.status = 'active'
			and entity.entity_type = $2
			and name.normalized_name = any($1::text[])
			and (
				$3 = ''
				or exists (
					select 1
					from active_resolution_identifiers identifier
					where identifier.entity_id = entity.id
						and identifier.active
						and btrim(identifier.jurisdiction, $5) = $3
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
	join active_resolution_mappings link on link.active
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
				from active_resolution_identifiers identifier
				where identifier.entity_id = entity.id
					and identifier.active
					and btrim(identifier.jurisdiction, $5) = $3
			)
		)
	order by link.entity_id::text
	limit $4
`

const candidateExactNameEvidenceQuery = `
	select distinct on (name.entity_id) name.entity_id::text, name.normalized_name
	from active_resolution_names name
	join entities entity on entity.id = name.entity_id
	where name.active
		and entity.status = 'active'
		and name.entity_id = any($1::text[]::uuid[])
		and name.normalized_name = any($2::text[])
	order by name.entity_id, name.normalized_name
`

const candidateFullNameEvidenceQuery = `
	select distinct name.entity_id::text, name.raw_name, name.normalized_name,
		coalesce(claim.raw_value #>> '{}', ''), claim.normalized_value #>> '{}'
	from active_resolution_names name
	join claims claim on claim.id = name.claim_id and claim.kind = 'attribute' and claim.predicate = 'name'
	join source_records record on record.id = claim.subject_source_record_id and record.record_type = 'person'
	where name.active and name.variant_type is null
		and name.entity_id = any($1::text[]::uuid[])
		and name.normalized_name = any($2::text[])
		and coalesce(jsonb_typeof(claim.raw_value), 'null') in ('string', 'null')
		and jsonb_typeof(claim.normalized_value) = 'string'
	limit $3
`

const candidateIdentifiersQuery = `
	select entity_id::text, identifier_type, normalized_value,
		coalesce(btrim(jurisdiction, $2), ''), coalesce(btrim(issuer, $2), '')
	from active_resolution_identifiers
	where active and entity_id = any($1::text[]::uuid[])
	order by entity_id::text, identifier_type, jurisdiction nulls first,
		issuer nulls first, normalized_value
`

const candidateDatesQuery = `
	select link.entity_id::text, coalesce(claim.predicate, ''), coalesce(claim.normalized_value #>> '{}', ''),
		case when $2::boolean and claim.predicate = 'date_of_birth' and jsonb_typeof(claim.raw_value) = 'string'
			then claim.raw_value #>> '{}' else '' end,
		coalesce(confirmation.entity_type, record.record_type) = entity.entity_type
	from active_resolution_mappings link
	join entities entity on entity.id = link.entity_id
	join source_records record on record.id = link.source_record_id
	left join icij_officer_type_confirmations confirmation on confirmation.source_record_id = record.id
	left join claims claim on claim.subject_source_record_id = link.source_record_id
		and claim.kind = 'attribute'
		and claim.predicate in ('date_of_birth', 'registration_date')
		and (jsonb_typeof(claim.normalized_value) = 'string'
			or ($2::boolean and claim.predicate = 'date_of_birth' and jsonb_typeof(claim.raw_value) = 'string'))
	where link.active
		and entity.status = 'active'
		and link.entity_id = any($1::text[]::uuid[])
		and (claim.id is not null or ($2::boolean and coalesce(confirmation.entity_type, record.record_type) <> entity.entity_type))
	order by link.entity_id::text, claim.predicate, claim.normalized_value #>> '{}'
`

type matchingNameInputs struct {
	variants          []string
	verifiedOriginals []string
	verifiedVariants  []string
}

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

	names := matchingNameInputs{variants: query.Names, verifiedOriginals: query.Names, verifiedVariants: query.Names}
	candidates, err := searchCandidates(ctx, tx, query, names, config)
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
		reviewID, err = txStore.createMatchReview(ctx, sourceRecordID, config, reviewOnly)
		return err
	})
	if err != nil {
		return "", err
	}
	return reviewID, nil
}

type reviewAutomation int

const (
	reviewOnly reviewAutomation = iota
	automaticIngestion
	reuseConfirmedOfficer
)

func (s *Store) createMatchReview(
	ctx context.Context,
	sourceRecordID string,
	config matching.CandidateConfig,
	automation reviewAutomation,
) (string, error) {
	query, names, supported, err := loadMatchingQuery(ctx, s.db, sourceRecordID, config)
	if err != nil {
		return "", err
	}
	if !supported {
		return "", nil
	}
	var confirmedMatches []string
	var replayFeature, replayRule string
	switch automation {
	case reuseConfirmedOfficer:
		confirmedMatches, err = findPersonEvidenceMatches(
			ctx, s.db, sourceRecordID, "icij", config.MaxCandidates()+1,
		)
		replayFeature, replayRule = "repeated_icij_officer", icijOfficerReuseRule
	case automaticIngestion:
		switch query.EntityType {
		case "organization":
			var issuerID string
			issuerID, err = s.findRepeatedKASEIssuer(ctx, sourceRecordID)
			if issuerID != "" {
				confirmedMatches = []string{issuerID}
			}
			replayFeature, replayRule = "repeated_kase_issuer", kaseIssuerReuseRule
		case "person":
			confirmedMatches, err = findPersonEvidenceMatches(
				ctx, s.db, sourceRecordID, "kase", config.MaxCandidates()+1,
			)
			replayFeature, replayRule = "repeated_kase_person", kasePersonReuseRule
		}
	}
	if err != nil {
		return "", err
	}
	var candidates []matching.Candidate
	automaticRule := matching.AutoLinkRuleVersion
	var selectedEntityID string
	if len(confirmedMatches) > 0 {
		recommendation := "review"
		if len(confirmedMatches) == 1 {
			automaticRule, selectedEntityID = replayRule, confirmedMatches[0]
			recommendation = "auto_link"
		}
		confirmedMatches = confirmedMatches[:min(len(confirmedMatches), config.MaxCandidates())]
		candidates = evidenceMatchCandidates(confirmedMatches, replayFeature, replayRule, recommendation, config)
	} else {
		candidates, err = searchCandidates(ctx, s.db, query, names, config)
		if err != nil {
			return "", err
		}
	}

	reviewID := uuid.NewString()
	if _, err := s.db.Exec(ctx, `
		insert into match_reviews (id, source_record_id, algorithm_version)
		values ($1, $2, $3)
	`, reviewID, sourceRecordID, config.AlgorithmVersion()); err != nil {
		return "", fmt.Errorf("insert match review: %w", err)
	}
	candidateIDs, err := s.insertMatchCandidates(ctx, reviewID, 1, candidates)
	if err != nil {
		return "", err
	}
	if automation == automaticIngestion && len(confirmedMatches) == 0 {
		selectedEntityID = matching.SelectAutomaticCandidate(candidates, config)
	}
	if selectedEntityID != "" {
		if err := s.applyAutomaticReviewDecision(
			ctx,
			reviewID,
			candidateIDs[selectedEntityID],
			selectedEntityID,
			automaticRule,
		); err != nil {
			return "", err
		}
	}
	return reviewID, nil
}

func evidenceMatchCandidates(ids []string, feature, rule, recommendation string, config matching.CandidateConfig) []matching.Candidate {
	candidates := make([]matching.Candidate, 0, len(ids))
	for _, entityID := range ids {
		candidates = append(candidates, matching.Candidate{
			EntityID: entityID,
			Score:    1,
			Features: []matching.ScoreComponent{{
				Name: feature, Score: 1, Strength: "strong", Version: rule,
			}},
			Conflicts:        []string{},
			Recommendation:   recommendation,
			AlgorithmVersion: config.AlgorithmVersion(),
		})
	}
	return candidates
}

func (s *Store) refreshEvidenceCandidates(ctx context.Context, reviewID string, review reviewDecisionContext) (bool, error) {
	if !review.SourceActive || review.InvestigationStatus != "running" {
		return false, nil
	}
	config := matching.CurrentCandidateConfig()
	var feature, rule string
	var current []string
	var err error
	switch {
	case review.RecordType == "person" && (review.SourceCode == "kase" || review.SourceCode == "icij"):
		feature, rule = "repeated_kase_person", kasePersonReuseRule
		if review.SourceCode == "icij" {
			feature, rule = "repeated_icij_officer", icijOfficerReuseRule
		}
		current, err = findPersonEvidenceMatches(ctx, s.db, review.SourceRecordID, review.SourceCode, config.MaxCandidates())
	case review.RecordType == "organization" && review.SourceCode == "kase" && review.JobPurpose == "enrichment":
		feature, rule = "repeated_kase_issuer", kaseIssuerReuseRule
		var issuer string
		issuer, err = s.findRepeatedKASEIssuer(ctx, review.SourceRecordID)
		if issuer != "" {
			current = []string{issuer}
		}
	default:
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var previous []string
	if err := s.db.QueryRow(ctx, `
		select coalesce(array_agg(entity_id::text order by candidate_rank), '{}'::text[])
		from match_candidates
		where match_review_id = $1 and candidate_set_version = $2
			and features @> jsonb_build_array(jsonb_build_object('name', $3::text))
	`, reviewID, review.CandidateSetVersion, feature).Scan(&previous); err != nil {
		return false, fmt.Errorf("load prior evidence candidates: %w", err)
	}
	if slices.Equal(previous, current) {
		return false, nil
	}
	candidates := evidenceMatchCandidates(current, feature, rule, "review", config)
	if len(current) == 0 {
		query, names, supported, err := loadMatchingQuery(ctx, s.db, review.SourceRecordID, config)
		if err != nil {
			return false, err
		}
		if supported {
			candidates, err = searchCandidates(ctx, s.db, query, names, config)
			if err != nil {
				return false, err
			}
		}
	}
	if _, err := s.db.Exec(ctx, `
		update match_reviews set candidate_set_version = candidate_set_version + 1,
			lock_version = lock_version + 1, algorithm_version = $2
		where id = $1
	`, reviewID, config.AlgorithmVersion()); err != nil {
		return false, fmt.Errorf("refresh evidence candidate version: %w", err)
	}
	_, err = s.insertMatchCandidates(ctx, reviewID, review.CandidateSetVersion+1, candidates)
	return err == nil, err
}

func (s *Store) insertMatchCandidates(ctx context.Context, reviewID string, version int, candidates []matching.Candidate) (map[string]string, error) {
	candidateIDs := make(map[string]string, len(candidates))
	for rank, candidate := range candidates {
		features, err := json.Marshal(candidate.Features)
		if err != nil {
			return nil, fmt.Errorf("encode match candidate features: %w", err)
		}
		conflicts, err := json.Marshal(candidate.Conflicts)
		if err != nil {
			return nil, fmt.Errorf("encode match candidate conflicts: %w", err)
		}
		candidateID := uuid.NewString()
		if _, err := s.db.Exec(ctx, `
			insert into match_candidates (
				id, match_review_id, candidate_set_version, entity_id,
				candidate_rank, score, features, conflicts, recommendation, algorithm_version
			) values ($1, $2, $10, $3, $4, $5, $6::jsonb, $7::jsonb, $8, $9)
		`, candidateID, reviewID, candidate.EntityID, rank+1, candidate.Score,
			string(features), string(conflicts), candidate.Recommendation,
			candidate.AlgorithmVersion, version); err != nil {
			return nil, fmt.Errorf("insert match candidate: %w", err)
		}
		candidateIDs[candidate.EntityID] = candidateID
	}
	return candidateIDs, nil
}

const kaseIssuerReuseRule = "graphx-kase-issuer-reuse/1"
const kasePersonReuseRule = "graphx-kase-person-reuse/1"
const icijOfficerReuseRule = "graphx-icij-officer-reuse/1"

// The matching records share the same source material and source-native person evidence.
const personEvidenceRecordsSQL = `
		select distinct original.id
		from source_records record
		join processing_runs run on run.id = record.processing_run_id
		join artifacts document on document.id = run.artifact_id
		join sources source on source.id = document.source_id
		join claims name on name.subject_source_record_id = record.id
			and name.kind = 'attribute' and name.predicate = 'name'
		join artifacts copy on copy.source_id = document.source_id
			and copy.sha256 = document.sha256 and copy.byte_size = document.byte_size
			and copy.source_uri = document.source_uri and copy.media_type = document.media_type
		join processing_runs original_run on original_run.artifact_id = copy.id
		join source_job_results original_result on original_result.id = original_run.source_job_result_id
			and original_result.applied
		join source_records original on original.processing_run_id = original_run.id
			and original.record_type = record.record_type and original.schema_version = record.schema_version
			and original.raw_data = record.raw_data
		join claims original_name on original_name.subject_source_record_id = original.id
			and original_name.kind = name.kind and original_name.predicate = name.predicate
			and original_name.raw_value = name.raw_value and original_name.evidence_locator = name.evidence_locator
		where record.id = $1 and source.code = $2
			and original.id <> record.id
			and (
				(source.code = 'kase' and record.record_type = 'person'
					and record.schema_version = 'kase-kzap/1' and document.media_type = 'application/pdf'
					and jsonb_typeof(name.evidence_locator->'page_number') = 'number'
					and coalesce(name.evidence_locator->>'fragment', '') <> '')
				or (source.code = 'icij' and record.record_type = 'Officer'
					and record.schema_version = 'icij-officer/1' and document.media_type = 'application/zip'
					and record.external_id = original.external_id and record.external_id = record.raw_data->>'node_id'
					and name.evidence_locator->>'csv_file' = 'nodes-officers.csv'
					and jsonb_typeof(name.evidence_locator->'csv_row') = 'number'
					and exists (select 1 from icij_officer_type_confirmations confirmation
						where confirmation.source_record_id = original.id and confirmation.entity_type = 'person'))
			)
`

const independentPersonEvidenceSQL = `
		select distinct link.entity_id
		from (` + personEvidenceRecordsSQL + `) original
		join active_resolution_mappings link on link.source_record_id = original.id
		join match_decisions decision on decision.id = link.match_decision_id
		join entities entity on entity.id = link.entity_id and entity.status = 'active'
		where not (decision.actor_type = 'system' and coalesce(decision.actor_id, '') in ($3, $4))
`

func findPersonEvidenceMatches(ctx context.Context, db DBTX, recordID, sourceCode string, limit int) ([]string, error) {
	rows, err := db.Query(ctx, `
		select entity_id::text from (`+independentPersonEvidenceSQL+`) matches
		order by entity_id::text limit $5
	`, recordID, sourceCode, kasePersonReuseRule, icijOfficerReuseRule, limit)
	if err != nil {
		return nil, fmt.Errorf("find confirmed person by %s evidence: %w", sourceCode, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read confirmed person matches by %s evidence: %w", sourceCode, err)
	}
	return ids, nil
}

func (s *Store) findRepeatedKASEIssuer(ctx context.Context, sourceRecordID string) (string, error) {
	var entityID string
	err := s.db.QueryRow(ctx, `
		select min(link.entity_id::text)
		from source_records record
		join processing_runs run on run.id = record.processing_run_id
		join artifacts document on document.id = run.artifact_id
		join source_job_results result on result.id = run.source_job_result_id
		join source_jobs job on job.id = result.source_job_id
		join sources source on source.id = job.source_id
		join outbox_messages command on command.aggregate_type = 'source_job' and command.aggregate_id = job.id
		join entity_records link on link.match_decision_id = case
			when pg_input_is_valid(command.payload->>'causation_id', 'uuid')
				then (command.payload->>'causation_id')::uuid end
		join entities entity on entity.id = link.entity_id and entity.entity_type = 'organization' and entity.status = 'active'
		join source_records original on original.id = link.source_record_id
		join processing_runs original_run on original_run.id = original.processing_run_id
		join artifacts original_document on original_document.id = original_run.artifact_id
		join source_job_results original_result on original_result.id = original_run.source_job_result_id
		join source_jobs discovery on discovery.id = original_result.source_job_id
		where record.id = $1 and job.purpose = 'enrichment' and source.code = 'kase'
			and record.record_type = 'organization' and record.external_id = 'KZAP'
			and link.active and original_run.active and original_result.applied
			and discovery.investigation_id = job.investigation_id and discovery.source_id = job.source_id
			and discovery.purpose = 'subject_discovery'
			and original.record_type = record.record_type and original.external_id = record.external_id
			and original.schema_version = record.schema_version and original.local_ref = record.local_ref
			and original.raw_data = record.raw_data
			and original_document.media_type = 'application/pdf' and document.media_type = 'application/pdf'
			and original_document.source_uri = document.source_uri
			and original_document.sha256 = document.sha256 and original_document.byte_size = document.byte_size
		group by record.id
		having count(distinct link.entity_id) = 1
	`, sourceRecordID).Scan(&entityID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("find confirmed issuer for KASE enrichment: %w", err)
	}
	return entityID, nil
}

func loadMatchingQuery(
	ctx context.Context,
	db DBTX,
	sourceRecordID string,
	config matching.CandidateConfig,
) (matching.Query, matchingNameInputs, bool, error) {
	var entityType string
	if err := db.QueryRow(ctx, `
		select coalesce(confirmation.entity_type, record.record_type)
		from source_records record
		left join icij_officer_type_confirmations confirmation
			on confirmation.source_record_id = record.id and confirmation.entity_type = 'person'
		where record.id = $1
	`, sourceRecordID).Scan(&entityType); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return matching.Query{}, matchingNameInputs{}, false, fmt.Errorf("source record %s does not exist", sourceRecordID)
		}
		return matching.Query{}, matchingNameInputs{}, false, fmt.Errorf("read source record for matching: %w", err)
	}
	if entityType != "person" && entityType != "organization" {
		return matching.Query{}, matchingNameInputs{}, false, nil
	}

	rows, err := db.Query(ctx, `
		select predicate, coalesce(normalized_value::text, 'null'), qualifiers::text,
			case when predicate in ('name', 'date_of_birth') and jsonb_typeof(raw_value) = 'string'
				then raw_value #>> '{}' else '' end,
			case when predicate = 'name' then coalesce(jsonb_typeof(raw_value), 'null') else 'null' end
		from claims
		where subject_source_record_id = $1
			and kind = 'attribute'
		order by predicate, id
	`, sourceRecordID)
	if err != nil {
		return matching.Query{}, matchingNameInputs{}, false, fmt.Errorf("read source record matching attributes: %w", err)
	}
	defer rows.Close()

	query := matching.Query{
		EntityType: entityType,
		Dates:      make(map[string]string),
	}
	dateValues := make(map[string]map[string]struct{})
	rawBirthDates := make(map[string]struct{})
	jurisdictions := make(map[string]struct{})
	var names matchingNameInputs
	for rows.Next() {
		var predicate, normalizedValueJSON, qualifiersJSON, rawText, rawNameType string
		if err := rows.Scan(&predicate, &normalizedValueJSON, &qualifiersJSON, &rawText, &rawNameType); err != nil {
			return matching.Query{}, matchingNameInputs{}, false, fmt.Errorf("scan source record matching attribute: %w", err)
		}
		var normalizedValue string
		normalizedErr := json.Unmarshal([]byte(normalizedValueJSON), &normalizedValue)
		if normalizedErr != nil {
			normalizedValue = ""
		}
		identifier, markedIdentifier, unusableIdentifier := identifierFromClaim(predicate, normalizedValue, []byte(qualifiersJSON), config)
		query.HasUnusableIdentifier = query.HasUnusableIdentifier || unusableIdentifier
		if predicate == "name" {
			query.HasUnusableIdentifier = query.HasUnusableIdentifier || markedIdentifier
			if (rawNameType != "string" && rawNameType != "null") || normalizedErr != nil {
				query.ConflictingNames = true
			}
			normalizedValue = strings.TrimSpace(normalizedValue)
			if normalizedValue != "" {
				query.Names = append(query.Names, normalizedValue)
			}
			rawName := strings.TrimSpace(rawText)
			switch {
			case rawName == "":
				if normalizedValue != "" {
					names.variants = append(names.variants, normalizedValue)
					names.addVerifiedName(normalizedValue, normalizedValue)
				}
			case normalizedValue == "":
				names.variants = append(names.variants, rawName)
			default:
				names.variants = append(names.variants, rawName)
				if investigations.NormalizeSubjectName(rawName) != investigations.NormalizeSubjectName(normalizedValue) {
					query.ConflictingNames = true
				} else {
					names.addVerifiedName(rawName, normalizedValue)
				}
			}
			continue
		}
		switch predicate {
		case "date_of_birth", "registration_date":
			query.HasUnusableIdentifier = query.HasUnusableIdentifier || markedIdentifier
			if isFullMatchingDate(normalizedValue) {
				if dateValues[predicate] == nil {
					dateValues[predicate] = make(map[string]struct{})
				}
				dateValues[predicate][normalizedValue] = struct{}{}
			}
			if config.AlgorithmVersion() == matching.AlgorithmVersion4 && predicate == "date_of_birth" {
				if rawDate := strings.TrimSpace(rawText); isFullMatchingDate(rawDate) {
					rawBirthDates[rawDate] = struct{}{}
				}
			}
		default:
			if identifier.Type == "" || identifier.Value == "" {
				continue
			}
			query.Identifiers = append(query.Identifiers, identifier)
			if identifier.Jurisdiction != "" {
				jurisdictions[identifier.Jurisdiction] = struct{}{}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return matching.Query{}, matchingNameInputs{}, false, fmt.Errorf("iterate source record matching attributes: %w", err)
	}
	sort.Strings(query.Names)
	query.Names = compactCandidateNames(query.Names)
	for field, values := range dateValues {
		if len(values) != 1 {
			if field == "date_of_birth" {
				query.ConflictingDateOfBirth = true
			}
			continue
		}
		for value := range values {
			query.Dates[field] = value
		}
	}
	if birthDate := query.Dates["date_of_birth"]; birthDate != "" {
		for rawDate := range rawBirthDates {
			if rawDate != birthDate {
				query.ConflictingDateOfBirth = true
				break
			}
		}
	} else if len(rawBirthDates) > 1 {
		query.ConflictingDateOfBirth = true
	}
	if len(jurisdictions) == 1 {
		for jurisdiction := range jurisdictions {
			query.Jurisdiction = jurisdiction
		}
	}
	return query, names, true, nil
}

func isFullMatchingDate(value string) bool {
	if len(value) != len("2006-01-02") {
		return false
	}
	const layout = "2006-01-02"
	date, err := time.Parse(layout, value)
	return err == nil && date.Format(layout) == value
}

func (names *matchingNameInputs) addVerifiedName(raw, normalized string) {
	if matching.IsFullName(raw) {
		names.verifiedOriginals = append(names.verifiedOriginals, normalized)
		names.verifiedVariants = append(names.verifiedVariants, raw)
	}
}

func identifierFromClaim(predicate, value string, qualifiersJSON []byte, config matching.CandidateConfig) (matching.Identifier, bool, bool) {
	predicateType, identifierPredicate := strings.CutPrefix(predicate, "identifier:")
	var qualifiers map[string]any
	decoder := json.NewDecoder(bytes.NewReader(qualifiersJSON))
	if config.AlgorithmVersion() == matching.AlgorithmVersion4 {
		decoder.UseNumber()
	}
	if err := decoder.Decode(&qualifiers); err != nil {
		return matching.Identifier{}, identifierPredicate, identifierPredicate
	}
	rawType, hasType := qualifiers["identifier_type"]
	identifierType, typeIsString := rawType.(string)
	marked := hasType || identifierPredicate
	if !marked {
		return matching.Identifier{}, false, false
	}
	unusableType := hasType && (!typeIsString || strings.TrimSpace(identifierType) == "")
	if hasType && identifierPredicate && strings.TrimSpace(predicateType) != strings.TrimSpace(identifierType) {
		unusableType = true
	}
	if identifierType == "" && identifierPredicate {
		identifierType = predicateType
	}
	rawJurisdiction, hasJurisdiction := qualifiers["jurisdiction"]
	rawIssuer, hasIssuer := qualifiers["issuer"]
	jurisdiction, jurisdictionIsString := rawJurisdiction.(string)
	issuer, issuerIsString := rawIssuer.(string)
	identifier := matching.Identifier{
		Type:         strings.TrimSpace(identifierType),
		Value:        strings.TrimSpace(value),
		Jurisdiction: strings.TrimSpace(jurisdiction),
		Issuer:       strings.TrimSpace(issuer),
	}
	unusable := unusableType || identifier.Type == "" || identifier.Value == "" ||
		(hasJurisdiction && !jurisdictionIsString) || (hasIssuer && !issuerIsString)
	return identifier, marked, unusable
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
	current := config.UsesCurrentNameVariants()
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

func fullNameMatchTerms(names, variantInputs []string, config matching.CandidateConfig) []string {
	fullNames := func(inputs []string, normalize bool) []string {
		names := make([]string, 0, len(inputs))
		for _, name := range inputs {
			if !matching.IsFullName(name) {
				continue
			}
			if normalize {
				name = investigations.NormalizeSubjectName(name)
			}
			if matching.IsFullName(name) {
				names = append(names, name)
			}
		}
		return names
	}
	terms := candidateNameSearchTerms(fullNames(names, true), fullNames(variantInputs, false), "person", config)
	matches := make([]string, 0, len(terms))
	for _, term := range terms {
		switch term.variantType {
		case "", matching.NameVariantTransliteration, matching.NameVariantComponentOrder,
			matching.NameVariantTransliteratedComponentOrder:
			if matching.IsFullName(term.value) {
				matches = append(matches, term.value)
			}
		}
	}
	return matches
}

func readFullNameEvidence(ctx context.Context, db DBTX, entityIDs, fullNames []string, maxCandidates int) (map[string]bool, error) {
	limit := maxCandidates*len(fullNames) + 1
	rows, err := db.Query(ctx, candidateFullNameEvidenceQuery, entityIDs, fullNames, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	exact := make(map[string]bool)
	count := 0
	for rows.Next() {
		count++
		var entityID, rawName, normalizedName, claimRawName, claimNormalizedName string
		if err := rows.Scan(&entityID, &rawName, &normalizedName, &claimRawName, &claimNormalizedName); err != nil {
			return nil, err
		}
		if strings.TrimSpace(claimRawName) == "" {
			claimRawName = claimNormalizedName
		}
		if matching.IsFullName(rawName) && matching.IsFullName(claimRawName) &&
			investigations.NormalizeSubjectName(rawName) == normalizedName &&
			investigations.NormalizeSubjectName(claimRawName) == normalizedName &&
			investigations.NormalizeSubjectName(claimNormalizedName) == normalizedName {
			exact[entityID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if count >= limit {
		return nil, nil
	}
	return exact, nil
}

func searchCandidates(
	ctx context.Context,
	db DBTX,
	query matching.Query,
	names matchingNameInputs,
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
			nameWhitespace,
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
			nameWhitespace,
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
			nameWhitespace,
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

	nameTerms := candidateNameSearchTerms(query.Names, names.variants, query.EntityType, config)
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
		if config.AlgorithmVersion() == matching.AlgorithmVersion4 &&
			query.EntityType == "person" && query.Dates["date_of_birth"] != "" && !query.ConflictingNames {
			fullNames := fullNameMatchTerms(names.verifiedOriginals, names.verifiedVariants, config)
			if len(fullNames) > 0 {
				exactNames, err := readFullNameEvidence(ctx, db, entityIDs, fullNames, config.MaxCandidates())
				if err != nil {
					return nil, fmt.Errorf("read full-name evidence for candidates: %w", err)
				}
				for entityID := range exactNames {
					getEvidence(entityID).ExactFullName = true
				}
			}
		}

		rows, err := db.Query(ctx, candidateIdentifiersQuery, entityIDs, nameWhitespace)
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

		checkDecisionEvidence := config.AlgorithmVersion() == matching.AlgorithmVersion4 && query.Dates["date_of_birth"] != ""
		rows, err = db.Query(ctx, candidateDatesQuery, entityIDs, checkDecisionEvidence)
		if err != nil {
			return nil, fmt.Errorf("read candidate dates: %w", err)
		}
		for rows.Next() {
			var entityID, field, value, rawBirthDate string
			var compatibleType bool
			if err := rows.Scan(&entityID, &field, &value, &rawBirthDate, &compatibleType); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan candidate date: %w", err)
			}
			evidence := getEvidence(entityID)
			normalizedDateIsFull := isFullMatchingDate(value)
			rawDate := strings.TrimSpace(rawBirthDate)
			rawDateIsFull := isFullMatchingDate(rawDate)
			if normalizedDateIsFull {
				evidence.Dates[field] = append(evidence.Dates[field], value)
			}
			if rawDateIsFull && rawDate != query.Dates["date_of_birth"] {
				evidence.ConflictingBirthDate = true
			}
			if checkDecisionEvidence && !compatibleType {
				evidence.ConflictingEntityType = true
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
	if selected := matching.SelectAutomaticCandidate(candidates, config); selected != "" {
		for index := range candidates {
			if candidates[index].EntityID == selected {
				candidates[index].Recommendation = matching.RecommendationAutoLink
				break
			}
		}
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
