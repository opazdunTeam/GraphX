import { ref, shallowRef, watch, type Ref } from 'vue'

import {
  ApiError,
  createUuid,
  decideReview,
  getReview,
  listReviews,
  revertReviewDecision,
  type MatchReview,
  type RevertReviewDecisionRequest,
  type ReviewDecisionRequest,
  type ReviewPage,
} from '@/shared/api'

function requestSignal(lifetime: AbortController) {
  return AbortSignal.any([lifetime.signal, AbortSignal.timeout(15_000)])
}

function requestError(cause: unknown, fallback: string) {
  const error = cause instanceof ApiError ? cause : undefined
  return {
    description:
      error?.status === 404 ? 'Запрошенные данные не найдены.' : fallback,
    requestId: error?.requestId,
  }
}

export function useReviewList(
  id: Readonly<Ref<string>>,
  status: ReviewPage['items'][number]['status'],
) {
  const page = shallowRef<ReviewPage>()
  const loading = ref(false)
  const error = shallowRef<ReturnType<typeof requestError>>()
  let load: ((append?: boolean) => Promise<void>) | undefined

  watch(
    id,
    (investigationId, _, onCleanup) => {
      const lifetime = new AbortController()
      onCleanup(() => lifetime.abort())
      page.value = undefined
      loading.value = false

      load = async (append = false) => {
        if (lifetime.signal.aborted || loading.value) return
        const previous = append ? page.value : undefined
        const cursor = previous?.next_cursor ?? null
        if (append && cursor === null) return
        error.value = undefined
        loading.value = true
        try {
          const next = await listReviews(
            investigationId,
            status,
            cursor,
            requestSignal(lifetime),
          )
          if (lifetime.signal.aborted) return
          page.value = {
            items: [...(previous?.items ?? []), ...next.items],
            next_cursor: next.next_cursor,
          }
        } catch (cause) {
          if (!lifetime.signal.aborted) {
            error.value = requestError(
              cause,
              'Не удалось загрузить список проверок.',
            )
          }
        } finally {
          if (!lifetime.signal.aborted) loading.value = false
        }
      }

      void load()
    },
    { immediate: true },
  )

  return { page, loading, error, load: (append = false) => load?.(append) }
}

export function useReviewDetail(id: Readonly<Ref<string>>) {
  const review = shallowRef<MatchReview>()
  const loading = ref(false)
  const submitting = ref(false)
  const needsReload = ref(false)
  const investigationClosed = ref(false)
  const selection = ref<string>()
  const loadError = shallowRef<ReturnType<typeof requestError>>()
  const submitError = shallowRef<
    ReturnType<typeof requestError> & { title: string }
  >()
  let load = () => {}
  let submit: (
    reason?: string,
  ) => Promise<MatchReview | undefined> = async () => undefined

  watch(
    id,
    (reviewId, _, onCleanup) => {
      const lifetime = new AbortController()
      const keys = new Map<string, string>()
      onCleanup(() => lifetime.abort())
      review.value = undefined
      selection.value = undefined
      submitError.value = undefined
      needsReload.value = true
      investigationClosed.value = false
      loading.value = false
      submitting.value = false

      load = async () => {
        if (lifetime.signal.aborted || loading.value) return
        loadError.value = undefined
        loading.value = true
        try {
          const current = await getReview(reviewId, requestSignal(lifetime))
          if (lifetime.signal.aborted) return
          if (review.value?.lock_version !== current.lock_version) keys.clear()
          review.value = current
          needsReload.value = false
        } catch (cause) {
          if (!lifetime.signal.aborted) {
            loadError.value = requestError(
              cause,
              'Не удалось загрузить проверку.',
            )
          }
        } finally {
          if (!lifetime.signal.aborted) loading.value = false
        }
      }

      submit = async (reason) => {
        const reverting = reason !== undefined
        const current = review.value
        if (
          lifetime.signal.aborted ||
          submitting.value ||
          needsReload.value ||
          !current ||
          current.status !== (reverting ? 'decided' : 'open') ||
          (!reverting &&
            (investigationClosed.value ||
              current.investigation_running === false ||
              current.source_active === false))
        )
          return
        const chosen = selection.value
        const version = current.lock_version
        if (!Number.isSafeInteger(version)) return
        const base = { expected_version: version, reason: null }
        let body: ReviewDecisionRequest | RevertReviewDecisionRequest
        if (reverting) {
          if (
            !/[^\p{White_Space}]/u.test(reason) ||
            Array.from(reason).length > 2000
          )
            return
          body = { expected_version: version, reason }
        } else if (chosen === 'none_of_above') {
          body = { ...base, decision: 'none_of_above', candidate_id: null }
        } else if (
          chosen &&
          current.candidates.some(
            ({ id, entity }) =>
              id === chosen &&
              entity.type ===
                (current.source_record.confirmed_officer_type ??
                  current.source_record.record_type),
          )
        ) {
          body = { ...base, decision: 'select_candidate', candidate_id: chosen }
        } else {
          return
        }
        const fingerprint = JSON.stringify(body)
        submitting.value = true
        submitError.value = undefined
        try {
          const key = keys.get(fingerprint) ?? createUuid()
          keys.set(fingerprint, key)
          const signal = requestSignal(lifetime)
          const result =
            'decision' in body
              ? (await decideReview(current, body, key, signal)).review
              : await revertReviewDecision(current, body, key, signal)
          if (lifetime.signal.aborted) return
          keys.clear()
          review.value = result
          selection.value = undefined
          return result
        } catch (cause) {
          if (lifetime.signal.aborted) return
          const title = reverting
            ? 'Не удалось отменить решение'
            : 'Не удалось сохранить решение'
          if (
            cause instanceof ApiError &&
            ((cause.status === 409 &&
              cause.code !== 'IDEMPOTENCY_IN_PROGRESS') ||
              cause.code === 'INVALID_DECISION')
          ) {
            if (cause.code === 'IDEMPOTENCY_CONFLICT') keys.delete(fingerprint)
            investigationClosed.value =
              cause.code === 'INVESTIGATION_NOT_RUNNING'
            submitError.value = {
              title,
              description: investigationClosed.value
                ? 'Расследование завершилось. Принять решение больше нельзя.'
                : cause.code === 'INVALID_DECISION'
                  ? 'Сервер отклонил выбор. Сверьте актуальные данные проверки.'
                  : 'Проверка обновилась. Сверьте её актуальное состояние.',
              requestId: cause.requestId,
            }
            selection.value = undefined
            needsReload.value = true
            await load()
          } else {
            submitError.value = {
              title,
              ...requestError(
                cause,
                reverting
                  ? 'Не удалось подтвердить отмену. Повторите отправку, чтобы уточнить результат.'
                  : 'Не удалось подтвердить сохранение решения. Повторите отправку, чтобы уточнить результат.',
              ),
            }
          }
        } finally {
          if (!lifetime.signal.aborted) submitting.value = false
        }
      }

      void load()
    },
    { immediate: true },
  )

  return {
    review,
    loading,
    submitting,
    needsReload,
    investigationClosed,
    selection,
    loadError,
    submitError,
    load: () => load(),
    submit: () => submit(),
    revert: (reason: string) => submit(reason),
  }
}
