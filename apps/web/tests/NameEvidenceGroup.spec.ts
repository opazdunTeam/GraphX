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
  expect(materials[0]?.text()).not.toContain('История сохранения')
  expect(
    materials[0]?.findAll('button').map((button) => button.text()),
  ).toEqual(['Скачать оригинал'])
  expect(materials[1]?.text()).toContain('строка 43')
})

it('показывает отдельно материалы с разными датами публикации', async () => {
  const first = evidence(1, 42)
  const second = evidence(2, 42)
  const publishedAt = '2026-11-30T08:00:00Z'
  getEvidence
    .mockReset()
    .mockResolvedValueOnce(first)
    .mockResolvedValueOnce({
      ...second,
      artifact: { ...second.artifact, published_at: publishedAt },
    })
  const wrapper = mount(NameEvidenceGroup, {
    props: { references: references.slice(0, 2) },
  })
  await wrapper.get('button').trigger('click')
  await flushPromises()
  const materials = wrapper.findAll('.evidence-details')
  expect(materials).toHaveLength(2)
  expect(materials[1]?.text()).toContain(publishedAt)
})

it.each([
  ['Пример был назначен в совет директоров.', 'Пример'],
  ['Пример', 'Пример был назначен в совет директоров.'],
])(
  'сохраняет контекст и дополнительные данные о месте в PDF (%s, %s)',
  async (fragment, excerpt) => {
    const item = evidence(1, 0)
    getEvidence.mockReset().mockResolvedValueOnce({
      ...item,
      artifact: { ...item.artifact, media_type: 'application/pdf' },
      evidence_locator: {
        page_number: 14,
        fragment,
        section: 'Состав совета директоров',
      },
      evidence_excerpt: excerpt,
    })
    const wrapper = mount(NameEvidenceGroup, {
      props: { references: references.slice(0, 1) },
    })
    await wrapper.get('button').trigger('click')
    await flushPromises()
    const material = wrapper.get('.evidence-details')
    expect(material.text()).toContain('Страница 14')
    expect(material.text()).toContain('Пример был назначен в совет директоров.')
    expect(material.text()).toContain('Состав совета директоров')
  },
)

it.each([false, true])(
  'показывает продолжение только для нового фрагмента PDF (%s)',
  async (hasAnotherPage) => {
    const pdfReferences = Array.from({ length: 8 }, (_, index) => {
      const number = index + 1
      return {
        claimId: id(number),
        url: `/api/v1/claims/${id(number)}/evidence`,
      }
    })
    getEvidence.mockReset().mockImplementation((claimId: string) => {
      const number = Number(claimId.slice(-2))
      const item = evidence(number, 0)
      return Promise.resolve({
        ...item,
        source_record: {
          ...item.source_record,
          source_code: 'kase',
          record_type: 'person',
          external_id: null,
        },
        artifact: {
          ...item.artifact,
          media_type: 'application/pdf',
          source_uri: 'https://kase.kz/example.pdf',
        },
        evidence_locator: {
          page_number: hasAnotherPage && number === 8 ? 173 : 172,
          fragment: 'Пример',
        },
      })
    })
    const wrapper = mount(NameEvidenceGroup, {
      props: { references: pdfReferences },
    })
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(getEvidence).toHaveBeenCalledTimes(8)
    expect(wrapper.findAll('.evidence-details')).toHaveLength(1)
    const more = wrapper
      .findAll('button')
      .find((button) => button.text() === 'Ещё доказательства')
    expect(Boolean(more)).toBe(hasAnotherPage)
    if (more) {
      await more.trigger('click')
      expect(wrapper.findAll('.evidence-details')).toHaveLength(2)
      expect(wrapper.text()).not.toContain('Ещё доказательства')
    }
  },
)
