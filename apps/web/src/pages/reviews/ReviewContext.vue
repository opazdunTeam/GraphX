<script setup lang="ts">
import { computed, onScopeDispose, ref, shallowRef } from 'vue'

import {
  listReviewHistory,
  listReviewRelatedEvidence,
  type MatchReview,
} from '@/shared/api'
import { ErrorState, EvidenceView } from '@/shared/ui'

const { review } = defineProps<{ review: MatchReview }>()
const lifetime = new AbortController()
onScopeDispose(() => lifetime.abort())

function usePage<Cursor, Page>(
  read: (id: string, cursor: Cursor, signal: AbortSignal) => Promise<Page>,
) {
  const page = shallowRef<Page>()
  const currentCursor = shallowRef<Cursor>()
  const loading = ref(false)
  const failed = ref(false)
  let lastCursor: Cursor

  async function load(cursor: Cursor) {
    if (loading.value || lifetime.signal.aborted) return
    lastCursor = cursor
    loading.value = true
    failed.value = false
    try {
      const result = await read(
        review.id,
        cursor,
        AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)]),
      )
      if (!lifetime.signal.aborted) {
        page.value = result
        currentCursor.value = cursor
      }
    } catch {
      if (!lifetime.signal.aborted) failed.value = true
    } finally {
      if (!lifetime.signal.aborted) loading.value = false
    }
  }

  function reset() {
    if (loading.value) return
    page.value = undefined
    failed.value = false
  }

  return {
    page,
    currentCursor,
    loading,
    failed,
    load,
    reset,
    retry: () => load(lastCursor),
  }
}

const {
  page: history,
  loading: loadingHistory,
  failed: historyFailed,
  load: loadHistory,
  reset: resetHistory,
  retry: retryHistory,
} = usePage(listReviewHistory)
const {
  page: related,
  currentCursor: relatedCursor,
  loading: loadingRelated,
  failed: relatedFailed,
  load: loadRelated,
  retry: retryRelated,
} = usePage(listReviewRelatedEvidence)

const historyEntries = computed(() =>
  history.value ? [...history.value.items].reverse() : review.decision_history,
)
const olderCursor = computed(() =>
  history.value ? history.value.next_cursor : review.decision_history_cursor,
)
const decisionLabels = {
  select_candidate: 'Выбран кандидат',
  none_of_above: 'Создана карточка',
  revert: 'Решение отменено',
}
const relatedClaimLabels: Readonly<Record<string, string>> = {
  organization_role: 'Роль в организации',
  role_appointment: 'Назначение на должность',
  role_termination: 'Прекращение полномочий',
}
</script>

<template>
  <details
    v-if="review.decision_history?.length"
    class="panel review-context decision-history"
  >
    <summary>История решений</summary>
    <ol>
      <li v-for="entry in historyEntries" :key="entry.id">
        {{ decisionLabels[entry.decision] }}
        <span v-if="entry.reason" class="decision-reason">{{
          entry.reason
        }}</span>
      </li>
    </ol>
    <ErrorState
      v-if="historyFailed"
      description="Не удалось загрузить страницу истории решений."
      retryable
      @retry="retryHistory"
    />
    <div v-if="olderCursor || history" class="form-actions-row">
      <button
        v-if="olderCursor"
        type="button"
        class="secondary-action"
        :disabled="loadingHistory"
        @click="loadHistory(olderCursor)"
      >
        {{ loadingHistory ? 'Загружаем…' : 'Более ранние решения' }}
      </button>
      <button
        v-if="history"
        type="button"
        class="secondary-action"
        :disabled="loadingHistory"
        @click="resetHistory"
      >
        К последним решениям
      </button>
    </div>
  </details>
  <section
    v-if="review.has_related_evidence"
    class="panel review-context"
    aria-labelledby="related-evidence-title"
  >
    <h2 id="related-evidence-title">Связи и события исходной записи</h2>
    <ul v-if="related?.items.length">
      <li v-for="claim in related.items" :key="claim.claim_id">
        {{ relatedClaimLabels[claim.predicate] ?? claim.predicate }}
        <EvidenceView
          :claim-id="claim.claim_id"
          :evidence-url="claim.evidence_url"
        />
      </li>
    </ul>
    <ErrorState
      v-if="relatedFailed"
      description="Не удалось загрузить ссылки на исходные доказательства."
      retryable
      @retry="retryRelated"
    />
    <div
      v-if="!related || related.next_cursor || relatedCursor"
      class="form-actions-row"
    >
      <button
        v-if="!related || related.next_cursor"
        type="button"
        class="secondary-action"
        :disabled="loadingRelated"
        @click="loadRelated(related?.next_cursor ?? null)"
      >
        {{
          loadingRelated
            ? 'Загружаем…'
            : related
              ? 'Следующие утверждения'
              : 'Показать доказательства'
        }}
      </button>
      <button
        v-if="relatedCursor"
        type="button"
        class="secondary-action"
        :disabled="loadingRelated"
        @click="loadRelated(null)"
      >
        К первым утверждениям
      </button>
    </div>
  </section>
</template>

<style scoped>
.review-context {
  margin-bottom: 1rem;
}

.decision-reason {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
</style>
