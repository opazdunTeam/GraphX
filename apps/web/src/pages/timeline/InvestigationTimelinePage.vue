<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'

import {
  EmptyState,
  ErrorState,
  InvestigationHeading,
  InvestigationNavigation,
  LoadingState,
} from '@/shared/ui'

import TimelineEntry from './TimelineEntry.vue'
import { useInvestigationTimeline } from './useInvestigationTimeline'

const route = useRoute()
const id = computed(() => String(route.params.id))
const { timeline, pending, error, refresh, loadMore, retry } =
  useInvestigationTimeline(id)
</script>

<template>
  <section class="investigation-page" aria-labelledby="page-title">
    <InvestigationHeading>
      <h1 id="page-title">Временная шкала</h1>
    </InvestigationHeading>
    <InvestigationNavigation
      :id="id"
      active="timeline"
      :revision="timeline?.state_version"
    />

    <LoadingState
      v-if="pending"
      :label="
        pending === 'more'
          ? 'Загружаем следующие записи…'
          : timeline
            ? 'Обновляем временную шкалу…'
            : 'Загружаем временную шкалу…'
      "
    />
    <ErrorState
      v-if="error"
      :title="error.title"
      :description="error.description"
      :request-id="error.requestId"
      :retryable="!pending"
      :retry-label="error.retryLabel"
      @retry="retry"
    />
    <template v-if="timeline">
      <div
        v-if="!error || error.retry === 'more'"
        class="state-actions timeline-actions"
      >
        <button
          class="secondary-action"
          type="button"
          :disabled="!!pending"
          @click="refresh"
        >
          Обновить шкалу
        </button>
      </div>
      <EmptyState
        v-if="!timeline.items.length"
        title="Временная шкала пока пуста"
        description="В расследовании пока нет событий, периодов действия и снимков."
      />
      <ol v-else class="timeline-entries" role="list">
        <TimelineEntry
          v-for="item in timeline.items"
          :key="item.key"
          :item="item"
        />
      </ol>
      <button
        v-if="timeline.next_cursor !== null && !error"
        class="secondary-action timeline-actions"
        type="button"
        :disabled="!!pending"
        @click="loadMore"
      >
        Загрузить ещё
      </button>
    </template>
  </section>
</template>

<style scoped>
.timeline-actions {
  margin-block: 0.8rem;
}
.timeline-entries {
  display: grid;
  gap: 0.75rem;
  margin: 0;
  padding: 0;
  list-style: none;
}
</style>
