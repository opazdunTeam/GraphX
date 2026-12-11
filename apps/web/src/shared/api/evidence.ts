import { apiClient } from './client'
import { ApiError } from './errors'
import type { ClaimEvidence, EntityDetails } from './types'
import { isUuid } from './uuid'

function claimPath(id: string) {
  return `/claims/${encodeURIComponent(id)}/evidence`
}

export function hasEvidenceLink(id: string, url: string) {
  return isUuid(id) && url === `/api/v1${claimPath(id)}`
}

function invalidResponse() {
  return new ApiError({
    status: 200,
    code: 'invalid_evidence_response',
    title: 'Некорректный ответ API',
    detail: 'Ответ API не соответствует запрошенным данным.',
  })
}

function readableAttribute(attribute: EntityDetails['attributes'][number]) {
  if (!isUuid(attribute?.claim_id) || typeof attribute.predicate !== 'string') {
    return false
  }
  const temporal = attribute.temporal
  return (
    !!temporal &&
    [temporal.valid_from, temporal.valid_to, temporal.snapshot_at].every(
      (date) => date === null || typeof date === 'string',
    )
  )
}

export async function getEntity(id: string, signal: AbortSignal) {
  const entity = await apiClient.request<EntityDetails>(
    `/entities/${encodeURIComponent(id)}`,
    { expectedStatus: 200, signal, cache: 'no-store', preserveNumbers: true },
  )
  if (
    !isUuid(entity?.id) ||
    entity.id.toLowerCase() !== id.toLowerCase() ||
    typeof entity.display_name !== 'string' ||
    (entity.type !== 'person' && entity.type !== 'organization') ||
    !Array.isArray(entity.names) ||
    !entity.names.every(
      (name) => isUuid(name?.claim_id) && typeof name.raw === 'string',
    ) ||
    !Array.isArray(entity.identifiers) ||
    !entity.identifiers.every(
      (identifier) =>
        isUuid(identifier?.claim_id) && typeof identifier.value === 'string',
    ) ||
    !Array.isArray(entity.attributes) ||
    !entity.attributes.every(readableAttribute)
  ) {
    throw invalidResponse()
  }
  return entity
}

export async function getClaimEvidence(id: string, signal: AbortSignal) {
  const evidence = await apiClient.request<ClaimEvidence>(claimPath(id), {
    expectedStatus: 200,
    signal,
    cache: 'no-store',
    preserveNumbers: true,
  })
  if (
    !isUuid(evidence?.claim?.id) ||
    evidence.claim.id.toLowerCase() !== id.toLowerCase() ||
    !isUuid(evidence.source_record?.id) ||
    typeof evidence.source_record.source_code !== 'string' ||
    evidence.claim.subject_source_record_id !== evidence.source_record.id ||
    typeof evidence.evidence_locator !== 'object' ||
    evidence.evidence_locator === null ||
    Array.isArray(evidence.evidence_locator) ||
    Object.keys(evidence.evidence_locator).length === 0 ||
    !isUuid(evidence.artifact?.id)
  ) {
    throw invalidResponse()
  }
  return evidence
}

export async function getOriginal(
  artifact: ClaimEvidence['artifact'],
  signal: AbortSignal,
) {
  const path = `/artifacts/${encodeURIComponent(artifact.id)}/content`
  if (!isUuid(artifact.id) || artifact.content_url !== `/api/v1${path}`) {
    throw invalidResponse()
  }
  return apiClient.request(path, {
    expectedStatus: 200,
    signal,
    cache: 'no-store',
    headers: { Accept: '*/*' },
    async parse(response) {
      const content = await response.blob()
      if (content.size !== artifact.byte_size) throw invalidResponse()
      return content
    },
  })
}
