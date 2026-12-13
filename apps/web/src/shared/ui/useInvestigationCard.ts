import { ref, watch, type Ref } from 'vue'

import { getInvestigationStatus } from '@/shared/api'

export function useInvestigationCard(
  investigation: Readonly<Ref<string | undefined>>,
) {
  const root = ref<string>()
  watch(
    investigation,
    async (id, _, onCleanup) => {
      root.value = undefined
      if (!id) return
      const lifetime = new AbortController()
      onCleanup(() => lifetime.abort())
      try {
        const { root_entity_id } = await getInvestigationStatus(
          id,
          AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)]),
        )
        if (!lifetime.signal.aborted) root.value = root_entity_id
      } catch {
        // The other sections remain available when the status cannot be read.
      }
    },
    { immediate: true },
  )
  return root
}
