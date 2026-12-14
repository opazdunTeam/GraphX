import { ref, shallowRef, watch, type Ref } from 'vue'

import {
  ApiError,
  getEntity,
  getInvestigationGraph,
  type EntityDetails,
  type InvestigationGraph,
} from '@/shared/api'

export function useEntity(
  id: Readonly<Ref<string>>,
  graphInvestigation: Readonly<Ref<string | undefined>>,
) {
  const entity = shallowRef<EntityDetails>()
  const graphEvidence = shallowRef<
    InvestigationGraph['nodes'][number]['evidence']
  >([])
  const loading = ref(false)
  const retry = ref(0)
  const error = shallowRef<{ description: string; requestId?: string }>()

  watch(
    [id, graphInvestigation, retry],
    async ([entityId, investigationId], _, onCleanup) => {
      const lifetime = new AbortController()
      onCleanup(() => lifetime.abort())
      entity.value = undefined
      graphEvidence.value = []
      error.value = undefined
      loading.value = true
      try {
        const signal = AbortSignal.any([
          lifetime.signal,
          AbortSignal.timeout(15_000),
        ])
        const details = await getEntity(entityId, signal)
        if (lifetime.signal.aborted) return
        entity.value = details
        if (investigationId) {
          const graph = await getInvestigationGraph(
            investigationId,
            false,
            false,
            signal,
          ).catch(() => undefined)
          if (!lifetime.signal.aborted) {
            graphEvidence.value =
              graph?.nodes.find(({ entity }) => entity.id === details.id)
                ?.evidence ?? []
          }
        }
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
    graphEvidence,
    error,
    loading,
    reload: () => {
      retry.value++
    },
  }
}
