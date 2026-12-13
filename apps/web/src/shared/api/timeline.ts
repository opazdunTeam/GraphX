import { apiClient } from './client'
import { ApiError } from './errors'
import type { InvestigationTimeline, TimelineItem } from './types'
import { isUuid } from './uuid'

function readableDate(date: string | null, precision: string) {
  if (precision === 'unknown') return date === null
  return (
    typeof date === 'string' &&
    ['day', 'month', 'year', 'approximate'].includes(precision)
  )
}

function readableEntity(entity: TimelineItem['related_entity']) {
  return isUuid(entity?.id) && typeof entity?.display_name === 'string'
}

function readableItem(item: TimelineItem) {
  const temporal = item?.temporal
  return (
    !!temporal &&
    typeof item.key === 'string' &&
    item.key.length > 0 &&
    ['event', 'interval', 'snapshot'].includes(item.kind) &&
    typeof item.title === 'string' &&
    readableEntity(item.subject) &&
    (item.related_entity === null || readableEntity(item.related_entity)) &&
    readableDate(item.event_date, item.event_date_precision) &&
    readableDate(temporal.valid_from, temporal.valid_from_precision) &&
    readableDate(temporal.valid_to, temporal.valid_to_precision) &&
    (item.kind === 'snapshot'
      ? typeof temporal.snapshot_at === 'string'
      : temporal.snapshot_at === null) &&
    Array.isArray(item.evidence) &&
    item.evidence.length > 0 &&
    item.evidence.every(
      (reference) =>
        isUuid(reference?.claim_id) &&
        typeof reference.source_code === 'string' &&
        typeof reference.evidence_url === 'string',
    )
  )
}

export async function getInvestigationTimeline(
  id: string,
  cursor: string | null,
  signal: AbortSignal,
) {
  const path = `/investigations/${encodeURIComponent(id)}/timeline`
  const result = await apiClient.request<InvestigationTimeline>(
    cursor === null ? path : `${path}?${new URLSearchParams({ cursor })}`,
    { expectedStatus: 200, signal, cache: 'no-store' },
  )
  if (
    !isUuid(result?.investigation_id) ||
    result.investigation_id.toLowerCase() !== id.toLowerCase() ||
    !Number.isInteger(result.state_version) ||
    result.state_version < 1 ||
    (result.next_cursor !== null && typeof result.next_cursor !== 'string') ||
    !Array.isArray(result.items) ||
    !result.items.every(readableItem)
  ) {
    throw new ApiError({
      status: 200,
      code: 'invalid_timeline_response',
      title: 'Некорректный ответ API',
      detail: 'Не удалось прочитать данные временной шкалы.',
    })
  }
  return result
}
