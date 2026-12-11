import { ref, shallowRef, watch, type Ref } from 'vue'

import { ApiError, getEntity, type EntityDetails } from '@/shared/api'

export function useEntity(id: Readonly<Ref<string>>) {
  const entity = shallowRef<EntityDetails>()
  const loading = ref(false)
  const retry = ref(0)
  const error = shallowRef<{ description: string; requestId?: string }>()

  watch(
    [id, retry],
    async ([entityId], _, onCleanup) => {
      const lifetime = new AbortController()
      onCleanup(() => lifetime.abort())
      entity.value = undefined
      error.value = undefined
      loading.value = true
      try {
        const details = await getEntity(
          entityId,
          AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)]),
        )
        if (!lifetime.signal.aborted) entity.value = details
      } catch (cause) {
        if (lifetime.signal.aborted) return
        const response = cause instanceof ApiError ? cause : undefined
        error.value = {
          description:
            response?.status === 404
              ? 'Сущность не найдена.'
              : 'Не удалось загрузить карточку сущности.',
          requestId: response?.requestId,
        }
      } finally {
        if (!lifetime.signal.aborted) loading.value = false
      }
    },
    { immediate: true },
  )

  return {
    entity,
    error,
    loading,
    reload: () => {
      retry.value++
    },
  }
}
