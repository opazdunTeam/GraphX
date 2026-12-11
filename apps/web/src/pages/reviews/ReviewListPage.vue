<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute } from 'vue-router'

import type { ReviewPage } from '@/shared/api'
import { EmptyState, ErrorState, LoadingState } from '@/shared/ui'

import { useReviewList } from './useReviews'

const route = useRoute()
const id = computed(() => String(route.params.id))
const { page, loading, error, load } = useReviewList(id)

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
    <header class="page-heading status-heading">
      <h1 id="page-title">Проверки совпадений</h1>
      <RouterLink
        class="secondary-action"
        :to="{ name: 'investigation-status', params: { id } }"
      >
        К статусу расследования
      </RouterLink>
    </header>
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
      <li v-for="item in page.items" :key="item.id" class="panel source-status">
        <h2>
          <RouterLink
            :to="{ name: 'review-detail', params: { reviewId: item.id } }"
          >
            {{ recordName(item.source_record) }}
          </RouterLink>
        </h2>
        <dl class="status-details">
          <div>
            <dt>Источник</dt>
            <dd class="technical-value">
              {{ item.source_record.source_code }}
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
