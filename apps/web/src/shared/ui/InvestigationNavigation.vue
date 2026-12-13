<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'

import { isUuid } from '@/shared/api'

import { overviewQuery } from './overviewQuery'
import { useInvestigationCard } from './useInvestigationCard'

const props = defineProps<{
  id: string
  active: 'status' | 'reviews' | 'entity' | 'graph'
  entityId?: string
}>()
const route = useRoute()
const query = computed(() => ({ ...route.query, open: undefined }))
const { history } = useRouter().options
const knownCard = computed(() => {
  const saved = history.state.resolvedEntityId
  return props.entityId ?? (isUuid(saved) ? saved : undefined)
})
const root = useInvestigationCard(
  computed(() =>
    props.active === 'reviews' && !knownCard.value ? props.id : undefined,
  ),
)
const card = computed(() => knownCard.value ?? root.value)
const state = computed(() => {
  const saved = history.state.resolvedEntityId
  const resolvedEntityId = isUuid(saved)
    ? saved
    : props.active === 'entity'
      ? undefined
      : card.value
  return resolvedEntityId ? { resolvedEntityId } : undefined
})
</script>

<template>
  <nav class="investigation-nav" aria-label="Разделы расследования">
    <RouterLink
      :class="{ current: active === 'status' }"
      :to="{
        name: 'investigation-status',
        params: { id },
        query: overviewQuery(route.query),
        state,
      }"
    >
      Обзор
    </RouterLink>
    <RouterLink
      :class="{ current: active === 'reviews' }"
      :aria-current="active === 'reviews' ? 'page' : undefined"
      :to="{
        name: 'investigation-reviews',
        params: { id },
        query,
        state,
      }"
    >
      Проверки
    </RouterLink>
    <slot name="card">
      <RouterLink
        v-if="card"
        :class="{ current: active === 'entity' }"
        :to="{
          name: 'entity-detail',
          params: { id, entityId: card },
          query,
          state,
        }"
      >
        Карточка
      </RouterLink>
      <span v-else class="unavailable" aria-disabled="true">Карточка</span>
    </slot>
    <slot name="graph">
      <RouterLink
        :class="{ current: active === 'graph' }"
        :to="{
          name: 'investigation-graph',
          params: { id },
          query,
          state,
        }"
      >
        Граф
      </RouterLink>
    </slot>
  </nav>
</template>
