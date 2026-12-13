import type { InvestigationGraph } from '@/shared/api'

type Ends = { source_entity_id: string; target_entity_id: string }

export type GraphEdge =
  | {
      kind: 'factual'
      key: string
      data: InvestigationGraph['factual_edges'][number]
    }
  | {
      kind: 'derived'
      key: string
      data: InvestigationGraph['derived_edges'][number]
    }
  | {
      kind: 'hypothesis'
      key: string
      data: InvestigationGraph['hypotheses'][number]
    }

export const edgeLabels: Record<GraphEdge['kind'], string> = {
  factual: 'Факт',
  derived: 'Вычисленная связь',
  hypothesis: 'Гипотеза',
}

const edgeTypeLabels: ReadonlyMap<string, string> = new Map([
  ['organization_role', 'Роль в организации'],
  ['shared_organization', 'Общая организация'],
  ['possible_role_overlap', 'Возможное пересечение ролей'],
])

export function edgeTypeLabel(type: string) {
  return edgeTypeLabels.get(type) ?? type
}

export function graphEdges(
  graph: InvestigationGraph,
  derived: boolean,
  hypotheses: boolean,
) {
  const edges: GraphEdge[] = graph.factual_edges.map((data) => ({
    kind: 'factual',
    key: `factual:${data.relationship_id}`,
    data,
  }))
  if (derived) {
    edges.push(
      ...graph.derived_edges.map((data): GraphEdge => ({
        kind: 'derived',
        key: `derived:${data.key}`,
        data,
      })),
    )
  }
  if (hypotheses) {
    edges.push(
      ...graph.hypotheses.map((data): GraphEdge => ({
        kind: 'hypothesis',
        key: `hypothesis:${data.key}`,
        data,
      })),
    )
  }
  return edges
}

export function edgeTitle(edge: Ends, names: ReadonlyMap<string, string>) {
  return `${names.get(edge.source_entity_id) ?? 'Сущность'} → ${names.get(edge.target_entity_id) ?? 'Сущность'}`
}
