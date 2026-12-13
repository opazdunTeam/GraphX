<script setup lang="ts">
import { computed, onScopeDispose, ref, shallowRef, watch } from 'vue'

import {
  ApiError,
  getRelationship,
  type RelationshipDetails,
} from '@/shared/api'
import { ErrorState, EvidenceView, LoadingState } from '@/shared/ui'

import {
  edgeLabels,
  edgeTitle,
  edgeTypeLabel,
  type GraphEdge,
} from './graphItems'

const props = defineProps<{
  edge: GraphEdge
  names: ReadonlyMap<string, string>
  revision: number
}>()
const details = shallowRef<RelationshipDetails>()
const loading = ref(false)
const error = shallowRef<{ description: string; requestId?: string }>()
const factual = computed(() =>
  props.edge.kind === 'factual' ? props.edge.data : undefined,
)
const evidence = computed(
  () => details.value?.evidence ?? props.edge.data.evidence,
)
const lifetime = new AbortController()
onScopeDispose(() => lifetime.abort())
let failedCursor: string | undefined
let refreshPending = false

async function load(cursor?: string) {
  const id = factual.value?.relationship_id
  if (!id || lifetime.signal.aborted) return
  if (loading.value) {
    if (!cursor) refreshPending = true
    return
  }
  loading.value = true
  error.value = undefined
  try {
    const signal = AbortSignal.any([
      lifetime.signal,
      AbortSignal.timeout(15_000),
    ])
    const previous = details.value?.evidence ?? []
    const through = cursor ? undefined : previous.at(-1)?.claim_id.toLowerCase()
    const claims = new Map(
      (cursor ? previous : []).map((item) => [item.claim_id, item]),
    )
    let page = await getRelationship(id, signal, cursor)
    for (const item of page.evidence) claims.set(item.claim_id, item)
    // Rebuild the loaded prefix by UUID, even if insertions moved its end to a later page.
    while (
      through &&
      page.next_cursor &&
      page.next_cursor.toLowerCase() < through
    ) {
      page = await getRelationship(id, signal, page.next_cursor)
      for (const item of page.evidence) claims.set(item.claim_id, item)
    }
    if (lifetime.signal.aborted) return
    details.value = { ...page, evidence: [...claims.values()] }
  } catch (cause) {
    if (lifetime.signal.aborted) return
    const response = cause instanceof ApiError ? cause : undefined
    failedCursor = cursor
    error.value = {
      description:
        response?.status === 404
          ? 'Актуальные детали связи недоступны.'
          : 'Не удалось загрузить подтверждения связи.',
      requestId: response?.requestId,
    }
  } finally {
    if (!lifetime.signal.aborted) {
      loading.value = false
      if (refreshPending) {
        refreshPending = false
        void load()
      }
    }
  }
}

watch(
  () => props.revision,
  () => void load(),
  { immediate: true },
)
</script>

<template>
  <section class="panel edge-details" aria-labelledby="graph-edge-title">
    <h2 id="graph-edge-title" tabindex="-1">
      {{ edgeLabels[edge.kind] }} · {{ edgeTitle(edge.data, names) }}
    </h2>
    <p>{{ edgeTypeLabel(edge.data.type) }}</p>
    <template v-if="factual">
      <dl class="status-details">
        <div v-if="(details ?? factual).source_role">
          <dt>Роль первой стороны</dt>
          <dd>{{ (details ?? factual).source_role }}</dd>
        </div>
        <div v-if="(details ?? factual).target_role">
          <dt>Роль второй стороны</dt>
          <dd>{{ (details ?? factual).target_role }}</dd>
        </div>
        <div v-if="(details ?? factual).share_exact !== null">
          <dt>Доля</dt>
          <dd>{{ (details ?? factual).share_exact }} %</dd>
        </div>
      </dl>
    </template>
    <template v-if="edge.kind !== 'factual'">
      <p>{{ edge.data.explanation }}</p>
      <p>
        Правило {{ edge.data.rule_code }} · версия {{ edge.data.rule_version }}
      </p>
    </template>
    <ul v-if="edge.kind === 'hypothesis'">
      <li v-for="limitation in edge.data.limitations" :key="limitation">
        {{ limitation }}
      </li>
    </ul>
    <h3>Доказательства</h3>
    <ul class="claims">
      <li v-for="claim in evidence" :key="claim.claim_id">
        <p>{{ claim.source_code }}</p>
        <p v-if="claim.excerpt">{{ claim.excerpt }}</p>
        <EvidenceView
          :claim-id="claim.claim_id"
          :evidence-url="claim.evidence_url"
        />
      </li>
    </ul>
    <LoadingState v-if="loading" label="Загружаем подтверждения связи…" />
    <ErrorState
      v-if="error"
      :description="error.description"
      :request-id="error.requestId"
      retryable
      @retry="load(failedCursor)"
    />
    <button
      v-if="details?.next_cursor && !error"
      class="secondary-action"
      type="button"
      :disabled="loading"
      @click="load(details.next_cursor)"
    >
      Ещё доказательства
    </button>
  </section>
</template>

<style scoped>
.edge-details {
  overflow-wrap: anywhere;
}
.claims {
  display: grid;
  gap: 0.75rem;
  padding-inline-start: 1.25rem;
}
</style>
