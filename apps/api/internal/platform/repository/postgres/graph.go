package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/opazdunTeam/GraphX/apps/api/internal/analysis"
	"github.com/opazdunTeam/GraphX/apps/api/internal/platform/apperrors"
)

const graphEvidenceLimit = 3

const graphStatusSQL = `
	with ` + icijOfficerDuplicatesSQL + `
	select version.state_version, transaction_timestamp(),
		i.status not in ('running', 'completed')
		or (i.status = 'running' and not exists (
			select 1 from source_jobs job where job.investigation_id = i.id
		))
		or exists (select 1 from source_jobs job where job.investigation_id = i.id
			and job.status not in ('succeeded', 'not_found'))
		or exists (` + pendingICIJOfficerSQL + `)
		or exists (
			select 1 from source_jobs job
			join source_job_results result on result.source_job_id = job.id and result.applied
			join processing_runs run on run.source_job_result_id = result.id and run.active
			join source_records record on record.processing_run_id = run.id
			join match_reviews review on review.source_record_id = record.id and review.status = 'open'
			where job.investigation_id = i.id
		)
		or exists (select 1 from active_investigation_entities membership
			where membership.investigation_id = i.id and membership.depth > $2),
		array(
			select distinct source.code from source_jobs job
			join sources source on source.id = job.source_id
			where job.investigation_id = i.id
				and job.status in ('failed', 'unavailable', 'action_required')
			order by source.code
		)
	from investigations i
	join investigation_projection_versions version on version.id = i.id
	where i.id = $1
`

const graphNodesSQL = `
	with selected as materialized (
		select entity_id, depth, inclusion_reason, added_at
		from active_investigation_entities
		where investigation_id = $1 and depth <= $2
		order by depth, (inclusion_reason = 'root') desc, added_at, entity_id
		limit $3
	)
	select entity.id, entity.entity_type, left(entity.display_name, 500), entity.status,
		selected.inclusion_reason = 'root', selected.depth,
		evidence.claim_ids, evidence.source_codes, evidence.excerpts
	from selected
	join entities entity on entity.id = selected.entity_id
	cross join lateral (
		select array_agg(claim_id order by claim_id) as claim_ids,
			array_agg(source_code order by claim_id) as source_codes,
			array_agg(excerpt order by claim_id) as excerpts
		from (
			select claim.id as claim_id, source.code as source_code,
				left(claim.evidence_excerpt, 240) as excerpt
			from entity_records link
			join source_records record on record.id = link.source_record_id
			join processing_runs run on run.id = record.processing_run_id and run.active
			join artifacts artifact on artifact.id = run.artifact_id
			join sources source on source.id = artifact.source_id
			join claims claim on claim.subject_source_record_id = record.id
				and claim.kind = 'attribute'
			where link.entity_id = entity.id and link.active
			order by claim.id limit $4
		) summaries
	) evidence
	order by selected.depth, (selected.inclusion_reason = 'root') desc, selected.added_at, entity.id
`

const relationshipProjectionSQL = `
	select relationship.id, relationship.relationship_type, first.claim_id,
		source.id, source.entity_type, left(source.display_name, 500), source.status,
		target.id, target.entity_type, left(target.display_name, 500), target.status,
		left(first.from_role, 500), left(first.to_role, 500), first.ownership_share, first.ownership_share::text,
		first.valid_from, first.valid_to, first.valid_from_precision, first.valid_to_precision,
		first.temporal_basis, first.snapshot_at,
		evidence.claim_ids, evidence.source_codes, evidence.excerpts,
		exists (select 1 from relationship_claim_observations dated
			where dated.relationship_id = relationship.id and dated.active
				and (dated.valid_from is not null or dated.valid_to is not null or dated.snapshot_at is not null))
	from selected relationship
	join entities source on source.id = relationship.from_entity_id
	join entities target on target.id = relationship.to_entity_id
	cross join lateral (
		select observation.*
		from relationship_claim_observations observation
		where observation.relationship_id = relationship.id and observation.active
		order by observation.claim_id, observation.subject_link_id, observation.object_link_id
		limit 1
	) first
	cross join lateral (
		select array_agg(claim_id order by claim_id) as claim_ids,
			array_agg(source_code order by claim_id) as source_codes,
			array_agg(excerpt order by claim_id) as excerpts
		from (
			select distinct observation.claim_id, catalog.code as source_code,
				left(claim.evidence_excerpt, 240) as excerpt
			from relationship_claim_observations observation
			join claims claim on claim.id = observation.claim_id
			join source_records record on record.id = claim.subject_source_record_id
			join processing_runs run on run.id = record.processing_run_id
			join artifacts artifact on artifact.id = run.artifact_id
			join sources catalog on catalog.id = artifact.source_id
			where observation.relationship_id = relationship.id and observation.active
				and ($3::uuid is null or observation.claim_id > $3)
			order by observation.claim_id limit $2
		) summaries
	) evidence
	order by relationship.id
`

func (s *InvestigationStore) ReadGraph(ctx context.Context, id uuid.UUID, limit, depth int) (analysis.Graph, error) {
	var graph analysis.Graph
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
	}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, graphStatusSQL, id, depth).Scan(
			&graph.Version, &graph.GeneratedAt, &graph.Incomplete, &graph.UnavailableSources,
		); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, graphNodesSQL, id, depth, limit+1, graphEvidenceLimit)
		if err != nil {
			return err
		}
		graph.Nodes, err = pgx.CollectRows(rows, scanGraphNode)
		if err != nil {
			return err
		}
		if len(graph.Nodes) > limit {
			graph.Nodes = graph.Nodes[:limit]
			graph.Incomplete = true
		}
		ids := make([]uuid.UUID, 0, len(graph.Nodes))
		for _, node := range graph.Nodes {
			ids = append(ids, node.Entity.ID)
		}
		rows, err = tx.Query(ctx, `
			with selected as materialized (
				select * from active_relationships
				where from_entity_id = any($1) and to_entity_id = any($1)
				order by id limit $4
			)
		`+relationshipProjectionSQL, ids, graphEvidenceLimit, nil, limit+1)
		if err != nil {
			return err
		}
		graph.Relationships, err = pgx.CollectRows(rows, scanGraphRelationship)
		if err != nil {
			return err
		}
		if len(graph.Relationships) > limit {
			graph.Relationships = graph.Relationships[:limit]
			graph.Incomplete = true
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return analysis.Graph{}, apperrors.ErrNotFound
	}
	if err != nil {
		return analysis.Graph{}, fmt.Errorf("read investigation graph: %w", err)
	}
	// A member with only role claims can still offer evidence from a visible edge.
	edgeEvidence := make(map[uuid.UUID][]analysis.Evidence)
	for _, relationship := range graph.Relationships {
		for _, id := range []uuid.UUID{relationship.Source.ID, relationship.Target.ID} {
			if _, found := edgeEvidence[id]; !found {
				edgeEvidence[id] = relationship.Evidence
			}
		}
	}
	for i := range graph.Nodes {
		if evidence := edgeEvidence[graph.Nodes[i].Entity.ID]; len(graph.Nodes[i].Evidence) == 0 && len(evidence) > 0 {
			graph.Nodes[i].Evidence = evidence
		}
	}
	return graph, nil
}

func (s *InvestigationStore) ReadRelationship(ctx context.Context, id uuid.UUID, cursor *uuid.UUID, limit int) (analysis.Relationship, error) {
	rows, err := s.pool.Query(ctx, `
		with selected as materialized (
			select * from active_relationships where id = $1
		)
	`+relationshipProjectionSQL, id, limit, cursor)
	if err != nil {
		return analysis.Relationship{}, fmt.Errorf("query relationship: %w", err)
	}
	relationship, err := pgx.CollectExactlyOneRow(rows, scanGraphRelationship)
	if errors.Is(err, pgx.ErrNoRows) {
		return analysis.Relationship{}, apperrors.ErrNotFound
	}
	if err != nil {
		return analysis.Relationship{}, fmt.Errorf("read relationship: %w", err)
	}
	return relationship, nil
}

func scanGraphNode(row pgx.CollectableRow) (analysis.Node, error) {
	var node analysis.Node
	var ids []uuid.UUID
	var sources []string
	var excerpts []*string
	err := row.Scan(&node.Entity.ID, &node.Entity.Type, &node.Entity.DisplayName, &node.Entity.Status,
		&node.Root, &node.Depth, &ids, &sources, &excerpts)
	if err == nil {
		node.Evidence = graphEvidence(ids, sources, excerpts)
	}
	return node, err
}

func scanGraphRelationship(row pgx.CollectableRow) (analysis.Relationship, error) {
	var relationship analysis.Relationship
	var ids []uuid.UUID
	var sources []string
	var excerpts []*string
	temporal := &relationship.Temporal
	err := row.Scan(&relationship.ID, &relationship.Type, &relationship.ProjectionClaimID,
		&relationship.Source.ID, &relationship.Source.Type, &relationship.Source.DisplayName, &relationship.Source.Status,
		&relationship.Target.ID, &relationship.Target.Type, &relationship.Target.DisplayName, &relationship.Target.Status,
		&relationship.SourceRole, &relationship.TargetRole, &relationship.Share, &relationship.ShareExact,
		&temporal.ValidFrom, &temporal.ValidTo, &temporal.ValidFromPrecision, &temporal.ValidToPrecision,
		&temporal.TemporalBasis, &temporal.SnapshotAt, &ids, &sources, &excerpts, &relationship.HasDatedEvidence)
	if err == nil {
		relationship.Evidence = graphEvidence(ids, sources, excerpts)
	}
	return relationship, err
}

func graphEvidence(ids []uuid.UUID, sources []string, excerpts []*string) []analysis.Evidence {
	result := make([]analysis.Evidence, len(ids))
	for i, id := range ids {
		result[i] = analysis.Evidence{ClaimID: id, SourceCode: sources[i], Excerpt: excerpts[i]}
	}
	return result
}
