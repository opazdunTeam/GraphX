package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/opazdunTeam/GraphX/apps/api/internal/investigations"
	"github.com/opazdunTeam/GraphX/apps/api/internal/matching"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

func (s *Store) ConfirmOfficerType(ctx context.Context, investigationID, recordID uuid.UUID, confirmation investigations.OfficerTypeConfirmation) error {
	ctx, cancel := context.WithTimeout(ctx, reviewDecisionTransactionTimeout)
	defer cancel()
	return s.withinCandidateSnapshot(ctx, func(tx *Store) error {
		var status string
		var sourceActive bool
		err := tx.db.QueryRow(ctx, `
			select investigation.status, run.active
			from investigations investigation
			join source_records record on record.id = $2
			join processing_runs run on run.id = record.processing_run_id
			where investigation.id = $1 and investigation.id = icij_officer_discovery_investigation($2)
			for update of investigation
			for share of run
		`, investigationID, recordID).Scan(&status, &sourceActive)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperrors.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock investigation for Officer confirmation: %w", err)
		}

		var same bool
		err = tx.db.QueryRow(ctx, `
			select entity_type = $2 and reason is not distinct from $3
				and basis_claim_id is not distinct from $4 and basis_url is not distinct from $5
			from icij_officer_type_confirmations where source_record_id = $1
		`, recordID, confirmation.EntityType, confirmation.Reason, confirmation.ClaimID, confirmation.URL).Scan(&same)
		switch {
		case err == nil && same:
			return nil
		case err == nil:
			return investigations.ErrOfficerTypeConflict
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("read Officer type confirmation: %w", err)
		case status != "running" || !sourceActive:
			return investigations.ErrOfficerTypeConflict
		}

		if confirmation.ClaimID != nil {
			var belongs bool
			err = tx.db.QueryRow(ctx, `
				select exists (select 1 from claims where id = $1 and subject_source_record_id = $2)
			`, confirmation.ClaimID, recordID).Scan(&belongs)
			if err != nil {
				return fmt.Errorf("check Officer basis claim: %w", err)
			}
			if !belongs {
				return apperrors.ErrInvalidInput
			}
		}
		if _, err := tx.db.Exec(ctx, `
			insert into icij_officer_type_confirmations (source_record_id, entity_type, reason, basis_claim_id, basis_url)
			values ($1, $2, $3, $4, $5)
		`, recordID, confirmation.EntityType, confirmation.Reason, confirmation.ClaimID, confirmation.URL); err != nil {
			return fmt.Errorf("store Officer type confirmation: %w", err)
		}
		if confirmation.EntityType == "person" {
			reviewID, err := tx.createMatchReview(ctx, recordID.String(), matching.CurrentCandidateConfig(), reuseConfirmedOfficer)
			if err != nil {
				return err
			}
			if reviewID == "" {
				return errors.New("confirmed Officer person must have a review")
			}
		}

		// Updating the locked row also forces a concurrent snapshot to retry and see the confirmation.
		_, err = tx.db.Exec(ctx, `
			update investigations set state_version = state_version + 1, updated_at = now() where id = $1
		`, investigationID)
		return err
	})
}
