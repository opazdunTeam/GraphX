import { ref, shallowRef, watch, type Ref } from 'vue'

import {
  ApiError,
  getInvestigationTimeline,
  type InvestigationTimeline,
} from '@/shared/api'

type Action = 'refresh' | 'more'

export function useInvestigationTimeline(id: Readonly<Ref<string>>) {
  const timeline = shallowRef<InvestigationTimeline>()
  const pending = ref<Action>()
  const error = shallowRef<{
    title: string
    description: string
    requestId?: string
    retryLabel?: string
    retry: Action
  }>()
  let load: (action: Action) => Promise<void>

  watch(
    id,
    (investigationId, _, onCleanup) => {
      const lifetime = new AbortController()
      onCleanup(() => lifetime.abort())
      timeline.value = undefined
      pending.value = undefined
      error.value = undefined

      load = async (action) => {
        if (lifetime.signal.aborted || pending.value) return
        const previous = timeline.value
        const cursor = action === 'more' ? previous?.next_cursor : null
        if (cursor === undefined || (action === 'more' && cursor === null))
          return

        pending.value = action
        error.value = undefined
        try {
          const page = await getInvestigationTimeline(
            investigationId,
            cursor,
            AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)]),
          )
          if (lifetime.signal.aborted) return
          if (action === 'more' && previous) {
            if (page.state_version !== previous.state_version) {
              error.value = {
                title: 'Временная шкала изменилась',
                description:
                  'Обновите шкалу перед загрузкой следующих записей.',
                retry: 'refresh',
                retryLabel: 'Обновить шкалу',
              }
              return
            }
            const existing = new Set(previous.items.map(({ key }) => key))
            timeline.value = {
              ...page,
              items: [
                ...previous.items,
                ...page.items.filter(({ key }) => !existing.has(key)),
              ],
            }
          } else {
            timeline.value = page
          }
        } catch (cause) {
          if (lifetime.signal.aborted) return
          const response = cause instanceof ApiError ? cause : undefined
          error.value = {
            title:
              action === 'more'
                ? 'Не удалось загрузить следующие записи'
                : previous
                  ? 'Не удалось обновить временную шкалу'
                  : 'Временная шкала недоступна',
            description:
              response?.status === 404
                ? 'Расследование не найдено.'
                : 'Не удалось получить данные временной шкалы.',
            requestId: response?.requestId,
            retry: action,
          }
        } finally {
          if (!lifetime.signal.aborted) pending.value = undefined
        }
      }

      void load('refresh')
    },
    { immediate: true },
  )

  return {
    timeline,
    pending,
    error,
    refresh: () => load('refresh'),
    loadMore: () => load('more'),
    retry: () => load(error.value?.retry ?? 'refresh'),
  }
}
