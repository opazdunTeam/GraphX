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

func (s *Store) ConfirmOfficerType(ctx context.Context, investigationID, recordID uuid.UUID, entityType, reason string) error {
	ctx, cancel := context.WithTimeout(ctx, reviewDecisionTransactionTimeout)
	defer cancel()
	return s.withinCandidateSnapshot(ctx, func(tx *Store) error {
		var status string
		err := tx.db.QueryRow(ctx, `
			select investigation.status
			from investigations investigation
			where investigation.id = $1 and investigation.id = icij_officer_discovery_investigation($2)
			for update
		`, investigationID, recordID).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperrors.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("lock investigation for Officer confirmation: %w", err)
		}

		var storedType, storedReason string
		err = tx.db.QueryRow(ctx, `
			select entity_type, reason from icij_officer_type_confirmations where source_record_id = $1
		`, recordID).Scan(&storedType, &storedReason)
		switch {
		case err == nil && storedType == entityType && storedReason == reason:
			return nil
		case err == nil:
			return investigations.ErrOfficerTypeConflict
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("read Officer type confirmation: %w", err)
		case status != "running":
			return investigations.ErrOfficerTypeConflict
		}

		if _, err := tx.db.Exec(ctx, `
			insert into icij_officer_type_confirmations (source_record_id, entity_type, reason) values ($1, $2, $3)
		`, recordID, entityType, reason); err != nil {
			return fmt.Errorf("store Officer type confirmation: %w", err)
		}
		if entityType == "person" {
			reviewID, err := tx.createMatchReview(ctx, recordID.String(), matching.CurrentCandidateConfig(), false)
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
