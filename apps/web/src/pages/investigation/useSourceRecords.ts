import { computed, ref, shallowRef, watch } from 'vue'

import {
  ApiError,
  listInvestigationSourceRecords,
  type InvestigationSourceRecordPage,
} from '@/shared/api'

export function useSourceRecords(
  investigationId: () => string,
  sourceCode: () => string,
  revision: () => string,
) {
  const expanded = ref(false)
  const page = shallowRef<InvestigationSourceRecordPage>()
  const loading = ref(false)
  const error = shallowRef<{ requestId?: string; append: boolean }>()
  const revisionAtLoad = ref('')
  const loadedPages = ref(0)
  const hasUpdates = computed(
    () => !!page.value && revisionAtLoad.value !== revision(),
  )
  let load: ((append?: boolean) => Promise<void>) | undefined

  watch(
    [investigationId, sourceCode, expanded],
    ([id, code, open], _, onCleanup) => {
      const lifetime = new AbortController()
      onCleanup(() => lifetime.abort())
      page.value = undefined
      loadedPages.value = 0
      loading.value = false
      error.value = undefined
      load = undefined
      if (!open) return

      load = async (append = false) => {
        if (lifetime.signal.aborted || loading.value) return
        const previous = append ? page.value : undefined
        if (append && !previous?.next_cursor) return
        loading.value = true
        error.value = undefined
        const requestRevision = revision()
        try {
          const next = await listInvestigationSourceRecords(
            id,
            code,
            AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)]),
            previous?.next_cursor ?? undefined,
          )
          if (lifetime.signal.aborted) return
          page.value = {
            items: [...(previous?.items ?? []), ...next.items],
            next_cursor: next.next_cursor,
          }
          if (!append) revisionAtLoad.value = requestRevision
          loadedPages.value = append ? loadedPages.value + 1 : 1
        } catch (cause) {
          if (!lifetime.signal.aborted) {
            error.value = {
              append,
              requestId:
                cause instanceof ApiError ? cause.requestId : undefined,
            }
          }
        } finally {
          if (!lifetime.signal.aborted) loading.value = false
        }
      }

      void load()
    },
  )

  watch([hasUpdates, loading], ([changed, busy]) => {
    if (
      changed &&
      !busy &&
      !error.value &&
      loadedPages.value === 1 &&
      !page.value?.next_cursor
    ) {
      void load?.()
    }
  })

  return {
    expanded,
    page,
    loading,
    error,
    hasUpdates,
    load: (append = false) => load?.(append),
  }
}
