package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/opazdunTeam/GraphX/apps/api/internal/analysis"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

const timelineItemsSQL = `
	with members as materialized (
		select entity_id from active_investigation_entities where investigation_id = $1
	), observations as (
	select claim.id, catalog.code, left(claim.evidence_excerpt, 240) as excerpt,
		case
			when claim.temporal_basis = 'snapshot' then 'snapshot'
			when claim.kind = 'event' then 'event'
			else 'interval'
		end as kind,
		left(claim.predicate, 500) as predicate,
		subject.id as subject_id, subject.entity_type as subject_type,
		left(subject.display_name, 500) as subject_name, subject.status as subject_status,
		object_link.entity_id as matched_target_id,
		target.id as target_id, coalesce(target.entity_type, '') as target_type,
		coalesce(left(target.display_name, 500), '') as target_name, coalesce(target.status, '') as target_status,
		claim.valid_from, claim.valid_to, claim.valid_from_precision, claim.valid_to_precision,
		claim.temporal_basis, claim.snapshot_at,
		left(claim.qualifiers->>'event_date', 11) as anchor,
		left(claim.qualifiers->>'event_date_precision', 12) as precision,
		jsonb_build_array(
			subject.id, catalog.id, artifact.source_uri, artifact.sha256, artifact.byte_size,
			artifact.media_type, artifact.published_at, claim.evidence_locator, claim.evidence_excerpt,
			record.record_type, record.schema_version, record.external_id, record.raw_data,
			claim.kind, claim.predicate, claim.raw_value, claim.normalized_value, claim.qualifiers,
			claim.valid_from, claim.valid_to, claim.valid_from_precision, claim.valid_to_precision,
			claim.temporal_basis, claim.snapshot_at,
			case
				when object_record.external_id is not null then jsonb_build_array(
					object_artifact.source_id, object_record.record_type, object_record.external_id, object_record.raw_data
				)
				when object_artifact.id is not null then jsonb_build_array(
					object_artifact.source_id, object_artifact.source_uri, object_artifact.sha256, object_artifact.byte_size,
					object_artifact.media_type, object_artifact.published_at, object_record.schema_version,
					object_record.record_type, object_record.local_ref, object_record.raw_data
				)
				else to_jsonb(object_record.id)
			end
		) as evidence_key
	from members
	join entities subject on subject.id = members.entity_id
	join entity_records subject_link on subject_link.entity_id = subject.id and subject_link.active
	join source_records record on record.id = subject_link.source_record_id
	join processing_runs run on run.id = record.processing_run_id and run.active
	join artifacts artifact on artifact.id = run.artifact_id
	join sources catalog on catalog.id = artifact.source_id
	join claims claim on claim.subject_source_record_id = record.id
	left join source_records object_record on object_record.id = claim.object_source_record_id
	left join processing_runs object_run on object_run.id = object_record.processing_run_id and object_run.active
	left join artifacts object_artifact on object_artifact.id = object_run.artifact_id
	left join entity_records object_link on object_link.source_record_id = object_record.id
		and object_link.active and object_run.id is not null
	left join members target_member on target_member.entity_id = object_link.entity_id
	left join entities target on target.id = target_member.entity_id
	where (claim.kind = 'event' and (object_record.id is null or object_run.id is not null))
		or (claim.kind = 'attribute' and claim.temporal_basis = 'snapshot')
		or (claim.kind = 'relationship' and target.id is not null and exists (
			select 1 from relationship_claim_observations observation
			where observation.claim_id = claim.id and observation.active
		))
	), with_target as (
		select observations.*, min(matched_target_id::text) over (partition by evidence_key) as resolved_target
		from observations
	), ranked as (
		select with_target.*, row_number() over (
			partition by evidence_key, coalesce(matched_target_id::text, resolved_target)
			order by (matched_target_id is null), id
		) as evidence_rank
		from with_target
	), dated as (
		select ranked.*, case
			when kind = 'event' and anchor ~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}$'
				and pg_input_is_valid(anchor, 'date')
				and (precision in ('day', 'approximate')
					or (precision = 'month' and right(anchor, 2) = '01')
					or (precision = 'year' and right(anchor, 5) = '01-01'))
			then anchor::date
		end as event_date
		from ranked
		where evidence_rank = 1
	), ordered as (
		select dated.*,
			coalesce(event_date, (snapshot_at at time zone 'UTC')::date, valid_from, valid_to) - date '2000-01-01' as sort_day
		from dated
	)
	select id, code, excerpt, kind, predicate, subject_id, subject_type, subject_name, subject_status,
		target_id, target_type, target_name, target_status, valid_from, valid_to,
		valid_from_precision, valid_to_precision, temporal_basis, snapshot_at, event_date,
		case when event_date is null then 'unknown' else precision end, sort_day
	from ordered
	where $2::uuid is null
		or ($3::integer is not null and (sort_day < $3 or sort_day is null))
		or (sort_day is not distinct from $3 and id > $2)
	order by sort_day desc nulls last, id
	limit $4
`

func (s *InvestigationStore) ReadTimeline(ctx context.Context, id uuid.UUID, after *analysis.TimelineCursor, limit int) (analysis.Timeline, error) {
	var timeline analysis.Timeline
	var afterID *uuid.UUID
	var afterDay *int32
	if after != nil {
		afterID, afterDay = &after.ClaimID, after.Day
	}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
	}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "select state_version from investigation_projection_versions where id = $1", id).
			Scan(&timeline.Version); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, timelineItemsSQL, id, afterID, afterDay, limit)
		if err != nil {
			return err
		}
		timeline.Items, err = pgx.CollectRows(rows, scanTimelineItem)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return analysis.Timeline{}, apperrors.ErrNotFound
	}
	if err != nil {
		return analysis.Timeline{}, fmt.Errorf("read investigation timeline: %w", err)
	}
	return timeline, nil
}

func scanTimelineItem(row pgx.CollectableRow) (analysis.TimelineItem, error) {
	var item analysis.TimelineItem
	var related analysis.Entity
	var relatedID *uuid.UUID
	var predicate string
	t := &item.Temporal
	if err := row.Scan(&item.Evidence.ClaimID, &item.Evidence.SourceCode, &item.Evidence.Excerpt,
		&item.Kind, &predicate, &item.Subject.ID, &item.Subject.Type, &item.Subject.DisplayName, &item.Subject.Status,
		&relatedID, &related.Type, &related.DisplayName, &related.Status,
		&t.ValidFrom, &t.ValidTo, &t.ValidFromPrecision, &t.ValidToPrecision, &t.TemporalBasis, &t.SnapshotAt,
		&item.EventDate, &item.EventDatePrecision, &item.SortDay); err != nil {
		return analysis.TimelineItem{}, err
	}
	if relatedID != nil {
		related.ID = *relatedID
		item.RelatedEntity = &related
	}
	item.Title = timelineTitle(predicate, item.Kind)
	return item, nil
}

func timelineTitle(predicate, kind string) string {
	predicate = strings.TrimSpace(predicate)
	switch predicate {
	case "role_appointment":
		return "Назначение на должность"
	case "role_termination":
		return "Прекращение полномочий"
	case "organization_role":
		return "Роль в организации"
	case "":
		return kind
	default:
		return predicate
	}
}
