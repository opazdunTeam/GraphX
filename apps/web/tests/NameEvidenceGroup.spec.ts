import { flushPromises, mount } from '@vue/test-utils'
import { expect, it, vi } from 'vitest'

import NameEvidenceGroup from '@/pages/entity/NameEvidenceGroup.vue'
import type { ClaimEvidence } from '@/shared/api'

const getEvidence = vi.hoisted(() => vi.fn())
vi.mock('@/shared/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/shared/api')>()),
  getClaimEvidence: getEvidence,
}))

const id = (number: number) =>
  `10000000-0000-4000-8000-${String(number).padStart(12, '0')}`
const references = [1, 2, 3].map((number) => ({
  claimId: id(number),
  url: `/api/v1/claims/${id(number)}/evidence`,
}))

function evidence(number: number, row: number): ClaimEvidence {
  const recordId = id(number + 10)
  const artifactId = id(number + 20)
  return {
    claim: {
      id: id(number),
      kind: 'attribute',
      subject_source_record_id: recordId,
      object_source_record_id: null,
      predicate: 'name',
      raw_value: 'Пример',
      normalized_value: 'пример',
      qualifiers: {},
      temporal: {
        valid_from: null,
        valid_to: null,
        valid_from_precision: 'unknown',
        valid_to_precision: 'unknown',
        temporal_basis: 'unknown',
        snapshot_at: null,
      },
    },
    source_record: {
      id: recordId,
      source_code: 'icij',
      record_type: 'Officer',
      external_id: '12161442',
    },
    processing: {} as ClaimEvidence['processing'],
    artifact: {
      id: artifactId,
      kind: 'raw_response',
      media_type: 'application/zip',
      sha256: 'a'.repeat(64),
      byte_size: 150,
      source_uri: null,
      published_at: null,
      retrieved_at: '2026-12-01T10:00:00Z',
      content_url: `/api/v1/artifacts/${artifactId}/content`,
    },
    evidence_locator: {
      csv_file: 'nodes-officers.csv',
      csv_row: row,
    } as unknown as ClaimEvidence['evidence_locator'],
    evidence_excerpt: 'Пример',
  }
}

it('группирует повторные импорты одной строки, сохраняя отдельно другую строку', async () => {
  getEvidence
    .mockReset()
    .mockResolvedValueOnce(evidence(1, 42))
    .mockResolvedValueOnce(evidence(2, 42))
    .mockResolvedValueOnce(evidence(3, 43))
  const wrapper = mount(NameEvidenceGroup, { props: { references } })
  expect(getEvidence).not.toHaveBeenCalled()
  await wrapper.get('button').trigger('click')
  await flushPromises()
  expect(getEvidence).toHaveBeenCalledTimes(3)
  const materials = wrapper.findAll('.evidence-details')
  expect(materials).toHaveLength(2)
  expect(materials[0]?.text()).toContain('строка 42')
  expect(materials[0]?.text()).toContain('Другие сохранённые копии (1)')
  expect(materials[1]?.text()).toContain('строка 43')
})
