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
  targetRecord: () => string | undefined,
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

      let refreshQueued = false
      load = async (append = false) => {
        if (lifetime.signal.aborted) return
        if (loading.value) {
          if (!append) refreshQueued = true
          return
        }
        const previous = append ? page.value : undefined
        if (append && !previous?.next_cursor) return
        loading.value = true
        error.value = undefined
        const requestRevision = revision()
        const pageCount = append ? 1 : Math.max(loadedPages.value, 1)
        const target = append ? undefined : targetRecord()?.toLowerCase()
        const items = [...(previous?.items ?? [])]
        const signal = AbortSignal.any([
          lifetime.signal,
          AbortSignal.timeout(15_000),
        ])
        let cursor = previous?.next_cursor ?? undefined
        let fetched = 0
        try {
          do {
            const next = await listInvestigationSourceRecords(
              id,
              code,
              signal,
              cursor,
            )
            items.push(...next.items)
            cursor = next.next_cursor ?? undefined
            fetched++
          } while (
            cursor &&
            (fetched < pageCount || (target && cursor.toLowerCase() < target))
          )
          if (lifetime.signal.aborted) return
          page.value = { items, next_cursor: cursor ?? null }
          if (!append) revisionAtLoad.value = requestRevision
          loadedPages.value = append ? loadedPages.value + fetched : fetched
        } catch (cause) {
          if (!lifetime.signal.aborted) {
            error.value = {
              append,
              requestId:
                cause instanceof ApiError ? cause.requestId : undefined,
            }
          }
        } finally {
          if (!lifetime.signal.aborted) {
            loading.value = false
            if (refreshQueued) {
              refreshQueued = false
              void load?.()
            }
          }
        }
      }

      void load()
    },
    { immediate: true },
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
