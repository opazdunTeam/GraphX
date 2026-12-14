package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/matching"
)

const reviewDecisionIdempotencyTTL = 24 * time.Hour
const reviewDecisionTransactionTimeout = 30 * time.Second

const nameWhitespace = "\t\n\v\f\r \u0085\u00a0\u1680" +
	"\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a" +
	"\u2028\u2029\u202f\u205f\u3000"

const nameBlankCharacters = nameWhitespace +
	"\x01\x02\x03\x04\x05\x06\x07\x08\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f" +
	"\u007f\u0080\u0081\u0082\u0083\u0084\u0086\u0087\u0088\u0089\u008a\u008b\u008c\u008d\u008e\u008f" +
	"\u0090\u0091\u0092\u0093\u0094\u0095\u0096\u0097\u0098\u0099\u009a\u009b\u009c\u009d\u009e\u009f"

func reviewDecisionIdempotencyScope(reviewID string) string {
	return "review-decision:" + reviewID
}

func (s *Store) applyAutomaticReviewDecision(
	ctx context.Context,
	reviewID, candidateID, entityID string,
) error {
	if candidateID == "" {
		return errors.New("automatic candidate id is required")
	}
	tx, ok := s.db.(pgx.Tx)
	if !ok {
		return errors.New("automatic review decisions require an active transaction")
	}
	review, err := lockReviewForDecision(ctx, tx, reviewID)
	if err != nil {
		return err
	}
	if review.Status != "open" {
		return investigations.ErrReviewAlreadyDecided
	}
	if review.InvestigationStatus != "running" {
		return investigations.ErrInvestigationClosed
	}
	if !review.SourceActive {
		return investigations.ErrReviewSourceInactive
	}
	var candidateVersion string
	if err := s.db.QueryRow(ctx, `
		select algorithm_version
		from match_candidates
		where id = $1 and match_review_id = $2
			and candidate_set_version = $3 and entity_id = $4
			and recommendation = 'auto_link'
	`, candidateID, reviewID, review.CandidateSetVersion, entityID).Scan(&candidateVersion); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return investigations.ErrDecisionInvalid
		}
		return fmt.Errorf("verify automatic review candidate: %w", err)
	}
	decisionID := uuid.NewString()
	if _, err := s.db.Exec(ctx, `
		insert into match_decisions (
			id, match_review_id, candidate_set_version, selected_candidate_id,
			resolved_entity_id, expected_lock_version, decision, actor_type,
			actor_id, algorithm_version, created_at
		) values ($1, $2, $3, $4, $5, $6, 'select_candidate', 'system', $7, $8, clock_timestamp())
	`, decisionID, reviewID, review.CandidateSetVersion, candidateID, entityID,
		review.LockVersion, matching.AutoLinkRuleVersion, candidateVersion+"+"+matching.AutoLinkRuleVersion); err != nil {
		return fmt.Errorf("append automatic review decision: %w", err)
	}
	root, err := ensureInvestigationMembership(ctx, tx, review, entityID)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(ctx, `
		insert into entity_records (
			id, entity_id, source_record_id, match_decision_id, link_method, linked_at
		) values ($1, $2, $3, $4, 'automatic', clock_timestamp())
	`, uuid.NewString(), entityID, review.SourceRecordID, decisionID); err != nil {
		return fmt.Errorf("link source record by automatic decision: %w", err)
	}
	if err := materializeEntityProjections(ctx, tx, entityID, review.SourceRecordID); err != nil {
		return err
	}
	if err := refreshPersonDisplayName(ctx, tx, entityID); err != nil {
		return err
	}
	if root {
		if _, err := s.scheduleEnrichment(ctx, tx, review, entityID, decisionID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) DecideReview(
	ctx context.Context,
	command investigations.ReviewDecisionCommand,
) ([]byte, error) {
	if s.pool == nil {
		return nil, errors.New("review decisions require a pool-backed store")
	}
	if _, err := uuid.Parse(command.ReviewID); err != nil {
		return nil, errors.New("review id must be a UUID")
	}
	if _, err := uuid.Parse(command.IdempotencyKey); err != nil {
		return nil, errors.New("idempotency key must be a UUID")
	}
	requestDigest, err := hex.DecodeString(command.RequestHash)
	if err != nil || len(requestDigest) != sha256.Size {
		return nil, errors.New("review decision request hash must be SHA-256")
	}
	if command.ExpectedVersion < 1 {
		return nil, errors.New("expected review version must be positive")
	}
	revert := command.Decision == "revert"
	if !revert && command.Decision != "select_candidate" && command.Decision != "none_of_above" {
		return nil, investigations.ErrDecisionInvalid
	}
	if revert && command.Reason == nil {
		return nil, investigations.ErrDecisionInvalid
	}
	if (command.Decision == "select_candidate") != (command.CandidateID != nil) {
		return nil, investigations.ErrDecisionInvalid
	}
	if command.CandidateID != nil {
		if _, err := uuid.Parse(*command.CandidateID); err != nil {
			return nil, investigations.ErrDecisionInvalid
		}
	}
	if command.Reason != nil &&
		(strings.TrimSpace(*command.Reason) == "" || len([]rune(*command.Reason)) > 2000 ||
			strings.ContainsRune(*command.Reason, 0)) {
		return nil, investigations.ErrDecisionInvalid
	}

	ctx, cancel := context.WithTimeout(ctx, reviewDecisionTransactionTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin review decision transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	review, err := lockReviewForDecision(ctx, tx, command.ReviewID)
	if err != nil {
		return nil, err
	}

	if _, err := tx.Exec(ctx, `
		insert into api_idempotency_keys (
			scope, idempotency_key, request_hash, expires_at
		) values ($1, $2, $3, now() + ($4::bigint * interval '1 second'))
		on conflict (scope, idempotency_key) do nothing
	`, reviewDecisionIdempotencyScope(command.ReviewID), command.IdempotencyKey, command.RequestHash,
		int64(reviewDecisionIdempotencyTTL/time.Second)); err != nil {
		return nil, fmt.Errorf("claim review decision idempotency key: %w", err)
	}

	var requestHash string
	var responseStatus *int
	var responseBody []byte
	var expired bool
	if err := tx.QueryRow(ctx, `
		select request_hash, response_status, response_body, expires_at <= now()
		from api_idempotency_keys
		where scope = $1 and idempotency_key = $2
		for update
	`, reviewDecisionIdempotencyScope(command.ReviewID), command.IdempotencyKey).Scan(
		&requestHash, &responseStatus, &responseBody, &expired,
	); err != nil {
		return nil, fmt.Errorf("lock review decision idempotency key: %w", err)
	}
	if expired {
		if _, err := tx.Exec(ctx, `
			delete from api_idempotency_keys
			where scope = $1 and idempotency_key = $2 and expires_at <= now()
		`, reviewDecisionIdempotencyScope(command.ReviewID), command.IdempotencyKey); err != nil {
			return nil, fmt.Errorf("remove expired review decision key: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			insert into api_idempotency_keys (
				scope, idempotency_key, request_hash, expires_at
			) values ($1, $2, $3, now() + ($4::bigint * interval '1 second'))
		`, reviewDecisionIdempotencyScope(command.ReviewID), command.IdempotencyKey, command.RequestHash,
			int64(reviewDecisionIdempotencyTTL/time.Second)); err != nil {
			return nil, fmt.Errorf("renew review decision idempotency key: %w", err)
		}
		responseStatus, responseBody = nil, nil
	} else if requestHash != command.RequestHash {
		return nil, investigations.ErrIdempotencyConflict
	} else if responseStatus != nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit replayed review decision: %w", err)
		}
		return responseBody, nil
	} else if responseBody != nil {
		return nil, investigations.ErrIdempotencyProgress
	}

	if review.LockVersion != command.ExpectedVersion {
		return nil, investigations.ErrReviewVersionStale
	}
	if revert && review.Status != "decided" {
		return nil, investigations.ErrReviewNotDecided
	}
	if !revert && review.Status != "open" {
		return nil, investigations.ErrReviewAlreadyDecided
	}
	if !revert && review.InvestigationStatus != "running" {
		return nil, investigations.ErrInvestigationClosed
	}
	if !revert && !review.SourceActive {
		return nil, investigations.ErrReviewSourceInactive
	}

	var headID, previousEntityID *string
	if err := tx.QueryRow(ctx, `
		select decision.id::text, decision.resolved_entity_id::text
		from (select 1) as base
		left join lateral (
			select id, resolved_entity_id from match_decisions
			where match_review_id = $1
			order by expected_lock_version desc limit 1
		) decision on true
	`, command.ReviewID).Scan(&headID, &previousEntityID); err != nil {
		return nil, fmt.Errorf("read current review decision: %w", err)
	}

	var body []byte
	if revert {
		if err := appendReviewRevert(ctx, tx, command, review, headID, previousEntityID); err != nil {
			return nil, err
		}
		body, err = queryReviewJSON(ctx, tx, reviewDetailSQL, command.ReviewID, nameBlankCharacters)
	} else {
		body, err = s.applyManualReviewDecision(ctx, tx, command, review, headID)
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		update api_idempotency_keys
		set response_status = 200, response_body = $3::jsonb
		where scope = $1 and idempotency_key = $2
	`, reviewDecisionIdempotencyScope(command.ReviewID), command.IdempotencyKey, string(body)); err != nil {
		return nil, fmt.Errorf("store review decision replay response: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit review decision transaction: %w", err)
	}
	return body, nil
}

func appendReviewRevert(
	ctx context.Context,
	tx pgx.Tx,
	command investigations.ReviewDecisionCommand,
	review reviewDecisionContext,
	headID, entityID *string,
) error {
	if headID == nil || entityID == nil {
		return errors.New("decided review has no resolution decision")
	}
	if _, err := tx.Exec(ctx, `
		insert into match_decisions (
			id, match_review_id, candidate_set_version, supersedes_decision_id,
			expected_lock_version, decision, actor_type, reason, created_at
		) values ($1, $2, $3, $4, $5, 'revert', 'user', $6, clock_timestamp())
	`, uuid.NewString(), command.ReviewID, review.CandidateSetVersion, *headID,
		command.ExpectedVersion, command.Reason); err != nil {
		return fmt.Errorf("append review revert: %w", err)
	}
	if err := refreshPersonDisplayName(ctx, tx, *entityID); err != nil {
		return err
	}
	return bumpReviewProjectionVersions(ctx, tx, review.InvestigationID, *entityID)
}

func bumpReviewProjectionVersions(ctx context.Context, tx pgx.Tx, investigationID, entityID string) error {
	if _, err := tx.Exec(ctx, `
		update entities set resolution_revision = resolution_revision + 1 where id = $1
	`, entityID); err != nil {
		return fmt.Errorf("advance shared entity projection version: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		update investigations
		set state_version = state_version + 1, updated_at = greatest(updated_at, clock_timestamp())
		where id = $1
	`, investigationID); err != nil {
		return fmt.Errorf("advance investigation version after review change: %w", err)
	}
	return nil
}

func (s *Store) applyManualReviewDecision(
	ctx context.Context,
	tx pgx.Tx,
	command investigations.ReviewDecisionCommand,
	review reviewDecisionContext,
	headID *string,
) ([]byte, error) {
	var entityID, algorithmVersion string
	if command.Decision == "select_candidate" {
		if err := tx.QueryRow(ctx, `
			select entity.id::text, candidate.algorithm_version
			from match_candidates candidate
			join entities entity on entity.id = candidate.entity_id
			where candidate.id = $1
				and candidate.match_review_id = $2
				and candidate.candidate_set_version = $3
				and entity.entity_type = $4
				and entity.status = 'active'
		`, *command.CandidateID, command.ReviewID, review.CandidateSetVersion, review.RecordType).
			Scan(&entityID, &algorithmVersion); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, investigations.ErrDecisionInvalid
			}
			return nil, fmt.Errorf("read selected review candidate: %w", err)
		}
	} else {
		entityID = uuid.NewString()
		algorithmVersion = review.AlgorithmVersion
		displayName := review.DisplayName
		if strings.TrimSpace(displayName) == "" {
			switch review.RecordType {
			case "person":
				displayName = "Person without a reported name"
			case "organization":
				displayName = "Organization without a reported name"
			default:
				return nil, investigations.ErrDecisionInvalid
			}
		}
		if _, err := tx.Exec(ctx, `
			insert into entities (id, entity_type, display_name, status)
			values ($1, $2, $3, 'active')
		`, entityID, review.RecordType, displayName); err != nil {
			return nil, fmt.Errorf("create entity for none_of_above decision: %w", err)
		}
	}

	decisionID := uuid.NewString()
	var selectedCandidate any
	if command.CandidateID != nil {
		selectedCandidate = *command.CandidateID
	}
	if _, err := tx.Exec(ctx, `
		insert into match_decisions (
			id, match_review_id, candidate_set_version, selected_candidate_id,
			resolved_entity_id, expected_lock_version, decision, actor_type,
			reason, algorithm_version, supersedes_decision_id, created_at
		) values ($1, $2, $3, $4, $5, $6, $7, 'user', $8, $9, $10, clock_timestamp())
	`, decisionID, command.ReviewID, review.CandidateSetVersion, selectedCandidate,
		entityID, command.ExpectedVersion, command.Decision, command.Reason, algorithmVersion, headID); err != nil {
		return nil, fmt.Errorf("append review decision: %w", err)
	}
	root, err := ensureInvestigationMembership(ctx, tx, review, entityID)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		insert into entity_records (
			id, entity_id, source_record_id, match_decision_id, link_method, linked_at
		) values ($1, $2, $3, $4, 'manual', clock_timestamp())
	`, uuid.NewString(), entityID, review.SourceRecordID, decisionID); err != nil {
		return nil, fmt.Errorf("link source record to resolved entity: %w", err)
	}
	if err := materializeEntityProjections(ctx, tx, entityID, review.SourceRecordID); err != nil {
		return nil, err
	}
	if err := refreshPersonDisplayName(ctx, tx, entityID); err != nil {
		return nil, err
	}

	enrichmentScheduled := false
	if root {
		var err error
		enrichmentScheduled, err = s.scheduleEnrichment(ctx, tx, review, entityID, decisionID)
		if err != nil {
			return nil, err
		}
	}
	if headID != nil {
		if err := bumpReviewProjectionVersions(ctx, tx, review.InvestigationID, entityID); err != nil {
			return nil, err
		}
	}
	return buildReviewDecisionResponse(ctx, tx, command.ReviewID, entityID, enrichmentScheduled)
}

type reviewDecisionContext struct {
	SourceRecordID      string
	InvestigationID     string
	RecordType          string
	SubjectType         string
	JobPurpose          string
	SourceCode          string
	DisplayName         string
	Status              string
	InvestigationStatus string
	SourceActive        bool
	CandidateSetVersion int
	LockVersion         int64
	AlgorithmVersion    string
}

func lockReviewForDecision(
	ctx context.Context,
	tx pgx.Tx,
	reviewID string,
) (reviewDecisionContext, error) {
	var review reviewDecisionContext
	err := tx.QueryRow(ctx, `
		select review.source_record_id::text, job.investigation_id::text,
			coalesce(confirmation.entity_type, record.record_type), investigation.subject_type, job.purpose, source.code,
			coalesce(`+reviewSourceNameSQL+`, '') as display_name,
			review.status, investigation.status, run.active and result.applied, review.candidate_set_version,
			review.lock_version, review.algorithm_version
		from match_reviews review
		join source_records record on record.id = review.source_record_id
		left join icij_officer_type_confirmations confirmation
			on confirmation.source_record_id = record.id and confirmation.entity_type = 'person'
		join processing_runs run on run.id = record.processing_run_id
		join source_job_results result on result.id = run.source_job_result_id
		join source_jobs job on job.id = result.source_job_id
		join sources source on source.id = job.source_id
		join investigations investigation on investigation.id = job.investigation_id
		where review.id = $1
		for update of review, investigation
		for share of run
	`, reviewID, nameBlankCharacters).Scan(
		&review.SourceRecordID, &review.InvestigationID, &review.RecordType, &review.SubjectType,
		&review.JobPurpose, &review.SourceCode,
		&review.DisplayName, &review.Status, &review.InvestigationStatus, &review.SourceActive,
		&review.CandidateSetVersion, &review.LockVersion, &review.AlgorithmVersion,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return reviewDecisionContext{}, investigations.ErrReviewNotFound
	}
	if err != nil {
		return reviewDecisionContext{}, fmt.Errorf("lock review and investigation: %w", err)
	}
	return review, nil
}

func materializeEntityProjections(ctx context.Context, tx pgx.Tx, entityID, recordID string) error {
	if _, err := tx.Exec(ctx, `
		insert into entity_names (
			id, entity_id, claim_id, raw_name, normalized_name, language,
			script, variant_type, normalization_version
		)
		select gen_random_uuid(), $1, claim.id,
			coalesce(
				case when length(btrim(claim.raw_value #>> '{}', $4)) > 0 then claim.raw_value #>> '{}' end,
				claim.normalized_value #>> '{}'
			),
			claim.normalized_value #>> '{}',
			case when jsonb_typeof(claim.qualifiers->'language') = 'string'
				then nullif(btrim(claim.qualifiers->>'language', $3), '') end,
			case when jsonb_typeof(claim.qualifiers->'script') = 'string'
				then nullif(btrim(claim.qualifiers->>'script', $3), '') end,
			nullif(btrim(claim.qualifiers->>'variant_type', $3), ''),
			coalesce(nullif(claim.normalization_version, ''), nullif(run.normalization_version, ''))
		from claims claim
		join source_records record on record.id = claim.subject_source_record_id
		join processing_runs run on run.id = record.processing_run_id
		where record.id = $2
			and claim.kind = 'attribute'
			and claim.predicate = 'name'
			and jsonb_typeof(claim.normalized_value) = 'string'
			and length(btrim(claim.normalized_value #>> '{}', $4)) > 0
			and coalesce(jsonb_typeof(claim.raw_value), 'null') in ('string', 'null')
			and coalesce(nullif(claim.normalization_version, ''), nullif(run.normalization_version, '')) is not null
	`, entityID, recordID, nameWhitespace, nameBlankCharacters); err != nil {
		return fmt.Errorf("materialize entity names: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into entity_identifiers (
			id, entity_id, claim_id, identifier_type, raw_value, normalized_value,
			jurisdiction, issuer, normalization_version
		)
		select gen_random_uuid(), $1, claim.id,
			coalesce(
				nullif(btrim(claim.qualifiers->>'identifier_type'), ''),
				nullif(btrim(substring(claim.predicate from '^identifier:(.+)$')), '')
			),
			coalesce(nullif(claim.raw_value #>> '{}', ''), claim.normalized_value #>> '{}'),
			coalesce(nullif(btrim(claim.normalized_value #>> '{}'), ''),
				nullif(btrim(claim.raw_value #>> '{}'), '')),
			nullif(btrim(claim.qualifiers->>'jurisdiction', $3), ''),
			nullif(btrim(claim.qualifiers->>'issuer', $3), ''),
			coalesce(nullif(claim.normalization_version, ''), nullif(run.normalization_version, ''))
		from claims claim
		join source_records record on record.id = claim.subject_source_record_id
		join processing_runs run on run.id = record.processing_run_id
		where record.id = $2
			and claim.kind = 'attribute'
			and (claim.qualifiers ? 'identifier_type' or claim.predicate like 'identifier:%')
			and (not (claim.qualifiers ? 'identifier_type')
				or jsonb_typeof(claim.qualifiers->'identifier_type') = 'string')
			and (not (claim.qualifiers ? 'jurisdiction')
				or jsonb_typeof(claim.qualifiers->'jurisdiction') = 'string')
			and (not (claim.qualifiers ? 'issuer')
				or jsonb_typeof(claim.qualifiers->'issuer') = 'string')
			and not (
				claim.predicate like 'identifier:%'
				and claim.qualifiers ? 'identifier_type'
				and btrim(substring(claim.predicate from '^identifier:(.+)$'))
					<> btrim(claim.qualifiers->>'identifier_type')
			)
			and coalesce(jsonb_typeof(claim.raw_value), 'null') in ('string', 'null')
			and coalesce(jsonb_typeof(claim.normalized_value), 'null') in ('string', 'null')
			and (coalesce(jsonb_typeof(claim.raw_value), 'null') <> 'string'
				or length(btrim(claim.raw_value #>> '{}')) > 0)
			and length(btrim(coalesce(nullif(claim.normalized_value #>> '{}', ''),
				claim.raw_value #>> '{}', ''))) > 0
			and coalesce(
				nullif(btrim(claim.qualifiers->>'identifier_type'), ''),
				nullif(btrim(substring(claim.predicate from '^identifier:(.+)$')), '')
			) is not null
			and coalesce(nullif(claim.normalization_version, ''), nullif(run.normalization_version, '')) is not null
	`, entityID, recordID, nameWhitespace); err != nil {
		return fmt.Errorf("materialize entity identifiers: %w", err)
	}
	return nil
}

func refreshPersonDisplayName(ctx context.Context, tx pgx.Tx, entityID string) error {
	if _, err := tx.Exec(ctx, "select refresh_person_resolution_name($1)", entityID); err != nil {
		return fmt.Errorf("refresh person display name from active mappings: %w", err)
	}
	return nil
}

func ensureInvestigationMembership(
	ctx context.Context,
	tx pgx.Tx,
	review reviewDecisionContext,
	entityID string,
) (bool, error) {
	isRoot := false
	if review.JobPurpose == "subject_discovery" && review.RecordType == review.SubjectType {
		if err := tx.QueryRow(ctx, `
			select not exists (
				select 1 from active_investigation_entities
				where investigation_id = $1 and inclusion_reason = 'root'
			)
		`, review.InvestigationID).Scan(&isRoot); err != nil {
			return false, fmt.Errorf("check investigation root entity: %w", err)
		}
	}
	reason := "resolution"
	if isRoot {
		reason = "root"
	}
	if _, err := tx.Exec(ctx, `
		insert into investigation_entities (investigation_id, entity_id, depth, inclusion_reason)
		values ($1, $2, 0, $3)
		on conflict (investigation_id, entity_id) do nothing
	`, review.InvestigationID, entityID, reason); err != nil {
		return false, fmt.Errorf("add resolved entity to investigation: %w", err)
	}
	return isRoot, nil
}

func (s *Store) scheduleEnrichment(
	ctx context.Context,
	tx pgx.Tx,
	review reviewDecisionContext,
	entityID, decisionID string,
) (bool, error) {
	if s.enrichmentFactory == nil {
		return false, errors.New("enrichment outbox factory is required for the initial subject decision")
	}

	var entityType string
	var limitsJSON, normalizedSubjectJSON []byte
	var originalName *string
	if err := tx.QueryRow(ctx, `
		select entity.entity_type, investigation.limits,
			coalesce(investigation.normalized_subject, '{}'::jsonb),
			case when jsonb_typeof(investigation.raw_subject->'name') = 'string'
				and char_length(investigation.raw_subject->>'name') between 1 and 500
				and length(btrim(investigation.raw_subject->>'name', $3)) > 0
				then investigation.raw_subject->>'name' end
		from entities entity
		join investigations investigation on investigation.id = $2
		where entity.id = $1
	`, entityID, review.InvestigationID, nameWhitespace).Scan(&entityType, &limitsJSON, &normalizedSubjectJSON, &originalName); err != nil {
		return false, fmt.Errorf("load resolved entity for enrichment: %w", err)
	}
	var originalSubject struct {
		Type        string            `json:"type"`
		Identifiers map[string]string `json:"identifiers"`
	}
	if err := json.Unmarshal(normalizedSubjectJSON, &originalSubject); err != nil {
		return false, fmt.Errorf("decode investigation subject for enrichment: %w", err)
	}
	if originalSubject.Type != "" && originalSubject.Type != entityType {
		return false, errors.New("investigation subject type does not match resolved entity")
	}
	originalQuery := investigations.Subject{
		Type:        entityType,
		Name:        originalName,
		Identifiers: originalSubject.Identifiers,
	}
	subject := originalQuery
	subject.Identifiers = maps.Clone(originalQuery.Identifiers)
	var resolvedName string
	err := tx.QueryRow(ctx, `
		select raw_name
		from active_resolution_names
		where entity_id = $1 and char_length(raw_name) <= 500
			and length(btrim(raw_name, $2)) > 0
		order by normalized_name, raw_name, claim_id
		limit 1
	`, entityID, nameBlankCharacters).Scan(&resolvedName)
	if err == nil {
		subject.Name = &resolvedName
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("load resolved entity name: %w", err)
	}
	identifierRows, err := tx.Query(ctx, `
		select identifier_type, array_agg(distinct normalized_value order by normalized_value)
		from active_resolution_identifiers
		where entity_id = $1
		group by identifier_type
		order by identifier_type
	`, entityID)
	if err != nil {
		return false, fmt.Errorf("load resolved entity identifiers: %w", err)
	}
	identifiers := make(map[string]string)
	for identifierRows.Next() {
		var identifierType string
		var values []string
		if err := identifierRows.Scan(&identifierType, &values); err != nil {
			identifierRows.Close()
			return false, fmt.Errorf("scan resolved entity identifier: %w", err)
		}
		if len(values) == 1 {
			identifiers[identifierType] = values[0]
		}
	}
	if err := identifierRows.Err(); err != nil {
		identifierRows.Close()
		return false, fmt.Errorf("iterate resolved entity identifiers: %w", err)
	}
	identifierRows.Close()
	if subject.Identifiers == nil {
		subject.Identifiers = make(map[string]string)
	}
	for identifierType, value := range identifiers {
		subject.Identifiers[identifierType] = value
	}
	if subject.Name == nil && len(subject.Identifiers) == 0 {
		return false, errors.New("resolved entity has no source-query name or identifiers")
	}

	var limits struct {
		EntityLimit int `json:"entity_limit"`
	}
	if err := json.Unmarshal(limitsJSON, &limits); err != nil {
		return false, fmt.Errorf("decode investigation enrichment limits: %w", err)
	}
	if limits.EntityLimit < 1 {
		return false, errors.New("investigation entity limit must be positive")
	}
	sourceRows, err := tx.Query(ctx, `
		select distinct source.id::text, source.code
		from source_jobs original
		join sources source on source.id = original.source_id
		where original.investigation_id = $1
			and original.purpose = 'subject_discovery'
			and source.enabled
			-- The ICIJ adapter currently accepts subject_discovery only.
			and source.code <> 'icij'
		order by source.code
	`, review.InvestigationID)
	if err != nil {
		return false, fmt.Errorf("load discovery sources for enrichment: %w", err)
	}
	type source struct{ id, code string }
	var sources []source
	for sourceRows.Next() {
		var item source
		if err := sourceRows.Scan(&item.id, &item.code); err != nil {
			sourceRows.Close()
			return false, fmt.Errorf("scan enrichment source: %w", err)
		}
		sources = append(sources, item)
	}
	if err := sourceRows.Err(); err != nil {
		sourceRows.Close()
		return false, fmt.Errorf("iterate enrichment sources: %w", err)
	}
	sourceRows.Close()

	now := time.Now().UTC()
	for _, source := range sources {
		query := subject
		if source.code == investigations.KASESourceCode && review.SourceCode == source.code {
			query = originalQuery
		}
		jobID, outboxID := uuid.NewString(), uuid.NewString()
		message, err := s.enrichmentFactory.PrepareEnrichment(investigations.EnrichmentCommand{
			InvestigationID: review.InvestigationID,
			JobID:           jobID,
			OutboxID:        outboxID,
			RootCommandID:   decisionID,
			CausationID:     decisionID,
			SourceCode:      source.code,
			Subject:         query,
			Limits: investigations.Limits{
				EntityLimit: limits.EntityLimit,
			},
			Now: now,
		})
		if err != nil {
			return false, fmt.Errorf("prepare enrichment command for source %q: %w", source.code, err)
		}
		payload := message.JSONPayload()
		digest := sha256.Sum256([]byte(payload))
		requestHash := hex.EncodeToString(digest[:])
		idempotencyKey := fmt.Sprintf("%s:%s:enrichment:%s", review.InvestigationID, source.id, decisionID)
		if _, err := tx.Exec(ctx, `
			insert into source_jobs (
				id, investigation_id, source_id, operation, purpose, status,
				attempt_no, max_attempts, request_hash, idempotency_key
			) values ($1, $2, $3, $4, 'enrichment', 'pending', 1, 3, $5, $6)
		`, jobID, review.InvestigationID, source.id, message.Operation(), requestHash, idempotencyKey); err != nil {
			return false, fmt.Errorf("insert enrichment source job: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			insert into outbox_messages (
				id, message_type, aggregate_type, aggregate_id, payload
			) values ($1, $2, 'source_job', $3, $4::jsonb)
		`, message.OutboxID(), message.MessageType(), jobID, payload); err != nil {
			return false, fmt.Errorf("insert enrichment outbox message: %w", err)
		}
	}
	if len(sources) == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		update investigations
		set stage = 'enrichment', state_version = state_version + 1, updated_at = now()
		where id = $1 and stage = 'subject_discovery'
	`, review.InvestigationID); err != nil {
		return false, fmt.Errorf("advance investigation to enrichment: %w", err)
	}
	return true, nil
}

func buildReviewDecisionResponse(
	ctx context.Context,
	tx pgx.Tx,
	reviewID, entityID string,
	enrichmentScheduled bool,
) ([]byte, error) {
	return queryReviewJSON(ctx, tx, `
		select jsonb_build_object(
			'review', detail.review,
			'resolved_entity_id', $3::uuid,
			'enrichment_scheduled', $4::boolean
		)
		from (`+reviewDetailSQL+`) as detail(review)
	`, reviewID, nameBlankCharacters, entityID, enrichmentScheduled)
}
