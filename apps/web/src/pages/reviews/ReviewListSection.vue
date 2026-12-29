<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'

import { isUuid, type ReviewPage } from '@/shared/api'
import { ErrorState, LoadingState } from '@/shared/ui'

import { useReviewList } from './useReviews'

const props = defineProps<{
  investigationId: string
  status: ReviewPage['items'][number]['status']
}>()
const route = useRoute()
const { history } = useRouter().options
const { page, loading, error, load } = useReviewList(
  computed(() => props.investigationId),
  props.status,
)
const investigationState = computed(() => {
  const resolvedEntityId = history.state.resolvedEntityId
  return isUuid(resolvedEntityId) ? { resolvedEntityId } : undefined
})

function recordName({
  display_name,
  external_id,
  id,
}: ReviewPage['items'][number]['source_record']) {
  return display_name || external_id || id
}
</script>

<template>
  <section class="review-section" :aria-labelledby="`reviews-${status}`">
    <h2 :id="`reviews-${status}`">
      {{ status === 'open' ? 'Ожидают решения' : 'Решение принято' }}
    </h2>
    <LoadingState v-if="loading && !page" label="Загружаем проверки…" />
    <ErrorState
      v-if="error"
      :description="error.description"
      :request-id="error.requestId"
      retryable
      @retry="load(!!page)"
    />
    <p v-if="page?.items.length === 0" class="review-section-empty">
      {{
        status === 'open'
          ? 'Нет проверок, ожидающих решения.'
          : 'Пока нет принятых решений.'
      }}
    </p>
    <ul v-if="page?.items.length" class="source-status-list">
      <li v-for="item in page.items" :key="item.id">
        <RouterLink
          class="panel review-card"
          :aria-labelledby="`review-title-${item.id}`"
          :to="{
            name: 'review-detail',
            params: { reviewId: item.id },
            query: route.query,
            state: investigationState,
          }"
        >
          <h3 :id="`review-title-${item.id}`">
            {{ recordName(item.source_record) }}
          </h3>
          <dl class="status-details">
            <div>
              <dt>Источник</dt>
              <dd class="technical-value">
                {{
                  item.source_record.source_code === 'icij'
                    ? 'ICIJ Offshore Leaks'
                    : item.source_record.source_code
                }}
              </dd>
            </div>
            <div>
              <dt>Кандидатов</dt>
              <dd>{{ item.candidate_count }}</dd>
            </div>
            <div>
              <dt>Состояние</dt>
              <dd>
                {{
                  item.status === 'open'
                    ? item.source_active === false
                      ? 'Архивная запись'
                      : 'Открыта'
                    : 'Решение принято'
                }}
              </dd>
            </div>
          </dl>
        </RouterLink>
      </li>
    </ul>
    <button
      v-if="page?.next_cursor && !error"
      class="secondary-action review-section-more"
      type="button"
      :disabled="loading"
      @click="load(true)"
    >
      {{ loading ? 'Загружаем…' : 'Показать ещё' }}
    </button>
  </section>
</template>

<style scoped>
.review-section {
  margin-block: 1.25rem;
}

.review-section > h2 {
  margin-bottom: 0.6rem;
}

.review-section-empty {
  color: var(--muted);
}

.review-section-more {
  margin-top: 0.75rem;
}

.review-card {
  display: block;
  color: var(--ink);
  text-decoration: none;
}

.review-card:is(:hover, :focus-visible) {
  border-color: var(--blue);
  background: var(--blue-soft);
}
</style>
