import { ref, shallowRef, watch, type Ref } from 'vue'

import {
  ApiError,
  getInvestigationGraph,
  type InvestigationGraph,
} from '@/shared/api'

export function useInvestigationGraph(
  id: Readonly<Ref<string>>,
  derived: Readonly<Ref<boolean>>,
  hypotheses: Readonly<Ref<boolean>>,
) {
  const graph = shallowRef<InvestigationGraph>()
  const revision = ref(0)
  const loading = ref(false)
  const error = shallowRef<{ description: string; requestId?: string }>()
  let reload = () => {}

  watch(
    [id, derived, hypotheses],
    ([investigationId, includeDerived, includeHypotheses], _, onCleanup) => {
      if (
        graph.value?.investigation_id.toLowerCase() !==
        investigationId.toLowerCase()
      ) {
        graph.value = undefined
      }
      const lifetime = new AbortController()
      let timer: number | undefined
      let failures = 0
      let unchanged = 0
      let version: number | undefined
      error.value = undefined
      loading.value = false

      async function load() {
        if (lifetime.signal.aborted || loading.value) return
        window.clearTimeout(timer)
        loading.value = true
        try {
          const result = await getInvestigationGraph(
            investigationId,
            includeDerived,
            includeHypotheses,
            AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)]),
          )
          if (lifetime.signal.aborted) return
          unchanged = result.state_version === version ? unchanged + 1 : 0
          version = result.state_version
          graph.value = result
          revision.value++
          error.value = undefined
          failures = 0
        } catch (cause) {
          if (lifetime.signal.aborted) return
          const response = cause instanceof ApiError ? cause : undefined
          error.value = {
            description:
              response?.status === 404
                ? 'Расследование не найдено.'
                : 'Не удалось получить граф расследования.',
            requestId: response?.requestId,
          }
          failures++
        } finally {
          if (!lifetime.signal.aborted) {
            loading.value = false
            if (graph.value?.incomplete && !error.value) {
              const interval = document.hidden ? 15_000 : 5_000
              timer = window.setTimeout(
                load,
                Math.min(60_000, interval * 2 ** Math.min(unchanged, 4)),
              )
            } else if (graph.value && failures > 0) {
              timer = window.setTimeout(
                load,
                5_000 * 2 ** Math.min(failures, 3),
              )
            }
          }
        }
      }

      reload = load
      onCleanup(() => {
        lifetime.abort()
        window.clearTimeout(timer)
      })
      void load()
    },
    { immediate: true },
  )

  return { graph, revision, loading, error, reload: () => reload() }
}
