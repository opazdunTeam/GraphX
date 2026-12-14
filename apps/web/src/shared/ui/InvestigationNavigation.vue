<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'

import { isUuid } from '@/shared/api'

import { overviewQuery } from './overviewQuery'
import { useInvestigationCard } from './useInvestigationCard'

const props = defineProps<{
  id: string
  active: 'status' | 'reviews' | 'entity' | 'graph' | 'timeline'
  entityId?: string
  revision?: number
}>()
const route = useRoute()
const query = computed(() => ({
  ...route.query,
  open: undefined,
  timeline_card: undefined,
}))
const requestedCard = computed(() => {
  const id = route.query.timeline_card
  return props.active === 'timeline' && isUuid(id) ? id : undefined
})
const { history } = useRouter().options
function savedCard() {
  if (props.active === 'status' || props.active === 'reviews') return undefined
  const saved = history.state.resolvedEntityId
  return isUuid(saved) ? saved : undefined
}
const knownCard = computed(() => {
  if (props.active === 'timeline') return undefined
  return props.entityId ?? savedCard()
})
const root = useInvestigationCard(
  computed(() =>
    (props.active === 'reviews' && !knownCard.value) ||
    props.active === 'timeline'
      ? props.id
      : undefined,
  ),
  computed(() => props.revision),
  requestedCard,
)
const card = computed(() => knownCard.value ?? root.value)
const state = computed(() => {
  if (props.active === 'timeline') {
    return root.value ? { resolvedEntityId: root.value } : undefined
  }
  const resolvedEntityId =
    savedCard() ?? (props.active === 'entity' ? undefined : card.value)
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
    <RouterLink
      :class="{ current: active === 'timeline' }"
      :to="{
        name: 'investigation-timeline',
        params: { id },
        query: {
          ...query,
          timeline_card: active === 'entity' ? entityId : requestedCard,
        },
        state,
      }"
    >
      Временная шкала
    </RouterLink>
  </nav>
</template>
