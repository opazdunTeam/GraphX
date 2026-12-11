package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/opazdunTeam/GraphX/apps/api/internal/evidence"
)

func (s *Store) ReadEntity(ctx context.Context, id uuid.UUID) (evidence.EntityDetails, error) {
	var result evidence.EntityDetails
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
	}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, entityDetailsSQL, id).Scan(
			&result.ID, &result.Type, &result.DisplayName, &result.Status,
			&result.CreatedAt, &result.UpdatedAt, &result.Names, &result.Identifiers,
		)
		if err != nil {
			return err
		}

		rows, err := tx.Query(ctx, entityAttributesSQL, id, nameBlankCharacters)
		if err != nil {
			return err
		}
		result.Attributes, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (evidence.EntityAttribute, error) {
			var attr evidence.EntityAttribute
			temporal := &attr.Temporal
			err := row.Scan(&attr.ClaimID, &attr.Predicate, &attr.SourceCode, &attr.Value,
				&temporal.ValidFrom, &temporal.ValidTo, &temporal.ValidFromPrecision,
				&temporal.ValidToPrecision, &temporal.TemporalBasis, &temporal.SnapshotAt)
			return attr, err
		})
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return evidence.EntityDetails{}, evidence.ErrEntityNotFound
	}
	if err != nil {
		return evidence.EntityDetails{}, fmt.Errorf("read entity details: %w", err)
	}
	return result, nil
}

const entityDetailsSQL = `
	select entity.id, entity.entity_type, entity.display_name, entity.status,
		entity.created_at, entity.updated_at,
		coalesce((
			select jsonb_agg(jsonb_build_object(
				'raw', name.raw_name,
				'normalized', name.normalized_name,
				'language', name.language,
				'script', name.script,
				'variant_type', coalesce(name.variant_type, 'unspecified'),
				'claim_id', name.claim_id,
				'evidence_url', '/api/v1/claims/' || name.claim_id || '/evidence'
			) order by name.raw_name, name.claim_id)
			from entity_names name
			where name.entity_id = entity.id and name.active
		), '[]'::jsonb),
		coalesce((
			select jsonb_agg(jsonb_build_object(
				'type', identifier.identifier_type,
				'value', identifier.raw_value,
				'jurisdiction', identifier.jurisdiction,
				'issuer', identifier.issuer,
				'claim_id', identifier.claim_id,
				'evidence_url', '/api/v1/claims/' || identifier.claim_id || '/evidence'
			) order by identifier.identifier_type, identifier.raw_value, identifier.claim_id)
			from entity_identifiers identifier
			where identifier.entity_id = entity.id and identifier.active
		), '[]'::jsonb)
	from entities entity
	where entity.id = $1
`

const entityAttributesSQL = `
	select claim.id, claim.predicate, source.code, display.value,
		claim.valid_from, claim.valid_to, claim.valid_from_precision,
		claim.valid_to_precision, claim.temporal_basis, claim.snapshot_at
	from entity_records link
	join claims claim on claim.subject_source_record_id = link.source_record_id
	join source_records record on record.id = link.source_record_id
	join processing_runs run on run.id = record.processing_run_id
	join artifacts artifact on artifact.id = run.artifact_id
	join sources source on source.id = artifact.source_id
	cross join lateral (
		select value
		from (values (claim.normalized_value, 1), (claim.raw_value, 2)) as input(value, priority)
		where value not in ('null'::jsonb, '[]'::jsonb, '{}'::jsonb)
			and (jsonb_typeof(value) <> 'string' or btrim(value #>> '{}', $2) <> '')
		order by priority
		limit 1
	) display
	where link.entity_id = $1 and link.active and claim.kind = 'attribute'
		and not exists (select 1 from entity_names name
			where name.entity_id = link.entity_id and name.active and name.claim_id = claim.id)
		and not exists (select 1 from entity_identifiers identifier
			where identifier.entity_id = link.entity_id and identifier.active and identifier.claim_id = claim.id)
	order by claim.predicate, source.code, claim.id
`
