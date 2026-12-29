import { apiClient } from './client'
import { ApiError } from './errors'
import { hasEvidenceLink } from './evidence'
import type {
  MatchReview,
  RevertReviewDecisionRequest,
  ReviewDecisionRequest,
  ReviewDecisionResult,
  ReviewHistoryPage,
  ReviewPage,
  ReviewRelatedEvidencePage,
} from './types'

import { isUuid } from './uuid'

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

function readableHistoryEntry(entry: ReviewHistoryPage['items'][number]) {
  return (
    isUuid(entry?.id) &&
    ['select_candidate', 'none_of_above', 'revert'].includes(entry.decision) &&
    (entry.entity_id === null || isUuid(entry.entity_id)) &&
    (entry.supersedes_decision_id === null ||
      isUuid(entry.supersedes_decision_id)) &&
    (entry.reason === null || typeof entry.reason === 'string') &&
    typeof entry.created_at === 'string'
  )
}

function isReadableReview(review: MatchReview | undefined, id: string) {
  return (
    isUuid(review?.id) &&
    review.id.toLowerCase() === id.toLowerCase() &&
    isUuid(review.investigation_id) &&
    (review.status === 'open' || review.status === 'decided') &&
    (review.source_active === undefined ||
      typeof review.source_active === 'boolean') &&
    (review.investigation_running === undefined ||
      typeof review.investigation_running === 'boolean') &&
    Number.isInteger(review.lock_version) &&
    review.lock_version > 0 &&
    Array.isArray(review.source_record?.attributes) &&
    review.source_record.attributes.every((attribute) =>
      isUuid(attribute?.claim_id),
    ) &&
    Array.isArray(review.candidates) &&
    (review.decision_history === undefined ||
      (Array.isArray(review.decision_history) &&
        review.decision_history.length <= 20 &&
        review.decision_history.every(readableHistoryEntry))) &&
    (review.decision_history_cursor == null ||
      (isUuid(review.decision_history_cursor) &&
        review.decision_history?.[0]?.id === review.decision_history_cursor)) &&
    (review.has_related_evidence === undefined ||
      typeof review.has_related_evidence === 'boolean') &&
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

export async function listReviewHistory(
  id: string,
  cursor: string,
  signal: AbortSignal,
) {
  const search = new URLSearchParams({ cursor })
  const page = await apiClient.request<ReviewHistoryPage>(
    `${reviewPath(id)}/history?${search}`,
    { expectedStatus: 200, signal, cache: 'no-store' },
  )
  if (
    !Array.isArray(page?.items) ||
    page.items.length > 20 ||
    !page.items.every(readableHistoryEntry) ||
    (page.next_cursor !== null &&
      (!isUuid(page.next_cursor) || page.next_cursor !== page.items.at(-1)?.id))
  ) {
    throw invalidReviewResponse()
  }
  return page
}

export async function listReviewRelatedEvidence(
  id: string,
  cursor: string | null,
  signal: AbortSignal,
) {
  const search = cursor ? `?${new URLSearchParams({ cursor })}` : ''
  const page = await apiClient.request<ReviewRelatedEvidencePage>(
    `${reviewPath(id)}/related-evidence${search}`,
    { expectedStatus: 200, signal, cache: 'no-store' },
  )
  if (
    !Array.isArray(page?.items) ||
    page.items.length > 20 ||
    !page.items.every(
      (claim) =>
        isUuid(claim?.claim_id) &&
        hasEvidenceLink(claim.claim_id, claim.evidence_url) &&
        (claim.kind === 'relationship' || claim.kind === 'event') &&
        typeof claim.predicate === 'string',
    ) ||
    (page.next_cursor !== null &&
      (!isUuid(page.next_cursor) ||
        page.next_cursor !== page.items.at(-1)?.claim_id))
  ) {
    throw invalidReviewResponse()
  }
  return page
}

export async function listReviews(
  id: string,
  status: ReviewPage['items'][number]['status'],
  cursor: string | null,
  signal: AbortSignal,
) {
  const search = new URLSearchParams({ status })
  if (cursor !== null) search.set('cursor', cursor)
  const page = await apiClient.request<ReviewPage>(
    `/investigations/${encodeURIComponent(id)}/reviews?${search}`,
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
        item.status === status &&
        (item.source_active === undefined ||
          typeof item.source_active === 'boolean') &&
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

export async function revertReviewDecision(
  review: Pick<MatchReview, 'id' | 'investigation_id' | 'decision'>,
  json: RevertReviewDecisionRequest,
  idempotencyKey: string,
  signal: AbortSignal,
) {
  const result = await apiClient.request<MatchReview>(
    `${reviewPath(review.id)}/decision/revert`,
    { method: 'POST', expectedStatus: 200, idempotencyKey, json, signal },
  )
  const entry = result?.decision_history?.at(-1)
  if (
    !isReadableReview(result, review.id) ||
    result.investigation_id !== review.investigation_id ||
    result.status !== 'open' ||
    (result.lock_version !== json.expected_version + 1 &&
      result.lock_version !== json.expected_version + 2) ||
    result.decision !== null ||
    entry?.decision !== 'revert' ||
    entry.supersedes_decision_id !== review.decision?.id ||
    entry.reason !== json.reason
  ) {
    throw invalidReviewResponse()
  }
  return result
}
