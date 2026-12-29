package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Reconcile derived decisions while the original revert is still in the transaction.
// Manual decisions on the same material can support a card independently.
func (s *Store) reconcileEvidenceCopiesAfterRevert(ctx context.Context, review reviewDecisionContext, decisionID, entityID string) error {
	var rows pgx.Rows
	var err error
	personCopy := review.RecordType == "person" && (review.SourceCode == "kase" || review.SourceCode == "icij")
	switch {
	case personCopy:
		rows, err = s.db.Query(ctx, `
			select copy_review.id::text, link.match_decision_id::text
			from (`+personEvidenceRecordsSQL+`) original
			join match_reviews copy_review on copy_review.source_record_id = original.id
			left join entity_records link on link.source_record_id = original.id and link.active and link.entity_id = $5
			left join match_decisions decision on decision.id = link.match_decision_id
			where (
				copy_review.status = 'decided' and decision.actor_type = 'system' and decision.actor_id in ($3, $4)
			) or (
				copy_review.status = 'open' and exists (
					select 1 from match_candidates candidate
					where candidate.match_review_id = copy_review.id
						and candidate.candidate_set_version = copy_review.candidate_set_version
						and candidate.entity_id = $5
						and (candidate.features @> '[{"name":"repeated_kase_person"}]'::jsonb
							or candidate.features @> '[{"name":"repeated_icij_officer"}]'::jsonb)
				)
			)
			order by copy_review.id
		`, review.SourceRecordID, review.SourceCode, kasePersonReuseRule, icijOfficerReuseRule, entityID)
	case review.RecordType == "organization" && review.SourceCode == "kase":
		rows, err = s.db.Query(ctx, `
			select distinct copy_review.id::text, link.match_decision_id::text
			from outbox_messages command
			join source_jobs job on command.aggregate_type = 'source_job' and command.aggregate_id = job.id
			join source_job_results result on result.source_job_id = job.id
			join processing_runs run on run.source_job_result_id = result.id
			join source_records copy on copy.processing_run_id = run.id
			join match_reviews copy_review on copy_review.source_record_id = copy.id
			left join entity_records link on link.source_record_id = copy.id and link.active and link.entity_id = $3
			left join match_decisions decision on decision.id = link.match_decision_id
			where command.payload->>'causation_id' = $1 and (
				(copy_review.status = 'decided' and decision.actor_type = 'system' and decision.actor_id = $2)
				or (copy_review.status = 'open' and exists (
					select 1 from match_candidates candidate
					where candidate.match_review_id = copy_review.id
						and candidate.candidate_set_version = copy_review.candidate_set_version
						and candidate.entity_id = $3
						and candidate.features @> '[{"name":"repeated_kase_issuer"}]'::jsonb
				))
			)
			order by copy_review.id::text
		`, decisionID, kaseIssuerReuseRule, entityID)
	default:
		return nil
	}
	if err != nil {
		return fmt.Errorf("find reviews affected by evidence revert: %w", err)
	}
	type affectedReview struct {
		ID         string
		DecisionID *string
	}
	affected, err := pgx.CollectRows(rows, pgx.RowToStructByPos[affectedReview])
	if err != nil {
		return fmt.Errorf("read reviews affected by evidence revert: %w", err)
	}
	tx := s.db.(pgx.Tx)
	for _, item := range affected {
		copyReview, err := lockReviewForDecision(ctx, tx, item.ID)
		if err != nil {
			return err
		}
		if item.DecisionID != nil {
			if personCopy {
				var supported bool
				if err := tx.QueryRow(ctx, `
					select exists (select 1 from (`+independentPersonEvidenceSQL+`) matches where entity_id = $5)
				`, copyReview.SourceRecordID, copyReview.SourceCode, kasePersonReuseRule, icijOfficerReuseRule, entityID).Scan(&supported); err != nil {
					return fmt.Errorf("check remaining independent evidence for a copy: %w", err)
				}
				if supported {
					continue
				}
			}
			const reason = "Отменено подтверждение, на котором основана автоматическая привязка."
			if err := appendReviewRevert(ctx, tx, item.ID, copyReview, *item.DecisionID, entityID, "system", reason); err != nil {
				return err
			}
		}
		if _, err := s.refreshEvidenceCandidates(ctx, item.ID, copyReview); err != nil {
			return err
		}
	}
	return nil
}
