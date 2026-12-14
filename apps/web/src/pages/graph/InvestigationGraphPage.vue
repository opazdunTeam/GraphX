<script setup lang="ts">
import { computed, nextTick, watch } from 'vue'
import {
  RouterLink,
  useRoute,
  useRouter,
  type LocationQueryRaw,
} from 'vue-router'

import { isUuid } from '@/shared/api'
import {
  EmptyState,
  ErrorState,
  InvestigationHeading,
  InvestigationNavigation,
  LoadingState,
  overviewQuery,
} from '@/shared/ui'

import GraphDiagram from './GraphDiagram.vue'
import GraphEdgeDetails from './GraphEdgeDetails.vue'
import { edgeLabels, edgeTitle, edgeTypeLabel, graphEdges } from './graphItems'
import { useInvestigationGraph } from './useInvestigationGraph'

const route = useRoute()
const router = useRouter()
const investigationId = computed(() => String(route.params.id))
const derived = computed(() => route.query.derived === '1')
const hypotheses = computed(() => route.query.hypotheses === '1')
const list = computed(() => route.query.view === 'list')
const selected = computed(() =>
  typeof route.query.selected === 'string' ? route.query.selected : '',
)
const { graph, revision, loading, error, reload } = useInvestigationGraph(
  investigationId,
  derived,
  hypotheses,
)
const edges = computed(() =>
  graph.value ? graphEdges(graph.value, derived.value, hypotheses.value) : [],
)
const names = computed(
  () =>
    new Map(
      graph.value?.nodes.map(({ entity }) => [entity.id, entity.display_name]),
    ),
)
const selectedEdge = computed(() =>
  edges.value.find((edge) => edge.key === selected.value),
)
const cardId = computed(() => {
  const nodeId = selected.value.startsWith('node:')
    ? selected.value.slice(5)
    : undefined
  if (nodeId && names.value.has(nodeId)) return nodeId
  if (isUuid(route.query.entity) && names.value.has(route.query.entity))
    return route.query.entity
  return (
    graph.value?.nodes.find((node) => node.root)?.entity.id ??
    (graph.value ? undefined : historyState()?.resolvedEntityId)
  )
})

function historyState() {
  const id = router.options.history.state.resolvedEntityId
  return isUuid(id) ? { resolvedEntityId: id } : undefined
}

function updateQuery(change: LocationQueryRaw) {
  return router.replace({
    name: 'investigation-graph',
    params: { id: investigationId.value },
    query: { ...route.query, ...change },
    state: historyState(),
  })
}

function cardLocation(id: string) {
  const node = graph.value?.nodes.find(({ entity }) => entity.id === id)
  return {
    name: 'entity-detail',
    params: { id: investigationId.value, entityId: id },
    query: route.query,
    state: {
      ...historyState(),
      graphNodeEvidence: node
        ? {
            investigationId: investigationId.value,
            entityId: id,
            claims: node.evidence,
          }
        : undefined,
    },
  }
}

async function openNode(id: string) {
  const origin = investigationId.value
  await updateQuery({ selected: `node:${id}`, entity: id })
  if (
    route.name === 'investigation-graph' &&
    investigationId.value === origin &&
    selected.value === `node:${id}`
  ) {
    await router.push(cardLocation(id))
  }
}

async function openEdge(key: string) {
  await updateQuery({ selected: key })
  await nextTick()
  document.getElementById('graph-edge-title')?.focus()
}

function toggleLayer(layer: 'derived' | 'hypotheses') {
  const active = layer === 'derived' ? derived.value : hypotheses.value
  const kind = layer === 'derived' ? 'derived' : 'hypothesis'
  void updateQuery({
    [layer]: active ? undefined : '1',
    selected:
      active && selected.value.startsWith(`${kind}:`)
        ? undefined
        : route.query.selected,
  })
}

watch(graph, (snapshot) => {
  if (route.name !== 'investigation-graph' || !snapshot) return
  const nodeExists = snapshot.nodes.some(
    ({ entity }) => selected.value === `node:${entity.id}`,
  )
  const selectionRemoved = selected.value && !nodeExists && !selectedEdge.value
  const cardRemoved =
    typeof route.query.entity === 'string' &&
    !names.value.has(route.query.entity)
  if (selectionRemoved || cardRemoved) {
    void updateQuery({
      selected: selectionRemoved ? undefined : route.query.selected,
      entity: cardRemoved ? undefined : route.query.entity,
    })
  }
})
</script>

<template>
  <section class="investigation-page graph-page" aria-labelledby="page-title">
    <InvestigationHeading>
      <h1 id="page-title">Граф расследования</h1>
      <p v-if="graph?.nodes.find((item) => item.root)">
        {{ graph.nodes.find((item) => item.root)?.entity.display_name }}
      </p>
    </InvestigationHeading>
    <InvestigationNavigation :id="investigationId" active="graph">
      <template #card>
        <RouterLink v-if="cardId" :to="cardLocation(cardId)">
          Карточка
        </RouterLink>
        <span v-else class="unavailable">Карточка</span>
      </template>
    </InvestigationNavigation>

    <div class="state-actions graph-actions">
      <div role="group" aria-label="Представление графа">
        <button
          class="secondary-action"
          type="button"
          :aria-pressed="!list"
          @click="updateQuery({ view: undefined })"
        >
          Схема
        </button>
        <button
          class="secondary-action"
          type="button"
          :aria-pressed="list"
          @click="updateQuery({ view: 'list' })"
        >
          Список
        </button>
      </div>
      <details v-if="graph?.factual_edges.length" class="graph-layers">
        <summary>Слои графа</summary>
        <div role="group" aria-label="Аналитические связи">
          <label>
            <input
              type="checkbox"
              :checked="derived"
              @change="toggleLayer('derived')"
            />
            Вычисленные связи
          </label>
          <label>
            <input
              type="checkbox"
              :checked="hypotheses"
              @change="toggleLayer('hypotheses')"
            />
            Гипотезы
          </label>
        </div>
      </details>
      <button
        v-if="graph && !error"
        class="secondary-action"
        type="button"
        :disabled="loading"
        @click="reload"
      >
        Обновить граф
      </button>
    </div>

    <LoadingState
      v-if="loading && !graph && !error"
      label="Загружаем граф расследования…"
    />
    <ErrorState
      v-if="error"
      :title="graph ? 'Не удалось обновить граф' : 'Граф недоступен'"
      :description="error.description"
      :request-id="error.requestId"
      :retryable="!loading"
      @retry="reload"
    />
    <template v-if="graph">
      <div
        v-if="graph.incomplete || graph.unavailable_sources.length"
        class="panel graph-notice"
        role="status"
      >
        <p v-if="graph.incomplete">
          Часть карточек и связей может отсутствовать.
        </p>
        <p v-if="graph.unavailable_sources.length">
          Недоступные источники: {{ graph.unavailable_sources.join(', ') }}
        </p>
      </div>
      <EmptyState
        v-if="!graph.nodes.length"
        title="В графе пока нет карточек"
        :description="
          graph.incomplete
            ? 'Откройте обзор, чтобы проверить ход поиска и действия, которые помогут продолжить.'
            : 'В этом расследовании нет карточек для графа.'
        "
      >
        <template #actions>
          <RouterLink
            class="secondary-action"
            :to="{
              name: 'investigation-status',
              params: { id: investigationId },
              query: overviewQuery(route.query),
              state: historyState(),
            }"
          >
            Открыть обзор
          </RouterLink>
        </template>
      </EmptyState>
      <template v-else>
        <section
          v-if="
            graph.nodes.length === 1 && !edges.length && !list && graph.nodes[0]
          "
          class="panel single-node"
        >
          <div>
            <h2>{{ graph.nodes[0].entity.display_name }}</h2>
            <p>В текущем графе нет связей.</p>
          </div>
          <button
            class="primary-action"
            type="button"
            @click="openNode(graph.nodes[0].entity.id)"
          >
            Открыть карточку
          </button>
        </section>
        <template v-else>
          <EmptyState v-if="!edges.length" title="В текущем графе нет связей" />
          <GraphEdgeDetails
            v-if="selectedEdge"
            :key="selectedEdge.key"
            :edge="selectedEdge"
            :names="names"
            :factual-edges="graph.factual_edges"
            :revision="revision"
            @fact="openEdge(`factual:${$event}`)"
          />
          <GraphDiagram
            v-if="!list"
            :nodes="graph.nodes"
            :edges="edges"
            :names="names"
            :selected="selected"
            @node="openNode"
            @edge="openEdge"
          />
          <div v-else class="graph-lists">
            <section class="panel" aria-labelledby="graph-nodes">
              <h2 id="graph-nodes">Карточки</h2>
              <ul>
                <li v-for="{ entity, root } in graph.nodes" :key="entity.id">
                  <button
                    class="secondary-action"
                    type="button"
                    :aria-current="selected === `node:${entity.id}`"
                    @click="openNode(entity.id)"
                  >
                    {{ entity.display_name }} ·
                    {{ entity.type === 'person' ? 'Человек' : 'Организация'
                    }}{{ root ? ' · Субъект расследования' : '' }}
                  </button>
                </li>
              </ul>
            </section>
            <section
              v-if="edges.length"
              class="panel"
              aria-labelledby="graph-edges"
            >
              <h2 id="graph-edges">Связи</h2>
              <ul>
                <li v-for="edge in edges" :key="edge.key">
                  <button
                    class="secondary-action"
                    type="button"
                    :aria-pressed="selected === edge.key"
                    @click="openEdge(edge.key)"
                  >
                    {{ edgeLabels[edge.kind] }} ·
                    {{ edgeTitle(edge.data, names) }} ·
                    {{ edgeTypeLabel(edge.data.type) }}
                  </button>
                </li>
              </ul>
            </section>
          </div>
        </template>
      </template>
    </template>
  </section>
</template>

<style scoped>
.graph-actions,
.graph-notice {
  margin-block: 0.8rem;
}
.graph-actions > div {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.6rem;
}
.graph-actions {
  align-items: flex-start;
}
.graph-layers {
  padding: 0.55rem 0.75rem;
  border: 1px solid var(--line);
  border-radius: var(--radius-sm);
  background: white;
}
.graph-layers summary {
  cursor: pointer;
}
.graph-layers label {
  display: block;
  margin-top: 0.5rem;
}
.single-node {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 1rem;
}
.single-node h2 {
  overflow-wrap: anywhere;
}
.graph-actions label {
  cursor: pointer;
}
.graph-lists {
  display: grid;
  gap: 0.8rem;
}
.graph-lists ul {
  display: grid;
  gap: 0.5rem;
  padding-inline-start: 1.25rem;
}
.graph-lists button {
  text-align: start;
  overflow-wrap: anywhere;
}
.graph-page button[aria-pressed='true'],
.graph-page button[aria-current='true'] {
  border-color: #315f96;
  background-color: #e2edff;
}
.graph-page :deep(.edge-details) {
  margin-block: 0.8rem;
}
</style>
