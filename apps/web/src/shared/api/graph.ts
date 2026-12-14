import { apiClient } from './client'
import { ApiError } from './errors'
import type { InvestigationGraph, RelationshipDetails } from './types'
import { isUuid } from './uuid'

function invalidGraphResponse() {
  return new ApiError({
    status: 200,
    code: 'invalid_graph_response',
    title: 'Некорректный ответ API',
    detail: 'Не удалось прочитать данные графа.',
  })
}

function readableEvidence(evidence: RelationshipDetails['evidence']) {
  return (
    Array.isArray(evidence) &&
    evidence.every(
      (item) =>
        isUuid(item?.claim_id) &&
        typeof item.source_code === 'string' &&
        typeof item.evidence_url === 'string' &&
        (item.excerpt === null || typeof item.excerpt === 'string'),
    )
  )
}

type Edge = InvestigationGraph[
  'factual_edges' | 'derived_edges' | 'hypotheses'][number]

function readableEdge(edge: Edge, nodes: ReadonlySet<string>) {
  return (
    !!edge &&
    nodes.has(edge.source_entity_id) &&
    nodes.has(edge.target_entity_id) &&
    typeof edge.type === 'string' &&
    readableEvidence(edge.evidence)
  )
}

function readableRule(
  edge: InvestigationGraph['derived_edges' | 'hypotheses'][number],
) {
  return (
    typeof edge.key === 'string' &&
    typeof edge.rule_code === 'string' &&
    typeof edge.rule_version === 'string' &&
    typeof edge.explanation === 'string'
  )
}

export async function getInvestigationGraph(
  investigationId: string,
  derived: boolean,
  hypotheses: boolean,
  signal: AbortSignal,
) {
  const query = new URLSearchParams({ limit: '50', depth: '2' })
  if (derived) query.set('include_derived', 'true')
  if (hypotheses) query.set('include_hypotheses', 'true')
  const graph = await apiClient.request<InvestigationGraph>(
    `/investigations/${encodeURIComponent(investigationId)}/graph?${query}`,
    { expectedStatus: 200, signal, cache: 'no-store' },
  )
  if (
    !isUuid(graph?.investigation_id) ||
    graph.investigation_id.toLowerCase() !== investigationId.toLowerCase() ||
    typeof graph.incomplete !== 'boolean' ||
    !Array.isArray(graph.unavailable_sources) ||
    !graph.unavailable_sources.every((source) => typeof source === 'string') ||
    !Array.isArray(graph.nodes) ||
    !graph.nodes.every(
      (node) =>
        isUuid(node?.entity?.id) &&
        typeof node.entity.display_name === 'string' &&
        readableEvidence(node.evidence),
    ) ||
    !Array.isArray(graph.factual_edges) ||
    !Array.isArray(graph.derived_edges) ||
    !Array.isArray(graph.hypotheses)
  ) {
    throw invalidGraphResponse()
  }
  const nodes = new Set(graph.nodes.map(({ entity }) => entity.id))
  if (
    !graph.factual_edges.every(
      (edge) => readableEdge(edge, nodes) && isUuid(edge.relationship_id),
    ) ||
    !graph.derived_edges.every(
      (edge) =>
        readableEdge(edge, nodes) &&
        readableRule(edge) &&
        Array.isArray(edge.supporting_relationship_ids) &&
        edge.supporting_relationship_ids.every(isUuid),
    ) ||
    !graph.hypotheses.every(
      (edge) =>
        readableEdge(edge, nodes) &&
        readableRule(edge) &&
        Array.isArray(edge.limitations) &&
        edge.limitations.every((item) => typeof item === 'string'),
    )
  ) {
    throw invalidGraphResponse()
  }
  return graph
}

export async function getRelationship(
  id: string,
  signal: AbortSignal,
  cursor?: string,
) {
  const query = new URLSearchParams()
  if (cursor) query.set('cursor', cursor)
  const relationship = await apiClient.request<RelationshipDetails>(
    `/relationships/${encodeURIComponent(id)}${cursor ? `?${query}` : ''}`,
    { expectedStatus: 200, signal, cache: 'no-store' },
  )
  if (
    !isUuid(relationship?.id) ||
    relationship.id.toLowerCase() !== id.toLowerCase() ||
    !readableEvidence(relationship.evidence) ||
    (relationship.next_cursor != null &&
      (!isUuid(relationship.next_cursor) ||
        (cursor !== undefined &&
          relationship.next_cursor.toLowerCase() <= cursor.toLowerCase())))
  ) {
    throw invalidGraphResponse()
  }
  return relationship
}
