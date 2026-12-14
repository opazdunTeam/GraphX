import { ref, watch, type Ref } from 'vue'

import { getInvestigationStatus } from '@/shared/api'

export function useInvestigationCard(
  investigation: Readonly<Ref<string | undefined>>,
  revision?: Readonly<Ref<number | undefined>>,
  requestedCard?: Readonly<Ref<string | undefined>>,
) {
  const root = ref<string>()
  watch(
    [investigation, () => revision?.value, () => requestedCard?.value],
    async ([id, , requested], _, onCleanup) => {
      root.value = undefined
      if (!id) return
      const lifetime = new AbortController()
      onCleanup(() => lifetime.abort())
      try {
        const status = await getInvestigationStatus(
          id,
          AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)]),
          requested,
        )
        if (!lifetime.signal.aborted)
          root.value = status.member_entity_active
            ? requested
            : status.root_entity_id
      } catch {
        // The other sections remain available when the status cannot be read.
      }
    },
    { immediate: true },
  )
  return root
}
