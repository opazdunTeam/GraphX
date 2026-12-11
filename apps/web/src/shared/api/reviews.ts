import { apiBaseUrl, apiClient } from './client'
import { ApiError } from './errors'
import type {
  MatchReview,
  ReviewDecisionRequest,
  ReviewDecisionResult,
  ReviewPage,
} from './types'

const uuidPattern = /^[\da-f]{8}(?:-[\da-f]{4}){3}-[\da-f]{12}$/i

function isUuid(value: unknown): value is string {
  return typeof value === 'string' && uuidPattern.test(value)
}

function reviewPath(id: string) {
  return `/reviews/${encodeURIComponent(id)}`
}

function invalidReviewResponse() {
  return new ApiError({
    status: 200,
    code: 'invalid_review_response',
    title: 'Некорректный ответ API',
    detail: 'Не удалось прочитать данные проверки совпадений.',
  })
}

function isReadableReview(review: MatchReview | undefined, id: string) {
  return (
    isUuid(review?.id) &&
    review.id.toLowerCase() === id.toLowerCase() &&
    isUuid(review.investigation_id) &&
    (review.status === 'open' || review.status === 'decided') &&
    Number.isInteger(review.lock_version) &&
    review.lock_version > 0 &&
    Array.isArray(review.source_record?.attributes) &&
    review.source_record.attributes.every((attribute) =>
      isUuid(attribute?.claim_id),
    ) &&
    Array.isArray(review.candidates) &&
    review.candidates.every(
      (candidate) =>
        isUuid(candidate?.id) &&
        typeof candidate.entity?.display_name === 'string' &&
        Number.isFinite(candidate.score) &&
        Array.isArray(candidate.features) &&
        candidate.features.every(
          (feature) =>
            typeof feature?.code === 'string' &&
            typeof feature.label === 'string' &&
            typeof feature.explanation === 'string' &&
            ['strong', 'medium', 'weak'].includes(feature.strength) &&
            ['match', 'mismatch', 'unknown'].includes(feature.outcome),
        ) &&
        Array.isArray(candidate.conflicts) &&
        candidate.conflicts.every(
          (conflict) =>
            typeof conflict?.code === 'string' &&
            typeof conflict.blocking === 'boolean' &&
            typeof conflict.explanation === 'string',
        ),
    )
  )
}

export async function listReviews(
  id: string,
  cursor: string | null,
  signal: AbortSignal,
) {
  const search = cursor === null ? '' : `?${new URLSearchParams({ cursor })}`
  const page = await apiClient.request<ReviewPage>(
    `/investigations/${encodeURIComponent(id)}/reviews${search}`,
    { expectedStatus: 200, signal, cache: 'no-store' },
  )
  if (
    !Array.isArray(page?.items) ||
    (page.next_cursor !== null && typeof page.next_cursor !== 'string') ||
    !page.items.every(
      (item) =>
        isUuid(item?.id) &&
        isUuid(item.investigation_id) &&
        item.investigation_id.toLowerCase() === id.toLowerCase() &&
        (item.status === 'open' || item.status === 'decided') &&
        isUuid(item.source_record?.id) &&
        Number.isSafeInteger(item.candidate_count) &&
        item.candidate_count >= 0,
    )
  ) {
    throw invalidReviewResponse()
  }
  return page
}

export async function getReview(id: string, signal: AbortSignal) {
  const review = await apiClient.request<MatchReview>(reviewPath(id), {
    expectedStatus: 200,
    signal,
    cache: 'no-store',
  })
  if (!isReadableReview(review, id)) throw invalidReviewResponse()
  return review
}

export async function decideReview(
  review: Pick<MatchReview, 'id' | 'investigation_id'>,
  json: ReviewDecisionRequest,
  idempotencyKey: string,
  signal: AbortSignal,
) {
  const result = await apiClient.request<ReviewDecisionResult>(
    `${reviewPath(review.id)}/decision`,
    {
      method: 'POST',
      expectedStatus: 200,
      idempotencyKey,
      json,
      signal,
    },
  )
  const decision = result?.review?.decision
  if (
    !isReadableReview(result?.review, review.id) ||
    result.review.investigation_id !== review.investigation_id ||
    result.review.status !== 'decided' ||
    result.review.lock_version !== json.expected_version + 1 ||
    !isUuid(result.resolved_entity_id) ||
    typeof result.enrichment_scheduled !== 'boolean' ||
    !isUuid(decision?.id) ||
    decision.entity_id !== result.resolved_entity_id ||
    decision.decision !== json.decision ||
    decision.candidate_id !== json.candidate_id ||
    decision.reason !== json.reason ||
    typeof decision.created_at !== 'string'
  ) {
    throw invalidReviewResponse()
  }
  return result
}

export function reviewEvidenceUrl(
  attribute: MatchReview['source_record']['attributes'][number],
) {
  const path = `/claims/${encodeURIComponent(attribute.claim_id)}/evidence`
  if (attribute.evidence_url !== `/api/v1${path}`) return undefined
  return `${apiBaseUrl.replace(/\/+$/, '')}${path}`
}
