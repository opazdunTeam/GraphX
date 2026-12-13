<script setup lang="ts">
import { computed } from 'vue'

import type { InvestigationGraph } from '@/shared/api'

import {
  edgeLabels,
  edgeTitle,
  edgeTypeLabel,
  type GraphEdge,
} from './graphItems'

const props = defineProps<{
  nodes: InvestigationGraph['nodes']
  edges: GraphEdge[]
  names: ReadonlyMap<string, string>
  selected: string
}>()
const emit = defineEmits<{ node: [id: string]; edge: [key: string] }>()

const columns = computed(() => Math.min(4, props.nodes.length))
const points = computed(() =>
  props.nodes.map((node, index) => ({
    node,
    x: (index % columns.value) * 186 + 93,
    y: Math.floor(index / columns.value) * 104 + 54,
  })),
)
const paths = computed(() => {
  const positions = new Map(
    points.value.map((point) => [point.node.entity.id, point]),
  )
  const groups = new Map<string, number>()

  return props.edges.flatMap((edge) => {
    const [first, second] = [
      edge.data.source_entity_id,
      edge.data.target_entity_id,
    ].sort()
    const start = positions.get(first!)
    const end = positions.get(second!)
    if (!start || !end) return []
    const pair = `${first}:${second}`
    const index = groups.get(pair) ?? 0
    groups.set(pair, index + 1)

    const offset = Math.ceil(index / 2) * (index % 2 ? 18 : -18)
    const dx = end.x - start.x
    const dy = end.y - start.y
    const length = Math.hypot(dx, dy)
    const radius = 30 + index * 6
    const d = length
      ? `M ${start.x} ${start.y} Q ${(start.x + end.x) / 2 - (dy / length) * offset} ${(start.y + end.y) / 2 + (dx / length) * offset} ${end.x} ${end.y}`
      : `M ${start.x} ${start.y} c ${-radius} ${-radius * 1.5} ${radius} ${-radius * 1.5} 0 0`
    return [{ edge, d }]
  })
})

function shortName(name: string) {
  const characters = Array.from(name)
  return characters.length > 21 ? `${characters.slice(0, 20).join('')}…` : name
}
</script>

<template>
  <div class="diagram">
    <ul v-if="edges.length" class="legend" aria-label="Обозначения связей">
      <li v-for="(label, kind) in edgeLabels" :key="kind" :data-kind="kind">
        {{ label }}
      </li>
    </ul>
    <svg
      role="group"
      aria-label="Схема связей расследования"
      :width="186 * columns"
      :height="104 * Math.ceil(nodes.length / columns)"
    >
      <g
        v-for="{ edge, d } in paths"
        :key="edge.key"
        class="edge"
        :data-kind="edge.kind"
        :aria-label="`${edgeLabels[edge.kind]} · ${edgeTitle(edge.data, names)} · ${edgeTypeLabel(edge.data.type)}`"
        :aria-pressed="selected === edge.key"
        role="button"
        tabindex="0"
        @click="emit('edge', edge.key)"
        @keydown.enter.prevent="emit('edge', edge.key)"
        @keydown.space.prevent="emit('edge', edge.key)"
      >
        <title>
          {{ edgeLabels[edge.kind] }} · {{ edgeTitle(edge.data, names) }} ·
          {{ edgeTypeLabel(edge.data.type) }}
        </title>
        <path class="edge-hit" :d="d" />
        <path class="edge-line" :d="d" />
      </g>
      <g
        v-for="{ node, x, y } in points"
        :key="node.entity.id"
        class="node"
        :class="{
          root: node.root,
          selected: selected === `node:${node.entity.id}`,
        }"
        :aria-label="`Открыть карточку: ${node.entity.display_name}`"
        :transform="`translate(${x} ${y})`"
        role="button"
        tabindex="0"
        @click="emit('node', node.entity.id)"
        @keydown.enter.prevent="emit('node', node.entity.id)"
        @keydown.space.prevent="emit('node', node.entity.id)"
      >
        <title>{{ node.entity.display_name }}</title>
        <rect x="-78" y="-19" width="156" height="38" rx="8" />
        <text text-anchor="middle" dominant-baseline="central">
          {{ shortName(node.entity.display_name) }}
        </text>
      </g>
    </svg>
  </div>
</template>

<style scoped>
.diagram {
  overflow: auto;
  max-height: 65vh;
  background: #f5f8fc;
  border: 1px solid #d6deea;
  border-radius: 0.75rem;
}

.legend {
  display: flex;
  flex-wrap: wrap;
  gap: 0.5rem 1rem;
  padding: 0.75rem 1rem;
  margin: 0;
  list-style: none;
}

.legend li::before {
  display: inline-block;
  width: 1.25rem;
  margin-inline-end: 0.4rem;
  border-top: 2px solid currentColor;
  vertical-align: middle;
  content: '';
}

[data-kind='factual'] {
  color: #355a83;
}
[data-kind='derived'] {
  color: #7051a2;
}
[data-kind='hypothesis'] {
  color: #8d521e;
}
.legend [data-kind='derived']::before {
  border-top-style: dashed;
}
.legend [data-kind='hypothesis']::before {
  border-top-style: dotted;
}

.edge,
.node {
  cursor: pointer;
}
.edge path {
  fill: none;
}
.edge-hit {
  stroke: transparent;
  stroke-width: 14;
}
.edge-line {
  stroke: currentColor;
  stroke-width: 2.5;
  pointer-events: none;
}
.edge[data-kind='derived'] .edge-line {
  stroke-dasharray: 8 4;
}
.edge[data-kind='hypothesis'] .edge-line {
  stroke-dasharray: 2 4;
}
.edge:hover .edge-line,
.edge:focus .edge-line,
.edge[aria-pressed='true'] .edge-line {
  stroke-width: 5;
}
.node rect {
  fill: white;
  stroke: #71819a;
}
.node.root rect {
  stroke: #254c7a;
  stroke-width: 2;
}
.node:hover rect,
.node:focus rect,
.node.selected rect {
  fill: #e2edff;
  stroke: #254c7a;
  stroke-width: 3;
}
.node text {
  fill: #142a47;
  font-size: 12px;
}
</style>
