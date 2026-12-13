<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'

import { isUuid, type ReviewPage } from '@/shared/api'
import {
  EmptyState,
  ErrorState,
  InvestigationHeading,
  InvestigationNavigation,
  LoadingState,
} from '@/shared/ui'

import { useReviewList } from './useReviews'

const route = useRoute()
const { history } = useRouter().options
const id = computed(() => String(route.params.id))
const { page, loading, error, load } = useReviewList(id)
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
  <section class="investigation-page" aria-labelledby="page-title">
    <InvestigationHeading>
      <h1 id="page-title">Проверки совпадений</h1>
    </InvestigationHeading>
    <InvestigationNavigation :id="id" active="reviews" />
    <LoadingState v-if="loading && !page" label="Загружаем проверки…" />
    <ErrorState
      v-if="error"
      :description="error.description"
      :request-id="error.requestId"
      retryable
      @retry="load(!!page)"
    />
    <EmptyState v-if="page?.items.length === 0" title="Проверок пока нет" />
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
          <h2 :id="`review-title-${item.id}`">
            {{ recordName(item.source_record) }}
          </h2>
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
                {{ item.status === 'open' ? 'Открыта' : 'Решение принято' }}
              </dd>
            </div>
          </dl>
        </RouterLink>
      </li>
    </ul>
    <button
      v-if="page?.next_cursor && !error"
      class="secondary-action"
      type="button"
      :disabled="loading"
      @click="load(true)"
    >
      {{ loading ? 'Загружаем…' : 'Показать ещё' }}
    </button>
  </section>
</template>

<style scoped>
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
